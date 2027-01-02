package localruntime

import (
	"bytes"
	"container/list"
	"context"
	"crypto/rand"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"

	"go.kenn.io/forge/internal/procutil"
	"go.kenn.io/forge/internal/tracing"
)

// ACPChat is the daemon attachment to an execution-host-owned conversation.
type ACPChat interface {
	Snapshot() ([]byte, error)
	// History returns earlier transcript messages [before-limit, before) as
	// a {"history": ...} client frame.
	History(beforeID string, limit int) ([]byte, error)
	Updates(after uint64) (ACPBatch, error)
	// Page returns the published state with transcript messages
	// [after, after+limit) in place of the recent window.
	Page(after, limit int) ([]byte, error)
	Subscribe() (<-chan struct{}, func())
	Command(ACPCommand) error
	Prompt(string, ACPSender) error
	Stop(context.Context) error
	Detach()
	Done() <-chan struct{}
	ExitCode() int
	// Parked reports that the chat's owner parked it after Done: its saved
	// session stays for a reload, so it has not exited.
	Parked() bool
}

// ACP owns the SDK connection inside the durable ACP owner process.
type ACP struct {
	turnMu sync.Mutex
	// persistMu serializes disk saves and guards the savedBase..journalBytes
	// fields below. Lock order is always turnMu -> persistMu -> mu so disk
	// fsyncs never block concurrent readers or permission requests on mu.
	persistMu  sync.Mutex
	cancelling bool
	mu         sync.Mutex
	// bg tracks background goroutines and active prompt submissions so Stop
	// and test cleanup wait for them before removing state files. stopped
	// prevents new work from joining bg once the chat has disconnected.
	bg              sync.WaitGroup
	stopped         bool
	cmd             *exec.Cmd
	stdin           io.WriteCloser
	stdout          io.ReadCloser
	input           *acpLineLimitReader
	stderr          *acpStderrTail
	hostExit        chan string
	done            chan struct{}
	client          *acpsdk.ClientSideConnection
	promptWritten   chan error
	nextRequest     int
	permissions     map[string]chan acpsdk.RequestPermissionOutcome
	elicitations    map[string]chan acpsdk.UnstableCreateElicitationResponse
	subscribers     map[chan struct{}]struct{}
	state           ACPState
	imagesSupported bool
	agentName       string
	loadSession     bool
	saveConfig      func(map[string]string) error
	kill            func(*os.Process) error // nil uses killSessionProcess
	sessionID       string
	exitCode        int
	promptIndex     *int
	recordPath      string
	revision        uint64
	// usedAt is the last change to the chat, viewers counts browsers that
	// have it open, and viewedAt is when the last one stopped; parked records
	// that the owner parked the chat. See acp_idle.go.
	usedAt   time.Time
	viewers  int
	viewedAt time.Time
	parked   bool
	// closing records that this owner stopped the agent. A nil cmd
	// means the agent runs on a shared host. See acp_host.go.
	closing bool

	// Latest published version of each entry, ordered by change time.
	messageChanges list.List
	messageIndex   map[string]*list.Element
	messageCursor  uint64
	// messageReset records the cursor of the last transcript truncation
	// (such as a mirrored Claude /rewind), so incremental readers reload a
	// fresh snapshot instead of keeping removed entries.
	messageReset uint64
	// turnCompleted records a finished prompt turn in this process. A loaded
	// session starts idle so reopening it never announces a new completion.
	turnCompleted bool
	// heldBytes is the unpublished suffix of the last assistant message; see
	// acp_delivery.go. heldSeq changes whenever a new message starts holding.
	heldBytes        int
	heldSeq          uint64
	lastTextDelivery time.Time
	textDelivery     *time.Timer
	saveQueued       bool
	// savedBase is the snapshot this owner last wrote; empty until it writes
	// one. savedCursor and savedMetadata describe what the last save held,
	// and the byte counts decide when the journal is rewritten as a
	// snapshot. See acp_journal.go.
	savedBase     string
	savedCursor   uint64
	savedMetadata [32]byte
	snapshotBytes int
	journalBytes  int
	// replaying drops the agent's history replay during session/load: the
	// saved transcript, not the replay, is the conversation of record.
	replaying bool
	// importing keeps the replay's conversation while an imported session
	// loads: it has no saved transcript, so the replay is its history.
	importing bool
	// external is a turn the agent started itself after a steering request.
	// It ends when the agent reports an idle thread after an active one.
	external     *acpExternalTurn
	threadStatus string
	// promptSteering records an agent that steers with a session/prompt sent
	// during the turn instead of the steering extension. promptSteer is the
	// newest such steer: only its response ends the turn. See steer.
	promptSteering bool
	promptSteer    string
	// reportsThreadStatus records that the agent reports Codex thread
	// status, the only signal for when a turn it started itself ends.
	reportsThreadStatus bool
	// terminals holds the tool calls whose command terminal is open; true
	// marks a command that went to the background. agentTurn is a turn the
	// agent started itself, which only an agent that reportsTurnCost can end.
	// See acp_background.go.
	terminals map[string]bool
	// wakeups holds when each prompt Claude scheduled for itself is due, by job
	// ID; a repeating job is due when it has surely ended. A zero time never
	// expires.
	wakeups map[string]time.Time
	// stepsCalls holds agy update_steps calls that have not finished; see
	// acp_antigravity.go.
	stepsCalls      map[string]bool
	agentTurn       bool
	reportsTurnCost bool
	// takeoverPending records a turn the agent started after a steer that
	// no thread status has confirmed yet; the next active status claims it.
	takeoverPending bool
	// steerPromptResult is the original prompt's outcome while an in-flight
	// supervised steer may still continue the same turn.
	steerPromptResult *acpTurnResult
	// beforePromptWrite lets tests stop the owner between saving a prompt or
	// a steer as sending and writing it. It is nil in production.
	beforePromptWrite func()
	// onConfigLockContention lets tests observe a settings command encountering the held turn lock.
	onConfigLockContention func()
	// beforePromptStart lets tests run between a submission finding the chat
	// idle and starting its prompt. It is nil in production.
	beforePromptStart func()
	// beforeAllowanceCancel lets tests run between a turn using up its
	// allowance and the cancel that ends it.
	beforeAllowanceCancel func()
	// beforePersistWrite lets tests observe or pause disk writes in
	// writePersist without holding mu. It is nil in production.
	beforePersistWrite func()
	// The running turn's clock: stopClock stops its ticker, activeSince is
	// when it last started counting (zero while blocked), clockSaved is when
	// it last saved the session, and turnStart indexes the turn's first
	// message.
	stopClock   chan struct{}
	activeSince time.Time
	clockSaved  time.Time
	turnStart   int
}

// acpExternalTurn is a turn the agent started after a steer. Its idle status
// settles the shared turn once the original prompt has completed.
type acpExternalTurn struct {
	promptDone bool
	result     acpTurnResult
}

// ErrACPAgentUnavailable rejects a prompt before anything is written to a
// disconnected agent. The owner RPC carries only its text, so attachments
// restore the sentinel. A running turn is never a reason to reject input.
var ErrACPAgentUnavailable = errors.New("ACP agent is disconnected")

// ErrACPCannotReload refuses to start a chat a coordinator holds when its
// agent cannot load the saved session. Such a chat never continues in a new
// native session, so its coordinator's records stay true to the conversation.
var ErrACPCannotReload = errors.New("agent cannot reload the saved session")

// ErrACPAgentStartTimeout reports an agent that did not finish starting a
// chat's session within acpHandshakeTimeout.
var ErrACPAgentStartTimeout = errors.New("agent did not start in time")

// errACPNotIdle stops a turn from starting over another turn, a steering
// request, or a settings change; callers queue the prompt instead.
var errACPNotIdle = errors.New("ACP agent is not idle")

// ACPTurn retains the actual outcome at the first entry of a transcript turn.
type ACPTurn struct {
	StopReason string `json:"stopReason,omitempty"`
	Error      string `json:"error,omitempty"`
}

type ACPMessage struct {
	ID           string `json:"id"`
	PreviousID   string `json:"previousId"`
	Version      uint64 `json:"version"`
	SubmissionID string `json:"submissionId,omitempty"`
	// Sender names who submitted a user message. Transcripts saved before
	// senders were recorded leave it nil.
	Sender     *ACPSender   `json:"sender,omitempty"`
	Turn       *ACPTurn     `json:"turn,omitzero" doc:"This entry starts a turn that runs until the next marked entry. Normal completion has stopReason end_turn and no error; no result means unknown completion. Select the last assistant entry within that range. Older unmarked history remains unknown."`
	Role       string       `json:"role"`
	Text       string       `json:"text"`
	Images     []ACPContent `json:"images,omitempty"`
	CreatedAt  string       `json:"createdAt"`
	ToolCallID string       `json:"toolCallId,omitempty"`
	Status     string       `json:"status,omitempty"`
	// Subagent marks a tool call that runs a delegated agent. ParentToolCallID
	// links a tool call made inside such a subagent back to it.
	Subagent         bool   `json:"subagent,omitempty"`
	ParentToolCallID string `json:"parentToolCallId,omitempty"`
	// MessageID is the agent's message identity; a new ID starts a new message.
	MessageID string `json:"messageId,omitempty"`
	// Content is a non-text block the agent sent, shown as its own entry.
	Content *ACPContent `json:"content,omitempty"`
	// Tool call details.
	Kind        string            `json:"kind,omitempty"`
	ToolContent []ACPToolContent  `json:"toolContent,omitempty"`
	Locations   []ACPToolLocation `json:"locations,omitempty"`
	RawInput    string            `json:"rawInput,omitempty"`
	RawOutput   string            `json:"rawOutput,omitempty"`
	// DetailsOmitted marks a tool call whose details the chat socket left out
	// of an opening state or history page. The owner never sets it.
	DetailsOmitted bool `json:"detailsOmitted,omitempty" doc:"The chat socket left out this tool call's input, output, and non-inline content; a toolDetails command returns them."`
	// InlineMedia holds local media files referenced from Markdown in Text,
	// resolved on the execution host by the chat socket, keyed by their
	// Markdown destination. The owner never sets it.
	InlineMedia map[string]ACPContent `json:"inlineMedia,omitempty" doc:"Local media files referenced from Markdown in text, keyed by their Markdown destination, resolved by the chat socket."`
}
type ACPPermissionOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
}
type ACPPermission struct {
	ID      string                `json:"id"`
	Title   string                `json:"title"`
	Options []ACPPermissionOption `json:"options"`
	// Tool call details. Published state fills what the request left out from
	// the transcript's entry for the call.
	ToolContent []ACPToolContent  `json:"toolContent,omitempty"`
	Locations   []ACPToolLocation `json:"locations,omitempty"`
	RawInput    string            `json:"rawInput,omitempty"`
	// toolCallID is the tool call the agent asks to run.
	toolCallID string
}

// ACPElicitation is a pending form-mode elicitation. Its schema is the
// restricted primitive-property JSON Schema the agent sent.
type ACPElicitation struct {
	ID      string               `json:"id"`
	Message string               `json:"message"`
	Schema  ACPElicitationSchema `json:"schema"`
}
type ACPElicitationSchema struct {
	Title       string         `json:"title,omitempty"`
	Description string         `json:"description,omitempty"`
	Properties  map[string]any `json:"properties"`
	Required    []string       `json:"required,omitempty"`
}

// ACPCommandInfo is one slash command the agent currently advertises. Users
// invoke it by sending "/name" followed by any input as a prompt.
type ACPCommandInfo struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	InputHint   string `json:"inputHint,omitempty"`
}
type ACPConfigChoice struct {
	Value   string            `json:"value,omitempty"`
	Name    string            `json:"name"`
	Group   string            `json:"group,omitempty"`
	Options []ACPConfigChoice `json:"options,omitempty"`
}
type ACPConfigOption struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	Description  string            `json:"description,omitempty"`
	Category     string            `json:"category,omitempty"`
	Type         string            `json:"type"`
	CurrentValue string            `json:"currentValue"`
	Options      []ACPConfigChoice `json:"options"`
}

// ACPState is a chat's published state. It has no methods: the HTTP API
// embeds it in a response body, and huma cannot add that body's $schema link
// when an embedded field has methods (reflect.StructOf, Go issue 15924).
type ACPState struct {
	ConfigOptions []ACPConfigOption `json:"configOptions"`
	Commands      []ACPCommandInfo  `json:"commands"`
	// Plan is the agent's current plan; each update replaces it.
	Plan        []ACPPlanEntry `json:"plan"`
	Configuring bool           `json:"configuring"`
	Messages    []ACPMessage   `json:"messages"`
	// MessageOffset is the transcript index of Messages[0] in a published
	// update; MessageCount is the length of the whole transcript.
	MessageOffset int              `json:"messageOffset"`
	MessageCount  int              `json:"messageCount"`
	MessageCursor uint64           `json:"messageCursor"`
	LastMessageID string           `json:"lastMessageId"`
	Permissions   []ACPPermission  `json:"permissions"`
	Elicitations  []ACPElicitation `json:"elicitations"`
	Busy          bool             `json:"busy"`
	// Background is true while the agent works outside a prompt turn: a
	// command it sent to the background runs, or a turn it started itself
	// does. Only published state sets it; see acp_background.go.
	Background bool `json:"background,omitempty"`
	// AgentTurn is true while a turn the agent started itself runs, which a
	// stop request can interrupt. Only published state sets it.
	AgentTurn bool `json:"agentTurn,omitempty"`
	// Stopping is true from a stop request until the turn ends.
	Stopping  bool `json:"stopping"`
	Connected bool `json:"connected"`
	// Dormant marks a chat whose agent is not running, served from its saved
	// session; the next command that needs the agent starts it. Starting is
	// true while that start runs. Only the daemon sets them.
	Dormant  bool `json:"dormant,omitempty"`
	Starting bool `json:"starting,omitempty"`
	// ExternalReadOnly marks a chat mirroring an agent that runs outside Forge in
	// a terminal Forge cannot type into, so it takes no input until that agent
	// exits.
	ExternalReadOnly bool `json:"externalReadOnly,omitempty"`
	// ExternalAwaitingInput marks a chat mirroring an agent whose turn waits
	// for an approval or an answer given where that agent runs.
	ExternalAwaitingInput bool   `json:"externalAwaitingInput,omitempty"`
	AgentExit             string `json:"agentExit,omitempty"`
	AgentExitOutput       string `json:"agentExitOutput,omitempty"`
	AgentNoRestart        bool   `json:"agentNoRestart,omitempty"`
	// Notices explain a degraded but usable session start. They are not
	// errors: the chat works, and they last for the life of the session.
	Notices []string `json:"notices,omitempty"`
	Error   string   `json:"error"`
	// ErrorCode and ErrorData keep an agent's JSON-RPC error details.
	ErrorCode *int   `json:"errorCode,omitempty"`
	ErrorData string `json:"errorData,omitempty"`
	// Queue holds prompts waiting for the running turn to end. It drains one
	// prompt per completed turn and pauses when a turn does not end normally.
	Queue       []ACPQueuedPrompt `json:"queue"`
	QueuePaused bool              `json:"queuePaused"`
	// SteeringSupported reports that the agent takes steers, through its
	// steering extension or as a prompt sent during the turn. Steers holds
	// prompts accepted to steer the running turn, oldest first. Steering is
	// true while Steers is not empty.
	SteeringSupported bool              `json:"steeringSupported"`
	Steering          bool              `json:"steering"`
	Steers            []ACPQueuedPrompt `json:"steers"`
	// RuntimeGeneration names this owner process. Request IDs carry it, so an
	// answer meant for an earlier agent process is recognized as stale.
	RuntimeGeneration string `json:"runtimeGeneration"`
	// Answered holds the newest answered permission and elicitation requests,
	// so a retried answer gets the same result. Only the owner and its saved
	// session hold it; published state leaves it out.
	Answered []ACPAnsweredRequest `json:"answered,omitempty"`
	// Sending is the identified prompt being written to the agent. It is
	// saved before the write, so an owner that stops before recording the
	// message leaves it behind for the replacement to queue again.
	Sending *ACPQueuedPrompt `json:"sending,omitempty"`
	// Withdrawn holds submission IDs removed from the queue or confirmed
	// undelivered. Uncertain holds steer IDs the agent might have received.
	// Neither kind can be retried under the same submission ID.
	Withdrawn []string `json:"withdrawn,omitempty"`
	Uncertain []string `json:"uncertain,omitempty"`
	// Turns records the newest prompt turns; see ACPTurnRecord.
	Turns []ACPTurnRecord `json:"turns,omitempty"`
	// Supervision names the coordinator supervising this chat; see
	// acp_supervision.go. It is nil for a chat no coordinator has claimed.
	Supervision *ACPSupervision `json:"supervision,omitempty"`
	// Blocked is true while the running turn waits only for a person to
	// answer a permission or elicitation; see acp_allowance.go.
	Blocked bool `json:"blocked"`
}
type ACPQueuedPrompt struct {
	ID     string       `json:"id"`
	Text   string       `json:"text"`
	Images []ACPContent `json:"images,omitempty"`
	Sender ACPSender    `json:"sender"`
	// Generation is the supervision generation a coordinator's prompt was
	// submitted under, and Allowance bounds the turn it starts; see
	// acp_allowance.go. Both are zero for people's prompts.
	Generation uint64 `json:"generation,omitempty"`
	Allowance  int64  `json:"allowanceMillis,omitempty"`
	// SteerTarget pins a supervised steer to the submission it may join.
	SteerTarget string `json:"steerTarget,omitempty"`
	// Refused is why this queued prompt could not be sent. It waits at the
	// head of the paused queue until a person retries, edits, or removes it.
	Refused string `json:"refused,omitempty"`
	// A restored answer can run ahead of a paused backlog until the
	// next stop, failure or reload. This permission stays with the owner.
	sendWhilePaused bool
}

// Sender kinds. People use Forge's own clients; coordinators are agents that
// submit through Forge, whether or not they supervise the chat.
const (
	ACPSenderUser        = "user"
	ACPSenderCoordinator = "coordinator"
)

// ACPSender identifies who submitted a prompt. Name is the coordinator's,
// when Forge knows it.
type ACPSender struct {
	Kind string `json:"kind" enum:"user,coordinator"`
	Name string `json:"name,omitempty"`
}

func (s ACPSender) coordinator() bool { return s.Kind == ACPSenderCoordinator }

// SenderKind is the kind of sender command comes from: a coordinator's when
// it names a supervision generation or comes from an agent's tool, and a
// person's otherwise.
func (c ACPCommand) SenderKind() string {
	if c.Generation != 0 || c.FromAgent {
		return ACPSenderCoordinator
	}
	return ACPSenderUser
}

type ACPCommand struct {
	Type string `json:"type"`
	// Mode chooses how a prompt is submitted: send (the default), queue, or
	// steer. A send while a turn is running queues instead of failing.
	Mode        string       `json:"mode,omitempty"`
	Text        string       `json:"text,omitempty"`
	Images      []ACPContent `json:"images,omitempty"`
	ID          string       `json:"id,omitempty"`
	OptionID    string       `json:"optionId,omitempty"`
	Value       string       `json:"value,omitempty"`
	SteerTarget string       `json:"steerTarget,omitempty"`
	// BeforeID and Limit select a history page.
	BeforeID string `json:"beforeId,omitempty"`
	Limit    int    `json:"limit,omitempty"`
	// Action and Content answer an elicitation. Content is the accepted form
	// values as a JSON object; it stays raw so the owner RPC can carry it.
	Action  string         `json:"action,omitempty"`
	Content jsontext.Value `json:"content,omitempty"`
	// Generation is the supervision generation the sender holds. Supervised
	// sessions reject input whose generation differs.
	Generation uint64 `json:"generation,omitempty"`
	// Supervisor names the coordinator claiming supervision.
	Supervisor string `json:"supervisor,omitempty"`
	// AllowanceMillis bounds the active time of a supervised prompt's turn;
	// see acp_allowance.go. Only the supervisor's prompts may set it.
	AllowanceMillis int64 `json:"allowanceMillis,omitempty"`
	// Index is the queue position a move command puts a prompt at.
	Index int `json:"index,omitempty"`
	// FromAgent marks input an agent submits through a Forge tool without
	// supervising the chat. Clients cannot set it: input that carries neither
	// a generation nor FromAgent is a person's.
	FromAgent bool `json:"-"`
}

func startACPSession(ctx context.Context, command []string, cwd string, extraStrip []string, env map[string]string, mcpServers []acpsdk.McpServer, saved *acpSavedSession, onInitialized func(agentName string)) (*ACP, error) {
	// An agent's configured variables apply after credentials are removed.
	process, err := startACPProcess(command, cwd, procutil.MergeEnvironment(SessionEnvironment(os.Environ(), extraStrip), env))
	if err != nil {
		return nil, err
	}
	// The owner's own stderr is gone with its terminal, so the tail is kept to
	// explain a failed start.
	a := newACP(process.stdin, process.stdout, &acpStderrTail{out: os.Stderr, done: make(chan struct{})})
	a.cmd = process.cmd
	go a.stderr.drain(process.stderr, a.done)
	return a.connect(ctx, cwd, mcpServers, saved, onInitialized)
}

// acpProcess is a started ACP agent with its protocol pipes.
type acpProcess struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.ReadCloser
	// stderr is the agent's diagnostics, never protocol messages; the caller
	// drains it.
	stderr *os.File
}

// startACPProcess starts an ACP agent in cwd with env, in its own process
// group. Its stderr is a pipe of its own, which, unlike an io.Writer, keeps
// cmd.Wait from waiting on descendants that inherit it.
func startACPProcess(command []string, cwd string, env []string) (acpProcess, error) {
	executable, err := resolveExecutable(command[0])
	if err != nil {
		return acpProcess{}, err
	}
	cmd := procutil.Command(executable, command[1:]...)
	cmd.Dir = cwd
	cmd.Env = env
	configureACPProcess(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return acpProcess{}, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return acpProcess{}, err
	}
	stderrRead, stderrWrite, err := os.Pipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return acpProcess{}, err
	}
	cmd.Stderr = stderrWrite
	err = cmd.Start()
	_ = stderrWrite.Close()
	if err != nil {
		_ = stderrRead.Close()
		_ = stdin.Close()
		_ = stdout.Close()
		return acpProcess{}, err
	}
	return acpProcess{cmd: cmd, stdin: stdin, stdout: stdout, stderr: stderrRead}, nil
}

// startACPHostSession starts a chat on a shared agent host: conn carries the
// agent's protocol, and the host answers initialize for the process it shares.
func startACPHostSession(ctx context.Context, conn io.ReadWriteCloser, cwd string, mcpServers []acpsdk.McpServer, saved *acpSavedSession, onInitialized func(agentName string)) (*ACP, error) {
	stderr := &acpStderrTail{out: io.Discard, done: make(chan struct{})}
	close(stderr.done)
	a := newACP(conn, conn, stderr)
	a.hostExit = make(chan string, 1)
	return a.connect(ctx, cwd, mcpServers, saved, onInitialized)
}

func newACP(stdin io.WriteCloser, stdout io.ReadCloser, stderr *acpStderrTail) *ACP {
	a := &ACP{stdin: stdin, stdout: stdout, stderr: stderr, done: make(chan struct{}), permissions: make(map[string]chan acpsdk.RequestPermissionOutcome), elicitations: make(map[string]chan acpsdk.UnstableCreateElicitationResponse), subscribers: make(map[chan struct{}]struct{}), exitCode: -1}
	a.state.RuntimeGeneration = rand.Text()[:12]
	return a
}

// acpInitializeRequest is the initialize every Forge client sends, so a shared
// host's answer fits each chat it serves.
func acpInitializeRequest() acpsdk.InitializeRequest {
	return acpsdk.InitializeRequest{
		ProtocolVersion: acpsdk.ProtocolVersionNumber,
		ClientInfo:      &acpsdk.Implementation{Name: "kenn-forge", Version: "1"},
		// Forge renders form elicitations in chat; URL mode is not offered.
		// Command output streams as terminal_output_delta tool call metadata.
		ClientCapabilities: acpsdk.ClientCapabilities{
			Elicitation: &acpsdk.ElicitationCapabilities{Form: &acpsdk.ElicitationFormCapabilities{}},
			Meta:        map[string]any{"terminal_output_delta": true},
		},
	}
}

// open starts the protocol connection over the agent's pipes and the waiter
// that notices its exit.
func (a *ACP) open() {
	a.openWithQueueLimit(acpNotificationLimit)
}

func (a *ACP) openWithQueueLimit(limit int) {
	a.input = newACPLineLimitReader(a.stdout)
	a.input.queueLimit = limit
	a.input.marker = "_forge/drain/" + rand.Text()
	a.input.drained = make(chan struct{}, 1)
	a.input.stop = make(chan struct{})
	a.client = acpsdk.NewClientSideConnection(a, a, a.input)
	go a.wait()
}

// connect initializes the agent and creates or loads the chat's session.
// onInitialized, if not nil, learns the agent's name once it answers initialize,
// before the session starts.
func (a *ACP) connect(ctx context.Context, cwd string, mcpServers []acpsdk.McpServer, saved *acpSavedSession, onInitialized func(agentName string)) (*ACP, error) {
	a.open()
	initCtx, cancel := context.WithTimeout(ctx, acpHandshakeTimeout)
	defer cancel()
	step := "initialize"
	_, stepSpan := acpTracer.Start(initCtx, "acp.agent.initialize")
	initialized, err := a.client.Initialize(initCtx, acpInitializeRequest())
	if err == nil && initialized.ProtocolVersion != acpsdk.ProtocolVersionNumber {
		err = fmt.Errorf("unsupported ACP protocol version %d (expected %d)", initialized.ProtocolVersion, acpsdk.ProtocolVersionNumber)
	}
	tracing.EndSpan(stepSpan, err)
	var notices []string
	if err == nil && len(mcpServers) > 0 && !initialized.AgentCapabilities.McpCapabilities.Http {
		// Forge tools are optional; the agent still works with its own tools.
		mcpServers = []acpsdk.McpServer{}
		notices = append(notices, acpNoHTTPMCPNotice)
	}
	if err == nil {
		steering, _ := initialized.Meta["steering"].(map[string]any)
		a.state.SteeringSupported = steering["supported"] == true
		a.promptSteering = !a.state.SteeringSupported && acpSteersWithPrompt(initialized.AgentInfo)
		a.state.SteeringSupported = a.state.SteeringSupported || a.promptSteering
		if initialized.AgentInfo != nil {
			a.agentName = initialized.AgentInfo.Name
		}
		a.imagesSupported = initialized.AgentCapabilities.PromptCapabilities.Image
		a.loadSession = initialized.AgentCapabilities.LoadSession
		if onInitialized != nil {
			onInitialized(a.agentName)
		}
		// Never silently discard native context after an agent previously
		// supported resume. A chat that never supported it may still show its
		// saved transcript in a new session, unless a coordinator holds it.
		load := saved != nil && initialized.AgentCapabilities.LoadSession
		imported := saved != nil && saved.Import
		if saved != nil && (saved.LoadSession || saved.State.Supervision.held()) && !initialized.AgentCapabilities.LoadSession {
			err = ErrACPCannotReload
		} else if load {
			a.mu.Lock()
			a.sessionID = saved.SessionID
			a.replaying = true
			a.importing = imported
			a.mu.Unlock()
			var loaded acpsdk.LoadSessionResponse
			step = "session/load"
			_, stepSpan = acpTracer.Start(initCtx, "acp.agent.session_load")
			loaded, err = a.client.LoadSession(initCtx, acpsdk.LoadSessionRequest{Cwd: cwd, McpServers: mcpServers, SessionId: acpsdk.SessionId(saved.SessionID)})
			tracing.EndSpan(stepSpan, err)
			a.mu.Lock()
			a.replaying = false
			a.importing = false
			if err == nil {
				a.state.ConfigOptions = acpConfigOptions(loaded.ConfigOptions)
				// An imported session's history is the replay just received,
				// all of it shown at once rather than paced like live output.
				if imported {
					a.releaseHeldTextLocked()
				} else {
					a.restoreTranscriptLocked(saved.State)
				}
			}
			a.mu.Unlock()
			// An agent may store a session only at its first prompt, as
			// Claude Code does, so a session that never received one cannot
			// be loaded. It holds no agent context, so a new session loses
			// nothing. A session chosen to resume, or a mirrored agent's that
			// was prompted, must not quietly become a new one.
			if requestErr, ok := errors.AsType[*acpsdk.RequestError](err); ok && requestErr.Code == acpResourceNotFound &&
				!statePrompted(saved.State) && !saved.AgentPrompted && (!imported || saved.Mirrored) {
				load, err = false, nil
				// The new session's updates may arrive before its ID does.
				a.mu.Lock()
				a.sessionID = ""
				a.mu.Unlock()
			}
		}
		if err == nil && !load {
			var created acpsdk.NewSessionResponse
			step = "session/new"
			_, stepSpan = acpTracer.Start(initCtx, "acp.agent.session_new")
			created, err = a.client.NewSession(initCtx, acpsdk.NewSessionRequest{Cwd: cwd, McpServers: mcpServers})
			if err == nil && created.SessionId == "" {
				err = errors.New("ACP agent returned no session ID")
			}
			tracing.EndSpan(stepSpan, err)
			a.mu.Lock()
			a.sessionID = string(created.SessionId)
			a.state.ConfigOptions = acpConfigOptions(created.ConfigOptions)
			if saved != nil {
				a.restoreTranscriptLocked(saved.State)
				if !initialized.AgentCapabilities.LoadSession {
					notices = append(notices, "This agent cannot reload its previous session, so it continues in a new session without that context.")
				}
			}
			a.mu.Unlock()
		}
	}
	if err != nil {
		switch {
		case errors.Is(initCtx.Err(), context.DeadlineExceeded):
			err = fmt.Errorf("%w: no answer to %s: %w", ErrACPAgentStartTimeout, step, initCtx.Err())
		case ctx.Err() != nil:
			err = ctx.Err()
		}
		// An agent that closed its output has usually exited; its exit code
		// and last diagnostics explain why.
		select {
		case <-a.client.Done():
			select {
			case <-a.done:
				if code := a.ExitCode(); code >= 0 && a.cmd != nil {
					err = fmt.Errorf("%w (agent exited with code %d)", err, code)
				}
			case <-time.After(time.Second):
			}
		default:
		}
		_ = a.Stop(context.WithoutCancel(ctx))
		return nil, fmt.Errorf("initialize ACP agent: %w", a.withDiagnostics(err))
	}
	a.mu.Lock()
	a.state.Connected = true
	a.state.Notices = notices
	a.changedLocked()
	a.mu.Unlock()
	return a, nil
}

// acpResourceNotFound is ACP's JSON-RPC error code for a missing resource,
// such as a session the agent has no record of.
const acpResourceNotFound = -32002

// statePrompted reports whether the agent may have received a prompt in this
// session: the transcript records one, or one was being written.
func statePrompted(s ACPState) bool {
	return s.Sending != nil || slices.ContainsFunc(s.Messages, func(m ACPMessage) bool { return m.Role == "user" })
}

// acpHandshakeTimeout bounds each start: initialization and the session it
// creates or loads.
var acpHandshakeTimeout = 30 * time.Second

// acpStderrTailBytes bounds the agent diagnostics a start failure reports.
const acpStderrTailBytes = 2048

// acpStderrDrainGrace bounds how long an exited agent's stderr stays open
// for a detached descendant that inherited it.
const acpStderrDrainGrace = time.Second

// acpStderrTail forwards an agent's stderr and keeps its end. done closes
// once the stderr pipe is closed.
type acpStderrTail struct {
	out  io.Writer
	done chan struct{}
	mu   sync.Mutex
	tail []byte
}

// drain copies read until every writer closes it, or until a grace period
// after exited closes, so a detached descendant cannot hold the pipe open.
func (t *acpStderrTail) drain(read *os.File, exited <-chan struct{}) {
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		_, _ = io.Copy(t, read)
	}()
	select {
	case <-copied:
	case <-exited:
		select {
		case <-copied:
		case <-time.After(acpStderrDrainGrace):
		}
	}
	_ = read.Close()
	<-copied
	close(t.done)
}

func (t *acpStderrTail) Write(p []byte) (int, error) {
	// A closed terminal must not stop the agent's diagnostics from draining.
	_, _ = t.out.Write(p)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.tail = append(t.tail, p...)
	if over := len(t.tail) - acpStderrTailBytes; over > 0 {
		t.tail = t.tail[over:]
	}
	return len(p), nil
}

func (t *acpStderrTail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(strings.ToValidUTF8(string(t.tail), ""))
}

// withDiagnostics adds the end of the agent's stderr to a start failure.
// Call it after Stop, so diagnostics written just before the exit drain first.
func (a *ACP) withDiagnostics(err error) error {
	select {
	case <-a.stderr.done:
	case <-time.After(acpStderrDrainGrace + time.Second):
	}
	if tail := a.stderr.String(); tail != "" {
		return fmt.Errorf("%w; agent stderr: %s", err, tail)
	}
	return err
}

func (a *ACP) Done() <-chan struct{} { return a.done }
func (a *ACP) ExitCode() int         { a.mu.Lock(); defer a.mu.Unlock(); return a.exitCode }

const acpNoHTTPMCPNotice = "This agent does not accept HTTP MCP servers, so Forge tools are unavailable in its chats."

// TestACP checks the same handshake used by workspace launches without retaining
// a process or creating a workspace. The agent gets an empty temporary directory.
// A usable agent with reduced capabilities returns a warning and no error.
func (m *Manager) TestACP(ctx context.Context, command []string, disableForgeTools bool, env map[string]string) (string, error) {
	if len(command) == 0 || strings.TrimSpace(command[0]) == "" {
		return "", errors.New("ACP executable is required")
	}
	cwd, err := os.MkdirTemp("", "forge-acp-test-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(cwd)
	servers := m.agentMCPServers()
	if disableForgeTools {
		servers = []acpsdk.McpServer{}
	}
	agent, err := startACPSession(ctx, agentCommand(command, env), cwd, m.currentStripEnvVars(), env, servers, nil, nil)
	if err != nil {
		return "", err
	}
	agent.mu.Lock()
	warning := strings.Join(agent.state.Notices, " ")
	agent.mu.Unlock()
	return warning, agent.Stop(context.WithoutCancel(ctx))
}

const acpStopExitGrace = 5 * time.Second

// acpSelfExitGrace bounds how long an agent that closed its stdout may take to
// exit by itself, so its own exit status is the one reported.
const acpSelfExitGrace = time.Second

// goLocked starts fn in a tracked background goroutine unless the chat has
// stopped. Callers hold a.mu.
func (a *ACP) goLocked(fn func()) bool {
	if a.stopped {
		return false
	}
	a.bg.Go(fn)
	return true
}

func (a *ACP) waitBackground(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		a.bg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (a *ACP) Stop(ctx context.Context) error {
	a.mu.Lock()
	if !a.closing && a.input != nil {
		close(a.input.stop)
	}
	a.closing = true
	a.mu.Unlock()
	if a.cmd == nil {
		// Wait for the host to mark this chat's sessions closing before
		// another start can try to load them. Bound the wait for a stuck host.
		if conn, ok := a.stdin.(*net.UnixConn); ok && conn.SetReadDeadline(time.Now().Add(acpStopExitGrace)) == nil && conn.CloseWrite() == nil {
			defer conn.Close()
		} else {
			_ = a.stdin.Close()
		}
		select {
		case <-a.done:
			return a.waitBackground(ctx)
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	_ = a.stdin.Close()
	kill := a.kill
	if kill == nil {
		kill = killSessionProcess
	}
	err := kill(a.cmd.Process)
	_ = a.stdout.Close()
	if err != nil && !errors.Is(err, os.ErrProcessDone) {
		// An agent that exits once stdin closes can fail the kill (Windows reports access denied), so let the waiter confirm the exit.
		select {
		case <-a.done:
			return a.waitBackground(ctx)
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(acpStopExitGrace):
			return err
		}
	}
	select {
	case <-a.done:
		return a.waitBackground(ctx)
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Write observes the SDK's outgoing prompt write so reconnect acknowledgements
// are recorded only after the executable received the request. The SDK owns
// framing, IDs, dispatch, and all inbound protocol decoding.
func (a *ACP) Write(data []byte) (int, error) {
	n, err := a.stdin.Write(data)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	a.mu.Lock()
	waiting := a.promptWritten != nil
	a.mu.Unlock()
	if waiting && acpRequestMethod(data) == acpsdk.AgentMethodSessionPrompt {
		a.mu.Lock()
		if a.promptWritten != nil {
			a.promptWritten <- err
			a.promptWritten = nil
		}
		a.mu.Unlock()
	}
	return n, err
}

// acpRequestMethod reads the top-level "method" field of an outgoing JSON-RPC
// request without decoding a potentially large "params" payload.
func acpRequestMethod(data []byte) string {
	dec := jsontext.NewDecoder(bytes.NewReader(data))
	tok, err := dec.ReadToken()
	if err != nil || tok.Kind() != '{' {
		return ""
	}
	for dec.PeekKind() != '}' {
		key, err := dec.ReadToken()
		if err != nil || key.Kind() != '"' {
			return ""
		}
		if key.String() == "method" {
			val, err := dec.ReadToken()
			if err != nil || val.Kind() != '"' {
				return ""
			}
			return val.String()
		}
		if err := dec.SkipValue(); err != nil {
			return ""
		}
	}
	return ""
}

func (a *ACP) wait() {
	<-a.client.Done()
	_ = a.stdout.Close()
	var status string
	exitCode := 0
	if a.cmd != nil {
		exitCtx, cancel := context.WithTimeout(context.Background(), acpSelfExitGrace)
		if !errors.Is(a.input.err, io.EOF) {
			// The connection failed or was stopped while the agent still had
			// its stdout open, so the agent is not exiting by itself.
			cancel()
		}
		exitCode = waitExitCode(reapACPProcess(exitCtx, a.cmd))
		cancel()
		status = a.cmd.ProcessState.String()
	}
	a.mu.Lock()
	if !a.closing && a.recordPath != "" {
		a.mu.Unlock()
		if a.cmd != nil {
			select {
			case <-a.stderr.done:
			case <-time.After(acpStderrDrainGrace):
			}
		} else {
			// The SDK may dispatch the host notification after reporting EOF.
			select {
			case status = <-a.hostExit:
			case <-time.After(time.Second):
			}
		}
		a.mu.Lock()
	}
	a.stopped = true
	a.exitCode = exitCode
	a.state.Connected = false
	// A failed in-flight prompt may end the record first; a turn the agent
	// started itself has no prompt response to end it.
	a.endTurnRecordLocked("", errors.New(acpExitedDuringTurn))
	if a.state.Busy || a.backgroundLocked() {
		a.turnCompleted = false
	}
	a.state.Busy = false
	a.state.Stopping = false
	a.clearPendingLocked()
	// The steering loop settles any steers when its connection closes.
	a.external = nil
	a.takeoverPending = false
	a.terminals = nil
	a.wakeups = nil
	a.agentTurn = false
	a.state.QueuePaused = len(a.state.Queue) > 0
	a.releaseHeldTextLocked()
	park := !a.closing && a.recordPath != ""
	if park {
		a.parked = true
		a.state.AgentExit = "The agent exited unexpectedly."
		if status != "" {
			a.state.AgentExit = fmt.Sprintf("The agent exited unexpectedly (%s).", status)
		}
		if a.cmd != nil {
			a.state.AgentExitOutput = a.stderr.String()
		}
		a.state.AgentNoRestart = a.state.Supervision.held() && !a.loadSession
	}
	a.changedLocked()
	a.mu.Unlock()
	if park {
		a.saveTakenEffect("losing the agent connection")
	} else {
		_ = a.persist()
	}
	close(a.done)
}

func (a *ACP) changedLocked() {
	a.revision++
	a.usedAt = time.Now()
	for ch := range a.subscribers {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (a *ACP) Snapshot() ([]byte, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return json.Marshal(a.publishedStateLocked(), json.Deterministic(true))
}

func (a *ACP) Subscribe() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	a.mu.Lock()
	a.subscribers[ch] = struct{}{}
	ch <- struct{}{}
	a.mu.Unlock()
	return ch, func() { a.mu.Lock(); delete(a.subscribers, ch); a.mu.Unlock() }
}

func (a *ACP) Command(command ACPCommand) error {
	// Input commands apply the supervision gate under the lock that guards
	// their change, so authority cannot change between check and effect.
	// A person's cancel always passes; a coordinator's names its generation.
	switch command.Type {
	case "supervise":
		return a.supervise(command)
	case "takeover":
		return a.takeover(command.Generation)
	case "config":
		return a.configure(command.ID, command.Value, command.Generation)
	case "prompt":
		return a.submit(command)
	case "unqueue":
		return a.unqueue(command.ID, command.Generation)
	case "move":
		return a.move(command.ID, command.Index, command.Generation)
	case "start":
		return nil
	case "resume":
		return a.resumeQueue(command.Generation)
	case "dismiss_error":
		a.mu.Lock()
		a.setErrorLocked(nil)
		a.changedLocked()
		a.mu.Unlock()
		return a.persist()
	case "cancel":
		return a.cancel(command.Generation)
	case "permission":
		return a.answerPermission(command)
	case "elicitation":
		return a.answerElicitation(command)
	default:
		return errors.New("unknown ACP command")
	}
}

// Prompt submits text as a send: it starts a turn when idle and queues behind
// a running one. sender names who sent it: a person, or an agent using a
// Forge tool, which cannot add to a chat a coordinator supervises.
func (a *ACP) Prompt(text string, sender ACPSender) error {
	return a.submit(ACPCommand{Type: "prompt", Text: text, FromAgent: sender.coordinator()})
}

// errACPQueueChanged reports that a queued prompt was withdrawn or is no
// longer at the head of the queue when drain came to send it, or that the
// queue was paused; drain looks at the queue again.
var errACPQueueChanged = errors.New("the queue changed")

// startPromptLocked starts a turn for prompt, whose active time is bounded by
// its allowance, or unbounded when it is 0. The caller holds turnMu. A queued
// prompt leaves the queue in the same persisted update that records it as
// sent. A prompt sent at once checks its sender's generation again here,
// because a takeover needs only a.mu. Any prompt's allowance is armed only if
// its sender still holds the chat once the prompt is written. A queued prompt is sent only if it is
// still the head of the queue: recording it as sending reserves it under the
// same lock, so a withdrawal or a move either lands first or is refused. A
// prompt sent at once that finds the chat busy queues instead.
func (a *ACP) startPromptLocked(prompt ACPQueuedPrompt, queued bool) error {
	submissionID, images, generation := prompt.ID, prompt.Images, prompt.Generation
	a.persistMu.Lock()
	a.mu.Lock()
	// A queued prompt was checked when it was queued and runs whoever holds
	// the chat now; it only needs to still be the head of a queue nobody
	// stopped. A prompt sent at once checks its sender's generation again.
	if queued && (!a.queueReadyLocked() || a.state.Queue[0].ID != submissionID ||
		slices.Contains(a.state.Withdrawn, submissionID)) {
		a.mu.Unlock()
		a.persistMu.Unlock()
		return errACPQueueChanged
	}
	if err := a.supervisionGateLocked(generation); !queued && err != nil {
		a.mu.Unlock()
		a.persistMu.Unlock()
		return err
	}
	if !queued && generation == 0 && prompt.Sender.coordinator() && a.supervisedLocked() {
		// An agent using a Forge tool was admitted while nobody supervised the chat; a
		// claim needs only a.mu, so a coordinator may hold it now.
		a.mu.Unlock()
		a.persistMu.Unlock()
		return ErrACPSupervised
	}
	if !a.state.Connected {
		a.mu.Unlock()
		a.persistMu.Unlock()
		return ErrACPAgentUnavailable
	}
	if a.state.Busy || a.state.Configuring || a.state.Steering {
		if !queued {
			// The agent started a turn of its own since the submission found the chat idle.
			// The prompt queues under the lock its sender's generation was checked under, so
			// a takeover cannot slip in between and leave a former coordinator's work queued.
			a.enqueueLocked(prompt, false)
			a.goLocked(a.drain)
			a.mu.Unlock()
			a.persistMu.Unlock()
			a.saveTakenEffect("queueing a prompt")
			return nil
		}
		a.mu.Unlock()
		a.persistMu.Unlock()
		return errACPNotIdle
	}
	if len(images) > 0 && !a.imagesSupported {
		a.mu.Unlock()
		a.persistMu.Unlock()
		return errACPImagesUnsupported
	}
	prevError, prevErrorCode, prevErrorData := a.state.Error, a.state.ErrorCode, a.state.ErrorData
	a.state.Busy = true
	a.setErrorLocked(nil)
	if submissionID != "" {
		a.state.Sending = new(prompt)
		if err := a.persistWithLocksHeld(); err != nil {
			a.state.Sending = nil
			a.state.Busy = false
			a.state.Error, a.state.ErrorCode, a.state.ErrorData = prevError, prevErrorCode, prevErrorData
			a.mu.Unlock()
			a.persistMu.Unlock()
			return err
		}
	}
	a.cancelling = false
	// A prompt sent while a self-started turn stops is not itself stopping.
	a.state.Stopping = false
	// Status from here on describes this prompt, not an earlier takeover.
	a.takeoverPending = false
	a.releaseHeldTextLocked()
	a.promptIndex = new(len(a.state.Messages))
	written := make(chan error, 1)
	a.promptWritten = written
	a.mu.Unlock()
	a.persistMu.Unlock()
	if a.beforePromptWrite != nil {
		a.beforePromptWrite()
	}
	completed, err := a.writePrompt(prompt, written)
	if err != nil {
		a.mu.Lock()
		a.state.Busy = false
		a.promptIndex = nil
		a.promptWritten = nil
		a.setErrorLocked(err)
		a.state.Sending = nil
		if queued {
			// The prompt is still the head of the queue; drain pauses it.
			a.changedLocked()
			a.mu.Unlock()
			var persistErr error
			if submissionID != "" {
				persistErr = a.persist()
			}
			return errors.Join(err, persistErr)
		}
		// The prompt was accepted, so it waits at the head of the queue for a
		// person to resume it rather than failing.
		a.pauseQueueLocked()
		a.enqueueLocked(prompt, true)
		a.mu.Unlock()
		a.saveTakenEffect("queueing a prompt")
		return nil
	}
	a.mu.Lock()
	if a.cancelling {
		// Stop arrived while the prompt was being written, so the agent may
		// have received that cancel before this turn existed.
		a.goLocked(func() {
			_ = a.client.Cancel(context.Background(), acpsdk.CancelNotification{SessionId: acpsdk.SessionId(a.sessionID)})
		})
	}
	message := promptMessage(prompt)
	messageIndex := *a.promptIndex
	a.promptIndex = nil
	// The agent's reply can arrive before the write returns. The prompt goes
	// before it, so the indexes of those messages shift up by one.
	a.insertMessageLocked(messageIndex, message)
	if submissionID != "" {
		a.state.Queue = slices.DeleteFunc(a.state.Queue, func(queued ACPQueuedPrompt) bool { return queued.ID == submissionID })
	}
	a.state.Sending = nil
	if !a.heldAtLocked(generation) {
		// Supervision ended or changed hands while the prompt was being
		// written, so the coordinator's allowance no longer bounds the turn.
		prompt.Allowance = 0
	}
	a.beginTurnRecordLocked(prompt, messageIndex)
	if !a.goLocked(func() { a.finishTurn(completed) }) {
		a.endTurnRecordLocked("", errors.New(acpExitedDuringTurn))
	}
	a.changedLocked()
	a.mu.Unlock()
	a.saveTakenEffect("sending a prompt")
	return nil
}

// writePrompt sends prompt and returns once the agent received it, or with the
// error that kept it from the agent. completed carries the agent's response.
// The caller has set a.promptWritten to written.
func (a *ACP) writePrompt(prompt ACPQueuedPrompt, written <-chan error) (<-chan acpTurnResult, error) {
	completed := make(chan acpTurnResult, 1)
	a.mu.Lock()
	started := a.goLocked(func() {
		response, err := a.client.Prompt(context.Background(), acpsdk.PromptRequest{
			SessionId: acpsdk.SessionId(a.sessionID), Prompt: acpPromptContent(prompt.Text, prompt.Images),
			Meta: map[string]any{acpForgeMeta: acpPromptMeta(prompt)},
		})
		completed <- acpTurnResult{stopReason: response.StopReason, err: err}
	})
	a.mu.Unlock()
	if !started {
		completed <- acpTurnResult{err: ErrACPAgentUnavailable}
	}
	var err error
	select {
	case err = <-written:
	case result := <-completed:
		err = result.err
		// A disconnected SDK can reject a request without attempting a write.
		select {
		case writeErr := <-written:
			completed <- result
			err = writeErr
		default:
		}
	}
	return completed, err
}

func (m *Manager) ACP(workspaceID, key string) (ACPChat, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.sessions[key]
	if s == nil || s.info.WorkspaceID != workspaceID || s.acp == nil {
		return nil, ErrSessionNotFound
	}
	return observedACP{ACPChat: s.acp, typed: func() { m.noteInput(workspaceID) }}, nil
}

// observedACP reports a chat's prompts and replies as input.
type observedACP struct {
	ACPChat
	typed func()
}

func (a observedACP) Command(command ACPCommand) error {
	switch command.Type {
	case "prompt", "permission", "elicitation":
		a.typed()
	}
	return a.ACPChat.Command(command)
}

func (a observedACP) Prompt(text string, sender ACPSender) error {
	a.typed()
	return a.ACPChat.Prompt(text, sender)
}
