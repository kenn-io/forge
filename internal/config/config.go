package config

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
	"uuid"

	"github.com/BurntSushi/toml"
	"go.kenn.io/forge/internal/secretfile"
	"go.kenn.io/kit/atomicfile"
	"go.kenn.io/kit/embedconfig"
	"go.kenn.io/kit/secretref"

	"go.kenn.io/forge/internal/federation"
	"go.kenn.io/forge/internal/procutil"
	"go.kenn.io/forge/internal/tokenauth"
	platformpkg "go.kenn.io/forge/platform"
)

const (
	defaultGitHubTokenEnv                  = "KENN_FORGE_GITHUB_TOKEN"
	defaultForgejoTokenEnv                 = "KENN_FORGE_FORGEJO_TOKEN"
	defaultGiteaTokenEnv                   = "KENN_FORGE_GITEA_TOKEN"
	defaultSyncInterval                    = "5m"
	defaultActivePRRefreshInterval         = "2m"
	defaultActivePRHotWindow               = "0s"
	defaultActivePRWarmRefreshInterval     = "10m"
	defaultActivePRWindow                  = "4h"
	defaultNotificationSyncInterval        = "1h"
	defaultNotificationPropagationInterval = "1m"
	defaultHost                            = "127.0.0.1"
	defaultPort                            = 8091
	defaultViewMode                        = "threaded"
	defaultTimeRange                       = "7d"
	defaultBasePath                        = "/"
	defaultSyncBudgetPerHour               = 500
	defaultGitHubSyncBudgetPerHour         = 2500 // half of what GitHub grants a user
	defaultBranchActivityRetentionDays     = 90
	defaultBranchActivityMaxCommits        = 5000
	DefaultInitialTimelineEntryLimit       = 50
	MinInitialTimelineEntryLimit           = 10
	MaxInitialTimelineEntryLimit           = 250
	defaultPlatform                        = "github"
	defaultPlatformHost                    = platformpkg.DefaultGitHubHost
	defaultSSEBufferSize                   = 256
	defaultMCPDiffCacheMB                  = 128
	minSSEBufferSize                       = 16
	maxSSEBufferSize                       = 16384
)

// Bounds for sync_budget_per_hour. The maximum matches the largest hourly REST
// quota GitHub grants one identity (an Enterprise Cloud App installation); a
// higher local ceiling could never bind before the provider quota does.
const (
	MinSyncBudgetPerHour = 50
	MaxSyncBudgetPerHour = 15000
)

func githubAppRole(app GitHubAppConfig) string {
	role := strings.ToLower(strings.TrimSpace(app.Role))
	if role == "" {
		return GitHubAppRoleSync
	}
	return role
}

const (
	// GitHubAppRoleSync is the default GitHub App role for ordinary sync and
	// user-facing reads.
	GitHubAppRoleSync = "sync"
	// GitHubAppRoleArchive reserves an installation for historical archive
	// work. Archive requests use this App's independent GitHub quota.
	GitHubAppRoleArchive = "archive"
)

const (
	// IssueWorkspaceBranchStyleSlug appends a slug derived from the
	// issue title onto kenn-forge/issue-<n>, producing recognizable
	// branch names that match common GitHub workflow conventions.
	IssueWorkspaceBranchStyleSlug = "slug"
	// IssueWorkspaceBranchStyleBare keeps the original
	// kenn-forge/issue-<n> form with no title slug appended.
	IssueWorkspaceBranchStyleBare = "bare"

	defaultIssueWorkspaceBranchStyle = IssueWorkspaceBranchStyleSlug
)

type Repo struct {
	Owner        string `toml:"owner" json:"owner"`
	Name         string `toml:"name" json:"name"`
	RepoPath     string `toml:"repo_path,omitempty" json:"repo_path,omitempty"`
	Platform     string `toml:"platform,omitempty" json:"platform,omitempty"`
	PlatformHost string `toml:"platform_host,omitempty" json:"platform_host,omitempty"`
	// PlatformRepoID, BitbucketRepositoryUUID, and TangledRepositoryDID are the file encoding of
	// the entry's pinned repository key; read and write them only through
	// RepositoryKey and SetRepositoryKey.
	PlatformRepoID          int64  `toml:"platform_repo_id,omitempty" json:"platform_repo_id,omitempty"`
	BitbucketRepositoryUUID string `toml:"bitbucket_repository_uuid,omitempty" json:"bitbucket_repository_uuid,omitempty"`
	TangledRepositoryDID    string `toml:"tangled_repository_did,omitempty" json:"tangled_repository_did,omitempty"`
	TokenEnv                string `toml:"token_env,omitempty" json:"token_env,omitempty"`
	TokenFile               string `toml:"token_file,omitempty" json:"token_file,omitempty"`
	WorktreeBasePath        string `toml:"worktree_base_path,omitempty" json:"worktree_base_path,omitempty"`
}

type KataProjectRepoMapping struct {
	DaemonID     string `toml:"daemon_id,omitempty" json:"daemon_id,omitempty"`
	ProjectUID   string `toml:"project_uid" json:"project_uid"`
	Provider     string `toml:"provider" json:"provider"`
	PlatformHost string `toml:"platform_host" json:"platform_host"`
	RepoPath     string `toml:"repo_path" json:"repo_path"`
}

// RepoPreset is a named repository scope shown by the global repository
// selector. Global is a built-in UI scope and is never persisted here.
type RepoPreset struct {
	Name  string                 `toml:"name" json:"name"`
	Repos []RepoPresetRepository `toml:"repos" json:"repos" nullable:"false"`
}

// RepoPresetRepository stores provider-verified identity alongside the
// last-known route used for display.
//
// PlatformRepoID, BitbucketRepositoryUUID, and TangledRepositoryDID are the file encoding of the
// member's repository key; read and write them only through RepositoryKey
// and SetRepositoryKey.
type RepoPresetRepository struct {
	Provider                string `toml:"provider" json:"provider"`
	PlatformHost            string `toml:"platform_host" json:"platform_host"`
	PlatformRepoID          int64  `toml:"platform_repo_id" json:"platform_repo_id"`
	BitbucketRepositoryUUID string `toml:"bitbucket_repository_uuid,omitempty" json:"bitbucket_repository_uuid,omitempty"`
	TangledRepositoryDID    string `toml:"tangled_repository_did,omitempty" json:"tangled_repository_did,omitempty"`
	RepoPath                string `toml:"repo_path" json:"repo_path"`
}

// RepositoryKey returns the member's repository key. Load validation
// guarantees it decodes.
func (r *RepoPresetRepository) RepositoryKey() platformpkg.RepositoryKey {
	key, _ := repositoryKeyFromConfig(r.PlatformRepoID, r.BitbucketRepositoryUUID, r.TangledRepositoryDID)
	return key
}

// SetRepositoryKey stores key in the member's file encoding.
func (r *RepoPresetRepository) SetRepositoryKey(key platformpkg.RepositoryKey) {
	r.PlatformRepoID, r.BitbucketRepositoryUUID, r.TangledRepositoryDID = repositoryKeyToConfig(key)
}

// RepositoryKey returns the entry's pinned repository key, zero when the
// entry pins none. Load validation guarantees it decodes.
func (r *Repo) RepositoryKey() platformpkg.RepositoryKey {
	key, _ := repositoryKeyFromConfig(r.PlatformRepoID, r.BitbucketRepositoryUUID, r.TangledRepositoryDID)
	return key
}

// SetRepositoryKey stores key in the entry's file encoding.
func (r *Repo) SetRepositoryKey(key platformpkg.RepositoryKey) {
	r.PlatformRepoID, r.BitbucketRepositoryUUID, r.TangledRepositoryDID = repositoryKeyToConfig(key)
}

// repositoryKeyFromConfig decodes an entry's key fields, naming the field to
// fix in each error.
func repositoryKeyFromConfig(id int64, repositoryUUID, repositoryDID string) (platformpkg.RepositoryKey, error) {
	if id < 0 {
		return platformpkg.RepositoryKey{}, errors.New(
			"platform_repo_id must be the provider's positive integer repository ID",
		)
	}
	parsed, err := platformpkg.ParseRepositoryUUID(repositoryUUID)
	if err != nil {
		return platformpkg.RepositoryKey{}, fmt.Errorf("bitbucket_repository_uuid: %w", err)
	}
	if id > 0 && parsed != uuid.Nil() {
		return platformpkg.RepositoryKey{}, errors.New(
			"set platform_repo_id or bitbucket_repository_uuid, not both",
		)
	}
	didKey, err := platformpkg.ParseRepositoryDID(repositoryDID)
	if err != nil {
		return platformpkg.RepositoryKey{}, fmt.Errorf("tangled_repository_did: %w", err)
	}
	if !didKey.IsZero() && (id > 0 || parsed != uuid.Nil()) {
		return platformpkg.RepositoryKey{}, errors.New(
			"set tangled_repository_did without platform_repo_id or bitbucket_repository_uuid",
		)
	}
	return platformpkg.RepositoryKeyFromWire(id, parsed, repositoryDID)
}

func repositoryKeyToConfig(key platformpkg.RepositoryKey) (int64, string, string) {
	id, repositoryUUID, repositoryDID := key.Wire()
	if repositoryUUID == uuid.Nil() {
		return id, "", repositoryDID
	}
	return id, repositoryUUID.String(), repositoryDID
}

func cloneRepoPresets(presets []RepoPreset) []RepoPreset {
	if presets == nil {
		return nil
	}
	out := slices.Clone(presets)
	for i := range out {
		out[i].Repos = slices.Clone(out[i].Repos)
	}
	return out
}

func normalizeRepoPresets(presets []RepoPreset) error {
	seenNames := make(map[string]struct{}, len(presets))
	for i := range presets {
		preset := &presets[i]
		preset.Name = strings.TrimSpace(preset.Name)
		if preset.Name == "" {
			return fmt.Errorf("repo_presets[%d]: name is required", i)
		}
		nameKey := strings.ToLower(preset.Name)
		if nameKey == "global" {
			return fmt.Errorf("repo_presets[%d]: name %q is reserved", i, preset.Name)
		}
		if _, ok := seenNames[nameKey]; ok {
			return fmt.Errorf("config: duplicate repo preset name %q", preset.Name)
		}
		seenNames[nameKey] = struct{}{}

		repos := make([]RepoPresetRepository, 0, len(preset.Repos))
		seenRepos := make(map[string]struct{}, len(preset.Repos))
		for j, raw := range preset.Repos {
			providerPart := strings.TrimSpace(raw.Provider)
			if providerPart == "" || providerPart != strings.ToLower(providerPart) {
				return fmt.Errorf(
					"repo_presets[%d].repos[%d]: repository identity must use a canonical provider", i, j,
				)
			}
			provider, err := normalizePlatform(providerPart)
			if err != nil {
				return fmt.Errorf("repo_presets[%d].repos[%d]: %w", i, j, err)
			}
			if _, ok := platformpkg.MetadataFor(platformpkg.Kind(provider)); !ok {
				return fmt.Errorf(
					"repo_presets[%d].repos[%d]: unsupported provider %q", i, j, provider,
				)
			}
			host := strings.TrimSpace(raw.PlatformHost)
			repoPath := cleanPath(strings.TrimSpace(raw.RepoPath))
			// A negative ID is no key at all; the required-key check below
			// reports it. Other decode errors name their own field.
			key := platformpkg.RepositoryKey{}
			if raw.PlatformRepoID >= 0 {
				if key, err = repositoryKeyFromConfig(raw.PlatformRepoID, raw.BitbucketRepositoryUUID, raw.TangledRepositoryDID); err != nil {
					return fmt.Errorf("repo_presets[%d].repos[%d]: %w", i, j, err)
				}
			}
			host, err = normalizePlatformHost(provider, host)
			if err != nil {
				return fmt.Errorf("repo_presets[%d].repos[%d]: %w", i, j, err)
			}
			repoPath = cleanPath(strings.TrimSpace(repoPath))
			if platformpkg.AllowsNestedOwner(platformpkg.Kind(provider)) {
				_, _, err = splitGitLabPath(repoPath, repoPath)
			} else {
				_, _, err = splitGitHubPath(repoPath, repoPath)
			}
			if err != nil {
				return fmt.Errorf(
					"repo_presets[%d].repos[%d]: repository identity must be provider|platform_host/repo_path", i, j,
				)
			}
			if !(platformpkg.RepositoryIdentity{Provider: provider, PlatformHost: host, Key: key}).Valid() {
				field := "platform_repo_id"
				if platformpkg.IsBitbucketCloud(provider, host) {
					field = "bitbucket_repository_uuid"
				} else if platformpkg.IsTangled(provider) {
					field = "tangled_repository_did"
				}
				return fmt.Errorf("repo_presets[%d].repos[%d]: %s is required", i, j, field)
			}
			canonical := provider + "|" + host + "|" + key.String()
			if _, exists := seenRepos[canonical]; exists {
				continue
			}
			seenRepos[canonical] = struct{}{}
			member := RepoPresetRepository{
				Provider: provider, PlatformHost: host, RepoPath: repoPath,
			}
			member.SetRepositoryKey(key)
			repos = append(repos, member)
		}
		if len(repos) == 0 {
			return fmt.Errorf("repo_presets[%d]: at least one repository is required", i)
		}
		preset.Repos = repos
	}
	return nil
}

// PinnedFilter stores a reusable search query token or expression shown as a
// quick-toggle chip across list views.
type PinnedFilter struct {
	Query string `toml:"query" json:"query"`
	Label string `toml:"label,omitempty" json:"label,omitempty"`
}

func normalizePinnedFilters(filters []PinnedFilter) error {
	seenQueries := make(map[string]struct{}, len(filters))
	for i := range filters {
		filter := &filters[i]
		filter.Query = strings.TrimSpace(filter.Query)
		filter.Label = strings.TrimSpace(filter.Label)
		if filter.Query == "" {
			return fmt.Errorf("pinned_filters[%d]: query is required", i)
		}
		if err := validatePinnedFilterQuery(filter.Query); err != nil {
			return fmt.Errorf("pinned_filters[%d]: %w", i, err)
		}
		key := strings.ToLower(filter.Query)
		if _, ok := seenQueries[key]; ok {
			return fmt.Errorf("config: duplicate pinned filter query %q", filter.Query)
		}
		seenQueries[key] = struct{}{}
	}
	return nil
}

// validatePinnedFilterQuery rejects unclosed quotes and trailing negation
// operators that would absorb or negate subsequent search terms when combined.
func validatePinnedFilterQuery(query string) error {
	var quote rune
	var b strings.Builder
	var quoted, bang, negateNext bool
	flush := func() {
		text := b.String()
		if !quoted && (text == "NOT" && !bang || text == "" && bang) {
			negateNext = true
		} else if text != "" {
			negateNext = false
		}
		b.Reset()
		quoted, bang = false, false
	}
	for _, r := range query {
		atStart := b.Len() == 0 && !quoted
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
				continue
			}
			b.WriteRune(r)
		case r == '!' && atStart && !bang:
			bang = true
		case (r == '"' || r == '\'') && atStart:
			quote = r
			quoted = true
		case unicode.IsSpace(r) || r == '\ufeff':
			flush()
		default:
			b.WriteRune(r)
		}
	}
	if quote != 0 {
		return fmt.Errorf("query %q has an unclosed quote", query)
	}
	flush()
	if negateNext {
		return fmt.Errorf("query %q ends with an incomplete negation", query)
	}
	return nil
}

// DocFolder names a markdown folder registered for docs mode. Path
// normalization and existence checks are handled by the docs registry
// when the folder is used or edited.
type DocFolder struct {
	ID     string `toml:"id" json:"id"`
	Name   string `toml:"name" json:"name"`
	Path   string `toml:"path" json:"path"`
	Daemon string `toml:"daemon,omitempty" json:"daemon,omitempty"`
}

type PlatformConfig struct {
	Type          string `toml:"type" json:"type"`
	Host          string `toml:"host" json:"host"`
	BaseURL       string `toml:"base_url,omitempty" json:"base_url,omitempty"`
	AllowInsecure bool   `toml:"allow_insecure,omitempty" json:"allow_insecure,omitempty"`
	TokenEnv      string `toml:"token_env,omitempty" json:"token_env,omitempty"`
	TokenFile     string `toml:"token_file,omitempty" json:"token_file,omitempty"`
}

// AccountConnectable reports whether the window can connect this provider host.
func AccountConnectable(kind, host string) bool {
	switch kind {
	case "github":
		return strings.EqualFold(host, "github.com")
	case "gitlab", "forgejo", "gitea":
		return host != ""
	default:
		return false
	}
}

// SetPlatformTokenFile records the credential source for a provider host.
func (c *Config) SetPlatformTokenFile(kind, host, path string) {
	for i := range c.Platforms {
		p := &c.Platforms[i]
		if p.Type == kind && strings.EqualFold(p.Host, host) {
			p.TokenEnv = ""
			p.TokenFile = path
			return
		}
	}
	c.Platforms = append(c.Platforms, PlatformConfig{Type: kind, Host: host, TokenFile: path})
}

// SetGitHubOwnerTokenFile records the token file for one github.com owner.
func (c *Config) SetGitHubOwnerTokenFile(owner, path string) {
	for i := range c.GitHubOwnerTokens {
		item := &c.GitHubOwnerTokens[i]
		if (item.Host == "" || strings.EqualFold(item.Host, "github.com")) && strings.EqualFold(item.Owner, owner) {
			item.TokenEnv = ""
			item.TokenFile = path
			return
		}
	}
	c.GitHubOwnerTokens = append(c.GitHubOwnerTokens, GitHubOwnerTokenConfig{Host: "github.com", Owner: owner, TokenFile: path})
}

// ExactGitHubOwner reports whether owner names one GitHub owner rather than a
// repository path or a pattern.
func ExactGitHubOwner(owner string) bool {
	return owner != "" && !strings.Contains(owner, "/") && !strings.ContainsAny(owner, "*?[")
}

// GitHubOwnerTokenConfig maps one exact GitHub resource owner to a PAT
// source. The host defaults to github.com during validation.
type GitHubOwnerTokenConfig struct {
	Host      string `toml:"host,omitempty" json:"host,omitempty"`
	Owner     string `toml:"owner" json:"owner"`
	TokenEnv  string `toml:"token_env,omitempty" json:"token_env,omitempty"`
	TokenFile string `toml:"token_file,omitempty" json:"token_file,omitempty"`
}

// GitHubAppConfig registers a GitHub App created by the
// kenn-forge github-app command. Installation tokens minted from the app's
// private key carry their own rate-limit budget, taking sync traffic
// off the host's PAT.
//
// Scope decision: one sync app and one archive app may serve each GitHub host
// and installation account. An installation token only reaches repos the
// installation covers. "All repositories" installations build owner routes;
// "Only select repositories" installations build exact routes for the recorded
// selected set, while uncovered repos fall through to the owner or host PAT
// chain. An entry without an installation_id is dormant and the PAT chain
// stays in effect.
type GitHubAppConfig struct {
	Host string `toml:"host" json:"host"`
	// Role selects which Forge workload uses this App. Empty values retain
	// the normal sync role for backwards-compatible configuration files.
	Role           string `toml:"role,omitempty" json:"role,omitempty"`
	AppID          int64  `toml:"app_id" json:"app_id"`
	Slug           string `toml:"slug,omitempty" json:"slug,omitempty"`
	Owner          string `toml:"owner,omitempty" json:"owner,omitempty"`
	OwnerType      string `toml:"owner_type,omitempty" json:"owner_type,omitempty"`
	PrivateKeyPath string `toml:"private_key_path,omitempty" json:"private_key_path"`
	// PrivateKeyCredential names the systemd credential that holds the key.
	// Set it or PrivateKeyPath, not both.
	PrivateKeyCredential string `toml:"private_key_credential,omitempty" json:"private_key_credential,omitempty"`
	InstallationID       int64  `toml:"installation_id,omitempty" json:"installation_id,omitempty"`
	InstallationAccount  string `toml:"installation_account,omitempty" json:"installation_account,omitempty"`
	// RepositorySelection records whether the installation covers
	// "all" repositories of the account or only "selected" ones, as
	// reported by GitHub when the CLI recorded the installation.
	RepositorySelection string `toml:"repository_selection,omitempty" json:"repository_selection,omitempty"`
	// SelectedRepos lists the full names (owner/name) an "Only select
	// repositories" installation could reach when the CLI recorded it.
	// This is a startup routing snapshot: kenn-forge does not detect selection
	// changes made on GitHub afterwards. Narrowed access can surface as sync
	// 404s, while newly granted repositories keep using PAT fallback. Re-run
	// "kenn-forge github-app install" and restart kenn-forge to load either
	// change into the bounded route table.
	SelectedRepos []string `toml:"selected_repos,omitempty" json:"selected_repos,omitempty"`
}

// PrivateKey names the file or systemd credential that holds the App key.
func (a GitHubAppConfig) PrivateKey() secretref.Ref {
	return secretref.Ref{File: a.PrivateKeyPath, Credential: a.PrivateKeyCredential}
}

func (r *Repo) FullName() string {
	return r.Owner + "/" + r.Name
}

func (r *Repo) HasNameGlob() bool {
	return strings.ContainsAny(r.Name, "*?[")
}

// PlatformHostOrDefault returns the configured platform host,
// defaulting to the provider's public host when empty.
func (r *Repo) PlatformHostOrDefault() string {
	if r.PlatformHost == "" {
		if host, ok := platformpkg.DefaultHost(platformpkg.Kind(r.PlatformOrDefault())); ok {
			return host
		}
		return defaultPlatformHost
	}
	return r.PlatformHost
}

func (r *Repo) PlatformOrDefault() string {
	if r.Platform == "" {
		return defaultPlatform
	}
	return r.Platform
}

// ResolveToken returns the token for this repo. When TokenEnv is
// set, it reads from that env var. Falls back to globalToken if
// the env var is empty or TokenEnv is not set.
func (r *Repo) ResolveToken(globalToken string) string {
	if r.TokenEnv != "" {
		if tok := os.Getenv(r.TokenEnv); tok != "" {
			return tok
		}
	}
	return globalToken
}

// normalize cleans up a Repo entry, extracting platform, host,
// owner, and name from provider URLs or SSH addresses if the user
// pasted one into either field. It also strips a trailing .git suffix.
func (r *Repo) normalize(defaultGitHubHost string) error {
	hadPlatformHost := strings.TrimSpace(r.PlatformHost) != ""
	platform, err := normalizePlatform(r.Platform)
	if err != nil {
		return err
	}
	r.Platform = platform
	// Extract owner and name from URLs or SSH addresses pasted into either field.
	for i, raw := range []string{r.Owner, r.Name} {
		var ownerHost *string
		if i == 0 && r.Platform == string(platformpkg.KindGitLab) && (hadPlatformHost || strings.TrimSpace(r.Name) != "") {
			ownerHost = &r.PlatformHost
		}
		ref, err := parseRepoRef(raw, r.Platform, ownerHost)
		if err != nil {
			return err
		}
		if ref.owner != "" {
			r.Platform = ref.platform
			if !hadPlatformHost {
				r.PlatformHost = ref.host
				hadPlatformHost = true
			}
			r.Owner = ref.owner
			r.Name = ref.name
			r.RepoPath = ref.owner + "/" + ref.name
			break
		}
	}

	r.RepoPath = cleanPath(strings.TrimSpace(r.RepoPath))
	if r.RepoPath != "" && (strings.TrimSpace(r.Owner) == "" || strings.TrimSpace(r.Name) == "") {
		if platformpkg.AllowsNestedOwner(platformpkg.Kind(r.Platform)) {
			owner, name, err := splitGitLabPath("repo_path", r.RepoPath)
			if err != nil {
				return err
			}
			r.Owner = owner
			r.Name = name
		} else {
			owner, name, err := splitGitHubPath("repo_path", r.RepoPath)
			if err != nil {
				return err
			}
			r.Owner = owner
			r.Name = name
		}
	}
	r.Name = strings.TrimSuffix(r.Name, ".git")
	if r.Owner == "" || r.Name == "" {
		return errors.New("must have owner and name")
	}
	key, err := repositoryKeyFromConfig(r.PlatformRepoID, r.BitbucketRepositoryUUID, r.TangledRepositoryDID)
	if err != nil {
		return err
	}
	r.SetRepositoryKey(key)
	r.WorktreeBasePath = strings.TrimSpace(r.WorktreeBasePath)
	if r.WorktreeBasePath != "" && r.HasNameGlob() {
		return errors.New("worktree_base_path is only supported for exact repositories")
	}
	if platformpkg.LowercaseRepoNames(platformpkg.Kind(r.Platform)) {
		r.Owner = strings.ToLower(r.Owner)
		r.Name = strings.ToLower(r.Name)
		if r.RepoPath != "" {
			r.RepoPath = strings.ToLower(r.RepoPath)
		}
	}
	r.PlatformHost, err = normalizePlatformHost(r.Platform, r.PlatformHost)
	if err != nil {
		return err
	}
	if r.Platform == defaultPlatform && !hadPlatformHost {
		r.PlatformHost = defaultGitHubHost
	}
	if r.Platform == defaultPlatform &&
		r.PlatformHost == defaultPlatformHost &&
		defaultGitHubHost == defaultPlatformHost &&
		!hadPlatformHost {
		r.PlatformHost = ""
	}
	return nil
}

func (r *Repo) ownerHasGlob() bool {
	return strings.ContainsAny(r.Owner, "*?[")
}

// nameHasGlob reports whether the entry names a pattern rather than one
// repository. A pattern's members are discovered at runtime, so its own
// credential route is a discovery aid rather than the credential that serves
// any particular repository.
func (r *Repo) nameHasGlob() bool {
	return strings.ContainsAny(r.Name, "*?[")
}

type parsedRepoRef struct {
	platform string
	host     string
	owner    string
	name     string
}

func parseRepoRef(raw, configuredPlatform string, ownerHost *string) (parsedRepoRef, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return parsedRepoRef{}, nil
	}

	platform, err := normalizePlatform(configuredPlatform)
	if err != nil {
		return parsedRepoRef{}, err
	}

	var host, path string
	switch {
	case strings.HasPrefix(raw, "ssh://"):
		u, err := url.Parse(raw)
		if err != nil {
			return parsedRepoRef{}, fmt.Errorf("invalid SSH URI %q: %w", raw, err)
		}
		host = strings.ToLower(u.Hostname())
		path = strings.TrimPrefix(u.Path, "/")
	case strings.HasPrefix(raw, "http://") ||
		strings.HasPrefix(raw, "https://"):
		u, err := url.Parse(raw)
		if err != nil {
			return parsedRepoRef{}, fmt.Errorf("invalid repository URL %q: %w", raw, err)
		}
		host = strings.ToLower(u.Host)
		path = strings.TrimPrefix(u.Path, "/")
	default:
		if m := scpRepoRe.FindStringSubmatch(raw); m != nil {
			host = strings.ToLower(m[1])
			path = m[2]
		} else if m := bareHostRepoRe.FindStringSubmatch(raw); m != nil {
			// A dotted GitLab group can look like a host in a pasted path.
			if ownerHost != nil && !strings.Contains(m[1], ":") {
				expected, err := normalizePlatformHost(platform, *ownerHost)
				if err != nil {
					return parsedRepoRef{}, err
				}
				if !strings.EqualFold(hostNameForMatch(m[1]), hostNameForMatch(expected)) {
					return parsedRepoRef{}, nil
				}
			}
			host = strings.ToLower(m[1])
			path = m[2]
		} else {
			return parsedRepoRef{}, nil
		}
	}

	if host == "" {
		return parsedRepoRef{}, nil
	}
	refPlatform, ok := platformForRepoRefHost(host, platform)
	if !ok {
		return parsedRepoRef{}, nil
	}

	path = cleanPath(path)
	if refPlatform == string(platformpkg.KindBitbucket) && normalizePublicHost(host) != platformpkg.DefaultBitbucketHost &&
		(strings.HasPrefix(raw, "https://") || strings.HasPrefix(raw, "http://")) {
		parts := strings.SplitN(path, "/", 5)
		if len(parts) >= 3 && parts[2] == "repos" && (parts[0] == "projects" || parts[0] == "users") {
			if parts[1] == "" {
				field := "project key"
				if parts[0] == "users" {
					field = "username"
				}
				return parsedRepoRef{}, fmt.Errorf("incomplete Bitbucket URL %q: missing %s", raw, field)
			}
			if len(parts) < 4 || parts[3] == "" {
				return parsedRepoRef{}, fmt.Errorf("incomplete Bitbucket URL %q: missing repository slug", raw)
			}
			path = parts[1] + "/" + parts[3]
			if parts[0] == "users" {
				path = "~" + path
			}
		} else {
			path = strings.TrimPrefix(path, "scm/")
		}
	}
	if platformpkg.AllowsNestedOwner(platformpkg.Kind(refPlatform)) {
		owner, name, err := splitGitLabPath(raw, path)
		if err != nil {
			return parsedRepoRef{}, err
		}
		return parsedRepoRef{
			platform: refPlatform,
			host:     normalizePublicHost(host),
			owner:    owner,
			name:     name,
		}, nil
	}
	{
		owner, name, err := splitGitHubPath(raw, path)
		if err != nil {
			return parsedRepoRef{}, err
		}
		return parsedRepoRef{
			platform: refPlatform,
			host:     normalizePublicHost(host),
			owner:    owner,
			name:     name,
		}, nil
	}
}

func splitGitHubPath(raw, path string) (string, string, error) {
	parts := strings.SplitN(path, "/", 3)
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return "", "", fmt.Errorf(
			"incomplete GitHub reference %q: expected owner/repo", raw,
		)
	}
	return parts[0], parts[1], nil
}

func splitGitLabPath(raw, path string) (string, string, error) {
	parts := stripGitLabWebUISuffix(strings.Split(path, "/"))
	if len(parts) < 2 || parts[0] == "" || parts[len(parts)-1] == "" {
		return "", "", fmt.Errorf(
			"incomplete GitLab reference %q: expected namespace/repo", raw,
		)
	}
	// GitLab reserves the top-level path "groups" for group pages.
	if strings.EqualFold(parts[0], "groups") {
		return "", "", fmt.Errorf("GitLab group page %q is not a project", path)
	}
	return strings.Join(parts[:len(parts)-1], "/"), parts[len(parts)-1], nil
}

func stripGitLabWebUISuffix(parts []string) []string {
	if i := slices.Index(parts, "-"); i >= 0 {
		return parts[:i]
	}
	return parts
}

func platformForRepoRefHost(host, configuredPlatform string) (string, bool) {
	host = normalizePublicHost(host)
	matchHost := hostNameForMatch(host)
	if configuredPlatform != defaultPlatform {
		return configuredPlatform, true
	}
	if matchHost == defaultPlatformHost {
		return defaultPlatform, true
	}
	if matchHost == platformpkg.DefaultForgejoHost {
		return string(platformpkg.KindForgejo), true
	}
	if matchHost == platformpkg.DefaultBitbucketHost {
		return string(platformpkg.KindBitbucket), true
	}
	if matchHost == platformpkg.DefaultGiteaHost {
		return string(platformpkg.KindGitea), true
	}
	if matchHost == platformpkg.DefaultTangledHost {
		return string(platformpkg.KindTangled), true
	}
	return "", false
}

func hostNameForMatch(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		return h
	}
	return strings.Trim(host, "[]")
}

func normalizePublicHost(host string) string {
	host = strings.ToLower(strings.TrimSpace(host))
	if before, ok := strings.CutSuffix(host, ":443"); ok {
		return before
	}
	return host
}

func normalizePlatform(raw string) (string, error) {
	kind, err := platformpkg.NormalizeKind(raw)
	if err != nil {
		return "", err
	}
	return string(kind), nil
}

// NormalizePlatformHost normalizes a configured provider host and rejects
// URL authority forms that could redirect provider tokens through userinfo or
// malformed host parsing.
func NormalizePlatformHost(platform, raw string) (string, error) {
	return normalizePlatformHost(platform, raw)
}

func normalizePlatformHost(platform, raw string) (string, error) {
	platform, err := normalizePlatform(platform)
	if err != nil {
		return "", err
	}
	host := strings.ToLower(strings.TrimSpace(raw))
	if host == "" {
		if defaultHost, ok := platformpkg.DefaultHost(platformpkg.Kind(platform)); ok {
			return defaultHost, nil
		}
		return "", fmt.Errorf("platform_host is required for platform %q", platform)
	}
	if strings.HasPrefix(host, "http://") || strings.HasPrefix(host, "https://") {
		u, err := url.Parse(host)
		if err != nil {
			return "", fmt.Errorf("invalid_repo_ref: invalid platform_host %q: %w", raw, err)
		}
		if u.User != nil {
			return "", fmt.Errorf("invalid_repo_ref: platform_host %q must not include userinfo", raw)
		}
		if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
			return "", fmt.Errorf(
				"invalid_repo_ref: platform_host %q must be a host; subpath installs are not supported",
				raw,
			)
		}
		host = u.Host
	} else {
		host = strings.TrimRight(host, "/")
		if strings.Contains(host, "/") {
			return "", fmt.Errorf(
				"invalid_repo_ref: platform_host %q must be a host; subpath installs are not supported",
				raw,
			)
		}
	}
	host, err = normalizePlatformHostAuthority(raw, host)
	if err != nil {
		return "", err
	}
	if platformpkg.IsTangled(platform) && host != platformpkg.DefaultTangledHost {
		return "", fmt.Errorf("platform_host %q is not supported for Tangled; use %q", raw, platformpkg.DefaultTangledHost)
	}
	return host, nil
}

func normalizePlatformHostAuthority(raw, host string) (string, error) {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		return "", fmt.Errorf("invalid_repo_ref: platform_host %q is empty", raw)
	}
	if strings.Contains(host, "@") {
		return "", fmt.Errorf("invalid_repo_ref: platform_host %q must not include userinfo", raw)
	}
	if strings.ContainsFunc(host, func(r rune) bool {
		return unicode.IsControl(r) || unicode.IsSpace(r)
	}) {
		return "", fmt.Errorf("invalid_repo_ref: platform_host %q contains invalid characters", raw)
	}
	if err := validatePlatformHostPort(raw, host); err != nil {
		return "", err
	}

	parsed, err := url.Parse("//" + host)
	if err != nil {
		return "", fmt.Errorf("invalid_repo_ref: invalid platform_host %q: %w", raw, err)
	}
	if parsed.User != nil || parsed.Hostname() == "" || parsed.Path != "" {
		return "", fmt.Errorf("invalid_repo_ref: platform_host %q must be a host", raw)
	}
	return normalizePublicHost(host), nil
}

func validatePlatformHostPort(raw, host string) error {
	if strings.HasPrefix(host, "[") {
		closing := strings.LastIndex(host, "]")
		if closing == -1 {
			return fmt.Errorf("invalid_repo_ref: invalid platform_host %q", raw)
		}
		if closing == len(host)-1 {
			return nil
		}
		if host[closing+1] != ':' {
			return fmt.Errorf("invalid_repo_ref: invalid platform_host %q", raw)
		}
		return validatePlatformHostPortNumber(raw, host[closing+2:])
	}

	colonCount := strings.Count(host, ":")
	switch colonCount {
	case 0:
		return nil
	case 1:
		_, port, _ := strings.Cut(host, ":")
		return validatePlatformHostPortNumber(raw, port)
	default:
		return fmt.Errorf("invalid_repo_ref: platform_host %q must bracket IPv6 literals", raw)
	}
}

func validatePlatformHostPortNumber(raw, port string) error {
	if port == "" {
		return fmt.Errorf("invalid_repo_ref: platform_host %q has an empty port", raw)
	}
	for _, r := range port {
		if r < '0' || r > '9' {
			return fmt.Errorf("invalid_repo_ref: platform_host %q has a non-numeric port", raw)
		}
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber > 65535 {
		return fmt.Errorf("invalid_repo_ref: platform_host %q has an invalid port", raw)
	}
	return nil
}

// cleanPath strips query strings, fragments, trailing slashes,
// and an optional .git suffix from a GitHub ref path.
func cleanPath(path string) string {
	if idx := strings.IndexAny(path, "?#"); idx != -1 {
		path = path[:idx]
	}
	path = strings.TrimRight(path, "/")
	path = strings.TrimSuffix(path, ".git")
	return path
}

type Activity struct {
	ViewMode                       string   `toml:"view_mode" json:"view_mode" enum:"flat,threaded"`
	TimeRange                      string   `toml:"time_range" json:"time_range" enum:"24h,7d,30d,90d"`
	HideClosed                     bool     `toml:"hide_closed" json:"hide_closed"`
	HideBots                       bool     `toml:"hide_bots" json:"hide_bots"`
	HideDrafts                     bool     `toml:"hide_drafts" json:"hide_drafts"`
	HideMergeQueued                bool     `toml:"hide_merge_queued" json:"hide_merge_queued"`
	CollapseThreads                bool     `toml:"collapse_threads" json:"collapse_threads"`
	ItemTypes                      []string `toml:"item_types" json:"item_types"`
	EventTypes                     []string `toml:"event_types" json:"event_types"`
	HideNotifications              bool     `toml:"hide_notifications" json:"hide_notifications"`
	HideDefaultBranch              bool     `toml:"hide_default_branch" json:"hide_default_branch"`
	RollUpCommits                  bool     `toml:"roll_up_commits" json:"roll_up_commits"`
	UseWorkspaceActivityForRecency bool     `toml:"use_workspace_activity_for_recency" json:"use_workspace_activity_for_recency"`
	DefaultBranchRetentionDays     int      `toml:"default_branch_retention_days" json:"default_branch_retention_days" readOnly:"true"`
	DefaultBranchMaxCommits        int      `toml:"default_branch_max_commits" json:"default_branch_max_commits"`
}

// PullRequests configures safeguards around pull-request mutations.
type PullRequests struct {
	// AllowMidStackMerges permits merging a stack member while an earlier
	// member remains unmerged. The default is deliberately false.
	AllowMidStackMerges bool `toml:"allow_mid_stack_merges,omitempty" json:"allow_mid_stack_merges"`
	// PreferGitHubNativeStacks reads GitHub's stack membership so a stack
	// made with GitHub's stack tooling merges from its top pull request.
	// Omitted means on; branch-based detection remains the fallback when
	// native data is unusable.
	PreferGitHubNativeStacks *bool `toml:"prefer_github_native_stacks,omitempty" json:"prefer_github_native_stacks" nullable:"false"`
}

// GitHubNativeStacksEnabled reports whether Forge reads GitHub's native stack
// membership. It defaults to true when the setting is omitted.
func (p PullRequests) GitHubNativeStacksEnabled() bool {
	return p.PreferGitHubNativeStacks == nil || *p.PreferGitHubNativeStacks
}

// Detail configures presentation shared by pull-request and issue detail.
type Detail struct {
	InitialTimelineEntryLimit int `toml:"initial_timeline_entry_limit,omitempty" json:"initial_timeline_entry_limit" minimum:"10" maximum:"250"`
	// CollapseSingleLineBreaks renders markdown with CommonMark soft breaks:
	// a single newline joins the paragraph and only a blank line separates
	// paragraphs. False keeps GitHub comment-style hard breaks.
	CollapseSingleLineBreaks bool `toml:"collapse_single_line_breaks,omitempty" json:"collapse_single_line_breaks"`
	// RenderCommitMessagesAsMarkdown renders commit bodies in the timeline
	// through the same markdown pipeline as comments instead of plain text.
	RenderCommitMessagesAsMarkdown bool `toml:"render_commit_messages_as_markdown,omitempty" json:"render_commit_messages_as_markdown"`
}

// Workspaces configures behavior shared by PR- and issue-backed workspaces.
type Workspaces struct {
	DefaultExecutionTarget string `toml:"default_execution_target,omitempty" json:"default_execution_target,omitempty"`
	// ShowAgentStatusInLists displays linked agent states in item lists.
	ShowAgentStatusInLists bool `toml:"show_agent_status_in_lists,omitempty" json:"show_agent_status_in_lists"`
	// AutoAssignOnCreate adds the authenticated provider user to the source
	// PR or issue when kenn-forge creates its workspace.
	AutoAssignOnCreate bool `toml:"auto_assign_on_create,omitempty" json:"auto_assign_on_create"`
	// DefaultSidebarView selects the initial right-sidebar tab for a workspace
	// created from a pull request or issue. A saved per-workspace choice wins.
	DefaultSidebarView string `toml:"default_sidebar_view,omitempty" json:"default_sidebar_view" enum:"diff,item"`
	// DetailSessionPlacement decides where an agent or chat session started
	// from a pull request or issue detail opens: "bottom" keeps it in the
	// workspace pane, docked below the detail by default; "right", "left",
	// and "top" split the detail pane; "tab" adds it beside the detail tabs.
	DetailSessionPlacement string `toml:"detail_session_placement,omitempty" json:"detail_session_placement" enum:"bottom,right,left,top,tab"`
	// IdleRuntimeStopHours stops a pty-owner workspace's idle agents and
	// shells after this many hours with no viewer; zero disables it.
	IdleRuntimeStopHours int `toml:"idle_runtime_stop_hours,omitempty" json:"idle_runtime_stop_hours"`
	// AdoptExternalAgents gives an agent started outside Forge a workspace once
	// its worktree holds an open pull request's head.
	AdoptExternalAgents bool `toml:"adopt_external_agents,omitempty" json:"adopt_external_agents"`
}

func (w Workspaces) withDefaults() Workspaces {
	if w.DefaultSidebarView == "" {
		w.DefaultSidebarView = "diff"
	}
	if w.DetailSessionPlacement == "" {
		w.DetailSessionPlacement = "bottom"
	}
	return w
}

// Issues configures issue-list presentation preferences.
type Issues struct {
	HideBots bool `toml:"hide_bots,omitempty" json:"hide_bots"`
}

const (
	TerminalBackendTmux = "tmux"
	TerminalBackendRex  = "rex"

	DefaultTerminalBackend          = TerminalBackendTmux
	DefaultTerminalFontSize         = 12
	DefaultTerminalScrollback       = 1000
	DefaultTerminalLineHeight       = 1.0
	DefaultTerminalCursorBlink      = true
	DefaultTerminalGraphics         = true
	DefaultTerminalTmuxMouse        = true
	DefaultTerminalRetainedSessions = 50
)

const DefaultACPFontSize = 13

// ACP configures chat appearance independently of terminal appearance.
type ACP struct {
	FontFamily string `toml:"font_family,omitempty" json:"font_family"`
	FontSize   int    `toml:"font_size,omitempty" json:"font_size" minimum:"8" maximum:"32"`
}

type Terminal struct {
	// Backend is the multiplexer new workspaces use. Workspaces keep the one
	// they were created with. A settings update that leaves it out keeps the
	// host's current choice.
	Backend string `toml:"backend,omitempty" json:"backend,omitempty" enum:"tmux,rex"`
	// RexEndpoint overrides the Rex server's socket. Empty finds the
	// account's own server.
	RexEndpoint      string  `toml:"rex_endpoint,omitempty" json:"rex_endpoint,omitempty"`
	FontFamily       string  `toml:"font_family,omitempty" json:"font_family"`
	FontSize         int     `toml:"font_size,omitempty" json:"font_size"`
	Scrollback       int     `toml:"scrollback,omitempty" json:"scrollback"`
	LineHeight       float64 `toml:"line_height,omitempty" json:"line_height"`
	LetterSpacing    int     `toml:"letter_spacing,omitempty" json:"letter_spacing"`
	CursorBlink      *bool   `toml:"cursor_blink,omitempty" json:"cursor_blink" nullable:"false"`
	FontLigatures    bool    `toml:"font_ligatures,omitempty" json:"font_ligatures"`
	HideTmuxStatus   bool    `toml:"hide_tmux_status,omitempty" json:"hide_tmux_status"`
	Graphics         *bool   `toml:"graphics,omitempty" json:"graphics" nullable:"false"`
	TmuxMouse        *bool   `toml:"tmux_mouse,omitempty" json:"tmux_mouse" nullable:"false"`
	RetainedSessions *int    `toml:"retained_sessions,omitempty" json:"retained_sessions" nullable:"false" minimum:"0" maximum:"100"`
}

type Agent struct {
	DisableForgeTools bool     `toml:"disable_forge_tools,omitempty" json:"disable_forge_tools,omitempty"`
	Protocol          string   `toml:"protocol,omitempty" json:"protocol,omitempty" enum:"terminal,acp,t3code"`
	Key               string   `toml:"key" json:"key"`
	Label             string   `toml:"label,omitempty" json:"label"`
	Command           []string `toml:"command,omitempty" json:"command,omitempty" nullable:"false"`
	Enabled           *bool    `toml:"enabled,omitempty" json:"enabled,omitempty"`
	// Env sets environment variables for the agent's process. They apply
	// after Forge removes credential variables, so a value set here wins.
	Env map[string]string `toml:"env,omitempty" json:"env,omitempty" doc:"Environment variables for the agent's process, keyed by name."`
}

func (a Agent) EnabledOrDefault() bool {
	return a.Enabled == nil || *a.Enabled
}

// QuickAction is a one-click workspace handoff: create the workspace for the
// current pull request or issue, launch the named agent, and deliver the
// prompt as its initial message. Agent is a launch target key; it is checked
// against the resolved targets at use time, not at config load, so a
// temporarily missing binary does not reject the whole config.
//
// ACPOptions choose ACP session options, such as the model, for the launched
// chat only, keyed by the option ID the agent reports. The agent reports its
// options only once it runs, so unoffered values are skipped at launch rather
// than rejected here.
type QuickAction struct {
	Label      string            `toml:"label" json:"label"`
	Agent      string            `toml:"agent" json:"agent"`
	Prompt     string            `toml:"prompt" json:"prompt"`
	ACPOptions map[string]string `toml:"acp_options,omitempty" json:"acp_options,omitempty" doc:"ACP session options for the launched chat, keyed by option ID."`
}

// MaxQuickActionPromptBytes matches the initial agent message limit.
const MaxQuickActionPromptBytes = 64 << 10

type Roborev struct {
	Endpoint          string `toml:"endpoint,omitempty"`
	InitManagedClones bool   `toml:"init_managed_clones,omitempty"`
}

// ModeVisibility controls which top-level app modes are shown. Nil booleans
// mean the mode uses its default visibility.
type ModeVisibility struct {
	Activity   *bool `toml:"activity,omitempty" json:"activity" nullable:"false"`
	Repos      *bool `toml:"repos,omitempty" json:"repos" nullable:"false"`
	Docs       *bool `toml:"docs,omitempty" json:"docs" nullable:"false"`
	Actions    *bool `toml:"actions,omitempty" json:"actions" nullable:"false"`
	Pulls      *bool `toml:"pulls,omitempty" json:"pulls" nullable:"false"`
	Issues     *bool `toml:"issues,omitempty" json:"issues" nullable:"false"`
	Workspaces *bool `toml:"workspaces,omitempty" json:"workspaces" nullable:"false"`
}

func DefaultModeVisibility() ModeVisibility {
	return ModeVisibility{
		Activity:   new(true),
		Repos:      new(true),
		Docs:       new(false),
		Actions:    new(false),
		Pulls:      new(true),
		Issues:     new(true),
		Workspaces: new(true),
	}
}

func (m ModeVisibility) WithDefaults() ModeVisibility {
	defaults := DefaultModeVisibility()
	if m.Activity != nil {
		defaults.Activity = m.Activity
	}
	if m.Repos != nil {
		defaults.Repos = m.Repos
	}
	if m.Docs != nil {
		defaults.Docs = m.Docs
	}
	if m.Actions != nil {
		defaults.Actions = m.Actions
	}
	if m.Pulls != nil {
		defaults.Pulls = m.Pulls
	}
	if m.Issues != nil {
		defaults.Issues = m.Issues
	}
	if m.Workspaces != nil {
		defaults.Workspaces = m.Workspaces
	}
	return defaults
}

type Tmux struct {
	Command       []string `toml:"command,omitempty"`
	AgentSessions *bool    `toml:"agent_sessions,omitempty"`
}

type FleetSessions struct {
	IncludeUnmanagedDetails bool `toml:"include_unmanaged_details,omitempty" json:"include_unmanaged_details,omitempty"`
}

type FleetRole string

const (
	FleetRoleHub   FleetRole = "hub"
	FleetRoleSpoke FleetRole = "spoke"
)

type FleetHub struct {
	NodeID  string `toml:"node_id" json:"node_id"`
	Name    string `toml:"name,omitempty" json:"name,omitempty"`
	BaseURL string `toml:"base_url" json:"base_url"`
	// EnrollmentSecretFile declares this spoke's membership: at startup the
	// spoke joins the hub with the one-time secret in this file. NodeID stays
	// empty until that join records the hub's identity.
	EnrollmentSecretFile string `toml:"enrollment_secret_file,omitempty" json:"-"`
	// EnrollmentSecretCredential names a systemd credential that holds the
	// secret instead of a file.
	EnrollmentSecretCredential string `toml:"enrollment_secret_credential,omitempty" json:"-"`
}

// EnrollmentSecret names the file or systemd credential that holds the secret.
func (h FleetHub) EnrollmentSecret() secretref.Ref {
	return secretref.Ref{File: h.EnrollmentSecretFile, Credential: h.EnrollmentSecretCredential}
}

// FleetDeclaredSpoke is a hub-side membership declaration. The spoke joins
// with the one-time secret in EnrollmentSecretFile, or in the systemd
// credential EnrollmentSecretCredential names, from exactly BaseURL.
type FleetDeclaredSpoke struct {
	Name                       string `toml:"name" json:"name"`
	BaseURL                    string `toml:"base_url" json:"base_url"`
	EnrollmentSecretFile       string `toml:"enrollment_secret_file,omitempty" json:"-"`
	EnrollmentSecretCredential string `toml:"enrollment_secret_credential,omitempty" json:"-"`
}

// EnrollmentSecret names the file or systemd credential that holds the secret.
func (s FleetDeclaredSpoke) EnrollmentSecret() secretref.Ref {
	return secretref.Ref{File: s.EnrollmentSecretFile, Credential: s.EnrollmentSecretCredential}
}

type FleetMember struct {
	NodeID           string                     `toml:"node_id" json:"node_id"`
	Name             string                     `toml:"name,omitempty" json:"name,omitempty"`
	BaseURL          string                     `toml:"base_url" json:"base_url"`
	State            federation.EnrollmentState `toml:"state" json:"state"`
	OutboundDisabled bool                       `toml:"outbound_disabled,omitempty" json:"outbound_disabled,omitempty"`
}

// Fleet configures this daemon's role and enrolled HTTP membership.
type Fleet struct {
	Enabled     bool          `toml:"enabled,omitempty" json:"enabled"`
	Role        FleetRole     `toml:"role,omitempty" json:"role,omitempty"`
	BaseURL     string        `toml:"base_url,omitempty" json:"base_url,omitempty"`
	Hub         *FleetHub     `toml:"hub,omitempty" json:"hub,omitempty"`
	Members     []FleetMember `toml:"members,omitempty" json:"members,omitempty"`
	PeerTimeout string        `toml:"peer_timeout,omitempty" json:"peer_timeout,omitempty"`
	Sessions    FleetSessions `toml:"sessions" json:"sessions"`
	// DeclaredSpokes is operator-owned; Forge never writes it. Members holds
	// the enrolled state Forge records for declared and CLI-enrolled spokes.
	DeclaredSpokes []FleetDeclaredSpoke `toml:"declared_spokes,omitempty" json:"-"`
	// ReportHostCapacity shares this daemon's OS readings with Fleet snapshot readers.
	ReportHostCapacity bool `toml:"report_host_capacity,omitempty" json:"-"`
}

func (f *Fleet) RoleOrDefault() FleetRole {
	role := FleetRole(strings.TrimSpace(string(f.Role)))
	if role == "" {
		return FleetRoleHub
	}
	return role
}

// PeerTimeoutOrDefault returns the per-peer fetch timeout, defaulting to
// 2s when unset or unparseable.
func (f *Fleet) PeerTimeoutOrDefault() time.Duration {
	if f.PeerTimeout == "" {
		return 2 * time.Second
	}
	if d, err := time.ParseDuration(f.PeerTimeout); err == nil {
		return d
	}
	return 2 * time.Second
}

type Notifications struct {
	PollingDisabled     bool   `toml:"polling_disabled,omitempty" json:"-"`
	SyncInterval        string `toml:"sync_interval" json:"sync_interval"`
	OnSyncInterval      string `toml:"on_sync_interval,omitempty" json:"-"`
	PropagationInterval string `toml:"propagation_interval" json:"propagation_interval"`
	BatchSize           int    `toml:"batch_size" json:"batch_size"`
}

// Shell configures the command kenn-forge runs when ensuring the
// per-workspace plain shell session. Hardened kenn-forge deployments
// (e.g. systemd services with SystemCallFilter=~@privileged) must
// wrap the shell so it escapes the parent's seccomp filter — zsh
// calls setresuid during startup and is killed by SIGSYS otherwise.
// The configured command is invoked with the workspace worktree as
// its working directory; provide a command that propagates that to
// the spawned shell (e.g. `systemd-run --working-directory=...`).
type Shell struct {
	Command []string `toml:"command,omitempty"`
}

type MCP struct {
	Enabled     *bool `toml:"enabled,omitempty" json:"enabled,omitempty"`
	Port        int   `toml:"port,omitempty" json:"port,omitempty"`
	DiffCacheMB int   `toml:"diff_cache_mb,omitempty" json:"diff_cache_mb,omitempty"`
}

// ExternalContextSource is configured through TOML, never through settings writes.
type ExternalContextSource struct {
	ID      string   `toml:"id"`
	Name    string   `toml:"name"`
	Command []string `toml:"command"`
	Timeout string   `toml:"timeout,omitempty"`
}

type Config struct {
	runtime        *runtimeOverlay
	roborevAuthKey string

	AirplaneMode                bool   `toml:"airplane_mode"`
	SyncInterval                string `toml:"sync_interval"`
	ActivePRRefreshInterval     string `toml:"active_pr_refresh_interval"`
	ActivePRHotWindow           string `toml:"active_pr_hot_window"`
	ActivePRWarmRefreshInterval string `toml:"active_pr_warm_refresh_interval"`
	ActivePRWindow              string `toml:"active_pr_window"`
	GitHubTokenEnv              string `toml:"github_token_env"`
	DefaultPlatformHost         string `toml:"default_platform_host"`
	Host                        string `toml:"host"`
	Port                        int    `toml:"port"`
	BasePath                    string `toml:"base_path"`
	DataDir                     string `toml:"data_dir"`
	SyncBudgetPerHour           int    `toml:"sync_budget_per_hour"`
	SSEBufferSize               int    `toml:"sse_buffer_size"`
	IssueWorkspaceBranchStyle   string `toml:"issue_workspace_branch_style"`
	// AllowedHosts is an exact-match allowlist of Host header values
	// beyond the bind address that the Host validation middleware
	// should accept. Loopback synonyms (127.0.0.1 / localhost /
	// [::1]) at the bind port are auto-accepted and do not need to
	// be listed.
	AllowedHosts []string `toml:"allowed_hosts"`
	// TrustReverseProxy enables honoring X-Forwarded-Host and
	// Forwarded RFC 7239 host= for the Public Host validation step.
	// The raw Host header must still pass the allowed_hosts gate
	// before any forwarded header is read.
	TrustReverseProxy bool                     `toml:"trust_reverse_proxy"`
	Repos             []Repo                   `toml:"repos"`
	RepoPresets       []RepoPreset             `toml:"repo_presets"`
	PinnedFilters     []PinnedFilter           `toml:"pinned_filters"`
	KataProjects      []KataProjectRepoMapping `toml:"kata_projects"`
	Platforms         []PlatformConfig         `toml:"platforms"`
	GitHubOwnerTokens []GitHubOwnerTokenConfig `toml:"github_owner_tokens"`
	GitHubApps        []GitHubAppConfig        `toml:"github_apps"`
	Activity          Activity                 `toml:"activity"`
	PullRequests      PullRequests             `toml:"pull_requests"`
	Detail            Detail                   `toml:"detail"`
	Workspaces        Workspaces               `toml:"workspaces"`
	Issues            Issues                   `toml:"issues"`
	Notifications     Notifications            `toml:"notifications"`
	Relays            []Relay                  `toml:"relay"`
	Terminal          Terminal                 `toml:"terminal"`
	ACP               ACP                      `toml:"acp"`
	Modes             ModeVisibility           `toml:"modes"`
	Agents            []Agent                  `toml:"agents"`
	QuickActions      []QuickAction            `toml:"quick_actions"`
	ExternalContext   []ExternalContextSource  `toml:"external_context"`
	DocFolders        []DocFolder              `toml:"doc_folders"`
	Roborev           Roborev                  `toml:"roborev"`
	Tmux              Tmux                     `toml:"tmux"`
	Shell             Shell                    `toml:"shell"`
	Fleet             Fleet                    `toml:"fleet"`
	API               API                      `toml:"api"`
	MCP               MCP                      `toml:"mcp"`
	Remote            *Remote                  `toml:"remote" json:"-"`
	ExecutionWorker   ExecutionWorker          `toml:"execution_worker"`
	Devboxes          Devboxes                 `toml:"devboxes"`
	// Embeddings configures the optional embedding endpoint behind semantic
	// search. The zero value disables it.
	Embeddings      embedconfig.Embedder `toml:"embeddings"`
	LocalEmbeddings string               `toml:"local_embeddings"`
	// SearchByMeaningOff keeps search by meaning off whatever else would
	// turn it on: a configured model or a shared server or choice.
	SearchByMeaningOff bool `toml:"search_by_meaning_off"`

	// parsedAllowedHosts is the canonicalised form of AllowedHosts,
	// populated by Validate so the server constructor does not have
	// to re-parse on every request setup. Defensive copy via
	// ParsedAllowedHosts.
	parsedAllowedHosts []HostKey
	// parsedBindKey is the canonical (Host, Port) key for the bind
	// address, populated by Validate.
	parsedBindKey      HostKey
	dataDirWasRelative bool
	// upgradedRepositoryIDs records that load converted text repository
	// IDs from an older release, so the file should be saved once.
	upgradedRepositoryIDs bool
	// upgradedRelay records that load converted a single [relay] table into
	// [[relay]], so startup saves the file once.
	upgradedRelay           bool
	originalEmbeddings      *embedconfig.Embedder
	originalLocalEmbeddings string
	// file is the file content this config matches. Copies share it, so a save
	// through any of them counts for all.
	file *syncedFile
}

type syncedFile struct {
	path string
	sum  [sha256.Size]byte
	// rejected says why the content with rejectedSum was not loaded.
	rejected    string
	rejectedSum [sha256.Size]byte
	onRefused   func()
}

// UnloadedEditsError reports a save that would undo edits to the config file
// that the running config never loaded.
type UnloadedEditsError struct {
	// Reason says why the edits were rejected. It is empty for valid edits that
	// nothing has tried to load yet.
	Reason string
}

func (e *UnloadedEditsError) Error() string {
	if e.Reason == "" {
		return "the config file was just edited and Forge has not loaded the edits yet; try again in a moment"
	}
	return "Forge could not load the latest edits to the config file, and saving would undo them. Fix and save the file, or restart Forge if it needs a new environment variable, then try again. Reason: " + e.Reason
}

// RejectEdits records why candidate, loaded from the same file, did not replace
// c, for a later refused Save to report.
func (c *Config) RejectEdits(candidate *Config, reason string) {
	if c.file != nil && candidate != nil && candidate.file != nil {
		c.file.rejected, c.file.rejectedSum = reason, candidate.file.sum
	}
}

// OnRefusedSave sets what runs when Save returns an UnloadedEditsError. Save's
// caller may hold locks, so fn must not block.
func (c *Config) OnRefusedSave(fn func()) {
	if c.file != nil {
		c.file.onRefused = fn
	}
}

// refuseSave reports the edits in data, which c was not loaded from.
func (c *Config) refuseSave(data []byte) error {
	if c.file.onRefused != nil {
		c.file.onRefused()
	}
	if c.file.rejected != "" && c.file.rejectedSum == sha256.Sum256(data) {
		return &UnloadedEditsError{Reason: c.file.rejected}
	}
	disk, err := decodeConfig(c.file.path, data, c.RuntimeOverrides())
	if err == nil {
		err = disk.validate()
	}
	if err != nil {
		return &UnloadedEditsError{Reason: strings.ReplaceAll(err.Error(), c.file.path, filepath.Base(c.file.path))}
	}
	return &UnloadedEditsError{}
}

// API configures the HTTP API surface.
type API struct {
	// RequireAuth enforces bearer-token auth on /api routes. The
	// token is minted under data_dir (auth_token, 0600) at serve
	// start; browsers bootstrap a session cookie via the tokenized
	// URL recorded in the runtime metadata. Health probes stay open.
	RequireAuth bool `toml:"require_auth,omitempty" json:"require_auth,omitempty"`
	// TailscaleServe authorizes selected Tailscale Serve users at the local
	// loopback request boundary. It does not alter federation credentials.
	TailscaleServe TailscaleServeAPI `toml:"tailscale_serve,omitempty" json:"tailscale_serve,omitzero"`
}

// TailscaleServeAPI configures the optional Tailscale Serve user principal.
type TailscaleServeAPI struct {
	Enabled      bool     `toml:"enabled,omitempty" json:"enabled,omitempty"`
	AllowedUsers []string `toml:"allowed_users,omitempty" json:"allowed_users,omitempty"`
	// AppCapability names a Tailscale app capability whose holders, including
	// tagged devices that send no login header, get the same full access as an
	// allowed user. Serve must forward it with --accept-app-caps.
	AppCapability string `toml:"app_capability,omitempty" json:"app_capability,omitempty"`
}

// SSEBufferSizeOrDefault returns the configured SSE replay ring size,
// falling back to the package default. A nil receiver is treated as
// fully default-configured so tests that pass cfg = nil into the
// server still get a working ring size.
func (c *Config) SSEBufferSizeOrDefault() int {
	if c == nil || c.SSEBufferSize == 0 {
		return defaultSSEBufferSize
	}
	return c.SSEBufferSize
}

func (c *Config) MCPEnabled() bool {
	if c == nil {
		return false
	}
	if c.MCP.Enabled != nil {
		return *c.MCP.Enabled
	}
	return c.mcpDefaultOn()
}

func (c *Config) mcpDefaultOn() bool {
	return c.MCP.Port == 0 && !c.ExecutionWorker.Enabled && IsLoopbackHostname(c.Host)
}

func (c *Config) SetMCPEnabled(want bool) {
	if want && c.MCPEnabled() {
		return
	}
	if want && c.mcpDefaultOn() {
		c.MCP.Enabled = nil
	} else {
		c.MCP.Enabled = new(want)
	}
}

func (c *Config) MCPPort() int {
	if !c.MCPEnabled() {
		return 0
	}
	if c.MCP.Port != 0 {
		return c.MCP.Port
	}
	return c.Port
}

func (c *Config) MCPListenAddr() string {
	port := c.MCPPort()
	if port == 0 {
		return ""
	}
	// The companion stays local even when the main listener faces a network.
	host := "127.0.0.1"
	if ip := net.ParseIP(c.Host); ip != nil && ip.IsLoopback() {
		host = ip.String()
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}

// MCPURL returns the effective companion endpoint, or an empty string when off.
func (c *Config) MCPURL() string {
	addr := c.MCPListenAddr()
	if addr == "" {
		return ""
	}
	path := "/mcp"
	if c.MCPSharesMainListener() {
		path = c.BasePath + "mcp"
	}
	return "http://" + addr + path
}

// MCPSharesMainListener reports whether the companion's loopback address is
// already served by the main listener, so /mcp is served there instead of
// binding a second socket on the same port.
func (c *Config) MCPSharesMainListener() bool {
	if c.MCPPort() != c.Port {
		return false
	}
	ip := net.ParseIP(c.Host)
	return ip != nil && (ip.IsLoopback() || ip.Equal(net.IPv4zero))
}

func (c *Config) MCPDiffCacheBytes() int64 {
	megabytes := defaultMCPDiffCacheMB
	if c != nil && c.MCP.DiffCacheMB != 0 {
		megabytes = c.MCP.DiffCacheMB
	}
	return int64(megabytes) << 20
}

// IsLoopbackHostname reports whether a URL hostname (no port, no
// brackets) is localhost or a loopback IP literal. Hostnames that
// merely resolve to loopback are not recognized.
func IsLoopbackHostname(hostname string) bool {
	if strings.EqualFold(strings.TrimSuffix(hostname, "."), "localhost") {
		return true
	}
	ip := net.ParseIP(hostname)
	return ip != nil && ip.IsLoopback()
}

func DefaultConfigPath() string {
	return filepath.Join(baseDir(), "config.toml")
}

func DefaultDataDir() string {
	return baseDir()
}

func baseDir() string {
	if d := os.Getenv("KENN_FORGE_HOME"); d != "" {
		return d
	}
	return filepath.Join(homeDir(), ".kenn", "forge")
}

func homeDir() string {
	if h := os.Getenv("HOME"); h != "" {
		return h
	}
	h, _ := os.UserHomeDir()
	return h
}

func defaultConfigContents() string {
	const defaultConfig = `# kenn-forge configuration
# See https://github.com/wesm/kenn-forge for documentation.

sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
default_platform_host = "github.com"
host = "127.0.0.1"
port = 8091

# Per-member request timeout for an enrolled federation (default "2s").
# [fleet]
# enabled = false
# role = "hub"
# peer_timeout = "2s"

# Gate the HTTP API behind a bearer token (minted to
# <data_dir>/auth_token; browsers bootstrap a session cookie via the
# tokenized URL from the runtime metadata). Recommended when other
# local users share the machine.
# [api]
# require_auth = true

# Add additional provider hosts when needed.
# [[platforms]]
# type = "gitlab"
# host = "gitlab.com"
# token_env = "KENN_FORGE_GITLAB_TOKEN"

# Add repositories to monitor (or add them in the Settings UI).
# [[repos]]
# owner = "your-org"
# name = "your-repo"

[activity]
view_mode = "threaded"
time_range = "7d"
collapse_threads = true
default_branch_retention_days = 90
default_branch_max_commits = 5000

[detail]
initial_timeline_entry_limit = 50
collapse_single_line_breaks = false
render_commit_messages_as_markdown = false

[terminal]

[modes]
activity = true
repos = true
docs = false
pulls = true
issues = true
workspaces = true

[notifications]
sync_interval = "1h"
propagation_interval = "1m"
batch_size = 25

[tmux]
agent_sessions = true
`
	return defaultConfig
}

// EnsureDefault creates a default config file at path if it does not exist.
// The file contains sensible defaults. Repos can be added later through the
// settings UI.
//
// The contents are staged in a temp file and published without replacing
// anything, so the target path is never left empty or partially written
// and a config created concurrently is kept.
func EnsureDefault(path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating config directory: %w", err)
	}

	err := atomicfile.WriteNew(path, []byte(defaultConfigContents()))
	// ErrPublished means the default config is already in place and only
	// a later fsync or cleanup step failed.
	if err == nil || errors.Is(err, fs.ErrExist) || errors.Is(err, atomicfile.ErrPublished) {
		return nil
	}
	if _, statErr := os.Stat(path); statErr == nil {
		return nil
	}
	return fmt.Errorf("writing default config: %w", err)
}

// Default returns a validated Config populated with default values.
func Default() (*Config, error) {
	cfg, err := decodeConfig("", nil, Overrides{})
	if err != nil {
		return nil, err
	}
	return cfg, cfg.validate()
}

func Load(path string) (*Config, error) {
	return LoadWithOverrides(path, Overrides{})
}

// LoadForLocalClient loads the settings needed for local daemon discovery.
// A broken remote must not prevent a client from connecting locally.
func LoadForLocalClient(path string) (*Config, error) {
	return LoadWithOverrides(path, Overrides{localClient: true})
}

// LoadWithOverrides applies explicit listener flags above environment and file values.
func LoadWithOverrides(path string, overrides Overrides) (*Config, error) {
	cfg, err := load(path, overrides)
	if err != nil {
		// cfg is non-nil for post-decode rejections (deprecated keys);
		// callers treat any error as failure but reload-side stripping
		// may still read declared token names from the candidate.
		return cfg, err
	}
	return cfg, cfg.validate()
}

// load reads and normalizes path without running validation.
func load(path string, overrides Overrides) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading config %s: %w", path, err)
	}
	cfg, err := decodeConfig(path, data, overrides)
	if cfg != nil {
		cfg.file = &syncedFile{path: path, sum: sha256.Sum256(data)}
	}
	return cfg, err
}

// decodeConfig normalizes data as the config at path without running validation.
func decodeConfig(path string, data []byte, overrides Overrides) (*Config, error) {
	cfg := &Config{
		SyncInterval:                defaultSyncInterval,
		ActivePRRefreshInterval:     defaultActivePRRefreshInterval,
		ActivePRHotWindow:           defaultActivePRHotWindow,
		ActivePRWarmRefreshInterval: defaultActivePRWarmRefreshInterval,
		ActivePRWindow:              defaultActivePRWindow,
		GitHubTokenEnv:              defaultGitHubTokenEnv,
		DefaultPlatformHost:         defaultPlatformHost,
		Host:                        defaultHost,
		Port:                        defaultPort,
		Activity: Activity{
			CollapseThreads: true,
		},
		Detail: Detail{
			InitialTimelineEntryLimit: DefaultInitialTimelineEntryLimit,
		},
	}

	text, upgraded, err := upgradeRepositoryIDs(string(data))
	if err != nil {
		return nil, fmt.Errorf("parsing config %s: %w", path, err)
	}
	cfg.upgradedRepositoryIDs = upgraded
	text, upgradedRelay, err := upgradeLegacyRelay(text)
	if err != nil {
		return nil, fmt.Errorf("parsing config %s: %w", path, err)
	}
	cfg.upgradedRelay = upgradedRelay
	var target any = cfg
	if overrides.localClient {
		// Defer the entire table so even a wrong TOML value type in
		// [remote] cannot interfere with local settings.
		target = &struct {
			*Config
			Remote toml.Primitive `toml:"remote"`
		}{Config: cfg}
	}
	meta, err := toml.Decode(text, target)
	if err != nil {
		return nil, fmt.Errorf("parsing config %s: %w", path, err)
	}
	upgradeStockNomic(cfg)
	if err := rejectUnsupportedConfigKeys(meta, overrides); err != nil {
		// The decode succeeded, so return the populated config with the
		// rejection: a reload must still see a rejected candidate's
		// declared token env names to keep stripping them.
		return cfg, fmt.Errorf("parsing config %s: %w", path, err)
	}

	if err := cfg.applyRuntimeOverrides(meta, overrides); err != nil {
		return cfg, err
	}

	if cfg.Repos == nil {
		cfg.Repos = []Repo{}
	}
	if cfg.Platforms == nil {
		cfg.Platforms = []PlatformConfig{}
	}
	if cfg.Agents == nil {
		cfg.Agents = []Agent{}
	}
	if cfg.QuickActions == nil {
		cfg.QuickActions = []QuickAction{}
	}
	cfg.Modes = cfg.Modes.WithDefaults()
	cfg.Workspaces = cfg.Workspaces.withDefaults()

	var writtenRelative bool
	if cfg.runtime.sources["data_dir"] == "file" {
		cfg.DataDir, writtenRelative, err = resolveFileDataDir(path, cfg.DataDir)
		if err != nil {
			return cfg, err
		}
	}
	if cfg.DataDir == "" {
		cfg.DataDir = DefaultDataDir()
	}
	cfg.dataDirWasRelative = writtenRelative || !filepath.IsAbs(cfg.DataDir)
	canonicalDir, err := CanonicalDataDir(cfg.DataDir)
	if err != nil {
		// The decode succeeded; return the config with the error so a
		// rejected reload can still see its declared token names.
		return cfg, err
	}
	cfg.DataDir = canonicalDir

	if cfg.Activity.ViewMode == "" {
		cfg.Activity.ViewMode = defaultViewMode
	}
	if cfg.Activity.TimeRange == "" {
		cfg.Activity.TimeRange = defaultTimeRange
	}
	if cfg.Activity.DefaultBranchRetentionDays == 0 {
		cfg.Activity.DefaultBranchRetentionDays = defaultBranchActivityRetentionDays
	}
	if cfg.Activity.DefaultBranchMaxCommits == 0 {
		cfg.Activity.DefaultBranchMaxCommits = defaultBranchActivityMaxCommits
	}
	if cfg.Detail.InitialTimelineEntryLimit == 0 {
		cfg.Detail.InitialTimelineEntryLimit = DefaultInitialTimelineEntryLimit
	}
	if cfg.Notifications.SyncInterval == "" {
		cfg.Notifications.SyncInterval = defaultNotificationSyncInterval
	}
	if cfg.Notifications.PropagationInterval == "" {
		cfg.Notifications.PropagationInterval = defaultNotificationPropagationInterval
	}
	if cfg.Notifications.BatchSize == 0 {
		cfg.Notifications.BatchSize = 25
	}

	if strings.TrimSpace(cfg.IssueWorkspaceBranchStyle) == "" {
		cfg.IssueWorkspaceBranchStyle = defaultIssueWorkspaceBranchStyle
	}

	if cfg.SSEBufferSize == 0 {
		cfg.SSEBufferSize = defaultSSEBufferSize
	}

	if cfg.BasePath == "" {
		cfg.BasePath = defaultBasePath
	} else {
		bp := "/" + strings.Trim(cfg.BasePath, "/")
		if bp != "/" {
			bp += "/"
		}
		cfg.BasePath = bp
	}

	cfg.normalizeTokenFilePaths(filepath.Dir(path))
	return cfg, nil
}

// LoadForGitHubAppRepair loads path for GitHub App management commands while
// retaining the ordinary structural validation rules.
func LoadForGitHubAppRepair(path string) (*Config, error) {
	cfg, err := load(path, Overrides{})
	if err != nil {
		return nil, err
	}
	return cfg, cfg.validate()
}

func rejectUnsupportedConfigKeys(meta toml.MetaData, overrides Overrides) error {
	if !overrides.localClient {
		if err := checkRemoteKeys(meta); err != nil {
			return err
		}
	}
	for _, key := range meta.Undecoded() {
		if len(key) >= 1 && (key[0] == "notebooks" || key[0] == "vaults") {
			return fmt.Errorf("[[%s]] is not supported; use [[doc_folders]]", key[0])
		}
		if len(key) >= 2 && key[0] == "fleet" {
			return fmt.Errorf(
				"unsupported fleet configuration %q; enroll federation members instead",
				key.String(),
			)
		}
		if len(key) == 2 && key[0] == "relay" && key[1] == "poll_interval" {
			return errors.New("relay.poll_interval is not supported; Forge subscribes to the relay instead of polling it")
		}
	}
	return nil
}

func (c *Config) Validate() error {
	return c.validate()
}

// DataDirWasRelative reports whether data_dir was relative before loading
// established its canonical runtime identity.
func (c *Config) DataDirWasRelative() bool {
	return c.dataDirWasRelative
}

// validate runs every config rule.
func (c *Config) validate() error {
	if c.Remote != nil {
		if err := c.Remote.Validate(); err != nil {
			return err
		}
	}
	if err := c.validateDevboxes(); err != nil {
		return err
	}
	if err := c.validateRelays(); err != nil {
		return err
	}
	if c.LocalEmbeddings != "" && c.LocalEmbeddings != "auto" && c.LocalEmbeddings != "builtin" {
		return errors.New("config: local_embeddings must be auto or builtin")
	}
	embeddings := c.Embeddings
	if c.LocalEmbeddings != "" && strings.TrimSpace(embeddings.BaseURL) == "" {
		embeddings = LocalEmbeddingRecipe(embeddings)
	}
	if err := embeddings.Validate(); err != nil {
		return fmt.Errorf("config: embeddings: %w", err)
	}
	var err error
	if err := c.Fleet.Validate(); err != nil {
		return err
	}
	if err := c.API.TailscaleServe.Validate(); err != nil {
		return err
	}
	if c.API.TailscaleServe.Enabled && !c.API.RequireAuth {
		return errors.New("config: api.tailscale_serve.enabled requires api.require_auth = true")
	}
	if c.Fleet.Enabled && !c.API.RequireAuth {
		return errors.New("config: fleet.enabled requires api.require_auth = true")
	}
	if c.Fleet.Enabled && c.BasePath != "" && c.BasePath != defaultBasePath {
		return errors.New("config: fleet.enabled requires base_path = \"/\"")
	}
	c.DefaultPlatformHost, err = normalizePlatformHost(
		defaultPlatform, c.DefaultPlatformHost,
	)
	if err != nil {
		return fmt.Errorf("config: default_platform_host: %w", err)
	}
	if c.DefaultPlatformHost == defaultPlatformHost {
		c.DefaultPlatformHost = defaultPlatformHost
	}

	for i := range c.Platforms {
		p := &c.Platforms[i]
		p.Type, err = normalizePlatform(p.Type)
		if err != nil {
			return fmt.Errorf("config: platforms[%d]: %w", i, err)
		}
		p.Host, err = normalizePlatformHost(p.Type, p.Host)
		if err != nil {
			return fmt.Errorf("config: platforms[%d]: %w", i, err)
		}
		p.TokenEnv = strings.TrimSpace(p.TokenEnv)
		p.TokenFile = strings.TrimSpace(p.TokenFile)
		if err := normalizePlatformTransport(p); err != nil {
			return fmt.Errorf("config: platforms[%d]: %w", i, err)
		}
	}
	if err := c.validatePlatforms(); err != nil {
		return err
	}
	if err := c.validateGitHubOwnerTokens(); err != nil {
		return err
	}
	if err := c.validateTokenEnvNamesNotTerminalVars(); err != nil {
		return err
	}
	if err := c.validateGitHubApps(); err != nil {
		return err
	}
	if err := c.canonicalizeDocFolders(); err != nil {
		return err
	}
	c.Modes = c.Modes.WithDefaults()
	c.Workspaces = c.Workspaces.withDefaults()
	if c.Workspaces.DefaultSidebarView != "diff" && c.Workspaces.DefaultSidebarView != "item" {
		return errors.New("config: workspaces.default_sidebar_view must be one of diff or item")
	}
	switch c.Workspaces.DetailSessionPlacement {
	case "bottom", "right", "left", "top", "tab":
	default:
		return errors.New("config: workspaces.detail_session_placement must be one of bottom, right, left, top, or tab")
	}
	if c.Workspaces.IdleRuntimeStopHours < 0 || c.Workspaces.IdleRuntimeStopHours > 720 {
		return errors.New("config: workspaces.idle_runtime_stop_hours must be between 0 and 720")
	}

	for i := range c.Repos {
		if c.Repos[i].ownerHasGlob() {
			return fmt.Errorf(
				"config: repos[%d]: glob syntax in owner is not supported", i,
			)
		}
		if err := c.Repos[i].normalize(c.DefaultPlatformHost); err != nil {
			return fmt.Errorf("config: repos[%d]: %w", i, err)
		}
		c.Repos[i].TokenEnv = strings.TrimSpace(c.Repos[i].TokenEnv)
		c.Repos[i].TokenFile = strings.TrimSpace(c.Repos[i].TokenFile)
		if c.Repos[i].PlatformOrDefault() == defaultPlatform &&
			c.Repos[i].HasNameGlob() &&
			(c.Repos[i].TokenEnv != "" || c.Repos[i].TokenFile != "") {
			return fmt.Errorf(
				"config: repos[%d]: GitHub repo token override requires an exact repository name", i,
			)
		}
	}

	// Reject duplicate repository identities.
	seen := make(map[string]string, len(c.Repos))
	for _, r := range c.Repos {
		key := repoIdentityKey(r)
		display := repoIdentityDisplay(r)
		if prev, ok := seen[key]; ok {
			return fmt.Errorf(
				"config: duplicate repo %q", prev,
			)
		}
		seen[key] = display
	}
	if err := c.validateKataProjectRepoMappings(); err != nil {
		return err
	}
	if err := normalizeRepoPresets(c.RepoPresets); err != nil {
		return err
	}
	if err := normalizePinnedFilters(c.PinnedFilters); err != nil {
		return err
	}

	if err := c.ValidateRepoTokenSourceConsistency(); err != nil {
		return fmt.Errorf("config: %w", err)
	}

	if _, err := time.ParseDuration(c.SyncInterval); err != nil {
		return fmt.Errorf("config: invalid sync_interval %q: %w", c.SyncInterval, err)
	}
	if c.ActivePRHotWindow == "" {
		c.ActivePRHotWindow = defaultActivePRHotWindow
	}
	if c.ActivePRWarmRefreshInterval == "" {
		c.ActivePRWarmRefreshInterval = defaultActivePRWarmRefreshInterval
	}
	if c.ActivePRRefreshInterval == "" {
		c.ActivePRRefreshInterval = defaultActivePRRefreshInterval
	}
	if c.ActivePRWindow == "" {
		c.ActivePRWindow = defaultActivePRWindow
	}
	if d, err := time.ParseDuration(c.ActivePRRefreshInterval); err != nil {
		return fmt.Errorf("config: invalid active_pr_refresh_interval %q: %w", c.ActivePRRefreshInterval, err)
	} else if d <= 0 {
		return fmt.Errorf("config: active_pr_refresh_interval must be positive, got %q", c.ActivePRRefreshInterval)
	}
	if d, err := time.ParseDuration(c.ActivePRWindow); err != nil {
		return fmt.Errorf("config: invalid active_pr_window %q: %w", c.ActivePRWindow, err)
	} else if d <= 0 {
		return fmt.Errorf("config: active_pr_window must be positive, got %q", c.ActivePRWindow)
	}
	if d, err := time.ParseDuration(c.ActivePRHotWindow); err != nil {
		return fmt.Errorf("config: invalid active_pr_hot_window %q: %w", c.ActivePRHotWindow, err)
	} else if d < 0 {
		return fmt.Errorf("config: active_pr_hot_window must be nonnegative, got %q", c.ActivePRHotWindow)
	} else if d > c.ActivePRWindowDuration() {
		return fmt.Errorf("config: active_pr_hot_window must not exceed active_pr_window (%s), got %q", c.ActivePRWindow, c.ActivePRHotWindow)
	}
	if d, err := time.ParseDuration(c.ActivePRWarmRefreshInterval); err != nil {
		return fmt.Errorf("config: invalid active_pr_warm_refresh_interval %q: %w", c.ActivePRWarmRefreshInterval, err)
	} else if d <= 0 {
		return fmt.Errorf("config: active_pr_warm_refresh_interval must be positive, got %q", c.ActivePRWarmRefreshInterval)
	}
	if c.Notifications.SyncInterval == "" {
		c.Notifications.SyncInterval = defaultNotificationSyncInterval
	}
	if c.Notifications.PropagationInterval == "" {
		c.Notifications.PropagationInterval = defaultNotificationPropagationInterval
	}
	if c.Notifications.BatchSize == 0 {
		c.Notifications.BatchSize = 25
	}
	if d, err := time.ParseDuration(c.Notifications.SyncInterval); err != nil {
		return fmt.Errorf("config: invalid notifications.sync_interval %q: %w", c.Notifications.SyncInterval, err)
	} else if d <= 0 {
		return fmt.Errorf("config: notifications.sync_interval must be positive, got %q", c.Notifications.SyncInterval)
	}
	if d, err := time.ParseDuration(c.Notifications.PropagationInterval); err != nil {
		return fmt.Errorf("config: invalid notifications.propagation_interval %q: %w", c.Notifications.PropagationInterval, err)
	} else if d <= 0 {
		return fmt.Errorf("config: notifications.propagation_interval must be positive, got %q", c.Notifications.PropagationInterval)
	}
	if c.Notifications.BatchSize < 1 || c.Notifications.BatchSize > 200 {
		return fmt.Errorf("config: notifications.batch_size must be between 1 and 200, got %d", c.Notifications.BatchSize)
	}

	if ip := net.ParseIP(c.Host); ip == nil {
		return fmt.Errorf("config: invalid host %q (must be an IP address)", c.Host)
	} else if ip.IsUnspecified() && !c.API.RequireAuth {
		return fmt.Errorf(
			"config: host %q is unspecified; bind a specific address"+
				" (loopback, or one interface such as a tailnet IP) so"+
				" the unauthenticated API is only exposed on a network"+
				" you trust", c.Host,
		)
	}

	if c.Port < 1 || c.Port > 65535 {
		return fmt.Errorf("config: invalid port %d", c.Port)
	}
	if c.MCP.Port != 0 && (c.MCP.Port < 1 || c.MCP.Port > 65535) {
		return fmt.Errorf("config: invalid MCP port %d", c.MCP.Port)
	}
	if c.MCP.DiffCacheMB < 0 || c.MCP.DiffCacheMB > math.MaxInt64>>20 {
		return errors.New("config: MCP diff cache size is outside the supported range")
	}

	bindKey, err := ParseHostKey(net.JoinHostPort(c.Host, strconv.Itoa(c.Port)))
	if err != nil {
		return fmt.Errorf("config: invalid host %q: %w", c.Host, err)
	}
	c.parsedBindKey = bindKey

	c.parsedAllowedHosts = c.parsedAllowedHosts[:0]
	for _, entry := range c.AllowedHosts {
		key, err := ParseHostKey(entry)
		if err != nil {
			return fmt.Errorf("config: invalid allowed_hosts entry %q: %w", entry, err)
		}
		c.parsedAllowedHosts = append(c.parsedAllowedHosts, key)
	}

	if c.SyncBudgetPerHour != 0 &&
		(c.SyncBudgetPerHour < MinSyncBudgetPerHour || c.SyncBudgetPerHour > MaxSyncBudgetPerHour) {
		return fmt.Errorf(
			"config: sync_budget_per_hour must be between %d and %d or omitted, got %d",
			MinSyncBudgetPerHour,
			MaxSyncBudgetPerHour,
			c.SyncBudgetPerHour,
		)
	}

	if c.SSEBufferSize != 0 &&
		(c.SSEBufferSize < minSSEBufferSize || c.SSEBufferSize > maxSSEBufferSize) {
		return fmt.Errorf(
			"config: sse_buffer_size must be between %d and %d or omitted, got %d",
			minSSEBufferSize, maxSSEBufferSize, c.SSEBufferSize,
		)
	}

	if !validBasePathRe.MatchString(c.BasePath) {
		return fmt.Errorf("config: invalid base_path %q: must be / or /path/ using only alphanumerics, hyphens, underscores, dots, and tildes", c.BasePath)
	}
	for seg := range strings.SplitSeq(strings.Trim(c.BasePath, "/"), "/") {
		if seg == "." || seg == ".." {
			return fmt.Errorf("config: invalid base_path %q: dot segments are not allowed", c.BasePath)
		}
	}
	// Trailing slashes do not change routing, so a base path named like a
	// root route would make that route ambiguous.
	if first, _, _ := strings.Cut(strings.Trim(c.BasePath, "/"), "/"); slices.Contains(rootRouteSegments, first) {
		return fmt.Errorf("config: invalid base_path %q: %q is a reserved root route", c.BasePath, first)
	}

	validViewModes := map[string]bool{
		"flat": true, "threaded": true,
	}
	if !validViewModes[c.Activity.ViewMode] {
		return fmt.Errorf(
			"config: invalid activity view_mode %q",
			c.Activity.ViewMode,
		)
	}
	validTimeRanges := map[string]bool{
		"24h": true, "7d": true, "30d": true, "90d": true,
	}
	if !validTimeRanges[c.Activity.TimeRange] {
		return fmt.Errorf(
			"config: invalid activity time_range %q",
			c.Activity.TimeRange,
		)
	}
	// Keep omitted selections distinct from an explicitly empty list.
	if c.Activity.ItemTypes == nil {
		c.Activity.ItemTypes = []string{"pr", "issue"}
	}
	if c.Activity.EventTypes == nil {
		c.Activity.EventTypes = []string{"comment", "review", "commit", "force_push"}
	}
	for _, itemType := range c.Activity.ItemTypes {
		if itemType != "pr" && itemType != "issue" {
			return fmt.Errorf("config: invalid activity item_types value %q", itemType)
		}
	}
	for _, eventType := range c.Activity.EventTypes {
		if !slices.Contains([]string{"comment", "review", "commit", "force_push"}, eventType) {
			return fmt.Errorf("config: invalid activity event_types value %q", eventType)
		}
	}
	if c.Activity.DefaultBranchRetentionDays == 0 {
		c.Activity.DefaultBranchRetentionDays = defaultBranchActivityRetentionDays
	}
	if c.Activity.DefaultBranchRetentionDays < 0 {
		return fmt.Errorf(
			"config: activity.default_branch_retention_days must be positive or omitted, got %d",
			c.Activity.DefaultBranchRetentionDays,
		)
	}
	if c.Activity.DefaultBranchMaxCommits == 0 {
		c.Activity.DefaultBranchMaxCommits = defaultBranchActivityMaxCommits
	}
	if c.Activity.DefaultBranchMaxCommits < 0 {
		return fmt.Errorf(
			"config: activity.default_branch_max_commits must be positive or omitted, got %d",
			c.Activity.DefaultBranchMaxCommits,
		)
	}
	if c.Detail.InitialTimelineEntryLimit == 0 {
		c.Detail.InitialTimelineEntryLimit = DefaultInitialTimelineEntryLimit
	}
	if c.Detail.InitialTimelineEntryLimit < MinInitialTimelineEntryLimit ||
		c.Detail.InitialTimelineEntryLimit > MaxInitialTimelineEntryLimit {
		return fmt.Errorf(
			"config: detail.initial_timeline_entry_limit must be between %d and %d or omitted, got %d",
			MinInitialTimelineEntryLimit,
			MaxInitialTimelineEntryLimit,
			c.Detail.InitialTimelineEntryLimit,
		)
	}

	c.IssueWorkspaceBranchStyle = strings.TrimSpace(c.IssueWorkspaceBranchStyle)
	if c.IssueWorkspaceBranchStyle == "" {
		c.IssueWorkspaceBranchStyle = defaultIssueWorkspaceBranchStyle
	}
	switch c.IssueWorkspaceBranchStyle {
	case IssueWorkspaceBranchStyleSlug, IssueWorkspaceBranchStyleBare:
	default:
		return fmt.Errorf(
			"config: invalid issue_workspace_branch_style %q: must be %q or %q",
			c.IssueWorkspaceBranchStyle,
			IssueWorkspaceBranchStyleSlug,
			IssueWorkspaceBranchStyleBare,
		)
	}

	c.ACP.FontFamily = strings.TrimSpace(c.ACP.FontFamily)
	if c.ACP.FontSize == 0 {
		c.ACP.FontSize = DefaultACPFontSize
	}
	if c.ACP.FontSize < 8 || c.ACP.FontSize > 32 {
		return fmt.Errorf("config: invalid acp.font_size %d: must be between 8 and 32", c.ACP.FontSize)
	}
	backend, err := NormalizeTerminalBackend(c.Terminal.Backend)
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	c.Terminal.Backend = backend
	rexEndpoint, err := NormalizeRexEndpoint(c.Terminal.RexEndpoint)
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	c.Terminal.RexEndpoint = rexEndpoint
	c.Terminal.FontFamily = strings.TrimSpace(c.Terminal.FontFamily)
	if c.Terminal.FontSize == 0 {
		c.Terminal.FontSize = DefaultTerminalFontSize
	}
	if c.Terminal.FontSize < 8 || c.Terminal.FontSize > 32 {
		return fmt.Errorf(
			"config: invalid terminal.font_size %d: must be between 8 and 32",
			c.Terminal.FontSize,
		)
	}
	if c.Terminal.Scrollback == 0 {
		c.Terminal.Scrollback = DefaultTerminalScrollback
	}
	if c.Terminal.Scrollback < 100 || c.Terminal.Scrollback > 100000 {
		return fmt.Errorf(
			"config: invalid terminal.scrollback %d: must be between 100 and 100000",
			c.Terminal.Scrollback,
		)
	}
	if c.Terminal.LineHeight == 0 {
		c.Terminal.LineHeight = DefaultTerminalLineHeight
	}
	if c.Terminal.LineHeight < 0.8 || c.Terminal.LineHeight > 2 {
		return fmt.Errorf(
			"config: invalid terminal.line_height %.2f: must be between 0.8 and 2",
			c.Terminal.LineHeight,
		)
	}
	if c.Terminal.LetterSpacing < -2 || c.Terminal.LetterSpacing > 8 {
		return fmt.Errorf(
			"config: invalid terminal.letter_spacing %d: must be between -2 and 8",
			c.Terminal.LetterSpacing,
		)
	}
	if c.Terminal.CursorBlink == nil {
		cursorBlink := DefaultTerminalCursorBlink
		c.Terminal.CursorBlink = &cursorBlink
	}
	if c.PullRequests.PreferGitHubNativeStacks == nil {
		c.PullRequests.PreferGitHubNativeStacks = new(true)
	}
	if c.Terminal.Graphics == nil {
		graphics := DefaultTerminalGraphics
		c.Terminal.Graphics = &graphics
	}
	if c.Terminal.TmuxMouse == nil {
		tmuxMouse := DefaultTerminalTmuxMouse
		c.Terminal.TmuxMouse = &tmuxMouse
	}
	if c.Terminal.RetainedSessions == nil {
		retainedSessions := DefaultTerminalRetainedSessions
		c.Terminal.RetainedSessions = &retainedSessions
	}
	if *c.Terminal.RetainedSessions < 0 || *c.Terminal.RetainedSessions > 100 {
		return fmt.Errorf(
			"config: invalid terminal.retained_sessions %d: must be between 0 and 100",
			*c.Terminal.RetainedSessions,
		)
	}
	if err := c.validateAgents(); err != nil {
		return err
	}
	if err := c.validateQuickActions(); err != nil {
		return err
	}
	if err := c.validateExternalContext(); err != nil {
		return err
	}

	if len(c.Tmux.Command) > 0 &&
		strings.TrimSpace(c.Tmux.Command[0]) == "" {
		return errors.New("config: invalid tmux.command: first element must be non-empty")
	}

	if len(c.Shell.Command) > 0 &&
		strings.TrimSpace(c.Shell.Command[0]) == "" {
		return errors.New("config: invalid shell.command: first element must be non-empty")
	}

	return nil
}

func (c *Config) validateExternalContext() error {
	seen := make(map[string]bool, len(c.ExternalContext))
	for i := range c.ExternalContext {
		source := &c.ExternalContext[i]
		if len(source.ID) > 128 || source.ID == "." || source.ID == ".." || !docFolderIDPattern.MatchString(source.ID) {
			return fmt.Errorf("config: external_context[%d]: id must be a URL-safe identifier of at most 128 bytes", i)
		}
		if seen[source.ID] {
			return fmt.Errorf("config: external_context: duplicate id %q", source.ID)
		}
		seen[source.ID] = true
		if strings.TrimSpace(source.Name) == "" || len(source.Name) > 256 {
			return fmt.Errorf("config: external_context[%d]: name is required and must be at most 256 bytes", i)
		}
		if len(source.Command) == 0 || !filepath.IsAbs(source.Command[0]) {
			return fmt.Errorf("config: external_context[%d]: command requires an absolute executable path", i)
		}
		if source.Timeout == "" {
			source.Timeout = "10s"
		}
		if timeout, err := time.ParseDuration(source.Timeout); err != nil || timeout <= 0 {
			return fmt.Errorf("config: external_context[%d]: timeout must be a positive duration", i)
		}
	}
	return nil
}

func normalizePlatformTransport(p *PlatformConfig) error {
	p.BaseURL = strings.TrimSpace(p.BaseURL)
	if p.Type != string(platformpkg.KindGitea) {
		if p.BaseURL != "" || p.AllowInsecure {
			return errors.New("base_url and allow_insecure are supported only for gitea")
		}
		return nil
	}
	if p.BaseURL == "" {
		return nil
	}
	u, err := url.Parse(p.BaseURL)
	if err != nil || u.Scheme == "" || u.Host == "" || u.Hostname() == "" {
		return errors.New("base_url must be an absolute http(s) URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return errors.New("base_url scheme must be http or https")
	}
	if u.User != nil {
		return errors.New("base_url must not include user info")
	}
	if u.RawQuery != "" || u.ForceQuery {
		return errors.New("base_url must not include a query string")
	}
	if u.Fragment != "" {
		return errors.New("base_url must not include a fragment")
	}
	if u.Scheme == "http" && !p.AllowInsecure {
		return errors.New("base_url uses plain HTTP; set allow_insecure = true to acknowledge that API tokens will be sent without TLS")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	p.BaseURL = u.String()
	return nil
}

// Validate checks and normalizes the Tailscale Serve user allowlist.
func (t *TailscaleServeAPI) Validate() error {
	seen := make(map[string]struct{}, len(t.AllowedUsers))
	for index, raw := range t.AllowedUsers {
		login, err := NormalizeTailscaleLogin(raw)
		if err != nil {
			return fmt.Errorf("api.tailscale_serve.allowed_users[%d]: %w", index, err)
		}
		if _, duplicate := seen[login]; duplicate {
			return fmt.Errorf(
				"api.tailscale_serve.allowed_users contains duplicate login %q",
				login,
			)
		}
		seen[login] = struct{}{}
		t.AllowedUsers[index] = login
	}
	t.AppCapability = strings.TrimSpace(t.AppCapability)
	if t.AppCapability != "" && !tailscaleAppCapabilityPattern.MatchString(t.AppCapability) {
		return fmt.Errorf(
			"api.tailscale_serve.app_capability %q must have the form {domain}/{name}",
			t.AppCapability,
		)
	}
	if t.Enabled && len(t.AllowedUsers) == 0 && t.AppCapability == "" {
		return errors.New("api.tailscale_serve.enabled requires allowed_users or app_capability")
	}
	return nil
}

// tailscaleAppCapabilityPattern is the app capability name grammar that
// `tailscale serve --accept-app-caps` enforces (tailscale cmd/tailscale/cli
// validAppCap): a fully qualified domain, a slash, then a name that may
// contain further slashes.
var tailscaleAppCapabilityPattern = regexp.MustCompile(`^([\pL\pN-]+\.)+[\pL\pN-]+/[\pL\pN-/]+$`)

// NormalizeTailscaleLogin returns the exact case-insensitive login identity
// used by Tailscale Serve. Forge accepts the email-shaped login names emitted
// for user-owned tailnet devices, not display-name or list syntax.
func NormalizeTailscaleLogin(raw string) (string, error) {
	login := strings.ToLower(strings.TrimSpace(raw))
	if login == "" || len(login) > 320 || strings.ContainsAny(login, " ,\t\r\n") {
		return "", errors.New("login must be one email-shaped identity")
	}
	if strings.Count(login, "@") != 1 {
		return "", errors.New("login must be one email-shaped identity")
	}
	at := strings.IndexByte(login, '@')
	if at <= 0 || at == len(login)-1 {
		return "", errors.New("login must be one email-shaped identity")
	}
	return login, nil
}

// Validate checks and canonicalizes the fleet role and membership.
func (f *Fleet) Validate() error {
	role := f.RoleOrDefault()
	if role != FleetRoleHub && role != FleetRoleSpoke {
		return fmt.Errorf("fleet.role must be %q or %q, got %q", FleetRoleHub, FleetRoleSpoke, f.Role)
	}
	if f.Role != "" {
		f.Role = role
	}
	f.BaseURL = strings.TrimSpace(f.BaseURL)
	if f.Enabled && f.BaseURL == "" {
		return errors.New("fleet.base_url is required when federation is enabled")
	}
	if f.BaseURL != "" {
		baseURL, err := federation.CanonicalOrigin(f.BaseURL)
		if err != nil {
			return fmt.Errorf("fleet.base_url: %w", err)
		}
		f.BaseURL = baseURL
	}
	if role == FleetRoleSpoke && f.Hub == nil {
		return errors.New("fleet.hub is required when fleet.role is spoke")
	}
	if f.Hub != nil {
		f.Hub.NodeID = strings.TrimSpace(f.Hub.NodeID)
		f.Hub.Name = strings.TrimSpace(f.Hub.Name)
		f.Hub.BaseURL = strings.TrimSpace(f.Hub.BaseURL)
		f.Hub.EnrollmentSecretFile = strings.TrimSpace(f.Hub.EnrollmentSecretFile)
		f.Hub.EnrollmentSecretCredential = strings.TrimSpace(f.Hub.EnrollmentSecretCredential)
		secret := f.Hub.EnrollmentSecret()
		if secret.Validate() != nil {
			return errors.New("fleet.hub: set enrollment_secret_file or enrollment_secret_credential, not both")
		}
		// A declared spoke learns the hub's node ID when it joins.
		if (f.Hub.NodeID != "" || secret.IsZero()) &&
			!validFleetNodeID(f.Hub.NodeID) {
			return errors.New("fleet.hub.node_id must be 32 lowercase hexadecimal characters")
		}
		if !secret.IsZero() && role != FleetRoleSpoke {
			return errors.New("a fleet.hub enrollment secret is only valid when fleet.role is spoke")
		}
		baseURL, err := federation.CanonicalOrigin(f.Hub.BaseURL)
		if err != nil {
			return fmt.Errorf("fleet.hub.base_url: %w", err)
		}
		f.Hub.BaseURL = baseURL
	}
	if role == FleetRoleSpoke && len(f.Members) > 0 {
		return errors.New("fleet.members is only valid when fleet.role is hub")
	}
	if err := f.validateDeclaredSpokes(role); err != nil {
		return err
	}
	memberIDs := make(map[string]struct{}, len(f.Members))
	memberOrigins := make(map[string]struct{}, len(f.Members))
	for index := range f.Members {
		member := &f.Members[index]
		member.NodeID = strings.TrimSpace(member.NodeID)
		member.Name = strings.TrimSpace(member.Name)
		member.State = federation.EnrollmentState(strings.TrimSpace(string(member.State)))
		if !validFleetNodeID(member.NodeID) {
			return fmt.Errorf("fleet.members[%d].node_id must be 32 lowercase hexadecimal characters", index)
		}
		if member.State != federation.EnrollmentActive {
			return fmt.Errorf("fleet.members[%d].state must be %q", index, federation.EnrollmentActive)
		}
		baseURL, err := federation.CanonicalOrigin(member.BaseURL)
		if err != nil {
			return fmt.Errorf("fleet.members[%d].base_url: %w", index, err)
		}
		member.BaseURL = baseURL
		if _, duplicate := memberIDs[member.NodeID]; duplicate {
			return fmt.Errorf("fleet.members contains duplicate node ID %q", member.NodeID)
		}
		memberIDs[member.NodeID] = struct{}{}
		if _, duplicate := memberOrigins[member.BaseURL]; duplicate {
			return fmt.Errorf("fleet.members contains duplicate origin %q", member.BaseURL)
		}
		memberOrigins[member.BaseURL] = struct{}{}
	}
	if f.PeerTimeout != "" {
		peerTimeout, err := time.ParseDuration(f.PeerTimeout)
		if err != nil {
			return fmt.Errorf("fleet.peer_timeout %q: %w", f.PeerTimeout, err)
		}
		if peerTimeout <= 0 {
			return errors.New("fleet.peer_timeout must be positive")
		}
	}
	return nil
}

func (f *Fleet) validateDeclaredSpokes(role FleetRole) error {
	if role == FleetRoleSpoke && len(f.DeclaredSpokes) > 0 {
		return errors.New("fleet.declared_spokes is only valid when fleet.role is hub")
	}
	names := make(map[string]struct{}, len(f.DeclaredSpokes))
	origins := make(map[string]struct{}, len(f.DeclaredSpokes))
	for index := range f.DeclaredSpokes {
		spoke := &f.DeclaredSpokes[index]
		spoke.Name = strings.TrimSpace(spoke.Name)
		spoke.EnrollmentSecretFile = strings.TrimSpace(spoke.EnrollmentSecretFile)
		spoke.EnrollmentSecretCredential = strings.TrimSpace(spoke.EnrollmentSecretCredential)
		if spoke.Name == "" {
			return fmt.Errorf("fleet.declared_spokes[%d].name is required", index)
		}
		if secret := spoke.EnrollmentSecret(); secret.IsZero() || secret.Validate() != nil {
			return fmt.Errorf(
				"fleet.declared_spokes[%d] requires one of enrollment_secret_file and enrollment_secret_credential", index,
			)
		}
		baseURL, err := federation.CanonicalOrigin(spoke.BaseURL)
		if err != nil {
			return fmt.Errorf("fleet.declared_spokes[%d].base_url: %w", index, err)
		}
		spoke.BaseURL = baseURL
		if baseURL == f.BaseURL {
			return fmt.Errorf("fleet.declared_spokes[%d].base_url is this hub's fleet.base_url", index)
		}
		if _, duplicate := names[spoke.Name]; duplicate {
			return fmt.Errorf("fleet.declared_spokes contains duplicate name %q", spoke.Name)
		}
		names[spoke.Name] = struct{}{}
		if _, duplicate := origins[baseURL]; duplicate {
			return fmt.Errorf("fleet.declared_spokes contains duplicate origin %q", baseURL)
		}
		origins[baseURL] = struct{}{}
	}
	return nil
}

// DeclaredSpokeForOrigin returns the declared spoke at a canonical origin.
func (f *Fleet) DeclaredSpokeForOrigin(origin string) (FleetDeclaredSpoke, bool) {
	for _, spoke := range f.DeclaredSpokes {
		if spoke.BaseURL == origin {
			return spoke, true
		}
	}
	return FleetDeclaredSpoke{}, false
}

func validFleetNodeID(nodeID string) bool {
	if len(nodeID) != 32 {
		return false
	}
	for _, char := range nodeID {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return false
		}
	}
	return true
}

// docFolderIDPattern constrains a docs folder id to characters that
// survive as a single URL path segment, matching docs.ValidateFolderID.
// Duplicated here because internal/docs imports this package.
var docFolderIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

func (c *Config) canonicalizeDocFolders() error {
	seen := make(map[string]struct{}, len(c.DocFolders))
	for i := range c.DocFolders {
		folder := &c.DocFolders[i]
		folder.ID = strings.TrimSpace(folder.ID)
		if folder.ID == "" {
			return fmt.Errorf("config: doc_folders[%d]: id is required", i)
		}
		if folder.ID == "." || folder.ID == ".." || !docFolderIDPattern.MatchString(folder.ID) {
			return fmt.Errorf("config: doc_folders[%q]: id may contain only letters, digits, '.', '_' or '-'", folder.ID)
		}
		if _, dup := seen[folder.ID]; dup {
			return fmt.Errorf("config: doc_folders: duplicate id %q", folder.ID)
		}
		seen[folder.ID] = struct{}{}

		folder.Path = strings.TrimSpace(folder.Path)
		if folder.Path == "" {
			return fmt.Errorf("config: doc_folders[%q]: path is required", folder.ID)
		}
		expanded, err := ExpandTilde(folder.Path)
		if err != nil {
			return fmt.Errorf("config: doc_folders[%q]: %w", folder.ID, err)
		}
		resolved, err := filepath.Abs(expanded)
		if err != nil {
			return fmt.Errorf("config: doc_folders[%q]: resolve path: %w", folder.ID, err)
		}
		folder.Path = resolved

		folder.Name = strings.TrimSpace(folder.Name)
		if folder.Name == "" {
			folder.Name = filepath.Base(resolved)
		}
		folder.Daemon = strings.TrimSpace(folder.Daemon)
	}
	return nil
}

// ExpandTilde resolves a leading "~" or "~/" against the user's home
// directory and returns any other path unchanged.
func ExpandTilde(path string) (string, error) {
	if path == "~" || strings.HasPrefix(path, "~/") {
		home := homeDir()
		if home == "" {
			return "", errors.New("home directory is not set")
		}
		if path == "~" {
			return home, nil
		}
		return filepath.Join(home, path[2:]), nil
	}
	return path, nil
}

func (c *Config) validatePlatforms() error {
	seen := make(map[string]tokenauth.Descriptor, len(c.Platforms))
	entries := make(map[string]string, len(c.Platforms))
	for i, p := range c.Platforms {
		key := p.Type + "\x00" + p.Host
		display := p.Type + "/" + p.Host
		entry := tokenEntryName(fmt.Sprintf("platforms[%d].", i), p.TokenFile, p.TokenEnv)
		desc := tokenauth.Descriptor{Key: tokenauth.Key{Platform: p.Type, Host: p.Host}}
		if p.TokenFile != "" {
			desc.Candidates = append(desc.Candidates, tokenauth.Candidate{
				Kind:     tokenauth.SourceKindFile,
				FilePath: p.TokenFile,
			})
		}
		if p.TokenEnv != "" {
			desc.Candidates = append(desc.Candidates, tokenauth.Candidate{
				Kind:    tokenauth.SourceKindEnv,
				EnvName: p.TokenEnv,
			})
		}
		if prev, ok := seen[key]; ok {
			if prev.EqualSource(desc) {
				return fmt.Errorf("config: duplicate platform %q", display)
			}
			return fmt.Errorf(
				"config: conflicting token source for platform %q: %s vs %s",
				display, entries[key], entry,
			)
		}
		seen[key] = desc
		entries[key] = entry
	}
	return nil
}

// tokenEntryName names a config entry's token keys for conflict errors. It
// omits token_file values so local paths stay out of error text.
func tokenEntryName(prefix, tokenFile, tokenEnv string) string {
	var keys []string
	if tokenFile != "" {
		keys = append(keys, prefix+"token_file")
	}
	if tokenEnv != "" {
		keys = append(keys, prefix+"token_env "+tokenEnv)
	}
	if len(keys) == 0 {
		return prefix + "inherited token"
	}
	return strings.Join(keys, " and ")
}

// validateTokenEnvNamesNotTerminalVars rejects token env names that
// collide with the non-secret environment passed to terminal sessions.
// The tmux server permanently retains its spawn environment, so a
// variable on that list could never be scrubbed once declared secret;
// rejecting the collision keeps the two contracts disjoint by
// construction.
func (c *Config) validateTokenEnvNamesNotTerminalVars() error {
	for _, name := range c.TokenEnvNames() {
		if IsTmuxNonSecretEnvVar(strings.TrimSpace(name)) {
			return fmt.Errorf(
				"config: token env name %q collides with the non-secret "+
					"environment passed to terminal sessions; use a "+
					"dedicated variable name",
				name,
			)
		}
	}
	return nil
}

func (c *Config) validateGitHubOwnerTokens() error {
	seen := make(map[string]struct{}, len(c.GitHubOwnerTokens))
	for i := range c.GitHubOwnerTokens {
		item := &c.GitHubOwnerTokens[i]
		item.Owner = strings.TrimSpace(item.Owner)
		item.TokenEnv = strings.TrimSpace(item.TokenEnv)
		item.TokenFile = strings.TrimSpace(item.TokenFile)
		if item.Owner == "" {
			return fmt.Errorf(
				"config: github_owner_tokens[%d]: owner is required", i,
			)
		}
		if !ExactGitHubOwner(item.Owner) {
			return fmt.Errorf(
				"config: github_owner_tokens[%d]: owner must be one exact GitHub owner", i,
			)
		}
		host, err := normalizePlatformHost(defaultPlatform, item.Host)
		if err != nil {
			return fmt.Errorf("config: github_owner_tokens[%d]: %w", i, err)
		}
		item.Host = host
		if item.TokenFile == "" && item.TokenEnv == "" {
			return fmt.Errorf(
				"config: github_owner_tokens[%d]: token_file or token_env is required", i,
			)
		}
		owner := strings.ToLower(item.Owner)
		key := strings.ToLower(host) + "\x00" + owner
		if _, ok := seen[key]; ok {
			return fmt.Errorf(
				"config: github_owner_tokens[%d]: duplicate github owner token for host %q and owner %q",
				i, host, owner,
			)
		}
		seen[key] = struct{}{}
	}
	return nil
}

func (c *Config) validateGitHubApps() error {
	seenOwners := make(map[string]struct{}, len(c.GitHubApps))
	seenInstallations := make(map[string]struct{}, len(c.GitHubApps))
	seenInstallationIdentities := make(map[string]string, len(c.GitHubApps))
	for i := range c.GitHubApps {
		app := &c.GitHubApps[i]
		app.Host = strings.TrimSpace(app.Host)
		app.Role = strings.ToLower(strings.TrimSpace(app.Role))
		if app.Role == "" {
			app.Role = GitHubAppRoleSync
		}
		if app.Role != GitHubAppRoleSync && app.Role != GitHubAppRoleArchive {
			return fmt.Errorf(
				"config: github_apps[%d]: role must be %q or %q (got %q)",
				i, GitHubAppRoleSync, GitHubAppRoleArchive, app.Role,
			)
		}
		app.Slug = strings.TrimSpace(app.Slug)
		app.Owner = strings.TrimSpace(app.Owner)
		app.PrivateKeyPath = strings.TrimSpace(app.PrivateKeyPath)
		app.PrivateKeyCredential = strings.TrimSpace(app.PrivateKeyCredential)
		app.InstallationAccount = strings.TrimSpace(app.InstallationAccount)
		host, err := normalizePlatformHost(defaultPlatform, app.Host)
		if err != nil {
			return fmt.Errorf("config: github_apps[%d]: %w", i, err)
		}
		app.Host = host
		if app.AppID <= 0 {
			return fmt.Errorf(
				"config: github_apps[%d]: app_id must be a positive integer", i,
			)
		}
		if key := app.PrivateKey(); key.IsZero() || key.Validate() != nil {
			return fmt.Errorf(
				"config: github_apps[%d]: one of private_key_path and private_key_credential is required", i,
			)
		}
		// An installation without its account cannot be scoped to repository
		// owners safely.
		if app.InstallationID != 0 && app.InstallationAccount == "" {
			return fmt.Errorf(
				"config: github_apps[%d]: installation_account is required when "+
					"installation_id is set", i,
			)
		}
		app.RepositorySelection = strings.ToLower(strings.TrimSpace(app.RepositorySelection))
		switch app.RepositorySelection {
		case "", "all", "selected":
		default:
			return fmt.Errorf(
				"config: github_apps[%d]: repository_selection must be \"all\" or "+
					"\"selected\" (got %q)", i, app.RepositorySelection,
			)
		}
		if app.InstallationID != 0 && app.RepositorySelection == "" {
			return fmt.Errorf(
				"config: github_apps[%d]: repository_selection is required when "+
					"installation_id is set", i,
			)
		}
		// GitHub App credentials are host-shaped, but private apps are owned by
		// one account. Multiple rows may share a host only when they describe
		// distinct apps, selected by app owner or installation account.
		owner := strings.ToLower(app.Owner)
		if owner == "" {
			owner = fmt.Sprintf("app:%d", app.AppID)
		}
		ownerKey := host + "\x00" + app.Role + "\x00" + owner
		if _, ok := seenOwners[ownerKey]; ok {
			label := app.Owner
			if label == "" {
				label = fmt.Sprintf("app:%d", app.AppID)
			}
			return fmt.Errorf(
				"config: github_apps[%d]: duplicate github app for host %q and owner %q",
				i, host, label,
			)
		}
		seenOwners[ownerKey] = struct{}{}
		if app.InstallationAccount != "" {
			installKey := host + "\x00" + app.Role + "\x00" + strings.ToLower(app.InstallationAccount)
			if _, ok := seenInstallations[installKey]; ok {
				return fmt.Errorf(
					"config: github_apps[%d]: duplicate github app installation for host %q and account %q",
					i, host, app.InstallationAccount,
				)
			}
			seenInstallations[installKey] = struct{}{}
			identityKey := host + "\x00" + strconv.FormatInt(app.AppID, 10) +
				"\x00" + strconv.FormatInt(app.InstallationID, 10) +
				"\x00" + strings.ToLower(app.InstallationAccount)
			if previousRole, ok := seenInstallationIdentities[identityKey]; ok &&
				previousRole != app.Role {
				return fmt.Errorf(
					"config: github_apps[%d]: installation for host %q, app id %d, and account %q cannot be configured for both %q and %q roles",
					i, host, app.AppID, app.InstallationAccount,
					previousRole, app.Role,
				)
			}
			seenInstallationIdentities[identityKey] = app.Role
		}
	}
	return nil
}

// GitHubAppsForHost returns the configured GitHub App installations for host.
func (c *Config) GitHubAppsForHost(host string) []GitHubAppConfig {
	if c == nil {
		return nil
	}
	h, err := normalizePlatformHost(defaultPlatform, host)
	if err != nil {
		return nil
	}
	var apps []GitHubAppConfig
	for _, app := range c.GitHubApps {
		if app.Host == h {
			apps = append(apps, app)
		}
	}
	return apps
}

// GitHubAppForHost returns a configured GitHub App credential for host, if any.
// Callers that manage app state should use GitHubAppsForHost and disambiguate
// when multiple app credentials share one host.
func (c *Config) GitHubAppForHost(host string) (GitHubAppConfig, bool) {
	apps := c.GitHubAppsForHost(host)
	if len(apps) == 0 {
		return GitHubAppConfig{}, false
	}
	return apps[0], true
}

// ValidateAgentEnv checks an agent's environment variables.
func ValidateAgentEnv(env map[string]string) error {
	for _, name := range slices.Sorted(maps.Keys(env)) {
		if !procutil.IsShellIdentifier(name) {
			return fmt.Errorf("env name %q must be a letter or underscore followed by letters, digits, or underscores", name)
		}
		// One line per value keeps the settings editor's NAME=value lines
		// lossless.
		if strings.ContainsAny(env[name], "\x00\r\n") {
			return fmt.Errorf("env %s must be a single line without NUL bytes", name)
		}
	}
	return nil
}

func (c *Config) validateAgents() error {
	seen := make(map[string]struct{}, len(c.Agents))
	for i := range c.Agents {
		agent := &c.Agents[i]
		agent.Key = strings.ToLower(strings.TrimSpace(agent.Key))
		agent.Label = strings.TrimSpace(agent.Label)
		if agent.Protocol != "" && agent.Protocol != "terminal" && agent.Protocol != "acp" && agent.Protocol != "t3code" {
			return fmt.Errorf("config: agents[%d]: protocol must be terminal, acp, or t3code", i)
		}
		if agent.Key == "" {
			return fmt.Errorf("config: agents[%d]: key is required", i)
		}
		if agent.Label == "" {
			agent.Label = agent.Key
		}
		if reservedSystemLaunchTargetKeys[agent.Key] {
			return fmt.Errorf(
				"config: agents[%d]: key %q is a reserved system launch target",
				i, agent.Key,
			)
		}
		if _, ok := seen[agent.Key]; ok {
			return fmt.Errorf(
				"config: duplicate agent %q", agent.Key,
			)
		}
		seen[agent.Key] = struct{}{}
		if err := ValidateAgentEnv(agent.Env); err != nil {
			return fmt.Errorf("config: agents[%d]: %w", i, err)
		}

		if !agent.EnabledOrDefault() {
			continue
		}
		if agent.Protocol == "t3code" {
			// Forge talks to the host's own T3 Code server and t3 CLI, so a
			// command or T3 Code home here would be ignored.
			// T3 Code runs the agent in its own server, so the agent sees none
			// of Forge's environment or tools either.
			if len(agent.Command) > 0 {
				return fmt.Errorf("config: agents[%d]: a t3code agent uses the host's T3 Code and takes no command", i)
			}
			if len(agent.Env) > 0 {
				return fmt.Errorf("config: agents[%d]: a t3code agent runs in T3 Code and takes no env", i)
			}
			if agent.DisableForgeTools {
				return fmt.Errorf("config: agents[%d]: a t3code agent runs in T3 Code and takes no disable_forge_tools", i)
			}
			continue
		}
		if len(agent.Command) == 0 {
			return fmt.Errorf(
				"config: agents[%d]: command is required when enabled", i,
			)
		}
		if strings.TrimSpace(agent.Command[0]) == "" {
			return fmt.Errorf(
				"config: agents[%d]: command first element must be non-empty", i,
			)
		}
	}
	return nil
}

func (c *Config) validateQuickActions() error {
	type quickActionKey struct {
		label string
		agent string
	}
	seen := make(map[quickActionKey]struct{}, len(c.QuickActions))
	for i := range c.QuickActions {
		action := &c.QuickActions[i]
		action.Label = strings.TrimSpace(action.Label)
		action.Agent = strings.ToLower(strings.TrimSpace(action.Agent))
		if action.Label == "" {
			return fmt.Errorf("config: quick_actions[%d]: label is required", i)
		}
		if action.Agent == "" {
			return fmt.Errorf("config: quick_actions[%d]: agent is required", i)
		}
		prompt, err := normalizeQuickActionPrompt(action.Prompt)
		if err != nil {
			return fmt.Errorf("config: quick_actions[%d]: %w", i, err)
		}
		action.Prompt = prompt
		options, err := NormalizeACPOptions(action.ACPOptions)
		if err != nil {
			return fmt.Errorf("config: quick_actions[%d]: acp_options: %w", i, err)
		}
		action.ACPOptions = options
		key := quickActionKey{label: strings.ToLower(action.Label), agent: action.Agent}
		if _, ok := seen[key]; ok {
			return fmt.Errorf("config: duplicate quick action %q for agent %q", action.Label, action.Agent)
		}
		seen[key] = struct{}{}
	}
	return nil
}

// NormalizeACPOptions trims ACP session option IDs and values and refuses
// blank ones. It returns nil for no options.
func NormalizeACPOptions(options map[string]string) (map[string]string, error) {
	if len(options) == 0 {
		return nil, nil
	}
	normalized := make(map[string]string, len(options))
	for id, value := range options {
		id, value = strings.TrimSpace(id), strings.TrimSpace(value)
		if id == "" {
			return nil, errors.New("option ID is required")
		}
		if value == "" {
			return nil, fmt.Errorf("option %q needs a value", id)
		}
		if _, ok := normalized[id]; ok {
			return nil, fmt.Errorf("duplicate option %q", id)
		}
		normalized[id] = value
	}
	return normalized, nil
}

// normalizeQuickActionPrompt applies the initial agent message contract at
// config time so a saved quick action can never be rejected by the handoff
// endpoint after its workspace was already created: line endings are
// normalized to LF, control characters other than newline are refused, and
// the size limit is measured after normalization.
func normalizeQuickActionPrompt(prompt string) (string, error) {
	if !utf8.ValidString(prompt) {
		return "", errors.New("prompt must be valid UTF-8")
	}
	prompt = strings.ReplaceAll(prompt, "\r\n", "\n")
	prompt = strings.ReplaceAll(prompt, "\r", "\n")
	if strings.TrimSpace(prompt) == "" {
		return "", errors.New("prompt is required")
	}
	for _, value := range prompt {
		if value != '\n' && !unicode.IsPrint(value) {
			return "", fmt.Errorf("prompt contains unsafe control character U+%04X", value)
		}
	}
	if len(prompt) > MaxQuickActionPromptBytes {
		return "", errors.New("prompt must not exceed 64 KiB after line-ending normalization")
	}
	return prompt, nil
}

func repoIdentityKey(r Repo) string {
	return strings.Join([]string{
		r.PlatformOrDefault(),
		r.PlatformHostOrDefault(),
		strings.ToLower(repoPathOrFullName(r)),
	}, "\x00")
}

func repoIdentityDisplay(r Repo) string {
	platform := r.PlatformOrDefault()
	host := r.PlatformHostOrDefault()
	if platform == defaultPlatform && host == defaultPlatformHost {
		return repoPathOrFullName(r)
	}
	return platform + "/" + host + "/" + repoPathOrFullName(r)
}

func repoPathOrFullName(r Repo) string {
	if strings.TrimSpace(r.RepoPath) != "" {
		return strings.TrimSpace(r.RepoPath)
	}
	return r.Owner + "/" + r.Name
}

func kataProjectMappingKey(mapping KataProjectRepoMapping) string {
	return strings.TrimSpace(mapping.DaemonID) + "\x00" + strings.TrimSpace(mapping.ProjectUID)
}

func (c *Config) validateKataProjectRepoMappings() error {
	seen := make(map[string]struct{}, len(c.KataProjects))
	for i := range c.KataProjects {
		mapping := &c.KataProjects[i]
		mapping.DaemonID = strings.TrimSpace(mapping.DaemonID)
		mapping.ProjectUID = strings.TrimSpace(mapping.ProjectUID)
		if mapping.ProjectUID == "" {
			return fmt.Errorf("config: kata_projects[%d]: project_uid is required", i)
		}
		normalizedProvider, err := normalizePlatform(mapping.Provider)
		if err != nil {
			return fmt.Errorf("config: kata_projects[%d]: provider: %w", i, err)
		}
		mapping.Provider = normalizedProvider
		mapping.PlatformHost, err = normalizePlatformHost(mapping.Provider, mapping.PlatformHost)
		if err != nil {
			return fmt.Errorf("config: kata_projects[%d]: platform_host: %w", i, err)
		}

		repo := Repo{
			Platform:     mapping.Provider,
			PlatformHost: mapping.PlatformHost,
			RepoPath:     mapping.RepoPath,
		}
		if err := repo.normalize(c.DefaultPlatformHost); err != nil {
			return fmt.Errorf("config: kata_projects[%d]: repo_path: %w", i, err)
		}
		if repo.HasNameGlob() {
			return fmt.Errorf(
				"config: kata_projects[%d]: repo_path does not match a configured exact repo",
				i,
			)
		}
		mapping.RepoPath = repoPathOrFullName(repo)

		dupKey := kataProjectMappingKey(*mapping)
		if _, ok := seen[dupKey]; ok {
			return fmt.Errorf(
				"config: kata_projects[%d]: duplicate kata project mapping for daemon %q project %q",
				i,
				mapping.DaemonID,
				mapping.ProjectUID,
			)
		}
		seen[dupKey] = struct{}{}

	}
	return nil
}

var reservedSystemLaunchTargetKeys = map[string]bool{
	"tmux":        true,
	"plain_shell": true,
	"shell":       true,
}

var (
	// rootRouteSegments lead the probe and daemon ping routes, which are
	// served at the root regardless of base_path.
	rootRouteSegments = []string{"api", "healthz", "livez"}
	validBasePathRe   = regexp.MustCompile(`^/([a-zA-Z0-9._~-]+/)*$`)
	// Without scheme: require / so bare "github.com" (a valid repo
	// name) is not falsely matched.
	bareHostRepoRe = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9.-]*(?:\.[A-Za-z0-9.-]+|:[0-9]+))/(.*)$`)
	// SCP-style only (git@host:path); ssh:// URIs use net/url.
	scpRepoRe = regexp.MustCompile(`^[^@]+@([^:]+):(.*)$`)
)

func (c *Config) SyncDuration() time.Duration {
	d, _ := time.ParseDuration(c.SyncInterval)
	return d
}

func (c *Config) ActivePRRefreshDuration() time.Duration {
	if c == nil || c.ActivePRRefreshInterval == "" {
		d, _ := time.ParseDuration(defaultActivePRRefreshInterval)
		return d
	}
	d, _ := time.ParseDuration(c.ActivePRRefreshInterval)
	return d
}

func (c *Config) ActivePRHotWindowDuration() time.Duration {
	if c == nil || c.ActivePRHotWindow == "" {
		return 0
	}
	d, _ := time.ParseDuration(c.ActivePRHotWindow)
	return d
}

func (c *Config) ActivePRWarmRefreshDuration() time.Duration {
	if c == nil || c.ActivePRWarmRefreshInterval == "" {
		d, _ := time.ParseDuration(defaultActivePRWarmRefreshInterval)
		return d
	}
	d, _ := time.ParseDuration(c.ActivePRWarmRefreshInterval)
	return d
}

func (c *Config) ActivePRWindowDuration() time.Duration {
	if c == nil || c.ActivePRWindow == "" {
		d, _ := time.ParseDuration(defaultActivePRWindow)
		return d
	}
	d, _ := time.ParseDuration(c.ActivePRWindow)
	return d
}

func (c *Config) BranchActivityRetention() time.Duration {
	if c == nil || c.Activity.DefaultBranchRetentionDays <= 0 {
		return time.Duration(defaultBranchActivityRetentionDays) * 24 * time.Hour
	}
	return time.Duration(c.Activity.DefaultBranchRetentionDays) * 24 * time.Hour
}

// NotificationsEnabled reports whether notification APIs are available.
// Polling is controlled separately by NotificationPollingEnabled.
func (c *Config) NotificationsEnabled() bool {
	return c != nil
}

func (c *Config) NotificationPollingEnabled() bool {
	return c != nil && !c.Notifications.PollingDisabled
}

func (n *Notifications) Mode() string {
	if n.PollingDisabled {
		return "off"
	}
	if d, err := time.ParseDuration(n.SyncInterval); err == nil && d == 6*time.Hour {
		return "slower"
	}
	return "on"
}

func (n *Notifications) SetMode(mode string) {
	n.PollingDisabled = mode == "off"
	switch mode {
	case "slower":
		n.setSlower()
	case "on":
		n.setOn()
	}
}

func (n *Notifications) setSlower() {
	if n.Mode() == "on" {
		n.OnSyncInterval = n.SyncInterval
	}
	n.SyncInterval = "6h"
}

func (n *Notifications) setOn() {
	if n.Mode() == "slower" {
		n.SyncInterval = "1h"
		if n.OnSyncInterval != "" {
			n.SyncInterval = n.OnSyncInterval
		}
	}
	n.OnSyncInterval = ""
}

func (c *Config) NotificationSyncDuration() time.Duration {
	d, _ := time.ParseDuration(c.Notifications.SyncInterval)
	return d
}

func (c *Config) NotificationPropagationDuration() time.Duration {
	d, _ := time.ParseDuration(c.Notifications.PropagationInterval)
	return d
}

func (c *Config) NotificationBatchSize() int {
	if c.Notifications.BatchSize <= 0 {
		return 25
	}
	return c.Notifications.BatchSize
}

func (c *Config) GitHubToken() string {
	return c.gitHubTokenForHost(platformpkg.DefaultGitHubHost)
}

// gitHubTokenForHost resolves a github token for a specific host. The
// configured GitHubTokenEnv env var wins when non-empty, but only for
// github.com — it holds the public-GitHub token and must not leak to
// Enterprise/self-hosted hosts. Every host falls back to the
// host-scoped `gh auth token --hostname <host>`. Internal callers go
// through GitHubToken() or TokenForPlatformHost.
func (c *Config) gitHubTokenForHost(host string) string {
	if host == platformpkg.DefaultGitHubHost {
		if token := os.Getenv(c.GitHubTokenEnv); token != "" {
			return token
		}
	}
	return ghAuthTokenForHost(host)
}

func (c *Config) TokenForPlatformHost(platform, host, repoTokenEnv string) string {
	if c == nil {
		return ""
	}
	if repoTokenEnv != "" {
		if token := os.Getenv(repoTokenEnv); token != "" {
			return token
		}
	}
	p, err := normalizePlatform(platform)
	if err != nil {
		return ""
	}
	h, err := normalizePlatformHost(p, host)
	if err != nil {
		return ""
	}
	for _, pc := range c.Platforms {
		if pc.Type == p && pc.Host == h && pc.TokenEnv != "" {
			if token := os.Getenv(pc.TokenEnv); token != "" {
				return token
			}
			break
		}
	}
	if defaultTokenEnv, ok := defaultTokenEnvForPlatformHost(p, h); ok {
		if token := os.Getenv(defaultTokenEnv); token != "" {
			return token
		}
	}
	if p == defaultPlatform {
		return c.gitHubTokenForHost(h)
	}
	if p == string(platformpkg.KindBitbucket) {
		return tokenauth.BitbucketEnvironmentToken(h)
	}
	// Non-GitHub hosts end on the same host-scoped CLI fallback their
	// descriptor chain declares (glab for GitLab, fj for Forgejo and Gitea).
	return providerCLITokenForHost(p, h)
}

func (c *Config) ResolveRepoToken(r Repo) string {
	if c == nil {
		return r.ResolveToken("")
	}
	return c.TokenForPlatformHost(
		r.PlatformOrDefault(), r.PlatformHostOrDefault(), r.TokenEnv,
	)
}

// ConfiguredCredentialAvailable reports whether any credential route this
// config declares resolves to a credential right now. It walks the same plans
// provider startup registers, so it sees standalone owner PAT and App
// installation routes that no [[repos]] entry names — those routes still serve
// owner discovery and repository import.
//
// A readable App private key counts, since it mints installation tokens on
// demand. CLI candidates (gh, glab, fj) are deliberately excluded: they shell
// out or read a credential store and are host-scoped, so pollers resolve them
// once per host through TokenForPlatformHost instead of once per route here.
// selectedRepoUnderAccount splits one selected_repos entry and reports whether
// it names a repository the installation account owns. App route generation and
// coverage checks must agree on this predicate: an entry with a blank repository
// name (for example "acme/") creates no route, so it must not count as coverage
// either.
func selectedRepoUnderAccount(
	entry, installationAccount string,
) (string, string, bool) {
	owner, name, ok := strings.Cut(strings.TrimSpace(entry), "/")
	if !ok || strings.TrimSpace(name) == "" ||
		!strings.EqualFold(owner, installationAccount) {
		return "", "", false
	}
	return owner, name, true
}

// globServedBySelectedApp reports whether repo is a name pattern whose
// repositories a selected-repository App installation already covers. Such a
// pattern gets an owner-scoped route because the App cannot cover the literal
// pattern name, and requiring that route would fail startup for an App-only
// configuration even though the App's own exact routes serve every repository
// the pattern expands to. The route stays in the plan list so a PAT still
// broadens discovery when one is configured; it simply must not be mandatory.
func (c *Config) globServedBySelectedApp(repo Repo) bool {
	if c == nil || !repo.nameHasGlob() {
		return false
	}
	host := repo.PlatformHostOrDefault()
	if repo.PlatformOrDefault() != defaultPlatform {
		return false
	}
	for _, app := range c.GitHubAppsForHost(host) {
		if app.AppID <= 0 || app.InstallationID <= 0 ||
			app.PrivateKey().IsZero() ||
			githubAppRole(app) != GitHubAppRoleSync ||
			!strings.EqualFold(app.InstallationAccount, repo.Owner) ||
			!strings.EqualFold(strings.TrimSpace(app.RepositorySelection), "selected") {
			continue
		}
		for _, selected := range app.SelectedRepos {
			if _, _, ok := selectedRepoUnderAccount(selected, repo.Owner); ok {
				return true
			}
		}
	}
	return false
}

func (c *Config) ConfiguredCredentialAvailable() bool {
	if c == nil {
		return false
	}
	for _, plan := range c.ProviderTokenSources() {
		if descriptorCredentialAvailable(plan.Descriptor) {
			return true
		}
	}
	return false
}

func descriptorCredentialAvailable(desc tokenauth.Descriptor) bool {
	for _, candidate := range desc.Candidates {
		switch candidate.Kind {
		case tokenauth.SourceKindBitbucketEnv:
			if tokenauth.BitbucketEnvironmentToken(candidate.Host) != "" {
				return true
			}
		case tokenauth.SourceKindEnv:
			if os.Getenv(candidate.EnvName) != "" {
				return true
			}
		case tokenauth.SourceKindFile, tokenauth.SourceKindGitHubApp:
			secret, err := secretfile.ReadRef(candidate.SecretRef())
			if err == nil && strings.TrimSpace(secret.Value) != "" {
				return true
			}
		case tokenauth.SourceKindGitHubCLI, tokenauth.SourceKindGitLabCLI, tokenauth.SourceKindForgejoCLI,
			tokenauth.SourceKindAnonymous:
		}
	}
	return false
}

func (c *Config) ResolveRepoTokenSource(r Repo) tokenauth.Descriptor {
	if c == nil {
		return tokenauth.Descriptor{}
	}
	if r.PlatformOrDefault() == defaultPlatform {
		return c.ResolveGitHubRepoTokenSource(r)
	}
	return c.TokenSourceForPlatformHost(
		r.PlatformOrDefault(), r.PlatformHostOrDefault(), r.TokenEnv, r.TokenFile,
	)
}

// HasExplicitGitHubTokenEnv reports whether github_token_env names a
// deliberately configured github.com fallback credential rather than
// kenn-forge's built-in default. Load defaults the field, and Save and the
// sample config both materialize the default name into the file, so the
// value itself is the only durable signal: only a non-default name is an
// explicit fallback choice.
func (c *Config) HasExplicitGitHubTokenEnv() bool {
	if c == nil {
		return false
	}
	env := strings.TrimSpace(c.GitHubTokenEnv)
	return env != "" && env != defaultGitHubTokenEnv
}

// GitHubOwnerTokenFor returns the exact owner PAT mapping for host and owner.
func (c *Config) GitHubOwnerTokenFor(
	host, owner string,
) (GitHubOwnerTokenConfig, bool) {
	if c == nil {
		return GitHubOwnerTokenConfig{}, false
	}
	h, err := normalizePlatformHost(defaultPlatform, host)
	if err != nil {
		return GitHubOwnerTokenConfig{}, false
	}
	for _, item := range c.GitHubOwnerTokens {
		if strings.EqualFold(item.Host, h) && strings.EqualFold(item.Owner, owner) {
			return item, true
		}
	}
	return GitHubOwnerTokenConfig{}, false
}

// ResolveGitHubRepoTokenSource builds the credential route for one GitHub
// repository. Repository overrides and selected-installation coverage are
// exact routes; otherwise repositories under one owner share the owner route.
//
// A covering App installation always leads the chain, including on a repository
// that also configures its own PAT. Installation tokens carry their own
// rate-limit budget, so reads prefer them in every case; a repository PAT is
// still the credential that serves that repository's writes, because mutation
// resolution skips App candidates to keep writes attributed to the user
// (tokenauth.WithMutationAuth). One ordered chain therefore expresses both:
// App-first for reads, override-first among the PATs for writes.
func (c *Config) ResolveGitHubRepoTokenSource(r Repo) tokenauth.Descriptor {
	if c == nil {
		return tokenauth.Descriptor{}
	}
	host := r.PlatformHostOrDefault()
	overridden := r.TokenFile != "" || r.TokenEnv != ""
	app, appCoversRepo := c.gitHubAppForRepo(host, r.Owner, r.Name)
	exact := overridden || (appCoversRepo &&
		strings.EqualFold(app.RepositorySelection, "selected"))
	desc := tokenauth.Descriptor{Key: tokenauth.Key{
		Platform: defaultPlatform,
		Host:     host,
		Scope:    githubCredentialScope(r.Owner, r.Name, exact),
	}}
	if appCoversRepo {
		desc.Candidates = append(desc.Candidates, tokenauth.Candidate{
			Kind:                tokenauth.SourceKindGitHubApp,
			Host:                host,
			FilePath:            app.PrivateKeyPath,
			Credential:          app.PrivateKeyCredential,
			AppID:               app.AppID,
			InstallationID:      app.InstallationID,
			InstallationAccount: app.InstallationAccount,
		})
	}
	appendTokenFileEnvCandidates(&desc, r.TokenFile, r.TokenEnv)
	if ownerToken, ok := c.GitHubOwnerTokenFor(host, r.Owner); ok {
		appendTokenFileEnvCandidates(
			&desc, ownerToken.TokenFile, ownerToken.TokenEnv,
		)
	}
	c.appendPlatformTokenCandidates(&desc, defaultPlatform, host)
	c.appendGitHubDefaultCandidates(&desc, host)
	return desc
}

// ResolveGitHubArchiveTokenSource builds the optional, App-only credential
// route for archive reads of one GitHub repository. It deliberately has no
// PAT or gh fallback: when configured, archive work either uses the dedicated
// installation budget or fails closed instead of spending ordinary capacity.
func (c *Config) ResolveGitHubArchiveTokenSource(r Repo) tokenauth.Descriptor {
	if c == nil || r.PlatformOrDefault() != defaultPlatform {
		return tokenauth.Descriptor{}
	}
	host := r.PlatformHostOrDefault()
	app, covered := c.gitHubArchiveAppForRepo(host, r.Owner, r.Name)
	if !covered {
		return tokenauth.Descriptor{}
	}
	exact := strings.EqualFold(app.RepositorySelection, "selected")
	desc := tokenauth.Descriptor{Key: tokenauth.Key{
		Platform: defaultPlatform,
		Host:     host,
		Scope:    "archive:" + githubCredentialScope(r.Owner, r.Name, exact),
	}}
	desc.Candidates = append(desc.Candidates, tokenauth.Candidate{
		Kind:                tokenauth.SourceKindGitHubApp,
		Host:                host,
		FilePath:            app.PrivateKeyPath,
		Credential:          app.PrivateKeyCredential,
		AppID:               app.AppID,
		InstallationID:      app.InstallationID,
		InstallationAccount: app.InstallationAccount,
	})
	return desc
}

func (c *Config) gitHubAppForRepo(
	host, owner, name string,
) (GitHubAppConfig, bool) {
	for _, app := range c.GitHubAppsForHost(host) {
		if app.AppID <= 0 || app.InstallationID <= 0 ||
			app.PrivateKey().IsZero() ||
			githubAppRole(app) != GitHubAppRoleSync ||
			!strings.EqualFold(app.InstallationAccount, owner) {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(app.RepositorySelection)) {
		case "all":
			return app, true
		case "selected":
			fullName := strings.ToLower(strings.TrimSpace(owner)) + "/" +
				strings.ToLower(strings.TrimSpace(name))
			if strings.TrimSpace(name) == "" {
				continue
			}
			for _, selected := range app.SelectedRepos {
				if strings.EqualFold(strings.TrimSpace(selected), fullName) {
					return app, true
				}
			}
		}
	}
	return GitHubAppConfig{}, false
}

func (c *Config) gitHubArchiveAppForRepo(
	host, owner, name string,
) (GitHubAppConfig, bool) {
	for _, app := range c.GitHubAppsForHost(host) {
		if app.AppID <= 0 || app.InstallationID <= 0 ||
			app.PrivateKey().IsZero() ||
			githubAppRole(app) != GitHubAppRoleArchive ||
			!strings.EqualFold(app.InstallationAccount, owner) {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(app.RepositorySelection)) {
		case "all":
			return app, true
		case "selected":
			fullName := strings.ToLower(strings.TrimSpace(owner)) + "/" +
				strings.ToLower(strings.TrimSpace(name))
			if strings.TrimSpace(name) == "" {
				continue
			}
			for _, selected := range app.SelectedRepos {
				if strings.EqualFold(strings.TrimSpace(selected), fullName) {
					return app, true
				}
			}
		}
	}
	return GitHubAppConfig{}, false
}

func githubCredentialScope(owner, name string, exact bool) string {
	owner = strings.ToLower(strings.TrimSpace(owner))
	if exact {
		return "repo:" + owner + "/" + strings.ToLower(strings.TrimSpace(name))
	}
	return "owner:" + owner
}

func appendTokenFileEnvCandidates(
	desc *tokenauth.Descriptor, tokenFile, tokenEnv string,
) {
	if tokenFile != "" {
		desc.Candidates = append(desc.Candidates, tokenauth.Candidate{
			Kind: tokenauth.SourceKindFile, FilePath: tokenFile,
		})
	}
	if tokenEnv != "" {
		desc.Candidates = append(desc.Candidates, tokenauth.Candidate{
			Kind: tokenauth.SourceKindEnv, EnvName: tokenEnv,
		})
	}
}

func (c *Config) appendPlatformTokenCandidates(
	desc *tokenauth.Descriptor, platform, host string,
) {
	for _, pc := range c.Platforms {
		if pc.Type == platform && pc.Host == host {
			appendTokenFileEnvCandidates(desc, pc.TokenFile, pc.TokenEnv)
			return
		}
	}
}

func (c *Config) appendGitHubDefaultCandidates(
	desc *tokenauth.Descriptor, host string,
) {
	if c.GitHubTokenEnv != "" && host == platformpkg.DefaultGitHubHost {
		desc.Candidates = append(desc.Candidates, tokenauth.Candidate{
			Kind: tokenauth.SourceKindEnv, EnvName: c.GitHubTokenEnv,
		})
	}
	desc.Candidates = append(desc.Candidates, tokenauth.Candidate{
		Kind: tokenauth.SourceKindGitHubCLI, Host: host,
	})
}

type ProviderTokenSource struct {
	Descriptor        tokenauth.Descriptor
	ArchiveDescriptor tokenauth.Descriptor
	Required          bool
	RepoTokenOverride bool
	// ArchiveOnly marks a route whose ordinary credential chain is not
	// required for archive work. The startup path still registers the ordinary
	// source so the host provider exists, but it must not make an absent PAT
	// disable the independent archive App route.
	ArchiveOnly bool
	GitHubOwner string
}

func (c *Config) ProviderTokenSources() []ProviderTokenSource {
	if c == nil {
		return nil
	}
	seen := make(map[tokenauth.Key]struct{}, len(c.Repos)+len(c.Platforms)+1)
	out := make([]ProviderTokenSource, 0, len(c.Repos)+len(c.Platforms)+1)
	add := func(desc tokenauth.Descriptor, required bool) {
		if desc.Key.Host == "" {
			return
		}
		if _, ok := seen[desc.Key]; ok {
			return
		}
		// Optional hosts stay in the list even with no candidates: config
		// reload updates live sources from these plans, so dropping a host
		// whose token config was removed would leave its old credential
		// active until restart. Consumers that need a usable credential
		// resolve the source and skip optional misses.
		seen[desc.Key] = struct{}{}
		out = append(out, ProviderTokenSource{
			Descriptor: desc,
			Required:   required,
		})
	}
	for _, repo := range c.Repos {
		desc := c.ResolveRepoTokenSource(repo)
		archiveDesc := c.ResolveGitHubArchiveTokenSource(repo)
		// A selected archive installation is repository-exact. Keep the
		// ordinary route exact too, so several selected archive repositories
		// cannot collapse onto one owner route while startup builds the paired
		// archive routes.
		if strings.HasPrefix(archiveDesc.Key.Scope, "archive:repo:") &&
			!strings.HasPrefix(desc.Key.Scope, "repo:") {
			desc.Key.Scope = strings.TrimPrefix(archiveDesc.Key.Scope, "archive:")
		}
		plan := ProviderTokenSource{
			Descriptor:        desc,
			ArchiveDescriptor: archiveDesc,
			Required:          !c.globServedBySelectedApp(repo),
			RepoTokenOverride: repo.PlatformOrDefault() == defaultPlatform && (repo.TokenFile != "" || repo.TokenEnv != ""),
			ArchiveOnly:       archiveDesc.Key.Host != "" && !desc.HasActiveGitHubApp(),
		}
		if repo.PlatformOrDefault() == defaultPlatform {
			plan.GitHubOwner = repo.Owner
		}
		key := plan.Descriptor.Key
		if key.Host == "" {
			continue
		}
		if _, ok := seen[key]; !ok {
			seen[key] = struct{}{}
			out = append(out, plan)
			continue
		}
		// Keep same-host GitHub repo plans after the first so startup validates
		// each owner against the owner-scoped app/PAT chain.
		if plan.GitHubOwner != "" {
			out = append(out, plan)
		}
	}
	for _, app := range c.GitHubApps {
		if app.InstallationID <= 0 || strings.TrimSpace(app.InstallationAccount) == "" {
			continue
		}
		if strings.EqualFold(app.RepositorySelection, "selected") {
			for _, fullName := range app.SelectedRepos {
				owner, name, ok := selectedRepoUnderAccount(
					fullName, app.InstallationAccount,
				)
				if !ok {
					continue
				}
				repo := Repo{
					Platform: defaultPlatform, PlatformHost: app.Host,
					Owner: owner, Name: name,
				}
				desc := c.ResolveGitHubRepoTokenSource(repo)
				archiveDesc := c.ResolveGitHubArchiveTokenSource(repo)
				if githubAppRole(app) == GitHubAppRoleArchive &&
					archiveDesc.Key.Host == "" {
					continue
				}
				if strings.HasPrefix(archiveDesc.Key.Scope, "archive:repo:") &&
					!strings.HasPrefix(desc.Key.Scope, "repo:") {
					desc.Key.Scope = strings.TrimPrefix(archiveDesc.Key.Scope, "archive:")
				}
				if _, ok := seen[desc.Key]; ok {
					continue
				}
				seen[desc.Key] = struct{}{}
				out = append(out, ProviderTokenSource{
					Descriptor:        desc,
					ArchiveDescriptor: archiveDesc,
					Required:          true,
					ArchiveOnly:       archiveDesc.Key.Host != "" && !desc.HasActiveGitHubApp(),
					GitHubOwner:       owner,
				})
			}
			continue
		}
		repo := Repo{
			Platform:     defaultPlatform,
			PlatformHost: app.Host,
			Owner:        app.InstallationAccount,
		}
		desc := c.ResolveGitHubRepoTokenSource(repo)
		archiveDesc := c.ResolveGitHubArchiveTokenSource(repo)
		if githubAppRole(app) == GitHubAppRoleArchive && archiveDesc.Key.Host == "" {
			continue
		}
		if _, ok := seen[desc.Key]; ok {
			continue
		}
		seen[desc.Key] = struct{}{}
		out = append(out, ProviderTokenSource{
			Descriptor:        desc,
			ArchiveDescriptor: archiveDesc,
			Required:          true,
			ArchiveOnly:       archiveDesc.Key.Host != "" && !desc.HasActiveGitHubApp(),
			GitHubOwner:       app.InstallationAccount,
		})
	}
	for _, ownerToken := range c.GitHubOwnerTokens {
		repo := Repo{
			Platform:     defaultPlatform,
			PlatformHost: ownerToken.Host,
			Owner:        ownerToken.Owner,
		}
		desc := c.ResolveGitHubRepoTokenSource(repo)
		if _, ok := seen[desc.Key]; ok {
			continue
		}
		seen[desc.Key] = struct{}{}
		out = append(out, ProviderTokenSource{
			Descriptor:  desc,
			Required:    true,
			GitHubOwner: ownerToken.Owner,
		})
	}
	for _, p := range c.Platforms {
		add(c.TokenSourceForPlatformHost(p.Type, p.Host, "", ""), false)
	}
	add(c.TokenSourceForPlatformHost(
		defaultPlatform, platformpkg.DefaultGitHubHost, "", "",
	), false)
	// Tangled has no account to connect, so importing the first repository
	// needs its client to exist already.
	add(c.TokenSourceForPlatformHost(
		string(platformpkg.KindTangled), platformpkg.DefaultTangledHost, "", "",
	), false)
	return out
}

// CloneTokenDescriptors returns one descriptor per platform host carrying the
// host's ownerless git fallback chain under tokenauth.CloneKey(host).
// Repository-scoped Git operations select credentials by (provider, host,
// owner, name) and never consult this fallback; it exists only for genuinely
// ownerless host operations. When every provider on a hostname agrees on one
// canonical chain, that chain is the fallback; when providers disagree, the
// fallback is disabled (empty chain) because an ownerless operation cannot
// select a provider safely. Every provider chain ends on its CLI credential
// (Forgejo and Gitea share fj's), so providers sharing a hostname agree only
// when their declared tokens and CLI credential match. A
// host whose plans declare no token keeps its CLI-only chain, so a reload
// that removes a token replaces the live clone source's credential instead
// of leaving the removed one active.
func (c *Config) CloneTokenDescriptors() []tokenauth.Descriptor {
	plans := c.ProviderTokenSources()
	indexByHost := make(map[string]int, len(plans))
	chainByHost := make(map[string]string, len(plans))
	out := make([]tokenauth.Descriptor, 0, len(plans))
	for _, plan := range plans {
		host := plan.Descriptor.Key.Host
		idx, ok := indexByHost[host]
		if !ok {
			indexByHost[host] = len(out)
			out = append(out, tokenauth.Descriptor{Key: tokenauth.CloneKey(host)})
			idx = len(out) - 1
		}
		// Managed Git selects scoped GitHub routes by repository identity;
		// only unscoped provider chains participate in the host fallback.
		if plan.Descriptor.Key.Platform == defaultPlatform &&
			plan.Descriptor.Key.Scope != "" {
			continue
		}
		if len(plan.Descriptor.Candidates) == 0 {
			continue
		}
		chain := plan.Descriptor.CanonicalSourceString()
		existing, seen := chainByHost[host]
		if !seen {
			chainByHost[host] = chain
			out[idx].Candidates = plan.Descriptor.Candidates
			continue
		}
		if existing != chain {
			out[idx].Candidates = nil
		}
	}
	return out
}

// ValidateRepoTokenSourceConsistency requires repositories sharing one
// non-GitHub (provider, host) to declare the same effective token chain,
// because those providers resolve API and clone credentials per provider-host
// pair. The check must use each repository's own descriptor:
// ProviderTokenSources deduplicates by key and keeps only the first same-host
// plan, which would hide the conflict. Distinct providers sharing a hostname
// may carry different chains; ownerless host operations lose their fallback
// in that case (see CloneTokenDescriptors) instead of failing validation.
func (c *Config) ValidateRepoTokenSourceConsistency() error {
	if c == nil {
		return nil
	}
	repoSources := make(map[tokenauth.Key]tokenauth.Descriptor, len(c.Repos))
	entries := make(map[tokenauth.Key]string, len(c.Repos))
	for i, r := range c.Repos {
		if r.PlatformOrDefault() == defaultPlatform {
			continue
		}
		effective := c.ResolveRepoTokenSource(r)
		if effective.Key.Host == "" {
			continue
		}
		entry := tokenEntryName(
			fmt.Sprintf("repos[%d] (%s/%s) ", i, r.Owner, r.Name), r.TokenFile, r.TokenEnv,
		)
		prev, ok := repoSources[effective.Key]
		if !ok {
			repoSources[effective.Key] = effective
			entries[effective.Key] = entry
			continue
		}
		if prev.EqualSource(effective) {
			continue
		}
		return fmt.Errorf(
			"conflicting token source for %s host %q: %s vs %s",
			r.PlatformOrDefault(), r.PlatformHostOrDefault(),
			entries[effective.Key], entry,
		)
	}
	return nil
}

func (c *Config) TokenSourceForPlatformHost(
	platform, host, repoTokenEnv, repoTokenFile string,
) tokenauth.Descriptor {
	if c == nil {
		return tokenauth.Descriptor{}
	}
	p, err := normalizePlatform(platform)
	if err != nil {
		return tokenauth.Descriptor{}
	}
	h, err := normalizePlatformHost(p, host)
	if err != nil {
		return tokenauth.Descriptor{}
	}
	desc := tokenauth.Descriptor{Key: tokenauth.Key{Platform: p, Host: h}}
	if platformpkg.IsTangled(p) {
		// Forge reads Tangled anonymously and has no use for a token there.
		desc.Candidates = []tokenauth.Candidate{{Kind: tokenauth.SourceKindAnonymous}}
		return desc
	}
	appendTokenFileEnvCandidates(&desc, repoTokenFile, repoTokenEnv)
	// GitHub App installations are account-scoped and therefore belong only
	// on repository or owner routes built by ResolveGitHubRepoTokenSource.
	// An ownerless host fallback must remain PAT/gh-only so its authenticated
	// credential and identity-scoped rate accounting cannot disagree.
	c.appendPlatformTokenCandidates(&desc, p, h)
	if defaultTokenEnv, ok := defaultTokenEnvForPlatformHost(p, h); ok {
		desc.Candidates = append(desc.Candidates, tokenauth.Candidate{
			Kind:    tokenauth.SourceKindEnv,
			EnvName: defaultTokenEnv,
		})
	}
	if p == string(platformpkg.KindBitbucket) && h == platformpkg.DefaultBitbucketHost {
		desc.Candidates = append(desc.Candidates, tokenauth.Candidate{Kind: tokenauth.SourceKindBitbucketEnv, Host: h})
	}
	// Every non-GitHub provider ends on its host-scoped CLI credential, so a
	// user logged in with glab or fj needs no token_env for that host.
	if kind := cliSourceKindForPlatform(p); kind != "" {
		desc.Candidates = append(desc.Candidates, tokenauth.Candidate{
			Kind: kind,
			Host: h,
		})
	}
	if p == defaultPlatform {
		// github_token_env is a github.com-only default, mirroring the
		// other public-host defaults. Appending it for Enterprise or
		// self-hosted GitHub hosts would send the public-GitHub token to
		// whatever host the config names; those hosts must configure
		// repo/platform token_env or token_file, or rely on gh's
		// host-scoped credential below.
		if c.GitHubTokenEnv != "" && h == platformpkg.DefaultGitHubHost {
			desc.Candidates = append(desc.Candidates, tokenauth.Candidate{
				Kind:    tokenauth.SourceKindEnv,
				EnvName: c.GitHubTokenEnv,
			})
		}
		desc.Candidates = append(desc.Candidates, tokenauth.Candidate{
			Kind: tokenauth.SourceKindGitHubCLI,
			Host: h,
		})
	}
	return desc
}

func defaultTokenEnvForPlatformHost(platform, host string) (string, bool) {
	switch platform {
	case string(platformpkg.KindBitbucket):
		return "KENN_FORGE_BITBUCKET_TOKEN", host == platformpkg.DefaultBitbucketHost
	case string(platformpkg.KindForgejo):
		return defaultForgejoTokenEnv, host == platformpkg.DefaultForgejoHost
	case string(platformpkg.KindGitea):
		return defaultGiteaTokenEnv, host == platformpkg.DefaultGiteaHost
	default:
		return "", false
	}
}

// TokenEnvNames returns every env var name that may hold a provider
// token according to this config. Used by the runtime sanitizer to
// strip tokens from launched session environments.
func (c *Config) TokenEnvNames() []string {
	if c == nil {
		return nil
	}
	names := make(
		[]string, 0, 1+len(c.Repos)+len(c.Platforms)+len(c.GitHubOwnerTokens),
	)
	if c.GitHubTokenEnv != "" {
		names = appendTokenEnvName(names, c.GitHubTokenEnv)
	}
	if c.Remote != nil {
		names = appendTokenEnvName(names, c.Remote.TokenEnv)
	}
	for _, item := range c.GitHubOwnerTokens {
		names = appendTokenEnvName(names, item.TokenEnv)
	}
	for _, p := range c.Platforms {
		names = appendTokenEnvNamesFromDescriptor(
			names,
			c.TokenSourceForPlatformHost(p.Type, p.Host, "", ""),
		)
	}
	for _, r := range c.Repos {
		names = appendTokenEnvNamesFromDescriptor(
			names,
			c.TokenSourceForPlatformHost(
				r.PlatformOrDefault(),
				r.PlatformHostOrDefault(),
				"",
				"",
			),
		)
	}
	for _, r := range c.Repos {
		names = appendTokenEnvNamesFromDescriptor(names, c.ResolveRepoTokenSource(r))
	}
	// Explicitly declared names are collected verbatim as well:
	// descriptor resolution returns nothing for invalid provider
	// identities, and a rejected candidate's declared credential names
	// must still reach strip accumulation and collision validation.
	for _, p := range c.Platforms {
		names = appendTokenEnvName(names, strings.TrimSpace(p.TokenEnv))
	}
	for _, r := range c.Repos {
		names = appendTokenEnvName(names, strings.TrimSpace(r.TokenEnv))
	}
	return names
}

func appendTokenEnvNamesFromDescriptor(
	names []string,
	desc tokenauth.Descriptor,
) []string {
	for _, candidate := range desc.Candidates {
		if candidate.Kind == tokenauth.SourceKindBitbucketEnv {
			names = appendTokenEnvName(names, "BKT_TOKEN")
		}
		if candidate.Kind == tokenauth.SourceKindEnv {
			names = appendTokenEnvName(names, candidate.EnvName)
		}
	}
	return names
}

func (c *Config) normalizeTokenFilePaths(configDir string) {
	for i := range c.GitHubOwnerTokens {
		c.GitHubOwnerTokens[i].TokenFile = normalizeTokenFilePath(
			configDir, c.GitHubOwnerTokens[i].TokenFile,
		)
	}
	for i := range c.Platforms {
		c.Platforms[i].TokenFile = normalizeTokenFilePath(configDir, c.Platforms[i].TokenFile)
	}
	for i := range c.Repos {
		c.Repos[i].TokenFile = normalizeTokenFilePath(configDir, c.Repos[i].TokenFile)
	}
	for i := range c.GitHubApps {
		c.GitHubApps[i].PrivateKeyPath = normalizeTokenFilePath(
			configDir, c.GitHubApps[i].PrivateKeyPath,
		)
	}
	if c.Fleet.Hub != nil {
		c.Fleet.Hub.EnrollmentSecretFile = normalizeTokenFilePath(
			configDir, c.Fleet.Hub.EnrollmentSecretFile,
		)
	}
	for i := range c.Fleet.DeclaredSpokes {
		c.Fleet.DeclaredSpokes[i].EnrollmentSecretFile = normalizeTokenFilePath(
			configDir, c.Fleet.DeclaredSpokes[i].EnrollmentSecretFile,
		)
	}
}

func normalizeTokenFilePath(configDir, raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if raw == "~" {
		return homeDir()
	}
	if suffix, ok := strings.CutPrefix(raw, "~/"); ok {
		return filepath.Join(homeDir(), suffix)
	}
	if filepath.IsAbs(raw) {
		return filepath.Clean(raw)
	}
	return filepath.Clean(filepath.Join(configDir, raw))
}

func appendTokenEnvName(names []string, name string) []string {
	if name == "" || slices.Contains(names, name) {
		return names
	}
	return append(names, name)
}

var execCommand = procutil.CommandContext

// ghAuthExecTimeout bounds each gh subprocess invocation. gh auth
// token is a local lookup and returns in milliseconds; 5s is generous
// and prevents a hung gh from stalling startup. A var rather than a
// const only so tests driving fake gh scripts can relax it: under a
// fully loaded parallel suite run, spawning the fake can exceed 5s and
// the kill then masquerades as gh behavior.
var ghAuthExecTimeout = 5 * time.Second

// ghAuthTokenForHost returns the token gh has stored for host, or "".
// Older gh versions that do not recognize --hostname trigger a fallback
// to bare `gh auth token` only when host is the default github.com.
// Any other host returns empty without retry so the caller surfaces a
// missing-token error rather than the wrong host's token.
func ghAuthTokenForHost(host string) string {
	ctx, cancel := context.WithTimeout(context.Background(), ghAuthExecTimeout)
	defer cancel()
	token, _ := GitHubCLITokenForHost(ctx, host)
	return token
}

func GitHubCLITokenForHost(ctx context.Context, host string) (string, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, ghAuthExecTimeout)
		defer cancel()
	}
	out, stderr, err := runGHAuthToken(ctx, "--hostname", host)
	if err == nil {
		return strings.TrimSpace(string(out)), nil
	}
	if host == platformpkg.DefaultGitHubHost &&
		isUnsupportedHostnameFlag(err, stderr) {
		out, _, err = runGHAuthToken(ctx)
		if err == nil {
			return strings.TrimSpace(string(out)), nil
		}
	}
	return "", nil
}

// runGHAuthToken invokes `gh auth token` with the given extra args
// under ctx. stderr is captured explicitly so the caller can inspect
// the rejection text from older gh versions (cmd.Output() only fills
// *ExitError.Stderr when cmd.Stderr is unset).
func runGHAuthToken(ctx context.Context, extraArgs ...string) ([]byte, []byte, error) {
	args := append([]string{"auth", "token"}, extraArgs...)
	cmd := execCommand(ctx, "gh", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	return out, stderr.Bytes(), err
}

// isUnsupportedHostnameFlag reports whether the gh invocation failed
// specifically because the installed gh does not recognize the
// --hostname flag (cobra/pflag rejection text). Missing-binary,
// context-deadline, auth-failure, and unrelated nonzero exits all
// return false so the caller does not retry bare.
func isUnsupportedHostnameFlag(err error, stderr []byte) bool {
	if _, ok := errors.AsType[*exec.ExitError](err); !ok {
		return false
	}
	text := string(stderr)
	return strings.Contains(text, "unknown flag: --hostname") ||
		strings.Contains(text, "unknown shorthand flag")
}

// BudgetPerHour returns the effective hourly sync ceiling for one provider. Zero
// means unset, so it resolves to the provider's default rather than a ceiling
// that refuses every request.
func (c *Config) BudgetPerHour(kind platformpkg.Kind) int {
	switch {
	case c.SyncBudgetPerHour != 0:
		return c.SyncBudgetPerHour
	case kind == platformpkg.KindGitHub:
		return defaultGitHubSyncBudgetPerHour
	default:
		return defaultSyncBudgetPerHour
	}
}

func (c *Config) ListenAddr() string {
	return net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
}

// BindHostKey returns the canonical (Host, Port) key for the bind
// address, populated by Validate. The zero HostKey is returned for
// configs that were not validated (e.g. test literals that omit
// Host/Port); callers should use HostKey.Valid() to gate behavior.
func (c *Config) BindHostKey() HostKey {
	return c.parsedBindKey
}

// ParsedAllowedHosts returns the canonicalised allowlist, populated
// by Validate. The returned slice is a defensive copy.
func (c *Config) ParsedAllowedHosts() []HostKey {
	return append([]HostKey(nil), c.parsedAllowedHosts...)
}

func (c *Config) DBPath() string {
	return filepath.Join(c.DataDir, "forge.db")
}

// RoborevAuthKey returns the startup-only daemon credential. It is never serialized.
func (c *Config) RoborevAuthKey() string {
	return c.roborevAuthKey
}

// RoborevEndpoint returns the configured roborev daemon endpoint,
// falling back to the default localhost address.
func (c *Config) RoborevEndpoint() string {
	if c.Roborev.Endpoint != "" {
		return c.Roborev.Endpoint
	}
	return "http://127.0.0.1:7373"
}

// DefaultTmuxCommand returns the command + argv prefix used to invoke
// tmux when no [tmux] command is configured. The -L socket isolates
// kenn-forge sessions on a dedicated tmux server so heavy Forge
// activity does not contend with the user's global tmux server. The
// returned slice is a fresh copy, safe to append to.
func DefaultTmuxCommand() []string {
	return []string{"tmux", "-L", "kenn-forge"}
}

// IsDefaultTmuxCommand reports whether command selects Forge's dedicated tmux
// server. An empty command uses that default through TmuxCommand.
func IsDefaultTmuxCommand(command []string) bool {
	return len(command) == 0 || slices.Equal(command, DefaultTmuxCommand())
}

// tmuxNonSecretEnvVars names every variable admitted into tmux client
// environments and, transitively, the tmux server's permanently
// retained spawn environment — exact names only, never prefixes, which
// a secret could hide under. Because these values are deliberately
// non-secret, config validation rejects token env names that collide
// with them: a running tmux server retains its spawn environment, so a
// name on this list could never be scrubbed once declared secret.
var tmuxNonSecretEnvVars = []string{
	"COLORTERM",
	"EDITOR",
	"HOME",
	// Locale: LANG/LANGUAGE plus the POSIX and glibc LC_* categories.
	"LANG",
	"LANGUAGE",
	"LC_ADDRESS",
	"LC_ALL",
	"LC_COLLATE",
	"LC_CTYPE",
	"LC_IDENTIFICATION",
	"LC_MEASUREMENT",
	"LC_MESSAGES",
	"LC_MONETARY",
	"LC_NAME",
	"LC_NUMERIC",
	"LC_PAPER",
	"LC_TELEPHONE",
	"LC_TIME",
	"LESS",
	"LOGNAME",
	"NO_COLOR",
	"PAGER",
	"PATH",
	"SHELL",
	"SSH_AUTH_SOCK",
	"TERM",
	"TMP",
	"TMPDIR",
	// tmux resolves -L sockets under TMUX_TMPDIR; dropping it would
	// route the tmux client to a different server than the manager
	// owns.
	"TMUX_TMPDIR",
	"TEMP",
	"USER",
	"VISUAL",
	// XDG base directories and session identity.
	"XDG_CACHE_HOME",
	"XDG_CONFIG_DIRS",
	"XDG_CONFIG_HOME",
	"XDG_CURRENT_DESKTOP",
	"XDG_DATA_DIRS",
	"XDG_DATA_HOME",
	"XDG_RUNTIME_DIR",
	"XDG_SEAT",
	"XDG_SESSION_CLASS",
	"XDG_SESSION_DESKTOP",
	"XDG_SESSION_ID",
	"XDG_SESSION_TYPE",
	"XDG_STATE_HOME",
	"XDG_VTNR",
}

// IsTmuxNonSecretEnvVar reports whether name belongs to the non-secret
// environment contract for tmux clients and terminal sessions. The
// comparison is case-insensitive on every platform because this
// predicate REJECTS: token names may never collide with a reserved name
// in any casing (Windows resolves env names case-insensitively), and
// over-rejection is safe. Environment ADMISSION must not use this
// predicate on case-sensitive platforms — use
// IsTmuxNonSecretEnvVarExact there, or a Unix variable literally named
// "editor" would be admitted into tmux's retained environment.
func IsTmuxNonSecretEnvVar(name string) bool {
	return slices.ContainsFunc(tmuxNonSecretEnvVars, func(v string) bool {
		return strings.EqualFold(v, name)
	})
}

// IsTmuxNonSecretEnvVarExact is the exact-case admission predicate for
// case-sensitive platforms.
func IsTmuxNonSecretEnvVarExact(name string) bool {
	return slices.Contains(tmuxNonSecretEnvVars, name)
}

// TmuxCommand returns the command + argv prefix used to invoke tmux.
// Defaults to DefaultTmuxCommand when c is nil or the setting is
// unconfigured. An explicitly configured command is returned verbatim, but
// still identifies the tmux server Forge owns and configures. The returned
// slice is a copy, safe to append to.
func (c *Config) TmuxCommand() []string {
	if c == nil || len(c.Tmux.Command) == 0 {
		return DefaultTmuxCommand()
	}
	return slices.Clone(c.Tmux.Command)
}

// ShellCommand returns the configured shell command + argv prefix
// used when ensuring a workspace's plain shell session, or nil when
// unset. nil means the runtime falls back to the user's $SHELL (or
// /bin/sh). The returned slice is a copy, safe to append to.
func (c *Config) ShellCommand() []string {
	if c == nil || len(c.Shell.Command) == 0 {
		return nil
	}
	return slices.Clone(c.Shell.Command)
}

// TerminalBackend returns the multiplexer new workspaces use: "tmux" unless
// the host opted in to "rex".
func (c *Config) TerminalBackend() string {
	if c == nil || c.Terminal.Backend == "" {
		return DefaultTerminalBackend
	}
	return c.Terminal.Backend
}

// TerminalRexEndpoint returns the Rex endpoint override as unix://PATH, or
// empty when Forge should find the account's own Rex server.
func (c *Config) TerminalRexEndpoint() string {
	if c == nil {
		return ""
	}
	return c.Terminal.RexEndpoint
}

// NormalizeTerminalBackend trims and validates a terminal.backend value.
// Empty defaults to "tmux".
func NormalizeTerminalBackend(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", TerminalBackendTmux:
		return TerminalBackendTmux, nil
	case TerminalBackendRex:
		return TerminalBackendRex, nil
	default:
		return "", fmt.Errorf("terminal.backend must be %q or %q", TerminalBackendTmux, TerminalBackendRex)
	}
}

// NormalizeRexEndpoint canonicalizes a terminal.rex_endpoint override to
// unix://PATH. It accepts an absolute socket path with or without the unix://
// prefix. Empty means Forge finds the account's own Rex server.
func NormalizeRexEndpoint(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	socket := trimmed
	if rest, ok := strings.CutPrefix(trimmed, "unix://"); ok {
		unescaped, err := url.PathUnescape(rest)
		if err != nil {
			return "", errors.New("terminal.rex_endpoint must be an absolute socket path")
		}
		socket = unescaped
	}
	if !filepath.IsAbs(socket) {
		return "", errors.New("terminal.rex_endpoint must be an absolute socket path")
	}
	return (&url.URL{Scheme: "unix", Path: socket}).String(), nil
}

// TerminalTmuxMouseEnabled reports whether Forge-managed tmux sessions should
// enable mouse handling. It defaults to true for omitted and nil configs.
func (c *Config) TerminalTmuxMouseEnabled() bool {
	return c == nil || c.Terminal.TmuxMouse == nil || *c.Terminal.TmuxMouse
}

// TerminalGraphicsEnabled reports whether Forge-managed terminals should
// decode images and configure tmux graphics support. It defaults to true for
// omitted and nil configs.
func (c *Config) TerminalGraphicsEnabled() bool {
	return c == nil || c.Terminal.Graphics == nil || *c.Terminal.Graphics
}

// TmuxAgentSessionsEnabled reports whether runtime agent launches
// should prefer tmux-backed sessions. Defaults to true so agent
// activity is visible to tmux-based workspace fingerprinting.
func (c *Config) TmuxAgentSessionsEnabled() bool {
	return c == nil ||
		c.Tmux.AgentSessions == nil ||
		*c.Tmux.AgentSessions
}

// IssueWorkspaceBranchSlugEnabled reports whether new issue
// workspaces should derive a title slug onto their branch name.
// Defaults to true (the "slug" style); returns false for "bare".
func (c *Config) IssueWorkspaceBranchSlugEnabled() bool {
	if c == nil {
		return true
	}
	switch strings.TrimSpace(c.IssueWorkspaceBranchStyle) {
	case "", IssueWorkspaceBranchStyleSlug:
		return true
	case IssueWorkspaceBranchStyleBare:
		return false
	default:
		return true
	}
}

func reposForSave(repos []Repo, defaultGitHubHost string) []Repo {
	if repos == nil {
		return nil
	}
	out := make([]Repo, len(repos))
	copy(out, repos)
	for i := range out {
		if out[i].Platform == defaultPlatform {
			out[i].Platform = ""
		}
		if out[i].PlatformOrDefault() == defaultPlatform &&
			out[i].PlatformHost == defaultPlatformHost &&
			defaultGitHubHost == defaultPlatformHost {
			out[i].PlatformHost = ""
		}
	}
	return out
}

// configFile is the subset of Config written to disk.
type configFile struct {
	AirplaneMode                bool                     `toml:"airplane_mode,omitempty"`
	SyncInterval                string                   `toml:"sync_interval"`
	ActivePRRefreshInterval     string                   `toml:"active_pr_refresh_interval"`
	ActivePRHotWindow           string                   `toml:"active_pr_hot_window"`
	ActivePRWarmRefreshInterval string                   `toml:"active_pr_warm_refresh_interval"`
	ActivePRWindow              string                   `toml:"active_pr_window"`
	GitHubTokenEnv              string                   `toml:"github_token_env"`
	DefaultPlatformHost         string                   `toml:"default_platform_host,omitempty"`
	Host                        string                   `toml:"host"`
	Port                        int                      `toml:"port"`
	SyncBudgetPerHour           int                      `toml:"sync_budget_per_hour,omitempty"`
	SSEBufferSize               int                      `toml:"sse_buffer_size,omitempty"`
	BasePath                    string                   `toml:"base_path,omitempty"`
	DataDir                     string                   `toml:"data_dir,omitempty"`
	IssueWorkspaceBranchStyle   string                   `toml:"issue_workspace_branch_style,omitempty"`
	AllowedHosts                []string                 `toml:"allowed_hosts,omitempty"`
	TrustReverseProxy           bool                     `toml:"trust_reverse_proxy,omitempty"`
	Repos                       []Repo                   `toml:"repos"`
	RepoPresets                 []RepoPreset             `toml:"repo_presets,omitempty"`
	PinnedFilters               []PinnedFilter           `toml:"pinned_filters,omitempty"`
	KataProjects                []KataProjectRepoMapping `toml:"kata_projects,omitempty"`
	Platforms                   []PlatformConfig         `toml:"platforms,omitempty"`
	GitHubOwnerTokens           []GitHubOwnerTokenConfig `toml:"github_owner_tokens,omitempty"`
	GitHubApps                  []GitHubAppConfig        `toml:"github_apps,omitempty"`
	Activity                    Activity                 `toml:"activity"`
	Notifications               Notifications            `toml:"notifications,omitempty"`
	Relays                      []Relay                  `toml:"relay,omitempty"`
	Terminal                    Terminal                 `toml:"terminal,omitempty"`
	ACP                         ACP                      `toml:"acp,omitempty"`
	Modes                       ModeVisibility           `toml:"modes,omitempty"`
	Agents                      []Agent                  `toml:"agents,omitempty"`
	QuickActions                []QuickAction            `toml:"quick_actions,omitempty"`
	ExternalContext             []ExternalContextSource  `toml:"external_context,omitempty"`
	DocFolders                  []DocFolder              `toml:"doc_folders,omitempty"`
	Roborev                     Roborev                  `toml:"roborev,omitempty"`
	PullRequests                PullRequests             `toml:"pull_requests,omitempty"`
	Detail                      Detail                   `toml:"detail,omitempty"`
	Workspaces                  Workspaces               `toml:"workspaces,omitempty"`
	Issues                      Issues                   `toml:"issues,omitempty"`
	Tmux                        Tmux                     `toml:"tmux,omitempty"`
	Shell                       Shell                    `toml:"shell,omitempty"`
	Fleet                       Fleet                    `toml:"fleet,omitempty"`
	API                         API                      `toml:"api,omitempty"`
	MCP                         MCP                      `toml:"mcp,omitempty"`
	Remote                      *Remote                  `toml:"remote,omitempty"`
	ExecutionWorker             ExecutionWorker          `toml:"execution_worker,omitempty"`
	Devboxes                    Devboxes                 `toml:"devboxes,omitempty"`
	Embeddings                  *embedconfig.Embedder    `toml:"embeddings,omitempty"`
	LocalEmbeddings             string                   `toml:"local_embeddings,omitempty"`
	SearchByMeaningOff          bool                     `toml:"search_by_meaning_off,omitempty"`
}

// CheckSavable reports whether Save could replace the config at path. It
// leaves the config unchanged but, like Save, creates a missing directory.
func CheckSavable(path string) error {
	file, err := createConfigReplacement(path)
	if err != nil {
		return err
	}
	return file.Abort()
}

// createConfigReplacement opens the temporary file that atomically replaces
// the config at path. A symlinked config is written through to its target.
func createConfigReplacement(path string) (*atomicfile.File, error) {
	savePath := path
	info, err := os.Lstat(path)
	if err == nil && info.Mode()&os.ModeSymlink != 0 {
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return nil, fmt.Errorf("resolving config symlink: %w", err)
		}
		savePath = resolved
	} else if err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("checking config path: %w", err)
	}

	dir := filepath.Dir(savePath)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("creating config directory: %w", err)
		}
	}
	file, err := atomicfile.Create(savePath, atomicfile.WithPrivate())
	if err != nil {
		return nil, fmt.Errorf("creating temp config: %w", err)
	}
	return file, nil
}

// Save writes the current config to the given path. It returns an
// UnloadedEditsError, and writes nothing, when the file has edits that this
// config was not loaded from.
func (c *Config) Save(path string) error {
	cfg := c.copyForSave()
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("validating config: %w", err)
	}
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	synced := cfg.file != nil && cfg.file.path == path
	if synced && err == nil && cfg.file.sum != sha256.Sum256(data) {
		return cfg.refuseSave(data)
	}
	after, err := cfg.fileForm(path)
	if err != nil {
		return err
	}
	if len(data) != 0 {
		data, err = editConfig(path, data, after, cfg.RuntimeOverrides())
		if err != nil {
			return fmt.Errorf("editing config: %w", err)
		}
	} else {
		data, err = encodeConfig(after)
		if err != nil {
			return err
		}
	}
	if err := publishConfig(path, data); err != nil {
		return err
	}
	if synced {
		cfg.file.sum = sha256.Sum256(data)
	}
	return nil
}

func publishConfig(path string, data []byte) error {
	file, err := createConfigReplacement(path)
	if err != nil {
		return err
	}
	defer func() { _ = file.Abort() }()
	if _, err := file.Write(data); err != nil {
		return fmt.Errorf("writing config: %w", err)
	}
	// ErrPublished means the new config is already in place and only a
	// later directory fsync failed; callers must not roll back.
	if err := file.Commit(); err != nil && !errors.Is(err, atomicfile.ErrPublished) {
		return fmt.Errorf("renaming temp config: %w", err)
	}
	return nil
}

func (cfg *Config) fileForm(path string) (configFile, error) {
	if err := cfg.restoreRuntimeFileValues(path); err != nil {
		return configFile{}, err
	}
	f := configFile{
		AirplaneMode:                cfg.AirplaneMode,
		SyncInterval:                cfg.SyncInterval,
		ActivePRRefreshInterval:     cfg.ActivePRRefreshInterval,
		ActivePRHotWindow:           cfg.ActivePRHotWindow,
		ActivePRWarmRefreshInterval: cfg.ActivePRWarmRefreshInterval,
		ActivePRWindow:              cfg.ActivePRWindow,
		GitHubTokenEnv:              cfg.GitHubTokenEnv,
		DefaultPlatformHost:         cfg.DefaultPlatformHost,
		Host:                        cfg.Host,
		Port:                        cfg.Port,
		AllowedHosts:                slices.Clone(cfg.AllowedHosts),
		TrustReverseProxy:           cfg.TrustReverseProxy,
		Repos:                       reposForSave(cfg.Repos, cfg.DefaultPlatformHost),
		RepoPresets:                 cloneRepoPresets(cfg.RepoPresets),
		PinnedFilters:               slices.Clone(cfg.PinnedFilters),
		KataProjects:                slices.Clone(cfg.KataProjects),
		Platforms:                   cfg.Platforms,
		GitHubOwnerTokens:           cfg.GitHubOwnerTokens,
		GitHubApps:                  cfg.GitHubApps,
		Activity:                    cfg.Activity,
		Notifications:               cfg.Notifications,
		Relays:                      cfg.Relays,
		Terminal:                    cfg.Terminal,
		ACP:                         cfg.ACP,
		Modes:                       cfg.Modes,
		Agents:                      cfg.Agents,
		QuickActions:                cfg.QuickActions,
		ExternalContext:             cfg.ExternalContext,
		DocFolders:                  cfg.DocFolders,
		Roborev:                     cfg.Roborev,
		PullRequests:                cfg.PullRequests,
		Detail:                      cfg.Detail,
		Workspaces:                  cfg.Workspaces,
		Issues:                      cfg.Issues,
		Tmux:                        cfg.Tmux,
		Shell:                       cfg.Shell,
		Fleet:                       cfg.Fleet,
		API:                         cfg.API,
		MCP:                         cfg.MCP,
		Remote:                      cfg.Remote,
		ExecutionWorker:             cfg.ExecutionWorker,
		Devboxes:                    cfg.Devboxes,
		LocalEmbeddings:             cfg.LocalEmbeddings,
		SearchByMeaningOff:          cfg.SearchByMeaningOff,
		SyncBudgetPerHour:           cfg.SyncBudgetPerHour,
	}
	if cfg.Embeddings != (embedconfig.Embedder{}) {
		embeddings := cfg.Embeddings
		f.Embeddings = &embeddings
	}
	if cfg.DefaultPlatformHost == defaultPlatformHost {
		f.DefaultPlatformHost = ""
	}
	if cfg.SSEBufferSize != 0 && cfg.SSEBufferSize != defaultSSEBufferSize {
		f.SSEBufferSize = cfg.SSEBufferSize
	}
	if cfg.BasePath != defaultBasePath {
		f.BasePath = cfg.BasePath
	}
	if cfg.DataDir != DefaultDataDir() {
		f.DataDir = cfg.DataDir
	}
	if cfg.IssueWorkspaceBranchStyle != defaultIssueWorkspaceBranchStyle {
		f.IssueWorkspaceBranchStyle = cfg.IssueWorkspaceBranchStyle
	}

	return f, nil
}

func (c *Config) copyForSave() Config {
	if c == nil {
		return Config{}
	}
	cfg := *c
	cfg.Repos = slices.Clone(c.Repos)
	cfg.RepoPresets = cloneRepoPresets(c.RepoPresets)
	cfg.PinnedFilters = slices.Clone(c.PinnedFilters)
	cfg.KataProjects = slices.Clone(c.KataProjects)
	cfg.Platforms = slices.Clone(c.Platforms)
	cfg.AllowedHosts = slices.Clone(c.AllowedHosts)
	cfg.GitHubOwnerTokens = slices.Clone(c.GitHubOwnerTokens)
	cfg.GitHubApps = slices.Clone(c.GitHubApps)
	for i := range cfg.GitHubApps {
		cfg.GitHubApps[i].SelectedRepos = slices.Clone(cfg.GitHubApps[i].SelectedRepos)
	}
	cfg.DocFolders = slices.Clone(c.DocFolders)
	cfg.Agents = slices.Clone(c.Agents)
	cfg.QuickActions = slices.Clone(c.QuickActions)
	for i := range cfg.QuickActions {
		cfg.QuickActions[i].ACPOptions = maps.Clone(c.QuickActions[i].ACPOptions)
	}
	cfg.ExternalContext = slices.Clone(c.ExternalContext)
	for i := range cfg.ExternalContext {
		cfg.ExternalContext[i].Command = slices.Clone(c.ExternalContext[i].Command)
	}
	cfg.Relays = CloneRelays(c.Relays)
	cfg.API.TailscaleServe.AllowedUsers = slices.Clone(c.API.TailscaleServe.AllowedUsers)
	if c.Fleet.Hub != nil {
		hub := *c.Fleet.Hub
		cfg.Fleet.Hub = &hub
	}
	cfg.Fleet.Members = slices.Clone(c.Fleet.Members)
	cfg.Fleet.DeclaredSpokes = slices.Clone(c.Fleet.DeclaredSpokes)
	if cfg.SyncInterval == "" {
		cfg.SyncInterval = defaultSyncInterval
	}
	if cfg.ActivePRHotWindow == "" {
		cfg.ActivePRHotWindow = defaultActivePRHotWindow
	}
	if cfg.ActivePRWarmRefreshInterval == "" {
		cfg.ActivePRWarmRefreshInterval = defaultActivePRWarmRefreshInterval
	}
	if cfg.ActivePRRefreshInterval == "" {
		cfg.ActivePRRefreshInterval = defaultActivePRRefreshInterval
	}
	if cfg.ActivePRWindow == "" {
		cfg.ActivePRWindow = defaultActivePRWindow
	}
	if cfg.DefaultPlatformHost == "" {
		cfg.DefaultPlatformHost = defaultPlatformHost
	}
	if cfg.Host == "" {
		cfg.Host = defaultHost
	}
	if cfg.DataDir == "" {
		cfg.DataDir = DefaultDataDir()
	}
	cfg.Modes = cfg.Modes.WithDefaults()
	if cfg.Activity.ViewMode == "" {
		cfg.Activity.ViewMode = defaultViewMode
	}
	if cfg.Activity.TimeRange == "" {
		cfg.Activity.TimeRange = defaultTimeRange
	}
	if cfg.Activity.DefaultBranchRetentionDays == 0 {
		cfg.Activity.DefaultBranchRetentionDays = defaultBranchActivityRetentionDays
	}
	if cfg.Activity.DefaultBranchMaxCommits == 0 {
		cfg.Activity.DefaultBranchMaxCommits = defaultBranchActivityMaxCommits
	}
	if cfg.SSEBufferSize == 0 {
		cfg.SSEBufferSize = defaultSSEBufferSize
	}
	if cfg.BasePath == "" {
		cfg.BasePath = defaultBasePath
	}
	if strings.TrimSpace(cfg.IssueWorkspaceBranchStyle) == "" {
		cfg.IssueWorkspaceBranchStyle = defaultIssueWorkspaceBranchStyle
	}
	return cfg
}
