package providerplane

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/federationauth"
)

func TestProviderEventFilterOwnsOnlyHubProviderEvents(t *testing.T) {
	t.Parallel()

	for _, eventType := range []string{
		"data_changed", "sync_status", "pr_detail_refreshed",
		"pr_ci_refresh_queued", "pr_ci_refreshed", "deferred_merge_completed",
		"workflow_dispatch_progress", "workflow_runs_changed", "worklists_changed",
	} {
		assert.True(t, IsHubProviderEvent(eventType), eventType)
	}
	for _, eventType := range []string{
		"workspace_created", "workspace_status", "workspace_diff_changed",
		"runtime_status", "config.changed", "docs.changed", "kata.changed",
		"hub_connection_changed", "reconnect.stale",
	} {
		assert.False(t, IsHubProviderEvent(eventType), eventType)
	}
}

func TestEventClientDeliversWorkflowDispatchProgress(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"unresolved", "located", "updated", "timed_out"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			assert := assert.New(t)
			require := require.New(t)
			payload := `{"dispatch_id":"dispatch-1","status":"` + status + `","run":{"id":"run-1"}}`
			var received []Event
			client := &EventClient{onEvent: func(_ context.Context, event Event) error {
				received = append(received, event)
				return nil
			}}
			var cursor uint64
			_, err := client.readStream(t.Context(), strings.NewReader(
				": "+FederationReplayCompleteComment+"\n\n"+
					"id: 1\nevent: workflow_dispatch_progress\ndata: "+payload+"\n\n",
			), &cursor)
			require.ErrorIs(err, io.ErrUnexpectedEOF)
			require.Len(received, 1)
			assert.Equal("workflow_dispatch_progress", received[0].Type)
			assert.JSONEq(payload, string(received[0].Data))
		})
	}
}

func TestEventClientDeliversWorkflowRunActivity(t *testing.T) {
	t.Parallel()
	var received []Event
	client := &EventClient{onEvent: func(_ context.Context, event Event) error {
		received = append(received, event)
		return nil
	}}
	var cursor uint64
	_, err := client.readStream(t.Context(), strings.NewReader(
		": "+FederationReplayCompleteComment+"\n\n"+
			"id: 1\nevent: workflow_runs_changed\ndata: {\"provider\":\"github\",\"platform_host\":\"github.com\",\"platform_repo_id\":\"R_project\"}\n\n",
	), &cursor)
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	require.Len(t, received, 1)
	assert.Equal(t, "workflow_runs_changed", received[0].Type)
}

func TestEventClientReconnectBackoffResetsAfterSuccessfulConnection(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	t.Parallel()

	var calls atomic.Int64
	client := stubClient(func(
		_ context.Context, scope federationauth.Scope, request *http.Request,
	) (*http.Response, error) {
		assert.Equal(federationauth.ScopeEventsRead, scope)
		assert.Equal("/api/v1/federation/events", request.URL.Path)
		call := calls.Add(1)
		if call <= 3 {
			return eventResponse(http.StatusServiceUnavailable, "application/problem+json", `{}`), nil
		}
		return eventResponse(
			http.StatusOK, "text/event-stream",
			": "+FederationReplayCompleteComment+"\n\n"+
				"id: 40\nevent: data_changed\ndata: {}\n\n",
		), nil
	})
	ctx, cancel := context.WithCancel(t.Context())
	var delays []time.Duration
	events := make(chan Event, 1)
	eventClient, err := NewEventClient(EventClientOptions{
		Client: client,
		OnEvent: func(_ context.Context, event Event) error {
			events <- event
			return nil
		},
		RetryDelay: func(failureCount int) time.Duration {
			delay := time.Second << (failureCount - 1)
			if delay > maxEventRetryDelay {
				return maxEventRetryDelay
			}
			return delay
		},
		Wait: func(_ context.Context, delay time.Duration) error {
			delays = append(delays, delay)
			if len(delays) == 4 {
				cancel()
				return context.Canceled
			}
			return nil
		},
	})
	require.NoError(err)

	eventClient.Run(ctx)

	assert.Equal([]time.Duration{
		time.Second, 2 * time.Second, 4 * time.Second, time.Second,
	}, delays)
	select {
	case event := <-events:
		assert.Equal(uint64(40), event.ID)
		assert.Equal("data_changed", event.Type)
	default:
		require.Fail("expected a decoded event")
	}
}

func TestEventClientRecoversFromPoisonFrameWithoutPublishingIt(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	t.Parallel()

	body := strings.Join([]string{
		": " + FederationReplayCompleteComment, "",
		"id: 41", "event: pr_detail_refreshed", "data: {", "",
		"id: 42", "event: data_changed", "data: {}", "", "",
	}, "\n")
	client := stubClient(func(
		_ context.Context, _ federationauth.Scope, _ *http.Request,
	) (*http.Response, error) {
		return eventResponse(http.StatusOK, "text/event-stream", body), nil
	})
	var resyncs atomic.Int64
	var published []Event
	eventClient, err := NewEventClient(EventClientOptions{
		Client: client,
		OnResync: func(context.Context) error {
			resyncs.Add(1)
			return nil
		},
		OnEvent: func(_ context.Context, event Event) error {
			published = append(published, event)
			return nil
		},
	})
	require.NoError(err)
	cursor := uint64(0)

	opened, err := eventClient.runOnce(t.Context(), &cursor)

	assert.True(opened)
	require.ErrorIs(err, io.ErrUnexpectedEOF)
	assert.Equal(int64(2), resyncs.Load())
	require.Len(published, 1)
	assert.Equal(uint64(42), published[0].ID)
	assert.Equal(uint64(42), cursor)
}

func TestEventClientAcceptsLowerStaleIDAfterHubRestart(t *testing.T) {
	assert := assert.New(t)
	t.Parallel()

	client := stubClient(func(
		_ context.Context, _ federationauth.Scope, _ *http.Request,
	) (*http.Response, error) {
		return eventResponse(
			http.StatusOK, "text/event-stream",
			"id: 2\nevent: reconnect.stale\ndata: {}\n\n"+
				": "+FederationReplayCompleteComment+"\n\n",
		), nil
	})
	var resyncs atomic.Int64
	eventClient, err := NewEventClient(EventClientOptions{
		Client: client,
		OnResync: func(context.Context) error {
			resyncs.Add(1)
			return nil
		},
	})
	require.NoError(t, err)
	cursor := uint64(900)

	opened, err := eventClient.runOnce(t.Context(), &cursor)

	assert.True(opened)
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	assert.Equal(int64(1), resyncs.Load())
	assert.Equal(uint64(2), cursor)
}

func TestEventRetryDelayIsJitteredAndBounded(t *testing.T) {
	assert := assert.New(t)
	t.Parallel()

	minDraw := func(int64) int64 { return 0 }
	maxDraw := func(n int64) int64 { return n - 1 }

	assert.Equal(800*time.Millisecond, eventRetryDelayWithJitter(1, minDraw))
	assert.Equal(1200*time.Millisecond, eventRetryDelayWithJitter(1, maxDraw))
	assert.Equal(3200*time.Millisecond, eventRetryDelayWithJitter(99, minDraw))
	assert.Equal(maxEventRetryDelay, eventRetryDelayWithJitter(99, maxDraw))

	for range 32 {
		first := jitteredEventRetryDelay(1)
		assert.GreaterOrEqual(first, 800*time.Millisecond)
		assert.LessOrEqual(first, 1200*time.Millisecond)

		ceiling := jitteredEventRetryDelay(99)
		assert.GreaterOrEqual(ceiling, 3200*time.Millisecond)
		assert.LessOrEqual(ceiling, maxEventRetryDelay)
	}
}

func TestEventClientShutdownInterruptsReconnectWait(t *testing.T) {
	require := require.New(t)
	t.Parallel()

	var calls atomic.Int64
	client := stubClient(func(
		_ context.Context, _ federationauth.Scope, _ *http.Request,
	) (*http.Response, error) {
		calls.Add(1)
		return eventResponse(http.StatusUnauthorized, "application/problem+json", `{}`), nil
	})
	waitStarted := make(chan struct{}, 1)
	eventClient, err := NewEventClient(EventClientOptions{
		Client:     client,
		RetryDelay: func(int) time.Duration { return time.Hour },
		Wait: func(ctx context.Context, delay time.Duration) error {
			waitStarted <- struct{}{}
			return waitForEventRetry(ctx, delay)
		},
	})
	require.NoError(err)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		eventClient.Run(ctx)
		close(done)
	}()
	select {
	case <-waitStarted:
	case <-time.After(time.Second):
		require.FailNow("event client did not start its reconnect wait")
	}

	cancel()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		require.Fail("event client did not stop after cancellation")
	}
	assert.Equal(t, int64(1), calls.Load())
}

func TestEventClientProtocolFailuresRetainBackoffAttempt(t *testing.T) {
	t.Parallel()

	client := stubClient(func(
		_ context.Context, _ federationauth.Scope, _ *http.Request,
	) (*http.Response, error) {
		return eventResponse(http.StatusOK, "application/json", `{}`), nil
	})
	ctx, cancel := context.WithCancel(t.Context())
	var attempts []int
	eventClient, err := NewEventClient(EventClientOptions{
		Client: client,
		RetryDelay: func(failureCount int) time.Duration {
			attempts = append(attempts, failureCount)
			return time.Second
		},
		Wait: func(context.Context, time.Duration) error {
			if len(attempts) == 3 {
				cancel()
				return context.Canceled
			}
			return nil
		},
	})
	require.NoError(t, err)

	eventClient.Run(ctx)

	assert.Equal(t, []int{1, 2, 3}, attempts)
}

func TestEventClientReportsInitialConnectionAfterAuthoritativeRefresh(t *testing.T) {
	t.Parallel()

	client := stubClient(func(
		_ context.Context, _ federationauth.Scope, _ *http.Request,
	) (*http.Response, error) {
		return eventResponse(
			http.StatusOK, "text/event-stream",
			": "+FederationReplayCompleteComment+"\n\n",
		), nil
	})
	var mu sync.Mutex
	var steps []string
	eventClient, err := NewEventClient(EventClientOptions{
		Client: client,
		OnResync: func(context.Context) error {
			mu.Lock()
			steps = append(steps, "refresh")
			mu.Unlock()
			return nil
		},
		OnConnectionChanged: func(connected bool) {
			mu.Lock()
			steps = append(steps, "connected="+map[bool]string{true: "true", false: "false"}[connected])
			mu.Unlock()
		},
	})
	require.NoError(t, err)
	cursor := uint64(0)

	_, err = eventClient.runOnce(t.Context(), &cursor)

	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, []string{"refresh", "connected=true"}, steps)
}

func TestEventClientRefreshesAfterReplayBeforeReportingConnected(t *testing.T) {
	t.Parallel()

	client := stubClient(func(
		_ context.Context, _ federationauth.Scope, _ *http.Request,
	) (*http.Response, error) {
		return eventResponse(
			http.StatusOK, "text/event-stream",
			"id: 5\nevent: sync_status\ndata: {\"running\":true}\n\n"+
				": "+FederationReplayCompleteComment+"\n\n",
		), nil
	})
	var steps []string
	eventClient, err := NewEventClient(EventClientOptions{
		Client: client,
		OnEvent: func(_ context.Context, event Event) error {
			steps = append(steps, "replay="+event.Type)
			return nil
		},
		OnResync: func(context.Context) error {
			steps = append(steps, "refresh")
			return nil
		},
		OnConnectionChanged: func(connected bool) {
			steps = append(steps, "connected="+map[bool]string{true: "true", false: "false"}[connected])
		},
	})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	eventClient.wait = func(context.Context, time.Duration) error {
		cancel()
		return context.Canceled
	}

	eventClient.Run(ctx)

	assert.Equal(t, []string{
		"replay=sync_status", "refresh",
		"connected=true", "connected=false",
	}, steps)
}

func eventResponse(status int, contentType, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{contentType}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

// fakeTimers stands in for time.AfterFunc: advance moves a fake clock and
// fires every timer whose deadline it reaches.
type fakeTimers struct {
	now    time.Duration
	timers []*fakeTimer
}

type fakeTimer struct {
	deadline time.Duration
	fire     func()
	stopped  bool
}

func (f *fakeTimers) afterFunc(delay time.Duration, fire func()) func() bool {
	timer := &fakeTimer{deadline: f.now + delay, fire: fire}
	f.timers = append(f.timers, timer)
	return func() bool {
		wasPending := !timer.stopped
		timer.stopped = true
		return wasPending
	}
}

func (f *fakeTimers) advance(delay time.Duration) {
	f.now += delay
	for _, timer := range f.timers {
		if !timer.stopped && timer.deadline <= f.now {
			timer.stopped = true
			timer.fire()
		}
	}
}

func recordConnections(ctx context.Context, steps *[]string) func(bool) {
	return func(connected bool) {
		if ctx.Err() == nil {
			*steps = append(*steps, "connected="+strconv.FormatBool(connected))
		}
	}
}

func readyStream() *http.Response {
	return eventResponse(
		http.StatusOK, "text/event-stream", ": "+FederationReplayCompleteComment+"\n\n",
	)
}

// runHubSequence answers one connection attempt per entry, true for a
// stream that reaches the replay marker and false for a hub that is down,
// advancing fake time by each retry delay. It returns the connection
// changes the spoke reported before shutdown.
func runHubSequence(t *testing.T, hubUp []bool, retryDelay time.Duration) []string {
	t.Helper()
	var calls atomic.Int64
	client := stubClient(func(
		_ context.Context, _ federationauth.Scope, _ *http.Request,
	) (*http.Response, error) {
		if hubUp[calls.Add(1)-1] {
			return readyStream(), nil
		}
		return eventResponse(http.StatusBadGateway, "text/plain", ""), nil
	})
	ctx, cancel := context.WithCancel(t.Context())
	timers := &fakeTimers{}
	var steps []string
	eventClient, err := NewEventClient(EventClientOptions{
		Client:              client,
		OnConnectionChanged: recordConnections(ctx, &steps),
		RetryDelay:          func(int) time.Duration { return retryDelay },
		Wait: func(context.Context, time.Duration) error {
			if int(calls.Load()) == len(hubUp) {
				cancel()
				return context.Canceled
			}
			timers.advance(retryDelay)
			return nil
		},
	})
	require.NoError(t, err)
	eventClient.afterFunc = timers.afterFunc

	eventClient.Run(ctx)

	return steps
}

func TestEventClientKeepsConnectionThroughBriefHubRestart(t *testing.T) {
	t.Parallel()

	steps := runHubSequence(t, []bool{true, false, false, true}, 2*time.Second)

	// The reconnect reports connected again, with no outage in between, so a
	// tab whose read failed during the restart clears its banner.
	assert.Equal(t, []string{"connected=true", "connected=true"}, steps)
}

func TestEventClientReportsOutageThatOutlastsGrace(t *testing.T) {
	t.Parallel()

	hubUp := []bool{true}
	for range int(hubOutageGrace/(4*time.Second)) + 2 {
		hubUp = append(hubUp, false)
	}
	hubUp = append(hubUp, true)

	steps := runHubSequence(t, hubUp, 4*time.Second)

	assert.Equal(t, []string{"connected=true", "connected=false", "connected=true"}, steps)
}

func TestEventClientReportsOutageWhileReconnectStalls(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	timers := &fakeTimers{}
	var steps []string
	var calls atomic.Int64
	client := stubClient(func(
		_ context.Context, _ federationauth.Scope, _ *http.Request,
	) (*http.Response, error) {
		if calls.Add(1) == 1 {
			return readyStream(), nil
		}
		// The reconnect hangs past the grace period, then shutdown ends it.
		timers.advance(hubOutageGrace)
		cancel()
		return nil, context.Canceled
	})
	eventClient, err := NewEventClient(EventClientOptions{
		Client:              client,
		OnConnectionChanged: recordConnections(ctx, &steps),
		Wait:                func(context.Context, time.Duration) error { return nil },
	})
	require.NoError(t, err)
	eventClient.afterFunc = timers.afterFunc

	eventClient.Run(ctx)

	assert.Equal(t, []string{"connected=true", "connected=false"}, steps)
}

func TestEventClientResyncOnHealthyStreamReportsNoChange(t *testing.T) {
	t.Parallel()

	client := stubClient(func(
		_ context.Context, _ federationauth.Scope, _ *http.Request,
	) (*http.Response, error) {
		return eventResponse(
			http.StatusOK, "text/event-stream",
			": "+FederationReplayCompleteComment+"\n\n"+
				"id: 7\nevent: reconnect.stale\ndata: {}\n\n",
		), nil
	})
	var steps []string
	eventClient, err := NewEventClient(EventClientOptions{
		Client:              client,
		OnConnectionChanged: recordConnections(t.Context(), &steps),
	})
	require.NoError(t, err)
	cursor := uint64(0)

	_, err = eventClient.runOnce(t.Context(), &cursor)

	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	assert.Equal(t, []string{"connected=true"}, steps)
}
