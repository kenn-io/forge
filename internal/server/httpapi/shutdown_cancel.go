package httpapi

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
)

const cancelOnShutdownMetadataKey = "_forge_cancel_on_shutdown"

// CancelOnShutdown marks a non-GET operation whose handler may be abandoned
// when shutdown starts: it changes no provider state, and a client that sees
// the failure can repeat it. Unmarked writes keep running until the server's
// drain deadline so a merge or comment is never cut off mid-call.
func CancelOnShutdown(op huma.Operation) huma.Operation {
	if op.Metadata == nil {
		op.Metadata = map[string]any{}
	}
	op.Metadata[cancelOnShutdownMetadataKey] = true
	return op
}

// RequestCancelsOnShutdown reports whether r ends when shutdown starts. Reads
// are safe to repeat, so they do not hold the drain. Upgrade requests are
// left alone: once hijacked they no longer hold the drain, and their
// handlers decide what a shutdown means for the session they carry.
func RequestCancelsOnShutdown(r *http.Request) bool {
	return (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
		r.Header.Get("Upgrade") == ""
}

// ShutdownCancelMiddleware ends marked operations when stop does.
func ShutdownCancelMiddleware(stop context.Context) func(huma.Context, func(huma.Context)) {
	return func(ctx huma.Context, next func(huma.Context)) {
		if marked, _ := ctx.Operation().Metadata[cancelOnShutdownMetadataKey].(bool); !marked {
			next(ctx)
			return
		}
		requestCtx, release := StreamContext(ctx.Context(), stop)
		defer release()
		next(huma.WithContext(ctx, requestCtx))
	}
}
