package authapi

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/platform"
)

type viewerResolverFunc func(context.Context, platform.RepoRef) (string, error)

func (f viewerResolverFunc) AuthenticatedUser(ctx context.Context, ref platform.RepoRef) (string, error) {
	return f(ctx, ref)
}

func TestInvalidatedViewerLookupCannotReplaceNewLogin(t *testing.T) {
	const key = "gitlab\x00gitlab.example.com\x00provider-host"
	cache := make(map[string]ViewerLoginCacheEntry)
	old := &ViewerLoginCall{done: make(chan struct{})}
	inFlight := map[string]*ViewerLoginCall{key: old}
	var mu sync.Mutex
	h := &Handlers{ViewerLoginMu: &mu, ViewerLoginCache: &cache, ViewerLoginInFlight: &inFlight}
	gate, started := make(chan struct{}), make(chan struct{})
	oldResolver := viewerResolverFunc(func(context.Context, platform.RepoRef) (string, error) {
		close(started)
		<-gate
		return "alice", nil
	})
	repo := db.Repo{Platform: "gitlab", PlatformHost: "gitlab.example.com"}
	go h.resolveAuthenticatedViewerLogin(t.Context(), key, repo, oldResolver, old)
	<-started
	h.InvalidateAuthenticatedViewerLogins(platform.KindGitLab, "gitlab.example.com")
	require.NotContains(t, inFlight, key)
	newCall := &ViewerLoginCall{done: make(chan struct{})}
	mu.Lock()
	inFlight[key] = newCall
	mu.Unlock()
	h.resolveAuthenticatedViewerLogin(t.Context(), key, repo, viewerResolverFunc(func(context.Context, platform.RepoRef) (string, error) { return "bob", nil }), newCall)
	close(gate)
	<-old.done
	require.Equal(t, "bob", cache[key].login)
	require.Empty(t, inFlight)
}
