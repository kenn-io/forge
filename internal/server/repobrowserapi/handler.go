package repobrowserapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/gitclone"
	"go.kenn.io/forge/internal/providerplane"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/platform"
)

type RepositoryDescriptorSource interface {
	GetRepositoryDescriptor(
		context.Context, providerplane.RepositoryRoute,
	) (providerplane.RepositoryDescriptor, error)
}

type Handler struct {
	resolver                *httpapi.RepositoryResolver
	clones                  *gitclone.Manager
	descriptors             RepositoryDescriptorSource
	refreshEvery            time.Duration
	automaticRefreshEnabled func() bool
}

type Deps struct {
	Resolver                *httpapi.RepositoryResolver
	Clones                  *gitclone.Manager
	Config                  *config.Config
	DescriptorSource        RepositoryDescriptorSource
	AutomaticRefreshEnabled func() bool
}

func New(deps Deps) *Handler {
	return &Handler{
		resolver:                deps.Resolver,
		clones:                  deps.Clones,
		descriptors:             deps.DescriptorSource,
		refreshEvery:            refreshIntervalForConfig(deps.Config),
		automaticRefreshEnabled: deps.AutomaticRefreshEnabled,
	}
}

type RepoBrowserRefsResponse struct {
	Repo       httpapi.RepoRefResponse   `json:"repo"`
	Refs       []gitclone.RepoBrowserRef `json:"refs"`
	DefaultRef gitclone.RepoBrowserRef   `json:"default_ref"`
	Truncated  bool                      `json:"truncated"`
}

type RepoBrowserTreeResponse struct {
	Repo      httpapi.RepoRefResponse         `json:"repo"`
	WebURL    string                          `json:"web_url" doc:"Repository page on the provider, which links to its files extend."`
	Ref       gitclone.RepoBrowserRef         `json:"ref"`
	Entries   []gitclone.RepoBrowserTreeEntry `json:"entries"`
	Truncated bool                            `json:"truncated"`
}

type RepoBrowserBlobResponse struct {
	Repo httpapi.RepoRefResponse  `json:"repo"`
	Ref  gitclone.RepoBrowserRef  `json:"ref"`
	Blob gitclone.RepoBrowserBlob `json:"blob"`
}

type RepoBrowserLastChangedResponse struct {
	Repo    httpapi.RepoRefResponse               `json:"repo"`
	Ref     gitclone.RepoBrowserRef               `json:"ref"`
	Commits map[string]gitclone.RepoBrowserCommit `json:"commits"`
}

type RepoBrowserHistoryResponse struct {
	Repo    httpapi.RepoRefResponse      `json:"repo"`
	Ref     gitclone.RepoBrowserRef      `json:"ref"`
	Path    string                       `json:"path"`
	Commits []gitclone.RepoBrowserCommit `json:"commits"`
	HasMore bool                         `json:"has_more"`
}

type RepoBrowserCommitResponse struct {
	Repo   httpapi.RepoRefResponse    `json:"repo"`
	Ref    gitclone.RepoBrowserRef    `json:"ref"`
	Path   string                     `json:"path"`
	Commit gitclone.RepoBrowserCommit `json:"commit"`
}

type repoBrowserInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	RepoPath     string `query:"repo_path"`
}

type repoBrowserHostInput struct {
	Provider     string `path:"provider"`
	PlatformHost string `path:"platform_host"`
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	RepoPath     string `query:"repo_path"`
}

type repoBrowserRefInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	RepoPath     string `query:"repo_path"`
	RefType      string `query:"ref_type"`
	RefName      string `query:"ref_name"`
	RefSHA       string `query:"ref_sha"`
}

type repoBrowserHostRefInput struct {
	Provider     string `path:"provider"`
	PlatformHost string `path:"platform_host"`
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	RepoPath     string `query:"repo_path"`
	RefType      string `query:"ref_type"`
	RefName      string `query:"ref_name"`
	RefSHA       string `query:"ref_sha"`
}

type repoBrowserPathInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	RepoPath     string `query:"repo_path"`
	RefType      string `query:"ref_type"`
	RefName      string `query:"ref_name"`
	RefSHA       string `query:"ref_sha"`
	Path         string `query:"path"`
}

type repoBrowserHostPathInput struct {
	Provider     string `path:"provider"`
	PlatformHost string `path:"platform_host"`
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	RepoPath     string `query:"repo_path"`
	RefType      string `query:"ref_type"`
	RefName      string `query:"ref_name"`
	RefSHA       string `query:"ref_sha"`
	Path         string `query:"path"`
}

type repoBrowserHistoryInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	RepoPath     string `query:"repo_path"`
	RefType      string `query:"ref_type"`
	RefName      string `query:"ref_name"`
	RefSHA       string `query:"ref_sha"`
	Path         string `query:"path"`
	Offset       int    `query:"offset" minimum:"0"`
}

type repoBrowserHostHistoryInput struct {
	Provider     string `path:"provider"`
	PlatformHost string `path:"platform_host"`
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	RepoPath     string `query:"repo_path"`
	RefType      string `query:"ref_type"`
	RefName      string `query:"ref_name"`
	RefSHA       string `query:"ref_sha"`
	Path         string `query:"path"`
	Offset       int    `query:"offset" minimum:"0"`
}

type repoBrowserLastChangedInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string   `path:"owner"`
	Name         string   `path:"name"`
	RepoPath     string   `query:"repo_path"`
	RefType      string   `query:"ref_type"`
	RefName      string   `query:"ref_name"`
	RefSHA       string   `query:"ref_sha"`
	Paths        []string `query:"path,explode"`
}

type repoBrowserHostLastChangedInput struct {
	Provider     string   `path:"provider"`
	PlatformHost string   `path:"platform_host"`
	Owner        string   `path:"owner"`
	Name         string   `path:"name"`
	RepoPath     string   `query:"repo_path"`
	RefType      string   `query:"ref_type"`
	RefName      string   `query:"ref_name"`
	RefSHA       string   `query:"ref_sha"`
	Paths        []string `query:"path,explode"`
}

type repoBrowserCommitInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	RepoPath     string `query:"repo_path"`
	RefType      string `query:"ref_type"`
	RefName      string `query:"ref_name"`
	RefSHA       string `query:"ref_sha"`
	Path         string `query:"path"`
	SHA          string `query:"sha"`
}

type repoBrowserHostCommitInput struct {
	Provider     string `path:"provider"`
	PlatformHost string `path:"platform_host"`
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	RepoPath     string `query:"repo_path"`
	RefType      string `query:"ref_type"`
	RefName      string `query:"ref_name"`
	RefSHA       string `query:"ref_sha"`
	Path         string `query:"path"`
	SHA          string `query:"sha"`
}

type repoBrowserAssetOutput struct {
	ContentType        string `header:"Content-Type"`
	CacheControl       string `header:"Cache-Control"`
	ContentLength      string `header:"Content-Length"`
	ContentTypeOptions string `header:"X-Content-Type-Options"`
	Body               []byte
}

func (h *Handler) listRepoBrowserRefs(
	ctx context.Context,
	input *repoBrowserInput,
) (*httpapi.BodyOutput[RepoBrowserRefsResponse], error) {
	return h.listRepoBrowserRefsFor(ctx, input.Provider, input.PlatformHost, input.Owner, input.Name, input.RepoPath)
}

func (h *Handler) listRepoBrowserRefsOnHost(
	ctx context.Context,
	input *repoBrowserHostInput,
) (*httpapi.BodyOutput[RepoBrowserRefsResponse], error) {
	return h.listRepoBrowserRefsFor(ctx, input.Provider, input.PlatformHost, input.Owner, input.Name, input.RepoPath)
}

func (h *Handler) listRepoBrowserRefsFor(
	ctx context.Context,
	provider, platformHost, owner, name, repoPath string,
) (*httpapi.BodyOutput[RepoBrowserRefsResponse], error) {
	repo, repoRef, err := h.ensureRepoBrowserClone(ctx, provider, platformHost, owner, name, repoPath)
	if err != nil {
		return nil, repoBrowserProblem(err)
	}
	refs, defaultRef, truncated, err := h.clones.ListRepoBrowserRefs(ctx, repoRef, repo.DefaultBranch)
	if err != nil {
		return nil, repoBrowserProblem(err)
	}
	return &httpapi.BodyOutput[RepoBrowserRefsResponse]{Body: RepoBrowserRefsResponse{
		Repo:       h.repoRefFromRepo(*repo),
		Refs:       refs,
		DefaultRef: defaultRef,
		Truncated:  truncated,
	}}, nil
}

func (h *Handler) listRepoBrowserTree(
	ctx context.Context,
	input *repoBrowserRefInput,
) (*httpapi.BodyOutput[RepoBrowserTreeResponse], error) {
	return h.listRepoBrowserTreeFor(ctx, input.Provider, input.PlatformHost, input.Owner, input.Name, input.RepoPath, repoBrowserRef(input.RefType, input.RefName, input.RefSHA))
}

func (h *Handler) listRepoBrowserTreeOnHost(
	ctx context.Context,
	input *repoBrowserHostRefInput,
) (*httpapi.BodyOutput[RepoBrowserTreeResponse], error) {
	return h.listRepoBrowserTreeFor(ctx, input.Provider, input.PlatformHost, input.Owner, input.Name, input.RepoPath, repoBrowserRef(input.RefType, input.RefName, input.RefSHA))
}

func (h *Handler) listRepoBrowserTreeFor(
	ctx context.Context,
	provider, platformHost, owner, name, repoPath string,
	ref gitclone.RepoBrowserRef,
) (*httpapi.BodyOutput[RepoBrowserTreeResponse], error) {
	repo, repoRef, err := h.ensureRepoBrowserClone(ctx, provider, platformHost, owner, name, repoPath)
	if err != nil {
		return nil, repoBrowserProblem(err)
	}
	resolvedRef, err := h.resolveRepoBrowserReadRef(ctx, repoRef, ref)
	if err != nil {
		return nil, repoBrowserProblem(err)
	}
	entries, truncated, err := h.clones.ListRepoBrowserTree(ctx, repoRef, repoBrowserPinnedRef(resolvedRef))
	if err != nil {
		return nil, repoBrowserProblem(err)
	}
	return &httpapi.BodyOutput[RepoBrowserTreeResponse]{Body: RepoBrowserTreeResponse{
		Repo:      h.repoRefFromRepo(*repo),
		WebURL:    httpapi.RepositoryWebURL(httpapi.ProviderKind(*repo), repo.PlatformHost, repo.Owner, repo.Name, repo.WebURL),
		Ref:       resolvedRef,
		Entries:   entries,
		Truncated: truncated,
	}}, nil
}

func (h *Handler) getRepoBrowserBlob(
	ctx context.Context,
	input *repoBrowserPathInput,
) (*httpapi.BodyOutput[RepoBrowserBlobResponse], error) {
	return h.getRepoBrowserBlobFor(ctx, input.Provider, input.PlatformHost, input.Owner, input.Name, input.RepoPath, repoBrowserRef(input.RefType, input.RefName, input.RefSHA), input.Path)
}

func (h *Handler) getRepoBrowserBlobOnHost(
	ctx context.Context,
	input *repoBrowserHostPathInput,
) (*httpapi.BodyOutput[RepoBrowserBlobResponse], error) {
	return h.getRepoBrowserBlobFor(ctx, input.Provider, input.PlatformHost, input.Owner, input.Name, input.RepoPath, repoBrowserRef(input.RefType, input.RefName, input.RefSHA), input.Path)
}

func (h *Handler) getRepoBrowserBlobFor(
	ctx context.Context,
	provider, platformHost, owner, name, repoPath string,
	ref gitclone.RepoBrowserRef,
	path string,
) (*httpapi.BodyOutput[RepoBrowserBlobResponse], error) {
	repo, repoRef, err := h.ensureRepoBrowserClone(ctx, provider, platformHost, owner, name, repoPath)
	if err != nil {
		return nil, repoBrowserProblem(err)
	}
	resolvedRef, err := h.resolveRepoBrowserReadRef(ctx, repoRef, ref)
	if err != nil {
		return nil, repoBrowserProblem(err)
	}
	blob, err := h.clones.ReadRepoBrowserBlob(ctx, repoRef, repoBrowserPinnedRef(resolvedRef), path)
	if err != nil {
		return nil, repoBrowserProblem(err)
	}
	return &httpapi.BodyOutput[RepoBrowserBlobResponse]{Body: RepoBrowserBlobResponse{
		Repo: h.repoRefFromRepo(*repo),
		Ref:  resolvedRef,
		Blob: blob,
	}}, nil
}

func (h *Handler) getRepoBrowserAsset(
	ctx context.Context,
	input *repoBrowserPathInput,
) (*repoBrowserAssetOutput, error) {
	return h.getRepoBrowserAssetFor(ctx, input.Provider, input.PlatformHost, input.Owner, input.Name, input.RepoPath, repoBrowserRef(input.RefType, input.RefName, input.RefSHA), input.Path)
}

func (h *Handler) getRepoBrowserAssetOnHost(
	ctx context.Context,
	input *repoBrowserHostPathInput,
) (*repoBrowserAssetOutput, error) {
	return h.getRepoBrowserAssetFor(ctx, input.Provider, input.PlatformHost, input.Owner, input.Name, input.RepoPath, repoBrowserRef(input.RefType, input.RefName, input.RefSHA), input.Path)
}

func (h *Handler) getRepoBrowserAssetFor(
	ctx context.Context,
	provider, platformHost, owner, name, repoPath string,
	ref gitclone.RepoBrowserRef,
	path string,
) (*repoBrowserAssetOutput, error) {
	if !repoBrowserAssetRefIsImmutable(ref) {
		return nil, repoBrowserProblem(errRepoBrowserMutableAssetRef)
	}
	_, repoRef, err := h.ensureRepoBrowserClone(ctx, provider, platformHost, owner, name, repoPath)
	if err != nil {
		return nil, repoBrowserProblem(err)
	}
	resolvedRef, err := h.resolveRepoBrowserReadRef(ctx, repoRef, ref)
	if err != nil {
		return nil, repoBrowserProblem(err)
	}
	blob, err := h.clones.ReadRepoBrowserAsset(ctx, repoRef, repoBrowserPinnedRef(resolvedRef), path)
	if err != nil {
		return nil, repoBrowserProblem(err)
	}
	return &repoBrowserAssetOutput{
		ContentType:        blob.MediaType,
		CacheControl:       "private, max-age=300",
		ContentLength:      strconvFormatInt(blob.Size),
		ContentTypeOptions: "nosniff",
		Body:               []byte(blob.Content),
	}, nil
}

func repoBrowserAssetRefIsImmutable(ref gitclone.RepoBrowserRef) bool {
	return ref.Type == gitclone.RepoBrowserRefCommit && gitclone.IsFullHexSHA(ref.SHA)
}

func (h *Handler) getRepoBrowserLastChanged(
	ctx context.Context,
	input *repoBrowserLastChangedInput,
) (*httpapi.BodyOutput[RepoBrowserLastChangedResponse], error) {
	return h.getRepoBrowserLastChangedFor(ctx, input.Provider, input.PlatformHost, input.Owner, input.Name, input.RepoPath, repoBrowserRef(input.RefType, input.RefName, input.RefSHA), input.Paths)
}

func (h *Handler) getRepoBrowserLastChangedOnHost(
	ctx context.Context,
	input *repoBrowserHostLastChangedInput,
) (*httpapi.BodyOutput[RepoBrowserLastChangedResponse], error) {
	return h.getRepoBrowserLastChangedFor(ctx, input.Provider, input.PlatformHost, input.Owner, input.Name, input.RepoPath, repoBrowserRef(input.RefType, input.RefName, input.RefSHA), input.Paths)
}

func (h *Handler) getRepoBrowserLastChangedFor(
	ctx context.Context,
	provider, platformHost, owner, name, repoPath string,
	ref gitclone.RepoBrowserRef,
	paths []string,
) (*httpapi.BodyOutput[RepoBrowserLastChangedResponse], error) {
	repo, repoRef, err := h.ensureRepoBrowserClone(ctx, provider, platformHost, owner, name, repoPath)
	if err != nil {
		return nil, repoBrowserProblem(err)
	}
	resolvedRef, err := h.resolveRepoBrowserReadRef(ctx, repoRef, ref)
	if err != nil {
		return nil, repoBrowserProblem(err)
	}
	commits, err := h.clones.RepoBrowserLastChanged(ctx, repoRef, repoBrowserPinnedRef(resolvedRef), paths)
	if err != nil {
		return nil, repoBrowserProblem(err)
	}
	return &httpapi.BodyOutput[RepoBrowserLastChangedResponse]{Body: RepoBrowserLastChangedResponse{
		Repo:    h.repoRefFromRepo(*repo),
		Ref:     resolvedRef,
		Commits: commits,
	}}, nil
}

func (h *Handler) getRepoBrowserHistory(
	ctx context.Context,
	input *repoBrowserHistoryInput,
) (*httpapi.BodyOutput[RepoBrowserHistoryResponse], error) {
	return h.getRepoBrowserHistoryFor(ctx, input.Provider, input.PlatformHost, input.Owner, input.Name, input.RepoPath, repoBrowserRef(input.RefType, input.RefName, input.RefSHA), input.Path, input.Offset)
}

func (h *Handler) getRepoBrowserHistoryOnHost(
	ctx context.Context,
	input *repoBrowserHostHistoryInput,
) (*httpapi.BodyOutput[RepoBrowserHistoryResponse], error) {
	return h.getRepoBrowserHistoryFor(ctx, input.Provider, input.PlatformHost, input.Owner, input.Name, input.RepoPath, repoBrowserRef(input.RefType, input.RefName, input.RefSHA), input.Path, input.Offset)
}

func (h *Handler) getRepoBrowserHistoryFor(
	ctx context.Context,
	provider, platformHost, owner, name, repoPath string,
	ref gitclone.RepoBrowserRef,
	path string,
	offset int,
) (*httpapi.BodyOutput[RepoBrowserHistoryResponse], error) {
	repo, repoRef, err := h.ensureRepoBrowserClone(ctx, provider, platformHost, owner, name, repoPath)
	if err != nil {
		return nil, repoBrowserProblem(err)
	}
	resolvedRef, err := h.resolveRepoBrowserReadRef(ctx, repoRef, ref)
	if err != nil {
		return nil, repoBrowserProblem(err)
	}
	commits, hasMore, err := h.clones.RepoBrowserFileHistory(ctx, repoRef, repoBrowserPinnedRef(resolvedRef), path, offset)
	if err != nil {
		return nil, repoBrowserProblem(err)
	}
	return &httpapi.BodyOutput[RepoBrowserHistoryResponse]{Body: RepoBrowserHistoryResponse{
		Repo:    h.repoRefFromRepo(*repo),
		Ref:     resolvedRef,
		Path:    path,
		Commits: commits,
		HasMore: hasMore,
	}}, nil
}

func (h *Handler) getRepoBrowserCommit(
	ctx context.Context,
	input *repoBrowserCommitInput,
) (*httpapi.BodyOutput[RepoBrowserCommitResponse], error) {
	return h.getRepoBrowserCommitFor(ctx, input.Provider, input.PlatformHost, input.Owner, input.Name, input.RepoPath, repoBrowserRef(input.RefType, input.RefName, input.RefSHA), input.Path, input.SHA)
}

func (h *Handler) getRepoBrowserCommitOnHost(
	ctx context.Context,
	input *repoBrowserHostCommitInput,
) (*httpapi.BodyOutput[RepoBrowserCommitResponse], error) {
	return h.getRepoBrowserCommitFor(ctx, input.Provider, input.PlatformHost, input.Owner, input.Name, input.RepoPath, repoBrowserRef(input.RefType, input.RefName, input.RefSHA), input.Path, input.SHA)
}

func (h *Handler) getRepoBrowserCommitFor(
	ctx context.Context,
	provider, platformHost, owner, name, repoPath string,
	ref gitclone.RepoBrowserRef,
	path, sha string,
) (*httpapi.BodyOutput[RepoBrowserCommitResponse], error) {
	repo, repoRef, err := h.ensureRepoBrowserClone(ctx, provider, platformHost, owner, name, repoPath)
	if err != nil {
		return nil, repoBrowserProblem(err)
	}
	resolvedRef, err := h.resolveRepoBrowserReadRef(ctx, repoRef, ref)
	if err != nil {
		return nil, repoBrowserProblem(err)
	}
	commit, err := h.clones.RepoBrowserCommitDetail(ctx, repoRef, repoBrowserPinnedRef(resolvedRef), path, sha)
	if err != nil {
		return nil, repoBrowserProblem(err)
	}
	return &httpapi.BodyOutput[RepoBrowserCommitResponse]{Body: RepoBrowserCommitResponse{
		Repo:   h.repoRefFromRepo(*repo),
		Ref:    resolvedRef,
		Path:   path,
		Commit: commit,
	}}, nil
}

func (h *Handler) ensureRepoBrowserClone(
	ctx context.Context,
	provider, platformHost, owner, name, repoPath string,
) (*db.Repo, gitclone.RepoBrowserRepoRef, error) {
	if h.clones == nil {
		return nil, gitclone.RepoBrowserRepoRef{}, errRepoBrowserCloneUnavailable
	}
	if h.resolver == nil {
		return nil, gitclone.RepoBrowserRepoRef{}, httpapi.ErrRepositoryStoreUnavailable
	}
	repoPath = canonicalRepoBrowserRepoPath(owner, name, repoPath)
	requireCredential := false
	var descriptorKey platform.RepositoryKey
	if h.descriptors != nil {
		route, err := providerplane.CanonicalRepositoryRoute(
			repositoryRouteForBrowser(provider, platformHost, repoPath),
		)
		if err != nil {
			return nil, gitclone.RepoBrowserRepoRef{}, err
		}
		descriptor, err := h.descriptors.GetRepositoryDescriptor(ctx, route)
		if err != nil {
			return nil, gitclone.RepoBrowserRepoRef{}, err
		}
		provider = descriptor.Provider
		platformHost = descriptor.PlatformHost
		owner = descriptor.Owner
		name = descriptor.Name
		repoPath = owner + "/" + name
		descriptorKey = descriptor.Key
		requireCredential = true
	}
	repo, err := h.resolver.Lookup(ctx, provider, platformHost, repoPath)
	if err != nil {
		return nil, gitclone.RepoBrowserRepoRef{}, err
	}
	if strings.TrimSpace(repo.CloneURL) == "" {
		return nil, gitclone.RepoBrowserRepoRef{}, errRepoBrowserCloneUnavailable
	}
	if requireCredential {
		if repo.Key != descriptorKey {
			return nil, gitclone.RepoBrowserRepoRef{}, db.ErrRepositoryIdentityChanged
		}
		if err := h.clones.RequireReadCredentialRoute(
			ctx, repo.Platform, repo.PlatformHost, repo.Owner, repo.Name,
		); err != nil {
			return nil, gitclone.RepoBrowserRepoRef{}, repoBrowserCredentialProblem(
				err, repo.Repo,
			)
		}
	}
	repoRef := h.repoBrowserRepoRef(repo.Repo)
	if err := h.clones.EnsureRepoBrowserClone(ctx, repoRef); err != nil {
		if errors.Is(err, gitclone.ErrCredentialUnavailable) {
			return nil, gitclone.RepoBrowserRepoRef{}, repoBrowserCredentialProblem(
				err, repo.Repo,
			)
		}
		return nil, gitclone.RepoBrowserRepoRef{}, err
	}
	return repo.Row(), repoRef, nil
}

func repoBrowserCredentialProblem(err error, repo db.Repo) error {
	if !errors.Is(err, gitclone.ErrCredentialUnavailable) {
		return err
	}
	return httpapi.GitCredentialUnavailable(
		repo.Platform, repo.PlatformHost, repo.RepoPath,
	)
}

func repositoryRouteForBrowser(
	provider, platformHost, repoPath string,
) providerplane.RepositoryRoute {
	repoPath = strings.Trim(repoPath, "/ ")
	owner, name := "", repoPath
	if split := strings.LastIndex(repoPath, "/"); split >= 0 {
		owner, name = repoPath[:split], repoPath[split+1:]
	}
	return providerplane.RepositoryRoute{
		Provider: provider, PlatformHost: platformHost,
		Owner: owner, Name: name,
	}
}

func (h *Handler) repoBrowserRepoRef(repo db.Repo) gitclone.RepoBrowserRepoRef {
	return gitclone.RepoBrowserRepoRef{
		Provider:          repo.Platform,
		Host:              repo.PlatformHost,
		Owner:             repo.Owner,
		Name:              repo.Name,
		RepoPath:          repo.RepoPath,
		Key:               repo.Key,
		RemoteURL:         repo.CloneURL,
		RequireCredential: h.descriptors != nil,
	}
}

func (h *Handler) repoRefFromRepo(repo db.Repo) httpapi.RepoRefResponse {
	return h.resolver.Ref(repo)
}

func (h *Handler) resolveRepoBrowserReadRef(
	ctx context.Context,
	repo gitclone.RepoBrowserRepoRef,
	ref gitclone.RepoBrowserRef,
) (gitclone.RepoBrowserRef, error) {
	return h.clones.ResolveRepoBrowserRef(ctx, repo, ref)
}

func repoBrowserPinnedRef(ref gitclone.RepoBrowserRef) gitclone.RepoBrowserRef {
	return gitclone.RepoBrowserRef{
		Type: gitclone.RepoBrowserRefCommit,
		SHA:  ref.SHA,
	}
}

func canonicalRepoBrowserRepoPath(owner, name, repoPath string) string {
	repoPath = strings.Trim(repoPath, "/ ")
	if repoPath != "" {
		return repoPath
	}
	owner = strings.Trim(owner, "/ ")
	name = strings.Trim(name, "/ ")
	if owner == "" || name == "" {
		return ""
	}
	return owner + "/" + name
}

var (
	errRepoBrowserCloneUnavailable = errors.New("repo browser clone unavailable")
	errRepoBrowserMutableAssetRef  = errors.New("repo browser asset requires immutable commit ref")
)

func repoBrowserRef(refType, name, sha string) gitclone.RepoBrowserRef {
	typ := gitclone.RepoBrowserRefType(strings.TrimSpace(refType))
	if typ == "" {
		typ = gitclone.RepoBrowserRefBranch
	}
	return gitclone.RepoBrowserRef{
		Type: typ,
		Name: strings.TrimSpace(name),
		SHA:  strings.TrimSpace(sha),
	}
}

func repoBrowserProblem(err error) error {
	if err == nil {
		return nil
	}
	if problem, ok := errors.AsType[*httpapi.ProblemError](err); ok {
		return problem
	}
	if errors.Is(err, httpapi.ErrRepoPathRequired) {
		return httpapi.BadRequest(httpapi.CodeBadRequest, err.Error(), map[string]any{"reason": "missing_repo_path"})
	}
	if errors.Is(err, httpapi.ErrRepoNotFound) {
		return httpapi.NotFound(httpapi.CodeRepoNotFound, "repo not found", map[string]any{"reason": "repo_not_found"})
	}
	if errors.Is(err, db.ErrRepositoryIdentityChanged) {
		return httpapi.NotFound(httpapi.CodeRepoNotFound, "repo route changed", map[string]any{"reason": "repo_not_found"})
	}
	if errors.Is(err, errRepoBrowserCloneUnavailable) {
		return httpapi.NotFound(httpapi.CodeNotFound, "repo browser clone unavailable", map[string]any{"reason": "clone_unavailable"})
	}
	if errors.Is(err, gitclone.ErrCredentialUnavailable) {
		return httpapi.GitCredentialUnavailable("", "", "")
	}
	if errors.Is(err, errRepoBrowserMutableAssetRef) {
		return httpapi.BadRequest(httpapi.CodeBadRequest, err.Error(), map[string]any{"reason": "mutable_ref_not_allowed"})
	}
	if errors.Is(err, gitclone.ErrUnsafePath) {
		return httpapi.BadRequest(httpapi.CodeBadRequest, err.Error(), map[string]any{"reason": "unsafe_path"})
	}
	if errors.Is(err, gitclone.ErrTooManyPaths) {
		return httpapi.BadRequest(httpapi.CodeBadRequest, err.Error(), map[string]any{"reason": "too_many_paths"})
	}
	if errors.Is(err, gitclone.ErrTooLarge) || errors.Is(err, gitclone.ErrTooLargeAsset) {
		return httpapi.NewProblem(http.StatusRequestEntityTooLarge, httpapi.CodeBadRequest, err.Error(), map[string]any{"reason": "too_large"})
	}
	if errors.Is(err, gitclone.ErrInvalidHistoryOffset) {
		return httpapi.BadRequest(httpapi.CodeBadRequest, err.Error(), map[string]any{"reason": "invalid_history_offset"})
	}
	if errors.Is(err, gitclone.ErrGitLFSAsset) {
		return httpapi.NewProblem(http.StatusUnsupportedMediaType, httpapi.CodeBadRequest, err.Error(), map[string]any{"reason": "git_lfs"})
	}
	if errors.Is(err, gitclone.ErrUnsupportedAsset) {
		return httpapi.NewProblem(http.StatusUnsupportedMediaType, httpapi.CodeBadRequest, err.Error(), map[string]any{"reason": "unsupported_asset"})
	}
	if errors.Is(err, gitclone.ErrCommitOutOfScope) {
		return httpapi.NotFound(httpapi.CodeNotFound, err.Error(), map[string]any{"reason": "commit_out_of_scope"})
	}
	if errors.Is(err, gitclone.ErrNotFound) {
		return httpapi.NotFound(httpapi.CodeNotFound, err.Error(), map[string]any{"reason": "not_found"})
	}
	if errors.Is(err, httpapi.ErrPlatformHostRequired) || errors.Is(err, httpapi.ErrUnsupportedPlatform) {
		return httpapi.BadRequest(httpapi.CodeBadRequest, err.Error(), nil)
	}
	return httpapi.Internal(err.Error())
}

func strconvFormatInt(v int64) string {
	return strconv.FormatInt(v, 10)
}
