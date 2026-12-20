package agentevents

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/apiclient"
	"go.kenn.io/forge/internal/testutil/serverfake"
)

func testClient(t *testing.T, handler http.HandlerFunc) *apiclient.Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client, err := apiclient.NewWithHTTPClient(server.URL, server.Client())
	require.NoError(t, err)
	return client
}

const reports = `{"sessions":[{"agent":"codex","session_id":"s2","runtime_session_key":"r2","state":"input","updated_at":"2026-01-01T00:00:00Z"},{"agent":"codex","session_id":"s1","runtime_session_key":"r1","state":"approval","updated_at":"2026-01-01T00:00:00Z"}]}`

func TestAgentEventsReconcile(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	firstRead := make(chan struct{})
	sent := make(chan struct{})
	changed := make(chan struct{})
	var reads atomic.Int32
	var subscribed atomic.Bool
	first := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/events":
			assert.Empty(r.URL.RawQuery)
			assert.Empty(r.Header.Get("Last-Event-ID"))
			subscribed.Store(true)
			w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
			w.(http.Flusher).Flush()
			select {
			case <-firstRead:
			case <-r.Context().Done():
				return
			}
			_, _ = io.WriteString(w, ": keepalive\n\nid: 8\nevent: workspace_status\ndata: {\"private\":true}\n\n")
			w.(http.Flusher).Flush()
			close(sent)
			select {
			case <-changed:
			case <-r.Context().Done():
			}
		case "/api/v1/workspaces/w1/agent-sessions":
			assert.True(subscribed.Load())
			if reads.Add(1) == 1 {
				close(firstRead)
				select {
				case <-sent:
				case <-r.Context().Done():
					return
				}
				_, _ = io.WriteString(w, reports)
			} else {
				_, _ = io.WriteString(w, strings.Replace(reports, "approval", "done", 1))
				close(changed)
			}
		case "/api/v1/workspaces/w1/targets":
			_, _ = io.WriteString(w, `{"targets":[]}`)
		default:
			assert.Fail("unexpected request", r.URL.Path)
		}
	})
	var reconnects, resyncReads atomic.Int32
	resync := make(chan struct{})
	second := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/events":
			assert.Empty(r.Header.Get("Last-Event-ID"))
			assert.Empty(r.URL.RawQuery)
			w.Header().Set("Content-Type", "text/event-stream")
			attempt := reconnects.Add(1)
			w.(http.Flusher).Flush()
			if attempt == 1 {
				select {
				case <-resync:
				case <-r.Context().Done():
					return
				}
				// A restarted hub can issue the previous connection's last ID
				// while the new snapshot is in progress, with no stale marker.
				_, _ = io.WriteString(w, "id: 8\nevent: workspace_status\ndata: {}\n\n")
				_, _ = io.WriteString(w, "id: 9\nevent: workspace_status\ndata: "+strings.Repeat("x", 1<<20)+"\n\n")
				return
			}
			_, _ = io.WriteString(w, "id: 2\nevent: reconnect.stale\ndata: {}\n\n")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		case "/api/v1/workspaces/w1/agent-sessions":
			switch resyncReads.Add(1) {
			case 1:
				close(resync)
				_, _ = io.WriteString(w, `{"sessions":[]}`)
			case 2:
				_, _ = io.WriteString(w, reports)
			case 3:
				_, _ = io.WriteString(w, `{"sessions":[]}`)
			default:
				cancel()
			}
		case "/api/v1/workspaces/w1/targets":
			_, _ = io.WriteString(w, `{"targets":[]}`)
		default:
			assert.Fail("unexpected request", r.URL.Path)
		}
	})
	var output bytes.Buffer
	opens := 0
	err := Watch(ctx, func() (*apiclient.Client, error) {
		opens++
		if opens == 1 {
			return first, nil
		}
		return second, nil
	}, Options{Workspaces: []string{"w1"}}, &output)
	require.ErrorIs(err, context.Canceled)
	assert.NotContains(output.String(), "private")
	var reasons []string
	var snapshots []Snapshot
	for line := range strings.Lines(output.String()) {
		var snapshot Snapshot
		require.NoError(json.Unmarshal([]byte(line), &snapshot))
		assert.Equal(1, snapshot.Version)
		assert.Equal("w1", snapshot.WorkspaceID)
		assert.False(snapshot.ObservedAt.IsZero())
		reasons = append(reasons, snapshot.Reason)
		snapshots = append(snapshots, snapshot)
	}
	require.Equal([]string{"initial", "change", "disconnected", "resync", "change", "disconnected", "resync"}, reasons)
	require.Len(snapshots[0].Sessions, 2)
	assert.Equal("approval", snapshots[0].Sessions[0].State)
	assert.Equal("input", snapshots[0].Sessions[1].State)
	assert.Equal("done", snapshots[1].Sessions[0].State)
	assert.Equal("stream", snapshots[2].Unknown[0].Component)
	assert.Empty(snapshots[3].Sessions)
	assert.Len(snapshots[4].Sessions, 2)
	require.Len(snapshots[5].Unknown, 1)
	assert.Equal("invalid", snapshots[5].Unknown[0].Code)
	assert.Empty(snapshots[6].Sessions)
}

func TestAgentEventsDenied(t *testing.T) {
	for _, status := range []int{401, 403} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, "private", status)
			})
			var output bytes.Buffer
			opens := 0
			err := Watch(t.Context(), func() (*apiclient.Client, error) { opens++; return client, nil }, Options{Workspaces: []string{"w1"}}, &output)
			require.Error(t, err)
			require.NotErrorIs(t, err, ErrDisconnected)
			assert.Equal(t, 1, opens)
			assert.NotContains(t, err.Error()+output.String(), "private")
		})
	}
}

func TestAgentEventsInvalidFrames(t *testing.T) {
	for _, frame := range []string{
		"id: 1\nevent: workspace_status\ndata: {}\n",
		"id: 1\nevent: workspace_status\ndata: {\n\n",
		"id: x\nevent: workspace_status\ndata: {}\n\n",
		"id: 1\nevent: workspace_status\n\n",
		"data: " + strings.Repeat("x", 1<<20) + "\n\n",
	} {
		timer := time.NewTimer(time.Hour)
		pending := make(chan hint, 1)
		err := readStream(strings.NewReader(frame), pending, timer)
		timer.Stop()
		require.ErrorIs(t, err, errFrame)
		assert.Empty(t, pending)
	}
}

func TestAgentEventsSilence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var reads atomic.Int32
		var opens atomic.Int32
		client, err := apiclient.NewWithHTTPClient("http://forge.test", &http.Client{Transport: serverfake.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Path == "/api/v1/events" {
				if opens.Add(1) > 1 {
					<-req.Context().Done()
					return nil, req.Context().Err()
				}
				reader, writer := io.Pipe()
				go func() { <-req.Context().Done(); _ = writer.Close() }()
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: reader}, nil
			}
			body := `{"targets":[]}`
			if strings.HasSuffix(req.URL.Path, "/agent-sessions") {
				if reads.Add(1) == 1 {
					body = reports
				} else {
					body = `{"sessions":[]}`
				}
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
		})})
		require.NoError(t, err)
		var out bytes.Buffer
		err = Watch(t.Context(), func() (*apiclient.Client, error) { return client, nil }, Options{Workspaces: []string{"w1"}}, &out)
		require.ErrorIs(t, err, ErrDisconnected)
		assert.Equal(t, int32(4), opens.Load())
		assert.Contains(t, out.String(), `"reason":"change"`)
		assert.Equal(t, 1, strings.Count(out.String(), `"reason":"disconnected"`))
	})
}

func TestAgentEventsSessionEvidence(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	var out bytes.Buffer
	watch := watcher{opts: Options{Workspaces: []string{"w1"}}, output: jsontext.NewEncoder(&out), previous: make(map[string]Snapshot)}
	var fixture atomic.Value
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/agent-sessions") {
			_, _ = io.WriteString(w, fixture.Load().(string))
			return
		}
		_, _ = io.WriteString(w, `{"targets":[]}`)
	})
	one := `{"agent":"codex","session_id":"s1","runtime_session_key":"r1","state":"working","updated_at":"2026-01-01T00:00:00Z"}`
	later := strings.Replace(one, "00:00:00", "01:00:00", 1)
	done := strings.Replace(one, "working", "done", 1)
	refresh := func(rows string) {
		t.Helper()
		fixture.Store(`{"sessions":[` + rows + `]}`)
		require.NoError(watch.refresh(t.Context(), client, "change"))
	}
	refresh(one)
	refresh(later)
	watch.opts.StallAfter = time.Second
	refresh(one)
	refresh(later)
	refresh(later)
	assert.Equal(3, strings.Count(out.String(), "\n"))
	assert.Equal(2, strings.Count(out.String(), `"possible_stall":true`))
	refresh(done)
	refresh(done + "," + done)
	refresh(strings.Replace(done, "00:00:00", "01:00:00", 1))
	assert.Equal(5, strings.Count(out.String(), "\n"))
	refresh(done + "," + one)
	assert.Contains(out.String(), `"code":"ambiguous"`)
	refresh(strings.Replace(one, "working", "parked", 1))
	assert.Contains(out.String(), `"code":"invalid"`)
	refresh("")
	assert.Contains(out.String(), `"reason":"resync"`)
	reader, writer := io.Pipe()
	require.NoError(reader.CloseWithError(errors.New("private")))
	err := Watch(t.Context(), func() (*apiclient.Client, error) { return client, nil }, Options{Workspaces: []string{"w1"}, Once: true}, writer)
	require.Error(err)
	assert.NotContains(err.Error(), "private")
}

func TestAgentActivityChanged(t *testing.T) {
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	pending := make(chan hint, 1)
	err := readStream(strings.NewReader("id: 9\nevent: agent_activity_changed\ndata: {}\n\nid: 10\nevent: unrelated\ndata: {}\n\n"), pending, timer)
	require.ErrorIs(t, err, ErrDisconnected)
	require.Len(t, pending, 1)
	assert.False(t, (<-pending).stale)
}

func TestAgentEventsOnceFailurePriority(t *testing.T) {
	for _, tc := range []struct {
		name       string
		workspaces []string
		temporary  bool
	}{
		{"sessions timeout", []string{"timeout", "valid"}, true},
		{"target disconnect", []string{"targets", "valid"}, true},
		{"pull disconnect", []string{"pull", "valid"}, true},
		{"temporary service error", []string{"busy", "valid"}, true},
		{"bad response first", []string{"invalid", "timeout"}, false},
		{"bad response last", []string{"timeout", "invalid"}, false},
		{"permission first", []string{"denied", "targets"}, false},
		{"permission last", []string{"targets", "denied"}, false},
		{"mixed pull results", []string{"mixed", "valid"}, false},
		{"missing metadata", []string{"unavailable", "valid"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert := assert.New(t)
			require := require.New(t)
			transport := serverfake.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
				code := http.StatusOK
				body := `{"sessions":[]}`
				const pull = `{"type":"pr","number":9,"repo":{"provider":"github","platform_host":"a.example","platform_repo_id":1,"repo_path":"team/project"}}`
				switch req.URL.Path {
				case "/api/v1/workspaces/timeout/agent-sessions":
					return nil, context.DeadlineExceeded
				case "/api/v1/workspaces/targets/targets":
					return nil, io.EOF
				case "/api/v1/workspaces/invalid/agent-sessions":
					body = `{"private":`
				case "/api/v1/workspaces/denied/agent-sessions":
					code = http.StatusForbidden
				case "/api/v1/workspaces/busy/targets":
					code = http.StatusServiceUnavailable
				case "/api/v1/workspaces/unavailable/targets":
					body = `{"targets":[{"type":"pr","unavailable":true}]}`
				case "/api/v1/workspaces/pull/targets":
					body = `{"targets":[` + pull + `]}`
				case "/api/v1/workspaces/mixed/targets":
					body = `{"targets":[{"type":"pr"},` + pull + `]}`
				case "/api/v1/pulls":
					return nil, io.ErrUnexpectedEOF
				default:
					if strings.HasSuffix(req.URL.Path, "/targets") {
						body = `{"targets":[]}`
					}
				}
				return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			client, err := apiclient.NewWithHTTPClient("http://forge.test", &http.Client{Transport: transport})
			require.NoError(err)
			var out bytes.Buffer
			err = Watch(t.Context(), func() (*apiclient.Client, error) { return client, nil }, Options{Once: true, Workspaces: tc.workspaces}, &out)
			require.Error(err)
			if tc.temporary {
				require.ErrorIs(err, ErrDisconnected)
			} else {
				require.NotErrorIs(err, ErrDisconnected)
			}
			assert.NotContains(out.String()+err.Error(), "private")
			assert.NotContains(out.String()+err.Error(), "forge.test")
			lines := strings.Split(strings.TrimSpace(out.String()), "\n")
			require.Len(lines, len(tc.workspaces))
			for i, id := range tc.workspaces {
				var snapshot Snapshot
				require.NoError(json.Unmarshal([]byte(lines[i]), &snapshot))
				assert.Equal(id, snapshot.WorkspaceID)
				if id == "valid" {
					assert.Empty(snapshot.Unknown)
				} else {
					assert.NotEmpty(snapshot.Unknown)
				}
			}
		})
	}
}
