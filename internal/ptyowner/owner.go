package ptyowner

import (
	"bufio"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	gopty "github.com/aymanbagabas/go-pty"

	"go.kenn.io/forge/internal/procutil"
	"go.kenn.io/forge/internal/ptysize"
	"go.kenn.io/kit/pathenv"
)

const maxOutputReplay = 64 * 1024

const (
	maxOwnerConnections      = 32
	ownerFirstRequestTimeout = 5 * time.Second
	ownerExitCodeGracePeriod = 200 * time.Millisecond
	maxOwnerFirstRequestSize = 8 * 1024
	maxOwnerRequestSize      = 96 * 1024
	maxOwnerInputSize        = 64 * 1024
)

type Options struct {
	Root         string
	Session      string
	Cwd          string
	Command      []string
	StripEnvVars []string
	ExtraEnv     map[string]string
	// onExit lets tests observe the completed owner exit transition.
	onExit func()
}

// subscriber is one attachment's queue of output chunks.
type subscriber struct {
	output chan []byte
	// dropped is set before output closes because the queue was full.
	dropped bool
}

type owner struct {
	paths SessionPaths
	state ownerState
	pty   gopty.Pty
	cmd   *gopty.Cmd

	mu                      sync.Mutex
	outputBuffer            boundedOutputBuffer
	outputBytes             uint64
	title                   string
	titleParser             terminalTitleParser
	subscribers             map[*subscriber]struct{}
	outputClosed            bool
	activeAttachments       int
	activeAttachmentsAtExit bool
	exitCode                int
	exited                  bool
	done                    chan struct{}
	processExited           chan struct{}
	drainDone               chan struct{}
	stopRequested           chan struct{}
	activeAttachmentsDone   chan struct{}
	postExitAttachmentDone  chan struct{}
	stopOnce                sync.Once
	activeDoneOnce          sync.Once
	postExitDoneOnce        sync.Once
	closePtyOnce            sync.Once
	connSem                 chan struct{}
}

func RunOwner(ctx context.Context, opts Options) (runErr error) {
	paths, err := NewSessionPaths(opts.Root, opts.Session)
	if err != nil {
		return err
	}
	command := append([]string(nil), opts.Command...)
	if len(command) == 0 {
		command = defaultShellCommand()
	}
	resolved, err := resolveExecutable(command[0])
	if err != nil {
		return err
	}
	command[0] = resolved

	p, err := gopty.New()
	if err != nil {
		return fmt.Errorf("open pty: %w", err)
	}
	if err := resizeOwnerPTY(p, ptysize.FallbackGeometry(120, 30)); err != nil {
		_ = p.Close()
		return fmt.Errorf("set initial pty size: %w", err)
	}

	cmd := p.Command(command[0], command[1:]...)
	cmd.Dir = opts.Cwd
	cmd.Env = procutil.MergeEnvironment(
		sessionEnvironment(os.Environ(), opts.StripEnvVars), opts.ExtraEnv,
	)
	configureOwnerCommand(cmd)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start pty command: %w", err)
	}
	closeOwnerPTYSlave(p)

	if err := createPrivateDir(paths.Dir); err != nil {
		killOwnerProcess(cmd.Process)
		_ = p.Close()
		return err
	}
	if paths.SocketDir != "" {
		if err := createPrivateSocketDir(paths.SocketDir); err != nil {
			killOwnerProcess(cmd.Process)
			_ = p.Close()
			return err
		}
	}
	_ = os.Remove(paths.Socket)
	listener, err := (&net.ListenConfig{}).Listen(ctx, "unix", paths.Socket)
	if err != nil {
		killOwnerProcess(cmd.Process)
		_ = p.Close()
		removeSocketDir(paths)
		return err
	}
	defer listener.Close()

	token, err := newToken()
	if err != nil {
		killOwnerProcess(cmd.Process)
		_ = p.Close()
		return err
	}
	o := &owner{
		outputBuffer:           newBoundedOutputBuffer(maxOutputReplay),
		paths:                  paths,
		pty:                    p,
		cmd:                    cmd,
		subscribers:            make(map[*subscriber]struct{}),
		exitCode:               -1,
		done:                   make(chan struct{}),
		processExited:          make(chan struct{}),
		drainDone:              make(chan struct{}),
		stopRequested:          make(chan struct{}),
		activeAttachmentsDone:  make(chan struct{}),
		postExitAttachmentDone: make(chan struct{}),
		connSem:                make(chan struct{}, maxOwnerConnections),
		state: ownerState{
			Session:   opts.Session,
			Addr:      "unix://" + paths.Socket,
			Token:     token,
			Cwd:       opts.Cwd,
			PID:       os.Getpid(),
			CreatedAt: time.Now().UTC(),
		},
	}
	defer o.closePty()
	if err := writeState(paths, o.state); err != nil {
		killOwnerProcess(cmd.Process)
		_ = os.Remove(paths.Socket)
		removeSocketDir(paths)
		return err
	}
	defer func() {
		runErr = errors.Join(runErr, removeOwnerFiles(ctx, paths, listener))
	}()

	go func() {
		defer close(o.drainDone)
		o.drainOutput()
	}()
	go o.wait()

	acceptErr := make(chan error, 1)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				acceptErr <- err
				return
			}
			select {
			case o.connSem <- struct{}{}:
				go func() {
					defer func() { <-o.connSem }()
					o.handleConn(conn)
				}()
			default:
				_ = conn.Close()
			}
		}
	}()

	select {
	case <-ctx.Done():
		o.stop()
		<-o.done
		return ctx.Err()
	case <-o.done:
		if opts.onExit != nil {
			opts.onExit()
		}
		return o.waitAfterNaturalExit(ctx, acceptErr)
	case err := <-acceptErr:
		if errors.Is(err, net.ErrClosed) {
			return nil
		}
		o.stop()
		<-o.done
		return err
	}
}

// removeOwnerFiles closes listener and removes the session's socket and state.
// The next owner of the session uses the same paths, so this holds the lock
// that starts it. Until then the owner still answers, and a start that already
// holds the lock finds it running.
func removeOwnerFiles(ctx context.Context, paths SessionPaths, listener net.Listener) error {
	unlock, err := acquireStartLock(context.WithoutCancel(ctx), paths)
	if err == nil {
		defer unlock()
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("lock pty owner files: %w", err)
	}
	// A missing root holds no lock or state, but a short socket directory sits
	// outside it.
	_ = listener.Close()
	_ = os.Remove(paths.Socket)
	removeSocketDir(paths)
	return removeOwnerState(paths)
}

func resizeOwnerPTY(p gopty.Pty, geometry ptysize.Geometry) error {
	geometry = ptysize.Normalize(geometry)
	if unixPTY, ok := p.(gopty.UnixPty); ok {
		return ptysize.Resize(unixPTY.Master(), geometry)
	}
	return p.Resize(geometry.Cols, geometry.Rows)
}

func closeOwnerPTYSlave(p gopty.Pty) {
	if unixPTY, ok := p.(gopty.UnixPty); ok {
		_ = unixPTY.Slave().Close()
	}
}

func (o *owner) waitAfterNaturalExit(
	ctx context.Context,
	acceptErr <-chan error,
) error {
	timer := time.NewTimer(ownerFirstRequestTimeout)
	defer timer.Stop()
	if o.hadActiveAttachmentsAtExit() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-o.stopRequested:
			return nil
		case <-o.activeAttachmentsDone:
			return nil
		case <-timer.C:
			return nil
		case err := <-acceptErr:
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
	}

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-o.stopRequested:
		return nil
	case <-o.activeAttachmentsDone:
		return nil
	case <-o.postExitAttachmentDone:
		return nil
	case <-timer.C:
		return nil
	case err := <-acceptErr:
		if errors.Is(err, net.ErrClosed) {
			return nil
		}
		return err
	}
}

func (o *owner) handleConn(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(ownerFirstRequestTimeout))

	reader := bufio.NewReader(conn)
	enc := jsontext.NewEncoder(conn)
	var first initialRequest
	if err := decodeOwnerRequest(
		reader, maxOwnerFirstRequestSize, &first,
	); err != nil {
		return
	}
	if first.Token != o.state.Token {
		sendResponse(conn, enc, Response{
			Type: ResponseError, Error: "invalid pty owner token",
		})
		return
	}
	_ = conn.SetReadDeadline(time.Time{})

	switch first.Type {
	case RequestStatus:
		status := o.snapshotStatus()
		sendResponse(conn, enc, Response{
			Type: ResponseOK, OK: true, Output: status.Output,
			Title: status.Title,
		})
	case RequestStop:
		sendResponse(conn, enc, Response{Type: ResponseOK, OK: true})
		go o.stop()
	case RequestInput:
		if len(first.Data) > maxOwnerInputSize {
			sendResponse(conn, enc, Response{
				Type: ResponseError, Error: "pty owner input frame too large",
			})
			return
		}
		_, _ = o.pty.Write(first.Data)
		sendResponse(conn, enc, Response{Type: ResponseOK, OK: true})
	case RequestResize:
		if first.Cols > 0 && first.Rows > 0 {
			_ = resizeOwnerPTY(o.pty, first.geometry())
		}
		sendResponse(conn, enc, Response{Type: ResponseOK, OK: true})
	case RequestAttach:
		o.handleAttach(conn, reader, enc, first.Request())
	default:
		sendResponse(conn, enc, Response{
			Type: ResponseError, Error: "unknown pty owner request",
		})
	}
}

// sendResponse sends resp, or closes conn so that the client does not wait for
// it. The owner must not log the error: nothing reads its stderr once the daemon
// that started it is gone, and writing to that broken pipe would kill the owner
// and its terminal.
func sendResponse(conn net.Conn, enc *jsontext.Encoder, resp Response) {
	if err := json.MarshalEncode(enc, resp); err != nil {
		_ = conn.Close()
	}
}

func (o *owner) handleAttach(
	conn net.Conn,
	reader *bufio.Reader,
	enc *jsontext.Encoder,
	first Request,
) {
	startedAfterExit := o.beginAttach()
	defer o.endAttach(startedAfterExit)
	if first.Cols > 0 && first.Rows > 0 {
		_ = resizeOwnerPTY(o.pty, first.geometry())
	}
	sub, offset, unsubscribe := o.subscribe()
	defer unsubscribe()
	if err := json.MarshalEncode(enc, Response{
		Type: ResponseOK, OK: true, OutputOffset: &offset,
	}); err != nil {
		return
	}

	writeDone := make(chan struct{})
	var writeMu sync.Mutex
	go func() {
		defer close(writeDone)
		defer conn.Close()
		for chunk := range sub.output {
			writeMu.Lock()
			err := json.MarshalEncode(enc, Response{
				Type: ResponseOutput, OK: true, Output: chunk,
			})
			writeMu.Unlock()
			if err != nil {
				return
			}
		}
		if sub.dropped {
			// The client logs this. The owner must not, as sendResponse explains.
			writeMu.Lock()
			sendResponse(conn, enc, Response{
				Type:  ResponseError,
				Error: fmt.Sprintf("output queue full: %d chunks queued", cap(sub.output)),
			})
			writeMu.Unlock()
		}
		code, exited := o.exitCodeAfterOutputClose()
		if !exited {
			return
		}
		writeMu.Lock()
		sendResponse(conn, enc, Response{
			Type: ResponseExit, OK: true, ExitCode: &code,
		})
		writeMu.Unlock()
	}()

	for {
		decoded := make(chan attachRequestResult, 1)
		go func() {
			var req Request
			err := decodeOwnerRequest(reader, maxOwnerRequestSize, &req)
			decoded <- attachRequestResult{req: req, err: err}
		}()
		var req Request
		select {
		case <-writeDone:
			return
		case result := <-decoded:
			if result.err != nil {
				return
			}
			req = result.req
		}
		if req.Token != o.state.Token {
			return
		}
		switch req.Type {
		case RequestInput:
			if len(req.Data) > maxOwnerInputSize {
				return
			}
			_, _ = o.pty.Write(req.Data)
		case RequestResize:
			if req.Cols > 0 && req.Rows > 0 {
				_ = resizeOwnerPTY(o.pty, req.geometry())
			}
		case RequestStop:
			o.stop()
		}

		select {
		case <-writeDone:
			return
		default:
		}
	}
}

type attachRequestResult struct {
	req Request
	err error
}

func (o *owner) beginAttach() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.activeAttachments++
	return o.exited
}

func (o *owner) endAttach(startedAfterExit bool) {
	o.mu.Lock()
	if o.activeAttachments > 0 {
		o.activeAttachments--
	}
	exitedWithoutActiveAttachments := o.exited && o.activeAttachments == 0
	o.mu.Unlock()

	if startedAfterExit {
		o.postExitDoneOnce.Do(func() {
			close(o.postExitAttachmentDone)
		})
	}
	if exitedWithoutActiveAttachments {
		o.activeDoneOnce.Do(func() {
			close(o.activeAttachmentsDone)
		})
	}
}

func (o *owner) hadActiveAttachmentsAtExit() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.activeAttachmentsAtExit
}

type initialRequest struct {
	Type        string `json:"type"`
	Token       string `json:"token,omitempty"`
	Cols        int    `json:"cols,omitempty"`
	Rows        int    `json:"rows,omitempty"`
	PixelWidth  int    `json:"pixel_width,omitempty"`
	PixelHeight int    `json:"pixel_height,omitempty"`
	Data        []byte `json:"data,omitempty"`
}

func (r initialRequest) Request() Request {
	return Request(r)
}

func (r initialRequest) geometry() ptysize.Geometry {
	return r.Request().geometry()
}

func decodeOwnerRequest(
	reader *bufio.Reader,
	maxBytes int,
	dst any,
) error {
	var data []byte
	for {
		chunk, err := reader.ReadSlice('\n')
		data = append(data, chunk...)
		if len(data) > maxBytes {
			return fmt.Errorf("pty owner request exceeds %d bytes", maxBytes)
		}
		if err == nil {
			break
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return err
		}
	}
	return json.Unmarshal(data, dst)
}

func (o *owner) drainOutput() {
	defer o.closeSubscribers()
	buf := make([]byte, 32*1024)
	for {
		n, err := o.pty.Read(buf)
		if n > 0 {
			o.broadcast(buf[:n])
		}
		if err != nil {
			return
		}
	}
}

func (o *owner) wait() {
	code := waitExitCode(o.cmd.Wait())
	o.mu.Lock()
	o.exitCode = code
	o.mu.Unlock()
	close(o.processExited)
	select {
	case <-o.drainDone:
	case <-time.After(500 * time.Millisecond):
	}
	o.mu.Lock()
	o.exited = true
	o.activeAttachmentsAtExit = o.activeAttachments > 0
	o.mu.Unlock()
	o.closeSubscribers()
	close(o.done)
}

func (o *owner) closeSubscribers() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.outputClosed = true
	for sub := range o.subscribers {
		delete(o.subscribers, sub)
		close(sub.output)
	}
}

func (o *owner) stop() {
	o.stopOnce.Do(func() {
		close(o.stopRequested)
		if o.cmd != nil && o.cmd.Process != nil {
			killOwnerProcess(o.cmd.Process)
		}
		o.closePty()
	})
}

func (o *owner) closePty() {
	o.closePtyOnce.Do(func() {
		_ = o.pty.Close()
	})
}

func (o *owner) broadcast(data []byte) {
	chunk := append([]byte(nil), data...)
	o.mu.Lock()
	defer o.mu.Unlock()
	if title, ok := o.titleParser.Update(chunk); ok {
		o.title = title
	}
	_, _ = o.outputBuffer.Write(chunk)
	o.outputBytes += uint64(len(chunk))
	for sub := range o.subscribers {
		select {
		case sub.output <- chunk:
		default:
			delete(o.subscribers, sub)
			sub.dropped = true
			close(sub.output)
		}
	}
}

func (o *owner) subscribe() (*subscriber, uint64, func()) {
	sub := &subscriber{output: make(chan []byte, 64)}
	o.mu.Lock()
	replay := o.outputBuffer.Bytes()
	offset := o.outputBytes - uint64(len(replay))
	if len(replay) > 0 {
		sub.output <- replay
	}
	if o.exited || o.outputClosed {
		close(sub.output)
		o.mu.Unlock()
		return sub, offset, func() {}
	}
	o.subscribers[sub] = struct{}{}
	o.mu.Unlock()
	return sub, offset, func() {
		o.mu.Lock()
		if _, ok := o.subscribers[sub]; ok {
			delete(o.subscribers, sub)
			close(sub.output)
		}
		o.mu.Unlock()
	}
}

func (o *owner) snapshotStatus() Status {
	o.mu.Lock()
	defer o.mu.Unlock()
	return Status{
		Output: o.outputBuffer.Bytes(),
		Title:  o.title,
	}
}

func (o *owner) exitCodeAfterOutputClose() (int, bool) {
	select {
	case <-o.processExited:
		return o.exitCode, true
	case <-time.After(ownerExitCodeGracePeriod):
		// A full subscriber queue closes the stream while the child runs.
		return 0, false
	}
}

func resolveExecutable(name string) (string, error) {
	if name == "" {
		return "", errors.New("session command is empty")
	}
	if filepath.IsAbs(name) {
		return name, nil
	}
	if !strings.ContainsRune(name, filepath.Separator) {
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
			"the workspace worktree, which is untrusted",
		name,
	)
}

func defaultShellCommand() []string {
	if shell := os.Getenv("SHELL"); shell != "" {
		return []string{shell}
	}
	if os.PathSeparator == '\\' {
		return []string{"cmd.exe"}
	}
	return []string{"/bin/sh"}
}

// sessionVarPrefixes mirrors the localruntime denylist: every built-in
// daemon credential source, current and legacy. Keep the two lists in
// sync so tmux-less and Windows hosts strip the same credentials from
// panes as tmux-backed ones.
var sessionVarPrefixes = []string{
	"KENN_FORGE_ROBOREV_AUTH_KEY",
	"KENN_FORGE_GITHUB_TOKEN",
	"KENN_FORGE_GITLAB_TOKEN",
	"KENN_FORGE_FORGEJO_TOKEN",
	"KENN_FORGE_GITEA_TOKEN",
	"MIDDLEMAN_GITHUB_TOKEN",
	"MIDDLEMAN_GITLAB_TOKEN",
	"MIDDLEMAN_FORGEJO_TOKEN",
	"MIDDLEMAN_GITEA_TOKEN",
	"GITHUB_TOKEN",
	"GITLAB_TOKEN",
	"FORGEJO_TOKEN",
	"GITEA_TOKEN",
	"GH_TOKEN",
	"GH_PAT",
	"GITHUB_PAT",
	"GITHUB_ENTERPRISE_TOKEN",
	"GH_ENTERPRISE_TOKEN",
	"KATA_AUTH_TOKEN",
}

func sessionEnvironment(env []string, extraStrip []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		eq := strings.IndexByte(kv, '=')
		if eq <= 0 {
			out = append(out, kv)
			continue
		}
		key := kv[:eq]
		if shouldStripSessionVar(key, extraStrip) {
			continue
		}
		out = append(out, kv)
	}
	return procutil.MergeEnvironment(out, map[string]string{"TERM": "xterm-256color"})
}

func shouldStripSessionVar(key string, extraStrip []string) bool {
	return shouldStripSessionVarFold(
		key, extraStrip, runtime.GOOS == "windows",
	)
}

// shouldStripSessionVarFold matches case-insensitively when fold is
// set: Windows resolves environment variables case-insensitively, so a
// token stored as github_token is the same credential as GITHUB_TOKEN.
func shouldStripSessionVarFold(
	key string, extraStrip []string, fold bool,
) bool {
	match := func(a, b string) bool {
		if fold {
			return strings.EqualFold(a, b)
		}
		return a == b
	}
	hasPrefix := func(value, prefix string) bool {
		if len(value) < len(prefix) {
			return false
		}
		return match(value[:len(prefix)], prefix)
	}
	for _, prefix := range sessionVarPrefixes {
		if match(key, prefix) || hasPrefix(key, prefix+"_") {
			return true
		}
	}
	return slices.ContainsFunc(extraStrip, func(name string) bool {
		return match(key, name)
	})
}

func waitExitCode(waitErr error) int {
	if waitErr == nil {
		return 0
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](waitErr); ok {
		return exitErr.ExitCode()
	}
	return -1
}

type terminalTitleParser struct {
	pending []byte
}

const terminalTitlePendingLimit = 4096

func (p *terminalTitleParser) Update(data []byte) (string, bool) {
	if len(data) == 0 && len(p.pending) == 0 {
		return "", false
	}
	buf := append(append([]byte(nil), p.pending...), data...)
	title, ok, consumed := parseTerminalTitle(buf)
	if consumed < len(buf) {
		p.pending = append([]byte(nil), buf[consumed:]...)
		if len(p.pending) > terminalTitlePendingLimit {
			p.pending = append(
				[]byte(nil),
				p.pending[len(p.pending)-terminalTitlePendingLimit:]...,
			)
		}
	} else {
		p.pending = nil
	}
	return title, ok
}

func parseTerminalTitle(data []byte) (string, bool, int) {
	const esc = byte(0x1b)
	var title string
	ok := false
	consumed := 0
	for i := 0; i < len(data); i++ {
		if data[i] == esc && i+1 >= len(data) {
			return title, ok, i
		}
		if data[i] != esc || data[i+1] != ']' {
			consumed = i + 1
			continue
		}

		seqStart := i
		payloadStart := i + 2
		terminatorStart := -1
		terminatorEnd := -1
		for j := payloadStart; j < len(data); j++ {
			if data[j] == 0x07 {
				terminatorStart = j
				terminatorEnd = j + 1
				break
			}
			if data[j] == esc && j+1 < len(data) && data[j+1] == '\\' {
				terminatorStart = j
				terminatorEnd = j + 2
				break
			}
		}
		if terminatorStart == -1 {
			return title, ok, seqStart
		}

		payload := string(data[payloadStart:terminatorStart])
		code, value, found := strings.Cut(payload, ";")
		if found && (code == "0" || code == "1" || code == "2") {
			// Programs can send any bytes, but the status response is JSON.
			title = strings.TrimSpace(strings.ToValidUTF8(value, "\uFFFD"))
			ok = true
		}
		consumed = terminatorEnd
		i = terminatorEnd - 1
	}
	return title, ok, consumed
}
