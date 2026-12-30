package server

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/promo"
	"go.kenn.io/forge/internal/server/mcpapi"
	"go.kenn.io/forge/internal/server/routepolicy"
)

// registerPromoNotice gives the bundled web UI the one-time Kenn app notice.
// Only a browser on the daemon's own machine gets it, so proxied and hosted
// servers never show it. The route stays out of the API contract because nothing
// else uses it.
func (s *Server) registerPromoNotice(api huma.API) {
	op := &huma.Operation{OperationID: "claim-promo-notice", Method: http.MethodPost, Path: "/promo/claim", Hidden: true}
	api.Adapter().Handle(op, func(ctx huma.Context) {
		r, w := humago.Unwrap(ctx)
		if !s.claimPromoNotice(r) {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		routepolicy.WriteJSON(w, http.StatusOK, map[string]string{"text": promo.Text, "url": promo.URL})
	})
}

func (s *Server) claimPromoNotice(r *http.Request) bool {
	// The browser's own Origin catches a local proxy that rewrites Host.
	host, err := config.ParseHostKey(r.Host)
	if err != nil || !mcpapi.IsDirectLoopbackRequest(r, host.Port) || r.Header.Get("Origin") != "http://"+r.Host {
		return false
	}
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	return s.cfg != nil && promo.Claim(s.cfg.DataDir, s.cfg.DisablePromo)
}
