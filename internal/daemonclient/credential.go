package daemonclient

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"os/exec"
	"sync"
	"time"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/procutil"
	"go.kenn.io/kit/processtree"
)

type credentialLease struct {
	token       string
	renewAt     time.Time
	wallRenewAt time.Time
}

func (l *credentialLease) current(now time.Time) bool {
	// The monotonic deadline survives a backwards clock adjustment. The
	// wall deadline also catches time spent suspended on a sleeping host.
	return l != nil && (l.renewAt.IsZero() || (now.Before(l.renewAt) && now.Before(l.wallRenewAt)))
}

type credentialFlight struct {
	done  chan struct{}
	lease *credentialLease
	err   error
}

type credentialProvider struct {
	fetch func(context.Context) ([]byte, error)

	mu     sync.Mutex
	lease  *credentialLease
	flight *credentialFlight
}

func (p *credentialProvider) get(ctx context.Context) (*credentialLease, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p.mu.Lock()
	if lease := p.lease; lease.current(time.Now()) {
		p.mu.Unlock()
		return lease, nil
	}
	pending := p.flight
	if pending == nil {
		pending = &credentialFlight{done: make(chan struct{})}
		p.flight = pending
		// Renewal has its own deadline. Even the first request can stop
		// waiting without canceling the helper for the other callers.
		go func() {
			pending.lease, pending.err = p.renew(context.WithoutCancel(ctx))
			p.mu.Lock()
			p.lease = pending.lease
			p.flight = nil
			close(pending.done)
			p.mu.Unlock()
		}()
	}
	p.mu.Unlock()

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-pending.done:
		return pending.lease, pending.err
	}
}

func (p *credentialProvider) invalidate(lease *credentialLease) {
	p.mu.Lock()
	defer p.mu.Unlock()
	// A late 401 must not revoke a newer lease, even for the same token.
	if p.lease == lease {
		p.lease = nil
	}
}

func (p *credentialProvider) renew(ctx context.Context) (*credentialLease, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	data, err := p.fetch(ctx)
	if err != nil {
		return nil, err
	}
	var response struct {
		Version   int            `json:"version"`
		Token     string         `json:"token"`
		ExpiresAt jsontext.Value `json:"expires_at"`
	}
	if json.Unmarshal(data, &response, json.RejectUnknownMembers(true)) != nil || response.Version != 1 ||
		config.ValidateRemoteToken(response.Token) != nil {
		return nil, errors.New("credential_provider: expected a version 1 JSON response with a bearer token and optional RFC3339 expires_at")
	}
	lease := &credentialLease{token: response.Token}
	if response.ExpiresAt != nil {
		var expiry time.Time
		if json.Unmarshal(response.ExpiresAt, &expiry) != nil || expiry.IsZero() {
			return nil, errors.New("credential_provider: expires_at must be an RFC3339 timestamp")
		}
		now := time.Now()
		ttl := expiry.Sub(now)
		if ttl <= 0 {
			return nil, errors.New("credential_provider: token has expired")
		}
		early := min(30*time.Second, ttl/10)
		lease.renewAt = now.Add(ttl - early)
		lease.wallRenewAt = expiry.Add(-early)
	}
	return lease, nil
}

type credentialOutput struct {
	buf      bytes.Buffer
	cancel   context.CancelFunc
	overflow bool
}

func (out *credentialOutput) Write(data []byte) (int, error) {
	if out.buf.Len()+len(data) > 16<<10 {
		out.overflow = true
		out.cancel()
		return 0, errors.New("credential_provider: response too large")
	}
	return out.buf.Write(data)
}

func runProvider(ctx context.Context, remote config.Remote) ([]byte, error) {
	input, err := json.Marshal(map[string]any{"version": 1, "endpoint": remote.URL})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	out := &credentialOutput{cancel: cancel}
	argv := remote.CredentialProvider
	cmd := procutil.CommandContext(ctx, argv[0], argv[1:]...)
	// On Windows procutil may insert a shell for an extensionless script.
	if len(cmd.Args) != len(argv) {
		return nil, errors.New("credential_provider: expected a directly executable program")
	}
	cmd.Stdin = bytes.NewReader(append(input, '\n'))
	cmd.Stdout = out
	err = procutil.RunTree(ctx, cmd, "remote credential provider", processtree.Options{})
	switch {
	case out.overflow:
		return nil, errors.New("credential_provider: stdout exceeded 16 KiB")
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case err != nil:
		// Never include helper output or arguments in errors or MCP replies.
		if exit, ok := errors.AsType[*exec.ExitError](err); ok {
			switch exit.ExitCode() {
			case 1:
				return nil, errors.New("credential_provider: transient failure (exit 1)")
			case 2:
				return nil, errors.New("credential_provider: configuration error (exit 2)")
			}
		}
		return nil, errors.New("credential_provider: could not run helper")
	}
	return out.buf.Bytes(), nil
}
