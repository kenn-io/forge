package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/stretchr/testify/require"
)

func TestShutdownCancelMiddlewareEndsOnlyMarkedOperations(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	stop, stopShutdown := context.WithCancel(t.Context())
	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("test", "0"))
	api.UseMiddleware(ShutdownCancelMiddleware(stop))
	release := make(chan struct{})
	finish := sync.OnceFunc(func() { close(release) })
	t.Cleanup(finish)
	contexts := make(chan context.Context, 2)
	blockUntilReleased := func(ctx context.Context, _ *struct{}) (*struct{}, error) {
		contexts <- ctx
		<-release
		return nil, nil
	}
	huma.Register(api, CancelOnShutdown(huma.Operation{
		OperationID: "refresh", Method: http.MethodPost, Path: "/refresh",
	}), blockUntilReleased)
	huma.Register(api, huma.Operation{
		OperationID: "merge", Method: http.MethodPost, Path: "/merge",
	}, blockUntilReleased)
	done := make(chan struct{}, 2)
	serve := func(path string) context.Context {
		go func() {
			mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, nil))
			done <- struct{}{}
		}()
		return <-contexts
	}
	refresh := serve("/refresh")
	merge := serve("/merge")

	stopShutdown()

	require.Eventually(func() bool { return refresh.Err() != nil }, time.Second, time.Millisecond)
	// Shutdown cancellation fires on its own goroutine; give a wrongly
	// bound merge the same chance to end before checking it did not.
	require.Never(func() bool { return merge.Err() != nil }, 50*time.Millisecond, time.Millisecond)
	finish()
	<-done
	<-done
}
