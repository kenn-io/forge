package localruntime

import (
	"bufio"
	"context"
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
	"strconv"
	"strings"
	"sync"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"

	"go.kenn.io/forge/internal/procutil"
	"go.kenn.io/forge/internal/tracing"
	"go.kenn.io/kit/atomicfile"
)

// A shared agent host runs one agent process for many chats. ACP keeps the
// slow part of a start, initialize, per process, while each chat's
// session/new or session/load carries its own cwd and Forge MCP endpoint, and
// every request and update names its session. Each chat keeps its own owner,
// which connects to the host instead of starting an agent; the host answers
// initialize from its own and routes every other message by session.
//
// Only agents tested to keep concurrent sessions apart share a process. For
// any other agent the first host only reports that, once per agent version,
// and every chat starts its own agent as before. A host that a newer one
// replaced keeps serving its chats and exits when the last one leaves.

// acpSharedAgents names agents that honor each session's cwd and keep
// concurrent turns, cancels and closes to their own session.
var acpSharedAgents = []string{"@agentclientprotocol/claude-agent-acp", "@agentclientprotocol/codex-acp", "omp"}

// acpHostIdleTimeout keeps a host with no chats warm for the next one.
const acpHostIdleTimeout = 10 * time.Minute

// acpHostConfig is the host process's configuration file.
type acpHostConfig struct {
	Command []string
	Strip   []string
	// Env is the agent's configured environment; it is part of the host's key.
	Env map[string]string
	// Dir holds the host's state and is the agent's working directory; no
	// chat's worktree is, since each session names its own.
	Dir    string
	Socket string
	// Pointer is the record naming the current host for this agent; a host
	// it no longer names exits once its last chat leaves.
	Pointer           string
	Generation        string
	IdleTimeoutMillis int64
	// TraceContext joins the host's start span to the chat that started it.
	TraceContext map[string]string `json:",omitempty"`
}

// acpHostReady is written once the agent is initialized, before the host
// listens: an owner that can dial the socket can read it.
type acpHostReady struct {
	Shareable   bool
	Fingerprint acpHostFingerprint
}

const acpHostReadyFile = "ready.json"

// acpCancelRequest cancels a request by ID. The SDK sends it when a caller
// stops waiting; each side names its own request IDs.
const acpCancelRequest = "$/cancel_request"

// acpHostMessage is the routing view of one JSON-RPC message.
type acpHostMessage struct {
	ID        jsontext.Value
	Method    string
	SessionID string // from params, or from the result of session/new
	// RequestID is the request a $/cancel_request cancels.
	RequestID jsontext.Value
	// Failed reports an answer that carries an error.
	Failed bool
}

func parseACPHostMessage(line []byte) (acpHostMessage, bool) {
	var raw struct {
		ID     jsontext.Value `json:"id"`
		Method string         `json:"method"`
		Params jsontext.Value `json:"params"`
		Result jsontext.Value `json:"result"`
		Error  jsontext.Value `json:"error"`
	}
	if json.Unmarshal(line, &raw, jsontext.AllowInvalidUTF8(true)) != nil {
		return acpHostMessage{}, false
	}
	var fields struct {
		SessionID string         `json:"sessionId"`
		RequestID jsontext.Value `json:"requestId"`
	}
	if raw.Method != "" {
		_ = json.Unmarshal(raw.Params, &fields, jsontext.AllowInvalidUTF8(true))
	} else {
		_ = json.Unmarshal(raw.Result, &fields, jsontext.AllowInvalidUTF8(true))
	}
	return acpHostMessage{ID: raw.ID, Method: raw.Method, SessionID: fields.SessionID, RequestID: fields.RequestID, Failed: len(raw.Error) > 0}, true
}

type acpHostOwner struct {
	conn    net.Conn
	writeMu sync.Mutex
	// sessions and requests are guarded by the host's mu. requests maps
	// the owner's in-flight request IDs to the host's.
	sessions map[string]struct{}
	requests map[string]string
}

func (o *acpHostOwner) send(line []byte) {
	o.writeMu.Lock()
	defer o.writeMu.Unlock()
	if _, err := o.conn.Write(line); err != nil {
		_ = o.conn.Close()
	}
}

type acpHostRequest struct {
	owner  *acpHostOwner // nil for the host's own requests
	id     jsontext.Value
	method string
	// sessionID is the session a session/load or the host's session/close
	// names.
	sessionID string
}

// acpHostHeldLoad is a session/load the host forwards once the session it
// names is closed.
type acpHostHeldLoad struct {
	id   string
	line []byte
}

type acpHost struct {
	cfg       acpHostConfig
	agentIn   io.Writer
	agentMu   sync.Mutex
	init      []byte // the agent's initialize result
	shareable bool

	mu       sync.Mutex
	owners   map[*acpHostOwner]struct{}
	sessions map[string]*acpHostOwner
	pending  map[string]acpHostRequest
	// agentRequests maps the agent's own request IDs to the owner asked.
	agentRequests map[string]*acpHostOwner
	// closing names the sessions the host is closing for chats that left,
	// with the loads of each that wait for its close. A session whose load
	// was still running when its chat left is closing too: the agent opens
	// it once the load ends, and would refuse another load as in use.
	closing map[string][]acpHostHeldLoad
	nextID  int
	served  bool
	idle    chan struct{}
}

// RunACPHost is the hidden executable entry point for a shared agent host.
func RunACPHost(ctx context.Context, configPath string) (err error) {
	data, err := os.ReadFile(configPath)
	if err != nil {
		return err
	}
	var cfg acpHostConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return err
	}
	listening := false
	defer func() {
		if err != nil && !listening {
			err = errors.Join(err, recordACPStartError(cfg.Dir, err))
		}
	}()
	// The start span ends once the host listens; a host outlives the chat
	// that started it.
	startCtx, startSpan := acpTracer.Start(extractTraceContext(ctx, cfg.TraceContext), "acp.host.run")
	defer func() {
		if !listening {
			tracing.EndSpan(startSpan, err)
		}
	}()
	process, err := startACPProcess(cfg.Command, cfg.Dir, acpHostEnvironment(procutil.MergeEnvironment(SessionEnvironment(os.Environ(), cfg.Strip), cfg.Env), cfg.Dir))
	if err != nil {
		return err
	}
	// Only the end of the agent's diagnostics is kept, to explain a failed
	// start; a host can run for days.
	stderr := &acpStderrTail{out: io.Discard, done: make(chan struct{})}
	exited := make(chan struct{})
	go stderr.drain(process.stderr, exited)
	hostCtx, stopHost := context.WithCancel(ctx)
	reap := sync.OnceFunc(func() {
		exitCtx, cancel := context.WithTimeout(hostCtx, acpSelfExitGrace)
		defer cancel()
		_ = reapACPProcess(exitCtx, process.cmd)
		close(exited)
	})
	defer reap()
	// A host that is stopping does not wait for the agent to exit by itself.
	defer stopHost()
	host := &acpHost{cfg: cfg, agentIn: process.stdin, owners: make(map[*acpHostOwner]struct{}), sessions: make(map[string]*acpHostOwner), pending: make(map[string]acpHostRequest), agentRequests: make(map[string]*acpHostOwner), closing: make(map[string][]acpHostHeldLoad), idle: make(chan struct{}, 1)}
	agentOut := bufio.NewReader(process.stdout)
	initCtx, cancel := context.WithTimeout(startCtx, acpHandshakeTimeout)
	defer cancel()
	_, initSpan := acpTracer.Start(initCtx, "acp.host.initialize")
	initialized, err := host.initialize(initCtx, agentOut)
	tracing.EndSpan(initSpan, err)
	if err != nil {
		if tail := stderr.String(); tail != "" {
			err = fmt.Errorf("%w; agent stderr: %s", err, tail)
		}
		return fmt.Errorf("initialize ACP agent: %w", err)
	}
	host.shareable = initialized.AgentInfo != nil && slices.Contains(acpSharedAgents, initialized.AgentInfo.Name) &&
		initialized.AgentCapabilities.LoadSession && initialized.AgentCapabilities.SessionCapabilities.Close != nil
	ready := acpHostReady{Shareable: host.shareable, Fingerprint: recordACPHostFingerprint(cfg.Command, cfg.Dir, process.cmd.Process.Pid)}
	data, err = json.Marshal(ready)
	if err != nil {
		return err
	}
	if err := atomicfile.WriteFile(filepath.Join(cfg.Dir, acpHostReadyFile), data, atomicfile.WithPerm(0o600)); err != nil && !errors.Is(err, atomicfile.ErrPublished) {
		return err
	}
	if err := os.Remove(cfg.Socket); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	listener, err := (&net.ListenConfig{}).Listen(ctx, "unix", cfg.Socket)
	if err != nil {
		return err
	}
	listening = true
	startSpan.End()
	defer listener.Close()
	// A host that served its chats leaves nothing behind; a failed start
	// keeps its error for the owner waiting on it.
	defer func() {
		_ = os.RemoveAll(cfg.Dir)
		if socketDir := filepath.Dir(cfg.Socket); socketDir != filepath.Dir(cfg.Dir) {
			_ = os.RemoveAll(socketDir)
		}
	}()
	agentDone := make(chan struct{})
	go func() {
		defer close(agentDone)
		host.readAgent(agentOut)
		reap()
		host.agentExited(process.cmd.ProcessState.String())
	}()
	go host.accept(listener)
	idleTimeout := time.Duration(cfg.IdleTimeoutMillis) * time.Millisecond
	if idleTimeout <= 0 {
		idleTimeout = acpHostIdleTimeout
	}
	timer := time.NewTimer(idleTimeout)
	defer timer.Stop()
	check := time.NewTicker(acpOwnerReapInterval)
	defer check.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-check.C:
			// A host whose state was removed can never be reached again.
			if _, err := os.Stat(cfg.Dir); errors.Is(err, os.ErrNotExist) {
				return nil
			}
		case <-agentDone:
			return errors.New("ACP agent exited")
		case <-host.idle:
			if host.retired() {
				return nil
			}
			timer.Reset(idleTimeout)
		case <-timer.C:
			if host.ownerCount() == 0 {
				return nil
			}
		}
	}
}

// initialize sends Forge's initialize and returns the agent's answer, which
// the host gives every owner.
func (h *acpHost) initialize(ctx context.Context, agentOut *bufio.Reader) (acpsdk.InitializeResponse, error) {
	var response acpsdk.InitializeResponse
	request, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": "host-init", "method": acpsdk.AgentMethodInitialize, "params": acpInitializeRequest()})
	if err != nil {
		return response, err
	}
	if _, err := h.agentIn.Write(append(request, '\n')); err != nil {
		return response, err
	}
	lines := make(chan []byte)
	failed := make(chan error, 1)
	go func() {
		for {
			line, err := agentOut.ReadBytes('\n')
			if err != nil {
				failed <- err
				return
			}
			var message struct {
				ID     jsontext.Value `json:"id"`
				Result jsontext.Value `json:"result"`
				Error  jsontext.Value `json:"error"`
			}
			if json.Unmarshal(line, &message) == nil && string(message.ID) == `"host-init"` {
				lines <- line
				return
			}
		}
	}()
	select {
	case <-ctx.Done():
		return response, ctx.Err()
	case err := <-failed:
		return response, err
	case line := <-lines:
		var message struct {
			Result jsontext.Value `json:"result"`
			Error  jsontext.Value `json:"error"`
		}
		if err := json.Unmarshal(line, &message); err != nil {
			return response, err
		}
		if len(message.Error) > 0 {
			return response, fmt.Errorf("agent refused initialize: %s", message.Error)
		}
		h.init = message.Result
		return response, json.Unmarshal(message.Result, &response)
	}
}

func (h *acpHost) accept(listener net.Listener) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		owner := &acpHostOwner{conn: conn, sessions: make(map[string]struct{}), requests: make(map[string]string)}
		h.mu.Lock()
		// An agent that cannot share serves no chat: its one connection is
		// the probe that reads its ready record.
		refuse := !h.shareable && h.served
		if !refuse {
			h.owners[owner] = struct{}{}
			h.served = true
		}
		h.mu.Unlock()
		if refuse {
			_ = conn.Close()
			continue
		}
		go h.serve(owner)
	}
}

// serve forwards one owner's messages to the agent until it disconnects,
// then cancels and closes its sessions so the agent frees them.
func (h *acpHost) serve(owner *acpHostOwner) {
	defer h.disconnect(owner)
	reader := bufio.NewReader(owner.conn)
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return
		}
		message, ok := parseACPHostMessage(line)
		if !ok {
			continue
		}
		if message.Method == "" {
			// The owner answers a request the agent sent.
			h.mu.Lock()
			delete(h.agentRequests, string(message.ID))
			h.mu.Unlock()
			h.toAgent(line)
			continue
		}
		if len(message.ID) == 0 {
			if message.Method == acpCancelRequest {
				h.cancelForOwner(owner, message.RequestID)
				continue
			}
			h.toAgent(line)
			continue
		}
		if message.Method == acpsdk.AgentMethodInitialize {
			owner.send(acpHostLine(map[string]any{"jsonrpc": "2.0", "id": message.ID, "result": jsontext.Value(h.init)}))
			continue
		}
		h.mu.Lock()
		h.nextID++
		id := "h" + strconv.Itoa(h.nextID)
		forwarded, err := acpHostReplaceID(line, jsontext.Value(strconv.Quote(id)))
		if err != nil {
			h.mu.Unlock()
			continue
		}
		request := acpHostRequest{owner: owner, id: message.ID, method: message.Method}
		held := false
		if message.Method == acpsdk.AgentMethodSessionLoad {
			request.sessionID = message.SessionID
			if waiting, ok := h.closing[message.SessionID]; ok {
				h.closing[message.SessionID] = append(waiting, acpHostHeldLoad{id: id, line: forwarded})
				held = true
			} else {
				// A load names its session, and the agent replays its
				// history before answering, so it routes to this owner from
				// the start.
				h.claimLocked(owner, message.SessionID)
			}
		}
		h.pending[id] = request
		owner.requests[string(message.ID)] = id
		h.mu.Unlock()
		if !held {
			h.toAgent(forwarded)
		}
	}
}

// cancelForOwner forwards an owner's cancel under the ID the host gave its
// request; a request already answered needs no cancel.
func (h *acpHost) cancelForOwner(owner *acpHostOwner, requestID jsontext.Value) {
	h.mu.Lock()
	id, ok := owner.requests[string(requestID)]
	h.mu.Unlock()
	if ok {
		h.toAgent(acpHostLine(map[string]any{"jsonrpc": "2.0", "method": acpCancelRequest, "params": map[string]any{"requestId": id}}))
	}
}

// closeLocked marks a session closing, so a later load of it waits, and
// returns the ID of the session/close that sendClose sends.
func (h *acpHost) closeLocked(sessionID string) string {
	if _, ok := h.closing[sessionID]; !ok {
		h.closing[sessionID] = nil
	}
	h.nextID++
	id := "h" + strconv.Itoa(h.nextID)
	h.pending[id] = acpHostRequest{method: acpsdk.AgentMethodSessionClose, sessionID: sessionID}
	return id
}

// sendClose cancels a session's turn and closes it, so the agent frees it.
func (h *acpHost) sendClose(sessionID, id string) {
	h.toAgent(acpHostLine(map[string]any{"jsonrpc": "2.0", "method": acpsdk.AgentMethodSessionCancel, "params": map[string]any{"sessionId": sessionID}}))
	h.toAgent(acpHostLine(map[string]any{"jsonrpc": "2.0", "id": id, "method": acpsdk.AgentMethodSessionClose, "params": map[string]any{"sessionId": sessionID}}))
}

// releaseLocked ends a session's close and returns the loads that waited
// for it, routing the session to their chats. A load whose chat left since
// is dropped.
func (h *acpHost) releaseLocked(sessionID string) [][]byte {
	var lines [][]byte
	for _, load := range h.closing[sessionID] {
		request := h.pending[load.id]
		if request.owner == nil {
			delete(h.pending, load.id)
			continue
		}
		h.claimLocked(request.owner, sessionID)
		lines = append(lines, load.line)
	}
	delete(h.closing, sessionID)
	return lines
}

func (h *acpHost) claimLocked(owner *acpHostOwner, sessionID string) {
	if sessionID == "" {
		return
	}
	h.sessions[sessionID] = owner
	owner.sessions[sessionID] = struct{}{}
}

func (h *acpHost) disconnect(owner *acpHostOwner) {
	h.mu.Lock()
	delete(h.owners, owner)
	for id, request := range h.pending {
		if request.owner != owner {
			continue
		}
		request.owner = nil
		h.pending[id] = request
		// A load still running opens its session after this chat left; the
		// host closes it once the agent answers.
		if request.method == acpsdk.AgentMethodSessionLoad && h.sessions[request.sessionID] == owner {
			delete(h.sessions, request.sessionID)
			if _, ok := h.closing[request.sessionID]; !ok {
				h.closing[request.sessionID] = nil
			}
		}
	}
	closes := make(map[string]string)
	for sessionID := range owner.sessions {
		// A chat that reloaded its session on a new owner keeps it.
		if h.sessions[sessionID] != owner {
			continue
		}
		delete(h.sessions, sessionID)
		closes[sessionID] = h.closeLocked(sessionID)
	}
	var unanswered []string
	for id, asked := range h.agentRequests {
		if asked == owner {
			delete(h.agentRequests, id)
			unanswered = append(unanswered, id)
		}
	}
	h.mu.Unlock()
	// EOF tells the chat a new load will wait for the old session to close.
	_ = owner.conn.Close()
	for _, id := range unanswered {
		h.toAgent(acpHostLine(map[string]any{"jsonrpc": "2.0", "id": jsontext.Value(id), "error": acpsdk.NewInternalError(map[string]any{"error": "chat closed"})}))
	}
	for sessionID, id := range closes {
		h.sendClose(sessionID, id)
	}
	select {
	case h.idle <- struct{}{}:
	default:
	}
}

// readAgent routes the agent's messages: answers to the owner that asked,
// and requests and updates to the owner of their session.
func (h *acpHost) readAgent(agentOut *bufio.Reader) {
	for {
		line, err := agentOut.ReadBytes('\n')
		if err != nil {
			return
		}
		message, ok := parseACPHostMessage(line)
		if !ok {
			continue
		}
		if message.Method == "" {
			h.answer(line, message)
			continue
		}
		// Every message names its session, and a session belongs to the owner
		// whose session/new or session/load created it. A message for any
		// other session has no chat to go to.
		h.mu.Lock()
		owner := h.sessions[message.SessionID]
		if message.Method == acpCancelRequest {
			// The agent cancels its own request, whose ID the owner saw.
			owner = h.agentRequests[string(message.RequestID)]
		}
		if owner != nil && len(message.ID) > 0 {
			h.agentRequests[string(message.ID)] = owner
		}
		h.mu.Unlock()
		switch {
		case owner != nil:
			owner.send(line)
		case len(message.ID) > 0:
			h.toAgent(acpHostLine(map[string]any{"jsonrpc": "2.0", "id": message.ID, "error": acpsdk.NewInternalError(map[string]any{"error": "no chat owns this session"})}))
		}
	}
}

func (h *acpHost) answer(line []byte, message acpHostMessage) {
	var id string
	if json.Unmarshal(message.ID, &id) != nil {
		return
	}
	h.mu.Lock()
	request, ok := h.pending[id]
	delete(h.pending, id)
	if ok && request.owner != nil {
		delete(request.owner.requests, string(request.id))
	}
	// A chat that left before its session/new or session/load was answered
	// leaves a session the agent now holds open; the host closes it.
	var closeSession, closeID string
	var released [][]byte
	switch {
	case !ok:
	case request.method == acpsdk.AgentMethodSessionNew && message.SessionID != "":
		if request.owner != nil {
			h.claimLocked(request.owner, message.SessionID)
		} else {
			closeSession = message.SessionID
			closeID = h.closeLocked(closeSession)
		}
	case request.method == acpsdk.AgentMethodSessionLoad && request.owner == nil:
		if _, closing := h.closing[request.sessionID]; closing {
			if message.Failed {
				released = h.releaseLocked(request.sessionID)
			} else {
				closeSession = request.sessionID
				closeID = h.closeLocked(closeSession)
			}
		}
	case request.method == acpsdk.AgentMethodSessionClose && request.owner == nil:
		released = h.releaseLocked(request.sessionID)
	}
	h.mu.Unlock()
	if closeID != "" {
		h.sendClose(closeSession, closeID)
	}
	for _, line := range released {
		h.toAgent(line)
	}
	if !ok || request.owner == nil {
		return
	}
	reply, err := acpHostReplaceID(line, request.id)
	if err == nil {
		request.owner.send(reply)
	}
}

func (h *acpHost) toAgent(line []byte) {
	h.agentMu.Lock()
	defer h.agentMu.Unlock()
	if _, err := h.agentIn.Write(line); err != nil {
		slog.Warn("write to shared ACP agent", "err", err)
	}
}

func (h *acpHost) ownerCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.owners)
}

// retired reports, once the host has no chats, whether it should exit now:
// it served an agent that cannot share, or a newer host replaced it.
func (h *acpHost) retired() bool {
	h.mu.Lock()
	empty, exclusive := len(h.owners) == 0, !h.shareable && h.served
	h.mu.Unlock()
	if !empty {
		return false
	}
	if exclusive {
		return true
	}
	pointer, err := readACPHostPointer(h.cfg.Pointer)
	return err != nil || pointer.Generation != h.cfg.Generation
}

// acpHostEnvironment is the agent's environment on a host. The host inherits
// the environment of the chat owner that started it; the agent must not see
// that chat's worktree or terminal pane as its own.
func acpHostEnvironment(env []string, dir string) []string {
	env = slices.DeleteFunc(env, func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return name == "PWD" || name == "OLDPWD" || name == "TMUX_PANE"
	})
	return append(env, "PWD="+dir)
}

func acpHostReplaceID(line []byte, id jsontext.Value) ([]byte, error) {
	var message map[string]jsontext.Value
	if err := json.Unmarshal(line, &message, jsontext.AllowInvalidUTF8(true)); err != nil {
		return nil, err
	}
	if message == nil {
		return nil, errors.New("JSON-RPC message is not an object")
	}
	message["id"] = id
	return acpHostLine(message), nil
}

func acpHostLine(message any) []byte {
	data, err := json.Marshal(message, jsontext.AllowInvalidUTF8(true))
	if err != nil {
		return nil
	}
	return append(data, '\n')
}

// All sessions share stderr, so only the process status belongs to each chat.
func (h *acpHost) agentExited(status string) {
	line := acpHostLine(map[string]any{"jsonrpc": "2.0", "method": acpAgentExited, "params": map[string]string{"status": status}})
	h.mu.Lock()
	owners := slices.Collect(maps.Keys(h.owners))
	h.mu.Unlock()
	for _, owner := range owners {
		_ = owner.conn.SetWriteDeadline(time.Now().Add(time.Second))
		owner.send(line)
		_ = owner.conn.Close()
	}
}
