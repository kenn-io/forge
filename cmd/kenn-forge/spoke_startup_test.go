package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/federation"
	"go.kenn.io/forge/internal/federationauth"
	"go.kenn.io/forge/internal/providerplane"
	"go.kenn.io/forge/internal/server"
	"go.kenn.io/forge/internal/server/authapi"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/serverfake"
)

const (
	startupNodeID       = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	startupHubID        = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	startupEnrollmentID = "cccccccccccccccccccccccccccccccc"
	startupSeal         = "startup-seal"
	startupDigest       = "startup-digest"
)

func TestFederationSpokeStartupRequiresLocalSealWithoutHubTraffic(t *testing.T) {
	var requests atomic.Int32
	hub := httptest.NewTLSServer(http.HandlerFunc(func(
		w http.ResponseWriter, _ *http.Request,
	) {
		requests.Add(1)
		http.Error(w, "unexpected", http.StatusInternalServerError)
	}))
	t.Cleanup(hub.Close)
	database := dbtest.Open(t)
	enrollments, credentials, cfg := spokeStartupFixture(
		t, database, hub.URL, false,
	)

	status := activateFederationSpokeAtStartup(
		t.Context(), database, cfg, startupNodeID,
		enrollments, credentials, hub.Client(),
	)
	assert.Equal(t, federationStartupActionRequired, status.State)
	assert.Contains(t, status.Reason, "seal")
	assert.Zero(t, requests.Load())
}

func TestFederationSpokeStartupRejectsChangedOriginWithoutHubTraffic(t *testing.T) {
	var requests atomic.Int32
	hub := httptest.NewTLSServer(http.HandlerFunc(func(
		w http.ResponseWriter, _ *http.Request,
	) {
		requests.Add(1)
		http.Error(w, "unexpected", http.StatusInternalServerError)
	}))
	t.Cleanup(hub.Close)
	database := dbtest.Open(t)
	enrollments, credentials, cfg := spokeStartupFixture(
		t, database, hub.URL, true,
	)
	cfg.Fleet.BaseURL = "https://renamed-spoke.example"

	status := activateFederationSpokeAtStartup(
		t.Context(), database, cfg, startupNodeID,
		enrollments, credentials, hub.Client(),
	)

	assert.Equal(t, federationStartupActionRequired, status.State)
	assert.Contains(t, status.Reason, "sealed enrollment")
	assert.Zero(t, requests.Load())
}

func TestFederationHubStartupRejectsChangedEnrolledOrigin(t *testing.T) {
	require := require.New(t)
	store, err := federation.Open(
		filepath.Join(t.TempDir(), "enrollments.json"), federation.StoreOptions{},
	)
	require.NoError(err)
	identity := federation.Identity{
		NodeID: startupHubID, Name: "Hub",
		BaseURL: "https://hub.example",
	}
	token, err := store.CreateOneTimeToken(identity, time.Now().Add(time.Minute))
	require.NoError(err)
	_, err = store.Begin(t.Context(), token.Token, federation.JoinRequest{
		EnrollmentID: startupEnrollmentID, NodeID: startupNodeID,
		Name: "Spoke", Platform: "linux", BaseURL: "https://spoke.example",
		ProtocolVersion: federation.ProtocolVersion,
		HubCredential:   "hub-to-spoke",
	})
	require.NoError(err)
	cfg := &config.Config{Fleet: config.Fleet{
		Enabled: true, Role: config.FleetRoleHub,
		BaseURL: "https://new-hub.example",
	}}

	require.Error(validateFederationHubOrigin(cfg, store))
	require.NoError(store.Revoke(t.Context(), startupEnrollmentID))
	require.NoError(validateFederationHubOrigin(cfg, store))
}

func TestFederationSpokeStartupActivatesMatchingSealAndRetriesSafely(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	var activations atomic.Int32
	var membershipWrites atomic.Int32
	var hubActive atomic.Bool
	hub := httptest.NewTLSServer(http.HandlerFunc(func(
		w http.ResponseWriter, r *http.Request,
	) {
		assert.Equal("Bearer spoke-to-hub", r.Header.Get("Authorization"))
		assert.Equal(startupNodeID, r.Header.Get(federationauth.NodeIDHeader))
		assert.Equal(providerplane.ProtocolVersionHeaderValue(),
			r.Header.Get(providerplane.ProtocolVersionHeader))
		switch r.URL.Path {
		case "/api/v1/federation/identity":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"node_id":          startupHubID,
				"protocol_version": federation.ProtocolVersion,
			})
		case "/api/v1/federation/enrollments/" + startupEnrollmentID + "/activate":
			activations.Add(1)
			var body map[string]any
			assert.NoError(json.NewDecoder(r.Body).Decode(&body))
			assert.Equal(startupSeal, body["preparation_seal"])
			assert.InDelta(
				float64(federation.ActivationLeaseVersion),
				body["activation_lease_version"], 0,
			)
			if hubActive.CompareAndSwap(false, true) {
				membershipWrites.Add(1)
				_, _ = w.Write([]byte("{"))
				return
			}
			_ = json.NewEncoder(w).Encode(federation.Enrollment{
				ID: startupEnrollmentID, NodeID: startupNodeID,
				HubID:                  startupHubID,
				ProtocolVersion:        federation.ProtocolVersion,
				ActivationLeaseVersion: federation.ActivationLeaseVersion,
				State:                  federation.EnrollmentActive,
				ActivationValidUntil: time.Now().Add(
					federation.SpokeActivationLeaseDuration,
				),
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(hub.Close)
	database := dbtest.Open(t)
	enrollments, credentials, cfg := spokeStartupFixture(
		t, database, hub.URL, true,
	)

	status := activateFederationSpokeAtStartup(
		t.Context(), database, cfg, startupNodeID,
		enrollments, credentials, hub.Client(),
	)
	require.Equal(federationStartupActive, status.State, status.Reason)
	assert.Equal(int32(2), activations.Load())
	assert.Equal(int32(1), membershipWrites.Load(),
		"a lost activation response must not duplicate membership")
	local, ok := enrollments.Local()
	require.True(ok)
	assert.Equal(federation.EnrollmentActive, local.State)
	assert.False(local.PreparationRequired)
	assert.True(local.ActivationValidUntil.After(time.Now()))
}

func TestFederationSpokeStartupUsesUnexpiredLeaseDuringHubOutage(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	var requests atomic.Int32
	hub := httptest.NewTLSServer(http.HandlerFunc(func(
		w http.ResponseWriter, _ *http.Request,
	) {
		requests.Add(1)
		http.Error(w, "hub unavailable", http.StatusServiceUnavailable)
	}))
	t.Cleanup(hub.Close)
	database := dbtest.Open(t)
	enrollments, credentials, cfg := spokeStartupFixture(
		t, database, hub.URL, true,
	)
	require.NoError(enrollments.MarkLocalActive(
		t.Context(), startupEnrollmentID, time.Now().Add(time.Hour),
	))
	require.NoError(credentials.UpdateInboundScopes(
		startupHubID, federationauth.HubToSpokeScopes(),
	))
	require.NoError(credentials.UpdateOutboundScopes(
		startupHubID, federationauth.SpokeToHubScopes(),
	))

	status := activateFederationSpokeAtStartup(
		t.Context(), database, cfg, startupNodeID,
		enrollments, credentials, hub.Client(),
	)

	assert.Equal(federationStartupActive, status.State, status.Reason)
	assert.Equal(int32(spokeActivationAttempts), requests.Load())
}

func TestFederationSpokeStartupRejectsExpiredLeaseDuringHubOutage(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	var requests atomic.Int32
	hub := httptest.NewTLSServer(http.HandlerFunc(func(
		w http.ResponseWriter, _ *http.Request,
	) {
		requests.Add(1)
		http.Error(w, "hub unavailable", http.StatusServiceUnavailable)
	}))
	t.Cleanup(hub.Close)
	database := dbtest.Open(t)
	enrollments, credentials, cfg := spokeStartupFixture(
		t, database, hub.URL, true,
	)
	require.NoError(enrollments.MarkLocalActive(
		t.Context(), startupEnrollmentID, time.Now().Add(time.Minute),
	))
	local, ok := enrollments.Local()
	require.True(ok)
	local.ActivationValidUntil = time.Now().Add(-time.Minute)
	require.NoError(enrollments.SaveLocal(t.Context(), local))

	status := activateFederationSpokeAtStartup(
		t.Context(), database, cfg, startupNodeID,
		enrollments, credentials, hub.Client(),
	)

	assert.Equal(federationStartupActionRequired, status.State)
	assert.Contains(status.Reason, "HTTP 503")
	assert.Equal(int32(spokeActivationAttempts), requests.Load())
}

func TestFederationSpokeStartupDoesNotUseLeaseAfterHubRejectsEnrollment(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	var requests atomic.Int32
	hub := httptest.NewTLSServer(http.HandlerFunc(func(
		w http.ResponseWriter, _ *http.Request,
	) {
		requests.Add(1)
		http.Error(w, "enrollment revoked", http.StatusForbidden)
	}))
	t.Cleanup(hub.Close)
	database := dbtest.Open(t)
	enrollments, credentials, cfg := spokeStartupFixture(
		t, database, hub.URL, true,
	)
	require.NoError(enrollments.MarkLocalActive(
		t.Context(), startupEnrollmentID, time.Now().Add(time.Hour),
	))

	status := activateFederationSpokeAtStartup(
		t.Context(), database, cfg, startupNodeID,
		enrollments, credentials, hub.Client(),
	)

	assert.Equal(federationStartupActionRequired, status.State)
	assert.Contains(status.Reason, "HTTP 403")
	assert.Equal(int32(1), requests.Load())
	local, ok := enrollments.Local()
	require.True(ok)
	assert.True(local.ActivationValidUntil.IsZero())
	principal, ok := credentials.Authenticate("hub-to-spoke")
	require.True(ok)
	assert.True(principal.Has(federationauth.ScopeEnrollmentActivate))
	assert.False(principal.Has(federationauth.ScopeWorkspaceWrite))
	assert.False(principal.Has(federationauth.ScopeTerminalAttach))
}

func TestFederationSpokeRenewalCannotReactivateRevokedEnrollment(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	activationStarted := make(chan struct{})
	releaseActivation := make(chan struct{})
	hub := httptest.NewTLSServer(http.HandlerFunc(func(
		w http.ResponseWriter, r *http.Request,
	) {
		switch r.URL.Path {
		case "/api/v1/federation/identity":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"node_id": startupHubID, "protocol_version": federation.ProtocolVersion,
			})
		case "/api/v1/federation/enrollments/" + startupEnrollmentID + "/activate":
			close(activationStarted)
			<-releaseActivation
			_ = json.NewEncoder(w).Encode(federation.Enrollment{
				ID: startupEnrollmentID, NodeID: startupNodeID, HubID: startupHubID,
				ProtocolVersion:        federation.ProtocolVersion,
				ActivationLeaseVersion: federation.ActivationLeaseVersion,
				State:                  federation.EnrollmentActive,
				ActivationValidUntil: time.Now().Add(
					federation.SpokeActivationLeaseDuration,
				),
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(hub.Close)
	enrollments, credentials, _ := spokeStartupFixture(
		t, dbtest.Open(t), hub.URL, true,
	)
	require.NoError(enrollments.MarkLocalActive(
		t.Context(), startupEnrollmentID, time.Now().Add(time.Hour),
	))
	renewed := make(chan error, 1)
	go func() {
		renewed <- renewFederationSpokeActivation(
			t.Context(), nil, enrollments, credentials, hub.Client(),
		)
	}()
	<-activationStarted
	local, ok := enrollments.Local()
	require.True(ok)
	local.State = federation.EnrollmentRevoked
	require.NoError(enrollments.SaveLocal(t.Context(), local))
	close(releaseActivation)

	require.ErrorIs(<-renewed, federation.ErrEnrollmentRevoked)
	local, ok = enrollments.Local()
	require.True(ok)
	assert.Equal(federation.EnrollmentRevoked, local.State)
	principal, ok := credentials.Authenticate("hub-to-spoke")
	require.True(ok)
	assert.False(principal.Has(federationauth.ScopeWorkspaceWrite))
	assert.False(principal.Has(federationauth.ScopeTerminalAttach))
}

func TestFederationSpokeActivationSurvivesHubClockSkew(t *testing.T) {
	for _, tc := range []struct {
		name    string
		offset  time.Duration
		startup bool
	}{
		{name: "renewal hub ahead", offset: time.Hour},
		{name: "renewal hub behind", offset: -time.Hour},
		{name: "renewal clocks aligned"},
		{name: "startup hub ahead", offset: time.Hour, startup: true},
		{name: "startup hub behind", offset: -time.Hour, startup: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert := assert.New(t)
			require := require.New(t)
			hub := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/federation/identity":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"node_id": startupHubID, "protocol_version": federation.ProtocolVersion,
					})
				case "/api/v1/federation/enrollments/" + startupEnrollmentID + "/activate":
					_ = json.NewEncoder(w).Encode(federation.Enrollment{
						ID: startupEnrollmentID, NodeID: startupNodeID, HubID: startupHubID,
						ProtocolVersion:        federation.ProtocolVersion,
						ActivationLeaseVersion: federation.ActivationLeaseVersion,
						State:                  federation.EnrollmentActive,
						ActivationValidUntil:   time.Now().Add(federation.SpokeActivationLeaseDuration + tc.offset),
					})
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(hub.Close)
			database := dbtest.Open(t)
			enrollments, credentials, cfg := spokeStartupFixture(t, database, hub.URL, true)
			before := time.Now()
			if tc.startup {
				status := activateFederationSpokeAtStartup(t.Context(), database, cfg, startupNodeID, enrollments, credentials, hub.Client())
				require.Equal(federationStartupActive, status.State, status.Reason)
			} else {
				require.NoError(enrollments.MarkLocalActive(t.Context(), startupEnrollmentID, time.Now().Add(time.Hour)))
				require.NoError(renewFederationSpokeActivation(t.Context(), database, enrollments, credentials, hub.Client()))
			}
			local, ok := enrollments.Local()
			require.True(ok)
			assert.Equal(federation.EnrollmentActive, local.State)
			assert.True(local.ActivationValidUntil.After(time.Now()))
			duration := federation.SpokeActivationLeaseDuration + min(tc.offset, 0)
			assert.False(local.ActivationValidUntil.Before(before.Add(duration)))
			assert.False(local.ActivationValidUntil.After(time.Now().Add(duration)))
			delay := nextSpokeActivationRenewal(enrollments, time.Now())
			assert.Positive(delay)
			assert.LessOrEqual(delay, 6*time.Hour)
			principal, ok := credentials.Authenticate("hub-to-spoke")
			require.True(ok)
			assert.True(principal.Has(federationauth.ScopeWorkspaceWrite))

			srv := server.New(database, nil, nil, "/", cfg, server.ServerOptions{
				DaemonAccess:          authapi.DaemonAccessOptions{Token: "local-secret", RequireAPIAuth: true},
				HostCheck:             authapi.HostCheckOptions{Bind: config.HostKey{Host: "127.0.0.1", Port: "8091"}, AllowLoopbackAnyPort: true},
				FederationCredentials: credentials, FederationEnrollments: enrollments,
				FederationSpokeID: startupNodeID, FederationSpokeActive: true,
			})
			ts := httptest.NewServer(srv)
			t.Cleanup(ts.Close)
			t.Cleanup(func() { serverfake.GracefulShutdown(t, srv) })
			request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, ts.URL+"/api/v1/workspaces", nil)
			require.NoError(err)
			request.Header.Set("Authorization", "Bearer hub-to-spoke")
			request.Header.Set(federationauth.NodeIDHeader, startupHubID)
			response, err := ts.Client().Do(request)
			require.NoError(err)
			defer response.Body.Close()
			assert.Equal(http.StatusOK, response.StatusCode)
		})
	}
}

func TestFederationSpokeRenewalSuspendsAfterHubRejection(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	hub := httptest.NewTLSServer(http.HandlerFunc(func(
		w http.ResponseWriter, r *http.Request,
	) {
		if r.URL.Path == "/api/v1/federation/identity" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"node_id": startupHubID, "protocol_version": federation.ProtocolVersion,
			})
			return
		}
		http.Error(w, "revoked", http.StatusForbidden)
	}))
	t.Cleanup(hub.Close)
	enrollments, credentials, _ := spokeStartupFixture(
		t, dbtest.Open(t), hub.URL, true,
	)
	require.NoError(enrollments.MarkLocalActive(
		t.Context(), startupEnrollmentID, time.Now().Add(time.Hour),
	))
	require.NoError(promoteFederationSpokeCredentialScopes(credentials, startupHubID))

	err := renewFederationSpokeActivation(
		t.Context(), nil, enrollments, credentials, hub.Client(),
	)

	require.ErrorIs(err, errSpokeActivationSuspended)
	local, ok := enrollments.Local()
	require.True(ok)
	assert.True(local.ActivationValidUntil.IsZero())
	principal, ok := credentials.Authenticate("hub-to-spoke")
	require.True(ok)
	assert.False(principal.Has(federationauth.ScopeWorkspaceWrite))
	assert.False(principal.Has(federationauth.ScopeTerminalAttach))
}

func TestFederationSpokeRenewalStopsWhenEnrollmentIsInactive(t *testing.T) {
	err := renewFederationSpokeActivation(t.Context(), nil, nil, nil, nil)

	require.ErrorIs(t, err, errSpokeActivationInactive)
}

func TestFederationSpokeStartupKeepsActiveBindingDormantWhileDisabled(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	var requests atomic.Int32
	hub := httptest.NewTLSServer(http.HandlerFunc(func(
		w http.ResponseWriter, _ *http.Request,
	) {
		requests.Add(1)
		http.Error(w, "unexpected", http.StatusInternalServerError)
	}))
	t.Cleanup(hub.Close)
	database := dbtest.Open(t)
	enrollments, credentials, cfg := spokeStartupFixture(
		t, database, hub.URL, true,
	)
	require.NoError(enrollments.MarkLocalActive(
		t.Context(), startupEnrollmentID, time.Now().Add(time.Hour),
	))
	require.NoError(credentials.UpdateInboundScopes(
		startupHubID, federationauth.HubToSpokeScopes(),
	))
	require.NoError(credentials.UpdateOutboundScopes(
		startupHubID, federationauth.SpokeToHubScopes(),
	))
	cfg.Fleet.Enabled = false

	status := activateFederationSpokeAtStartup(
		t.Context(), database, cfg, startupNodeID,
		enrollments, credentials, hub.Client(),
	)

	assert.Equal(federationStartupActive, status.State, status.Reason)
	assert.Zero(requests.Load(), "disabled federation must stay dormant")
}

func TestDisabledFederationSpokeStartupRepairsInterruptedCredentialPromotion(t *testing.T) {
	tests := []struct {
		name    string
		prepare func(*testing.T, *federationauth.Store)
	}{
		{name: "active enrollment persisted before either credential"},
		{
			name: "inbound credential persisted before outbound credential",
			prepare: func(t *testing.T, credentials *federationauth.Store) {
				t.Helper()
				require.NoError(t, credentials.UpdateInboundScopes(
					startupHubID, federationauth.HubToSpokeScopes(),
				))
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert := assert.New(t)
			require := require.New(t)
			database := dbtest.Open(t)
			enrollments, credentials, cfg := spokeStartupFixture(
				t, database, "https://hub.example", true,
			)
			require.NoError(enrollments.MarkLocalActive(
				t.Context(), startupEnrollmentID, time.Now().Add(time.Hour),
			))
			if test.prepare != nil {
				test.prepare(t, credentials)
			}
			cfg.Fleet.Enabled = false

			status := activateFederationSpokeAtStartup(
				t.Context(), database, cfg, startupNodeID,
				enrollments, credentials, http.DefaultClient,
			)

			require.Equal(federationStartupActive, status.State, status.Reason)
			principal, ok := credentials.Authenticate("hub-to-spoke")
			require.True(ok)
			expectedInbound := make(map[federationauth.Scope]struct{})
			for _, scope := range federationauth.HubToSpokeScopes() {
				expectedInbound[scope] = struct{}{}
			}
			assert.Equal(federationauth.Principal{
				NodeID: startupHubID,
				Scopes: expectedInbound,
			}, principal)
			outbound, ok := credentials.Outbound(startupHubID)
			require.True(ok)
			assert.Equal(federationauth.SpokeToHubScopes(), outbound.Scopes)
		})
	}
}

func TestFederationSpokeStartupSuppressesIncompatibleHub(t *testing.T) {
	hub := httptest.NewTLSServer(http.HandlerFunc(func(
		w http.ResponseWriter, r *http.Request,
	) {
		if r.URL.Path != "/api/v1/federation/identity" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"node_id":          startupHubID,
			"protocol_version": federation.ProtocolVersion + 1,
		})
	}))
	t.Cleanup(hub.Close)
	database := dbtest.Open(t)
	enrollments, credentials, cfg := spokeStartupFixture(
		t, database, hub.URL, true,
	)

	status := activateFederationSpokeAtStartup(
		t.Context(), database, cfg, startupNodeID,
		enrollments, credentials, hub.Client(),
	)
	assert.Equal(t, federationStartupIncompatible, status.State)
}

func TestFederationSpokeStartupRejectsLeaseUnawareHub(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	hub := httptest.NewTLSServer(http.HandlerFunc(func(
		w http.ResponseWriter, r *http.Request,
	) {
		switch r.URL.Path {
		case "/api/v1/federation/identity":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"node_id": startupHubID, "protocol_version": federation.ProtocolVersion,
			})
		case "/api/v1/federation/enrollments/" + startupEnrollmentID + "/activate":
			_ = json.NewEncoder(w).Encode(federation.Enrollment{
				ID: startupEnrollmentID, NodeID: startupNodeID, HubID: startupHubID,
				ProtocolVersion: federation.ProtocolVersion,
				State:           federation.EnrollmentActive,
				ActivationValidUntil: time.Now().Add(
					federation.SpokeActivationLeaseDuration,
				),
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(hub.Close)
	database := dbtest.Open(t)
	enrollments, credentials, cfg := spokeStartupFixture(
		t, database, hub.URL, true,
	)
	require.NoError(enrollments.MarkLocalActive(
		t.Context(), startupEnrollmentID, time.Now().Add(time.Hour),
	))

	status := activateFederationSpokeAtStartup(
		t.Context(), database, cfg, startupNodeID,
		enrollments, credentials, hub.Client(),
	)

	assert.Equal(federationStartupActionRequired, status.State)
	assert.Contains(status.Reason, "response does not match")
	local, ok := enrollments.Local()
	require.True(ok)
	assert.True(local.ActivationValidUntil.IsZero())
}

func TestFederationSpokeStartupLoadsOldProtocolAsIncompatibleWithoutTraffic(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	var requests atomic.Int32
	hub := httptest.NewTLSServer(http.HandlerFunc(func(
		w http.ResponseWriter, _ *http.Request,
	) {
		requests.Add(1)
		http.Error(w, "unexpected", http.StatusInternalServerError)
	}))
	t.Cleanup(hub.Close)
	path := filepath.Join(t.TempDir(), "enrollments.json")
	oldProtocol := federation.ProtocolVersion - 1
	contents, err := json.Marshal(map[string]any{
		"version": 1, "tokens": []any{}, "enrollments": []any{},
		"local": federation.LocalEnrollment{
			EnrollmentID: startupEnrollmentID, NodeID: startupNodeID,
			SpokePlatform: "linux", SpokeBaseURL: "https://spoke.example",
			HubID: startupHubID, HubURL: hub.URL,
			ProtocolVersion: oldProtocol, State: federation.EnrollmentPending,
			ExpiresAt: time.Now().Add(time.Minute), PreparationStarted: true,
			PreparationRequired: true,
			Preparation: &federation.LocalPreparationSeal{
				EnrollmentID: startupEnrollmentID, NodeID: startupNodeID,
				HubID: startupHubID, ProtocolVersion: oldProtocol,
				PreparationDigest: startupDigest, Seal: startupSeal,
			},
		},
	})
	require.NoError(err)
	require.NoError(os.WriteFile(path, contents, 0o600))
	enrollments, err := federation.Open(path, federation.StoreOptions{})
	require.NoError(err)
	cfg := &config.Config{Fleet: config.Fleet{
		Enabled: true, Role: config.FleetRoleSpoke,
		Hub: &config.FleetHub{
			NodeID: startupHubID, BaseURL: hub.URL,
		},
	}}

	status := activateFederationSpokeAtStartup(
		t.Context(), nil, cfg, startupNodeID, enrollments, nil,
		hub.Client(),
	)
	assert.Equal(federationStartupIncompatible, status.State)
	assert.Zero(requests.Load())
}

func spokeStartupFixture(
	t *testing.T,
	database *db.DB,
	hubURL string,
	withSeal bool,
) (*federation.Store, *federationauth.Store, *config.Config) {
	t.Helper()
	dir := t.TempDir()
	enrollments, err := federation.Open(
		filepath.Join(dir, "enrollments.json"), federation.StoreOptions{},
	)
	require.NoError(t, err)
	credentials, err := federationauth.Open(filepath.Join(dir, "credentials.json"))
	require.NoError(t, err)
	require.NoError(t, credentials.StoreOutbound(
		startupHubID, "spoke-to-hub",
		federationauth.PendingSpokeToHubScopes(),
	))
	require.NoError(t, credentials.StoreInbound(
		startupHubID, "hub-to-spoke",
		federationauth.PendingHubToSpokeScopes(),
	))
	require.NoError(t, enrollments.SaveLocal(t.Context(), federation.LocalEnrollment{
		EnrollmentID: startupEnrollmentID, NodeID: startupNodeID,
		SpokePlatform: "linux", SpokeBaseURL: "https://spoke.example",
		HubID: startupHubID, HubURL: hubURL,
		ProtocolVersion: federation.ProtocolVersion,
		State:           federation.EnrollmentPending, ExpiresAt: time.Now().Add(time.Minute),
		PreparationStarted: withSeal, PreparationRequired: true,
	}))
	if withSeal {
		require.NoError(t, enrollments.SaveLocalPreparationSeal(
			t.Context(), federation.LocalPreparationSeal{
				EnrollmentID: startupEnrollmentID, NodeID: startupNodeID,
				HubID:             startupHubID,
				ProtocolVersion:   federation.ProtocolVersion,
				PreparationDigest: startupDigest, Seal: startupSeal,
			},
		))
		_, err = database.BeginSpokePreparation(t.Context(), db.SpokePreparationBinding{
			EnrollmentID:    startupEnrollmentID,
			HubNodeID:       startupHubID,
			LocalNodeID:     startupNodeID,
			ProtocolVersion: federation.ProtocolVersion,
		})
		require.NoError(t, err)
		require.NoError(t, database.StoreLocalSpokePreparationSeal(
			t.Context(), startupDigest, startupSeal,
		))
	}
	return enrollments, credentials, &config.Config{Fleet: config.Fleet{
		Enabled: true, Role: config.FleetRoleSpoke,
		BaseURL: "https://spoke.example",
		Hub: &config.FleetHub{
			NodeID: startupHubID, BaseURL: hubURL,
		},
	}}
}

func TestFederationSpokeRenewalRetriesRecordingRevocationAfterSaveFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	assert := assert.New(t)
	require := require.New(t)
	hub := startRevokingHub(t)
	database := dbtest.Open(t)
	enrollments, credentials, _ := spokeStartupFixture(t, database, hub.URL, true)
	require.NoError(enrollments.MarkLocalActive(
		t.Context(), startupEnrollmentID, time.Now().Add(time.Hour),
	))
	require.NoError(promoteFederationSpokeCredentialScopes(credentials, startupHubID))
	storeDir := filepath.Dir(enrollments.Path())
	require.NoError(os.Chmod(storeDir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(storeDir, 0o700) })

	err := renewFederationSpokeActivation(t.Context(), database, enrollments, credentials, hub.Client())
	require.Error(err)
	require.NotErrorIs(err, errSpokeActivationInactive, "renewal keeps running to record the revocation")

	require.NoError(os.Chmod(storeDir, 0o700))
	err = renewFederationSpokeActivation(t.Context(), database, enrollments, credentials, hub.Client())
	require.ErrorIs(err, errSpokeActivationInactive)
	local, ok := enrollments.Local()
	require.True(ok)
	assert.Equal(federation.EnrollmentRevoked, local.State)
}

// startRevokingHub starts a hub that reports every enrollment revoked.
func startRevokingHub(t *testing.T) *httptest.Server {
	t.Helper()
	hub := httptest.NewTLSServer(http.HandlerFunc(func(
		w http.ResponseWriter, r *http.Request,
	) {
		if r.URL.Path == "/api/v1/federation/identity" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"node_id": startupHubID, "protocol_version": federation.ProtocolVersion,
			})
			return
		}
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"title":"Forbidden","status":403,"detail":"federation enrollment was revoked","details":{"reason":"enrollmentRevoked"}}`))
	}))
	t.Cleanup(hub.Close)
	return hub
}

// revokeWithFailedCleanup has an active spoke learn of its revocation while
// its database is unavailable, so clearing its preparation state fails. It
// returns the spoke's stores with the database reopened.
func revokeWithFailedCleanup(t *testing.T) (*db.DB, *federation.Store, *federationauth.Store, *config.Config, *http.Client) {
	t.Helper()
	require := require.New(t)
	hub := startRevokingHub(t)
	path := filepath.Join(t.TempDir(), "forge.db")
	database := dbtest.OpenAt(t, path)
	enrollments, credentials, cfg := spokeStartupFixture(t, database, hub.URL, true)
	require.NoError(enrollments.MarkLocalActive(
		t.Context(), startupEnrollmentID, time.Now().Add(time.Hour),
	))
	require.NoError(promoteFederationSpokeCredentialScopes(credentials, startupHubID))
	require.NoError(database.Close())

	err := renewFederationSpokeActivation(t.Context(), database, enrollments, credentials, hub.Client())
	require.Error(err)
	require.NotErrorIs(err, errSpokeActivationInactive, "renewal keeps running to finish the cleanup")
	local, ok := enrollments.Local()
	require.True(ok)
	require.Equal(federation.EnrollmentRevoked, local.State)
	return dbtest.OpenPreparedAt(t, path), enrollments, credentials, cfg, hub.Client()
}

func TestFederationSpokeRenewalFinishesRevocationCleanupAfterItFails(t *testing.T) {
	require := require.New(t)
	database, enrollments, credentials, _, client := revokeWithFailedCleanup(t)

	err := renewFederationSpokeActivation(t.Context(), database, enrollments, credentials, client)
	require.ErrorIs(err, errSpokeActivationInactive)
	preparation, err := database.GetSpokePreparation(t.Context())
	require.NoError(err)
	assert.Empty(t, preparation.EnrollmentID, "a later join starts from a clear preparation state")
}

func TestFederationSpokeStartupFinishesRevocationCleanupAfterItFails(t *testing.T) {
	require := require.New(t)
	database, enrollments, credentials, cfg, client := revokeWithFailedCleanup(t)

	_, err := startFederationSpoke(t.Context(), declaredSpokeStartup{
		database: database, cfg: cfg, nodeID: startupNodeID,
		enrollments: enrollments, credentials: credentials, httpClient: client,
	})
	require.NoError(err)
	preparation, err := database.GetSpokePreparation(t.Context())
	require.NoError(err)
	assert.Empty(t, preparation.EnrollmentID, "a later join starts from a clear preparation state")
}
