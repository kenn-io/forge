package authapi

import (
	"net"
	"net/http"
	"strings"

	"go.kenn.io/forge/internal/config"
)

func IsLocalTerminalClipboardRequest(
	r *http.Request,
	trustReverseProxy bool,
) bool {
	return IsLocalTerminalClipboardRequestWithAddrs(
		r,
		trustReverseProxy,
		net.InterfaceAddrs,
	)
}

func IsLocalTerminalClipboardRequestWithAddrs(
	r *http.Request,
	trustReverseProxy bool,
	interfaceAddrs func() ([]net.Addr, error),
) bool {
	// Forwarded client metadata is authoritative only when the immediate
	// peer is the local reverse proxy. Requiring one address also rejects
	// proxies that append to a client-supplied X-Forwarded-For chain.
	if !IsLoopbackRemoteAddr(r.RemoteAddr) {
		return false
	}
	if !trustReverseProxy {
		return true
	}

	forwardedFor := r.Header.Values("X-Forwarded-For")
	if len(forwardedFor) != 1 || strings.Contains(forwardedFor[0], ",") {
		return false
	}
	clientIP := net.ParseIP(strings.TrimSpace(forwardedFor[0]))
	if clientIP == nil {
		return false
	}

	return config.IsInterfaceIP(clientIP, interfaceAddrs)
}
