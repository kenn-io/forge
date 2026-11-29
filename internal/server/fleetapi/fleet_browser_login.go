package fleetapi

import (
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"go.kenn.io/forge/internal/apiclient/generated"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/federation"
	"go.kenn.io/forge/internal/federationauth"
	"go.kenn.io/forge/internal/server/httpapi"
)

const (
	browserLoginTicketParam = "login_ticket"
	browserAuthTokenParam   = "auth_token"
	maxBrowserLoginTicket   = 128
	// siblingBrowserLoginFailedReason marks a hub 502 that reports the
	// sibling's own failure, so a spoke can tell it apart from a 502 that a
	// proxy in front of a stopped hub returns.
	siblingBrowserLoginFailedReason = "siblingBrowserLoginFailed"
)

type browserLoginRequestBody struct {
	Path string `json:"path,omitempty" maxLength:"8192" doc:"Same-origin page to open on the destination, such as /pulls?state=open. Defaults to /."`
}

type browserLoginInput struct {
	NodeID string `path:"node_id" doc:"Stable node ID of the destination fleet host."`
	Body   *browserLoginRequestBody
}

type browserLoginOutputBody struct {
	URL       string    `json:"url" doc:"One-time login link on the destination Forge."`
	ExpiresAt time.Time `json:"expires_at" doc:"UTC instant after which the link no longer signs in."`
}

type browserLoginOutput = httpapi.BodyOutput[browserLoginOutputBody]

type browserLoginTicket struct {
	Ticket    string    `json:"ticket"`
	ExpiresAt time.Time `json:"expires_at"`
}

type siblingBrowserLoginTicketInput struct {
	NodeID        string `path:"node_id" doc:"Stable node ID of the sibling spoke to sign in to."`
	MemberTimeout string `query:"member_timeout" doc:"Maximum time the calling spoke allows the hub to wait for the sibling."`
}

type siblingBrowserLoginTicketBody struct {
	Ticket    string    `json:"ticket" doc:"Opaque single-use secret issued by the sibling spoke; append it to a page URL there as login_ticket."`
	ExpiresAt time.Time `json:"expires_at" doc:"UTC instant after which the ticket is rejected."`
	BaseURL   string    `json:"base_url" doc:"Enrolled origin of the sibling spoke, the only Forge that accepts the ticket."`
}

type siblingBrowserLoginTicketOutput = httpapi.BodyOutput[siblingBrowserLoginTicketBody]

// browserLoginRoute names the peer this daemon calls for a login ticket. A
// spoke has no credential for a sibling spoke, so it calls its hub, and the
// hub obtains the sibling's ticket with its own credential.
type browserLoginRoute struct {
	target fleetHostTarget
	// sibling is the destination node ID when target is the hub relaying the
	// request; it is empty when target itself issues the ticket.
	sibling string
}

func (h *Handler) registerBrowserLoginRoute(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "create-fleet-browser-login",
		Method:      http.MethodPost,
		Path:        "/fleet/hosts/{node_id}/browser-login",
		Summary:     "Create a one-time link that signs this browser into another Forge",
		Tags:        []string{"Fleet"},
	}, h.createBrowserLogin)
	// The fleet host prefix makes the federation authenticator require the
	// browser.login scope of /federation/browser-login-tickets, the route the
	// hub calls on the sibling.
	huma.Register(api, huma.Operation{
		OperationID: "issue-fleet-host-browser-login-ticket",
		Method:      http.MethodPost,
		Path:        "/fleet/hosts/{node_id}/federation/browser-login-tickets",
		Summary:     "Obtain a sibling spoke's one-time browser login ticket for a spoke",
		Tags:        []string{"Fleet"},
	}, h.issueSiblingBrowserLoginTicket)
}

// createBrowserLogin asks the destination for a one-time login ticket,
// directly or through this spoke's hub, and returns the link that consumes
// it. Peer calls use this daemon's outbound federation bearer; the browser
// never sees that bearer.
func (h *Handler) createBrowserLogin(
	ctx context.Context, input *browserLoginInput,
) (*browserLoginOutput, error) {
	rawPath := ""
	if input.Body != nil {
		rawPath = input.Body.Path
	}
	destination, err := browserLoginDestination(rawPath)
	if err != nil {
		return nil, err
	}
	nodeID := strings.TrimSpace(input.NodeID)
	route, err := h.resolveBrowserLoginTarget(nodeID)
	if err != nil {
		return nil, err
	}
	var ticket browserLoginTicket
	baseURL := route.target.member.BaseURL
	if route.sibling == "" {
		fleet := h.configSnapshot().Fleet
		ticket, err = h.requestBrowserLoginTicket(
			ctx, route.target, fleet.PeerTimeoutOrDefault(),
		)
	} else {
		ticket, baseURL, err = h.requestSiblingBrowserLoginTicket(ctx, route)
	}
	if err != nil {
		if problem, ok := errors.AsType[huma.StatusError](err); ok {
			return nil, problem
		}
		return nil, browserLoginUpstreamProblem(nodeID, err)
	}
	query := destination.RawQuery
	if query != "" {
		query += "&"
	}
	query += browserLoginTicketParam + "=" + url.QueryEscape(ticket.Ticket)
	link := strings.TrimRight(baseURL, "/") +
		destination.EscapedPath() + "?" + query
	return &browserLoginOutput{Body: browserLoginOutputBody{
		URL: link, ExpiresAt: ticket.ExpiresAt.UTC(),
	}}, nil
}

func browserLoginUpstreamProblem(nodeID string, err error) error {
	return httpapi.NewProblem(
		http.StatusBadGateway, httpapi.CodeUpstreamError,
		"fleet peer browser login failed: "+err.Error(),
		map[string]any{"hostKey": nodeID},
	)
}

// issueSiblingBrowserLoginTicket lets an active spoke sign its user in to
// another active spoke. The federation authenticator admits only a peer whose
// enrollment is active and whose grant carries browser.login, which on a hub
// means an active enrolled spoke. The hub then calls the sibling with its own
// credential, so the sibling's session stays bound to the hub's enrollment.
func (h *Handler) issueSiblingBrowserLoginTicket(
	ctx context.Context, input *siblingBrowserLoginTicketInput,
) (*siblingBrowserLoginTicketOutput, error) {
	principal, peer := federationauth.PrincipalFromContext(ctx)
	fleetConfig := h.configSnapshot().Fleet
	if !peer || !fleetConfig.Enabled || fleetConfig.RoleOrDefault() != config.FleetRoleHub {
		return nil, httpapi.Forbidden(
			"only a fleet hub issues sibling browser login tickets, and only to its spokes",
			map[string]any{"reason": "federationSpokeRequired"},
		)
	}
	nodeID := strings.TrimSpace(input.NodeID)
	if nodeID == principal.NodeID {
		return nil, browserLoginConflict(
			nodeID, "selfHost", "this browser is already signed in to this Forge",
		)
	}
	siblingTimeout := fleetConfig.PeerTimeoutOrDefault()
	if input.MemberTimeout != "" {
		requested, parseErr := time.ParseDuration(input.MemberTimeout)
		if parseErr != nil || requested <= 0 {
			return nil, httpapi.Validation(
				"member_timeout", "member_timeout must be a positive duration",
			)
		}
		siblingTimeout = min(siblingTimeout, requested)
	}
	route, err := h.resolveBrowserLoginTarget(nodeID)
	if err != nil {
		return nil, err
	}
	ticket, err := h.requestBrowserLoginTicket(ctx, route.target, siblingTimeout)
	if err != nil {
		// The spoke adds its own login-failure prefix, so the hub sends only
		// the sibling's cause.
		return nil, httpapi.NewProblem(
			http.StatusBadGateway, httpapi.CodeUpstreamError, err.Error(),
			map[string]any{"hostKey": nodeID, "reason": siblingBrowserLoginFailedReason},
		)
	}
	return &siblingBrowserLoginTicketOutput{Body: siblingBrowserLoginTicketBody{
		Ticket: ticket.Ticket, ExpiresAt: ticket.ExpiresAt.UTC(),
		BaseURL: route.target.member.BaseURL,
	}}, nil
}

// requestSiblingBrowserLoginTicket asks the hub for a sibling spoke's ticket
// and returns it with the sibling's enrolled origin. A hub that cannot issue
// one, including an older hub without the route or a hub that is down,
// leaves the browser to open the sibling's plain address, so those outcomes
// keep the 409 the frontend falls back on. A hub that answers with the
// sibling's own failure still reports it. The spoke asks the hub to wait at
// most one of the spoke's peer timeouts for the sibling and allows two for
// the hub, so the hub reports a stalled sibling before the spoke gives up.
func (h *Handler) requestSiblingBrowserLoginTicket(
	ctx context.Context, route browserLoginRoute,
) (browserLoginTicket, string, error) {
	fleet := h.configSnapshot().Fleet
	siblingTimeout := fleet.PeerTimeoutOrDefault()
	request, err := generated.NewIssueFleetHostBrowserLoginTicketRequest(
		ctx, strings.TrimRight(route.target.member.BaseURL, "/")+"/api/v1",
		&generated.IssueFleetHostBrowserLoginTicketRequestOptions{
			PathParams: &generated.IssueFleetHostBrowserLoginTicketPath{NodeID: route.sibling},
			Query: &generated.IssueFleetHostBrowserLoginTicketQuery{
				MemberTimeout: new(siblingTimeout.String()),
			},
		},
	)
	if err != nil {
		return browserLoginTicket{}, "", err
	}
	var body siblingBrowserLoginTicketBody
	if err := h.fetchFederationJSON(
		ctx, route.target, route.target.clients.rest,
		2*siblingTimeout, request, &body,
	); err != nil {
		if hubReportedSiblingFailure(err) {
			return browserLoginTicket{}, "", err
		}
		return browserLoginTicket{}, "", noDirectBrowserLoginCredential(route.sibling)
	}
	ticket := browserLoginTicket{Ticket: body.Ticket, ExpiresAt: body.ExpiresAt}
	if err := validateBrowserLoginTicket(ticket); err != nil {
		return browserLoginTicket{}, "", err
	}
	baseURL, err := federation.CanonicalOrigin(body.BaseURL)
	if err != nil || baseURL != body.BaseURL {
		return browserLoginTicket{}, "", fmt.Errorf("hub returned an invalid sibling origin")
	}
	return ticket, baseURL, nil
}

// hubReportedSiblingFailure reports a hub reply that the person should see
// as an error: a fully received 502 the hub marks as the sibling's own
// failure, or a complete reply that is not valid JSON. Every other hub
// failure, such as an older hub, a refusal, an outage, a stall, or a dropped
// connection, means the hub cannot help, and the browser opens the sibling's
// plain address instead.
func hubReportedSiblingFailure(err error) bool {
	if refusal, ok := errors.AsType[*federationPeerStatusError](err); ok {
		return refusal.StatusCode == http.StatusBadGateway &&
			refusal.Reason == siblingBrowserLoginFailedReason
	}
	// fetchFederationJSON decodes with encoding/json/v2, so a complete reply
	// that is not valid JSON or has the wrong field types fails with its
	// error types.
	if _, ok := errors.AsType[*jsontext.SyntacticError](err); ok {
		return true
	}
	_, ok := errors.AsType[*json.SemanticError](err)
	return ok
}

// browserLoginDestination validates a same-origin relative reference. The
// fragment is dropped, and credential parameters are removed so a copied
// location can neither leak this daemon's token nor shadow the new ticket.
func browserLoginDestination(raw string) (*url.URL, error) {
	if raw == "" {
		raw = "/"
	}
	for _, char := range raw {
		if char < 0x20 || char == 0x7f {
			return nil, httpapi.Validation("path", "path must not contain control characters")
		}
	}
	if !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") ||
		strings.HasPrefix(raw, `/\`) {
		return nil, httpapi.Validation(
			"path", "path must be a same-origin reference starting with a single /",
		)
	}
	destination, err := url.Parse(raw)
	if err != nil || destination.Scheme != "" || destination.Host != "" ||
		destination.User != nil || destination.Opaque != "" {
		return nil, httpapi.Validation(
			"path", "path must be a same-origin reference starting with a single /",
		)
	}
	destination.Fragment = ""
	destination.RawFragment = ""
	values := destination.Query()
	if values.Has(browserLoginTicketParam) || values.Has(browserAuthTokenParam) {
		values.Del(browserLoginTicketParam)
		values.Del(browserAuthTokenParam)
		destination.RawQuery = values.Encode()
	}
	return destination, nil
}

// resolveBrowserLoginTarget returns the fleet peer this daemon calls with
// its own outbound federation bearer. A hub reaches its active spokes; a
// spoke reaches its hub directly and sibling spokes through that hub.
func (h *Handler) resolveBrowserLoginTarget(nodeID string) (browserLoginRoute, error) {
	switch {
	case nodeID == "":
		return browserLoginRoute{}, fleetHostNotFoundProblem(nodeID)
	case nodeID == fleetSelfHostAlias || nodeID == h.fleetSelfKey(""):
		return browserLoginRoute{}, browserLoginConflict(
			nodeID, "selfHost", "this browser is already signed in to this Forge",
		)
	case strings.HasPrefix(nodeID, "devbox:"):
		return browserLoginRoute{}, browserLoginConflict(
			nodeID, "devboxHost", "devboxes do not serve a browser UI",
		)
	}
	fleetConfig := h.configSnapshot().Fleet
	if !fleetConfig.Enabled {
		return browserLoginRoute{}, fleetHostNotFoundProblem(nodeID)
	}
	if fleetConfig.RoleOrDefault() == config.FleetRoleHub {
		for _, member := range fleetConfig.Members {
			if member.NodeID != nodeID {
				continue
			}
			target, ok := h.resolveEnrolledSpoke(member)
			if !ok {
				return browserLoginRoute{}, noDirectBrowserLoginCredential(nodeID)
			}
			return browserLoginRoute{target: target}, nil
		}
		return browserLoginRoute{}, fleetHostNotFoundProblem(nodeID)
	}
	// A spoke learns about sibling spokes only through the hub aggregate, so
	// any other valid node ID is a sibling the hub signs into on its behalf.
	if (fleetConfig.Hub == nil || fleetConfig.Hub.NodeID != nodeID) &&
		!federation.ValidNodeID(nodeID) {
		return browserLoginRoute{}, fleetHostNotFoundProblem(nodeID)
	}
	hub, ok := h.resolveSpokeHub()
	if !ok {
		return browserLoginRoute{}, noDirectBrowserLoginCredential(nodeID)
	}
	if hub.member.NodeID == nodeID {
		return browserLoginRoute{target: hub}, nil
	}
	return browserLoginRoute{target: hub, sibling: nodeID}, nil
}

func noDirectBrowserLoginCredential(nodeID string) error {
	return browserLoginConflict(
		nodeID, "noDirectFederationCredential",
		"this Forge has no active federation credential for that fleet host",
	)
}

func browserLoginConflict(nodeID, reason, detail string) error {
	return httpapi.Conflict(httpapi.CodeConflict, detail, map[string]any{
		"reason": reason, "hostKey": nodeID,
	})
}

func (h *Handler) requestBrowserLoginTicket(
	ctx context.Context, target fleetHostTarget, timeout time.Duration,
) (browserLoginTicket, error) {
	request, err := generated.NewIssueFederationBrowserLoginTicketRequest(
		ctx, strings.TrimRight(target.member.BaseURL, "/")+"/api/v1",
	)
	if err != nil {
		return browserLoginTicket{}, err
	}
	var ticket browserLoginTicket
	if err := h.fetchFederationJSON(
		ctx, target, target.clients.rest, timeout, request, &ticket,
	); err != nil {
		return browserLoginTicket{}, err
	}
	if err := validateBrowserLoginTicket(ticket); err != nil {
		return browserLoginTicket{}, err
	}
	return ticket, nil
}

func validateBrowserLoginTicket(ticket browserLoginTicket) error {
	if !validBrowserLoginTicket(ticket.Ticket) {
		return errors.New("peer returned an invalid login ticket")
	}
	if ticket.ExpiresAt.IsZero() {
		return errors.New("peer returned a login ticket without an expiry")
	}
	return nil
}

func validBrowserLoginTicket(ticket string) bool {
	if len(ticket) < 43 || len(ticket) > maxBrowserLoginTicket {
		return false
	}
	_, err := base64.RawURLEncoding.DecodeString(ticket)
	return err == nil
}
