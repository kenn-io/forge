package httpapi

import "net/http"

// RequestCancelsOnShutdown reports whether r ends when shutdown starts. Reads
// are safe to repeat, so they do not hold the drain. Upgrade requests are
// left alone: once hijacked they no longer hold the drain, and their
// handlers decide what a shutdown means for the session they carry.
func RequestCancelsOnShutdown(r *http.Request) bool {
	return (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
		r.Header.Get("Upgrade") == ""
}
