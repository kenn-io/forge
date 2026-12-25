package worktreediff

import (
	"context"
	"fmt"
	"strings"

	"go.kenn.io/forge/internal/gitclone"
	"go.kenn.io/forge/internal/workspace/worktreegit"
)

const emptyTreeSHA = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

// CommitsAgainstMergeTarget returns first-parent commits on the
// checked-out workspace branch that are not reachable from the merge target.
func CommitsAgainstMergeTarget(
	ctx context.Context,
	dir string,
	targetBranch string,
) ([]gitclone.Commit, bool, error) {
	baseRef, ok, err := worktreeMergeTargetBaseRef(ctx, dir, targetBranch)
	if err != nil || !ok {
		return nil, ok, err
	}
	commits, err := worktreeCommits(ctx, dir, baseRef, "HEAD")
	return commits, true, err
}

func worktreeCommits(
	ctx context.Context,
	dir string,
	baseRef string,
	headRef string,
) ([]gitclone.Commit, error) {
	out, err := worktreegit.Output(ctx, dir,
		"log",
		"--first-parent",
		// The worktree's own configuration can name another output encoding.
		"--encoding=UTF-8",
		"--format="+gitclone.CommitLogFormat,
		baseRef+".."+headRef,
	)
	if err != nil {
		return nil, fmt.Errorf("list commits: %w", err)
	}
	return gitclone.ParseCommitLog(out)
}

func ParentOf(
	ctx context.Context,
	dir string,
	sha string,
) (string, error) {
	out, err := worktreegit.Output(ctx, dir,
		"rev-list", "--parents", "-n", "1", sha,
	)
	if err != nil {
		return "", fmt.Errorf("parent of %s: %w", sha, err)
	}
	fields := strings.Fields(strings.TrimSpace(string(out)))
	if len(fields) == 0 {
		return "", fmt.Errorf("parent of %s: empty rev-list output", sha)
	}
	if len(fields) == 1 {
		return emptyTreeSHA, nil
	}
	return fields[1], nil
}
