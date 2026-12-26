package worktreegit

import (
	"context"

	"go.kenn.io/forge/internal/procutil"
	gitcmd "go.kenn.io/kit/git/cmd"
	"go.kenn.io/kwt/worktree"
)

// OpenRepository opens the repository at path for changes to its worktrees.
// Hooks do not run.
func OpenRepository(ctx context.Context, coordinator *worktree.Coordinator, path string) (*worktree.Repository, error) {
	return coordinator.Open(ctx, worktree.RepositoryOptions{
		Path: path, Runner: procutil.GitRunner().WithConfig("core.hooksPath", "/dev/null"), RunGit: RunRepositoryGit,
	})
}

// RunRepositoryGit runs git within the subprocess limit and returns its standard
// output followed by its standard error.
func RunRepositoryGit(ctx context.Context, runner gitcmd.Runner, dir string, args ...string) ([]byte, error) {
	release, err := procutil.TryAcquire(ctx, "worktree lifecycle git")
	if err != nil {
		return nil, err
	}
	defer release()
	stdout, stderr, err := runner.Run(ctx, dir, nil, args...)
	return append(stdout, stderr...), procutil.WrapResourceExhaustion(err, "worktree lifecycle git")
}
