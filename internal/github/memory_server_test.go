package github

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

// memoryServer answers requests to its URL in memory, so a test can run a
// silent provider's timeout on synctest's fake clock.
type memoryServer struct{ URL string }

type memoryServers map[string]http.Handler

func (s memoryServers) RoundTrip(r *http.Request) (*http.Response, error) {
	handler, ok := s[r.URL.Host]
	if !ok {
		return nil, fmt.Errorf("no memory server for %s", r.URL.Host)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, r)
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	response := recorder.Result()
	response.Request = r
	return response, nil
}

// newMemoryServer replaces http.DefaultTransport until the test ends, so
// tests that use it cannot run in parallel. Start every server before the
// first request.
func newMemoryServer(t *testing.T, handler http.Handler) *memoryServer {
	t.Helper()
	servers, ok := http.DefaultTransport.(memoryServers)
	if !ok {
		previous := http.DefaultTransport
		servers = memoryServers{}
		http.DefaultTransport = servers
		t.Cleanup(func() { http.DefaultTransport = previous })
	}
	host := fmt.Sprintf("memory-%d.example.com", len(servers))
	servers[host] = handler
	return &memoryServer{URL: "https://" + host}
}
