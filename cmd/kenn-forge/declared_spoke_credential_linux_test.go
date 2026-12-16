package main

import (
	"net/http"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/procutil"
)

const credentialUnitEnv = "KENN_FORGE_TEST_CREDENTIAL_UNIT"

// Only systemd can pass credentials, so this test runs itself in a user service.
// A hub or spoke that loses its credential name cannot read its secret again,
// and a spoke that loses it while recording its hub is no longer declared.
func TestDeclaredSpokeJoinsHubWithSystemdCredentials(t *testing.T) {
	if os.Getenv(credentialUnitEnv) == "" {
		runInCredentialUnit(t, map[string]string{
			"hub-copy": declaredSecret, "spoke-copy": declaredSecret,
		})
		return
	}
	assert := assert.New(t)
	require := require.New(t)
	spokeListener, spokeHandler := startTLSListener(t)
	hub := startDeclaredHub(t, []config.FleetDeclaredSpoke{{
		Name: declaredSpokeName, BaseURL: spokeListener.URL, EnrollmentSecretCredential: "hub-copy",
	}}, nil, nil)
	spoke := newDeclaredSpokeNode(t, hub, declaredSpokeID, spokeListener.URL, spokeHandler, "/replaced")
	spoke.cfg.Fleet.Hub.EnrollmentSecretFile = ""
	spoke.cfg.Fleet.Hub.EnrollmentSecretCredential = "spoke-copy"
	require.NoError(spoke.cfg.Save(spoke.configPath))

	startup, err := spoke.boot(t, hub)
	require.NoError(err)
	require.Equal(federationStartupActive, startup.State, startup.Reason)
	assert.Equal(http.StatusOK, identityStatus(
		t, hub.client, hub.url, declaredSpokeID, outboundToken(t, spoke.credentials, declaredHubID),
	))
	persisted, err := config.Load(spoke.configPath)
	require.NoError(err)
	assert.Equal(&config.FleetHub{
		NodeID: declaredHubID, BaseURL: hub.url, EnrollmentSecretCredential: "spoke-copy",
	}, persisted.Fleet.Hub)
	hubConfig, err := config.Load(hub.configPath)
	require.NoError(err)
	require.Len(hubConfig.Fleet.Members, 1, "the hub records the spoke it admitted")
	assert.Equal("hub-copy", hubConfig.Fleet.DeclaredSpokes[0].EnrollmentSecretCredential)
}

// runInCredentialUnit runs the calling test again in a user service that hides
// root, as sandboxing options do, and holds the credentials.
func runInCredentialUnit(t *testing.T, credentials map[string]string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("needs a regular user's systemd manager")
	}
	if err := procutil.CommandContext(t.Context(), "systemctl", "--user", "show-environment").Run(); err != nil {
		t.Skipf("no systemd user manager: %v", err)
	}
	binary, err := os.Executable()
	require.NoError(t, err)
	args := []string{
		"--user", "--quiet", "--collect", "--wait", "--pipe",
		"--property=PrivateUsers=yes", "--setenv=" + credentialUnitEnv + "=1",
		// A join runs no commands. Without Go on the PATH, TestMain does not
		// start it either; a developer's go wrapper could wait for this test.
		"--setenv=PATH=" + t.TempDir(),
	}
	for name, value := range credentials {
		args = append(args, "--property=SetCredential="+name+":"+value)
	}
	args = append(args, "--", binary, "-test.run=^"+t.Name()+"$", "-test.v")
	out, err := procutil.CommandContext(t.Context(), "systemd-run", args...).CombinedOutput()
	require.NoError(t, err, string(out))
	assert.Contains(t, string(out), "--- PASS: "+t.Name())
}
