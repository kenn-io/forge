package hostapi

import (
	"net"
	"net/http"
	"sync"
)

// CloseUnusedConnsOnShutdown makes srv close connections that have not sent
// a request when Shutdown starts. Call it before Serve.
//
// http.Server.Shutdown waits up to about six seconds for such a connection,
// and a reverse proxy in front of Forge keeps them: Go's http.Transport pools
// a connection it dialed for a request that another connection served first.
// net/http never serves a request it reads after shutdown starts, so closing
// these connections early drops nothing that waiting would have served.
func CloseUnusedConnsOnShutdown(srv *http.Server) {
	tracker := &unusedConns{conns: map[net.Conn]struct{}{}}
	next := srv.ConnState
	srv.ConnState = func(c net.Conn, state http.ConnState) {
		if next != nil {
			next(c, state)
		}
		tracker.observe(c, state)
	}
	srv.RegisterOnShutdown(tracker.closeAll)
}

type unusedConns struct {
	mu           sync.Mutex
	conns        map[net.Conn]struct{}
	shuttingDown bool
}

func (u *unusedConns) observe(c net.Conn, state http.ConnState) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if state != http.StateNew {
		delete(u.conns, c)
		return
	}
	// Serve can still hand over a connection accepted while Shutdown closes
	// the listeners.
	if u.shuttingDown {
		_ = c.Close() // The connection is being dropped; its close error changes nothing.
		return
	}
	u.conns[c] = struct{}{}
}

// closeAll runs after Shutdown marks srv as shutting down, so a connection
// that reads its first request from here on returns without serving it.
func (u *unusedConns) closeAll() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.shuttingDown = true
	for c := range u.conns {
		_ = c.Close() // The connection is being dropped; its close error changes nothing.
	}
	clear(u.conns)
}
