package server

import (
	"context"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/reposeed"
	serverfake "go.kenn.io/forge/internal/testutil/serverfake"
	"go.kenn.io/forge/internal/tokenauth"
)

// The GitHub App host without a router probes its write credential through
// the token source; a gh CLI that never answers must not hold shutdown.
func TestServerShutdownEndsUnroutedWriteCredentialProbe(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	started := make(chan struct{})
	markStarted := sync.OnceFunc(func() { close(started) })
	ended := make(chan error, 1)
	database := dbtest.Open(t)
	syncer := ghclient.NewSyncer(
		map[string]ghclient.Client{"github.com": &serverfake.MockGH{}},
		database, nil,
		[]ghclient.RepoRef{{Owner: "acme", Name: "widget", PlatformHost: "github.com"}},
		time.Minute, nil, nil,
	)
	t.Cleanup(syncer.Stop)
	set := tokenauth.NewSourceSet(tokenauth.Options{
		GitHubApp: func(context.Context, tokenauth.Candidate) (string, time.Time, error) {
			return "ghs_probe", time.Now().Add(time.Hour), nil
		},
		GitHubCLI: func(ctx context.Context, _ string) (string, error) {
			markStarted()
			<-ctx.Done()
			select {
			case ended <- ctx.Err():
			default:
			}
			return "", ctx.Err()
		},
	})
	set.Upsert(splitTestDescriptor(tokenauth.Candidate{Kind: tokenauth.SourceKindGitHubCLI, Host: "github.com"}))
	srv := New(database, syncer, nil, "/", nil, ServerOptions{TokenSources: set})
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
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		require.FailNow("the repository read never probed the write credential")
	}

	shutdownCtx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	require.NoError(srv.Shutdown(shutdownCtx))
	require.ErrorIs(<-serveErr, http.ErrServerClosed)
	// A probe bounded only by its own timeout would end with
	// DeadlineExceeded after shutdown had already given up.
	require.ErrorIs(<-ended, context.Canceled)
	// The cut-short probe never judged the credential.
	gate := srv.WriteCredentialGateForRepo(*repo)
	require.Contains(gate.Reason, "restarting")
	require.NotContains(gate.Reason, "gh CLI")
}
