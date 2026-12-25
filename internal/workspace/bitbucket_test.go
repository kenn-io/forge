package workspace

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProvidersWithoutPullRefsFetchSourceBranch(t *testing.T) {
	t.Parallel()
	for provider, ref := range map[string]string{
		"bitbucket": "refs/pull-requests/7/from", "tangled": "refs/tangled/pulls/7/head",
	} {
		t.Run(provider, func(t *testing.T) {
			t.Parallel()
			testFetchesSourceBranch(t, provider, ref)
		})
	}
}

func testFetchesSourceBranch(t *testing.T, provider, ref string) {
	t.Helper()
	for _, kind := range []string{"same_repo", "fork"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			var baseArgs, forkArgs []string
			runBase := func(_ context.Context, _ string, args ...string) error { baseArgs = args; return nil }
			runFork := func(_ context.Context, _ string, args ...string) error { forkArgs = args; return nil }
			ws := &Workspace{Platform: provider, ItemNumber: 7}
			spec := &WorkspaceLaunchSpec{Pull: &WorkspaceLaunchPull{HeadRepoKind: kind, HeadBranch: "feature/seven", HeadRepoCloneURL: "https://forge.example/contributor/widgets.git"}}
			require.NoError(t, fetchWorkspaceMergeRequestHeadRefWithGit(t.Context(), runBase, runFork, "/unused", "origin", ws, spec))
			target := "+refs/heads/feature/seven:" + ref
			if kind == "same_repo" {
				assert.Equal(t, gitArgsWithoutHooks("fetch", "--no-tags", "--recurse-submodules=no", "origin", target), baseArgs)
				assert.Empty(t, forkArgs)
			} else {
				assert.Equal(t, gitArgsWithoutHooks("fetch", "--no-tags", "--recurse-submodules=no", spec.Pull.HeadRepoCloneURL, target), forkArgs)
				assert.Empty(t, baseArgs)
			}
		})
	}
}
