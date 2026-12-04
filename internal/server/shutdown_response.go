package server

import (
	"context"
	"net/http"

	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/server/routepolicy"
)

// serverStoppingProblem answers work that shutdown cut short. The work's
// own error would blame the provider or the database for a cancellation.
func serverStoppingProblem() *httpapi.ProblemError {
	return httpapi.NewProblem(
		http.StatusServiceUnavailable, httpapi.CodeServiceUnavailable,
		"Forge is stopping or restarting. Try again in a moment.", nil,
	)
}

// stoppingResponseWriter replaces a server error written after stop ended
// with serverStoppingProblem.
type stoppingResponseWriter struct {
	http.ResponseWriter
	stop     context.Context
	replaced bool
}

func (w *stoppingResponseWriter) WriteHeader(status int) {
	if w.replaced {
		return
	}
	if status < http.StatusInternalServerError || w.stop.Err() == nil {
		w.ResponseWriter.WriteHeader(status)
		return
	}
	w.replaced = true
	w.Header().Del("Content-Length")
	routepolicy.WriteProblemResponse(w.ResponseWriter, serverStoppingProblem())
}

func (w *stoppingResponseWriter) Write(p []byte) (int, error) {
	if w.replaced {
		return len(p), nil
	}
	return w.ResponseWriter.Write(p)
}

func (w *stoppingResponseWriter) Flush() {
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *stoppingResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}
