package github

import (
	"context"
	"fmt"

	gh "github.com/google/go-github/v93/github"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/platform"
)

// syncMRDiff computes diff SHAs for a single PR, fetching the bare clone
// when the PR is merged or the clone lacks its head or base commit.
// Returns nil when there is no clone manager (the caller has already opted
// out of diff support); otherwise returns an error wrapping a
// *DiffSyncError that describes the first failure encountered along the
// clone or diff path. Callers can recover the structured categorization via
// errors.As.
func (s *Syncer) syncMRDiff(
	ctx context.Context, repo RepoRef, repoID, mrID, expectedRevision int64, number int,
	ghPR *gh.PullRequest, normalized *db.MergeRequest,
) error {
	ctx = withCloneRepositoryIdentity(ctx, repo)
	if s.clones == nil || s.defersDownload(ctx, repo) {
		return nil
	}
	host := repoHost(repo)
	var cloneErr error
	if ghPR.GetMerged() {
		// The merged path reads the pull ref, which only a fetch refreshes.
		cloneErr = s.ensureCloneUnlessStale(ctx, repo, func() bool {
			head, err := s.clones.RevParse(
				ctx, string(repoPlatform(repo)), host, repo.Owner, repo.Name, fmt.Sprintf("refs/pull/%d/head", number),
			)
			if err != nil || head != normalized.PlatformHeadSHA {
				return true
			}
			sha := ghPR.GetMergeCommitSHA()
			return sha != "" && s.cloneLacksCommit(ctx, repo, sha)
		})
	} else {
		cloneErr = s.ensureCloneHasCommits(
			ctx, repo, normalized.PlatformHeadSHA, normalized.PlatformBaseSHA,
		)
	}
	if cloneErr != nil {
		return &DiffSyncError{
			Code: DiffSyncCodeCloneUnavailable,
			Err:  fmt.Errorf("ensure bare clone for #%d: %w", number, cloneErr),
		}
	}

	if ghPR.GetMerged() {
		// Merged MRs need special merge-base logic via the pull ref.
		// Force recomputation to repair any previously incorrect SHAs.
		return s.computeMergedMRDiffSHAs(
			ctx, repo, repoID, mrID, expectedRevision, number,
			normalized.PlatformHeadSHA, normalized.PlatformBaseSHA,
			ghPR.GetMergeCommitSHA(), true,
		)
	}

	if normalized.PlatformHeadSHA == "" || normalized.PlatformBaseSHA == "" {
		return nil
	}
	mb, err := s.clones.MergeBase(ctx, string(repoPlatform(repo)), host, repo.Owner, repo.Name, normalized.PlatformBaseSHA, normalized.PlatformHeadSHA)
	if err != nil {
		return &DiffSyncError{
			Code: DiffSyncCodeMergeBaseFailed,
			Err:  fmt.Errorf("merge-base for #%d: %w", number, err),
		}
	}
	applied, err := s.db.UpdateDiffSHAsSnapshot(
		ctx, mrID, expectedRevision,
		normalized.PlatformHeadSHA, normalized.PlatformBaseSHA,
		normalized.PlatformHeadSHA, normalized.PlatformBaseSHA, mb,
	)
	if err != nil {
		return &DiffSyncError{
			Code: DiffSyncCodeInternal,
			Err:  fmt.Errorf("update diff SHAs for #%d: %w", number, err),
		}
	}
	if !applied {
		return errParentSnapshotAdvanced
	}
	return nil
}

// diffSnapshotCurrent reports whether existing already holds the diff snapshot
// for normalized's head and base. For providers whose MR heads are fetched per
// item outside the default refspec (GitLab, Bitbucket), it also verifies the
// head commit is still present locally so a rebuilt clone restores per-MR refs
// on the next sync without spawning extra git checks on GitHub/Forgejo/Gitea.
func (s *Syncer) diffSnapshotCurrent(
	ctx context.Context,
	repo RepoRef,
	existing *db.MergeRequest,
	normalized *db.MergeRequest,
) bool {
	if existing == nil ||
		existing.DiffHeadSHA != normalized.PlatformHeadSHA ||
		existing.DiffBaseSHA != normalized.PlatformBaseSHA ||
		existing.MergeBaseSHA == "" {
		return false
	}
	kind := repoPlatform(repo)
	if s.clones == nil || normalized.PlatformHeadSHA == "" ||
		(kind != platform.KindGitLab && kind != platform.KindBitbucket) {
		return true
	}
	return !s.cloneLacksCommit(
		withCloneRepositoryIdentity(ctx, repo),
		repo,
		normalized.PlatformHeadSHA,
	)
}

// syncProviderMRDiff records the reviewed diff snapshot for a
// non-GitHub MR: the locally verified head/base SHAs plus merge-base.
// Head-binding providers gate merge/approve on this snapshot matching
// the platform head, so it must be written by the same sync that
// refreshed the MR row. Only open MRs are snapshotted — head pins are
// meaningless once merged/closed, and the merged-MR merge-base repair
// logic is GitHub-specific.
func (s *Syncer) syncProviderMRDiff(
	ctx context.Context, repo RepoRef, repoID, mrID, expectedRevision int64, number int,
	normalized *db.MergeRequest, ensureClone bool,
) error {
	ctx = withCloneRepositoryIdentity(ctx, repo)
	if s.clones == nil {
		return nil
	}
	if normalized.State != db.MergeRequestStateOpen {
		return nil
	}
	if normalized.PlatformHeadSHA == "" || normalized.PlatformBaseSHA == "" {
		return nil
	}
	host := repoHost(repo)
	// List sync already fetched the repo clone once for this cycle;
	// refetching per MR would turn one repo sync into N network
	// round-trips. Per-MR detail syncs have no prior fetch and pass
	// ensureClone, which still fetches only when a commit is missing.
	if ensureClone {
		shas := []string{normalized.PlatformHeadSHA, normalized.PlatformBaseSHA}
		if repoPlatform(repo) == platform.KindGitLab {
			// GitLab fork commits live on refs/merge-requests/<N>/head, which
			// ordinary repo fetches omit. Ensure the clone and base commit first
			// so a missing fork head does not trigger a redundant full fetch.
			shas = []string{normalized.PlatformBaseSHA}
		}
		if err := s.ensureCloneHasCommits(ctx, repo, shas...); err != nil {
			return &DiffSyncError{
				Code: DiffSyncCodeCloneUnavailable,
				Err:  fmt.Errorf("ensure bare clone for #%d: %w", number, err),
			}
		}
	}
	mb, err := s.clones.MergeBase(ctx, string(repoPlatform(repo)), host, repo.Owner, repo.Name, normalized.PlatformBaseSHA, normalized.PlatformHeadSHA)
	if err != nil {
		switch repoPlatform(repo) {
		case platform.KindBitbucket:
			sourceBranch := normalized.HeadBranch
			if normalized.HeadRepoCloneURLUnknown || normalized.HeadRepoIdentityStale {
				sourceBranch = ""
			}
			fetchErr := s.clones.FetchBitbucketMergeRequestHead(ctx, host, repo.Owner, repo.Name, number, normalized.HeadRepoCloneURL, sourceBranch, normalized.PlatformHeadSHA)
			if fetchErr != nil {
				err = fmt.Errorf("fetch source head: %w", fetchErr)
			} else {
				mb, err = s.clones.MergeBase(ctx, string(repoPlatform(repo)), host, repo.Owner, repo.Name, normalized.PlatformBaseSHA, normalized.PlatformHeadSHA)
			}
		case platform.KindGitLab:
			fetchErr := s.recordGitAccess(repo, s.clones.FetchMergeRequestHead(ctx, string(platform.KindGitLab), host, repo.Owner, repo.Name, number))
			if fetchErr == nil {
				mb, err = s.clones.MergeBase(ctx, string(platform.KindGitLab), host, repo.Owner, repo.Name, normalized.PlatformBaseSHA, normalized.PlatformHeadSHA)
			} else if isReportedGitAccessFailure(fetchErr) {
				return &DiffSyncError{
					Code: DiffSyncCodeCloneUnavailable,
					Err:  fmt.Errorf("fetch merge request head for #%d: %w", number, fetchErr),
				}
			} else if ensureClone {
				if fallbackErr := s.ensureCloneHasCommits(ctx, repo, normalized.PlatformHeadSHA, normalized.PlatformBaseSHA); fallbackErr != nil {
					return &DiffSyncError{
						Code: DiffSyncCodeCloneUnavailable,
						Err:  fmt.Errorf("ensure bare clone for #%d: %w", number, fallbackErr),
					}
				}
				mb, err = s.clones.MergeBase(ctx, string(platform.KindGitLab), host, repo.Owner, repo.Name, normalized.PlatformBaseSHA, normalized.PlatformHeadSHA)
			} else {
				err = fmt.Errorf("fetch merge request head: %w", fetchErr)
			}
		default:
		}
	}
	if err != nil {
		return &DiffSyncError{
			Code: DiffSyncCodeMergeBaseFailed,
			Err:  fmt.Errorf("merge-base for #%d: %w", number, err),
		}
	}
	applied, err := s.db.UpdateDiffSHAsSnapshot(
		ctx, mrID, expectedRevision,
		normalized.PlatformHeadSHA, normalized.PlatformBaseSHA,
		normalized.PlatformHeadSHA, normalized.PlatformBaseSHA, mb,
	)
	if err != nil {
		return &DiffSyncError{
			Code: DiffSyncCodeInternal,
			Err:  fmt.Errorf("update diff SHAs for #%d: %w", number, err),
		}
	}
	if !applied {
		return errParentSnapshotAdvanced
	}
	return nil
}
