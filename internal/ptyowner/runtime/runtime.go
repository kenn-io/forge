package runtime

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"strings"
	"sync"

	"github.com/cenkalti/backoff/v7"
	"go.kenn.io/forge/internal/agentactivity"
	"go.kenn.io/forge/internal/ptyowner"
	"go.kenn.io/forge/internal/ptysize"
	"go.kenn.io/forge/internal/retry"
	"go.kenn.io/kit/pathenv"
)

type Owner interface {
	Attach(ctx context.Context, session string) (PTY, error)
	Start(
		ctx context.Context,
		session string,
		cwd string,
		command []string,
		stripEnvVars []string,
		extraEnv map[string]string,
	) (PTY, error)
	Stop(ctx context.Context, session string) error
	// Gone reports whether no owner runs for session.
	Gone(ctx context.Context, session string) bool
}

type PTY interface {
	Output() <-chan []byte
	Done() <-chan struct{}
	Write([]byte) error
	Resize(ptysize.Geometry) error
	ExitCode() int
	Close()
}

type ExecutableResolver func(string) (string, error)

type owner struct {
	client  *ptyowner.Client
	resolve ExecutableResolver
}

type ownedPTY struct {
	mu            sync.Mutex
	attachment    *ptyowner.Attachment
	requestedSize ptysize.Geometry
	appliedSize   ptysize.Geometry
	output        chan []byte
	nextOffset    uint64 // owned by the output forwarder
	done          chan struct{}
	cancel        context.CancelFunc
}

func New(client *ptyowner.Client, resolve ExecutableResolver) Owner {
	if client == nil {
		return nil
	}
	if resolve == nil {
		resolve = ResolveExecutable
	}
	return owner{client: client, resolve: resolve}
}

func (o owner) Gone(ctx context.Context, session string) bool {
	return o.client.Gone(ctx, session)
}

func (o owner) Attach(ctx context.Context, session string) (PTY, error) {
	if o.client == nil {
		return nil, errors.New("pty owner runtime is unavailable")
	}
	return attach(ctx, o.client, session)
}

func (o owner) Start(
	ctx context.Context,
	session string,
	cwd string,
	command []string,
	stripEnvVars []string,
	extraEnv map[string]string,
) (PTY, error) {
	if o.client == nil {
		return nil, errors.New("pty owner runtime is unavailable")
	}
	if len(command) == 0 || command[0] == "" {
		return nil, errors.New("session command is empty")
	}
	resolvedPath, err := o.resolve(command[0])
	if err != nil {
		return nil, err
	}
	resolvedCommand := append([]string{resolvedPath}, command[1:]...)
	slog.Debug(
		"runtime session resolving command",
		"session_key", session,
		"program", resolvedPath,
		"argc", len(command),
		"cwd", cwd,
		"pty_backend", "pty_owner",
	)
	// Build a fresh per-launch client rather than copying o.client: the
	// shared client carries a mutex guarding its reloadable strip set.
	env := map[string]string{}
	maps.Copy(env, extraEnv)
	env[agentactivity.RuntimeSessionKeyEnv] = session
	client := ptyowner.Client{
		Root:        o.client.Root,
		ExePath:     o.client.ExePath,
		ExeArgs:     append([]string(nil), o.client.ExeArgs...),
		ManagerPath: o.client.ManagerPath,
		InProcess:   o.client.InProcess,
		Command:     resolvedCommand,
		ExtraEnv:    env,
		StripEnvVars: append(
			o.client.StripEnvVarsSnapshot(), stripEnvVars...,
		),
	}
	if err := client.Ensure(ctx, session, cwd); err != nil {
		return nil, err
	}
	pty, err := attach(ctx, &client, session)
	if err != nil {
		_ = client.Stop(ctx, session)
		return nil, err
	}
	return pty, nil
}

func (o owner) Stop(ctx context.Context, session string) error {
	if o.client == nil {
		return nil
	}
	return o.client.Stop(ctx, session)
}

func attach(ctx context.Context, client *ptyowner.Client, session string) (PTY, error) {
	// The runtime outlives the request that launched or restored it.
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	size := ptysize.FallbackGeometry(120, 30)
	a, err := client.Attach(ctx, session, size)
	if err != nil {
		cancel()
		return nil, err
	}
	p := &ownedPTY{
		attachment:    a,
		requestedSize: size,
		appliedSize:   size,
		output:        make(chan []byte, 64),
		done:          make(chan struct{}),
		cancel:        cancel,
	}
	go p.run(ctx, client, session, a)
	return p, nil
}

// Keep both runtime channels alive across transport loss. The session watcher
// treats Done as process exit and the output drain closes all subscribers.
func (p *ownedPTY) run(
	ctx context.Context, client *ptyowner.Client, session string, a *ptyowner.Attachment,
) {
	defer close(p.done)
	defer close(p.output)
	defer p.cancel()
	var lost error // why the previous attachment ended
	_, _ = backoff.Retry(ctx, func() (struct{}, error) {
		if a == nil {
			// Keep the live PTY's size. Even an unchanged resize makes
			// ConPTY redraw the entire screen as new output.
			var err error
			a, err = client.Attach(ctx, session, ptysize.Geometry{})
			if err != nil {
				if errors.Is(err, ptyowner.ErrOwnerGone) && client.Gone(ctx, session) {
					slog.Warn("pty owner exited without an exit status", "session_key", session, "err", lost)
					return struct{}{}, nil
				}
				return struct{}{}, err
			}
			slog.Warn("pty owner attachment lost and reconnected", "session_key", session, "err", lost)
			p.mu.Lock()
			p.attachment = a
			// Serialize pending resizes with the swap so a newer browser
			// resize cannot be overwritten by an older failed request.
			if err := p.resizeLocked(); err != nil {
				slog.Debug("pty owner resize after reconnect failed", "err", err)
			}
			p.mu.Unlock()
		}
		if p.forward(ctx, a) {
			return struct{}{}, nil
		}
		lost = a.Err()
		a = nil
		return struct{}{}, errors.New("lost pty owner attachment")
	}, backoff.WithBackOff(retry.DefaultBackOff()), backoff.WithMaxElapsedTime(0))
}

// forward returns false only when the attachment ended without an exit frame.
func (p *ownedPTY) forward(ctx context.Context, a *ptyowner.Attachment) bool {
	defer a.Close()
	// The owner replays a rolling window. Its start can advance past our
	// cursor during a long gap, in which case all retained bytes are new.
	var skip uint64
	if a.OutputOffset != nil {
		p.nextOffset = max(p.nextOffset, *a.OutputOffset)
		skip = p.nextOffset - *a.OutputOffset
	}
	for {
		select {
		case <-ctx.Done():
			return true
		case chunk, ok := <-a.Output:
			if !ok {
				_, exited := a.ExitStatus()
				return exited
			}
			if skip > 0 {
				n := min(skip, uint64(len(chunk)))
				skip -= n
				chunk = chunk[n:]
				if len(chunk) == 0 {
					continue
				}
			}
			select {
			case p.output <- chunk:
				p.nextOffset += uint64(len(chunk))
			case <-ctx.Done():
				return true
			}
		}
	}
}

func (p *ownedPTY) Output() <-chan []byte { return p.output }
func (p *ownedPTY) Done() <-chan struct{} { return p.done }

func (p *ownedPTY) current() *ptyowner.Attachment {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.attachment
}

func (p *ownedPTY) Write(data []byte) error {
	return p.current().Write(data)
}

func (p *ownedPTY) Resize(geometry ptysize.Geometry) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.requestedSize = geometry
	return p.resizeLocked()
}

func (p *ownedPTY) resizeLocked() error {
	if p.requestedSize == p.appliedSize {
		return nil
	}
	if err := p.attachment.Resize(p.requestedSize); err != nil {
		return err
	}
	p.appliedSize = p.requestedSize
	return nil
}

func (p *ownedPTY) ExitCode() int { return p.current().ExitCode() }

func (p *ownedPTY) Close() {
	p.cancel()
	<-p.done
}

// ResolveExecutable returns an absolute path for name. Names that are already
// absolute are accepted as-is; names without a path separator are looked up via
// PATH; relative names with separators are rejected because the PTY cwd may be
// an untrusted worktree.
func ResolveExecutable(name string) (string, error) {
	if name == "" {
		return "", errors.New("session command is empty")
	}
	if filepath.IsAbs(name) {
		return name, nil
	}
	if !hasRelativePathSyntax(name) {
		path, err := pathenv.LookPath(name)
		if err != nil {
			return "", fmt.Errorf(
				"resolve session command %q via PATH: %w",
				name, err,
			)
		}
		if !filepath.IsAbs(path) {
			abs, err := filepath.Abs(path)
			if err != nil {
				return "", fmt.Errorf(
					"resolve session command %q via PATH: %w",
					name, err,
				)
			}
			path = abs
		}
		return path, nil
	}
	return "", fmt.Errorf(
		"session command %q must be an absolute path or a "+
			"PATH-resolvable name; relative paths resolve inside "+
			"the PTY working directory, which may be untrusted",
		name,
	)
}

func hasRelativePathSyntax(name string) bool {
	if strings.ContainsAny(name, `/\\`) {
		return true
	}
	return len(name) >= 2 && name[1] == ':'
}
