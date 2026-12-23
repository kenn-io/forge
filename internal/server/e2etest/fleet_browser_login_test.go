package e2etest

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/server/httpapi"
	serverfake "go.kenn.io/forge/internal/testutil/serverfake"
)

type fleetBrowserLogin struct {
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expires_at"`
}

// browserRequest sends one request the way a browser would: no redirect
// following, and only the credentials the caller attaches. It closes the body
// and returns the response metadata alongside the bytes it read.
func (f *federatedForgesFixture) browserRequest(
	t *testing.T, method, target, body string, decorate func(*http.Request),
) (http.Response, []byte) {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	request, err := http.NewRequestWithContext(t.Context(), method, target, reader)
	require.NoError(t, err)
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	if decorate != nil {
		decorate(request)
	}
	client := *f.HTTPClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	response, err := client.Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	payload, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	return http.Response{StatusCode: response.StatusCode, Header: response.Header}, payload
}

func (f *federatedForgesFixture) requestBrowserLogin(
	t *testing.T, source *federatedDaemonFixture, nodeID, body string,
	credential func(*http.Request),
) (http.Response, []byte) {
	t.Helper()
	return f.browserRequest(t, http.MethodPost,
		source.HTTP.URL+"/api/v1/fleet/hosts/"+url.PathEscape(nodeID)+"/browser-login",
		body, credential)
}

func localBearer(daemon *federatedDaemonFixture) func(*http.Request) {
	return func(r *http.Request) {
		r.Header.Set("Authorization", "Bearer "+daemon.LocalToken)
	}
}

func withCookie(cookie *http.Cookie) func(*http.Request) {
	return func(r *http.Request) { r.AddCookie(cookie) }
}

// followBrowserLogin opens a login link and returns the redirect target and
// the session cookie the destination set.
func (f *federatedForgesFixture) followBrowserLogin(
	t *testing.T, link string,
) (string, *http.Cookie) {
	t.Helper()
	response, body := f.browserRequest(t, http.MethodGet, link, "", nil)
	require.Equal(t, http.StatusSeeOther, response.StatusCode, string(body))
	for _, cookie := range response.Cookies() {
		if cookie.Name == "forge_session" {
			return response.Header.Get("Location"), cookie
		}
	}
	require.Fail(t, "login link did not set a session cookie")
	return "", nil
}

func decodeBrowserLogin(t *testing.T, response http.Response, body []byte) fleetBrowserLogin {
	t.Helper()
	require.Equal(t, http.StatusOK, response.StatusCode, string(body))
	var login fleetBrowserLogin
	require.NoError(t, json.Unmarshal(body, &login))
	return login
}

// TestFleetBrowserLoginE2E proves the machine switcher's cross-node sign-in:
// a hub mints a link on its spoke with its own federation credential, the
// link establishes a spoke session, and that session can hop back to the hub.
func TestFleetBrowserLoginE2E(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	fixture := newFederatedForgesFixture(t)
	hub, nodeA := fixture.Hub, fixture.NodeA

	response, body := fixture.requestBrowserLogin(t, hub, nodeA.NodeID,
		`{"path":"/pulls/github/acme/widget/1?tab=files&auth_token=leak#review"}`,
		localBearer(hub))
	login := decodeBrowserLogin(t, response, body)
	link, err := url.Parse(login.URL)
	require.NoError(err)
	assert.Equal(nodeA.HTTP.URL, link.Scheme+"://"+link.Host)
	assert.Equal("/pulls/github/acme/widget/1", link.Path)
	assert.Empty(link.Fragment)
	assert.Equal("files", link.Query().Get("tab"))
	assert.False(link.Query().Has("auth_token"), "the source token must not leave in a link")
	assert.NotEmpty(link.Query().Get("login_ticket"))
	assert.True(login.ExpiresAt.After(time.Now()))
	assert.False(login.ExpiresAt.After(time.Now().Add(time.Minute)))

	location, spokeSession := fixture.followBrowserLogin(t, login.URL)
	assert.Equal("/pulls/github/acme/widget/1?tab=files", location)
	assert.True(spokeSession.Secure, "a session set over HTTPS is Secure")
	snapshot, _ := fixture.browserRequest(t, http.MethodGet,
		nodeA.HTTP.URL+"/api/v1/snapshot", "", withCookie(spokeSession))
	assert.Equal(http.StatusOK, snapshot.StatusCode, "the link signs the browser into the spoke")
	unauthenticated, _ := fixture.browserRequest(t, http.MethodGet,
		nodeA.HTTP.URL+"/api/v1/snapshot", "", nil)
	assert.Equal(http.StatusUnauthorized, unauthenticated.StatusCode)

	reused, _ := fixture.browserRequest(t, http.MethodGet, login.URL, "", nil)
	assert.Equal(http.StatusForbidden, reused.StatusCode, "a login link works once")

	response, body = fixture.requestBrowserLogin(t, nodeA, hub.NodeID, "",
		withCookie(spokeSession))
	back := decodeBrowserLogin(t, response, body)
	assert.True(strings.HasPrefix(back.URL, hub.HTTP.URL+"/?login_ticket="), back.URL)
	_, hubSession := fixture.followBrowserLogin(t, back.URL)
	hubSnapshot, _ := fixture.browserRequest(t, http.MethodGet,
		hub.HTTP.URL+"/api/v1/snapshot", "", withCookie(hubSession))
	assert.Equal(http.StatusOK, hubSnapshot.StatusCode,
		"a peer-issued session can hop onward to the next Forge")
}

func TestFleetBrowserLoginRejectsUnreachableTargets(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	fixture := newFederatedForgesFixture(t)
	hub, nodeA := fixture.Hub, fixture.NodeA
	for _, test := range []struct {
		name   string
		source *federatedDaemonFixture
		nodeID string
		status int
		code   string
		reason string
	}{
		{name: "self alias", source: hub, nodeID: "self", status: http.StatusConflict, code: string(httpapi.CodeConflict), reason: "selfHost"},
		{name: "own node ID", source: nodeA, nodeID: nodeA.NodeID, status: http.StatusConflict, code: string(httpapi.CodeConflict), reason: "selfHost"},
		{name: "devbox", source: hub, nodeID: "devbox:compute-a", status: http.StatusConflict, code: string(httpapi.CodeConflict), reason: "devboxHost"},
		{name: "unknown member", source: hub, nodeID: "40404040404040404040404040404040", status: http.StatusNotFound, code: string(httpapi.CodeNotFound)},
		{name: "malformed host", source: nodeA, nodeID: "not-a-node", status: http.StatusNotFound, code: string(httpapi.CodeNotFound)},
	} {
		t.Run(test.name, func(t *testing.T) {
			response, body := fixture.requestBrowserLogin(
				t, test.source, test.nodeID, `{"path":"/"}`, localBearer(test.source),
			)
			require.Equal(t, test.status, response.StatusCode, string(body))
			problem := decodeFleetProblem(t, string(body))
			assert.Equal(t, test.code, problem.Code)
			if test.reason != "" {
				assert.Equal(t, test.reason, problem.Details["reason"])
			}
		})
	}
}

func TestFleetBrowserLoginValidatesDestinationPath(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	fixture := newFederatedForgesFixture(t)
	for _, path := range []string{
		"//evil.example/pulls",
		`/\evil.example`,
		"https://evil.example/pulls",
		"pulls",
		"/pulls\nx",
	} {
		t.Run(path, func(t *testing.T) {
			assert := assert.New(t)
			require := require.New(t)
			payload, err := json.Marshal(map[string]string{"path": path})
			require.NoError(err)
			response, body := fixture.requestBrowserLogin(
				t, fixture.Hub, fixture.NodeA.NodeID, string(payload), localBearer(fixture.Hub),
			)
			require.Equal(http.StatusBadRequest, response.StatusCode, string(body))
			problem := decodeFleetProblem(t, string(body))
			assert.Equal(string(httpapi.CodeValidationError), problem.Code)
			assert.Equal("path", problem.Details["field"])
		})
	}
}

func TestFleetBrowserLoginIsNotPeerCallable(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	fixture := newFederatedForgesFixture(t)
	response, body := fixture.requestBrowserLogin(
		t, fixture.Hub, fixture.NodeB.NodeID, `{"path":"/"}`,
		func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+fixture.nodeAToken) },
	)
	require.Equal(t, http.StatusForbidden, response.StatusCode, string(body))
	assert.Equal(t, "federationRouteNotAllowed", decodeFleetProblem(t, string(body)).Details["reason"])
}

func TestFleetBrowserLoginReportsPeerFailure(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	fixture := newFederatedForgesFixture(t)
	fixture.Hub.Switch.offline.Store(true)
	response, body := fixture.requestBrowserLogin(
		t, fixture.NodeA, fixture.Hub.NodeID, `{"path":"/"}`, localBearer(fixture.NodeA),
	)
	require.Equal(t, http.StatusBadGateway, response.StatusCode, string(body))
	problem := decodeFleetProblem(t, string(body))
	assert.Equal(string(httpapi.CodeUpstreamError), problem.Code)
	assert.Equal(fixture.Hub.NodeID, problem.Details["hostKey"])
	assert.Contains(problem.Detail, "the federation hub is unavailable",
		"the peer's own cause reaches the operator")
}

// TestFleetBrowserLoginSpokeToSiblingE2E proves a spoke signs its browser in
// to a sibling spoke it holds no credential for: the hub obtains the
// sibling's ticket, and the link opens on the sibling's own origin.
func TestFleetBrowserLoginSpokeToSiblingE2E(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	fixture := newFederatedForgesFixture(t)
	nodeA, nodeB := fixture.NodeA, fixture.NodeB

	response, body := fixture.requestBrowserLogin(t, nodeA, nodeB.NodeID,
		`{"path":"/pulls?state=open&login_ticket=stale"}`, localBearer(nodeA))
	login := decodeBrowserLogin(t, response, body)
	link, err := url.Parse(login.URL)
	require.NoError(err)
	assert.Equal(nodeB.HTTP.URL, link.Scheme+"://"+link.Host)
	assert.Equal("/pulls", link.Path)
	assert.Equal("open", link.Query().Get("state"))
	assert.NotEqual("stale", link.Query().Get("login_ticket"))
	assert.True(login.ExpiresAt.After(time.Now()))

	location, siblingSession := fixture.followBrowserLogin(t, login.URL)
	assert.Equal("/pulls?state=open", location)
	snapshot, _ := fixture.browserRequest(t, http.MethodGet,
		nodeB.HTTP.URL+"/api/v1/snapshot", "", withCookie(siblingSession))
	assert.Equal(http.StatusOK, snapshot.StatusCode, "the link signs the browser into the sibling")
	onNodeA, _ := fixture.browserRequest(t, http.MethodGet,
		nodeA.HTTP.URL+"/api/v1/snapshot", "", withCookie(siblingSession))
	assert.Equal(http.StatusUnauthorized, onNodeA.StatusCode,
		"the session belongs to the sibling only")
}

// TestFleetBrowserLoginReportsSiblingFailure keeps a sibling outage visible:
// the real hub relay reaches the sibling, the sibling refuses it, and the
// spoke reports that failure once instead of opening the plain link.
func TestFleetBrowserLoginReportsSiblingFailure(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	fixture := newFederatedForgesFixture(t)
	require.NoError(t, fixture.NodeB.Credentials.RevokeInboundNode(fixture.Hub.NodeID))
	response, body := fixture.requestBrowserLogin(t, fixture.NodeA,
		fixture.NodeB.NodeID, `{"path":"/"}`, localBearer(fixture.NodeA))
	require.Equal(t, http.StatusBadGateway, response.StatusCode, string(body))
	problem := decodeFleetProblem(t, string(body))
	assert.Equal(t, string(httpapi.CodeUpstreamError), problem.Code)
	assert.Equal(t, fixture.NodeB.NodeID, problem.Details["hostKey"])
	assert.Equal(t, 1, strings.Count(problem.Detail, "fleet peer browser login failed"),
		"the login failure prefix appears once: %s", problem.Detail)
}

// TestFleetSiblingBrowserLoginRefusesInactiveSibling covers a listed sibling
// the hub can no longer reach: the hub refuses to relay, and the spoke falls
// back to the plain link.
func TestFleetSiblingBrowserLoginRefusesInactiveSibling(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	fixture := newFederatedForgesFixture(t)
	require.NoError(t, fixture.Hub.Credentials.RevokeOutbound(fixture.NodeB.NodeID))

	response, body := fixture.requestSiblingTicket(t, fixture.Hub,
		fixture.NodeB.NodeID, peerBearer(fixture.nodeAToken))
	require.Equal(t, http.StatusConflict, response.StatusCode, string(body))
	assert.Equal(t, "noDirectFederationCredential",
		decodeFleetProblem(t, string(body)).Details["reason"], "the hub refuses")

	response, body = fixture.requestBrowserLogin(t, fixture.NodeA,
		fixture.NodeB.NodeID, `{"path":"/"}`, localBearer(fixture.NodeA))
	require.Equal(t, http.StatusConflict, response.StatusCode, string(body))
	assert.Equal(t, "noDirectFederationCredential",
		decodeFleetProblem(t, string(body)).Details["reason"], "the spoke falls back")
}

// TestFleetBrowserLoginSendsHubItsTimeBudget checks that a spoke tells the
// hub how long it may wait for the sibling, so the hub answers before the
// spoke gives up on the hub.
func TestFleetBrowserLoginSendsHubItsTimeBudget(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	fixture := newFederatedForgesFixture(t)
	var budget atomic.Value
	current := fixture.Hub.Server
	fixture.Hub.Switch.Set(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/federation/browser-login-tickets") {
			budget.Store(r.URL.Query().Get("member_timeout"))
		}
		current.ServeHTTP(w, r)
	}))
	response, body := fixture.requestBrowserLogin(t, fixture.NodeA,
		fixture.NodeB.NodeID, `{"path":"/"}`, localBearer(fixture.NodeA))
	require.Equal(t, http.StatusOK, response.StatusCode, string(body))
	assert.Equal(t, "5s", budget.Load(), "the spoke sends its own peer timeout")
}

func TestFleetSiblingBrowserLoginRejectsInvalidTimeBudget(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	fixture := newFederatedForgesFixture(t)
	response, body := fixture.browserRequest(t, http.MethodPost,
		fixture.Hub.HTTP.URL+"/api/v1/fleet/hosts/"+url.PathEscape(fixture.NodeB.NodeID)+
			"/federation/browser-login-tickets?member_timeout=-1s", "",
		peerBearer(fixture.nodeAToken))
	require.Equal(t, http.StatusBadRequest, response.StatusCode, string(body))
	assert.NotContains(t, string(body), `"ticket"`)
}

// TestFleetBrowserLoginReportsMalformedHubReply shows an error when the hub
// sends a complete reply the spoke cannot use. The hub answered, so opening
// the plain link would hide a hub defect.
func TestFleetBrowserLoginReportsMalformedHubReply(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	for _, test := range []struct {
		name  string
		reply string
	}{
		{name: "invalid JSON", reply: `{"ticket":`},
		{name: "wrong field type", reply: `{"ticket":5,"expires_at":"2030-01-01T00:00:00Z","base_url":"https://spoke.example"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newFederatedForgesFixture(t)
			current := fixture.Hub.Server
			fixture.Hub.Switch.Set(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasSuffix(r.URL.Path, "/federation/browser-login-tickets") {
					current.ServeHTTP(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if _, err := w.Write([]byte(test.reply)); err != nil {
					return
				}
			}))
			response, body := fixture.requestBrowserLogin(t, fixture.NodeA,
				fixture.NodeB.NodeID, `{"path":"/"}`, localBearer(fixture.NodeA))
			require.Equal(t, http.StatusBadGateway, response.StatusCode, string(body))
			assert.Equal(t, string(httpapi.CodeUpstreamError),
				decodeFleetProblem(t, string(body)).Code)
		})
	}
}

func (f *federatedForgesFixture) requestSiblingTicket(
	t *testing.T, target *federatedDaemonFixture, nodeID string, credential func(*http.Request),
) (http.Response, []byte) {
	t.Helper()
	return f.browserRequest(t, http.MethodPost,
		target.HTTP.URL+"/api/v1/fleet/hosts/"+url.PathEscape(nodeID)+
			"/federation/browser-login-tickets", "", credential)
}

func peerBearer(token string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) }
}

func TestFleetSiblingBrowserLoginTicketRefusals(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	fixture := newFederatedForgesFixture(t)
	hub, nodeA, nodeB := fixture.Hub, fixture.NodeA, fixture.NodeB
	hubToNodeB, ok := hub.Credentials.Outbound(nodeB.NodeID)
	require.True(t, ok)
	for _, test := range []struct {
		name       string
		target     *federatedDaemonFixture
		nodeID     string
		credential func(*http.Request)
		status     int
		reason     string
	}{
		{name: "local user", target: hub, nodeID: nodeB.NodeID, credential: localBearer(hub), status: http.StatusForbidden, reason: "federationSpokeRequired"},
		{name: "hub caller on a spoke", target: nodeB, nodeID: nodeA.NodeID, credential: peerBearer(hubToNodeB.Token), status: http.StatusForbidden, reason: "federationSpokeRequired"},
		{name: "caller's own node", target: hub, nodeID: nodeA.NodeID, credential: peerBearer(fixture.nodeAToken), status: http.StatusConflict, reason: "selfHost"},
		{name: "hub's own node", target: hub, nodeID: hub.NodeID, credential: peerBearer(fixture.nodeAToken), status: http.StatusConflict, reason: "selfHost"},
		{name: "devbox", target: hub, nodeID: "devbox:compute-a", credential: peerBearer(fixture.nodeAToken), status: http.StatusConflict, reason: "devboxHost"},
		{name: "non-member", target: hub, nodeID: "40404040404040404040404040404040", credential: peerBearer(fixture.nodeAToken), status: http.StatusNotFound},
	} {
		t.Run(test.name, func(t *testing.T) {
			response, body := fixture.requestSiblingTicket(t, test.target, test.nodeID, test.credential)
			require.Equal(t, test.status, response.StatusCode, string(body))
			problem := decodeFleetProblem(t, string(body))
			assert.NotContains(t, string(body), `"ticket"`)
			if test.reason != "" {
				assert.Equal(t, test.reason, problem.Details["reason"])
			}
		})
	}
}

// answerHubSiblingTickets makes the hub answer every sibling ticket request
// with one problem status, such as an older hub or a failed sibling.
func answerHubSiblingTickets(status int, reason string) func(*federatedForgesFixture) {
	return func(fixture *federatedForgesFixture) {
		current := fixture.Hub.Server
		fixture.Hub.Switch.Set(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasSuffix(r.URL.Path, "/federation/browser-login-tickets") ||
				!strings.HasPrefix(r.URL.Path, "/api/v1/fleet/hosts/") {
				current.ServeHTTP(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(status)
			problem := map[string]any{"status": status, "detail": "not served"}
			if reason != "" {
				problem["details"] = map[string]any{"reason": reason}
			}
			if err := json.NewEncoder(w).Encode(problem); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
			}
		}))
	}
}

// newShortTimeoutForgesFixture gives spoke A a peer timeout short enough to wait
// out a hub that stalls.
func newShortTimeoutForgesFixture(t *testing.T) *federatedForgesFixture {
	t.Helper()
	fixture := newFederatedForgesFixture(t)
	nodeA := fixture.NodeA
	spokeConfig := federatedSpokeConfig(fixture.Hub)
	spokeConfig.Fleet.PeerTimeout = "250ms"
	nodeA.Server = newFederatedDaemonServer(
		t, nodeA, spokeConfig, fixture.HTTPClient, true,
	)
	nodeA.Switch.Set(nodeA.Server)
	return fixture
}

// cutHubSiblingTicketReply makes the hub send the status and the start of a
// body for sibling ticket requests, then either drop the connection at once or
// stall past the spoke's short peer timeout and then drop it, so the reply
// never completes.
func cutHubSiblingTicketReply(status int, drop bool) func(*federatedForgesFixture) {
	return func(fixture *federatedForgesFixture) {
		current := fixture.Hub.Server
		fixture.Hub.Switch.Set(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasSuffix(r.URL.Path, "/federation/browser-login-tickets") {
				current.ServeHTTP(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			if _, err := w.Write([]byte(`{"details":`)); err != nil {
				return
			}
			if err := http.NewResponseController(w).Flush(); err != nil {
				return
			}
			if !drop {
				select {
				case <-r.Context().Done():
				case <-time.After(10 * time.Second):
				}
			}
			// Returning normally would let net/http end the chunked body.
			// The spoke's TLS close sends close_notify, which ends this
			// request's context, before it closes the socket, so the spoke
			// could still read that ending and see a complete reply.
			panic(http.ErrAbortHandler)
		}))
	}
}

// TestFleetBrowserLoginSiblingFallsBackWithoutHubRelay keeps the plain-link
// fallback working when the hub cannot relay a sibling's ticket.
func TestFleetBrowserLoginSiblingFallsBackWithoutHubRelay(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	// The spoke decides from each hub reply alone, so cases that only change
	// what the hub answers share their daemons. A nil fixture gets its own.
	forges, shortTimeoutForges := newFederatedForgesFixture(t), newShortTimeoutForgesFixture(t)
	for _, test := range []struct {
		name    string
		fixture *federatedForgesFixture
		setup   func(*federatedForgesFixture)
	}{
		{name: "hub without the route", fixture: forges, setup: answerHubSiblingTickets(http.StatusNotFound, "")},
		{name: "hub that denies fleet host peer routes", fixture: forges, setup: answerHubSiblingTickets(http.StatusForbidden, "federationRouteNotAllowed")},
		{name: "unavailable hub", fixture: forges, setup: func(fixture *federatedForgesFixture) {
			fixture.Hub.Switch.offline.Store(true)
		}},
		{name: "unreachable hub", fixture: forges, setup: func(fixture *federatedForgesFixture) {
			fixture.Hub.Switch.Set(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				panic(http.ErrAbortHandler)
			}))
		}},
		{name: "proxy 502 in front of a stopped hub", fixture: forges, setup: answerHubSiblingTickets(http.StatusBadGateway, "")},
		{name: "hub with fleet connections turned off", setup: func(fixture *federatedForgesFixture) {
			hub := fixture.Hub
			hub.Server = newFederatedDaemonServer(t, hub, &config.Config{
				BasePath: "/",
				Tmux:     config.Tmux{Command: []string{"kenn-forge-no-such-tmux"}},
				Fleet:    config.Fleet{Role: config.FleetRoleHub},
			}, fixture.HTTPClient, false)
			hub.Switch.Set(hub.Server)
		}},
		{name: "hub that stalls mid-reply", fixture: shortTimeoutForges, setup: cutHubSiblingTicketReply(http.StatusOK, false)},
		{name: "hub that stalls in a refusal body", fixture: shortTimeoutForges, setup: cutHubSiblingTicketReply(http.StatusForbidden, false)},
		{name: "hub that drops the connection mid-reply", fixture: shortTimeoutForges, setup: cutHubSiblingTicketReply(http.StatusOK, true)},
		{name: "inactive hub federation", setup: func(fixture *federatedForgesFixture) {
			nodeA := fixture.NodeA
			nodeA.Server = newFederatedDaemonServer(
				t, nodeA, federatedSpokeConfig(fixture.Hub), fixture.HTTPClient, false,
			)
			nodeA.Switch.Set(nodeA.Server)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := test.fixture
			if fixture == nil {
				fixture = newFederatedForgesFixture(t)
			}
			fixture.Hub.Switch.offline.Store(false)
			fixture.Hub.Switch.Set(fixture.Hub.Server)
			test.setup(fixture)
			asked := fixture.Hub.Switch.siblingTicketRequests.Load()
			response, body := fixture.requestBrowserLogin(t, fixture.NodeA,
				fixture.NodeB.NodeID, `{"path":"/"}`, localBearer(fixture.NodeA))
			require.Equal(t, http.StatusConflict, response.StatusCode, string(body))
			assert.Equal(t, "noDirectFederationCredential",
				decodeFleetProblem(t, string(body)).Details["reason"])
			if test.fixture != nil {
				assert.Equal(t, asked+1, fixture.Hub.Switch.siblingTicketRequests.Load(),
					"the spoke must fall back because of the hub's reply")
			}
		})
	}
}
