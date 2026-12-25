package ptyowner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"go.kenn.io/forge/internal/ptysize"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/procutil"
)

type Client struct {
	Root        string
	ExePath     string
	ExeArgs     []string
	ManagerPath string
	Command     []string
	// StripEnvVars holds the configured token env names removed from
	// owner session environments. Set it at construction; after that,
	// widen it only through UpdateStripEnvVars.
	StripEnvVars []string
	ExtraEnv     map[string]string
	InProcess    bool

	stripMu sync.RWMutex
}

// UpdateStripEnvVars merges names into the credential strip set applied
// to owner session environments. Names accumulate monotonically so a
// config reload can only widen stripping, mirroring the tmux and
// runtime managers.
func (c *Client) UpdateStripEnvVars(names []string) {
	c.stripMu.Lock()
	defer c.stripMu.Unlock()
	merged := slices.Clone(c.StripEnvVars)
	for _, name := range names {
		// Non-secret terminal variables are never credentials; see
		// workspace.Manager.UpdateTmuxStripEnvVars.
		if name == "" || config.IsTmuxNonSecretEnvVar(name) ||
			slices.Contains(merged, name) {
			continue
		}
		merged = append(merged, name)
	}
	c.StripEnvVars = merged
}

// StripEnvVarsSnapshot returns a copy of the current strip set for
// callers deriving per-launch clients.
func (c *Client) StripEnvVarsSnapshot() []string {
	return c.currentStripEnvVars()
}

func (c *Client) currentStripEnvVars() []string {
	c.stripMu.RLock()
	defer c.stripMu.RUnlock()
	return slices.Clone(c.StripEnvVars)
}

const (
	clientRPCTimeout       = 5 * time.Second
	startLockStaleAfter    = 30 * time.Second
	startLockRetryInterval = 25 * time.Millisecond
	ownerOutputLimit       = 64 * 1024
)

var ErrCommandLineTooLong = errors.New("command line exceeds the Windows limit of 32,767 UTF-16 code units; shorten the prompt or launch arguments")

// ErrOwnerGone means no owner is running for a session, as after a reboot or
// a killed owner; Attach and Snapshot return it when the owner is absent.
var ErrOwnerGone = errors.New("pty owner is not running")

type Attachment struct {
	// OutputOffset is the byte position of the first output, including replay.
	// Owners started before offset support leave it nil.
	OutputOffset *uint64
	Output       <-chan []byte
	Done         <-chan struct{}

	conn     net.Conn
	enc      *jsontext.Encoder
	writeMu  sync.Mutex
	token    string
	exitCode atomic.Pointer[int]
	close    func()
}

func NewClient(root string, command []string) *Client {
	return &Client{
		Root:    root,
		Command: append([]string(nil), command...),
	}
}

func (c *Client) Ensure(ctx context.Context, session, cwd string) error {
	if err := c.Ping(ctx, session); err == nil {
		return nil
	} else if !isAbsentOwner(err) {
		return err
	}
	paths, err := NewSessionPaths(c.Root, session)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(paths.Root, 0o700); err != nil {
		return err
	}
	unlock, err := acquireStartLock(ctx, paths)
	if err != nil {
		return err
	}
	defer unlock()
	if err := c.Ping(ctx, session); err == nil {
		return nil
	} else if !isAbsentOwner(err) {
		return err
	}
	_ = os.RemoveAll(paths.Dir)
	removeSocketDir(paths)

	exe := c.ExePath
	if exe == "" {
		exe, err = os.Executable()
		if err != nil {
			return fmt.Errorf("resolve kenn-forge executable: %w", err)
		}
	}
	command := append([]string(nil), c.Command...)
	if len(command) == 0 {
		command = defaultShellCommand()
	}
	if err := validateCommandLine(command); err != nil {
		return err
	}
	commandJSON, err := json.Marshal(command)
	if err != nil {
		return err
	}
	if c.InProcess {
		// Stands in for the detached owner process, so it outlives ctx.
		go func() {
			err := RunOwner(context.Background(), Options{
				Root:         c.Root,
				Session:      session,
				Cwd:          cwd,
				Command:      command,
				StripEnvVars: c.currentStripEnvVars(),
				ExtraEnv:     c.ExtraEnv,
			})
			if err != nil {
				slog.Warn("in-process pty owner exited with an error", "session", session, "err", err)
			}
		}()
		return c.waitReady(ctx, session, nil, nil, nil)
	}
	exe, args := c.ownerCommand(exe, session, cwd, string(commandJSON))
	cmd := procutil.Command(exe, args...)
	if err := validateCommandLine(cmd.Args); err != nil {
		return err
	}
	cmd.Env = c.ownerHelperEnvironment(os.Environ())
	procutil.DetachCommand(cmd)
	stdout := newBoundedOutputBuffer(ownerOutputLimit)
	stderr := newBoundedOutputBuffer(ownerOutputLimit)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start pty owner: %w", err)
	}
	exited := make(chan error, 1)
	go func() {
		exited <- cmd.Wait()
	}()

	return c.waitReady(ctx, session, exited, &stdout, &stderr)
}

// acquireStartLock serializes starting an owner for the session with removing
// the previous owner's files. The root directory must exist.
func acquireStartLock(
	ctx context.Context,
	paths SessionPaths,
) (func(), error) {
	lockPath := startLockPath(paths)
	for {
		file, err := os.OpenFile(
			lockPath,
			os.O_WRONLY|os.O_CREATE|os.O_EXCL,
			0o600,
		)
		if err == nil {
			_, _ = fmt.Fprintf(file, "%d\n", os.Getpid())
			_ = file.Close()
			return func() { _ = os.Remove(lockPath) }, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		if staleStartLock(lockPath) {
			_ = os.Remove(lockPath)
			continue
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(startLockRetryInterval):
		}
	}
}

func startLockPath(paths SessionPaths) string {
	return filepath.Join(paths.Root, "."+paths.Session+".ensure.lock")
}

func staleStartLock(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	return time.Since(info.ModTime()) > startLockStaleAfter
}

func (c *Client) ownerCommand(
	defaultExe string,
	session string,
	cwd string,
	commandJSON string,
) (string, []string) {
	exe := defaultExe
	args := append([]string(nil), c.ExeArgs...)
	if c.ManagerPath == "" {
		args = append(args, "pty-owner")
	} else {
		exe = c.ManagerPath
	}
	args = append(args,
		"-root", c.Root,
		"-session", session,
		"-cwd", cwd,
		"-command-json", commandJSON,
	)
	// The helper's own filter would strip configured credentials again; it
	// keeps these names, whose values reach it in its environment.
	if len(c.ExtraEnv) > 0 {
		args = append(args, "-keep-env", strings.Join(slices.Sorted(maps.Keys(c.ExtraEnv)), ","))
	}
	return exe, args
}

func (c *Client) waitReady(
	ctx context.Context,
	session string,
	exited <-chan error,
	stdout, stderr *boundedOutputBuffer,
) error {
	deadline := time.Now().Add(5 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		if err := c.Ping(ctx, session); err == nil {
			return nil
		} else {
			lastErr = err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-exited:
			return exitedOwnerError(err, stdout, stderr)
		case <-time.After(25 * time.Millisecond):
		}
	}
	return fmt.Errorf("pty owner did not become ready: %w", lastErr)
}

func exitedOwnerError(err error, stdout, stderr *boundedOutputBuffer) error {
	msg := ""
	if stderr != nil {
		msg = strings.TrimSpace(stderr.String())
	}
	if msg == "" && stdout != nil {
		msg = strings.TrimSpace(stdout.String())
	}
	if msg == "" {
		msg = "no output"
	}
	if err != nil {
		return fmt.Errorf("pty owner exited before ready: %w: %s", err, msg)
	}
	return fmt.Errorf("pty owner exited before ready: %s", msg)
}

type boundedOutputBuffer struct {
	mu    sync.Mutex
	limit int
	data  []byte
}

func newBoundedOutputBuffer(limit int) boundedOutputBuffer {
	return boundedOutputBuffer{limit: limit}
}

func (b *boundedOutputBuffer) Write(p []byte) (int, error) {
	if b == nil || b.limit <= 0 {
		return len(p), nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.data = append(b.data, p...)
	if len(b.data) > 2*b.limit {
		n := copy(b.data, b.tail())
		b.data = b.data[:n]
	}
	return len(p), nil
}

// tail is the newest limit bytes, less a character the limit would split.
func (b *boundedOutputBuffer) tail() []byte {
	return b.data[ReplaySuffixStart(b.data, max(0, len(b.data)-b.limit)):]
}

// ReplaySuffixStart advances a size-based cutoff only when it demonstrably
// splits a valid UTF-8 rune. Invalid continuation bytes are preserved because
// terminals may use them as raw C1 controls.
func ReplaySuffixStart(data []byte, start int) int {
	if start <= 0 || start >= len(data) || utf8.RuneStart(data[start]) {
		return start
	}
	for candidate := start - 1; candidate >= max(0, start-utf8.UTFMax+1); candidate-- {
		if !utf8.RuneStart(data[candidate]) {
			continue
		}
		_, size := utf8.DecodeRune(data[candidate:])
		if size > 1 && candidate+size > start {
			return candidate + size
		}
		return start
	}
	return start
}

func (b *boundedOutputBuffer) String() string {
	if b == nil {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.tail())
}

func (b *boundedOutputBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]byte(nil), b.tail()...)
}

func (c *Client) HasState(session string) bool {
	paths, err := NewSessionPaths(c.Root, session)
	if err != nil {
		return false
	}
	_, err = readState(paths)
	return err == nil
}

func (c *Client) Ping(ctx context.Context, session string) error {
	conn, state, err := c.connect(ctx, session)
	if err != nil {
		return err
	}
	defer conn.Close()
	clearDeadline := applyRPCDeadline(ctx, conn)
	defer clearDeadline()
	enc := jsontext.NewEncoder(conn)
	dec := jsontext.NewDecoder(conn)
	if err := json.MarshalEncode(enc, Request{Type: RequestStatus, Token: state.Token}); err != nil {
		return err
	}
	var resp Response
	if err := json.UnmarshalDecode(dec, &resp); err != nil {
		return err
	}
	if !resp.OK {
		return errors.New(resp.Error)
	}
	return nil
}

// Gone reports whether no owner runs for session, as after a reboot or crash.
func (c *Client) Gone(ctx context.Context, session string) bool {
	err := c.Ping(ctx, session)
	return err != nil && isAbsentOwner(err)
}

func (c *Client) Snapshot(ctx context.Context, session string) (Status, error) {
	conn, state, err := c.connect(ctx, session)
	if err != nil {
		if isAbsentOwner(err) {
			return Status{}, fmt.Errorf("%w: %w", ErrOwnerGone, err)
		}
		return Status{}, err
	}
	defer conn.Close()
	clearDeadline := applyRPCDeadline(ctx, conn)
	defer clearDeadline()
	enc := jsontext.NewEncoder(conn)
	dec := jsontext.NewDecoder(conn)
	if err := json.MarshalEncode(enc, Request{Type: RequestStatus, Token: state.Token}); err != nil {
		if isAbsentOwner(err) {
			return Status{}, fmt.Errorf("%w: %w", ErrOwnerGone, err)
		}
		return Status{}, err
	}
	var resp Response
	if err := json.UnmarshalDecode(dec, &resp); err != nil {
		if isAbsentOwner(err) {
			return Status{}, fmt.Errorf("%w: %w", ErrOwnerGone, err)
		}
		return Status{}, err
	}
	if !resp.OK {
		return Status{}, errors.New(resp.Error)
	}
	return Status{
		Output: append([]byte(nil), resp.Output...),
		Title:  resp.Title,
	}, nil
}

func (c *Client) Attach(
	ctx context.Context,
	session string,
	geometry ptysize.Geometry,
) (*Attachment, error) {
	conn, state, err := c.connect(ctx, session)
	if err != nil {
		if isAbsentOwner(err) {
			return nil, fmt.Errorf("%w: %w", ErrOwnerGone, err)
		}
		return nil, err
	}
	clearDeadline := applyRPCDeadline(ctx, conn)
	enc := jsontext.NewEncoder(conn)
	dec := jsontext.NewDecoder(conn)
	if err := json.MarshalEncode(enc, Request{
		Type: RequestAttach, Token: state.Token,
		Cols: geometry.Cols, Rows: geometry.Rows,
		PixelWidth: geometry.PixelWidth, PixelHeight: geometry.PixelHeight,
	}); err != nil {
		clearDeadline()
		conn.Close()
		if isAbsentOwner(err) {
			return nil, fmt.Errorf("%w: %w", ErrOwnerGone, err)
		}
		return nil, err
	}
	var initial Response
	if err := json.UnmarshalDecode(dec, &initial); err != nil {
		clearDeadline()
		conn.Close()
		if isAbsentOwner(err) {
			return nil, fmt.Errorf("%w: %w", ErrOwnerGone, err)
		}
		return nil, err
	}
	if !initial.OK {
		clearDeadline()
		conn.Close()
		return nil, errors.New(initial.Error)
	}
	clearDeadline()

	output := make(chan []byte, 64)
	done := make(chan struct{})
	a := &Attachment{
		OutputOffset: initial.OutputOffset,
		Output:       output,
		Done:         done,
		conn:         conn,
		enc:          enc,
		token:        state.Token,
		close:        func() { _ = conn.Close() },
	}
	go func() {
		defer close(done)
		defer close(output)
		for {
			var resp Response
			if err := json.UnmarshalDecode(dec, &resp); err != nil {
				return
			}
			switch resp.Type {
			case ResponseOutput:
				chunk := append([]byte(nil), resp.Output...)
				select {
				case output <- chunk:
				case <-ctx.Done():
					return
				}
			case ResponseExit:
				a.exitCode.Store(resp.ExitCode)
				return
			}
		}
	}()

	return a, nil
}

func (c *Client) Stop(ctx context.Context, session string) error {
	paths, pathErr := NewSessionPaths(c.Root, session)
	if pathErr != nil {
		return pathErr
	}
	conn, state, err := c.connect(ctx, session)
	if err != nil {
		if isAbsentOwner(err) {
			cleanupAbsentOwner(paths)
			return nil
		}
		return err
	}
	defer conn.Close()
	clearDeadline := applyRPCDeadline(ctx, conn)
	defer clearDeadline()
	enc := jsontext.NewEncoder(conn)
	dec := jsontext.NewDecoder(conn)
	if err := json.MarshalEncode(enc, Request{Type: RequestStop, Token: state.Token}); err != nil {
		if isAbsentOwner(err) {
			cleanupAbsentOwner(paths)
			return nil
		}
		return err
	}
	var resp Response
	if err := json.UnmarshalDecode(dec, &resp); err != nil {
		if isAbsentOwner(err) {
			cleanupAbsentOwner(paths)
			return nil
		}
		return err
	}
	if !resp.OK {
		return errors.New(resp.Error)
	}
	return c.waitStopped(ctx, session, paths.Dir)
}

func cleanupAbsentOwner(paths SessionPaths) {
	_ = os.Remove(paths.Socket)
	_ = os.RemoveAll(paths.Dir)
	removeSocketDir(paths)
}

// IsAbsentOwner reports whether err, from reaching a session's owner, means
// no owner runs for it.
func IsAbsentOwner(err error) bool { return isAbsentOwner(err) }

func isAbsentOwner(err error) bool {
	return errors.Is(err, os.ErrNotExist) ||
		errors.Is(err, io.EOF) ||
		isStaleOwnerConnection(err)
}

func isStaleOwnerConnection(err error) bool {
	if err == nil ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if netErr, ok := errors.AsType[*net.OpError](err); ok && netErr.Timeout() {
		return false
	}
	return errors.Is(err, io.EOF) ||
		errors.Is(err, net.ErrClosed) ||
		errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.EPIPE) ||
		isPlatformStaleOwnerConnection(err)
}

func ownerHelperEnvironment(env []string) []string {
	return sessionEnvironment(env, nil)
}

func (c *Client) ownerHelperEnvironment(env []string) []string {
	return procutil.MergeEnvironment(
		sessionEnvironment(env, c.currentStripEnvVars()), c.ExtraEnv,
	)
}

func applyRPCDeadline(ctx context.Context, conn net.Conn) func() {
	deadline := time.Now().Add(clientRPCTimeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	_ = conn.SetDeadline(deadline)
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()
	return func() {
		close(done)
		_ = conn.SetDeadline(time.Time{})
	}
}

func (c *Client) waitStopped(ctx context.Context, session, dir string) error {
	deadline := time.Now().Add(5 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		if err := c.Ping(ctx, session); err != nil && isStaleOwnerConnection(err) {
			_ = os.RemoveAll(dir)
			return nil
		} else if err != nil {
			lastErr = err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
	if lastErr != nil {
		return fmt.Errorf("pty owner did not stop: %w", lastErr)
	}
	return errors.New("pty owner did not stop")
}

func (c *Client) connect(
	ctx context.Context,
	session string,
) (net.Conn, ownerState, error) {
	paths, err := NewSessionPaths(c.Root, session)
	if err != nil {
		return nil, ownerState{}, err
	}
	state, err := readState(paths)
	if err != nil {
		return nil, ownerState{}, err
	}
	var dialer net.Dialer
	network, addr, err := ownerDialTarget(state.Addr)
	if err != nil {
		return nil, ownerState{}, err
	}
	conn, err := dialer.DialContext(ctx, network, addr)
	if err != nil {
		return nil, ownerState{}, err
	}
	return conn, state, nil
}

func ownerDialTarget(raw string) (string, string, error) {
	network := "tcp"
	addr := raw
	if socket, ok := strings.CutPrefix(raw, "unix://"); ok {
		network = "unix"
		addr = socket
	} else if tcpAddr, ok := strings.CutPrefix(raw, "tcp://"); ok {
		addr = tcpAddr
	} else if strings.Contains(raw, "://") {
		scheme, _, _ := strings.Cut(raw, "://")
		return "", "", fmt.Errorf("unsupported pty owner address scheme %q", scheme)
	}
	return network, addr, nil
}

func (a *Attachment) Write(data []byte) error {
	if a == nil || a.enc == nil {
		return errors.New("pty owner attachment is closed")
	}
	a.writeMu.Lock()
	defer a.writeMu.Unlock()
	return json.MarshalEncode(a.enc, Request{
		Type: RequestInput, Token: a.token, Data: data,
	})
}

func (a *Attachment) Resize(geometry ptysize.Geometry) error {
	if a == nil || a.enc == nil {
		return errors.New("pty owner attachment is closed")
	}
	a.writeMu.Lock()
	defer a.writeMu.Unlock()
	return json.MarshalEncode(a.enc, Request{
		Type: RequestResize, Token: a.token,
		Cols: geometry.Cols, Rows: geometry.Rows,
		PixelWidth: geometry.PixelWidth, PixelHeight: geometry.PixelHeight,
	})
}

func (a *Attachment) ExitCode() int {
	code, _ := a.ExitStatus()
	return code
}

// ExitStatus distinguishes a reported exit (including -1) from a lost stream.
func (a *Attachment) ExitStatus() (int, bool) {
	if a == nil {
		return -1, false
	}
	code := a.exitCode.Load()
	if code == nil {
		return -1, false
	}
	return *code, true
}

func (a *Attachment) Close() {
	if a != nil && a.close != nil {
		a.close()
	}
}

func newToken() (string, error) {
	var data [16]byte
	if _, err := rand.Read(data[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(data[:]), nil
}
