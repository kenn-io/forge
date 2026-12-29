package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"

	"go.kenn.io/forge/internal/cli/ctl"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/runtimelock"
	"go.kenn.io/forge/internal/tracing"
)

const (
	mcpServeDefaultTimeout   = 30 * time.Second
	mcpServeMaxConcurrency   = 32
	mcpServeMaxResponseBytes = 64 << 20
	mcpServeMaxErrorBytes    = 64 << 10
	mcpProtocolVersionHeader = "MCP-Protocol-Version"
	mcpMethodHeader          = "MCP-Method"
	mcpNameHeader            = "MCP-Name"
	mcpStandardHeadersMinVer = "2026-07-28"
)

type mcpRelayTarget struct {
	endpoint    string
	origin      string
	token       string
	requireAuth bool
}

type mcpTargetDiscoverer func(ctx context.Context) (mcpRelayTarget, error)

func newMCPServeCommand(load mcpQuickstartLoader) *cobra.Command {
	var configPath string
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:         "serve",
		Annotations: map[string]string{ctl.RemoteCommandMarker: "true"},
		Short:       "Relay MCP over stdio to the running Forge daemon",
		Long: `Relay newline-delimited JSON-RPC MCP traffic over stdin and stdout to the
running kenn-forge daemon's HTTP /mcp endpoint.

This command does not start a daemon, open the database, spawn watchers, or
bind a listener. It uses --server or the saved remote when configured.
Use --local to discover the local MCP endpoint and token on demand.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if timeout <= 0 {
				return errors.New("--timeout must be positive")
			}
			remote, err := ctl.RemoteClient(cmd.Flags(), configPath, timeout)
			if err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			relay := newMCPStdioRelay(
				cmd.InOrStdin(),
				cmd.OutOrStdout(),
				cmd.ErrOrStderr(),
				timeout,
				func(callCtx context.Context) (mcpRelayTarget, error) {
					return discoverMCPTarget(callCtx, load, configPath, timeout)
				},
			)
			if remote != nil {
				// A remote stays fixed. Only local discovery may retry a
				// rejected request after finding a restarted daemon.
				relay.client = remote.Client
				relay.target = &mcpRelayTarget{endpoint: remote.BaseURL + "/mcp"}
				relay.discover = nil
			}
			return relay.run(ctx)
		},
	}
	cmd.Flags().String("token", "", "bearer token for the selected remote server")
	cmd.Flags().StringVar(
		&configPath, "config", config.DefaultConfigPath(), "path to config file",
	)
	cmd.Flags().DurationVar(
		&timeout, "timeout", mcpServeDefaultTimeout, "per-request daemon timeout",
	)
	return cmd
}

func discoverMCPTarget(
	ctx context.Context,
	load mcpQuickstartLoader,
	configPath string,
	timeout time.Duration,
) (mcpRelayTarget, error) {
	info, err := load(ctx, configPath, timeout)
	if err != nil {
		return mcpRelayTarget{}, err
	}
	if !info.Active {
		reason := "Forge MCP is not active"
		if info.pid == 0 {
			reason = "Forge daemon is not running"
		}
		if len(info.NextSteps) > 0 {
			return mcpRelayTarget{}, fmt.Errorf("%s: %s", reason, strings.Join(info.NextSteps, " "))
		}
		return mcpRelayTarget{}, errors.New(reason)
	}
	parsed, err := url.Parse(info.Endpoint)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return mcpRelayTarget{}, fmt.Errorf("invalid Forge MCP endpoint %q", info.Endpoint)
	}
	target := mcpRelayTarget{
		endpoint:    info.Endpoint,
		origin:      parsed.Scheme + "://" + parsed.Host,
		requireAuth: info.Authentication.Required,
	}
	if info.Authentication.Required {
		if info.Authentication.TokenPath == "" {
			return mcpRelayTarget{}, errors.New("kenn-forge MCP requires authentication, but no token path was published")
		}
		token, err := runtimelock.ReadAuthTokenFile(info.Authentication.TokenPath)
		if err != nil {
			return mcpRelayTarget{}, fmt.Errorf("kenn-forge MCP: %w", err)
		}
		if token == "" {
			return mcpRelayTarget{}, errors.New("kenn-forge MCP auth token is empty")
		}
		target.token = token
	}
	return target, nil
}

type mcpStdioRelay struct {
	stdin    io.Reader
	stdout   io.Writer
	stderr   io.Writer
	timeout  time.Duration
	discover mcpTargetDiscoverer
	client   *http.Client

	mu       sync.RWMutex
	target   *mcpRelayTarget
	protocol string
}

func newMCPStdioRelay(
	stdin io.Reader,
	stdout io.Writer,
	stderr io.Writer,
	timeout time.Duration,
	discover mcpTargetDiscoverer,
) *mcpStdioRelay {
	// Disable keep-alives on loopback so a restarted daemon produces a clean
	// dial error instead of failing mid-write on a stale pooled socket.
	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: (&net.Dialer{
			Timeout: 30 * time.Second,
		}).DialContext,
	}
	return &mcpStdioRelay{
		stdin:    stdin,
		stdout:   stdout,
		stderr:   stderr,
		timeout:  timeout,
		discover: discover,
		client: &http.Client{
			Transport: tracing.HTTPTransport(transport),
			// Never follow redirects so the bearer token cannot leave the discovered origin.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

type nopWriteCloser struct {
	io.Writer
}

func (nopWriteCloser) Close() error { return nil }

func (r *mcpStdioRelay) run(ctx context.Context) error {
	transport := &mcp.IOTransport{
		Reader: io.NopCloser(r.stdin),
		Writer: nopWriteCloser{r.stdout},
	}
	conn, err := transport.Connect(ctx)
	if err != nil {
		return fmt.Errorf("connect stdio transport: %w", err)
	}
	defer func() { _ = conn.Close() }()

	sem := make(chan struct{}, mcpServeMaxConcurrency)
	var wg sync.WaitGroup
	defer wg.Wait()

	for {
		msg, err := conn.Read(ctx)
		if err != nil {
			if errors.Is(err, io.EOF) || ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("read stdio message: %w", err)
		}
		// Run initialize synchronously so the negotiated protocol version is
		// recorded before any pipelined follow-up messages are forwarded.
		if isInitializeRequest(msg) {
			r.handleMessage(ctx, conn, msg)
			continue
		}
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			return nil
		}
		wg.Add(1)
		go func(m jsonrpc.Message) {
			defer wg.Done()
			defer func() { <-sem }()
			r.handleMessage(ctx, conn, m)
		}(msg)
	}
}

func (r *mcpStdioRelay) handleMessage(ctx context.Context, conn mcp.Connection, msg jsonrpc.Message) {
	req, isReq := msg.(*jsonrpc.Request)
	isCall := isReq && req.IsCall()
	isInit := isReq && req.Method == "initialize"

	payload, err := jsonrpc.EncodeMessage(msg)
	if err != nil {
		r.reportError(ctx, conn, req, isCall, fmt.Errorf("encode JSON-RPC message: %w", err))
		return
	}

	protocolVersion := ""
	if isReq {
		protocolVersion = requestMetaProtocolVersion(req.Params)
	}
	if protocolVersion == "" {
		protocolVersion = r.protocolVersion()
	}

	reqCtx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()

	if err := r.forward(reqCtx, conn, payload, protocolVersion, req, isCall, isInit); err != nil {
		r.reportError(ctx, conn, req, isCall, err)
	}
}

func (r *mcpStdioRelay) forward(
	ctx context.Context,
	conn mcp.Connection,
	payload []byte,
	protocolVersion string,
	req *jsonrpc.Request,
	isCall bool,
	isInit bool,
) error {
	target, cached, err := r.currentTarget(ctx)
	if err != nil {
		return err
	}
	resp, connected, err := r.doPost(ctx, target, payload, protocolVersion, req)
	if cached && r.discover != nil && ctx.Err() == nil {
		switch {
		case err != nil && !connected && isDialError(err):
			// TCP dial failed before any request bytes were sent (e.g. daemon
			// restarted on a new port); re-discover and retry once.
			fresh, rediscoverErr := r.refreshTarget(ctx, target)
			if rediscoverErr != nil {
				return rediscoverErr
			}
			target = fresh
			resp, connected, err = r.doPost(ctx, target, payload, protocolVersion, req)
		case err != nil:
			// The connection may already have delivered the request before failing;
			// do not replay it. The error path below discards the cached target.
		case resp != nil && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusNotFound):
			// Auth or route rejection happens before the MCP handler runs; refresh
			// the cached target and retry once only if discovery returned a new target.
			fresh, rediscoverErr := r.refreshTarget(ctx, target)
			if rediscoverErr != nil {
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, mcpServeMaxErrorBytes))
				_ = resp.Body.Close()
				return rediscoverErr
			}
			if fresh != target {
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, mcpServeMaxErrorBytes))
				_ = resp.Body.Close()
				target = fresh
				resp, connected, err = r.doPost(ctx, target, payload, protocolVersion, req)
			}
		}
	}
	if err != nil {
		if r.discover != nil {
			r.invalidateTarget(target)
		}
		if connected {
			return fmt.Errorf("kenn-forge MCP connection failed after sending request (outcome uncertain): %w", err)
		}
		return fmt.Errorf("contact kenn-forge MCP endpoint: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusAccepted {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, mcpServeMaxErrorBytes))
		return nil
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, mcpServeMaxErrorBytes))
		if isCall && len(bytes.TrimSpace(body)) > 0 {
			if decoded, decodeErr := jsonrpc.DecodeMessage(body); decodeErr == nil {
				if rpcResp, ok := decoded.(*jsonrpc.Response); ok && rpcResp.Error != nil {
					if !rpcResp.ID.IsValid() && req != nil {
						rpcResp.ID = req.ID
					}
					return conn.Write(ctx, rpcResp)
				}
			}
		}
		snippet := strings.TrimSpace(string(body))
		if snippet != "" {
			return fmt.Errorf("kenn-forge MCP returned %s: %s", resp.Status, snippet)
		}
		return fmt.Errorf("kenn-forge MCP returned %s", resp.Status)
	}

	mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	switch mediaType {
	case "application/json":
		return r.forwardJSONResponse(ctx, conn, resp.Body, isInit)
	case "text/event-stream":
		return r.forwardSSEResponse(ctx, conn, resp.Body, isInit)
	default:
		return fmt.Errorf("kenn-forge MCP returned unsupported content type %q", resp.Header.Get("Content-Type"))
	}
}

func (r *mcpStdioRelay) doPost(
	ctx context.Context,
	target mcpRelayTarget,
	payload []byte,
	protocolVersion string,
	req *jsonrpc.Request,
) (*http.Response, bool, error) {
	var gotConn atomic.Bool
	reqCtx := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { gotConn.Store(true) },
	})
	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, target.endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, false, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json, text/event-stream")
	if protocolVersion != "" {
		httpReq.Header.Set(mcpProtocolVersionHeader, protocolVersion)
		if protocolVersion >= mcpStandardHeadersMinVer && req != nil {
			httpReq.Header.Set(mcpMethodHeader, req.Method)
			if name := requestStandardHeaderName(req.Method, req.Params); name != "" {
				httpReq.Header.Set(mcpNameHeader, name)
			}
		}
	}
	reqOrigin := httpReq.URL.Scheme + "://" + httpReq.URL.Host
	if target.requireAuth && target.token != "" && strings.EqualFold(reqOrigin, target.origin) {
		httpReq.Header.Set("Authorization", "Bearer "+target.token)
	}
	resp, err := r.client.Do(httpReq)
	return resp, gotConn.Load(), err
}

func isDialError(err error) bool {
	opErr, ok := errors.AsType[*net.OpError](err)
	return ok && opErr.Op == "dial"
}

func (r *mcpStdioRelay) forwardJSONResponse(
	ctx context.Context,
	conn mcp.Connection,
	body io.Reader,
	isInit bool,
) error {
	raw, err := io.ReadAll(io.LimitReader(body, mcpServeMaxResponseBytes+1))
	if err != nil {
		return fmt.Errorf("read Forge MCP response: %w", err)
	}
	if len(raw) > mcpServeMaxResponseBytes {
		return errors.New("kenn-forge MCP response exceeded size limit")
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	reply, err := jsonrpc.DecodeMessage(raw)
	if err != nil {
		return fmt.Errorf("decode Forge MCP response: %w", err)
	}
	if isInit {
		r.recordInitializeProtocol(reply)
	}
	return conn.Write(ctx, reply)
}

func (r *mcpStdioRelay) forwardSSEResponse(
	ctx context.Context,
	conn mcp.Connection,
	body io.Reader,
	isInit bool,
) error {
	limited := io.LimitReader(body, mcpServeMaxResponseBytes+1)
	reader := bufio.NewReader(limited)
	var dataLines []string
	var totalBytes int

	flush := func() error {
		if len(dataLines) == 0 {
			return nil
		}
		joined := strings.Join(dataLines, "\n")
		dataLines = dataLines[:0]
		if strings.TrimSpace(joined) == "" {
			return nil
		}
		reply, err := jsonrpc.DecodeMessage([]byte(joined))
		if err != nil {
			return fmt.Errorf("decode Forge MCP SSE message: %w", err)
		}
		if isInit {
			r.recordInitializeProtocol(reply)
		}
		return conn.Write(ctx, reply)
	}

	for {
		line, err := reader.ReadString('\n')
		totalBytes += len(line)
		if totalBytes > mcpServeMaxResponseBytes {
			return errors.New("kenn-forge MCP SSE response exceeded size limit")
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return fmt.Errorf("read Forge MCP SSE stream: %w", err)
		}
		trimmed := strings.TrimRight(line, "\r\n")
		switch {
		case trimmed == "":
			if flushErr := flush(); flushErr != nil {
				return flushErr
			}
		case strings.HasPrefix(trimmed, ":"):
			// SSE comment line; ignore.
		case trimmed == "data":
			dataLines = append(dataLines, "")
		case strings.HasPrefix(trimmed, "data:"):
			value := strings.TrimPrefix(trimmed, "data:")
			value = strings.TrimPrefix(value, " ")
			dataLines = append(dataLines, value)
		}
		if errors.Is(err, io.EOF) {
			return flush()
		}
	}
}

func (r *mcpStdioRelay) currentTarget(ctx context.Context) (mcpRelayTarget, bool, error) {
	r.mu.RLock()
	cached := r.target
	r.mu.RUnlock()
	if cached != nil {
		return *cached, true, nil
	}
	discovered, err := r.discover(ctx)
	if err != nil {
		return mcpRelayTarget{}, false, err
	}
	r.mu.Lock()
	r.target = &discovered
	r.mu.Unlock()
	return discovered, false, nil
}

func (r *mcpStdioRelay) invalidateTarget(stale mcpRelayTarget) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.target != nil && *r.target == stale {
		r.target = nil
	}
}

func (r *mcpStdioRelay) refreshTarget(ctx context.Context, stale mcpRelayTarget) (mcpRelayTarget, error) {
	discovered, err := r.discover(ctx)
	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil {
		if r.target != nil && *r.target == stale {
			r.target = nil
		}
		return mcpRelayTarget{}, err
	}
	r.target = &discovered
	return discovered, nil
}

func (r *mcpStdioRelay) protocolVersion() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.protocol
}

func (r *mcpStdioRelay) recordInitializeProtocol(msg jsonrpc.Message) {
	resp, ok := msg.(*jsonrpc.Response)
	if !ok || resp == nil || resp.Error != nil {
		return
	}
	var result struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if err := json.Unmarshal(resp.Result, &result); err == nil && result.ProtocolVersion != "" {
		r.mu.Lock()
		r.protocol = result.ProtocolVersion
		r.mu.Unlock()
	}
}

func (r *mcpStdioRelay) reportError(
	ctx context.Context,
	conn mcp.Connection,
	req *jsonrpc.Request,
	isCall bool,
	err error,
) {
	if isCall && req != nil {
		writeErr := conn.Write(ctx, &jsonrpc.Response{
			ID: req.ID,
			Error: &jsonrpc.Error{
				Code:    jsonrpc.CodeInternalError,
				Message: err.Error(),
			},
		})
		if writeErr == nil {
			return
		}
		err = errors.Join(err, writeErr)
	}
	if r.stderr != nil {
		_, _ = fmt.Fprintf(r.stderr, "kenn-forge mcp serve: %v\n", err)
	}
}

func isInitializeRequest(msg jsonrpc.Message) bool {
	req, ok := msg.(*jsonrpc.Request)
	return ok && req != nil && req.Method == "initialize"
}

func requestMetaProtocolVersion(params []byte) string {
	if len(params) == 0 {
		return ""
	}
	var envelope struct {
		Meta map[string]any `json:"_meta"`
	}
	if err := json.Unmarshal(params, &envelope); err != nil {
		return ""
	}
	version, _ := envelope.Meta[mcp.MetaKeyProtocolVersion].(string)
	return version
}

func requestStandardHeaderName(method string, params []byte) string {
	if len(params) == 0 {
		return ""
	}
	switch method {
	case "tools/call", "prompts/get":
		var p struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(params, &p); err == nil {
			return p.Name
		}
	case "resources/read":
		var p struct {
			URI string `json:"uri"`
		}
		if err := json.Unmarshal(params, &p); err == nil {
			return p.URI
		}
	}
	return ""
}
