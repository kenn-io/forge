// Package t3code discovers, authenticates against, and launches threads on a
// host-local T3 Code server so Forge can spawn and embed T3 Code chat panels.
package t3code

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"uuid"

	"go.kenn.io/kit/textcut"

	"github.com/coder/websocket"
	"go.kenn.io/forge/internal/procutil"
	"go.kenn.io/forge/internal/tracing"
	"go.kenn.io/kit/atomicfile"
	"go.kenn.io/kit/daemon"
	"go.kenn.io/kit/pathenv"
)

const (
	supportedProtocolVersion = 2
	pairLabel                = "kenn-forge"
	httpTimeout              = 15 * time.Second
	pairTimeout              = 15 * time.Second
	rpcTimeout               = 30 * time.Second
	gitTimeout               = 5 * time.Second
)

var (
	// ErrServerUnavailable reports that no live local T3 Code server was found.
	ErrServerUnavailable = errors.New("no running T3 Code server was found on this host")
	// ErrCLIUnavailable reports that the t3 binary could not be located.
	ErrCLIUnavailable = errors.New("t3 CLI is not available on this host")
	// ErrUnsupportedProtocol reports that the T3 Code server does not speak orchestration v2.
	ErrUnsupportedProtocol = errors.New("T3 Code server does not support orchestration protocol v2")
	// ErrLaunchNotSent reports a launch that failed before T3 Code received it.
	ErrLaunchNotSent = errors.New("T3 Code did not receive the launch")
	// ErrLaunchFailed reports a launch T3 Code answered with a failure. T3
	// Code can fail after it has already started the thread, so the thread
	// may exist.
	ErrLaunchFailed = errors.New("T3 Code reported a launch failure")
	// ErrStillStopping reports a force-stop T3 Code is still carrying out,
	// so the agent may still run. Trying again later can succeed.
	ErrStillStopping = errors.New("T3 Code is still stopping the thread's agent; try again shortly")
	// errRPCNotSent reports an RPC whose WebSocket never opened, so T3 Code
	// never received it.
	errRPCNotSent = errors.New("T3 Code RPC was not sent")
)

// SessionError identifies the failed connection step without exposing the
// underlying error (which can include CLI output) to the embedded panel.
type SessionError struct {
	Step   string
	Origin string
	Status int
	Err    error
}

func (e *SessionError) Error() string { return e.Err.Error() }
func (e *SessionError) Unwrap() error { return e.Err }

func sessionFailure(step, origin string, err error) error {
	if _, ok := errors.AsType[*SessionError](err); ok {
		return err
	}
	return &SessionError{Step: step, Origin: origin, Err: err}
}

// RPCFailureError is a T3 Code RPC that T3 answered with a failure.
type RPCFailureError struct {
	Tag, Cause string
}

func (e *RPCFailureError) Error() string {
	return fmt.Sprintf("T3 Code RPC %s failed: %s", e.Tag, e.Cause)
}

var safeVersionRE = regexp.MustCompile(`^[0-9A-Za-z._-]+$`)

// RuntimeState mirrors T3 Code's persisted userdata/server-runtime.json.
type RuntimeState struct {
	Version       int    `json:"version"`
	PID           int    `json:"pid"`
	Host          string `json:"host,omitempty"`
	Port          int    `json:"port"`
	Origin        string `json:"origin"`
	ServerVersion string `json:"serverVersion,omitempty"`
}

// EnvironmentDescriptor is returned by GET /.well-known/t3/environment.
type EnvironmentDescriptor struct {
	EnvironmentID                string `json:"environmentId"`
	Label                        string `json:"label,omitempty"`
	ServerVersion                string `json:"serverVersion,omitempty"`
	OrchestrationProtocolVersion *int   `json:"orchestrationProtocolVersion,omitempty"`
}

// Session holds an authenticated session cookie for the local T3 Code server.
type Session struct {
	Origin        string `json:"origin"`
	EnvironmentID string `json:"environment_id"`
	CookieName    string `json:"cookie_name"`
	CookieValue   string `json:"cookie_value"`
	PID           int    `json:"pid,omitempty"`
}

// CookieHeader returns the HTTP Cookie header value for upstream requests.
func (s *Session) CookieHeader() string {
	if s == nil || s.CookieName == "" || s.CookieValue == "" {
		return ""
	}
	return s.CookieName + "=" + s.CookieValue
}

// ModelSelection identifies a T3 Code provider instance and model slug.
type ModelSelection struct {
	InstanceID string `json:"instanceId"`
	Model      string `json:"model"`
	Options    any    `json:"options,omitempty"`
}

// LaunchThreadRequest describes a new T3 Code thread bound to a Forge worktree.
type LaunchThreadRequest struct {
	// ThreadID and CommandID name the thread and the launch command. Choosing
	// them lets Forge record the thread before T3 starts it, and lets a resent
	// launch replay instead of starting a second thread.
	ThreadID       string
	CommandID      string
	WorktreePath   string
	Title          string
	PlatformHost   string
	RepoOwner      string
	RepoName       string
	InitialMessage string
}

// Client manages discovery, pairing, and RPC calls to a local T3 Code server.
type Client struct {
	sessionPath string
	t3Home      string
	httpClient  *http.Client
	readState   func(home string) (*RuntimeState, error)
	pairToken   func(ctx context.Context, home string, state *RuntimeState) (string, error)
	pidAliveFn  func(int) bool

	mu      sync.Mutex
	session *Session
}

// Option customizes a Client, primarily for tests.
type Option func(*Client)

// WithT3Home overrides the T3 Code home directory (defaults to $T3CODE_HOME or ~/.t3).
func WithT3Home(dir string) Option {
	return func(c *Client) { c.t3Home = dir }
}

// WithHTTPClient overrides the HTTP client used for loopback requests.
func WithHTTPClient(client *http.Client) Option {
	return func(c *Client) { c.httpClient = client }
}

// WithRuntimeStateReader overrides reading server-runtime.json.
func WithRuntimeStateReader(fn func(home string) (*RuntimeState, error)) Option {
	return func(c *Client) { c.readState = fn }
}

// WithPairTokenFunc overrides running `t3 pair`.
func WithPairTokenFunc(fn func(ctx context.Context, home string, state *RuntimeState) (string, error)) Option {
	return func(c *Client) { c.pairToken = fn }
}

// WithPIDAliveFunc overrides PID liveness checks.
func WithPIDAliveFunc(fn func(int) bool) Option {
	return func(c *Client) { c.pidAliveFn = fn }
}

// NewClient creates a local T3 Code client. sessionPath, when non-empty,
// persists the paired session cookie with 0600 permissions so Forge reuses it
// across restarts instead of minting a new T3 session on every boot.
func NewClient(sessionPath string, opts ...Option) *Client {
	transport := tracing.HTTPTransport(&http.Transport{
		Proxy:                 nil,
		ResponseHeaderTimeout: httpTimeout,
	})
	c := &Client{
		sessionPath: sessionPath,
		httpClient: &http.Client{
			Transport: transport,
			Timeout:   httpTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		pidAliveFn: daemon.ProcessAlive,
	}
	c.readState = c.defaultReadRuntimeState
	c.pairToken = c.defaultMintPairToken
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// CheckAvailable reports whether the host's T3 Code server is running and its
// t3 CLI can be found, without making network calls or starting processes.
func (c *Client) CheckAvailable() (bool, string) {
	if c == nil {
		return false, "T3 Code integration is not configured"
	}
	home := c.Home()
	state, err := c.readState(home)
	if err != nil {
		return false, "T3 Code server is not running"
	}
	if bin, _ := resolveT3Binary(home, state); bin == "" {
		return false, ErrCLIUnavailable.Error()
	}
	return true, ""
}

// Home returns the T3 Code data directory: $T3CODE_HOME, or ~/.t3, the same
// directory the t3 CLI uses.
func (c *Client) Home() string {
	if trimmed := strings.TrimSpace(c.t3Home); trimmed != "" {
		return trimmed
	}
	if env := strings.TrimSpace(os.Getenv("T3CODE_HOME")); env != "" {
		return env
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ".t3"
	}
	return filepath.Join(home, ".t3")
}

// ServerAbsent reports whether the host has confirmably no T3 Code server
// running: its runtime file is missing or names a dead process. An unreadable
// runtime file proves nothing, so it is not absence. It makes no network calls.
func (c *Client) ServerAbsent() bool {
	_, err := c.readState(c.Home())
	return errors.Is(err, ErrServerUnavailable)
}

// ResolveBinary returns the local t3 CLI. If none is found it returns the
// paths Forge checked in addition to searching PATH.
func (c *Client) ResolveBinary() (string, []string) {
	home := c.Home()
	state, err := c.readState(home)
	if err != nil {
		state = nil
	}
	return resolveT3Binary(home, state)
}

// EnsureSession returns an authenticated session for the host's T3 Code
// server. A session cached for the same running server is returned without
// network calls, so proxy requests do not wait on each other; they wait only
// while the client lock is held to revalidate or pair. Callers that see T3 reject the session invalidate it and call
// again with forceRePair. Pairing and revalidation run under the client lock so
// only one pairing happens at a time.
func (c *Client) EnsureSession(ctx context.Context, forceRePair bool) (*Session, error) {
	if !forceRePair {
		c.mu.Lock()
		if c.session == nil {
			c.loadPersistedSessionLocked()
		}
		cached := cloneSession(c.session)
		c.mu.Unlock()
		if cached != nil {
			if state, err := c.readState(c.Home()); err == nil && state.Origin == cached.Origin && state.PID == cached.PID {
				return cached, nil
			}
		}
	}
	return c.revalidateOrPair(ctx, forceRePair)
}

func (c *Client) revalidateOrPair(ctx context.Context, forceRePair bool) (*Session, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	home := c.Home()
	state, err := c.readState(home)
	if err != nil {
		return nil, sessionFailure("runtime", "", err)
	}
	desc, err := c.fetchDescriptor(ctx, state.Origin)
	if err != nil {
		return nil, sessionFailure("environment", state.Origin, err)
	}

	if c.session == nil {
		c.loadPersistedSessionLocked()
	}
	if s := c.session; !forceRePair && s != nil &&
		s.Origin == state.Origin &&
		s.EnvironmentID == desc.EnvironmentID &&
		s.CookieName != "" && s.CookieValue != "" {
		valid, err := c.validateSession(ctx, state.Origin, s.CookieHeader())
		if err != nil {
			// A failed check says nothing about the cookie, so do not mint a
			// new T3 session for it.
			return nil, sessionFailure("validate", state.Origin, fmt.Errorf("check T3 Code session: %w", err))
		}
		if valid {
			s.PID = state.PID
			c.savePersistedSessionLocked(s)
			return cloneSession(s), nil
		}
	}

	token, err := c.pairToken(ctx, home, state)
	if err != nil {
		return nil, sessionFailure("pair", state.Origin, err)
	}
	cookieName, cookieValue, err := c.exchangePairingToken(ctx, state.Origin, token)
	if err != nil {
		return nil, sessionFailure("exchange", state.Origin, err)
	}
	session := &Session{
		Origin:        state.Origin,
		EnvironmentID: desc.EnvironmentID,
		CookieName:    cookieName,
		CookieValue:   cookieValue,
		PID:           state.PID,
	}
	c.session = session
	c.savePersistedSessionLocked(session)
	return cloneSession(session), nil
}

// InvalidateSession forgets the cached session T3 Code rejected, in memory
// and on disk, so the next request validates or pairs again instead of
// reloading the rejected cookie.
func (c *Client) InvalidateSession(cookieValue string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.session == nil {
		c.loadPersistedSessionLocked()
	}
	if c.session != nil && (cookieValue == "" || c.session.CookieValue == cookieValue) {
		c.session = nil
		if c.sessionPath != "" {
			_ = os.Remove(c.sessionPath)
		}
	}
}

func cloneSession(s *Session) *Session {
	if s == nil {
		return nil
	}
	cp := *s
	return &cp
}

func (c *Client) loadPersistedSessionLocked() {
	if c.sessionPath == "" {
		return
	}
	data, err := os.ReadFile(c.sessionPath)
	if err != nil {
		return
	}
	var saved Session
	if json.Unmarshal(data, &saved) != nil {
		return
	}
	if saved.Origin == "" || saved.EnvironmentID == "" || saved.CookieName == "" || saved.CookieValue == "" {
		return
	}
	c.session = &saved
}

func (c *Client) savePersistedSessionLocked(session *Session) {
	if c.sessionPath == "" || session == nil {
		return
	}
	data, err := json.Marshal(session, json.Deterministic(true))
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(c.sessionPath), 0o700); err != nil {
		return
	}
	_ = atomicfile.WriteFile(c.sessionPath, data, atomicfile.WithPerm(0o600))
}

// RuntimePath is the server record Forge reads for local discovery.
func RuntimePath(home string) string {
	return filepath.Join(home, "userdata", "server-runtime.json")
}

func (c *Client) defaultReadRuntimeState(home string) (*RuntimeState, error) {
	path := RuntimePath(home)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, &SessionError{Step: "missing", Err: ErrServerUnavailable}
		}
		return nil, fmt.Errorf("read T3 Code runtime state: %w", err)
	}
	var state RuntimeState
	if err := json.Unmarshal(data, &state); err != nil {
		return nil, &SessionError{Step: "invalid", Err: fmt.Errorf("decode T3 Code runtime state: %w", err)}
	}
	if state.PID <= 0 || state.Port < 1 || state.Port > 65535 || !IsLoopbackOrigin(state.Origin) {
		// Malformed state does not show that the server is gone.
		return nil, &SessionError{Step: "invalid", Err: errors.New("T3 Code runtime state is malformed")}
	}
	state.Origin = strings.TrimRight(state.Origin, "/")
	if c.pidAliveFn != nil && !c.pidAliveFn(state.PID) {
		return nil, &SessionError{Step: "stopped", Origin: state.Origin, Err: ErrServerUnavailable}
	}
	return &state, nil
}

// IsLoopbackOrigin reports whether rawURL is a bare http(s) origin on
// localhost, 127.0.0.1, or ::1.
func IsLoopbackOrigin(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

func (c *Client) fetchDescriptor(ctx context.Context, origin string) (*EnvironmentDescriptor, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/.well-known/t3/environment", nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrServerUnavailable, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &SessionError{Step: "environment", Origin: origin, Status: resp.StatusCode, Err: fmt.Errorf("T3 Code environment probe returned HTTP %d", resp.StatusCode)}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read T3 Code environment descriptor: %w", err)
	}
	var desc EnvironmentDescriptor
	if err := json.Unmarshal(body, &desc); err != nil {
		return nil, fmt.Errorf("decode T3 Code environment descriptor: %w", err)
	}
	if strings.TrimSpace(desc.EnvironmentID) == "" {
		return nil, errors.New("T3 Code environment descriptor missing environmentId")
	}
	protocol := 1
	if desc.OrchestrationProtocolVersion != nil {
		protocol = *desc.OrchestrationProtocolVersion
	}
	if protocol != supportedProtocolVersion {
		return nil, fmt.Errorf("%w (got %d)", ErrUnsupportedProtocol, protocol)
	}
	return &desc, nil
}

func (c *Client) validateSession(ctx context.Context, origin, cookieHeader string) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/api/auth/session", nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Cookie", cookieHeader)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	// T3 Code answers {"authenticated":false} for a cookie it does not know.
	// A 403 is a refusal, not a sign that pairing again would help.
	if resp.StatusCode == http.StatusUnauthorized {
		return false, nil
	}
	if resp.StatusCode != http.StatusOK {
		return false, &SessionError{Step: "validate", Origin: origin, Status: resp.StatusCode, Err: fmt.Errorf("T3 Code session check returned HTTP %d", resp.StatusCode)}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return false, err
	}
	var reply struct {
		Authenticated bool `json:"authenticated"`
	}
	if err := json.Unmarshal(body, &reply); err != nil {
		return false, err
	}
	return reply.Authenticated, nil
}

func (c *Client) defaultMintPairToken(
	ctx context.Context,
	home string,
	state *RuntimeState,
) (string, error) {
	bin, _ := resolveT3Binary(home, state)
	if bin == "" {
		return "", ErrCLIUnavailable
	}
	pairCtx, cancel := context.WithTimeout(ctx, pairTimeout)
	defer cancel()
	args := []string{"pair", "--ttl", "5m", "--label", pairLabel}
	if home != "" {
		args = append(args, "--base-dir", home)
	}
	cmd := CLICommand(pairCtx, bin, args...)
	// Only stderr goes into the error: stdout carries the pairing token.
	output, err := cmd.Output()
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return "", ErrCLIUnavailable
		}
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			if detail := strings.TrimSpace(string(exitErr.Stderr)); detail != "" {
				return "", fmt.Errorf("t3 pair failed: %s", detail)
			}
		}
		return "", fmt.Errorf("t3 pair failed: %w", err)
	}
	token := ParsePairToken(string(output))
	if token == "" {
		return "", errors.New("t3 pair did not return a token")
	}
	return token, nil
}

// ParsePairToken extracts the pairing token from `t3 pair` output.
func ParsePairToken(output string) string {
	for line := range strings.SplitSeq(output, "\n") {
		line = strings.TrimSpace(line)
		_, after, ok := strings.Cut(line, "Token:")
		if !ok {
			continue
		}
		if token := strings.TrimSpace(after); token != "" {
			return token
		}
	}
	return ""
}

func resolveT3Binary(home string, state *RuntimeState) (string, []string) {
	var searched []string
	check := func(path string) bool {
		searched = append(searched, path)
		return isExecutable(path)
	}
	if state != nil {
		ver := strings.TrimSpace(state.ServerVersion)
		if ver != "" && safeVersionRE.MatchString(ver) && !strings.Contains(ver, "..") {
			candidate := filepath.Join(home, "runtime", "versions", ver, "t3")
			if runtime.GOOS == "windows" && check(candidate+".exe") {
				return candidate + ".exe", nil
			}
			if check(candidate) {
				return candidate, nil
			}
		}
		if runtime.GOOS == "linux" && state.PID > 0 {
			if target, err := filepath.EvalSymlinks(fmt.Sprintf("/proc/%d/exe", state.PID)); err == nil {
				if filepath.Base(target) == "t3" && check(target) {
					return target, nil
				}
			}
		}
	}
	// The desktop app writes its bundled CLI launcher outside the daemon's PATH.
	launcher := filepath.Join(home, "bin", "t3")
	if runtime.GOOS == "windows" {
		launcher += ".cmd"
	}
	if check(launcher) {
		return launcher, nil
	}
	if resolved, err := pathenv.LookPath("t3"); err == nil {
		return resolved, nil
	}
	// install.ps1 only updates PATH for the installing shell.
	if runtime.GOOS == "windows" {
		if profile, err := os.UserHomeDir(); err == nil {
			if shim := filepath.Join(profile, ".local", "bin", "t3.cmd"); check(shim) {
				return shim, nil
			}
		}
	}
	return "", searched
}

func isExecutable(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	if runtime.GOOS == "windows" {
		return true
	}
	return info.Mode()&0o111 != 0
}

func (c *Client) exchangePairingToken(
	ctx context.Context,
	origin string,
	token string,
) (string, string, error) {
	payload, err := json.Marshal(map[string]string{"credential": token})
	if err != nil {
		return "", "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+"/api/auth/browser-session", bytes.NewReader(payload))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("exchange T3 Code pairing token: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", "", &SessionError{Step: "exchange", Origin: origin, Status: resp.StatusCode, Err: fmt.Errorf("T3 Code rejected pairing token (HTTP %d)", resp.StatusCode)}
	}
	cookies := resp.Cookies()
	for _, cookie := range cookies {
		if strings.HasPrefix(cookie.Name, "t3_session") && cookie.Value != "" {
			return cookie.Name, cookie.Value, nil
		}
	}
	for _, cookie := range cookies {
		if cookie.Name != "" && cookie.Value != "" {
			return cookie.Name, cookie.Value, nil
		}
	}
	return "", "", errors.New("T3 Code did not issue a session cookie")
}

type t3ProjectRepositoryIdentity struct {
	CanonicalKey string `json:"canonicalKey,omitempty"`
	Owner        string `json:"owner,omitempty"`
	Name         string `json:"name,omitempty"`
	Locator      *struct {
		RemoteURL string `json:"remoteUrl,omitempty"`
	} `json:"locator,omitempty"`
	// Origin is the project's origin remote when it differs from the remote
	// T3 Code keys the project by, as in a fork with an upstream remote.
	Origin *struct {
		CanonicalKey string `json:"canonicalKey,omitempty"`
		RemoteURL    string `json:"remoteUrl,omitempty"`
	} `json:"origin,omitempty"`
}

type t3Project struct {
	ID                    string                       `json:"id"`
	Title                 string                       `json:"title"`
	WorkspaceRoot         string                       `json:"workspaceRoot"`
	DeletedAt             *string                      `json:"deletedAt,omitempty"`
	ArchivedAt            *string                      `json:"archivedAt,omitempty"`
	RepositoryIdentity    *t3ProjectRepositoryIdentity `json:"repositoryIdentity,omitempty"`
	DefaultModelSelection *ModelSelection              `json:"defaultModelSelection,omitempty"`
}

// t3TemporaryBranch matches the branch names T3 Code v0.1.13 makes for its
// own worktrees (isTemporaryWorktreeBranch in packages/shared/src/git.ts).
var t3TemporaryBranch = regexp.MustCompile(
	`^(?:t3[-/][0-9a-f]{8}|t3code(?:[-/][0-9a-f]{8}|/[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}))$`,
)

// PreparedLaunch is a launch ready to send: T3 Code's session, project,
// model, and runtime mode are resolved. The thread uses T3 Code's
// existing_worktree strategy, so it works in Forge's worktree instead of a
// new checkout.
type PreparedLaunch struct {
	EnvironmentID string
	ProjectID     string
	threadID      string
	session       *Session
	payload       map[string]any
}

// PrepareLaunch resolves everything a launch needs from T3 Code without
// starting anything, so callers can record the thread before sending it.
func (c *Client) PrepareLaunch(ctx context.Context, req LaunchThreadRequest) (*PreparedLaunch, error) {
	worktreePath := strings.TrimSpace(req.WorktreePath)
	if worktreePath == "" {
		return nil, errors.New("worktree path is required to launch a T3 Code thread")
	}
	if strings.TrimSpace(req.ThreadID) == "" {
		return nil, errors.New("thread id is required to launch a T3 Code thread")
	}
	// Launching is rare, so confirm the session with T3 instead of trusting
	// the cache.
	session, err := c.revalidateOrPair(ctx, false)
	if err != nil {
		return nil, err
	}
	project, err := c.resolveOrCreateProject(ctx, session, req)
	if err != nil {
		return nil, err
	}
	modelSelection, runtimeMode, err := c.newThreadDefaults(ctx, session, project)
	if err != nil {
		return nil, err
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = filepath.Base(worktreePath)
	}
	strategy := map[string]any{
		"type":         "existing_worktree",
		"worktreePath": worktreePath,
	}
	// T3 Code records the branch and looks up its pull request by it, so it
	// is the branch checked out now, or none when HEAD is detached. T3 Code
	// renames a branch it takes for its own temporary one when the launch
	// carries a prompt, so such a name is left out then.
	branch := gitCurrentBranch(ctx, worktreePath)
	wouldRename := strings.TrimSpace(req.InitialMessage) != "" && t3TemporaryBranch.MatchString(strings.ToLower(branch))
	if branch != "" && !wouldRename {
		strategy["branch"] = branch
	}
	commandID := req.CommandID
	if commandID == "" {
		commandID = uuid.NewV4().String()
	}
	payload := map[string]any{
		"commandId":         commandID,
		"threadId":          req.ThreadID,
		"projectId":         project.ID,
		"title":             title,
		"modelSelection":    modelSelection,
		"runtimeMode":       runtimeMode,
		"interactionMode":   "default",
		"workspaceStrategy": strategy,
	}
	if strings.TrimSpace(req.InitialMessage) != "" {
		payload["initialMessage"] = map[string]any{
			"text":        req.InitialMessage,
			"attachments": []any{},
		}
	}
	return &PreparedLaunch{
		EnvironmentID: session.EnvironmentID,
		ProjectID:     project.ID,
		threadID:      req.ThreadID,
		session:       session,
		payload:       payload,
	}, nil
}

// SendLaunch asks T3 Code to start a prepared thread. If no reply arrives,
// it resends the same command once: T3 Code replays a command it already
// accepted. A launch T3 Code answers with a failure is not resent, because
// T3 Code may have started the thread before failing.
func (c *Client) SendLaunch(ctx context.Context, launch *PreparedLaunch) error {
	var reply struct {
		ThreadID string `json:"threadId"`
	}
	err := c.callWSRPC(ctx, launch.session, "orchestration.launchThread", launch.payload, &reply)
	neverSent := errors.Is(err, errRPCNotSent)
	if _, answered := errors.AsType[*RPCFailureError](err); err != nil && !answered && ctx.Err() == nil {
		err = c.callWSRPC(ctx, launch.session, "orchestration.launchThread", launch.payload, &reply)
		neverSent = neverSent && errors.Is(err, errRPCNotSent)
	}
	if rpcErr, ok := errors.AsType[*RPCFailureError](err); ok {
		return fmt.Errorf("%w: %w", ErrLaunchFailed, rpcErr)
	}
	if neverSent {
		return fmt.Errorf("%w: %w", ErrLaunchNotSent, err)
	}
	if err != nil {
		return fmt.Errorf("launch T3 Code thread: %w", err)
	}
	// T3 Code starts the thread under the id Forge chose. Any other id would
	// leave Forge tracking a thread that does not exist.
	if reply.ThreadID != launch.threadID {
		return fmt.Errorf("T3 Code started thread %q instead of %q", reply.ThreadID, launch.threadID)
	}
	return nil
}

// StopThread interrupts the thread's running turn and holds its queue, so a
// queued follow-up does not start, and stops its delegated tasks. This is
// T3 Code's own Stop.
func (c *Client) StopThread(ctx context.Context, threadID string) error {
	return c.dispatch(ctx, map[string]any{
		"type":      "thread.stop",
		"commandId": uuid.NewV4().String(),
		"threadId":  threadID,
	}, "stop T3 Code thread")
}

// ForceStopThread kills the thread's agent processes when its agent ignores
// Stop, keeping the thread's history. It fails while T3 Code is still tearing
// the agent down, because the agent may still be running.
func (c *Client) ForceStopThread(ctx context.Context, threadID string) error {
	session, err := c.revalidateOrPair(ctx, false)
	if err != nil {
		return err
	}
	var result struct {
		Outcome string `json:"outcome"`
	}
	if err := c.callWSRPC(ctx, session, "orchestration.forceStopThread", map[string]any{"threadId": threadID}, &result); err != nil {
		return fmt.Errorf("force-stop T3 Code thread: %w", err)
	}
	if result.Outcome == "releasing" {
		return ErrStillStopping
	}
	return nil
}

// SettleThread marks threadID settled in T3 Code, which keeps the thread and
// its history. T3 Code refuses while the thread runs or has a queued message.
func (c *Client) SettleThread(ctx context.Context, threadID string) error {
	return c.dispatch(ctx, map[string]any{
		"type":      "thread.settle",
		"commandId": uuid.NewV4().String(),
		"threadId":  threadID,
	}, "settle T3 Code thread")
}

// ManagedWorktreePath returns an unused folder in T3 Code's own worktrees
// folder for the threads of fromPath, a worktree that is gone, on branch. The
// folder is not created: T3 Code checks the thread's branch out there when the
// thread's next turn starts, as it does for worktrees it removed itself
// (restoreMissingWorktree in T3 Code). T3 Code does that only for
// <home>/worktrees/<repo>/<name> paths and runs `git worktree add` from the
// thread's project folder, so a project inside fromPath is refused.
func (c *Client) ManagedWorktreePath(ctx context.Context, projectID, fromPath, branch string) (string, error) {
	session, err := c.revalidateOrPair(ctx, false)
	if err != nil {
		return "", err
	}
	projects, err := c.listProjects(ctx, session)
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(projects, func(p t3Project) bool { return p.ID == projectID && p.DeletedAt == nil })
	if i < 0 {
		return "", fmt.Errorf("T3 Code has no project %q", projectID)
	}
	root := canonicalPath(projects[i].WorkspaceRoot)
	if root == "" || pathContains(canonicalPath(fromPath), root) {
		return "", fmt.Errorf("T3 Code project folder %q went with the worktree", projects[i].WorkspaceRoot)
	}
	home, err := filepath.Abs(c.Home())
	if err != nil {
		return "", err
	}
	// Named like T3 Code's own worktrees: a short branch prefix and a hash.
	// The prefix flattens and cuts the branch, so the hash takes the whole
	// branch: two branches that share a prefix must not share a folder.
	prefix := textcut.PrefixBytes(strings.ReplaceAll(branch, "/", "-"), 23)
	sum := sha256.Sum256([]byte(filepath.Clean(fromPath) + "\x00" + branch))
	name := hex.EncodeToString(sum[:8])
	if prefix != "" { // the branch's first character alone can be over the cut
		name = prefix + "-" + name
	}
	base := filepath.Join(home, "worktrees", filepath.Base(root), name)
	target := base
	for n := 2; ; n++ {
		_, err := os.Lstat(target)
		if errors.Is(err, os.ErrNotExist) {
			return target, nil
		}
		if err != nil {
			return "", fmt.Errorf("check T3 Code worktree folder: %w", err)
		}
		target = fmt.Sprintf("%s-%d", base, n)
	}
}

// MoveThreadWorktree points a thread at toPath on branch, while it still uses
// fromPath and branch.
func (c *Client) MoveThreadWorktree(ctx context.Context, threadID, fromPath, toPath, branch string) error {
	return c.dispatch(ctx, map[string]any{
		"type":                 "thread.metadata.update",
		"commandId":            uuid.NewV4().String(),
		"threadId":             threadID,
		"worktreePath":         toPath,
		"branch":               branch,
		"expectedWorktreePath": fromPath,
		"expectedBranch":       branch,
	}, "move T3 Code thread to a T3 Code worktree")
}

func (c *Client) dispatch(ctx context.Context, command map[string]any, action string) error {
	session, err := c.revalidateOrPair(ctx, false)
	if err != nil {
		return err
	}
	if err := c.callWSRPC(ctx, session, "orchestration.dispatchCommand", command, nil); err != nil {
		return fmt.Errorf("%s: %w", action, err)
	}
	return nil
}

// t3ProjectOverride is one project's entry in T3 Code's settings. The model
// stays raw because a stored null is an override, unlike an absent key.
type t3ProjectOverride struct {
	DefaultModelSelection jsontext.Value              `json:"defaultModelSelection"`
	DefaultRuntimeMode    string                      `json:"defaultRuntimeMode"`
	ProviderInstances     map[string]t3ProviderToggle `json:"providerInstances"`
}

type t3ProviderToggle struct {
	Enabled *bool `json:"enabled"`
}

type t3Settings struct {
	DefaultModelSelection    *ModelSelection              `json:"defaultModelSelection"`
	DefaultRuntimeMode       string                       `json:"defaultRuntimeMode"`
	ProjectSettingsFolded    bool                         `json:"projectSettingsFolded"`
	ProjectSettingsOverrides map[string]t3ProjectOverride `json:"projectSettingsOverrides"`
	ProviderInstances        map[string]struct {
		Driver  string           `json:"driver"`
		Enabled *bool            `json:"enabled"`
		Config  t3InstanceConfig `json:"config"`
	} `json:"providerInstances"`
	ProviderModelPreferences map[string]struct {
		HiddenModels []string `json:"hiddenModels"`
	} `json:"providerModelPreferences"`
}

// t3InstanceConfig is the part of a provider instance's driver config Forge
// reads. T3 Code stores the config as any JSON value and ignores fields of
// the wrong type, so this does too instead of failing the whole settings
// read.
type t3InstanceConfig struct {
	Enabled      *bool
	CustomModels []jsontext.Value
}

func (c *t3InstanceConfig) UnmarshalJSON(data []byte) error {
	// A config that is not an object has none of these fields.
	var fields map[string]jsontext.Value
	_ = json.Unmarshal(data, &fields)
	// A null "enabled" leaves the setting unspecified, as in T3 Code.
	if raw, ok := fields["enabled"]; ok {
		var enabled *bool
		if json.Unmarshal(raw, &enabled) == nil {
			c.Enabled = enabled
		}
	}
	if raw, ok := fields["customModels"]; ok {
		_ = json.Unmarshal(raw, &c.CustomModels)
	}
	return nil
}

// t3DefaultDisabledDrivers and t3DefaultEnabledInstances are T3 Code
// v0.1.13's defaults for provider instances the user has not configured
// (packages/contracts/src/settings.ts).
var (
	t3DefaultDisabledDrivers  = []string{"cursor", "grok", "fx", "kiro", "muse", "pi", "opencode", "antigravity"}
	t3DefaultEnabledInstances = []string{"codex", "claudeAgent"}
)

// providerEnabled reports whether projectID may use a provider instance, as
// T3 Code's resolveProjectProviderInstanceEnabled does: the project's
// setting, then the machine's configuration of the instance, then T3 Code's
// default for an instance nobody configured.
func (s *t3Settings) providerEnabled(projectID, instanceID string) bool {
	if enabled := s.ProjectSettingsOverrides[projectID].ProviderInstances[instanceID].Enabled; enabled != nil {
		return *enabled
	}
	instance, ok := s.ProviderInstances[instanceID]
	if !ok {
		return slices.Contains(t3DefaultEnabledInstances, instanceID)
	}
	switch {
	case instance.Enabled != nil && !*instance.Enabled, instance.Config.Enabled != nil && !*instance.Config.Enabled:
		return false
	case instance.Enabled != nil || instance.Config.Enabled != nil:
		return true
	}
	return !slices.Contains(t3DefaultDisabledDrivers, instance.Driver)
}

// modelHidden reports whether the user hid model in T3 Code's model picker.
// Custom models stay visible.
func (s *t3Settings) modelHidden(selection *ModelSelection) bool {
	if !slices.Contains(s.ProviderModelPreferences[selection.InstanceID].HiddenModels, selection.Model) {
		return false
	}
	for _, raw := range s.ProviderInstances[selection.InstanceID].Config.CustomModels {
		var slug string
		if json.Unmarshal(raw, &slug) != nil {
			var entry struct {
				Slug string `json:"slug"`
			}
			_ = json.Unmarshal(raw, &entry)
			slug = entry.Slug
		}
		if strings.TrimSpace(slug) == selection.Model {
			return false
		}
	}
	return true
}

// projectDefaultModel returns the model T3 Code's resolveProjectSettings gives
// project: a stored project override, including a stored null, wins, then
// the project's legacy model until T3 Code folds it into the overrides, then
// the user's default. An override for a disabled provider or a hidden model
// is skipped.
func (s *t3Settings) projectDefaultModel(project *t3Project) *ModelSelection {
	override, hasOverride := s.ProjectSettingsOverrides[project.ID].DefaultModelSelection, false
	var selection *ModelSelection
	if len(override) > 0 {
		hasOverride = json.Unmarshal(override, &selection) == nil
	}
	if !hasOverride && !s.ProjectSettingsFolded && project.DefaultModelSelection != nil {
		selection, hasOverride = project.DefaultModelSelection, true
	}
	if hasOverride && (selection == nil || (s.providerEnabled(project.ID, selection.InstanceID) && !s.modelHidden(selection))) {
		return selection
	}
	// T3 Code would offer a user default on a disabled provider and then
	// refuse to run it; Forge passes it over for one that can run.
	if d := s.DefaultModelSelection; d != nil && s.providerEnabled(project.ID, d.InstanceID) {
		return d
	}
	return nil
}

// newThreadDefaults returns the model and runtime mode T3 Code's composer
// gives a new thread in project: the project's default model, else the first
// provider the project may use. T3 Code's fallback model applies only when
// the default's usage limit runs out, which Forge does not track.
func (c *Client) newThreadDefaults(ctx context.Context, session *Session, project *t3Project) (*ModelSelection, string, error) {
	var settings t3Settings
	if err := c.callWSRPC(ctx, session, "server.getSettings", map[string]any{}, &settings); err != nil {
		return nil, "", fmt.Errorf("read T3 Code settings: %w", err)
	}
	runtimeMode := strings.TrimSpace(settings.ProjectSettingsOverrides[project.ID].DefaultRuntimeMode)
	if runtimeMode == "" {
		runtimeMode = strings.TrimSpace(settings.DefaultRuntimeMode)
	}
	if runtimeMode == "" {
		return nil, "", errors.New("T3 Code settings have no default runtime mode")
	}
	if model := settings.projectDefaultModel(project); model != nil && strings.TrimSpace(model.InstanceID) != "" && strings.TrimSpace(model.Model) != "" {
		return model, runtimeMode, nil
	}
	model, err := c.defaultModelSelection(ctx, session, func(instanceID string) bool {
		return settings.providerEnabled(project.ID, instanceID)
	})
	if err != nil {
		return nil, "", err
	}
	return model, runtimeMode, nil
}

func (c *Client) listProjects(ctx context.Context, session *Session) ([]t3Project, error) {
	endpoint, err := url.JoinPath(session.Origin, "api", "projects")
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Cookie", session.CookieHeader())
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("list T3 Code projects: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("list T3 Code projects returned HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	var snapshot struct {
		Projects []t3Project `json:"projects"`
	}
	if err := json.Unmarshal(body, &snapshot); err != nil {
		return nil, fmt.Errorf("decode T3 Code projects: %w", err)
	}
	return snapshot.Projects, nil
}

func (c *Client) resolveOrCreateProject(
	ctx context.Context,
	session *Session,
	req LaunchThreadRequest,
) (*t3Project, error) {
	projects, err := c.listProjects(ctx, session)
	if err != nil {
		return nil, err
	}
	targetReal := canonicalPath(req.WorktreePath)
	// T3 Code prefers an active project to an archived one, so archived
	// projects are tried only when no active project fits.
	var active, archived []*t3Project
	for i := range projects {
		switch proj := &projects[i]; {
		case proj.DeletedAt != nil:
		case proj.ArchivedAt == nil:
			active = append(active, proj)
		default:
			archived = append(archived, proj)
		}
	}
	targetRemote := normalizeGitRemote(gitOriginURL(ctx, req.WorktreePath))
	if targetRemote == "" && req.PlatformHost != "" && req.RepoOwner != "" && req.RepoName != "" {
		targetRemote = strings.ToLower(req.PlatformHost + "/" + req.RepoOwner + "/" + req.RepoName)
	}
	for _, group := range [][]*t3Project{active, archived} {
		if proj := matchProject(ctx, group, targetReal, targetRemote); proj != nil {
			return c.unarchiveProject(ctx, session, proj)
		}
	}
	// Register this worktree so launching never dead-ends when the
	// repository has never been added to T3 Code.
	title := strings.TrimSpace(req.RepoName)
	if title == "" {
		title = filepath.Base(req.WorktreePath)
	}
	if req.RepoOwner != "" && req.RepoName != "" {
		title = req.RepoOwner + "/" + req.RepoName
	}
	return c.createProject(ctx, session, title, req.WorktreePath)
}

// t3SSHHostAliases are the SSH hosts T3 Code v0.1.13 keys under their
// forge's web host: GitLab's SSH over port 443 and Bitbucket Cloud's SSH
// hosts.
var t3SSHHostAliases = map[string]string{
	"altssh.gitlab.com":    "gitlab.com",
	"ssh.bitbucket.org":    "bitbucket.org",
	"altssh.bitbucket.org": "bitbucket.org",
}

// identityMatches reports whether a project's repository identity names
// targetRemote, and whether it names any repository at all. Forge uses
// T3 Code's own identity: its canonical key, which has no port and resolves
// SSH host aliases, so remotes T3 Code treats as one repository share a
// project. The project's configured remote also matches as written.
func identityMatches(proj *t3Project, targetRemote string) (match, known bool) {
	id := proj.RepositoryIdentity
	if id == nil {
		return false, false
	}
	// Forge names a worktree's repository by its origin remote, so compare
	// it with the project's origin. T3 Code records that separately only
	// when it differs from the remote the project is keyed by.
	remote, key := "", id.CanonicalKey
	if id.Locator != nil {
		remote = id.Locator.RemoteURL
	}
	if id.Origin != nil {
		remote, key = id.Origin.RemoteURL, id.Origin.CanonicalKey
	}
	// The same configured remote matches even when it is an SSH host alias
	// that Forge, unlike T3 Code, does not resolve.
	if remote := normalizeGitRemote(remote); remote != "" {
		if remote == targetRemote {
			return true, true
		}
		known = true
	}
	if key := normalizeGitRemote(key); strings.Contains(key, "/") {
		host, path := splitRemote(targetRemote)
		if alias, ok := t3SSHHostAliases[host]; ok {
			host = alias
		}
		return host != "" && key == host+"/"+path, true
	}
	return false, known
}

// projectMatchesRemote compares host-qualified repository identities.
// Owner and name alone never match, because the same owner/name can exist on
// another host.
func projectMatchesRemote(ctx context.Context, proj *t3Project, targetRemote string) bool {
	if match, known := identityMatches(proj, targetRemote); known {
		return match
	}
	if proj.WorkspaceRoot == "" {
		return false
	}
	return normalizeGitRemote(gitOriginURL(ctx, proj.WorkspaceRoot)) == targetRemote
}

// matchProject picks the project a worktree belongs to: one rooted at the
// worktree, then one for the same repository on the same host, so threads
// for Forge worktrees appear under the user's repository project instead of
// one new project per worktree, then the deepest project whose root
// contains the worktree, unless it names another repository.
func matchProject(ctx context.Context, projects []*t3Project, targetReal, targetRemote string) *t3Project {
	for _, proj := range projects {
		if root := canonicalPath(proj.WorkspaceRoot); root != "" && root == targetReal {
			return proj
		}
	}
	if targetRemote != "" {
		for _, proj := range projects {
			if projectMatchesRemote(ctx, proj, targetRemote) {
				return proj
			}
		}
	}
	var best *t3Project
	for _, proj := range projects {
		root := canonicalPath(proj.WorkspaceRoot)
		if root == "" || !pathContains(root, targetReal) || (best != nil && len(root) <= len(canonicalPath(best.WorkspaceRoot))) {
			continue
		}
		if targetRemote != "" && projectNamesOtherRepository(ctx, proj, targetRemote) {
			continue
		}
		best = proj
	}
	return best
}

// projectNamesOtherRepository reports whether a project is known to be for
// a repository other than targetRemote: by T3 Code's identity, or, when T3
// Code has none yet, by the git origin of the project's folder.
func projectNamesOtherRepository(ctx context.Context, proj *t3Project, targetRemote string) bool {
	if match, known := identityMatches(proj, targetRemote); known {
		return !match
	}
	if proj.WorkspaceRoot == "" {
		return false
	}
	origin := normalizeGitRemote(gitOriginURL(ctx, proj.WorkspaceRoot))
	return origin != "" && origin != targetRemote
}

// splitRemote splits a normalizeGitRemote result into its host, without a
// port, and its path.
func splitRemote(remote string) (host, path string) {
	authority, path, ok := strings.Cut(remote, "/")
	if !ok || path == "" {
		return "", ""
	}
	if strings.HasPrefix(authority, "[") {
		// A bracketed IPv6 host holds colons, so the port follows "]".
		end := strings.IndexByte(authority, ']')
		if end < 0 {
			return "", ""
		}
		return authority[:end+1], path
	}
	host, _, _ = strings.Cut(authority, ":")
	return host, path
}

func (c *Client) createProject(
	ctx context.Context,
	session *Session,
	title string,
	workspaceRoot string,
) (*t3Project, error) {
	body, err := c.mutateProject(ctx, session, map[string]any{
		"type":          "project.create",
		"commandId":     uuid.NewV4().String(),
		"projectId":     uuid.NewV4().String(),
		"title":         title,
		"workspaceRoot": workspaceRoot,
	})
	if err != nil {
		return nil, fmt.Errorf("create T3 Code project: %w", err)
	}
	var created t3Project
	if err := json.Unmarshal(body, &created); err != nil {
		return nil, fmt.Errorf("decode created T3 Code project: %w", err)
	}
	if strings.TrimSpace(created.ID) == "" {
		return nil, errors.New("T3 Code did not return the created project's id")
	}
	return &created, nil
}

// unarchiveProject brings back an archived project a new thread goes into,
// as T3 Code does when a folder is opened again, so the thread does not
// land out of sight. A failure leaves the project archived but still usable.
func (c *Client) unarchiveProject(ctx context.Context, session *Session, proj *t3Project) (*t3Project, error) {
	if proj.ArchivedAt == nil {
		return proj, nil
	}
	if _, err := c.mutateProject(ctx, session, map[string]any{
		"type":      "project.update",
		"commandId": uuid.NewV4().String(),
		"projectId": proj.ID,
		"archived":  false,
	}); err != nil {
		slog.Warn("unarchive T3 Code project", "project_id", proj.ID, "err", err)
	}
	return proj, nil
}

// mutateProject sends one project command to T3 Code and returns its reply.
func (c *Client) mutateProject(ctx context.Context, session *Session, command map[string]any) ([]byte, error) {
	payload, err := json.Marshal(command)
	if err != nil {
		return nil, err
	}
	endpoint, err := url.JoinPath(session.Origin, "api", "projects", "mutate")
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Cookie", session.CookieHeader())
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("T3 Code returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return body, nil
}

type t3ProviderModel struct {
	Slug        string `json:"slug"`
	IsDefault   bool   `json:"isDefault"`
	IsCustom    bool   `json:"isCustom"`
	SubProvider string `json:"subProvider"`
}

// defaultModelSelection picks the model T3 Code's composer gives a project
// with no default model (resolveProjectDefaultProviderModelSelection): the
// first provider group, then all providers, each taking a ready provider
// before any other usable one. enabled reports whether the project may use
// a provider instance; the provider list's own flag also counts instances
// another project enabled.
func (c *Client) defaultModelSelection(ctx context.Context, session *Session, enabled func(string) bool) (*ModelSelection, error) {
	type provider struct {
		InstanceID   string            `json:"instanceId"`
		Driver       string            `json:"driver"`
		Enabled      bool              `json:"enabled"`
		Status       string            `json:"status"`
		Availability string            `json:"availability"`
		Models       []t3ProviderModel `json:"models"`
		SubProviders []struct {
			Name              string  `json:"name"`
			UnavailableReason *string `json:"unavailableReason"`
		} `json:"subProviders"`
	}
	var cfg struct {
		Providers []provider `json:"providers"`
	}
	if err := c.callWSRPC(ctx, session, "server.getConfig", map[string]any{}, &cfg); err != nil {
		return nil, fmt.Errorf("read T3 Code providers: %w", err)
	}
	// Picker order: providers grouped by driver in the order T3 Code lists
	// them, each driver's default instance (named after the driver) first.
	var order []string
	groups := map[string][]provider{}
	for _, p := range cfg.Providers {
		if strings.TrimSpace(p.InstanceID) == "" {
			continue
		}
		p.Enabled = enabled(p.InstanceID)
		if _, ok := groups[p.Driver]; !ok {
			order = append(order, p.Driver)
		}
		if p.InstanceID == p.Driver {
			groups[p.Driver] = append([]provider{p}, groups[p.Driver]...)
		} else {
			groups[p.Driver] = append(groups[p.Driver], p)
		}
	}
	var entries []provider
	for _, driver := range order {
		entries = append(entries, groups[driver]...)
	}
	usable := func(p provider) bool { return p.Enabled && p.Availability != "unavailable" }
	// isProviderInstanceHealthy: ready, or a warning that still offers a
	// model from a sub-provider with no problem of its own.
	healthy := func(p provider) bool {
		if p.Status == "ready" {
			return true
		}
		if p.Status != "warning" {
			return false
		}
		for _, sub := range p.SubProviders {
			if sub.UnavailableReason != nil {
				continue
			}
			for _, m := range p.Models {
				if m.SubProvider != "" && m.SubProvider == sub.Name {
					return true
				}
			}
		}
		return false
	}
	// getDefaultProviderInstanceModel: the built-in default, then the first
	// built-in model, then the first model of any kind. T3 Code falls back
	// to a built-in model name for a provider that lists none; Forge has no
	// copy of those names, so it skips such a provider instead.
	pickModel := func(p provider) string {
		for _, want := range []func(t3ProviderModel) bool{
			func(m t3ProviderModel) bool { return m.IsDefault && !m.IsCustom },
			func(m t3ProviderModel) bool { return !m.IsCustom },
			func(t3ProviderModel) bool { return true },
		} {
			for _, m := range p.Models {
				if want(m) && strings.TrimSpace(m.Slug) != "" {
					return m.Slug
				}
			}
		}
		return ""
	}
	choose := func(candidates []provider) *ModelSelection {
		for _, first := range []bool{true, false} {
			for _, p := range candidates {
				eligible := usable(p) && (healthy(p) || (!first && p.Status != "error"))
				if model := pickModel(p); eligible && model != "" {
					return &ModelSelection{InstanceID: p.InstanceID, Model: model}
				}
			}
		}
		return nil
	}
	if len(entries) > 0 {
		if selection := choose(groups[entries[0].Driver]); selection != nil {
			return selection, nil
		}
	}
	if selection := choose(entries); selection != nil {
		return selection, nil
	}
	return nil, errors.New("T3 Code has no enabled provider with a model to start a thread with")
}

// WebSocketURL builds ws(s)://<origin>/ws?orchestrationProtocol=2 for a loopback origin.
func WebSocketURL(origin string) (string, error) {
	u, err := url.Parse(origin)
	if err != nil {
		return "", err
	}
	switch strings.ToLower(u.Scheme) {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	default:
		return "", fmt.Errorf("unsupported T3 Code scheme %q", u.Scheme)
	}
	u.Path = "/ws"
	q := u.Query()
	q.Set("orchestrationProtocol", strconv.Itoa(supportedProtocolVersion))
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func (c *Client) startWSRPC(ctx context.Context, session *Session, tag string, payload any) (*websocket.Conn, string, error) {
	wsURL, err := WebSocketURL(session.Origin)
	if err != nil {
		return nil, "", err
	}
	headers := http.Header{}
	headers.Set("Cookie", session.CookieHeader())
	headers.Set("Origin", session.Origin)
	conn, wsResp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPClient: c.httpClient,
		HTTPHeader: headers,
	})
	if wsResp != nil && wsResp.StatusCode == http.StatusUnauthorized {
		c.InvalidateSession(session.CookieValue)
	}
	if wsResp != nil && wsResp.Body != nil {
		_ = wsResp.Body.Close()
	}
	if err != nil {
		return nil, "", fmt.Errorf("%w: dial T3 Code websocket: %w", errRPCNotSent, err)
	}

	reqID := uuid.NewV4().String()
	frame, err := json.Marshal(map[string]any{
		"_tag":    "Request",
		"id":      reqID,
		"tag":     tag,
		"payload": payload,
		"headers": []any{},
	})
	if err != nil {
		_ = conn.CloseNow()
		return nil, "", err
	}
	if err := conn.Write(ctx, websocket.MessageText, frame); err != nil {
		_ = conn.CloseNow()
		return nil, "", fmt.Errorf("send T3 Code RPC %s: %w", tag, err)
	}

	return conn, reqID, nil
}

func (c *Client) callWSRPC(
	ctx context.Context,
	session *Session,
	tag string,
	payload any,
	dest any,
) error {
	rpcCtx, cancel := context.WithTimeout(ctx, rpcTimeout)
	defer cancel()
	conn, reqID, err := c.startWSRPC(rpcCtx, session, tag, payload)
	if err != nil {
		return err
	}
	defer func() { _ = conn.CloseNow() }()
	conn.SetReadLimit(16 << 20)

	for {
		_, raw, err := conn.Read(rpcCtx)
		if err != nil {
			return fmt.Errorf("read T3 Code RPC %s response: %w", tag, err)
		}
		var env struct {
			Tag       string `json:"_tag"`
			RequestID string `json:"requestId"`
			Exit      *struct {
				Tag   string         `json:"_tag"`
				Value jsontext.Value `json:"value"`
				Cause jsontext.Value `json:"cause"`
			} `json:"exit"`
		}
		if json.Unmarshal(raw, &env) != nil {
			continue
		}
		if env.Tag != "Exit" || env.RequestID != reqID {
			continue
		}
		if env.Exit == nil {
			return fmt.Errorf("T3 Code RPC %s returned empty exit", tag)
		}
		if env.Exit.Tag != "Success" {
			return &RPCFailureError{Tag: tag, Cause: string(env.Exit.Cause)}
		}
		if dest == nil {
			_ = conn.Close(websocket.StatusNormalClosure, "done")
			return nil
		}
		if err := json.Unmarshal(env.Exit.Value, dest); err != nil {
			return fmt.Errorf("decode T3 Code RPC %s value: %w", tag, err)
		}
		_ = conn.Close(websocket.StatusNormalClosure, "done")
		return nil
	}
}

func canonicalPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		p = resolved
	}
	return filepath.Clean(p)
}

func pathContains(root, candidate string) bool {
	rel, err := filepath.Rel(root, candidate)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel))
}

func gitCurrentBranch(ctx context.Context, dir string) string {
	gitCtx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	out, err := procutil.CommandContext(gitCtx, "git", "-C", dir, "branch", "--show-current").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func gitOriginURL(ctx context.Context, dir string) string {
	if strings.TrimSpace(dir) == "" {
		return ""
	}
	gitCtx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	// Git fetches from the first URL of a remote with several, and so does
	// T3 Code; --get would return the last.
	out, err := procutil.CommandContext(gitCtx, "git", "-C", dir, "config", "--get-all", "remote.origin.url").Output()
	if err != nil {
		return ""
	}
	configured, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	configured = strings.TrimSpace(configured)
	// As T3 Code does, a configured URL that names a host wins over a
	// url.*.insteadOf rewrite, but a shorthand such as gh:owner/repo means
	// something only once git expands it.
	host, _ := splitRemote(normalizeGitRemote(configured))
	namesHost := strings.Contains(configured, "@") || strings.Contains(host, ".")
	if u, err := url.Parse(configured); err == nil && u.Scheme != "" && strings.Contains(configured, "://") {
		namesHost = u.Host != ""
	}
	if namesHost {
		return configured
	}
	expanded, err := procutil.CommandContext(gitCtx, "git", "-C", dir, "remote", "get-url", "origin").Output()
	if err != nil {
		return configured
	}
	return strings.TrimSpace(string(expanded))
}

func normalizeGitRemote(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	// As T3 Code's lowerCaseRemote: trailing slashes, then a ".git" in any
	// case.
	raw = strings.TrimRight(raw, "/")
	if strings.HasSuffix(strings.ToLower(raw), ".git") {
		raw = raw[:len(raw)-len(".git")]
	}
	// The port stays so configured remotes compare as written. T3 Code's
	// repository key has none; see identityMatches.
	if strings.Contains(raw, "://") {
		if u, err := url.Parse(raw); err == nil {
			host := strings.ToLower(u.Host)
			p := strings.TrimPrefix(strings.ToLower(u.Path), "/")
			if host != "" && p != "" {
				return host + "/" + p
			}
		}
	}
	// user@host:path is an SSH remote: everything after the colon is the
	// path, even when it starts with digits.
	sshUser := false
	if at := strings.IndexByte(raw, '@'); at >= 0 {
		raw, sshUser = raw[at+1:], true
	}
	// The host, which may be a bracketed IPv6 address, is followed by
	// :port/path, by :path in SCP style, or by /path.
	host, rest := raw, ""
	if strings.HasPrefix(raw, "[") {
		if end := strings.IndexByte(raw, ']'); end > 0 {
			host, rest = raw[:end+1], raw[end+1:]
		}
	} else if i := strings.IndexAny(raw, ":/"); i >= 0 {
		host, rest = raw[:i], raw[i:]
	}
	host, rest = strings.ToLower(host), strings.ToLower(rest)
	switch {
	case strings.HasPrefix(rest, ":"):
		port, p, ok := strings.Cut(rest[1:], "/")
		if !sshUser && ok && port != "" && strings.Trim(port, "0123456789") == "" {
			return host + ":" + port + "/" + p
		}
		if p := strings.TrimPrefix(rest[1:], "/"); p != "" {
			return host + "/" + p
		}
	case strings.HasPrefix(rest, "/"):
		if p := strings.TrimPrefix(rest, "/"); p != "" {
			return host + "/" + p
		}
	}
	return strings.ToLower(raw)
}
