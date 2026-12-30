package gitclone

import (
	"context"
	"errors"
	"fmt"

	"go.kenn.io/forge/platform"
)

// FetchTangledPullRequestHead fetches a pull request's head commit into the
// repository's clone. Tangled serves no pull refs, but the base repository
// holds every submitted head and serves it by commit ID, so this works after
// the source branch moves or its fork is gone.
func (m *Manager) FetchTangledPullRequestHead(
	ctx context.Context, host, owner, name string, number int, headSHA string,
) error {
	if number <= 0 || !IsFullHexSHA(headSHA) {
		return errors.New("pull request number and full head commit ID are required")
	}
	kind := string(platform.KindTangled)
	dir, err := m.clonePathForContext(ctx, kind, host, owner, name)
	if err != nil {
		return err
	}
	ref := platform.MergeRequestHeadRef(platform.KindTangled, number)
	_, err = retryTransient(ctx, "git fetch pull request head", func() ([]byte, error) {
		return m.runGitForCloneStore(
			ctx, kind, host, owner, name, dir,
			"fetch", "--no-tags", "--recurse-submodules=no",
			"origin", "+"+headSHA+":"+ref,
		)
	})
	if err != nil {
		return fmt.Errorf("fetch pull request head %d: %w", number, err)
	}
	m.maybeRunMaintenance(ctx, dir)
	return nil
}
