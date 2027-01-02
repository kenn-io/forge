package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/platform"
)

var (
	ErrRepoPathRequired           = errors.New("repo_path is required")
	ErrRepoNotFound               = errors.New("repo not found")
	ErrRepositoryStoreUnavailable = errors.New("repository store unavailable")
	ErrPlatformHostRequired       = errors.New("platform_host is required")
	ErrUnsupportedPlatform        = errors.New("unsupported platform")
)

type RepositoryResolver struct {
	db                   *db.DB
	providerCapabilities func(platform.Kind, string) (platform.Capabilities, error)
}

// LookupRoute resolves the provider-aware route tuple through the canonical
// repository identity path.
func (r *RepositoryResolver) LookupRoute(
	ctx context.Context,
	provider, platformHost, owner, name string,
) (*db.ActiveRepo, error) {
	owner = strings.Trim(owner, "/ ")
	name = strings.Trim(name, "/ ")
	if owner == "" || name == "" {
		return nil, ErrRepoPathRequired
	}
	return r.Lookup(ctx, provider, platformHost, owner+"/"+name)
}

// LookupSelection resolves a cached repository choice by stable key while
// rejecting a different active repository at its old route. A zero key
// retains route lookup.
func (r *RepositoryResolver) LookupSelection(
	ctx context.Context, provider, platformHost, owner, name string, key platform.RepositoryKey,
) (*db.ActiveRepo, error) {
	owner, name = strings.Trim(owner, "/ "), strings.Trim(name, "/ ")
	if owner == "" || name == "" {
		return nil, ErrRepoPathRequired
	}
	return r.lookup(ctx, provider, platformHost, owner+"/"+name, key)
}

// RequireRouteCapability combines canonical route lookup with the shared
// provider-capability fallback policy.
func (r *RepositoryResolver) RequireRouteCapability(
	ctx context.Context,
	provider, platformHost, owner, name, capability string,
) (*db.ActiveRepo, error) {
	repo, err := r.LookupRoute(ctx, provider, platformHost, owner, name)
	if err != nil {
		return nil, ProviderRouteLookupError(err)
	}
	if !CapabilityEnabled(r.Ref(repo.Repo).Capabilities, capability) {
		return nil, UnsupportedCapability(repo.Repo, capability)
	}
	return repo, nil
}

func ProviderRouteLookupError(err error) error {
	if errors.Is(err, ErrRepoPathRequired) {
		return BadRequest(CodeBadRequest, err.Error(), nil)
	}
	if errors.Is(err, ErrRepoNotFound) {
		return NotFound(CodeRepoNotFound, "repo not found", nil)
	}
	if errors.Is(err, ErrPlatformHostRequired) || errors.Is(err, ErrUnsupportedPlatform) {
		return BadRequest(CodeBadRequest, err.Error(), nil)
	}
	return Internal("get repo failed")
}

func ProviderKind(repo db.Repo) platform.Kind {
	if strings.TrimSpace(repo.Platform) == "" {
		return platform.KindGitHub
	}
	return platform.Kind(repo.Platform)
}

func ProviderHost(repo db.Repo) string {
	if strings.TrimSpace(repo.PlatformHost) != "" {
		return repo.PlatformHost
	}
	if host, ok := platform.DefaultHost(ProviderKind(repo)); ok {
		return host
	}
	return platform.DefaultGitHubHost
}

// RepositoryWebURL is the repository page that provider links extend: the
// stored web URL, or an HTTPS address on the host. A rename can leave the
// stored URL at the old path, so it must still name the repository's current
// one. It is empty when the provider has no default host and none is given.
func RepositoryWebURL(kind platform.Kind, platformHost, owner, name, storedWebURL string) string {
	host, ok := platform.HostOrDefault(kind, platformHost)
	if !ok || host == "" {
		return ""
	}
	repoPath, browse := "/"+escapedRepoPath(owner, name), ""
	if kind == platform.KindBitbucket && host != platform.DefaultBitbucketHost {
		// Data Center reports the repository's file browser.
		repoPath, browse = "/projects/"+url.PathEscape(owner)+"/repos/"+url.PathEscape(name), "/browse"
	}
	if web, err := url.Parse(storedWebURL); err == nil && (web.Scheme == "http" || web.Scheme == "https") && web.Host != "" {
		path := strings.TrimSuffix(strings.TrimRight(web.EscapedPath(), "/"), browse)
		if strings.HasSuffix(strings.ToLower(path), strings.ToLower(repoPath)) {
			return web.Scheme + "://" + web.Host + path
		}
	}
	return "https://" + host + repoPath
}

func escapedRepoPath(owner, name string) string {
	parts := strings.Split(strings.Trim(owner+"/"+name, "/"), "/")
	escaped := make([]string, 0, len(parts))
	for _, part := range parts {
		if part != "" {
			escaped = append(escaped, url.PathEscape(part))
		}
	}
	return strings.Join(escaped, "/")
}

func PlatformRepoRef(repo db.Repo) platform.RepoRef {
	repoPath := strings.TrimSpace(repo.RepoPath)
	if repoPath == "" {
		repoPath = repo.Owner + "/" + repo.Name
	}
	return platform.RepoRef{
		Platform:      ProviderKind(repo),
		Host:          ProviderHost(repo),
		Owner:         repo.Owner,
		Name:          repo.Name,
		RepoPath:      repoPath,
		Key:           repo.Key,
		WebURL:        repo.WebURL,
		CloneURL:      repo.CloneURL,
		DefaultBranch: repo.DefaultBranch,
	}
}

func CapabilityEnabled(caps ProviderCapabilitiesResponse, capability string) bool {
	switch capability {
	case "comment_reaction":
		return caps.CommentReaction
	case "comment_mutation":
		return caps.CommentMutation
	case "state_mutation":
		return caps.StateMutation
	case "merge_mutation":
		return caps.MergeMutation
	case "merge_queue_mutation":
		return caps.MergeQueueMutation
	case "review_mutation":
		return caps.ReviewMutation
	case "workflow_approval":
		return caps.WorkflowApproval
	case "workflow_dispatch":
		return caps.WorkflowDispatch
	case "update_branch":
		return caps.UpdateBranch
	case "ready_for_review":
		return caps.ReadyForReview
	case "draft_mutation":
		return caps.DraftMutation
	case "issue_mutation":
		return caps.IssueMutation
	case "read_labels":
		return caps.ReadLabels
	case "read_markdown_images":
		return caps.ReadMarkdownImages
	case "read_markdown_media":
		return caps.ReadMarkdownMedia
	case "read_workflows":
		return caps.ReadWorkflows
	case "read_workflow_runs":
		return caps.ReadWorkflowRuns
	case "label_mutation":
		return caps.LabelMutation
	case "assignee_mutation":
		return caps.AssigneeMutation
	case "reviewer_mutation":
		return caps.ReviewerMutation
	case "thread_reply":
		return caps.ThreadReply
	case "thread_resolve":
		return caps.ThreadResolve
	case "review_draft_mutation":
		return caps.ReviewDraftMutation
	case "review_thread_resolution":
		return caps.ReviewThreadResolution
	case "review_suggestion_application":
		return caps.ReviewSuggestionApplication
	case "read_review_threads":
		return caps.ReadReviewThreads
	case "mutation_head_binding":
		return caps.MutationHeadBinding
	default:
		return false
	}
}

type RepositoryResolverDeps struct {
	DB                   *db.DB
	ProviderCapabilities func(platform.Kind, string) (platform.Capabilities, error)
}

func NewRepositoryResolver(deps RepositoryResolverDeps) *RepositoryResolver {
	return &RepositoryResolver{
		db:                   deps.DB,
		providerCapabilities: deps.ProviderCapabilities,
	}
}

func (r *RepositoryResolver) Lookup(
	ctx context.Context,
	provider, platformHost, repoPath string,
) (*db.ActiveRepo, error) {
	return r.lookup(ctx, provider, platformHost, repoPath, platform.RepositoryKey{})
}

func (r *RepositoryResolver) lookup(
	ctx context.Context, provider, platformHost, repoPath string, key platform.RepositoryKey,
) (*db.ActiveRepo, error) {
	if r == nil || r.db == nil {
		return nil, ErrRepositoryStoreUnavailable
	}
	provider = strings.TrimSpace(provider)
	platformHost = strings.TrimSpace(platformHost)
	repoPath = strings.Trim(repoPath, "/ ")
	kind, err := platform.NormalizeKind(provider)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnsupportedPlatform, err)
	}
	provider = string(kind)
	if platformHost == "" {
		var ok bool
		platformHost, ok = platform.DefaultHost(kind)
		if !ok {
			return nil, fmt.Errorf("%w for provider %q", ErrPlatformHostRequired, kind)
		}
	}
	if repoPath == "" {
		return nil, ErrRepoPathRequired
	}
	identity := db.RepoIdentity{
		Platform: provider, PlatformHost: platformHost, RepoPath: repoPath,
	}
	repo, err := r.db.GetRepoByIdentity(ctx, identity)
	if err != nil {
		return nil, fmt.Errorf("lookup repo: %w", err)
	}
	if !key.IsZero() {
		identity.Key = key
		if repo != nil && repo.Identity() != identity.ProviderIdentity() {
			return nil, ErrRepoNotFound
		}
		if repo == nil {
			repo, err = r.db.GetActiveRepoByProviderID(ctx, identity.ProviderIdentity())
			if err != nil {
				return nil, fmt.Errorf("lookup repo: %w", err)
			}
		}
	}
	if repo == nil {
		return nil, ErrRepoNotFound
	}
	return repo, nil
}

func (r *RepositoryResolver) List(ctx context.Context) ([]db.Repo, error) {
	if r == nil || r.db == nil {
		return nil, ErrRepositoryStoreUnavailable
	}
	return r.db.ListRepos(ctx)
}

func (r *RepositoryResolver) Ref(repo db.Repo) RepoRefResponse {
	provider := strings.TrimSpace(repo.Platform)
	if provider == "" {
		provider = string(platform.KindGitHub)
	}
	host := strings.TrimSpace(repo.PlatformHost)
	if host == "" {
		host, _ = platform.DefaultHost(platform.Kind(provider))
	}
	repoPath := strings.TrimSpace(repo.RepoPath)
	if repoPath == "" {
		repoPath = repo.Owner + "/" + repo.Name
	}
	var webURL string
	if strings.TrimSpace(repo.WebURL) != "" {
		webURL = RepositoryWebURL(platform.Kind(provider), host, repo.Owner, repo.Name, repo.WebURL)
	}
	return RepoRefResponse{
		Provider:      provider,
		PlatformHost:  host,
		Key:           repo.Key,
		RepoPath:      repoPath,
		Owner:         repo.Owner,
		Name:          repo.Name,
		DefaultBranch: repo.DefaultBranch,
		WebURL:        webURL,
		Private:       repo.Private,
		Capabilities:  r.Capabilities(platform.Kind(provider), host),
	}
}

func (r *RepositoryResolver) RefFromParts(
	provider, host, owner, name string,
) RepoRefResponse {
	return r.Ref(db.Repo{
		Platform:     provider,
		PlatformHost: host,
		Owner:        owner,
		Name:         name,
		RepoPath:     owner + "/" + name,
	})
}

func (r *RepositoryResolver) CapabilitiesForRepo(repo db.Repo) ProviderCapabilitiesResponse {
	return r.Capabilities(ProviderKind(repo), ProviderHost(repo))
}

// HasSecurityAlertCapability reports whether the repository's live provider
// advertises provider-native security alert scanning.
func (r *RepositoryResolver) HasSecurityAlertCapability(repo db.Repo) bool {
	if r == nil || r.providerCapabilities == nil {
		return false
	}
	caps, err := r.providerCapabilities(ProviderKind(repo), ProviderHost(repo))
	return err == nil && caps.ReadSecurityAlerts
}

// Capabilities returns only facts reported by the live provider registry. A
// missing registry must not advertise operations the daemon cannot execute.
func (r *RepositoryResolver) Capabilities(kind platform.Kind, host string) ProviderCapabilitiesResponse {
	if r != nil && r.providerCapabilities != nil {
		caps, err := r.providerCapabilities(kind, host)
		if err == nil {
			return ProviderCapabilitiesFromPlatform(caps)
		}
	}
	return ProviderCapabilitiesResponse{}
}

func ProviderCapabilitiesFromPlatform(caps platform.Capabilities) ProviderCapabilitiesResponse {
	reviewActions := make([]string, 0, len(caps.SupportedReviewActions))
	for _, action := range caps.SupportedReviewActions {
		reviewActions = append(reviewActions, string(action))
	}
	return ProviderCapabilitiesResponse{
		ReadRepositories:            caps.ReadRepositories,
		ReadMergeRequests:           caps.ReadMergeRequests,
		ReadIssues:                  caps.ReadIssues,
		ReadIssuePRReferences:       caps.ReadIssuePRReferences,
		ReadComments:                caps.ReadComments,
		ReadReleases:                caps.ReadReleases,
		ReadCI:                      caps.ReadCI,
		ReadWorkflows:               caps.ReadWorkflows,
		ReadWorkflowRuns:            caps.ReadWorkflowRuns,
		ReadLabels:                  caps.ReadLabels,
		ReadMarkdownImages:          caps.ReadMarkdownImages,
		ReadMarkdownMedia:           caps.ReadMarkdownMedia,
		ReadAuthenticatedUser:       caps.ReadAuthenticatedUser,
		CommentReaction:             caps.CommentReaction,
		CommentMutation:             caps.CommentMutation,
		StateMutation:               caps.StateMutation,
		MergeMutation:               caps.MergeMutation,
		MergeQueueMutation:          caps.MergeQueueMutation,
		MergeCredentialRules:        caps.MergeCredentialRules,
		ReviewMutation:              caps.ReviewMutation,
		WorkflowApproval:            caps.WorkflowApproval,
		WorkflowDispatch:            caps.WorkflowDispatch,
		UpdateBranch:                caps.UpdateBranch,
		ReadyForReview:              caps.ReadyForReview,
		DraftMutation:               caps.DraftMutation,
		IssueMutation:               caps.IssueMutation,
		LabelMutation:               caps.LabelMutation,
		AssigneeMutation:            caps.AssigneeMutation,
		ReviewerMutation:            caps.ReviewerMutation,
		ThreadReply:                 caps.ThreadReply,
		ThreadResolve:               caps.ThreadResolve,
		ReviewDraftMutation:         caps.ReviewDraftMutation,
		ReviewThreadResolution:      caps.ReviewThreadResolution,
		ReviewSuggestionApplication: caps.ReviewSuggestionApplication,
		ReadReviewThreads:           caps.ReadReviewThreads,
		NativeMultilineRanges:       caps.NativeMultilineRanges,
		MutationHeadBinding:         caps.MutationHeadBinding,
		SupportedReviewActions:      reviewActions,
	}
}

// RepoFilterProvider returns the stored name of the provider in a repository
// filter, which can be a short form such as "gl". An empty provider stays empty
// and matches every provider.
func RepoFilterProvider(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", true
	}
	meta, ok := platform.MetadataFor(platform.Kind(raw))
	return string(meta.Kind), ok
}
