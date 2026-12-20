package db_test

import (
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/platform"
)

func TestExternalRegistrationReplay(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "catalog.db")
	database, err := db.Open(path)
	require.NoError(t, err)
	repo := platform.RepositoryIdentity{Provider: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(12)}
	register := func() (db.ExternalAgentRegistration, error) {
		return database.RegisterExternalAgent(ctx, "claude", "native", repo)
	}
	var wg sync.WaitGroup
	var rows [5]db.ExternalAgentRegistration
	var errs [5]error
	for i := range rows {
		wg.Go(func() { rows[i], errs[i] = register() })
	}
	wg.Wait()
	first := rows[0]
	for i, row := range rows {
		require.NoError(t, errs[i])
		require.Equal(t, first, row)
	}
	require.NotEmpty(t, first.ID)
	require.False(t, first.RegisteredAt.IsZero())
	require.NoError(t, database.Close())
	database, err = db.Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, database.Close()) })
	got, err := register()
	require.NoError(t, err)
	require.Equal(t, first, got)
	other := repo
	other.PlatformHost = "second.example"
	_, err = database.RegisterExternalAgent(ctx, "claude", "native", other)
	require.ErrorIs(t, err, db.ErrExternalRegistrationConflict)
	require.NoError(t, database.DeleteExternalAgentRegistration(ctx, first.ID))
	replacement, err := register()
	require.NoError(t, err)
	require.NotEqual(t, first.ID, replacement.ID)
	require.NoError(t, database.DeleteExternalAgentRegistration(ctx, first.ID))
	remaining, err := database.ListExternalAgentRegistrations(ctx)
	require.NoError(t, err)
	require.Equal(t, []db.ExternalAgentRegistration{replacement}, remaining)
	hook, err := database.GetExternalAgentSession(ctx, "claude", "native")
	require.NoError(t, err)
	require.Nil(t, hook)
}
