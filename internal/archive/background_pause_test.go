package archive

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/platform"
)

type pausedTestAdmission struct{}

func (pausedTestAdmission) Admit(context.Context, platform.RepoRef, db.ArchiveItemType, int) (AdmissionResult, error) {
	return AdmissionResult{}, platform.ErrBackgroundPaused
}

func TestBackgroundPauseAdmissionIsIdle(t *testing.T) {
	d := dbtest.Open(t)
	ref := archiveServiceRef(platform.KindGitLab, "gitlab.test", "one")
	id := archiveServiceSeedRepo(t, d, ref)
	provider := newArchiveServiceProvider(ref.Platform, ref.Host)
	registry, err := platform.NewRegistry(provider)
	require.NoError(t, err)
	service := newArchiveTestService(t, d, registry, []platform.RepoRef{ref}, pausedTestAdmission{}, archiveTestTime())
	requireEnsureConfigured(t, service, []platform.RepoRef{ref})
	_, err = service.Start(t.Context(), []platform.RepoRef{ref})
	require.NoError(t, err)
	worked, err := service.RunPass(t.Context())
	require.NoError(t, err)
	require.False(t, worked)
	states, err := d.ListArchiveRepoStates(t.Context(), []int64{id})
	require.NoError(t, err)
	require.Len(t, states, 1)
	for _, state := range states {
		require.Nil(t, state.NextRetryAt)
		require.Nil(t, state.LastErrorCode)
	}
}
