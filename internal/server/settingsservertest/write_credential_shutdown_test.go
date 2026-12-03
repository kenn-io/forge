package settingsservertest

import (
	"context"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/server"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/reposeed"
	serverfake "go.kenn.io/forge/internal/testutil/serverfake"
)

// stalledWriteCredentialProbeClient stands in for a credential helper, such
// as the gh CLI, that never answers.
type stalledWriteCredentialProbeClient struct {
	*serverfake.MockGH
	started chan struct{}
	once    sync.Once
	ended   chan error
}

func (c *stalledWriteCredentialProbeClient) ProbeWriteCredential(ctx context.Context) error {
	c.once.Do(func() { close(c.started) })
	<-ctx.Done()
	select {
	case c.ended <- ctx.Err():
	default:
	}
	return ctx.Err()
}

func TestServerShutdownEndsSharedWriteCredentialProbe(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	database := dbtest.Open(t)
	client := &stalledWriteCredentialProbeClient{
		MockGH: &serverfake.MockGH{}, started: make(chan struct{}), ended: make(chan error, 1),
	}
	syncer := ghclient.NewSyncer(
		map[string]ghclient.Client{"github.com": client}, database, nil,
		[]ghclient.RepoRef{{Owner: "acme", Name: "widget", PlatformHost: "github.com"}},
		time.Minute, nil, nil,
	)
	t.Cleanup(syncer.Stop)
	router, err := ghclient.NewHostRouter("github.com", &ghclient.Route{
		Key: ghclient.RouteKey{Host: "github.com", Owner: "acme"}, Client: client,
		ReadIdentity:  ghclient.IdentityKey{Host: "github.com", Principal: "installation:11"},
		WriteIdentity: ghclient.IdentityKey{Host: "github.com", Principal: "user:22"},
	})
	require.NoError(err)
	syncer.SetGitHubRouters(map[string]*ghclient.HostRouter{"github.com": router})
	srv := server.New(database, syncer, nil, "/", nil, server.ServerOptions{})
	repoID, err := reposeed.Seed(t.Context(), database, serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)
	repo, err := database.GetRepoByID(t.Context(), repoID)
	require.NoError(err)
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(err)
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()
	req, err := http.NewRequestWithContext(
		t.Context(), http.MethodGet, "http://"+ln.Addr().String()+"/api/v1/repo/github/acme/widget", nil,
	)
	require.NoError(err)
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	go func() {
		if resp, err := (&http.Client{Transport: transport}).Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}()
	<-client.started

	shutdownCtx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	require.NoError(srv.Shutdown(shutdownCtx))
	require.ErrorIs(<-serveErr, http.ErrServerClosed)
	// A probe bounded only by its own timeout would end with
	// DeadlineExceeded after shutdown had already given up.
	require.ErrorIs(<-client.ended, context.Canceled)
	// The cut-short probe never judged the credential.
	gate := srv.WriteCredentialGateForRepo(*repo)
	require.Contains(gate.Reason, "restarting")
	require.NotContains(gate.Reason, "gh CLI")
}
