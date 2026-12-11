// Package devbox implements the account and connection contracts for execution workers.
package devbox

import (
	"context"
	"crypto/rsa"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v93/github"
	"go.kenn.io/forge/githubapp"
	"go.kenn.io/forge/internal/tracing"
)

type Account struct {
	UID          uint32 `toml:"uid" json:"uid"`
	GitHubUserID int64  `toml:"github_user_id" json:"github_user_id"`
	Login        string `toml:"login" json:"login"`
	CommitName   string `toml:"commit_name" json:"commit_name"`
	CommitEmail  string `toml:"commit_email" json:"commit_email"`
	// Service marks a non-human account that acts as the App's bot identity.
	// Its GitHubUserID is the bot user ID, and it skips the human membership
	// and repository permission checks.
	Service bool `toml:"service" json:"service"`
	// WriteRepositoryIDs and ReadRepositoryIDs admit a service account's
	// organization repositories by GitHub repository ID. The broker refuses
	// service accounts every personal account repository and every contributor
	// fork outside configured organizations. Write admits every profile; read
	// admits only fetches. Developers' GitHub permissions decide their access.
	WriteRepositoryIDs []int64 `toml:"write_repository_ids" json:"write_repository_ids"`
	ReadRepositoryIDs  []int64 `toml:"read_repository_ids" json:"read_repository_ids"`
}

const (
	AccountTypeOrganization = "Organization"
	AccountTypeUser         = "User"
)

type Installation struct {
	AppID          int64  `toml:"app_id"`
	InstallationID int64  `toml:"installation_id"`
	Account        string `toml:"account"`
	AccountID      int64  `toml:"account_id"`
	AccountType    string `toml:"account_type"`
	PrivateKeyFile string `toml:"private_key_file"`
}

type BrokerConfig struct {
	Socket        string         `toml:"socket"`
	Installations []Installation `toml:"installations"`
	Accounts      []Account      `toml:"accounts"`
}

type CredentialRequest struct {
	Repository string `json:"repository" minLength:"3" doc:"GitHub owner/name"`
	Profile    string `json:"profile" enum:"git,push,pr"`
}

type Credential struct {
	Token         string    `json:"token"`
	AppSlug       string    `json:"app_slug"`
	ExpiresAt     time.Time `json:"expires_at"`
	Writable      bool      `json:"writable"`
	GitHubUserID  int64     `json:"github_user_id"`
	RepositoryID  int64     `json:"repository_id"`
	DefaultBranch string    `json:"default_branch"`
}

type brokerCacheKey struct {
	installationID int64
	repository     string
	profile        string
}

type brokerInstallation struct {
	Installation
	key *rsa.PrivateKey
}

// Broker holds installation tokens only in memory. Account admission is checked
// again before a cached token is returned to a caller.
type Broker struct {
	config        BrokerConfig
	installations []brokerInstallation
	apps          *githubapp.Client
	client        *http.Client
	base          *url.URL
	mu            sync.Mutex
	cache         map[brokerCacheKey]*githubapp.InstallationToken
}

func NewBroker(cfg BrokerConfig) (*Broker, error) {
	if cfg.Socket == "" || len(cfg.Installations) == 0 {
		return nil, errors.New("broker requires a socket and at least one GitHub App installation")
	}
	seenAccounts := make(map[string]bool, len(cfg.Installations))
	seenAccountIDs := make(map[int64]bool, len(cfg.Installations))
	seenInstallationIDs := make(map[int64]bool, len(cfg.Installations))
	loadedKeys := make(map[string]*rsa.PrivateKey, len(cfg.Installations))
	installations := make([]brokerInstallation, 0, len(cfg.Installations))
	normalizedInstallations := make([]Installation, 0, len(cfg.Installations))
	for _, inst := range cfg.Installations {
		if inst.AppID <= 0 || inst.InstallationID <= 0 || inst.AccountID <= 0 ||
			!validRouteSegment(inst.Account) || inst.PrivateKeyFile == "" {
			return nil, errors.New("broker installation requires positive App, installation, and account IDs, account login, and private_key_file")
		}
		accountType, err := normalizeAccountType(inst.AccountType)
		if err != nil {
			return nil, err
		}
		lowerAccount := strings.ToLower(inst.Account)
		if seenAccounts[lowerAccount] || seenAccountIDs[inst.AccountID] || seenInstallationIDs[inst.InstallationID] {
			return nil, errors.New("broker installations require unique accounts, account IDs, and installation IDs")
		}
		seenAccounts[lowerAccount] = true
		seenAccountIDs[inst.AccountID] = true
		seenInstallationIDs[inst.InstallationID] = true
		key, ok := loadedKeys[inst.PrivateKeyFile]
		if !ok {
			pem, err := os.ReadFile(inst.PrivateKeyFile)
			if err != nil {
				return nil, fmt.Errorf("read App private key: %w", err)
			}
			key, err = githubapp.ParsePrivateKey(pem)
			if err != nil {
				return nil, err
			}
			loadedKeys[inst.PrivateKeyFile] = key
		}
		inst.AccountType = accountType
		normalizedInstallations = append(normalizedInstallations, inst)
		installations = append(installations, brokerInstallation{Installation: inst, key: key})
	}
	uids := make(map[uint32]bool, len(cfg.Accounts))
	users := make(map[int64]bool, len(cfg.Accounts))
	accounts := make([]Account, 0, len(cfg.Accounts))
	for _, account := range cfg.Accounts {
		if account.UID == 0 || account.GitHubUserID <= 0 || uids[account.UID] || users[account.GitHubUserID] {
			return nil, errors.New("broker accounts require unique non-root UIDs and GitHub user IDs")
		}
		uids[account.UID], users[account.GitHubUserID] = true, true
		if err := validateRepositoryGrants(account); err != nil {
			return nil, err
		}
		account.WriteRepositoryIDs = slices.Clone(account.WriteRepositoryIDs)
		account.ReadRepositoryIDs = slices.Clone(account.ReadRepositoryIDs)
		accounts = append(accounts, account)
	}
	cfg.Installations = normalizedInstallations
	cfg.Accounts = accounts
	base, _ := url.Parse("https://api.github.com/")
	return &Broker{
		config:        cfg,
		installations: installations,
		apps:          githubapp.NewClient("github.com", githubapp.WithTransport(tracing.HTTPTransport(nil))),
		base:          base,
		client:        &http.Client{Timeout: 30 * time.Second, Transport: tracing.HTTPTransport(nil), CheckRedirect: refuseRedirect},
		cache:         make(map[brokerCacheKey]*githubapp.InstallationToken),
	}, nil
}

func normalizeAccountType(value string) (string, error) {
	switch {
	case strings.EqualFold(value, AccountTypeOrganization):
		return AccountTypeOrganization, nil
	case strings.EqualFold(value, AccountTypeUser):
		return AccountTypeUser, nil
	default:
		return "", errors.New("broker installation account_type must be Organization or User")
	}
}

// validateRepositoryGrants requires each service account to name at least one
// repository, so missing lists cannot mean the whole installation.
func validateRepositoryGrants(account Account) error {
	if !account.Service {
		if len(account.WriteRepositoryIDs) != 0 || len(account.ReadRepositoryIDs) != 0 {
			return errors.New("broker repository lists apply only to service accounts")
		}
		return nil
	}
	if len(account.WriteRepositoryIDs) == 0 && len(account.ReadRepositoryIDs) == 0 {
		return errors.New("broker service accounts require write_repository_ids or read_repository_ids")
	}
	seen := make(map[int64]bool)
	for _, id := range slices.Concat(account.WriteRepositoryIDs, account.ReadRepositoryIDs) {
		if id <= 0 || seen[id] {
			return errors.New("broker service account repository IDs must be positive and listed once")
		}
		seen[id] = true
	}
	return nil
}

func refuseRedirect(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }

func validRouteSegment(value string) bool {
	if value == "" || value == "." || value == ".." {
		return false
	}
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
		default:
			return false
		}
	}
	return true
}

func ParseRepository(value string) (string, string, error) {
	owner, name, ok := strings.Cut(strings.TrimSuffix(value, ".git"), "/")
	if !ok || !validRouteSegment(owner) || !validRouteSegment(name) {
		return "", "", errors.New("repository must be GitHub owner/name")
	}
	return owner, name, nil
}

func (b *Broker) api(token string) (*gh.Client, error) {
	return gh.NewClient(gh.WithHTTPClient(b.client), gh.WithAuthToken(token), gh.WithURLs(new(b.base.String()), nil))
}

func (b *Broker) installationForOwner(owner string) *brokerInstallation {
	for i := range b.installations {
		if strings.EqualFold(b.installations[i].Account, owner) {
			return &b.installations[i]
		}
	}
	return nil
}

func (b *Broker) organizationByID(id int64) *brokerInstallation {
	if id <= 0 {
		return nil
	}
	for i := range b.installations {
		if b.installations[i].AccountType == AccountTypeOrganization && b.installations[i].AccountID == id {
			return &b.installations[i]
		}
	}
	return nil
}

func (b *Broker) forkUpstream(ctx context.Context, owner, name string) (*brokerInstallation, *gh.Repository, *gh.Repository, error) {
	var firstErr error
	for i := range b.installations {
		inst := &b.installations[i]
		if inst.AccountType != AccountTypeOrganization {
			continue
		}
		jwt, err := githubapp.SignAppJWT(inst.AppID, inst.key, time.Now())
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		token, err := b.token(ctx, inst, jwt, "", "lookup", map[string]string{"metadata": "read"})
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("GitHub fork unavailable: %w", err)
			}
			continue
		}
		api, err := b.api(token.Token)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		fork, response, err := api.Repositories.Get(ctx, owner, name)
		if err != nil {
			if response != nil && response.StatusCode == http.StatusUnauthorized {
				b.evictRepository(inst.InstallationID, "")
			}
			if response == nil || response.StatusCode != http.StatusNotFound {
				if firstErr == nil {
					firstErr = fmt.Errorf("GitHub fork unavailable: %w", err)
				}
			}
			continue
		}
		if parent := fork.GetParent(); parent != nil && validRouteSegment(parent.GetName()) {
			if parentInst := b.organizationByID(parent.GetOwner().GetID()); parentInst != nil {
				return parentInst, fork, parent, nil
			}
		}
		// GitHub returned the repository and its immediate parent is not any
		// configured organization installation.
		return nil, nil, nil, errors.New("repository is not admitted for devbox GitHub access")
	}
	if firstErr != nil {
		return nil, nil, nil, firstErr
	}
	return nil, nil, nil, errors.New("repository is not admitted for devbox GitHub access")
}

func (b *Broker) Credential(ctx context.Context, uid uint32, request CredentialRequest) (*Credential, error) {
	return b.credential(ctx, uid, request, true)
}

func (b *Broker) credential(ctx context.Context, uid uint32, request CredentialRequest, allowRefresh bool) (*Credential, error) {
	index := slices.IndexFunc(b.config.Accounts, func(account Account) bool { return account.UID == uid })
	if index < 0 {
		return nil, errors.New("account is not enrolled for devbox GitHub access")
	}
	account := b.config.Accounts[index]
	owner, name, err := ParseRepository(request.Repository)
	if err != nil {
		return nil, err
	}
	if request.Profile != "git" && request.Profile != "push" && request.Profile != "pr" {
		return nil, errors.New("unsupported GitHub credential profile")
	}
	inst := b.installationForOwner(owner)
	contributorFork := inst == nil
	if contributorFork && account.Service {
		return nil, errors.New("repository is not admitted for this service account")
	}
	if inst != nil && inst.AccountType == AccountTypeUser {
		if account.Service {
			return nil, errors.New("repository is not admitted for this service account")
		}
		if account.GitHubUserID != inst.AccountID {
			return nil, errors.New("developer does not own this personal GitHub account")
		}
	}
	var fork *gh.Repository
	if contributorFork {
		if request.Profile != "git" {
			return nil, errors.New("repository is not admitted for devbox GitHub access")
		}
		var upstream *gh.Repository
		inst, fork, upstream, err = b.forkUpstream(ctx, owner, name)
		if err != nil {
			return nil, err
		}
		owner, name = inst.Account, upstream.GetName()
	} else {
		owner = inst.Account
	}
	appJWT, err := githubapp.SignAppJWT(inst.AppID, inst.key, time.Now())
	if err != nil {
		return nil, err
	}
	appAPI, err := b.api(appJWT)
	if err != nil {
		return nil, err
	}
	installation, _, err := appAPI.Apps.GetInstallation(ctx, inst.InstallationID)
	if err != nil {
		return nil, fmt.Errorf("GitHub installation unavailable: %w", err)
	}
	if installation.GetID() != inst.InstallationID || installation.GetAppID() != inst.AppID ||
		installation.GetAccount().GetID() != inst.AccountID ||
		!strings.EqualFold(installation.GetAccount().GetLogin(), owner) ||
		installation.GetAccount().GetType() != inst.AccountType ||
		(installation.TargetType != nil && installation.GetTargetType() != inst.AccountType) ||
		installation.SuspendedAt != nil {
		return nil, errors.New("GitHub installation does not match the admitted account and App")
	}
	admissionPermissions := map[string]string{"metadata": "read"}
	if inst.AccountType == AccountTypeOrganization {
		// This read-only token stays inside the broker, including Members read.
		admissionPermissions["members"] = "read"
	}
	auth, err := b.token(ctx, inst, appJWT, name, "admission", admissionPermissions)
	if err != nil {
		return nil, err
	}
	repoID := auth.Repositories[0].ID
	api, err := b.api(auth.Token)
	if err != nil {
		return nil, err
	}
	// A reused name can leave every cached profile scoped to the previous repository.
	refresh := func(failure error) (*Credential, error) {
		b.evictRepository(inst.InstallationID, name)
		if !allowRefresh {
			return nil, failure
		}
		return b.credential(ctx, uid, request, false)
	}
	repo, response, err := api.Repositories.Get(ctx, owner, name)
	if err != nil {
		failure := fmt.Errorf("GitHub repository unavailable: %w", err)
		if response != nil && response.StatusCode == http.StatusNotFound {
			return refresh(failure)
		}
		return nil, failure
	}
	if repo.GetOwner().GetID() != inst.AccountID {
		return nil, errors.New("GitHub repository identity differs from the installation token")
	}
	if repo.GetID() != repoID {
		return refresh(errors.New("GitHub repository identity differs from the installation token"))
	}
	var writable bool
	switch {
	case inst.AccountType == AccountTypeUser:
		// Installation and repository identity already bind this personal
		// account to the enrolled developer's numeric GitHub user ID.
		writable = true
	case account.Service:
		writable = slices.Contains(account.WriteRepositoryIDs, repoID)
		if !writable && !slices.Contains(account.ReadRepositoryIDs, repoID) {
			return nil, errors.New("repository is not admitted for this service account")
		}
		if request.Profile != "git" && !writable {
			return nil, errors.New("service account has read-only access to this GitHub repository")
		}
	default:
		writable, err = b.humanOrgAccess(ctx, api, owner, name, account)
		if err != nil {
			return nil, err
		}
		if request.Profile != "git" && !writable {
			return nil, errors.New("developer does not have write permission for this GitHub repository")
		}
	}
	permissions := map[string]string{"metadata": "read", "contents": "read"}
	profile := "read"
	if writable {
		permissions["contents"], profile = "write", "write"
		if installation.GetPermissions().GetWorkflows() == "write" {
			permissions["workflows"] = "write"
		}
	}
	if request.Profile == "pr" {
		permissions["pull_requests"] = "write"
		permissions["checks"], permissions["statuses"] = "read", "read"
		profile = "pr"
	}
	token, err := b.token(ctx, inst, appJWT, name, profile, permissions)
	if err != nil {
		return nil, err
	}
	if token.Repositories[0].ID != repoID {
		return refresh(errors.New("GitHub credential repository differs from the authorized repository"))
	}
	if fork != nil {
		repoID, repo = fork.GetID(), fork
	}
	return &Credential{
		Token: token.Token, AppSlug: installation.GetAppSlug(), ExpiresAt: token.ExpiresAt, Writable: writable,
		GitHubUserID: account.GitHubUserID, RepositoryID: repoID, DefaultBranch: repo.GetDefaultBranch(),
	}, nil
}

// humanOrgAccess verifies a human account's GitHub identity, organization
// membership and repository permission, and reports whether it may write.
func (b *Broker) humanOrgAccess(
	ctx context.Context, api *gh.Client, owner, name string, account Account,
) (bool, error) {
	user, _, err := api.Users.GetByID(ctx, account.GitHubUserID)
	if err != nil {
		return false, fmt.Errorf("resolve enrolled GitHub identity: %w", err)
	}
	if user.GetID() != account.GitHubUserID || user.GetLogin() == "" {
		return false, errors.New("GitHub identity differs from the enrolled user")
	}
	member, _, err := api.Organizations.IsMember(ctx, owner, user.GetLogin())
	if err != nil {
		return false, fmt.Errorf("check GitHub organization membership: %w", err)
	}
	if !member {
		return false, errors.New("developer is not a member of the admitted GitHub organization")
	}
	permission, _, err := api.Repositories.GetPermissionLevel(ctx, owner, name, user.GetLogin())
	if err != nil {
		return false, fmt.Errorf("check developer GitHub repository permission: %w", err)
	}
	level := permission.GetPermission()
	writable := level == "admin" || level == "maintain" || level == "write"
	if !writable && level != "read" && level != "triage" {
		return false, errors.New("developer has no access to this GitHub repository")
	}
	return writable, nil
}

func (b *Broker) token(
	ctx context.Context, inst *brokerInstallation, jwt string,
	repository string, profile string, permissions map[string]string,
) (*githubapp.InstallationToken, error) {
	key := brokerCacheKey{
		installationID: inst.InstallationID,
		repository:     strings.ToLower(repository),
		profile:        profile,
	}
	b.mu.Lock()
	cached := b.cache[key]
	b.mu.Unlock()
	if cached != nil && time.Until(cached.ExpiresAt) > 2*time.Minute && maps.Equal(cached.Permissions, permissions) {
		return cached, nil
	}
	request := &githubapp.InstallationTokenRequest{Permissions: permissions}
	if repository != "" {
		request.Repositories = []string{repository}
	}
	token, err := b.apps.CreateInstallationToken(ctx, jwt, inst.InstallationID, request)
	if err != nil {
		return nil, fmt.Errorf("mint repository GitHub credential: %w", err)
	}
	if token.Token == "" || time.Until(token.ExpiresAt) <= 2*time.Minute ||
		!maps.Equal(token.Permissions, permissions) ||
		(repository != "" && (len(token.Repositories) != 1 || token.Repositories[0].ID <= 0 ||
			!strings.EqualFold(token.Repositories[0].Name, repository))) {
		return nil, errors.New("GitHub returned a token with unexpected repository scope, permissions, or expiry")
	}
	b.mu.Lock()
	b.cache[key] = token
	b.mu.Unlock()
	return token, nil
}

func (b *Broker) Erase(ctx context.Context, uid uint32, repository string) error {
	index := slices.IndexFunc(b.config.Accounts, func(account Account) bool { return account.UID == uid })
	if index < 0 {
		return errors.New("account is not enrolled for devbox GitHub access")
	}
	account := b.config.Accounts[index]
	owner, name, err := ParseRepository(repository)
	if err != nil {
		return err
	}
	inst := b.installationForOwner(owner)
	if inst == nil {
		if account.Service {
			return errors.New("repository is not admitted for this service account")
		}
		var upstream *gh.Repository
		inst, _, upstream, err = b.forkUpstream(ctx, owner, name)
		if err != nil {
			return err
		}
		name = upstream.GetName()
	} else if inst.AccountType == AccountTypeUser {
		if account.Service {
			return errors.New("repository is not admitted for this service account")
		}
		if account.GitHubUserID != inst.AccountID {
			return errors.New("developer does not own this personal GitHub account")
		}
	}
	b.evictRepository(inst.InstallationID, name)
	return nil
}

func (b *Broker) evictRepository(installationID int64, name string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for key := range b.cache {
		if key.installationID == installationID && strings.EqualFold(key.repository, name) {
			delete(b.cache, key)
		}
	}
}
