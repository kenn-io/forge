// Package agentevents follows the agent sessions of one workspace on a local Forge daemon.
package agentevents

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"go.kenn.io/forge/internal/apiclient"
	"go.kenn.io/forge/internal/apiclient/generated"
	"go.kenn.io/forge/internal/daemonclient"
	"go.kenn.io/forge/internal/providerplane"
)

const (
	refreshInterval = 30 * time.Second
	requestTimeout  = 10 * time.Second
	maxLineBytes    = 1 << 20
)

type Options struct {
	Workspace string
	Once      bool
}

type Session struct {
	Agent             string    `json:"agent"`
	SessionID         string    `json:"session_id"`
	RuntimeSessionKey string    `json:"runtime_session_key"`
	State             string    `json:"state"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// Snapshot is one output line. A disconnected line has no sessions field,
// which keeps an unknown state apart from an empty workspace.
type Snapshot struct {
	Version     int       `json:"version"`
	WorkspaceID string    `json:"workspace_id"`
	Reason      string    `json:"reason"`
	ObservedAt  time.Time `json:"observed_at"`
	Sessions    []Session `json:"sessions,omitzero"`
}

// ErrDisconnected is a temporary failure. It never wraps the cause, which can
// hold a daemon error body or the request URL.
var ErrDisconnected = errors.New("cannot reach the Forge daemon")

var errDenied = errors.New("access to agent sessions denied")

// Watch writes a line for the workspace's sessions, then one for each change,
// until ctx is cancelled and it returns ctx.Err(). A failure before the first
// line is returned; after it, temporary failures reconnect for as long as they last.
func Watch(ctx context.Context, discover func() (*apiclient.Client, error), opts Options, out io.Writer) error {
	if strings.TrimSpace(opts.Workspace) == "" {
		return errors.New("--workspace is required")
	}
	w := watcher{discover: discover, workspace: opts.Workspace, output: jsontext.NewEncoder(out)}
	if opts.Once {
		client, err := discover()
		if err != nil {
			return err
		}
		err = w.refresh(ctx, client, "initial")
		if err != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	reason := "initial"
	failures := 0
	for {
		opened, err := w.follow(ctx, reason)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !errors.Is(err, ErrDisconnected) && !errors.Is(err, daemonclient.ErrNotRunning) {
			return err
		}
		if opened {
			reason = "resync"
			failures = 0
			if err := w.emit("disconnected", nil); err != nil {
				return err
			}
		} else if reason == "initial" {
			return err
		}
		failures++
		if err := providerplane.WaitForEventRetry(ctx, providerplane.EventRetryDelay(failures)); err != nil {
			return err
		}
	}
}

type watcher struct {
	discover  func() (*apiclient.Client, error)
	workspace string
	output    *jsontext.Encoder
	previous  []Session
}

func (w *watcher) emit(reason string, sessions []Session) error {
	if err := json.MarshalEncode(w.output, Snapshot{
		Version: 1, WorkspaceID: w.workspace, Reason: reason, ObservedAt: time.Now().UTC(), Sessions: sessions,
	}); err != nil {
		return fmt.Errorf("write agent sessions: %w", err)
	}
	return nil
}

// follow holds one connection until it fails. It reports whether the
// connection became healthy, meaning its first snapshot was written.
func (w *watcher) follow(ctx context.Context, reason string) (bool, error) {
	client, err := w.discover()
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// A starting daemon accepts connections and holds requests until it is ready.
	opening := time.AfterFunc(requestTimeout, cancel)
	response, err := client.HTTP.StreamEventsRaw(ctx, client.Transport, &generated.StreamEventsRequestOptions{})
	opening.Stop()
	if err != nil {
		return false, ErrDisconnected
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return false, statusError(response.StatusCode)
	}
	// The daemon subscribes before it sends headers, so a change during any
	// read below, including the first, leaves a hint for another read.
	hints := make(chan struct{}, 1)
	go readHints(response.Body, hints)
	defer func() {
		cancel()
		for range hints { // Wait for the reader to exit.
		}
	}()
	if err := w.refresh(ctx, client, reason); err != nil {
		return false, err
	}
	tick := time.NewTicker(refreshInterval)
	defer tick.Stop()
	for {
		select {
		case _, ok := <-hints:
			if !ok {
				return true, ErrDisconnected
			}
		case <-tick.C:
		}
		err := w.refresh(ctx, client, "change")
		if errors.Is(err, errDenied) {
			// A daemon restarted on the same address can have a new token.
			// The next connection reads it, or finds access really denied.
			err = ErrDisconnected
		}
		if err != nil {
			return true, err
		}
	}
}

// readHints signals that sessions may have changed, merging signals the
// watcher has not taken yet. It closes hints when the stream ends.
func readHints(body io.Reader, hints chan<- struct{}) {
	defer close(hints)
	scanner := bufio.NewScanner(body)
	scanner.Buffer(nil, maxLineBytes)
	for scanner.Scan() {
		switch scanner.Text() {
		case "event: agent_activity_changed", "event: workspace_status":
			select {
			case hints <- struct{}{}:
			default:
			}
		}
	}
}

func (w *watcher) refresh(ctx context.Context, client *apiclient.Client, reason string) error {
	sessions, err := readSessions(ctx, client, w.workspace)
	if err != nil {
		return err
	}
	if reason == "change" && slices.EqualFunc(w.previous, sessions, sameReport) {
		return nil
	}
	w.previous = sessions
	return w.emit(reason, sessions)
}

// sameReport ignores the time of a working report, which every tool call renews.
func sameReport(a, b Session) bool {
	if a.State == "working" {
		a.UpdatedAt = b.UpdatedAt
	}
	return a == b
}

func readSessions(ctx context.Context, client *apiclient.Client, workspace string) ([]Session, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	response, err := client.HTTP.ListWorkspaceAgentSessionsWithResponse(ctx, &generated.ListWorkspaceAgentSessionsRequestOptions{
		PathParams: &generated.ListWorkspaceAgentSessionsPath{ID: workspace},
	})
	switch {
	case response == nil:
		return nil, ErrDisconnected
	case response.StatusCode == http.StatusNotFound:
		return nil, errors.New("workspace not found")
	case response.StatusCode != http.StatusOK:
		return nil, statusError(response.StatusCode)
	case err != nil || response.JSON200 == nil:
		return nil, errors.New("cannot decode the agent sessions response")
	}
	sessions := make([]Session, 0, len(response.JSON200.Sessions))
	for _, r := range response.JSON200.Sessions {
		sessions = append(sessions, Session{
			Agent: r.Agent, SessionID: r.SessionID, RuntimeSessionKey: r.RuntimeSessionKey,
			State: r.State, UpdatedAt: r.UpdatedAt.UTC(),
		})
	}
	// The daemon lists the newest report first, so a heartbeat reorders it.
	slices.SortFunc(sessions, func(a, b Session) int {
		return cmp.Or(
			strings.Compare(a.Agent, b.Agent), strings.Compare(a.SessionID, b.SessionID),
			strings.Compare(a.RuntimeSessionKey, b.RuntimeSessionKey),
		)
	})
	return sessions, nil
}

func statusError(status int) error {
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return fmt.Errorf("%w (HTTP %d)", errDenied, status)
	case status >= 500 || status == http.StatusTooManyRequests || status == http.StatusRequestTimeout:
		return fmt.Errorf("%w (HTTP %d)", ErrDisconnected, status)
	default:
		return fmt.Errorf("agent sessions request failed (HTTP %d)", status)
	}
}
