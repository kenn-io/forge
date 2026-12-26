package semantic

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/kit/embedclient"
	"go.kenn.io/kit/embedconfig"
	"go.kenn.io/kit/embedlocal"
)

func TestLocalEncoderDefaults(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		builtin                   bool
		batch, timeout, wantBatch int
		wantTimeout               time.Duration
	}{
		{"builtin", true, 0, 0, embedlocal.BatchItems, embedlocal.RequestTimeout},
		{"ollama", false, 0, 0, embedconfig.DefaultBatchItems, embedconfig.DefaultTimeout},
		{"builtin overrides", true, 12, 45, 12, 45 * time.Second},
		{"builtin batch override", true, 12, 0, 12, embedlocal.RequestTimeout},
		{"builtin timeout override", true, 0, 45, embedlocal.BatchItems, 45 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := embedconfig.Embedder{BaseURL: "http://127.0.0.1:1/v1", Model: "test", Dims: 2, BatchSize: tc.batch, TimeoutSeconds: tc.timeout}
			enc, err := NewEncoder(cfg, func(context.Context, Confirm) (string, bool, error) { return cfg.BaseURL, tc.builtin, nil })
			require.NoError(t, err)
			options, _, err := enc.optionsForRequest(t.Context())
			require.NoError(t, err)
			assert.Equal(t, tc.wantBatch, options.Batch.Items)
			assert.Equal(t, tc.wantTimeout, options.Transport.Timeout)
		})
	}
}

func TestConfiguredEncoderDefaults(t *testing.T) {
	cfg := embedconfig.Embedder{BaseURL: "http://127.0.0.1:1/v1", Model: "test", Dims: 2}
	enc, err := NewEncoder(cfg, nil)
	require.NoError(t, err)
	options, _, err := enc.optionsForRequest(t.Context())
	require.NoError(t, err)
	assert.Equal(t, embedconfig.DefaultBatchItems, options.Batch.Items)
	assert.Equal(t, embedconfig.DefaultTimeout, options.Transport.Timeout)
}

func TestEncoderReachableServerMissingModel(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusFailedDependency)
		_, _ = io.WriteString(w, `{"error":{"code":"model_unavailable"}}`)
	}))
	t.Cleanup(server.Close)
	cfg := embedconfig.Embedder{BaseURL: server.URL, Model: "test", Dims: 2}
	local, err := NewEncoder(cfg, func(context.Context, Confirm) (string, bool, error) { return server.URL, true, nil })
	require.NoError(t, err)
	_, err = local.query(t.Context(), "cache")
	require.ErrorIs(t, err, ErrModelPending)

	configured, err := NewEncoder(cfg, nil)
	require.NoError(t, err)
	_, err = configured.query(t.Context(), "cache")
	var apiErr *embedclient.APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusFailedDependency, apiErr.StatusCode)
	assert.NotErrorIs(t, err, ErrModelUnavailable)
}

func TestEncoderSplitsTimedOutBatch(t *testing.T) {
	var sizes []int
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Input []string `json:"input"`
		}
		if !assert.NoError(t, json.UnmarshalRead(r.Body, &body)) {
			return
		}
		mu.Lock()
		sizes = append(sizes, len(body.Input))
		mu.Unlock()
		if len(body.Input) > 2 {
			<-r.Context().Done()
			return
		}
		data := make([]map[string]any, len(body.Input))
		for i := range body.Input {
			data[i] = map[string]any{"index": i, "embedding": []float32{1, 1}}
		}
		assert.NoError(t, json.MarshalWrite(w, map[string]any{"data": data}))
	}))
	t.Cleanup(server.Close)
	cfg := embedconfig.Embedder{BaseURL: server.URL, Model: "test", Dims: 2}
	enc, err := NewEncoder(cfg, nil)
	require.NoError(t, err)
	enc.options.HTTP = &http.Client{Timeout: 100 * time.Millisecond} //nolint:kennlint // deadlinetest: force an oversized request to time out
	enc.client, err = embedclient.New(enc.options)
	require.NoError(t, err)
	vectors, err := enc.documents(t.Context(), []string{"a", "b", "c", "d"})
	require.NoError(t, err)
	require.Len(t, vectors, 4)
	mu.Lock()
	assert.Equal(t, []int{4, 2, 2}, sizes)
	mu.Unlock()
}

func TestBuiltinEncoderSerializesRequests(t *testing.T) {
	started := make(chan struct{}, 2)
	finish := make(chan struct{})
	release := sync.OnceFunc(func() { close(finish) })
	defer release()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		select {
		case <-finish:
		case <-r.Context().Done():
			return
		}
		assert.NoError(t, json.MarshalWrite(w, map[string]any{"data": []any{map[string]any{"index": 0, "embedding": []float32{1, 1}}}}))
	}))
	t.Cleanup(server.Close)
	cfg := embedconfig.Embedder{BaseURL: server.URL, Model: "test", Dims: 2}
	enc, err := NewEncoder(cfg, func(context.Context, Confirm) (string, bool, error) { return server.URL, true, nil })
	require.NoError(t, err)
	first := make(chan error, 1)
	go func() { _, err := enc.query(t.Context(), "first"); first <- err }()
	<-started
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond) //nolint:kennlint // deadlinetest: the second request must wait for the first
	defer cancel()
	_, err = enc.query(ctx, "second")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Empty(t, started)
	release()
	require.NoError(t, <-first)
}

func TestEncoderReportsTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}))
	t.Cleanup(server.Close)
	cfg := embedconfig.Embedder{BaseURL: server.URL, Model: "test", Dims: 2}
	enc, err := NewEncoder(cfg, nil)
	require.NoError(t, err)
	enc.options.HTTP = &http.Client{Timeout: 100 * time.Millisecond} //nolint:kennlint // deadlinetest: test the request timeout message
	enc.options.Retry.MaxAttempts = 1
	enc.client, err = embedclient.New(enc.options)
	require.NoError(t, err)
	_, err = enc.documents(t.Context(), []string{"slow"})
	require.ErrorContains(t, err, "embed request timed out")
}

func TestBuiltinQueryRunsBetweenDocumentBatches(t *testing.T) {
	firstStarted := make(chan struct{})
	finishFirst := make(chan struct{})
	secondStarted := make(chan struct{})
	finishSecond := make(chan struct{})
	var releaseFirst, releaseSecond sync.Once
	defer releaseFirst.Do(func() { close(finishFirst) })
	defer releaseSecond.Do(func() { close(finishSecond) })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Input []string `json:"input"`
		}
		if !assert.NoError(t, json.UnmarshalRead(r.Body, &body)) {
			return
		}
		switch body.Input[0] {
		case "doc":
			if len(body.Input) == embedlocal.BatchItems {
				close(firstStarted)
				<-finishFirst
			} else {
				close(secondStarted)
				<-finishSecond
			}
		}
		data := make([]map[string]any, len(body.Input))
		for i := range data {
			data[i] = map[string]any{"index": i, "embedding": []float32{1, 1}}
		}
		assert.NoError(t, json.MarshalWrite(w, map[string]any{"data": data}))
	}))
	t.Cleanup(server.Close)
	cfg := embedconfig.Embedder{BaseURL: server.URL, Model: "test", Dims: 2}
	enc, err := NewEncoder(cfg, func(context.Context, Confirm) (string, bool, error) { return server.URL, true, nil })
	require.NoError(t, err)
	docs := make([]string, embedlocal.BatchItems+1)
	for i := range docs {
		docs[i] = "doc"
	}
	done := make(chan error, 1)
	go func() { _, err := enc.documents(t.Context(), docs); done <- err }()
	<-firstStarted
	ctx, cancel := context.WithTimeout(t.Context(), time.Second) // query must finish while indexing is blocked
	defer cancel()
	queryDone := make(chan error, 1)
	go func() { _, err := enc.query(ctx, "query"); queryDone <- err }()
	// Let the query queue while the first HTTP request holds the slot.
	time.Sleep(50 * time.Millisecond) //nolint:kennlint // sleeptest: real HTTP requests cannot run in a synctest bubble
	releaseFirst.Do(func() { close(finishFirst) })
	require.NoError(t, <-queryDone)
	<-secondStarted
	releaseSecond.Do(func() { close(finishSecond) })
	require.NoError(t, <-done)
}

func TestBuiltinQueryRunsBeforeTimedOutBatchSplits(t *testing.T) {
	started := make(chan string, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Input []string `json:"input"`
		}
		if !assert.NoError(t, json.UnmarshalRead(r.Body, &body)) {
			return
		}
		if len(body.Input) == 8 {
			started <- "doc8"
			<-r.Context().Done()
			return
		}
		if body.Input[0] == "query" {
			started <- "query"
		} else {
			started <- "doc4"
		}
		data := make([]map[string]any, len(body.Input))
		for i := range data {
			data[i] = map[string]any{"index": i, "embedding": []float32{1, 1}}
		}
		assert.NoError(t, json.MarshalWrite(w, map[string]any{"data": data}))
	}))
	t.Cleanup(server.Close)
	cfg := embedconfig.Embedder{BaseURL: server.URL, Model: "test", Dims: 2}
	enc, err := NewEncoder(cfg, func(context.Context, Confirm) (string, bool, error) { return server.URL, true, nil })
	require.NoError(t, err)
	enc.options.HTTP = &http.Client{Timeout: time.Second}
	docsDone := make(chan error, 1)
	go func() {
		_, err := enc.documents(t.Context(), []string{"doc", "doc", "doc", "doc", "doc", "doc", "doc", "doc"})
		docsDone <- err
	}()
	require.Equal(t, "doc8", <-started)
	enc.options.HTTP = &http.Client{Timeout: 5 * time.Second}
	queryDone := make(chan error, 1)
	go func() { _, err := enc.query(t.Context(), "query"); queryDone <- err }()
	assert.Equal(t, "query", <-started)
	assert.Equal(t, "doc4", <-started)
	assert.Equal(t, "doc4", <-started)
	require.NoError(t, <-queryDone)
	require.NoError(t, <-docsDone)
}

func TestModelReason(t *testing.T) {
	for _, tc := range []struct {
		cause error
		want  string
	}{
		{&url.Error{Op: "download", Err: syscall.ENOSPC}, "disk is full"},
		{&os.PathError{Op: "write", Err: os.ErrPermission}, "permission"},
		{&net.OpError{Op: "dial", Err: errors.New("unreachable")}, "internet connection"},
		{&os.PathError{Op: "open", Err: os.ErrNotExist}, "Forge's log"},
	} {
		cause := fmt.Errorf("%w: %w", ErrModelUnavailable, tc.cause)
		assert.Contains(t, ModelReason(cause), tc.want)
	}
}
