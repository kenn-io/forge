package mcpserver

import (
	"context"
	"fmt"
	"strings"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/platform"
)

// Git uses the null object ID to represent a missing ref.
func validRevisionCommit(sha string) bool {
	return db.ValidSourceRevision(sha) && sha != "0000000000000000000000000000000000000000"
}

// bindRevision runs after message normalization, before the target's byte
// limit is checked. Identical resume inputs must produce identical bytes.
func bindRevision(message string, r DiffRevision) (string, error) {
	key, err := repositoryKeyFromInput("expected_revision.", r.PlatformRepoID, r.BitbucketRepositoryUUID)
	if err != nil {
		return "", err
	}
	identity := platform.RepositoryIdentity{Provider: r.Provider, PlatformHost: r.PlatformHost, Key: key}
	host, hostErr := config.NormalizePlatformHost(r.Provider, r.PlatformHost)
	_, known := platform.MetadataFor(platform.Kind(r.Provider))
	_, uuid := repositoryKeyFields(key)
	if !known || !identity.Valid() || identity.Canonical() != identity || r.Number <= 0 || uuid != r.BitbucketRepositoryUUID ||
		hostErr != nil || host != r.PlatformHost || strings.ContainsAny(host, "?#") {
		return "", FieldError("expected_revision", "expected_revision requires a canonical provider, host, repository key and PR number")
	}
	if !validRevisionCommit(r.DiffHeadSHA) || !validRevisionCommit(r.DiffBaseSHA) || !validRevisionCommit(r.MergeBaseSHA) {
		return "", FieldError("expected_revision", "expected_revision requires full lowercase diff head, diff base and merge base SHAs")
	}
	return fmt.Sprintf("Review %s %s %s PR %d head=%s base=%s merge-base=%s. Verify checkout before work.\n%s",
		r.Provider, r.PlatformHost, key.String(), r.Number, r.DiffHeadSHA, r.DiffBaseSHA, r.MergeBaseSHA, message), nil
}

func (s *Server) checkRevision(ctx context.Context, item *ItemIdentity, expected *DiffRevision) error {
	if expected == nil {
		return nil
	}
	if item == nil {
		return revisionUnknown(*expected)
	}
	_, err := s.pullForHandoff(ctx, *item, expected)
	return err
}

// Use the same cached PR read for the revision check and the decision to
// create or reuse a workspace. This cannot detect pushes outside the mirror.
func (s *Server) pullForHandoff(ctx context.Context, item ItemIdentity, expected *DiffRevision) (PullDetail, error) {
	if expected == nil {
		return s.backend.GetPull(ctx, item)
	}
	if item.Type != "pr" || item.RepoKey.IsZero() || item.Number <= 0 || item.Provider == "" || item.PlatformHost == "" {
		return PullDetail{}, revisionUnknown(*expected)
	}
	id, uuid := repositoryKeyFields(item.RepoKey)
	if item.Provider != expected.Provider || item.PlatformHost != expected.PlatformHost || item.Number != expected.Number ||
		id != expected.PlatformRepoID || uuid != expected.BitbucketRepositoryUUID {
		return PullDetail{}, revisionChanged(*expected, item.Repository(), item.Number, nil)
	}
	detail, err := s.backend.GetPull(ctx, item)
	if err != nil {
		return PullDetail{}, err
	}
	pull := detail.Pull
	if pull == nil || pull.Number <= 0 || pull.Repository.Key.IsZero() || pull.Repository.Provider == "" || pull.Repository.PlatformHost == "" ||
		!validRevisionCommit(pull.HeadSHA) || !validRevisionCommit(detail.PlatformBaseSHA) ||
		!validRevisionCommit(detail.DiffBaseSHA) || !validRevisionCommit(detail.DiffHeadSHA) || !validRevisionCommit(detail.MergeBaseSHA) {
		return PullDetail{}, revisionUnknown(*expected)
	}
	if pull.Repository.Key != item.RepoKey || pull.Repository.Provider != item.Provider || pull.Repository.PlatformHost != item.PlatformHost ||
		pull.Number != item.Number || pull.HeadSHA != expected.DiffHeadSHA || detail.PlatformBaseSHA != expected.DiffBaseSHA ||
		detail.DiffBaseSHA != expected.DiffBaseSHA || detail.DiffHeadSHA != expected.DiffHeadSHA || detail.MergeBaseSHA != expected.MergeBaseSHA {
		return PullDetail{}, revisionChanged(*expected, pull.Repository, pull.Number, map[string]any{
			"platform_head_sha": pull.HeadSHA, "platform_base_sha": detail.PlatformBaseSHA,
			"diff_head_sha": detail.DiffHeadSHA, "diff_base_sha": detail.DiffBaseSHA, "merge_base_sha": detail.MergeBaseSHA,
		})
	}
	return detail, nil
}

func revisionUnknown(expected DiffRevision) *Error {
	return &Error{
		Kind: "unavailable", Code: "pullRevisionUnknown", Message: "cached PR revision is incomplete",
		Details: map[string]any{"expected_revision": expected},
	}
}

func revisionChanged(expected DiffRevision, repo RepositoryIdentity, number int, details map[string]any) *Error {
	if details == nil {
		details = make(map[string]any)
	}
	details["expected_revision"] = expected
	details["observed_number"] = number
	// Only include stable fields, never a route copied from the caller.
	if platform.ValidateCanonicalRepoRef(platform.RepoRef{
		Platform: platform.Kind(repo.Provider), Host: repo.PlatformHost, Owner: repo.Owner, Name: repo.Name,
	}) == nil {
		details["observed_repository"] = platform.RepositoryIdentity{Provider: repo.Provider, PlatformHost: repo.PlatformHost, Key: repo.Key}
	}
	return &Error{Kind: "conflict", Code: "pullRevisionChanged", Message: "cached PR does not match the reviewed revision", Details: details}
}
