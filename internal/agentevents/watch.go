// Package agentevents follows current, scoped observations from a local Forge daemon.
package agentevents

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"

	"go.kenn.io/forge/internal/apiclient"
	"go.kenn.io/forge/internal/apiclient/generated"
	"go.kenn.io/forge/internal/retry"
)

type Options struct {
	Workspaces []string
	Once       bool
	StallAfter time.Duration
}

type Session struct {
	Agent             string    `json:"agent"`
	SessionID         string    `json:"session_id"`
	RuntimeSessionKey string    `json:"runtime_session_key"`
	State             string    `json:"state"`
	UpdatedAt         time.Time `json:"updated_at"`
	PossibleStall     bool      `json:"possible_stall,omitzero"`
}

type Unknown struct {
	Component  string `json:"component"`
	Code       string `json:"code"`
	HTTPStatus int    `json:"http_status,omitzero"`
}

type Snapshot struct {
	Version     int       `json:"version"`
	WorkspaceID string    `json:"workspace_id"`
	Reason      string    `json:"reason"`
	ObservedAt  time.Time `json:"observed_at"`
	Sessions    []Session `json:"sessions"`
	Failures    []Failure `json:"failures"`
	Unknown     []Unknown `json:"unknown"`
}

// ErrDisconnected indicates a temporary transport failure. It never wraps
// daemon error bodies, configuration paths or the request URL.
var ErrDisconnected = errors.New("agent event stream unavailable")

func Watch(ctx context.Context, discover func() (*apiclient.Client, error), opts Options, out io.Writer) error {
	if len(opts.Workspaces) == 0 {
		return errors.New("--workspace is required")
	}
	seen := make(map[string]bool)
	for _, id := range opts.Workspaces {
		if strings.TrimSpace(id) == "" || seen[id] {
			return errors.New("--workspace values must be nonblank and unique")
		}
		seen[id] = true
	}
	w := watcher{opts: opts, output: jsontext.NewEncoder(out), previous: make(map[string]Snapshot)}
	if opts.Once {
		client, err := discover()
		if err != nil {
			return err
		}
		return w.refresh(ctx, client, "initial")
	}
	reason := "initial"
	for {
		_, err := retry.Do(ctx, retry.Config[struct{}]{
			Label:       "watch agent events",
			IsTransient: func(err error) bool { return errors.Is(err, ErrDisconnected) || errors.Is(err, errFrame) },
			Op: func() (struct{}, error) {
				client, err := discover()
				var opened time.Time
				if err == nil {
					err = follow(ctx, client, func(ctx context.Context, why string) error {
						if why == "open" {
							why = reason
							opened = time.Now()
						}
						return w.refresh(ctx, client, why)
					})
				}
				if ctx.Err() != nil {
					return struct{}{}, ctx.Err()
				}
				if !errors.Is(err, ErrDisconnected) && !errors.Is(err, errFrame) {
					return struct{}{}, err
				}
				if reason != "resync" || !opened.IsZero() {
					if writeErr := w.gap(err); writeErr != nil {
						return struct{}{}, writeErr
					}
				}
				reason = "resync"
				// A sustained connection earns a fresh retry budget. Rapid EOFs
				// still back off and eventually return control to the caller.
				if !opened.IsZero() && time.Since(opened) >= refreshInterval {
					return struct{}{}, nil
				}
				return struct{}{}, err
			},
		})
		if err != nil {
			return err
		}
	}
}

type watcher struct {
	opts     Options
	output   *jsontext.Encoder
	previous map[string]Snapshot
}

func (w *watcher) emit(snapshot Snapshot) error {
	snapshot.ObservedAt = time.Now().UTC()
	if err := json.MarshalEncode(w.output, snapshot); err != nil {
		return errors.New("write agent observations failed")
	}
	w.previous[snapshot.WorkspaceID] = snapshot
	return nil
}

func (w *watcher) gap(cause error) error {
	code := "unavailable"
	if errors.Is(cause, errFrame) {
		code = "invalid"
	}
	for _, id := range w.opts.Workspaces {
		if err := w.emit(Snapshot{Version: 1, WorkspaceID: id, Reason: "disconnected", Unknown: []Unknown{{Component: "stream", Code: code}}}); err != nil {
			return err
		}
	}
	return nil
}

func (w *watcher) refresh(ctx context.Context, client *apiclient.Client, reason string) error {
	var incomplete *readProblem
	for _, id := range w.opts.Workspaces {
		current := Snapshot{Version: 1, WorkspaceID: id, Reason: reason}
		sessions, problem := readSessions(ctx, client, id)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		current.Sessions = sessions
		if problem != nil {
			current.Unknown = append(current.Unknown, problem.Unknown)
			incomplete = moreSevere(incomplete, problem)
		}
		if problem == nil || !problem.denied() {
			failures, issue := readFailures(ctx, client, id)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			current.Failures = failures
			if issue != nil {
				current.Unknown = append(current.Unknown, issue.Unknown)
				incomplete = moreSevere(incomplete, issue)
			}
		}
		now := time.Now()
		for i, s := range current.Sessions {
			current.Sessions[i].PossibleStall = possibleStall(s, now, w.opts.StallAfter)
		}
		previous := w.previous[id]
		if reason == "change" && len(previous.Unknown) > 0 && len(current.Unknown) == 0 {
			current.Reason = "resync"
		}
		if current.Reason != "change" || !sameObservations(previous, current) {
			if err := w.emit(current); err != nil {
				return err
			}
		}
		if !w.opts.Once && incomplete != nil && incomplete.denied() {
			break
		}
	}
	switch {
	case incomplete == nil:
		return nil
	case incomplete.denied():
		return fmt.Errorf("agent observations denied (HTTP %d)", incomplete.HTTPStatus)
	case !w.opts.Once:
		return nil // Retry unavailable evidence on the next refresh.
	case incomplete.temporary:
		return ErrDisconnected
	default:
		return errors.New("incomplete agent observations")
	}
}

// Keep retry policy out of the JSON report. A missing target and a dropped
// connection can both mean unavailable CI, but only the latter merits exit 75.
type readProblem struct {
	Unknown
	temporary bool
}

// A permission or data problem must not be hidden by a later connection loss.
func moreSevere(previous, next *readProblem) *readProblem {
	if previous == nil || next.denied() || previous.temporary && !next.temporary {
		return next
	}
	return previous
}

func (u Unknown) denied() bool {
	return u.HTTPStatus == http.StatusUnauthorized || u.HTTPStatus == http.StatusForbidden
}

func sameObservations(a, b Snapshot) bool {
	// A recheck of the same failing revision doesn't signal a new failure.
	if !slices.EqualFunc(a.Failures, b.Failures, func(x, y Failure) bool {
		return x.Repo == y.Repo && x.Number == y.Number && x.HeadSHA == y.HeadSHA
	}) {
		return false
	}
	return slices.Equal(a.Unknown, b.Unknown) && slices.EqualFunc(a.Sessions, b.Sessions, func(x, y Session) bool {
		// An advisory belongs to a specific working report. Two heartbeats
		// may both look old by the time we sample them.
		if x.State == "working" && !x.PossibleStall && !y.PossibleStall {
			x.UpdatedAt = y.UpdatedAt
		}
		return x == y
	})
}

func unavailable(component string, status int) *readProblem {
	return &readProblem{Unknown: Unknown{Component: component, Code: "unavailable", HTTPStatus: status}, temporary: temporaryStatus(status)}
}

func failedRead(component string, err error) *readProblem {
	problem := unavailable(component, 0)
	_, connection := errors.AsType[*net.OpError](err)
	network, ok := errors.AsType[net.Error](err)
	problem.temporary = connection || ok && network.Timeout() || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
	return problem
}

func readSessions(ctx context.Context, client *apiclient.Client, id string) ([]Session, *readProblem) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	response, err := client.HTTP.ListWorkspaceAgentSessionsWithResponse(ctx, &generated.ListWorkspaceAgentSessionsRequestOptions{PathParams: &generated.ListWorkspaceAgentSessionsPath{ID: id}})
	if response == nil {
		return nil, failedRead("sessions", err)
	}
	if response.StatusCode != http.StatusOK {
		return nil, unavailable("sessions", response.StatusCode)
	}
	invalid := &readProblem{Unknown: Unknown{Component: "sessions", Code: "invalid"}}
	if err != nil || response.JSON200 == nil || response.JSON200.Sessions == nil {
		return nil, invalid
	}
	var sessions []Session
	for _, r := range response.JSON200.Sessions {
		if strings.TrimSpace(r.Agent) == "" || strings.TrimSpace(r.SessionID) == "" || strings.TrimSpace(r.RuntimeSessionKey) == "" || r.UpdatedAt.IsZero() {
			return nil, invalid
		}
		switch r.State {
		case "idle", "working", "waiting", "input", "approval", "done":
		default:
			return nil, invalid
		}
		sessions = append(sessions, Session{Agent: r.Agent, SessionID: r.SessionID, RuntimeSessionKey: r.RuntimeSessionKey, State: r.State, UpdatedAt: r.UpdatedAt.UTC()})
	}
	compare := func(a, b Session) int {
		return cmp.Or(strings.Compare(a.Agent, b.Agent), strings.Compare(a.SessionID, b.SessionID), strings.Compare(a.RuntimeSessionKey, b.RuntimeSessionKey))
	}
	slices.SortFunc(sessions, compare)
	sessions = slices.Compact(sessions)
	for i := 1; i < len(sessions); i++ {
		if compare(sessions[i-1], sessions[i]) == 0 {
			return nil, &readProblem{Unknown: Unknown{Component: "sessions", Code: "ambiguous"}}
		}
	}
	return sessions, nil
}
