package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/promo"
)

func TestClaimPromoNotice(t *testing.T) {
	home := t.TempDir()
	for _, name := range []string{"HOME", "XDG_CONFIG_HOME", "AppData"} {
		t.Setenv(name, home)
	}
	t.Setenv(promo.OptOutEnv, "")
	s := &Server{cfg: &config.Config{DataDir: t.TempDir()}}
	request := func(peer, host, forwarded string) *http.Request {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/promo/claim", nil)
		r.RemoteAddr, r.Host = peer, host
		r.Header.Set("Origin", "http://"+host)
		if forwarded != "" {
			r.Header.Set("X-Forwarded-For", forwarded)
		}
		return r
	}
	local := request("127.0.0.1:50000", "127.0.0.1:8091", "")

	assert.False(t, s.claimPromoNotice(request("192.0.2.1:50000", "127.0.0.1:8091", "")), "remote peer")
	assert.False(t, s.claimPromoNotice(request("127.0.0.1:50000", "forge.example.com:8091", "")), "public host")
	assert.False(t, s.claimPromoNotice(request("127.0.0.1:50000", "127.0.0.1:8091", "192.0.2.1")), "reverse proxy")
	devProxy := request("127.0.0.1:50000", "127.0.0.1:8091", "")
	devProxy.Header.Set("Origin", "http://127.0.0.1:5173")
	assert.False(t, s.claimPromoNotice(devProxy), "local proxy that rewrites Host")
	s.cfg.DisablePromo = true
	assert.False(t, s.claimPromoNotice(local), "opted out")
	s.cfg.DisablePromo = false
	assert.True(t, s.claimPromoNotice(local))
	assert.False(t, s.claimPromoNotice(local), "already seen")
}
