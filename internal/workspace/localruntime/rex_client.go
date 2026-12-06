package localruntime

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"go.kenn.io/kwt/rex"

	"go.kenn.io/forge/internal/config"
)

const (
	// MinRexAPIRevision is the control API revision of Rex 1.0.1, the first
	// release whose keyed creates Forge can retry safely.
	MinRexAPIRevision = 31

	rexShellFlavor   = "com.superlogical.terminal.shell"
	rexProbeTimeout  = 3 * time.Second
	rexCallTimeout   = 10 * time.Second
	rexMaxLabelRunes = 128
)

// RexState classifies whether this host's Rex server can back workspace
// terminals.
type RexState string

const (
	RexStateReady              RexState = "ready"
	RexStateNotInstalled       RexState = "not_installed"
	RexStateNotRunning         RexState = "not_running"
	RexStateUnsupportedVersion RexState = "unsupported_version"
	RexStateUnreachable        RexState = "unreachable"
)

// RexStatus reports the readiness of Rex on this execution host.
type RexStatus struct {
	State       RexState `json:"state" enum:"ready,not_installed,not_running,unsupported_version,unreachable"`
	Endpoint    string   `json:"endpoint,omitempty"`
	Version     string   `json:"version,omitempty"`
	APIRevision int      `json:"api_revision,omitempty"`
	// Detail says what is wrong and how to fix it. It is empty when ready.
	Detail string `json:"detail,omitempty"`
}

// RexUnavailableError reports why Rex cannot back a workspace terminal.
type RexUnavailableError struct {
	Status RexStatus
}

func (e *RexUnavailableError) Error() string {
	if e.Status.Detail != "" {
		return e.Status.Detail
	}
	return fmt.Sprintf("the Rex server is unavailable (%s)", e.Status.State)
}

// findRexServer locates the account's running Rex server. Tests replace it.
var findRexServer = func(ctx context.Context) (rex.Server, error) {
	return rex.FindServer(ctx, rex.Executables())
}

// ProbeRex reports whether a Rex server that Forge can use answers on this
// host. An empty configuredEndpoint discovers the account's own server.
func ProbeRex(ctx context.Context, configuredEndpoint string) RexStatus {
	ctx, cancel := context.WithTimeout(ctx, rexProbeTimeout)
	defer cancel()

	endpoint, err := config.NormalizeRexEndpoint(configuredEndpoint)
	if err != nil {
		return RexStatus{State: RexStateUnreachable, Detail: err.Error()}
	}
	if endpoint == "" {
		server, err := findRexServer(ctx)
		switch {
		case errors.Is(err, rex.ErrNotInstalled):
			return RexStatus{
				State:  RexStateNotInstalled,
				Detail: "Rex is not installed on this host. Install Rex 1.0.1 or later.",
			}
		case errors.Is(err, rex.ErrNotRunning):
			return RexStatus{
				State:  RexStateNotRunning,
				Detail: "Rex is installed, but its server is not running. Start it with `rex server start`.",
			}
		case err != nil:
			return RexStatus{State: RexStateUnreachable, Detail: err.Error()}
		}
		endpoint = server.Endpoint
	}
	if !strings.HasPrefix(endpoint, "unix://") {
		// The checkout and each agent's launch files exist only on this host.
		return RexStatus{
			State:    RexStateUnreachable,
			Endpoint: endpoint,
			Detail:   fmt.Sprintf("The Rex server at %s is not a local socket. Forge needs a Rex server on the host that holds the workspace.", endpoint),
		}
	}

	status := RexStatus{State: RexStateUnreachable, Endpoint: endpoint}
	client, err := rex.Dial(ctx, endpoint)
	if err != nil {
		status.Detail = err.Error()
		return status
	}
	defer client.Close()
	var version struct {
		Version     string `json:"rex_version"`
		APIRevision int    `json:"api_revision"`
	}
	if err := client.Call(ctx, "server.version", map[string]any{}, &version); err != nil {
		status.Detail = fmt.Sprintf("The Rex server at %s did not report its version: %v", endpoint, err)
		return status
	}
	status.Version, status.APIRevision = version.Version, version.APIRevision
	if version.APIRevision < MinRexAPIRevision {
		status.State = RexStateUnsupportedVersion
		status.Detail = fmt.Sprintf("Rex %s is too old. Forge needs Rex 1.0.1 or later.", version.Version)
		return status
	}
	status.State = RexStateReady
	return status
}

// ResolveRexEndpoint returns the endpoint of a usable Rex server, or a
// RexUnavailableError that says why there is none.
func ResolveRexEndpoint(ctx context.Context, configuredEndpoint string) (string, error) {
	status := ProbeRex(ctx, configuredEndpoint)
	if status.State != RexStateReady {
		return "", &RexUnavailableError{Status: status}
	}
	return status.Endpoint, nil
}

// RexCommandWindow describes a window that runs one program in a workspace's
// Rex session.
type RexCommandWindow struct {
	SessionID string
	// Label names both the window and its terminal.
	Label string
	// Cwd is an absolute directory on this host.
	Cwd string
	// Command runs directly, with no shell around it.
	Command []string
	// KeepAfterExit leaves the terminal in place, with its program's exit
	// status, after the program ends. The caller then closes it.
	KeepAfterExit bool
}

// RexWindow is a window NewRexCommandWindow added.
type RexWindow struct {
	rex.Created
	// InstanceID names the Rex server process that started the command. It is
	// empty when the server does not report one.
	InstanceID string
}

// NewRexCommandWindow adds a background window running command to a session.
func NewRexCommandWindow(ctx context.Context, endpoint string, window RexCommandWindow) (RexWindow, error) {
	ctx, cancel := context.WithTimeout(ctx, rexCallTimeout)
	defer cancel()
	client, err := rex.Dial(ctx, endpoint)
	if err != nil {
		return RexWindow{}, err
	}
	defer client.Close()
	// One connection reaches one server process, so the instance read here
	// is the one that starts the command.
	instance, err := rexServerInstance(ctx, client)
	if err != nil {
		return RexWindow{}, err
	}
	// Rex changes a session only for a connection attached to it.
	if err := attachRexSession(ctx, client, window.SessionID); err != nil {
		return RexWindow{}, err
	}
	label := SanitizeRexLabel(window.Label)
	options := map[string]any{
		"cwd":     window.Cwd,
		"command": window.Command,
		"shell":   "none",
	}
	if window.KeepAfterExit {
		options["exit"] = map[string]any{"on_completion": false}
	}
	request := map[string]any{
		"session_id":   window.SessionID,
		"window_label": label,
		"focus":        false,
		"layout": map[string]any{"block": map[string]any{
			"flavor":  rexShellFlavor,
			"label":   label,
			"options": options,
		}},
	}
	var reply struct {
		WindowID string   `json:"window_id"`
		BlockIDs []string `json:"block_ids"`
	}
	if err := client.Call(ctx, "session.new_window", request, &reply); err != nil {
		return RexWindow{}, err
	}
	if len(reply.BlockIDs) != 1 {
		return RexWindow{}, errors.New("session.new_window did not report the new terminal")
	}
	return RexWindow{
		SessionID: window.SessionID, WindowID: reply.WindowID, BlockID: reply.BlockIDs[0],
		InstanceID: instance,
	}, nil
}

// rexServerInstance reads which server process answers on client. A restarted
// server reports a new instance. A server that reports none gives "".
func rexServerInstance(ctx context.Context, client *rex.Client) (string, error) {
	var status struct {
		InstanceID string `json:"instance_id"`
	}
	if err := client.Call(ctx, "server.status", map[string]any{}, &status); err != nil {
		return "", err
	}
	return status.InstanceID, nil
}

// LabelRexTerminal names a terminal and its window, as Rex's apps and CLI
// show and address them.
func LabelRexTerminal(ctx context.Context, endpoint string, terminal rex.Created, label string) error {
	ctx, cancel := context.WithTimeout(ctx, rexCallTimeout)
	defer cancel()
	client, err := rex.Dial(ctx, endpoint)
	if err != nil {
		return err
	}
	defer client.Close()
	if err := attachRexSession(ctx, client, terminal.SessionID); err != nil {
		return err
	}
	label = SanitizeRexLabel(label)
	return errors.Join(
		client.Call(ctx, "session.set_window_label", map[string]string{
			"session_id": terminal.SessionID, "window_id": terminal.WindowID, "label": label,
		}, nil),
		client.Call(ctx, "session.set_block_label", map[string]string{
			"session_id": terminal.SessionID, "block_id": terminal.BlockID, "label": label,
		}, nil),
	)
}

// CloseRexBlock ends one terminal and its program. A terminal that is already
// gone is not an error.
func CloseRexBlock(ctx context.Context, endpoint, sessionID, blockID string) error {
	ctx, cancel := context.WithTimeout(ctx, rexCallTimeout)
	defer cancel()
	client, err := rex.Dial(ctx, endpoint)
	if err != nil {
		return err
	}
	defer client.Close()
	err = attachRexSession(ctx, client, sessionID)
	if err == nil {
		err = client.Call(ctx, "block.close", map[string]string{"session_id": sessionID, "block_id": blockID}, nil)
	}
	if RexTargetGone(err) {
		return nil
	}
	return err
}

// RexBlockRunning reports whether a terminal's program is still running.
// It is false with a nil error only when Rex confirms the terminal is gone or
// its program has exited.
func RexBlockRunning(ctx context.Context, endpoint, sessionID, blockID string) (bool, error) {
	block, err := rexBlockProgram(ctx, endpoint, sessionID, blockID)
	return block.running, err
}

// rexBlock is what Rex reports about one terminal's program.
type rexBlock struct {
	running bool
	// exit is how the program ended, when Rex kept its terminal.
	exit *AgentExit
	// instance names the server process that answered. A program started
	// under another instance is gone, whatever the terminal runs now.
	instance string
}

// rexBlockProgram reports whether a terminal's program still runs and, when
// Rex kept the terminal of a program that ended, how it ended.
func rexBlockProgram(ctx context.Context, endpoint, sessionID, blockID string) (rexBlock, error) {
	ctx, cancel := context.WithTimeout(ctx, rexCallTimeout)
	defer cancel()
	client, err := rex.Dial(ctx, endpoint)
	if err != nil {
		return rexBlock{}, err
	}
	defer client.Close()
	instance, err := rexServerInstance(ctx, client)
	if err != nil {
		return rexBlock{}, err
	}
	block := rexBlock{instance: instance}
	var process struct {
		LastExit *struct {
			// ExitCode is negative when a signal ended the program.
			ExitCode int `json:"exit_code"`
		} `json:"last_exit"`
		Child *struct{} `json:"child"`
	}
	err = attachRexSession(ctx, client, sessionID)
	if err == nil {
		err = client.BlockCall(ctx, sessionID, blockID, "process", map[string]any{}, &process)
	}
	if RexTargetGone(err) {
		return block, nil
	}
	if err != nil {
		return rexBlock{}, err
	}
	if process.LastExit == nil || process.Child != nil {
		block.running = true
		return block, nil
	}
	block.exit = &AgentExit{Recorded: process.LastExit.ExitCode >= 0, Status: process.LastExit.ExitCode}
	return block, nil
}

func attachRexSession(ctx context.Context, client *rex.Client, sessionID string) error {
	return client.Call(ctx, "session.attach", map[string]string{"session_id": sessionID}, nil)
}

// RexTargetGone reports whether Rex answered that a session or terminal no
// longer exists.
func RexTargetGone(err error) bool {
	return rex.IsCode(err, "session_not_found") || rex.IsCode(err, "block_not_found") || rex.IsCode(err, "not_found")
}

// SanitizeRexLabel fits text into a Rex label: one line of at most 128
// characters. Rex refuses a create or rename whose label is longer.
func SanitizeRexLabel(raw string) string {
	spaced := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, raw)
	runes := []rune(strings.Join(strings.Fields(spaced), " "))
	if len(runes) > rexMaxLabelRunes {
		runes = runes[:rexMaxLabelRunes]
	}
	return strings.TrimSpace(string(runes))
}
