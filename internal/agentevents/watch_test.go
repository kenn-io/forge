package agentevents

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/apiclient"
	"go.kenn.io/forge/internal/daemonclient"
)

const sessionsPath = "/api/v1/workspaces/w1/agent-sessions"

// row renders one session as the daemon sends it, with text the command must not print.
func row(id, state, updated string) string {
	return fmt.Sprintf(`{"agent":"codex","session_id":%q,"runtime_session_key":"r-%s","state":%q,"updated_at":"2026-01-01T%sZ","target_key":"private"}`, id, id, state, updated)
}

func list(rows ...string) string { return `{"sessions":[` + strings.Join(rows, ",") + `]}` }

// stream answers the event subscription, forwarding frames until the
// connection ends. An empty frame drops the connection.
func stream(w http.ResponseWriter, r *http.Request, frames <-chan string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.(http.Flusher).Flush()
	for {
		select {
		case frame := <-frames:
			if frame == "" {
				return
			}
			_, _ = io.WriteString(w, frame)
			w.(http.Flusher).Flush()
		case <-r.Context().Done():
			return
		}
	}
}

func event(name string) string {
	return "id: 8\nevent: " + name + "\ndata: {\"private\":true}\n\n"
}

func testClient(t *testing.T, handler http.HandlerFunc) *apiclient.Client {
	t.Helper()
	server := httptest.NewTestServer(t, handler)
	client, err := apiclient.NewWithHTTPClient(server.URL, server.Client())
	require.NoError(t, err)
	return client
}

type running struct {
	mu     sync.Mutex
	out    bytes.Buffer
	cancel context.CancelFunc
	done   chan error
}

func (r *running) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.out.Write(p)
}

func (r *running) text() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.out.String()
}

func start(t *testing.T, discover func() (*apiclient.Client, error)) *running {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	run := &running{cancel: cancel, done: make(chan error, 1)}
	go func() { run.done <- Watch(ctx, discover, Options{Workspace: "w1"}, run) }()
	synctest.Wait()
	return run
}

// lines returns the output so far. Call it after synctest.Wait.
func (r *running) lines(t *testing.T) []Snapshot {
	t.Helper()
	assert.NotContains(t, r.text(), "private")
	var snapshots []Snapshot
	for line := range strings.Lines(r.text()) {
		var snapshot Snapshot
		require.NoError(t, json.Unmarshal([]byte(line), &snapshot))
		assert.Equal(t, 1, snapshot.Version)
		assert.Equal(t, "w1", snapshot.WorkspaceID)
		snapshots = append(snapshots, snapshot)
	}
	return snapshots
}

func reasons(snapshots []Snapshot) []string {
	var got []string
	for _, snapshot := range snapshots {
		got = append(got, snapshot.Reason)
	}
	return got
}

func TestWatchRereadsOnceForChangesDuringTheFirstRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		assert := assert.New(t)
		require := require.New(t)
		frames := make(chan string)
		release := make(chan struct{})
		var subscribed atomic.Bool
		var reads atomic.Int32
		client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/events" {
				subscribed.Store(true)
				stream(w, r, frames)
				return
			}
			assert.Equal(sessionsPath, r.URL.Path)
			assert.True(subscribed.Load(), "sessions were read before the subscription")
			if reads.Add(1) == 1 {
				<-release
				_, _ = io.WriteString(w, list(row("s2", "input", "00:00:02"), row("s1", "working", "00:00:01")))
				return
			}
			_, _ = io.WriteString(w, list(row("s1", "approval", "00:00:03"), row("s2", "input", "00:00:02")))
		})
		run := start(t, func() (*apiclient.Client, error) { return client, nil })
		for _, name := range []string{"agent_activity_changed", "workspace_status", "agent_activity_changed"} {
			frames <- event(name)
		}
		synctest.Wait()
		close(release)
		synctest.Wait()

		assert.Equal(int32(2), reads.Load())
		lines := run.lines(t)
		require.Equal([]string{"initial", "change"}, reasons(lines))
		at := func(second int) time.Time { return time.Date(2026, 1, 1, 0, 0, second, 0, time.UTC) }
		assert.Equal([]Session{{"codex", "s1", "r-s1", "working", at(1)}, {"codex", "s2", "r-s2", "input", at(2)}}, lines[0].Sessions)
		assert.Equal([]Session{{"codex", "s1", "r-s1", "approval", at(3)}, {"codex", "s2", "r-s2", "input", at(2)}}, lines[1].Sessions)

		frames <- event("data_changed")
		synctest.Wait()
		assert.Equal(int32(2), reads.Load(), "an unrelated event does not cause a read")
		run.cancel()
		require.ErrorIs(<-run.done, context.Canceled)
	})
}

func TestWatchRechecksWithoutEvents(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		assert := assert.New(t)
		var body atomic.Value
		body.Store(list(row("s1", "working", "00:00:01")))
		client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/events" {
				stream(w, r, nil)
				return
			}
			_, _ = io.WriteString(w, body.Load().(string))
		})
		run := start(t, func() (*apiclient.Client, error) { return client, nil })
		for _, step := range []struct {
			name, body string
			want       int
		}{
			{"a working heartbeat is not a change", list(row("s1", "working", "00:00:09")), 1},
			{"a new state is", list(row("s1", "done", "00:00:10")), 2},
			{"so is the next completed turn", list(row("s1", "done", "00:00:20")), 3},
			{"and a session that ended", list(), 4},
		} {
			body.Store(step.body)
			time.Sleep(30 * time.Second)
			synctest.Wait()
			assert.Len(run.lines(t), step.want, step.name)
		}
		assert.Contains(run.text(), `"sessions":[]`)
		run.cancel()
		require.ErrorIs(t, <-run.done, context.Canceled)
	})
}

func TestWatchOutlastsALongOutage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		assert := assert.New(t)
		require := require.New(t)
		drop := make(chan string)
		var stopped, busy atomic.Bool
		client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case busy.Load():
				http.Error(w, "private", http.StatusServiceUnavailable)
			case r.URL.Path == "/api/v1/events":
				stream(w, r, drop)
			default:
				_, _ = io.WriteString(w, list(row("s1", "working", "00:00:01")))
			}
		})
		var mu sync.Mutex
		var attempts []time.Time
		tried := func() []time.Time {
			mu.Lock()
			defer mu.Unlock()
			return slices.Clone(attempts)
		}
		run := start(t, func() (*apiclient.Client, error) {
			mu.Lock()
			attempts = append(attempts, time.Now())
			mu.Unlock()
			if stopped.Load() {
				return nil, fmt.Errorf("%w on private", daemonclient.ErrNotRunning)
			}
			return client, nil
		})
		require.Len(tried(), 1)

		// The daemon stays down for an hour, then answers 503 for a minute.
		stopped.Store(true)
		down := time.Now()
		drop <- ""
		time.Sleep(time.Hour)
		synctest.Wait()
		lines := run.lines(t)
		require.Equal([]string{"initial", "disconnected"}, reasons(lines))
		assert.Nil(lines[1].Sessions)
		assert.NotContains(strings.Split(run.text(), "\n")[1], "sessions")
		previous := down
		for _, attempt := range tried()[1:] {
			wait := attempt.Sub(previous)
			assert.GreaterOrEqual(wait, 800*time.Millisecond)
			assert.LessOrEqual(wait, 4*time.Second)
			previous = attempt
		}
		busy.Store(true)
		stopped.Store(false)
		time.Sleep(time.Minute)
		busy.Store(false)
		time.Sleep(4 * time.Second)
		synctest.Wait()
		// The sessions did not change, and the new connection reports them anyway.
		lines = run.lines(t)
		require.Equal([]string{"initial", "disconnected", "resync"}, reasons(lines))
		assert.Len(lines[2].Sessions, 1)

		// The healthy connection reset the wait to its shortest step.
		stopped.Store(true)
		seen := len(tried())
		down = time.Now()
		drop <- ""
		time.Sleep(1200 * time.Millisecond)
		synctest.Wait()
		require.Greater(len(tried()), seen)
		assert.LessOrEqual(tried()[seen].Sub(down), 1200*time.Millisecond)

		// Cancelling interrupts the wait before the next attempt.
		cancelled := time.Now()
		run.cancel()
		require.ErrorIs(<-run.done, context.Canceled)
		assert.Equal(cancelled, time.Now())
	})
}

func TestWatchReconnectsAfterAnOversizedLine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		frames := make(chan string)
		client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/events" {
				stream(w, r, frames)
				return
			}
			_, _ = io.WriteString(w, list())
		})
		run := start(t, func() (*apiclient.Client, error) { return client, nil })
		frames <- "data: " + strings.Repeat("x", maxLineBytes) + "\n\n"
		time.Sleep(4 * time.Second)
		synctest.Wait()
		require.Equal(t, []string{"initial", "disconnected", "resync"}, reasons(run.lines(t)))
		run.cancel()
		require.ErrorIs(t, <-run.done, context.Canceled)
	})
}

func TestWatchGivesUpOnADaemonThatHoldsTheFirstRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := testClient(t, func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
		run := start(t, func() (*apiclient.Client, error) { return client, nil })
		require.ErrorIs(t, <-run.done, ErrDisconnected)
	})
}

func TestWatchEndsOnErrorsARetryCannotFix(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		status     int
		want       string
	}{
		{"unauthorized stream", "/api/v1/events", http.StatusUnauthorized, "access to agent sessions denied (HTTP 401)"},
		{"forbidden stream", "/api/v1/events", http.StatusForbidden, "access to agent sessions denied (HTTP 403)"},
		{"forbidden read", sessionsPath, http.StatusForbidden, "access to agent sessions denied (HTTP 403)"},
		{"deleted workspace", sessionsPath, http.StatusNotFound, "workspace not found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				drop := make(chan string)
				var denied atomic.Bool
				client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
					switch {
					case denied.Load() && r.URL.Path == tc.path:
						http.Error(w, "private", tc.status)
					case r.URL.Path == "/api/v1/events":
						stream(w, r, drop)
					default:
						_, _ = io.WriteString(w, list())
					}
				})
				attempts := 0
				run := start(t, func() (*apiclient.Client, error) { attempts++; return client, nil })
				denied.Store(true)
				drop <- ""
				require.EqualError(t, <-run.done, tc.want)
				assert.Equal(t, 2, attempts)
				assert.Equal(t, []string{"initial", "disconnected"}, reasons(run.lines(t)))
			})
		})
	}
}

func TestWatchFailsWhenItCannotStart(t *testing.T) {
	var out bytes.Buffer
	attempts := 0
	err := Watch(t.Context(), func() (*apiclient.Client, error) {
		attempts++
		return nil, daemonclient.ErrNotRunning
	}, Options{Workspace: "w1"}, &out)
	require.ErrorIs(t, err, daemonclient.ErrNotRunning)
	assert.Equal(t, 1, attempts)
	assert.Empty(t, out.String())
}

func TestWatchRediscoversADaemonWithANewToken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		frames := make(chan string)
		daemon := func(denied *atomic.Bool) *apiclient.Client {
			return testClient(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/api/v1/events":
					stream(w, r, frames)
				case denied.Load():
					http.Error(w, "private", http.StatusUnauthorized)
				default:
					_, _ = io.WriteString(w, list())
				}
			})
		}
		var oldToken, newToken atomic.Bool
		clients := []*apiclient.Client{daemon(&oldToken), daemon(&newToken)}
		var attempts atomic.Int32
		run := start(t, func() (*apiclient.Client, error) {
			return clients[min(attempts.Add(1), 2)-1], nil
		})

		// A hint buffered before the restart rereads with the old token.
		oldToken.Store(true)
		frames <- event("agent_activity_changed")
		time.Sleep(4 * time.Second)
		synctest.Wait()
		require.Equal(t, []string{"initial", "disconnected", "resync"}, reasons(run.lines(t)))

		// Rejecting the rediscovered connection's first read is final.
		newToken.Store(true)
		frames <- event("agent_activity_changed")
		require.EqualError(t, <-run.done, "access to agent sessions denied (HTTP 401)")
		assert.Equal(t, int32(3), attempts.Load())
		assert.Equal(t, []string{"initial", "disconnected", "resync", "disconnected"}, reasons(run.lines(t)))
	})
}

func TestWatchOnceReportsCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := testClient(t, func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
		ctx, cancel := context.WithCancel(t.Context())
		var out bytes.Buffer
		done := make(chan error, 1)
		go func() {
			done <- Watch(ctx, func() (*apiclient.Client, error) { return client, nil }, Options{Workspace: "w1", Once: true}, &out)
		}()
		synctest.Wait()
		cancel()
		require.ErrorIs(t, <-done, context.Canceled)
		assert.Empty(t, out.String())
	})
}
