package workspace

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kballard/go-shellquote"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/gitclone"
	"go.kenn.io/forge/internal/procutil"
	"go.kenn.io/forge/internal/providerplane"
	"go.kenn.io/forge/internal/tracing"
	"go.kenn.io/forge/internal/workspace/localruntime"
	"go.kenn.io/forge/internal/workspace/worktreegit"
	"go.kenn.io/forge/platform"
	managed "go.kenn.io/kit/git/managed"
	gitremote "go.kenn.io/kit/git/remote"
	gitworktree "go.kenn.io/kit/git/worktree"
	"go.kenn.io/kwt/worktree"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// Manager owns kenn-forge's persisted workspace lifecycle.
//
// Its purpose is to turn tracked review items into durable local execution
// contexts backed by a database row, a Git worktree, and a tmux session. It is
// intentionally not a generic host worktree browser or arbitrary Git
// automation layer.
type Manager struct {
	executionWorker           config.ExecutionWorker
	credentialHelper          string
	gitCredentialCommand      []string
	db                        *db.DB
	worktreeDir               string
	clones                    *gitclone.Manager
	repositoryWorktrees       *worktree.Coordinator
	tmuxCmd                   []string
	tmuxStripEnvMu            sync.RWMutex
	tmuxStripEnvVars          []string
	hideTmuxStatusMu          sync.RWMutex
	hideTmuxStatus            bool
	tmuxGraphicsMu            sync.RWMutex
	tmuxGraphics              bool
	tmuxMouseMu               sync.RWMutex
	tmuxMouse                 bool
	ptyOwner                  PtyOwnerClient
	preferPtyOwner            bool
	rexConfigMu               sync.RWMutex
	rexBackend                string
	rexEndpoint               string
	rexLocks                  sync.Map // workspace ID to *sync.Mutex
	retryMu                   sync.Mutex
	retryQueued               map[string]bool
	runtimeTmuxMu             sync.Mutex
	terminalLocks             terminalLocks
	issueBranchSlugEnabled    bool
	summaryCacheMu            sync.RWMutex
	summaryCache              []WorkspaceSummary
	deletedSummaryIDs         map[string]bool
	worktreeBaseResolver      WorktreeBasePathResolver
	launchSpecResolver        providerplane.WorkspaceLaunchSpecResolver
	pullStackSource           PullStackSource
	requireProviderCredential bool
	now                       func() time.Time
	afterHeadRepoSnapshotRead func()
	// beforeExistingWorktreeRepoLock runs after reuse pre-validation and right
	// before acquiring the repository lock; tests use it to coordinate a path
	// replacement while lock acquisition is blocked.
	beforeExistingWorktreeRepoLock func()
	// beforeSetupRouteRevalidation runs right before setup's final route
	// re-validation; tests use it to interleave a route replacement.
	beforeSetupRouteRevalidation func()
	// beforeLockedWorktreeRemove runs under the repository lock right before
	// scope.Remove or scope.PruneRegistration; tests use it to interleave an
	// external Git mutation after the final inspection.
	beforeLockedWorktreeRemove func()
	// beforeHeadRepoSnapshotRepoLookup runs right before the head-repo
	// refresh resolves the workspace repository; tests use it to queue a
	// reconciliation writer against the held read lock.
	beforeHeadRepoSnapshotRepoLookup func()
	roborevEndpoint                  string
	roborevClient                    *http.Client
	roborevRepositoryInvalidator     func()
}

// WorktreeBaseRepository identifies a tracked remote repository when resolving
// a user-configured checkout for new git worktrees.
type WorktreeBaseRepository struct {
	Platform     string
	PlatformHost string
	Key          platform.RepositoryKey
	Owner        string
	Name         string
}

// WorktreeBasePathResolver resolves a tracked remote repository to a
// user-configured local repository that should own new git worktrees.
type WorktreeBasePathResolver func(
	ctx context.Context, repo WorktreeBaseRepository,
) (path string, ok bool, err error)

// CreateIssueOptions controls how issue-backed workspaces choose their branch.
//
// The default path creates kenn-forge's conventional issue branch. When a local
// branch with that name already exists, callers can either ask the manager to
// reuse it or supply a different GitHeadRef.
type CreateIssueOptions struct {
	Provider               string
	GitHeadRef             string
	ReuseExistingBranch    bool
	ReuseExistingDirectory bool
}

// CreateAdHocOptions controls how ad-hoc workspaces choose their branch.
//
// Ad-hoc workspaces have no source item, so the branch is their only identity.
// An empty BranchName generates one; a name that already exists locally is
// reused when requested or automatically suffixed with a short random hash.
type CreateAdHocOptions struct {
	// RepoKey, when set, rejects a route now held by a different repository.
	RepoKey             platform.RepositoryKey
	BranchName          string
	ReuseExistingBranch bool
	SourceRevision      string
}

// WorkspaceBranchConflictError reports that the requested workspace branch
// already exists locally or on the server. ExistingDirectory means the deterministic workspace
// path is occupied, so choosing another branch cannot resolve the conflict.
type WorkspaceBranchConflictError struct {
	Branch            string
	SuggestedBranch   string
	Remote            bool
	ExistingDirectory bool
}

func (e *WorkspaceBranchConflictError) Error() string {
	return fmt.Sprintf(
		"workspace branch %q already exists; suggested alternative %q",
		e.Branch,
		e.SuggestedBranch,
	)
}

type WorkspaceDirectoryRecoveryReason string

const (
	WorkspaceDirectoryMissing            WorkspaceDirectoryRecoveryReason = "missing"
	WorkspaceDirectoryNotLinkedWorktree  WorkspaceDirectoryRecoveryReason = "not_linked_worktree"
	WorkspaceDirectoryRepositoryMismatch WorkspaceDirectoryRecoveryReason = "repository_mismatch"
	WorkspaceDirectoryBranchMismatch     WorkspaceDirectoryRecoveryReason = "branch_mismatch"
)

type WorkspaceDirectoryRecoveryError struct {
	Reason         WorkspaceDirectoryRecoveryReason
	ExpectedBranch string
	ActualBranch   string
}

func (e *WorkspaceDirectoryRecoveryError) Error() string {
	switch e.Reason {
	case WorkspaceDirectoryMissing:
		return "the expected Kenn Forge worktree directory does not exist"
	case WorkspaceDirectoryNotLinkedWorktree:
		return "the expected Kenn Forge directory is not a linked Git worktree"
	case WorkspaceDirectoryRepositoryMismatch:
		return "the expected Kenn Forge worktree does not belong to this repository"
	case WorkspaceDirectoryBranchMismatch:
		return fmt.Sprintf(
			"the expected Kenn Forge worktree checks out %q, not %q",
			e.ActualBranch, e.ExpectedBranch,
		)
	default:
		return "the expected Kenn Forge worktree cannot be reused"
	}
}

const (
	workspaceSetupStageSetup           = "setup"
	workspaceSetupStageClone           = "clone"
	workspaceSetupStageWorktree        = "worktree"
	workspaceSetupStageRepositoryHooks = "repository_hooks"
	workspaceSetupStageTmuxSession     = "tmux_session"
	workspaceBranchUnknown             = "__kenn_forge_unknown__"
	workspaceBranchRecoveryPending     = "__kenn_forge_recovery_pending__..state"
	workspaceOwnershipMarkerFile       = "kenn-forge-workspace-id"
	tmuxCaptureScrollbackLines         = 160
)

var (
	workspacePersistTimeout = 5 * time.Second
	workspaceCleanupTimeout = 5 * time.Second
)

var (
	ErrWorkspaceNotFound             = errors.New("workspace not found")
	ErrWorkspaceNotSynced            = errors.New("workspace merge request not synced")
	ErrWorkspaceDuplicate            = errors.New("workspace already exists")
	ErrWorkspaceRepositoryUnresolved = errors.New("workspace repository identity is unresolved")
	ErrWorkspaceInvalidState         = errors.New("workspace invalid state")
	ErrRepositoryHasNoCommits        = errors.New("repository has no commits")
	errWorkspaceOwnershipMarker      = errors.New("workspace ownership marker failed")
	// ErrInvalidBranchName lets HTTP handlers map a rejected branch to a
	// validation response with errors.Is instead of matching on the git
	// message this error carries.
	ErrInvalidBranchName = errors.New("invalid branch name")
)

func workspaceUsesOriginHead(ws *Workspace) bool {
	return ws.ItemType == db.WorkspaceItemTypeIssue ||
		ws.ItemType == db.WorkspaceItemTypeKataTask ||
		ws.ItemType == db.WorkspaceItemTypeAdHoc
}

type TerminalPaneSnapshot struct {
	Title  string
	Output string
}

// NewManager creates a Manager that stores worktrees under
// worktreeDir.
func NewManager(
	database *db.DB, worktreeDir string, repositoryWorktrees *worktree.Coordinator,
) *Manager {
	if worktreeDir != "" {
		if abs, err := filepath.Abs(worktreeDir); err == nil {
			worktreeDir = abs
		}
	}
	return &Manager{
		db:                     database,
		worktreeDir:            worktreeDir,
		repositoryWorktrees:    repositoryWorktrees,
		retryQueued:            make(map[string]bool),
		issueBranchSlugEnabled: true,
		now:                    time.Now,
	}
}

// SetLaunchSpecResolver binds the hub-owned provider-fact authority
// used by provider-backed creation and lease renewal.
func (m *Manager) SetLaunchSpecResolver(resolver providerplane.WorkspaceLaunchSpecResolver) {
	m.launchSpecResolver = resolver
}

// SetPullStackSource binds the provider authority for PR stacks in
// generated agent context. Spokes hold no stack rows, so they read the hub;
// nil reads the local database.
func (m *Manager) SetPullStackSource(source PullStackSource) {
	m.pullStackSource = source
}

// SetNow overrides the clock used for launch-spec leases.
func (m *Manager) SetNow(now func() time.Time) {
	if now == nil {
		m.now = time.Now
		return
	}
	m.now = now
}

// SetIssueBranchSlugEnabled controls whether issue-workspace branch
// names include a slug derived from the issue title. When false, the
// hub issues the bare kenn-forge/issue-<n> form. Default is
// true, matching the configured default issue_workspace_branch_style.
func (m *Manager) SetIssueBranchSlugEnabled(enabled bool) {
	m.issueBranchSlugEnabled = enabled
}

// SetWorktreeBasePathResolver configures the optional local-repository
// resolver used when a tracked remote repo should create worktrees from a
// user-openable checkout instead of kenn-forge's managed bare clone.
func (m *Manager) SetWorktreeBasePathResolver(resolver WorktreeBasePathResolver) {
	m.worktreeBaseResolver = resolver
}

// SetClones sets the git clone manager used for bare clone
// operations. Called after the clone manager is initialized.
func (m *Manager) SetClones(clones *gitclone.Manager) {
	m.clones = clones
}

// SetRequireProviderCredential makes provider-backed workspace network Git
// fail closed when the executing federation spoke loses its credential route.
func (m *Manager) SetRequireProviderCredential(required bool) {
	m.requireProviderCredential = required
}

// SetRoborevEndpoint binds the startup-scoped daemon endpoint used for
// managed-clone initialization. Endpoint edits require a server restart.
func (m *Manager) SetRoborevEndpoint(endpoint string, client *http.Client) {
	m.roborevEndpoint = endpoint
	m.roborevClient = client
}

// SetRoborevRepositoryInvalidator configures the cache invalidation callback
// invoked after a managed workspace is confirmed in the daemon inventory.
func (m *Manager) SetRoborevRepositoryInvalidator(invalidate func()) {
	m.roborevRepositoryInvalidator = invalidate
}

func (m *Manager) withRepoLockForGitDir(
	ctx context.Context, gitDir string, fn func(*worktree.Scope) error,
) (err error) {
	// The time before the acquired event is spent waiting for the lock.
	ctx, span := workspaceTracer.Start(ctx, "workspace.repo_lock")
	defer func() { tracing.EndSpan(span, err) }()
	repo, err := m.openRepositoryWorktrees(ctx, gitDir)
	if err != nil {
		return err
	}
	return repo.WithLock(ctx, func(scope *worktree.Scope) error {
		span.AddEvent("repository lock acquired")
		return fn(scope)
	})
}

// SetTmuxCommand sets the command + argv prefix for every tmux
// invocation the manager issues. When nil/empty, the manager uses
// config.DefaultTmuxCommand — the dedicated kenn-forge tmux server.
func (m *Manager) SetTmuxCommand(cmd []string) {
	m.tmuxCmd = slices.Clone(cmd)
}

// UpdateTmuxStripEnvVars merges names into the configured provider
// token env var names stripped from tmux client and base-pane
// environments; the client allowlist admits LC_ and XDG_ prefixes a
// configured token name could hide under. Names accumulate
// monotonically so reload ordering can never stop stripping a
// previously configured name.
func (m *Manager) UpdateTmuxStripEnvVars(names []string) {
	m.tmuxStripEnvMu.Lock()
	defer m.tmuxStripEnvMu.Unlock()
	merged := slices.Clone(m.tmuxStripEnvVars)
	for _, name := range names {
		// Never accumulate non-secret terminal variables: validation
		// rejects such token names, but a rejected candidate's names
		// are accumulated before rejection, and stripping PATH or
		// TMUX_TMPDIR would break terminals and socket routing.
		if name == "" || config.IsTmuxNonSecretEnvVar(name) ||
			slices.Contains(merged, name) {
			continue
		}
		merged = append(merged, name)
	}
	m.tmuxStripEnvVars = merged
}

func (m *Manager) currentTmuxStripEnvVars() []string {
	m.tmuxStripEnvMu.RLock()
	defer m.tmuxStripEnvMu.RUnlock()
	return m.tmuxStripEnvVars
}

// TmuxStripEnvVars returns the accumulated configured token env var
// names. The returned slice is a copy, safe for callers to retain.
func (m *Manager) TmuxStripEnvVars() []string {
	if m == nil {
		return nil
	}
	m.tmuxStripEnvMu.RLock()
	defer m.tmuxStripEnvMu.RUnlock()
	return slices.Clone(m.tmuxStripEnvVars)
}

// SetHideTmuxStatus controls whether newly-created tmux sessions hide
// tmux's own status line.
func (m *Manager) SetHideTmuxStatus(hide bool) {
	m.hideTmuxStatusMu.Lock()
	defer m.hideTmuxStatusMu.Unlock()
	m.hideTmuxStatus = hide
}

func (m *Manager) currentHideTmuxStatus() bool {
	m.hideTmuxStatusMu.RLock()
	defer m.hideTmuxStatusMu.RUnlock()
	return m.hideTmuxStatus
}

// SetTmuxGraphics controls graphics passthrough for managed workspace sessions.
func (m *Manager) SetTmuxGraphics(enabled bool) {
	m.tmuxGraphicsMu.Lock()
	defer m.tmuxGraphicsMu.Unlock()
	m.tmuxGraphics = enabled
}

func (m *Manager) currentTmuxGraphics() bool {
	m.tmuxGraphicsMu.RLock()
	defer m.tmuxGraphicsMu.RUnlock()
	return m.tmuxGraphics
}

// SetTmuxMouse controls tmux mouse handling for managed workspace sessions.
func (m *Manager) SetTmuxMouse(enabled bool) {
	m.tmuxMouseMu.Lock()
	defer m.tmuxMouseMu.Unlock()
	m.tmuxMouse = enabled
}

func (m *Manager) currentTmuxMouse() bool {
	m.tmuxMouseMu.RLock()
	defer m.tmuxMouseMu.RUnlock()
	return m.tmuxMouse
}

// tmuxExec builds an *exec.Cmd for a tmux invocation: the
// configured prefix + extra args. Defaults to
// config.DefaultTmuxCommand when unconfigured. Returning the
// *exec.Cmd directly (rather than a []string that callers index)
// keeps the first-element access inside this function where the
// branch structure makes it statically safe — NilAway cannot prove
// safety through an indexed slice return.
func (m *Manager) tmuxExec(
	ctx context.Context, extra ...string,
) *exec.Cmd {
	command := m.tmuxCmd
	if len(command) == 0 {
		command = config.DefaultTmuxCommand()
	}
	args := make([]string, 0, len(command)-1+len(extra))
	args = append(args, command[1:]...)
	args = append(args, extra...)
	cmd := procutil.CommandContext(ctx, command[0], args...)
	// Any invocation can be the one that spawns the tmux server, which
	// retains its spawn environment globally; give the client only the
	// non-secret allowlist so no credential can ever enter it.
	cmd.Env = localruntime.TmuxClientEnvironment(
		os.Environ(), m.currentTmuxStripEnvVars(),
	)
	return cmd
}

// Create persists a PR-backed kenn-forge workspace.
//
// The point of this row is to give a tracked pull request a stable local
// workspace entry that the UI can reopen later, rather than rediscovering local
// Git state on every load. The caller runs Setup in the background to
// materialize the worktree and tmux session.
func (m *Manager) Create(
	ctx context.Context,
	provider, platformHost, owner, name string,
	mrNumber int,
) (*Workspace, error) {
	if m.launchSpecResolver == nil {
		return nil, ErrLaunchSpecResolverMissing
	}
	spec, err := m.launchSpecResolver.ResolveWorkspaceLaunchSpec(ctx, launchRequest(
		provider, platformHost, owner, name,
		db.WorkspaceItemTypePullRequest, mrNumber, "", false,
	))
	if err != nil {
		return nil, err
	}
	return m.CreateFromLaunchSpec(ctx, spec)
}

// CreateFromLaunchSpec atomically persists a PR-backed workspace and the
// hub-issued provider facts that every later lifecycle step consumes.
func (m *Manager) CreateFromLaunchSpec(
	ctx context.Context, spec WorkspaceLaunchSpec,
) (*Workspace, error) {
	repo, err := m.prepareLaunchSpecPullWorkspace(ctx, spec)
	if err != nil {
		return nil, err
	}
	worktreePath, err := m.newWorkspacePath(
		ctx,
		workspaceRepoRef{
			ID: repo.ID, Platform: spec.Repository.Provider,
			PlatformHost: spec.Repository.PlatformHost,
			Owner:        spec.Repository.Owner, Name: spec.Repository.Name,
		},
		fmt.Sprintf("pr-%d", spec.ItemNumber),
	)
	if err != nil {
		return nil, err
	}
	return m.insertPullWorkspace(ctx, spec, repo.ID, worktreePath, workspaceBranchUnknown, false)
}

// CreateExternalFromLaunchSpec persists a PR-backed workspace on a worktree
// Forge did not create, already checked out on branch. Setup only verifies the
// worktree, and deleting the workspace leaves it and the branch alone.
func (m *Manager) CreateExternalFromLaunchSpec(
	ctx context.Context, spec WorkspaceLaunchSpec, worktreePath, branch string,
) (*Workspace, error) {
	repo, err := m.prepareLaunchSpecPullWorkspace(ctx, spec)
	if err != nil {
		return nil, err
	}
	return m.insertPullWorkspace(ctx, spec, repo.ID, worktreePath, branch, true)
}

// prepareLaunchSpecPullWorkspace checks spec can back a new pull request
// workspace and returns its repository.
func (m *Manager) prepareLaunchSpecPullWorkspace(ctx context.Context, spec WorkspaceLaunchSpec) (*db.Repo, error) {
	if spec.ItemType != db.WorkspaceItemTypePullRequest {
		return nil, errors.New("pull-request workspace requires a pull launch specification")
	}
	if err := validateLaunchSpecForCreation(spec); err != nil {
		return nil, err
	}
	if err := spec.RequireVisible(m.launchSpecNow()); err != nil {
		return nil, err
	}
	if existing, err := m.GetByLaunchSpecIdentity(ctx, spec); err != nil {
		return nil, err
	} else if existing != nil {
		return nil, fmt.Errorf("%w: %s", ErrWorkspaceDuplicate, existing.ID)
	}
	return m.repositoryForLaunchSpec(ctx, spec)
}

func (m *Manager) insertPullWorkspace(
	ctx context.Context, spec WorkspaceLaunchSpec, repoID int64, worktreePath, branch string, external bool,
) (*Workspace, error) {
	id, err := newWorkspaceID()
	if err != nil {
		return nil, err
	}
	ws := &Workspace{
		ID:               id,
		Platform:         spec.Repository.Provider,
		PlatformHost:     spec.Repository.PlatformHost,
		RepoOwner:        spec.Repository.Owner,
		RepoName:         spec.Repository.Name,
		RepoID:           repoID,
		ItemType:         db.WorkspaceItemTypePullRequest,
		ItemNumber:       spec.ItemNumber,
		ItemKey:          spec.ItemKey,
		GitHeadRef:       spec.GitHeadRef,
		MRHeadRepo:       workspaceHeadRepoFromLaunchSpec(spec),
		WorkspaceBranch:  branch,
		WorktreePath:     worktreePath,
		TmuxSession:      "forge-" + id,
		TerminalBackend:  m.PreferredTerminalBackend(),
		Status:           "creating",
		ExternalWorktree: external,
	}

	if err := m.db.CreateWorkspaceWithLaunchSpec(ctx, ws, spec); err != nil {
		if isUniqueConstraintError(err) {
			return nil, fmt.Errorf("%w: %w", ErrWorkspaceDuplicate, err)
		}
		return nil, fmt.Errorf("insert workspace and launch specification: %w", err)
	}
	return ws, nil
}

// CreateIssue persists an issue-backed kenn-forge workspace.
//
// Unlike PR workspaces, issue workspaces are not tied to a remote head branch.
// They exist to give an issue its own durable local execution context that
// starts from the repo's current origin/HEAD. The caller runs Setup in the
// background to materialize the worktree and tmux session.
func (m *Manager) CreateIssue(
	ctx context.Context,
	platformHost, owner, name string,
	issueNumber int,
	opts CreateIssueOptions,
) (*Workspace, error) {
	if m.launchSpecResolver == nil {
		return nil, ErrLaunchSpecResolverMissing
	}
	spec, err := m.launchSpecResolver.ResolveWorkspaceLaunchSpec(ctx, launchRequest(
		opts.Provider, platformHost, owner, name,
		db.WorkspaceItemTypeIssue, issueNumber, opts.GitHeadRef,
		m.issueBranchSlugEnabled,
	))
	if err != nil {
		return nil, err
	}
	return m.CreateIssueFromLaunchSpec(ctx, spec, opts)
}

// CreateIssueFromLaunchSpec atomically persists an issue-backed workspace and
// its hub-issued source facts while retaining spoke-local branch and
// directory reuse decisions.
func (m *Manager) CreateIssueFromLaunchSpec(
	ctx context.Context,
	spec WorkspaceLaunchSpec,
	opts CreateIssueOptions,
) (*Workspace, error) {
	if spec.ItemType != db.WorkspaceItemTypeIssue {
		return nil, errors.New("issue workspace requires an issue launch specification")
	}
	if err := validateLaunchSpecForCreation(spec); err != nil {
		return nil, err
	}
	if err := spec.RequireVisible(m.launchSpecNow()); err != nil {
		return nil, err
	}
	if existing, err := m.GetByLaunchSpecIdentity(ctx, spec); err != nil {
		return nil, err
	} else if existing != nil {
		return nil, fmt.Errorf("%w: %s", ErrWorkspaceDuplicate, existing.ID)
	}
	repo, err := m.repositoryForLaunchSpec(ctx, spec)
	if err != nil {
		return nil, err
	}
	gitHeadRef := spec.GitHeadRef
	if err := validateLocalBranchName(ctx, "", gitHeadRef); err != nil {
		return nil, err
	}
	if opts.ReuseExistingBranch && opts.ReuseExistingDirectory {
		return nil, errors.New(
			"reuse existing branch and directory are mutually exclusive",
		)
	}

	id, err := newWorkspaceID()
	if err != nil {
		return nil, err
	}
	worktreePath, err := m.newWorkspacePath(
		ctx,
		workspaceRepoRef{
			ID: repo.ID, Platform: spec.Repository.Provider,
			PlatformHost: spec.Repository.PlatformHost,
			Owner:        spec.Repository.Owner, Name: spec.Repository.Name,
		},
		fmt.Sprintf("issue-%d", spec.ItemNumber),
	)
	if err != nil {
		return nil, err
	}

	ws := &Workspace{
		ID:              id,
		Platform:        spec.Repository.Provider,
		PlatformHost:    spec.Repository.PlatformHost,
		RepoOwner:       spec.Repository.Owner,
		RepoName:        spec.Repository.Name,
		RepoID:          repo.ID,
		ItemType:        db.WorkspaceItemTypeIssue,
		ItemNumber:      spec.ItemNumber,
		ItemKey:         spec.ItemKey,
		GitHeadRef:      gitHeadRef,
		WorkspaceBranch: gitHeadRef,
		WorktreePath:    worktreePath,
		TmuxSession:     "forge-" + id,
		TerminalBackend: m.PreferredTerminalBackend(),
		Status:          "creating",
	}
	existingDirectoryBranch, directoryErr := m.inspectExistingWorkspaceDirectory(
		ctx, ws,
	)
	if directoryErr == nil {
		if !opts.ReuseExistingDirectory {
			suggested, err := m.nextAvailableBranchName(
				ctx, ws.WorktreePath, existingDirectoryBranch,
			)
			if err != nil {
				return nil, fmt.Errorf("suggest branch name: %w", err)
			}
			return nil, &WorkspaceBranchConflictError{
				Branch:            existingDirectoryBranch,
				SuggestedBranch:   suggested,
				ExistingDirectory: true,
			}
		}
		if existingDirectoryBranch != gitHeadRef {
			return nil, &WorkspaceDirectoryRecoveryError{
				Reason:         WorkspaceDirectoryBranchMismatch,
				ExpectedBranch: gitHeadRef,
				ActualBranch:   existingDirectoryBranch,
			}
		}
		ws.WorkspaceBranch = workspaceBranchRecoveryPending
	} else if opts.ReuseExistingDirectory {
		return nil, directoryErr
	} else {
		if _, ok := errors.AsType[*WorkspaceDirectoryRecoveryError](directoryErr); !ok {
			return nil, directoryErr
		}
	}

	if !opts.ReuseExistingDirectory {
		repoRef := workspaceRepoRef{
			ID: repo.ID, Platform: spec.Repository.Provider,
			PlatformHost: spec.Repository.PlatformHost,
			Key:          spec.Repository.Key,
			Owner:        spec.Repository.Owner, Name: spec.Repository.Name,
			RemoteURL: spec.Repository.CloneURL,
		}
		branchDir, err := m.branchInspectionDir(ctx, repoRef)
		if err != nil {
			return nil, err
		}
		if branchDir.path != "" {
			branch, err := m.workspaceBranchForExistingLocalBranch(
				ctx, repoRef, branchDir, gitHeadRef, opts.ReuseExistingBranch,
			)
			if err != nil {
				return nil, err
			}
			ws.WorkspaceBranch = branch
		}
	}

	if err := m.db.CreateWorkspaceWithLaunchSpec(ctx, ws, spec); err != nil {
		if isUniqueConstraintError(err) {
			return nil, fmt.Errorf("%w: %w", ErrWorkspaceDuplicate, err)
		}
		return nil, fmt.Errorf("insert workspace and launch specification: %w", err)
	}
	return ws, nil
}

func (m *Manager) repositoryForLaunchSpec(
	ctx context.Context, spec WorkspaceLaunchSpec,
) (*db.Repo, error) {
	repo, err := m.db.GetActiveRepoByProviderID(ctx, spec.Repository.Identity())
	if err != nil {
		return nil, err
	}
	if repo == nil {
		return nil, fmt.Errorf("%w: repository not tracked", ErrWorkspaceNotFound)
	}
	return repo.Row(), nil
}

func (m *Manager) validateExistingWorkspaceDirectory(
	ctx context.Context, ws *Workspace,
) error {
	actualBranch, err := m.inspectExistingWorkspaceDirectory(ctx, ws)
	if err != nil {
		return err
	}
	if actualBranch != ws.GitHeadRef {
		return &WorkspaceDirectoryRecoveryError{
			Reason:         WorkspaceDirectoryBranchMismatch,
			ExpectedBranch: ws.GitHeadRef,
			ActualBranch:   actualBranch,
		}
	}
	return nil
}

func (m *Manager) inspectExistingWorkspaceDirectory(
	ctx context.Context, ws *Workspace,
) (string, error) {
	info, err := os.Lstat(ws.WorktreePath)
	if errors.Is(err, os.ErrNotExist) {
		return "", &WorkspaceDirectoryRecoveryError{
			Reason: WorkspaceDirectoryMissing,
		}
	}
	if err != nil {
		return "", fmt.Errorf("stat expected workspace directory: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", &WorkspaceDirectoryRecoveryError{
			Reason: WorkspaceDirectoryNotLinkedWorktree,
		}
	}
	commonDir, err := worktreegit.CommonDir(ctx, ws.WorktreePath)
	if err != nil {
		if worktree.IsCheckoutAbsent(err) {
			return "", &WorkspaceDirectoryRecoveryError{
				Reason: WorkspaceDirectoryNotLinkedWorktree,
			}
		}
		return "", fmt.Errorf("inspect expected workspace directory: %w", err)
	}
	owned, err := m.gitDirOwnsLinkedWorktree(ctx, commonDir, ws.WorktreePath)
	if err != nil {
		return "", fmt.Errorf("inspect expected linked worktree: %w", err)
	}
	if !owned {
		return "", &WorkspaceDirectoryRecoveryError{
			Reason: WorkspaceDirectoryNotLinkedWorktree,
		}
	}
	prov, err := m.existingWorkspaceWorktreeProvenance(
		ctx, commonDir, ws,
	)
	if err != nil {
		return "", fmt.Errorf("validate expected workspace provenance: %w", err)
	}
	if !prov.reusable {
		return "", &WorkspaceDirectoryRecoveryError{
			Reason: WorkspaceDirectoryRepositoryMismatch,
		}
	}
	actualBranch, err := worktreeCurrentBranch(ctx, ws.WorktreePath)
	if err != nil {
		return "", fmt.Errorf("inspect expected workspace branch: %w", err)
	}
	return actualBranch, nil
}

func (m *Manager) CreateKataTask(
	ctx context.Context,
	provider, platformHost, owner, name string,
	metadata db.WorkspaceKataMetadata,
) (*Workspace, error) {
	metadata.DaemonID = strings.TrimSpace(metadata.DaemonID)
	metadata.ProjectUID = strings.TrimSpace(metadata.ProjectUID)
	metadata.ProjectName = strings.TrimSpace(metadata.ProjectName)
	metadata.IssueUID = strings.TrimSpace(metadata.IssueUID)
	metadata.ShortID = strings.TrimSpace(metadata.ShortID)
	metadata.QualifiedID = strings.TrimSpace(metadata.QualifiedID)
	metadata.Title = strings.TrimSpace(metadata.Title)
	if metadata.DaemonID == "" {
		return nil, errors.New("kata daemon_id is required")
	}
	if metadata.ProjectUID == "" {
		return nil, errors.New("kata project_uid is required")
	}
	if metadata.IssueUID == "" {
		return nil, errors.New("kata issue_uid is required")
	}
	itemKey := db.KataWorkspaceItemKey(metadata)
	if itemKey == "" {
		return nil, errors.New("kata workspace item_key is required")
	}

	repo, err := m.workspaceRepo(ctx, provider, platformHost, owner, name)
	if err != nil {
		return nil, fmt.Errorf("look up repo: %w", err)
	}
	if repo == nil {
		return nil, fmt.Errorf("%w: repository not tracked", ErrWorkspaceNotFound)
	}

	branchID := kataTaskBranchID(metadata)
	gitHeadRef := kataWorkspaceBranch(branchID, metadata.Title)
	if err := validateLocalBranchName(ctx, "", gitHeadRef); err != nil {
		return nil, err
	}

	id, err := newWorkspaceID()
	if err != nil {
		return nil, err
	}
	worktreePath, err := m.newWorkspacePath(
		ctx,
		workspaceRepoRef{
			ID: repo.ID, Platform: repo.Platform, PlatformHost: platformHost,
			Owner: owner, Name: name,
		},
		"kata-"+branchID,
	)
	if err != nil {
		return nil, err
	}

	ws := &Workspace{
		ID:              id,
		Platform:        repo.Platform,
		PlatformHost:    platformHost,
		RepoOwner:       owner,
		RepoName:        name,
		RepoID:          repo.ID,
		ItemType:        db.WorkspaceItemTypeKataTask,
		ItemKey:         itemKey,
		GitHeadRef:      gitHeadRef,
		WorkspaceBranch: workspaceBranchUnknown,
		WorktreePath:    worktreePath,
		TmuxSession:     "forge-" + id,
		TerminalBackend: m.PreferredTerminalBackend(),
		Status:          "creating",
		KataMetadata:    &metadata,
	}

	if err := m.db.InsertWorkspace(ctx, ws); err != nil {
		if isUniqueConstraintError(err) {
			return nil, fmt.Errorf("%w: %w", ErrWorkspaceDuplicate, err)
		}
		return nil, fmt.Errorf("insert workspace: %w", err)
	}
	return ws, nil
}

// CreateAdHoc persists a workspace for new work in a tracked repository that
// has no pull request, provider issue, or Kata task behind it.
//
// The branch is the workspace's only identity: it becomes the item key, so a
// second create for the same branch in the same repository collides on the
// workspace unique index instead of producing a duplicate worktree. Like
// issue-backed workspaces these start from the repository's current
// origin/HEAD; the caller runs Setup in the background to materialize the
// worktree and tmux session.
func (m *Manager) CreateAdHoc(
	ctx context.Context,
	provider, platformHost, owner, name string,
	opts CreateAdHocOptions,
) (*Workspace, error) {
	if opts.SourceRevision != "" && (!db.ValidSourceRevision(opts.SourceRevision) || opts.ReuseExistingBranch) {
		return nil, errors.New("source_revision requires a full commit ID and a new branch")
	}
	repo, err := m.workspaceRepo(ctx, provider, platformHost, owner, name)
	if err != nil {
		return nil, fmt.Errorf("look up repo: %w", err)
	}
	if repo == nil {
		return nil, fmt.Errorf("%w: repository not tracked", ErrWorkspaceNotFound)
	}
	if !opts.RepoKey.IsZero() && opts.RepoKey != repo.Key {
		return nil, fmt.Errorf("%w: workspace repository identity changed for route: %s/%s",
			db.ErrRepositoryIdentityChanged, owner, name)
	}

	id, err := newWorkspaceID()
	if err != nil {
		return nil, err
	}

	repoRef := workspaceRepoRef{
		ID: repo.ID, Platform: repo.Platform, PlatformHost: platformHost,
		Key: repo.Key, Owner: owner, Name: name,
		RemoteURL: workspaceCloneRemoteURL(repo.Row(), repo.Platform, platformHost, owner, name),
	}
	repoDir, err := m.workspaceRepoDir(ctx, repoRef)
	if err != nil {
		return nil, err
	}
	branchDir, err := m.branchInspectionDir(ctx, repoRef)
	if err != nil {
		return nil, err
	}
	gitHeadRef, workspaceBranch, requestedBranch, nextHashAttempt, err := m.pickAdHocBranch(ctx, repoRef, branchDir, opts.BranchName, id, opts.ReuseExistingBranch)
	if err != nil {
		return nil, err
	}

	ws := &Workspace{
		ID:              id,
		Platform:        repo.Platform,
		PlatformHost:    platformHost,
		RepoOwner:       owner,
		RepoName:        name,
		RepoID:          repo.ID,
		ItemType:        db.WorkspaceItemTypeAdHoc,
		TmuxSession:     "forge-" + id,
		TerminalBackend: m.PreferredTerminalBackend(),
		Status:          "creating",
	}
	setAdHocWorkspaceIdentity(ws, repoDir, gitHeadRef, workspaceBranch)

	var spec *WorkspaceLaunchSpec
	if opts.SourceRevision != "" {
		spec = &WorkspaceLaunchSpec{
			Version: WorkspaceLaunchSpecVersion, SourceRevision: opts.SourceRevision,
			Repository: WorkspaceLaunchRepository{Provider: repo.Platform, PlatformHost: platformHost, Key: repo.Key, Owner: owner, Name: name, CloneURL: repoRef.RemoteURL, DefaultBranch: repo.DefaultBranch},
			ItemType:   ws.ItemType, ItemKey: ws.ItemKey, GitHeadRef: ws.GitHeadRef, IssuedAt: m.launchSpecNow(),
		}
	}
	if err := m.persistAdHocWorkspace(
		ctx, ws, repoDir, branchDir.path, requestedBranch, nextHashAttempt, spec,
	); err != nil {
		return nil, fmt.Errorf("insert workspace: %w", err)
	}
	return ws, nil
}

// CreateKataTaskFromProject persists a Kata workspace rooted in a local project.
func (m *Manager) CreateKataTaskFromProject(ctx context.Context, project *db.Project, metadata db.WorkspaceKataMetadata) (*Workspace, error) {
	return m.createWorkspaceFromProject(ctx, project, kataWorkspaceBranch(kataTaskBranchID(metadata), metadata.Title), &metadata)
}

// CreateAdHocFromProject persists an ad-hoc workspace rooted in a local project.
func (m *Manager) CreateAdHocFromProject(ctx context.Context, project *db.Project, opts CreateAdHocOptions) (*Workspace, error) {
	return m.createWorkspaceFromProject(ctx, project, opts.BranchName, nil)
}

func (m *Manager) createWorkspaceFromProject(ctx context.Context, project *db.Project, branchName string, metadata *db.WorkspaceKataMetadata) (*Workspace, error) {
	id, err := newWorkspaceID()
	if err != nil {
		return nil, err
	}
	branch, _, requested, attempt, err := m.pickAdHocBranch(ctx, workspaceRepoRef{}, workspaceGitDir{path: project.LocalPath, localBase: true}, branchName, id, false)
	if err != nil {
		if errors.Is(err, ErrInvalidBranchName) {
			return nil, err
		}
		return nil, fmt.Errorf("check that %s is an accessible Git repository: %w", project.LocalPath, err)
	}
	if _, hasCommit, err := worktreegit.RefSHA(ctx, project.LocalPath, "HEAD"); err != nil {
		return nil, err
	} else if !hasCommit {
		return nil, ErrRepositoryHasNoCommits
	}
	repoDir := filepath.Join(m.worktreeDir, "local", project.ID)
	ws := &Workspace{
		ID: id, ProjectID: project.ID, RepoName: project.DisplayName,
		ItemType: db.WorkspaceItemTypeAdHoc, TmuxSession: "forge-" + id,
		TerminalBackend: m.PreferredTerminalBackend(), Status: "creating",
	}
	setAdHocWorkspaceIdentity(ws, repoDir, branch, branch)
	if metadata != nil {
		ws.ItemType = db.WorkspaceItemTypeKataTask
		ws.ItemKey = db.KataWorkspaceItemKey(*metadata)
		ws.KataMetadata = metadata
		if err := m.db.InsertWorkspace(ctx, ws); err != nil {
			if isUniqueConstraintError(err) {
				return nil, fmt.Errorf("%w: %w", ErrWorkspaceDuplicate, err)
			}
			return nil, fmt.Errorf("insert workspace: %w", err)
		}
		return ws, nil
	}
	if err := m.persistAdHocWorkspace(ctx, ws, repoDir, project.LocalPath, requested, attempt, nil); err != nil {
		return nil, fmt.Errorf("insert workspace: %w", err)
	}
	return ws, nil
}

func (m *Manager) pickAdHocBranch(ctx context.Context, repo workspaceRepoRef, gitDir workspaceGitDir, requested, id string, reuse bool) (string, string, string, int, error) {
	dir := gitDir.path
	branch := strings.TrimSpace(requested)
	if branch == "" {
		gitDir.remote = ""
		branch = adHocWorkspaceBranch(id)
	}
	requested = branch
	if err := validateLocalBranchName(ctx, dir, branch); err != nil {
		return "", "", "", 0, err
	}
	managed, attempt := branch, 0
	if dir != "" {
		var err error
		managed, err = m.workspaceBranchForExistingLocalBranch(ctx, repo, gitDir, branch, reuse)
		if err != nil {
			if conflict, ok := errors.AsType[*WorkspaceBranchConflictError](err); !ok || conflict.Remote || reuse {
				return "", "", "", 0, err
			}
			managed, attempt, err = m.nextAvailableAdHocBranchName(ctx, dir, requested, id, 0)
			if err != nil {
				return "", "", "", 0, err
			}
		}
	}
	if managed != "" {
		branch = managed
	}
	return branch, managed, requested, attempt, nil
}

func (m *Manager) persistAdHocWorkspace(
	ctx context.Context,
	ws *Workspace,
	repoDir, branchDir, requestedBranch string,
	nextHashAttempt int,
	spec *WorkspaceLaunchSpec,
) error {
	for {
		var err error
		if spec == nil {
			err = m.db.InsertWorkspace(ctx, ws)
		} else {
			spec.ItemKey, spec.GitHeadRef = ws.ItemKey, ws.GitHeadRef
			err = m.db.CreateWorkspaceWithLaunchSpec(ctx, ws, *spec)
		}
		if err == nil {
			return nil
		}
		if !isUniqueConstraintError(err) {
			return err
		}
		if nextHashAttempt == 0 {
			return fmt.Errorf("%w: %w", ErrWorkspaceDuplicate, err)
		}

		branch, nextAttempt, nameErr := m.nextAvailableAdHocBranchName(
			ctx, branchDir, requestedBranch, ws.ID, nextHashAttempt,
		)
		if nameErr != nil {
			return nameErr
		}
		setAdHocWorkspaceIdentity(ws, repoDir, branch, branch)
		nextHashAttempt = nextAttempt
	}
}

func setAdHocWorkspaceIdentity(
	ws *Workspace, repoDir, identityBranch, managedBranch string,
) {
	ws.GitHeadRef = identityBranch
	ws.WorkspaceBranch = managedBranch
	ws.ItemKey = db.AdHocWorkspaceItemKey(identityBranch)
	ws.WorktreePath = filepath.Join(repoDir, adHocWorktreeDirName(identityBranch))
}

// newWorkspacePath places a new worktree under the repository's route
// directory, which is the plain owner/name path a person expects to browse.
func (m *Manager) newWorkspacePath(
	ctx context.Context, repo workspaceRepoRef, itemDir string,
) (string, error) {
	repoDir, err := m.workspaceRepoDir(ctx, repo)
	if err != nil {
		return "", err
	}
	return filepath.Join(repoDir, itemDir), nil
}

// workspaceRepoDir returns the directory that holds a repository's worktrees.
// The plain owner/name route path is used unless the catalog shows that another
// stable repository has owned the same route. Only then does the directory
// become <name>-<id>, so the opaque suffix appears solely in the route-reuse
// case it exists to disambiguate.
func (m *Manager) workspaceRepoDir(
	ctx context.Context, repo workspaceRepoRef,
) (string, error) {
	hostDir := gitclone.HostDir(repo.PlatformHost)
	ownerDir := filepath.Join(m.worktreeDir, repo.Platform, hostDir, repo.Owner)
	if root := m.executionWorker.WorktreeDir; m.executionWorker.Enabled && root != "" {
		ownerDir = filepath.Join(root, repo.Platform, hostDir, repo.Owner)
		if repo.Platform == "github" && repo.PlatformHost == "github.com" {
			ownerDir = filepath.Join(root, repo.Owner)
		}
	}
	routeDir := filepath.Join(ownerDir, repo.Name)
	if repo.ID <= 0 {
		return routeDir, nil
	}
	shared, err := m.db.RepositoryRouteHasOtherRepository(
		ctx, db.RepoIdentity{
			Platform: repo.Platform, PlatformHost: repo.PlatformHost,
			Owner: repo.Owner, Name: repo.Name,
		}, repo.ID,
	)
	if err != nil {
		return "", fmt.Errorf("check workspace route reuse: %w", err)
	}
	if !shared {
		// The catalog keeps only current routes, so a repository that moved
		// away no longer claims this one. Its workspaces still live under the
		// plain route directory.
		shared, err = m.routeDirHoldsOtherRepositoryWorkspace(ctx, routeDir, repo.ID)
		if err != nil {
			return "", err
		}
	}
	if !shared {
		return routeDir, nil
	}
	return filepath.Join(ownerDir, fmt.Sprintf("%s-%d", repo.Name, repo.ID)), nil
}

// routeDirHoldsOtherRepositoryWorkspace reports whether a stored workspace of
// another repository has its worktree inside routeDir.
func (m *Manager) routeDirHoldsOtherRepositoryWorkspace(
	ctx context.Context, routeDir string, repoID int64,
) (bool, error) {
	workspaces, err := m.db.ListWorkspaces(ctx)
	if err != nil {
		return false, fmt.Errorf("check workspace route directory: %w", err)
	}
	for _, ws := range workspaces {
		if ws.RepoID == repoID || ws.RepoID == 0 {
			continue
		}
		rel, relErr := filepath.Rel(routeDir, ws.WorktreePath)
		if relErr == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true, nil
		}
	}
	return false, nil
}

// adHocWorkspaceBranch names a branch for work the user did not name. The
// workspace ID is already unique, so its prefix keeps generated branches from
// colliding without needing a repository round-trip.
func adHocWorkspaceBranch(workspaceID string) string {
	suffix := workspaceID
	if len(suffix) > 8 {
		suffix = suffix[:8]
	}
	return "kenn-forge/work-" + suffix
}

// adHocWorktreeDirName derives a filesystem-safe directory name from the
// branch. The slug alone is not injective (slashes and punctuation collapse),
// so a branch hash keeps two distinct branches in distinct worktrees.
func adHocWorktreeDirName(branch string) string {
	sum := sha256.Sum256([]byte(branch))
	hash := hex.EncodeToString(sum[:])[:8]
	slug := truncateSlug(slugifyIssueTitle(branch), 48-len(hash)-1)
	if slug == "" {
		return "work-" + hash
	}
	return "work-" + slug + "-" + hash
}

func kataTaskBranchID(metadata db.WorkspaceKataMetadata) string {
	scopeHash := kataTaskScopeHash(metadata)
	for _, candidate := range []string{metadata.ShortID, metadata.QualifiedID, metadata.IssueUID} {
		if slug := slugifyIssueTitle(candidate); slug != "" {
			slug = truncateSlug(slug, 48-len(scopeHash)-1)
			if slug != "" {
				return slug + "-" + scopeHash
			}
		}
	}
	return "task-" + scopeHash
}

func kataTaskScopeHash(metadata db.WorkspaceKataMetadata) string {
	sum := sha256.Sum256([]byte(
		metadata.DaemonID + "\x00" + metadata.ProjectUID + "\x00" + metadata.IssueUID,
	))
	return hex.EncodeToString(sum[:])[:8]
}

func kataWorkspaceBranch(branchID, title string) string {
	bare := "kenn-forge/kata/" + branchID
	slug := slugifyIssueTitle(title)
	if slug == "" {
		return bare
	}
	budget := issueBranchMaxLen - issueBranchSlugBudget - len(bare) - len("-")
	if budget <= 0 {
		return bare
	}
	if len(slug) > budget {
		slug = truncateSlug(slug, budget)
		if slug == "" {
			return bare
		}
	}
	return bare + "-" + slug
}

func newWorkspaceID() (string, error) {
	idBytes := make([]byte, 8)
	if _, err := rand.Read(idBytes); err != nil {
		return "", fmt.Errorf("generate workspace id: %w", err)
	}
	return hex.EncodeToString(idBytes), nil
}

type workspaceRepoRef struct {
	ID           int64
	Platform     string
	PlatformHost string
	Key          platform.RepositoryKey
	Owner        string
	Name         string
	RemoteURL    string
}

func (r workspaceRepoRef) providerIdentity() platform.RepositoryIdentity {
	return platform.RepositoryIdentity{
		Provider: r.Platform, PlatformHost: r.PlatformHost, Key: r.Key,
	}.Canonical()
}

func (m *Manager) branchInspectionDir(
	ctx context.Context, repo workspaceRepoRef,
) (workspaceGitDir, error) {
	if base, ok, err := m.localWorktreeBaseDir(ctx, repo); err != nil || ok {
		return workspaceGitDir{path: base.Path, remote: base.Remote, localBase: ok}, err
	}
	if m.clones == nil {
		return workspaceGitDir{}, nil
	}

	cloneCtx := gitclone.WithRepositoryIdentity(ctx, repo.providerIdentity())
	if err := m.clones.EnsureCloneForInspection(
		cloneCtx, repo.Platform, repo.PlatformHost, repo.Owner, repo.Name, repo.RemoteURL,
		nil,
	); err != nil {
		return workspaceGitDir{}, fmt.Errorf("ensure clone: %w", err)
	}
	cloneDir, err := m.clones.ClonePathForContext(
		cloneCtx, repo.Platform, repo.PlatformHost, repo.Owner, repo.Name,
	)
	if err != nil {
		return workspaceGitDir{}, err
	}
	return workspaceGitDir{path: cloneDir, remote: originRemoteName}, nil
}

func workspaceCloneRemoteURL(
	repo *db.Repo, kind, platformHost, owner, name string,
) string {
	if repo != nil {
		if cloneURL := strings.TrimSpace(repo.CloneURL); cloneURL != "" {
			return cloneURL
		}
	}
	return platform.DefaultCloneURL(platform.Kind(kind), platformHost, owner+"/"+name)
}

func (m *Manager) workspaceBranchForExistingLocalBranch(
	ctx context.Context, repo workspaceRepoRef, gitDir workspaceGitDir, branch string, reuse bool,
) (string, error) {
	dir := gitDir.path
	pushed := false
	if gitDir.remote != "" {
		run := m.branchSyncGit(repo.Platform, repo.PlatformHost, repo.Owner, repo.Name, false)
		var err error
		pushed, err = remoteBranchExists(ctx, run, dir, worktreegit.Upstream{Remote: gitDir.remote, Branch: branch})
		if err != nil {
			return "", err
		}
		if pushed && !reuse {
			return "", m.workspaceBranchConflict(ctx, dir, branch, true)
		}
	}
	exists, err := localBranchExists(ctx, dir, branch)
	if err != nil {
		return "", fmt.Errorf("inspect local branch: %w", err)
	}
	if !exists {
		// Choosing a name only reads refs; creation re-checks it under the
		// repository lock, so this request does not wait for another setup.
		available, err := m.branchNameAvailable(ctx, dir, branch)
		if err != nil {
			return "", fmt.Errorf("inspect local branch namespace: %w", err)
		}
		if available {
			if pushed {
				return "", nil
			}
			return branch, nil
		}
		return "", m.workspaceBranchConflict(ctx, dir, branch, false)
	}
	if reuse {
		checkedOut, err := localBranchCheckedOut(ctx, dir, branch)
		if err != nil {
			return "", fmt.Errorf("inspect checked out branch: %w", err)
		}
		if !checkedOut {
			return "", nil
		}
	}
	return "", m.workspaceBranchConflict(ctx, dir, branch, false)
}

func (m *Manager) branchNameAvailable(ctx context.Context, dir, branch string) (bool, error) {
	common, err := worktreegit.CommonDir(ctx, dir)
	if err != nil {
		return false, err
	}
	repo, err := m.openRepositoryWorktrees(ctx, common)
	if err != nil {
		return false, err
	}
	return repo.BranchNameAvailable(ctx, branch)
}

func (m *Manager) workspaceBranchConflict(
	ctx context.Context, dir, branch string, remote bool,
) error {
	suggested, err := m.nextAvailableBranchName(ctx, dir, branch)
	if err != nil {
		return fmt.Errorf("suggest branch name: %w", err)
	}
	return &WorkspaceBranchConflictError{
		Branch:          branch,
		SuggestedBranch: suggested,
		Remote:          remote,
	}
}

// Setup clones/fetches the repo, creates the git worktree, starts
// a tmux session, and marks the workspace "ready". On failure it
// rolls back the worktree and sets status to "error".
func (m *Manager) Setup(
	ctx context.Context, ws *Workspace,
) error {
	return m.SetupWithOptions(ctx, ws, SetupOptions{})
}

// SetupOptions carries the committed per-attempt configuration and the exact
// user-selected worktree base path into workspace setup.
type SetupOptions struct {
	WorktreeBasePath         string
	RoborevInitManagedClones bool
}

func (m *Manager) verifyWorkspaceRepository(
	ctx context.Context, ws *Workspace,
) error {
	return m.verifyWorkspaceRepositoryCurrent(ctx, ws)
}

func (m *Manager) verifyWorkspaceRepositoryCurrent(
	ctx context.Context, ws *Workspace,
) error {
	if ws == nil {
		return ErrWorkspaceNotFound
	}
	if m.db == nil {
		return nil
	}
	if ws.ID != "" {
		current, err := m.db.GetWorkspace(ctx, ws.ID)
		if err != nil {
			return fmt.Errorf("reload workspace repository identity: %w", err)
		}
		if current == nil && ws.RepoID != 0 {
			return ErrWorkspaceNotFound
		}
		if current != nil {
			*ws = *current
		}
	}
	if ws.RepoID == 0 {
		return nil
	}
	repo, err := m.db.GetActiveRepoByID(ctx, ws.RepoID)
	if err != nil {
		return fmt.Errorf("verify workspace repository identity: %w", err)
	}
	if repo == nil {
		return fmt.Errorf(
			"%w: workspace repository identity changed for route: %s/%s",
			db.ErrRepositoryIdentityChanged, ws.RepoOwner, ws.RepoName,
		)
	}
	ws.Platform = repo.Platform
	ws.PlatformHost = repo.PlatformHost
	ws.RepoOwner = repo.Owner
	ws.RepoName = repo.Name
	return nil
}

// SetupWithWorktreeBasePath sets up a workspace from the exact checkout that
// justified a caller's repository resolution. An empty path uses the manager's
// normal repository-identity resolver.
func (m *Manager) SetupWithWorktreeBasePath(
	ctx context.Context, ws *Workspace, worktreeBasePath string,
) error {
	return m.SetupWithOptions(ctx, ws, SetupOptions{WorktreeBasePath: worktreeBasePath})
}

var workspaceTracer = otel.Tracer("go.kenn.io/forge/internal/workspace")

// SetupWithOptions sets up a workspace using a committed configuration
// snapshot captured for this attempt.
func (m *Manager) SetupWithOptions(
	ctx context.Context, ws *Workspace, options SetupOptions,
) (setupErr error) {
	started := time.Now()
	ctx, setupSpan := workspaceTracer.Start(ctx, "workspace.setup",
		trace.WithAttributes(attribute.String("workspace.id", ws.ID)))
	// Each stage span starts from setupCtx, which setup may extend, so stages
	// are siblings under the setup span instead of nesting their contexts.
	setupCtx := ctx
	startStage := func(name string) trace.Span {
		var span trace.Span
		ctx, span = workspaceTracer.Start(setupCtx, "workspace.setup."+name) //nolint:fatcontext // Derived from setupCtx, not the previous stage.
		return span
	}
	stage, stageStarted, stageSpan := "prepare", started, startStage("prepare")
	finishStage := func() {
		slog.Info("workspace setup stage finished", "workspace_id", ws.ID,
			"stage", stage, "duration_ms", time.Since(stageStarted).Milliseconds(),
			"success", setupErr == nil)
		tracing.EndSpan(stageSpan, setupErr)
	}
	nextStage := func(next string) {
		finishStage()
		stage, stageStarted, stageSpan = next, time.Now(), startStage(next)
	}
	defer func() {
		finishStage()
		slog.Info("workspace setup finished", "workspace_id", ws.ID,
			"duration_ms", time.Since(started).Milliseconds(), "success", setupErr == nil)
		tracing.EndSpan(setupSpan, setupErr)
	}()
	worktreeBasePath := options.WorktreeBasePath
	recoveryPending := workspaceRequiresExistingDirectory(ws)
	m.recordSetupEvent(
		ctx,
		ws.ID, workspaceSetupStageSetup, "started",
		"starting workspace setup",
	)
	// Admission and execution are separate for initial setup, retries, and
	// recovery. Recheck the hub-issued visibility lease at execution
	// time before any network Git access.
	launchSpec, err := m.RequireWorkspaceLaunchSpec(ctx, ws)
	if err != nil {
		return m.failSetup(ctx, ws.ID, workspaceSetupStageSetup, err)
	}
	if launchSpec != nil && m.requireProviderCredential {
		setupCtx = gitclone.WithRequiredCredential(setupCtx)
		ctx = gitclone.WithRequiredCredential(ctx)
	}
	// Setup is the chokepoint for every path that fetches code — initial
	// creation, retries, and recovery — so reload and verify the workspace's
	// stable repository identity before any Git or provider access.
	if err := m.verifyWorkspaceRepository(ctx, ws); err != nil {
		return m.failSetup(ctx, ws.ID, workspaceSetupStageSetup, err)
	}
	if ws.ExternalWorktree {
		return m.setupExternalWorktree(ctx, ws)
	}
	if recoveryPending {
		if err := m.validateExistingWorkspaceDirectory(ctx, ws); err != nil {
			return m.failSetup(ctx, ws.ID, workspaceSetupStageWorktree, err)
		}
	}

	reuse, err := m.reuseExistingWorkspaceWorktreeDetails(ctx, ws, launchSpec)
	branch, reusedWorktree := reuse.branch, reuse.reused
	// Preserve proven checkout recovery, not branch metadata alone. A fresh
	// checkout of an adopted branch still rolls back; its empty returned
	// managed branch separately prevents deleting the preexisting branch.
	preserveWorktree := reusedWorktree
	var gitDir string
	commonDir, managedClone := reuse.commonDir, reuse.managedClone
	remote := reuse.remote
	if err != nil {
		if recoveryPending {
			if recoveryErr := m.validateExistingWorkspaceDirectory(ctx, ws); recoveryErr != nil {
				err = recoveryErr
			}
		}
		return m.failSetup(ctx, ws.ID, workspaceSetupStageWorktree, err)
	}
	if recoveryPending && !reusedWorktree {
		recoveryErr := m.validateExistingWorkspaceDirectory(ctx, ws)
		if recoveryErr == nil {
			recoveryErr = &WorkspaceDirectoryRecoveryError{
				Reason: WorkspaceDirectoryNotLinkedWorktree,
			}
		}
		return m.failSetup(
			ctx, ws.ID, workspaceSetupStageWorktree, recoveryErr,
		)
	}
	if !reusedWorktree {
		if err := m.ensureWorkspacePathAvailable(ctx, ws); err != nil {
			return m.failSetup(ctx, ws.ID, workspaceSetupStageWorktree, err)
		}
		nextStage(workspaceSetupStageClone)
		var gitSetupDir workspaceGitDir
		gitSetupDir, err = m.workspaceSetupGitDir(
			ctx, ws, worktreeBasePath, launchSpec,
		)
		if err != nil {
			return m.failSetup(
				ctx,
				ws.ID, workspaceSetupStageClone, err,
			)
		}

		nextStage(workspaceSetupStageWorktree)
		gitDir = gitSetupDir.path
		savedBranch := ws.WorkspaceBranch
		if savedBranch != "" && savedBranch != workspaceBranchUnknown {
			preserveWorktree, err = localBranchExists(ctx, gitDir, savedBranch)
			if err != nil {
				return m.failSetup(ctx, ws.ID, workspaceSetupStageWorktree, err)
			}
		}
		var restored bool
		branch, restored, err = m.addWorktree(
			ctx, gitSetupDir, ws, workspaceGitFetchOptions{
				launchSpec: launchSpec,
			},
		)
		if err != nil {
			return m.failSetup(
				ctx,
				ws.ID, workspaceSetupStageWorktree, err,
			)
		}
		preserveWorktree = preserveWorktree || restored
		commonDir = gitSetupDir.path
		managedClone = !gitSetupDir.localBase
		remote = gitSetupDir.remote
	}
	nextStage("finalize")
	if err := m.configureExecutionWorktree(ctx, ws.WorktreePath, remote, ws.ProjectID != ""); err != nil {
		return m.failSetup(ctx, ws.ID, workspaceSetupStageWorktree, err)
	}
	// Without the helper the workspace still works; only Git commands run in it
	// lose Forge's token.
	if err := m.configureGitCredentialHelper(ctx, ws, ws.WorktreePath); err != nil {
		slog.Warn("configure workspace git credential helper", "workspace_id", ws.ID, "err", err)
	}
	if ws.ItemType == db.WorkspaceItemTypePullRequest && ws.MRHeadRepo != nil {
		branchErr := m.withRepoLockForGitDir(ctx, commonDir, func(scope *worktree.Scope) error {
			return scope.SetUpstream(ctx, managed.WorktreeUpstreamOptions{
				Path:   ws.WorktreePath,
				Policy: managed.UpstreamPolicy{Action: managed.UpstreamClear, Scope: managed.UpstreamRepository},
			})
		})
		if branchErr != nil {
			if !preserveWorktree {
				m.rollbackWorktree(ctx, gitDir, ws, branch)
			}
			return m.failSetup(
				ctx, ws.ID, workspaceSetupStageWorktree,
				fmt.Errorf("clear untrusted branch upstream: %w", branchErr),
			)
		}
	}
	if m.beforeSetupRouteRevalidation != nil {
		m.beforeSetupRouteRevalidation()
	}
	// The repository can go inactive while the clone runs (clones can take
	// minutes), so re-check before declaring the workspace ready.
	routeErr := m.verifyWorkspaceRepository(ctx, ws)
	if routeErr != nil {
		if !preserveWorktree {
			m.rollbackWorktree(ctx, gitDir, ws, branch)
		}
		return m.failSetup(ctx, ws.ID, workspaceSetupStageWorktree, routeErr)
	}
	persistedBranch := branch
	if workspaceUsesOriginHead(ws) && ws.WorkspaceBranch == "" {
		persistedBranch = ""
	}
	if !recoveryPending {
		ws.WorkspaceBranch = persistedBranch
		if err := m.updateWorkspaceBranch(
			ctx, ws.ID, persistedBranch,
		); err != nil {
			if !preserveWorktree {
				m.rollbackWorktree(ctx, gitDir, ws, branch)
			}
			return m.failSetup(
				ctx,
				ws.ID, workspaceSetupStageWorktree, err,
			)
		}
	}

	if managedClone && options.RoborevInitManagedClones {
		nextStage(workspaceSetupStageRepositoryHooks)
		m.recordSetupEvent(
			ctx, ws.ID, workspaceSetupStageRepositoryHooks, "started",
			"setting up managed repository hooks",
		)
		if err := m.setupManagedRepositoryHooks(ctx, commonDir, ws); err != nil {
			// Optional review tooling must not prevent access to the workspace.
			slog.Warn("workspace Roborev setup incomplete", "workspace_id", ws.ID, "err", err)
			m.recordSetupEvent(
				ctx, ws.ID, workspaceSetupStageRepositoryHooks, "warning", err.Error(),
			)
		} else {
			m.recordSetupEvent(
				ctx, ws.ID, workspaceSetupStageRepositoryHooks, "success",
				"managed repository hooks ready",
			)
		}
		// Repository validity remains required even when hook setup failed.
		if err := m.verifyWorkspaceRepository(ctx, ws); err != nil {
			return m.failSetup(ctx, ws.ID, workspaceSetupStageWorktree, err)
		}
	}

	nextStage(workspaceSetupStageTmuxSession)
	terminalWorkspace := ws
	if recoveryPending {
		recovered := *ws
		recovered.WorkspaceBranch = persistedBranch
		terminalWorkspace = &recovered
	}
	if preserveWorktree {
		err = m.EnsureTerminal(ctx, terminalWorkspace)
	} else {
		err = m.newTerminalSession(ctx, terminalWorkspace)
	}
	if err != nil && ws.TerminalBackend == TerminalBackendRex {
		err = rexSetupError{err}
	}
	if err != nil {
		if !preserveWorktree && ws.TerminalBackend == TerminalBackendRex {
			// A shell may already be running in this directory even if setup
			// never received its IDs. Its retry must reuse the same checkout.
			cleanup, cancel := cleanupContext(ctx)
			shell, readErr := m.db.WorkspaceRexShell(cleanup, ws.ID)
			cancel()
			preserveWorktree = readErr != nil || (shell != nil && shell.MayHaveSession())
			if readErr != nil {
				err = errors.Join(err, fmt.Errorf("check Rex ownership before checkout rollback: %w", readErr))
			}
		}
		if !preserveWorktree {
			m.rollbackWorktree(ctx, gitDir, ws, branch)
		}
		return m.failSetup(
			ctx,
			ws.ID, workspaceSetupStageTmuxSession, err,
		)
	}
	m.recordSetupEvent(
		ctx,
		ws.ID, workspaceSetupStageTmuxSession, "success",
		"terminal session started",
	)

	nextStage("ready")
	// Record the final setup event before flipping status: "ready" is
	// the externally visible completion signal, so observers that poll
	// status must never see "ready" while the event log is still
	// missing its last row. failSetup keeps the same event-then-status
	// order on the error path.
	m.recordSetupEvent(
		ctx,
		ws.ID, workspaceSetupStageSetup, "ready",
		"workspace ready",
	)
	if recoveryPending {
		err = m.completeRecoveredWorkspaceSetup(ctx, ws.ID, persistedBranch)
	} else {
		err = m.updateWorkspaceStatus(ctx, ws.ID, "ready", nil)
	}
	if err != nil {
		return m.failSetup(
			ctx,
			ws.ID, workspaceSetupStageSetup,
			fmt.Errorf("update status to ready: %w", err),
		)
	}
	ws.WorkspaceBranch = persistedBranch
	ws.Status = "ready"
	if err := m.rememberHotWorktreeRepository(ctx, commonDir, ws.WorktreePath, remote); err != nil {
		slog.Warn("remember workspace repository for warming", "workspace_id", ws.ID, "err", err)
	}
	return nil
}

func workspaceRequiresExistingDirectory(ws *Workspace) bool {
	return ws != nil && ws.WorkspaceBranch == workspaceBranchRecoveryPending
}

// WorkspaceHeadRepoSnapshot binds a workspace's head-repository trust
// classification to the merge-request snapshot from which it was derived.
type WorkspaceHeadRepoSnapshot struct {
	SnapshotRevision int64
	MRHeadRepo       *string
}

// RefreshWorkspaceHeadRepo recomputes a pull-request workspace's head-repo
// trust classification from the current merge request row and persists it
// when it differs from the stored value, mutating ws.MRHeadRepo in place.
func (m *Manager) RefreshWorkspaceHeadRepo(
	ctx context.Context, ws *Workspace,
) error {
	_, err := m.RefreshWorkspaceHeadRepoSnapshot(ctx, ws)
	return err
}

// RefreshWorkspaceHeadRepoSnapshot refreshes the persisted trust
// classification and returns the merge-request snapshot revision used to
// compute it. Non-pull-request workspaces do not have an MR snapshot.
func (m *Manager) RefreshWorkspaceHeadRepoSnapshot(
	ctx context.Context, ws *Workspace,
) (*WorkspaceHeadRepoSnapshot, error) {
	if ws == nil {
		return nil, ErrWorkspaceNotFound
	}
	if ws.ID != "" {
		current, err := m.db.GetWorkspace(ctx, ws.ID)
		if err != nil {
			return nil, fmt.Errorf(
				"reload workspace for head classification: %w", err,
			)
		}
		if current == nil {
			return nil, ErrWorkspaceNotFound
		}
		*ws = *current
	}
	if ws.ID != "" && ws.RepoID == 0 {
		return nil, ErrWorkspaceRepositoryUnresolved
	}
	if ws.ItemType != db.WorkspaceItemTypePullRequest {
		return nil, nil
	}
	for {
		if m.beforeHeadRepoSnapshotRepoLookup != nil {
			m.beforeHeadRepoSnapshotRepoLookup()
		}
		var repo *db.ActiveRepo
		var err error
		if ws.RepoID != 0 {
			repo, err = m.db.GetActiveRepoByID(ctx, ws.RepoID)
		} else {
			repo, err = m.workspaceRepo(
				ctx, ws.Platform, ws.PlatformHost, ws.RepoOwner, ws.RepoName,
			)
		}
		if err != nil {
			return nil, fmt.Errorf("look up workspace repo: %w", err)
		}
		if repo == nil {
			if ws.RepoID != 0 {
				return nil, ErrWorkspaceRepositoryUnresolved
			}
			refreshed := platform.HeadRepo(
				ws.Platform, ws.PlatformHost, ws.RepoOwner, ws.RepoName, "",
			)
			if m.afterHeadRepoSnapshotRead != nil {
				m.afterHeadRepoSnapshotRead()
			}
			ws.MRHeadRepo = refreshed
			return &WorkspaceHeadRepoSnapshot{
				MRHeadRepo: refreshed,
			}, nil
		}
		mr, lookupErr := m.db.GetMergeRequestByRepoIDAndNumber(
			ctx, repo.ID, ws.ItemNumber,
		)
		if lookupErr != nil {
			return nil, fmt.Errorf("look up workspace merge request: %w", lookupErr)
		}
		cloneURL := ""
		var snapshotRevision int64
		removed, visibilityErr := m.db.IsArchiveItemRemovedUpstream(
			ctx, repo.ID, db.ArchiveItemTypeMergeRequest, ws.ItemNumber,
		)
		if visibilityErr != nil {
			return nil, fmt.Errorf(
				"check workspace merge request visibility: %w", visibilityErr,
			)
		}
		if mr != nil {
			snapshotRevision = mr.SnapshotRevision
			if !removed {
				cloneURL = mr.HeadRepoCloneURL
			}
			if !removed && mr.HeadRepoIdentityStale {
				return &WorkspaceHeadRepoSnapshot{
					SnapshotRevision: snapshotRevision,
					MRHeadRepo:       ws.MRHeadRepo,
				}, nil
			}
		}
		refreshed := platform.HeadRepo(
			ws.Platform, ws.PlatformHost, ws.RepoOwner, ws.RepoName, cloneURL,
		)
		if m.afterHeadRepoSnapshotRead != nil {
			m.afterHeadRepoSnapshotRead()
		}
		if ws.ID == "" {
			ws.MRHeadRepo = refreshed
			return &WorkspaceHeadRepoSnapshot{
				SnapshotRevision: snapshotRevision,
				MRHeadRepo:       refreshed,
			}, nil
		}
		applied, updateErr := m.db.UpdateWorkspaceMRHeadRepoForSnapshot(
			ctx,
			ws.ID,
			repo.ID,
			ws.ItemNumber,
			snapshotRevision,
			removed,
			refreshed,
		)
		if updateErr != nil {
			return nil, fmt.Errorf(
				"persist refreshed head repository: %w", updateErr,
			)
		}
		if !applied {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			continue
		}
		ws.MRHeadRepo = refreshed
		return &WorkspaceHeadRepoSnapshot{
			SnapshotRevision: snapshotRevision,
			MRHeadRepo:       refreshed,
		}, nil
	}
}

type existingWorkspaceWorktreeResult struct {
	branch       string
	commonDir    string
	remote       string
	managedClone bool
	reused       bool
}

func (m *Manager) reuseExistingWorkspaceWorktree(
	ctx context.Context, ws *Workspace, launchSpec *WorkspaceLaunchSpec,
) (string, bool, error) {
	result, err := m.reuseExistingWorkspaceWorktreeDetails(ctx, ws, launchSpec)
	return result.branch, result.reused, err
}

func (m *Manager) reuseExistingWorkspaceWorktreeDetails(
	ctx context.Context,
	ws *Workspace,
	launchSpec *WorkspaceLaunchSpec,
) (existingWorkspaceWorktreeResult, error) {
	info, err := os.Lstat(ws.WorktreePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return existingWorkspaceWorktreeResult{}, nil
		}
		return existingWorkspaceWorktreeResult{}, fmt.Errorf("stat existing worktree: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return existingWorkspaceWorktreeResult{}, nil
	}
	commonDir, err := worktreegit.CommonDir(ctx, ws.WorktreePath)
	if err != nil {
		if worktree.IsCheckoutAbsent(err) {
			return existingWorkspaceWorktreeResult{}, nil
		}
		return existingWorkspaceWorktreeResult{}, fmt.Errorf("inspect existing worktree: %w", err)
	}
	owned, err := m.gitDirOwnsLinkedWorktree(ctx, commonDir, ws.WorktreePath)
	if err != nil {
		return existingWorkspaceWorktreeResult{}, err
	}
	if !owned {
		return existingWorkspaceWorktreeResult{}, nil
	}
	prov, err := m.existingWorkspaceWorktreeProvenance(
		ctx, commonDir, ws,
	)
	if err != nil {
		return existingWorkspaceWorktreeResult{}, err
	}
	if !prov.reusable {
		return existingWorkspaceWorktreeResult{}, nil
	}
	if m.beforeExistingWorktreeRepoLock != nil {
		m.beforeExistingWorktreeRepoLock()
	}
	var branch string
	if err := m.withRepoLockForGitDir(ctx, commonDir, func(scope *worktree.Scope) error {
		if err := m.revalidateExistingWorkspaceWorktree(
			ctx, commonDir, prov.localBase, ws,
		); err != nil {
			return err
		}
		var useMergeRequestHeadRef bool
		if err := m.withCurrentManagedCloneOrigin(
			ctx, commonDir, prov.localBase, ws, launchSpec, func() error {
				var refreshErr error
				useMergeRequestHeadRef, refreshErr = m.refreshExistingWorkspaceWorktree(
					ctx, scope, commonDir, prov.remote, ws, launchSpec, !prov.localBase,
				)
				return refreshErr
			},
		); err != nil {
			return err
		}
		currentBranch, branchErr := worktreeCurrentBranch(ctx, ws.WorktreePath)
		if branchErr != nil {
			return branchErr
		}
		var ok bool
		branch, ok, branchErr = existingWorkspacePersistedBranch(
			ctx, commonDir, prov.remote, ws, currentBranch, prov.localBase,
			useMergeRequestHeadRef,
		)
		if branchErr != nil {
			return branchErr
		}
		if !ok {
			return fmt.Errorf(
				"existing worktree branch %q does not match workspace-owned branch for %s #%d",
				currentBranch, ws.ItemType, ws.ItemNumber,
			)
		}
		if _, err := scope.Recover(ctx, worktree.RecoveryRequest{Path: ws.WorktreePath, Branch: currentBranch, Mode: worktree.AdoptExistingOnly, Identity: workspaceIdentity(ws)}); err != nil {
			return fmt.Errorf("record workspace ownership: %w", err)
		}
		return nil
	}); err != nil {
		return existingWorkspaceWorktreeResult{}, err
	}
	return existingWorkspaceWorktreeResult{
		branch: branch, commonDir: commonDir, remote: prov.remote, managedClone: !prov.localBase, reused: true,
	}, nil
}

func (m *Manager) revalidateExistingWorkspaceWorktree(
	ctx context.Context,
	expectedCommonDir string,
	expectedLocalBase bool,
	ws *Workspace,
) error {
	info, err := os.Lstat(ws.WorktreePath)
	if errors.Is(err, os.ErrNotExist) {
		return &WorkspaceDirectoryRecoveryError{
			Reason: WorkspaceDirectoryMissing,
		}
	}
	if err != nil {
		return fmt.Errorf("stat existing worktree under repository lock: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return &WorkspaceDirectoryRecoveryError{
			Reason: WorkspaceDirectoryNotLinkedWorktree,
		}
	}
	currentCommonDir, err := worktreegit.CommonDir(ctx, ws.WorktreePath)
	if err != nil {
		if worktree.IsCheckoutAbsent(err) {
			return &WorkspaceDirectoryRecoveryError{
				Reason: WorkspaceDirectoryNotLinkedWorktree,
			}
		}
		return fmt.Errorf("inspect existing worktree under repository lock: %w", err)
	}
	current, err := canonicalFilesystemPath(currentCommonDir)
	if err != nil {
		return fmt.Errorf("resolve existing worktree repository: %w", err)
	}
	expected, err := canonicalFilesystemPath(expectedCommonDir)
	if err != nil {
		return fmt.Errorf("resolve expected worktree repository: %w", err)
	}
	if current != expected {
		return &WorkspaceDirectoryRecoveryError{
			Reason: WorkspaceDirectoryRepositoryMismatch,
		}
	}
	owned, err := m.gitDirOwnsLinkedWorktree(ctx, currentCommonDir, ws.WorktreePath)
	if err != nil {
		return fmt.Errorf("revalidate existing linked worktree: %w", err)
	}
	if !owned {
		return &WorkspaceDirectoryRecoveryError{
			Reason: WorkspaceDirectoryNotLinkedWorktree,
		}
	}
	prov, err := m.existingWorkspaceWorktreeProvenance(
		ctx, currentCommonDir, ws,
	)
	if err != nil {
		return fmt.Errorf("revalidate existing worktree provenance: %w", err)
	}
	if !prov.reusable || prov.localBase != expectedLocalBase {
		return &WorkspaceDirectoryRecoveryError{
			Reason: WorkspaceDirectoryRepositoryMismatch,
		}
	}
	return nil
}

func (m *Manager) ensureWorkspacePathAvailable(
	ctx context.Context, ws *Workspace,
) error {
	_, err := os.Lstat(ws.WorktreePath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("stat workspace destination: %w", err)
	}
	if _, err := m.inspectExistingWorkspaceDirectory(ctx, ws); err != nil {
		return err
	}
	return &WorkspaceDirectoryRecoveryError{
		Reason: WorkspaceDirectoryNotLinkedWorktree,
	}
}

// existingWorkspaceWorktreeProvenance decides whether the path already
// recorded for this workspace may be refreshed and reused. The ownership
// matrix is intentionally narrow:
//   - expected managed clone: reusable for synthetic PR branches, persisted
//     workspace branches, issue branches, and detached/unknown heads that later
//     pass branch validation;
//   - current configured local base: reusable only for same-repo workspaces
//     after validating the actual worktree config, hooks, refspecs, and origin;
//   - fork PR/MR: reusable only from the managed clone, never from a local base;
//   - matching origin from any other git dir, stale local-base config, or a
//     user-created checkout at the deterministic path: not reusable.
//
// If reuse fails after this point, Setup records an error and leaves the
// worktree in place. Cleanup later deletes only branches that the persisted
// workspace branch proves kenn-forge owns; an empty or unknown branch marker is
// deliberately treated as user-owned.
type workspaceWorktreeProvenance struct {
	remote    string
	localBase bool
	reusable  bool
}

func (m *Manager) existingWorkspaceWorktreeProvenance(
	ctx context.Context,
	commonDir string,
	ws *Workspace,
) (workspaceWorktreeProvenance, error) {
	if ws.ProjectID != "" {
		project, err := m.workspaceProject(ctx, ws)
		if err != nil {
			return workspaceWorktreeProvenance{}, err
		}
		baseDir, err := worktreegit.CommonDir(ctx, project.LocalPath)
		if err != nil {
			return workspaceWorktreeProvenance{}, err
		}
		actual, err := canonicalFilesystemPath(commonDir)
		if err != nil {
			return workspaceWorktreeProvenance{}, err
		}
		expected, err := canonicalFilesystemPath(baseDir)
		if err != nil {
			return workspaceWorktreeProvenance{}, err
		}
		return workspaceWorktreeProvenance{localBase: true, reusable: actual == expected}, nil
	}
	usesManagedClone, err := m.existingWorktreeUsesManagedClone(ctx, commonDir, ws)
	if err != nil {
		return workspaceWorktreeProvenance{}, err
	}
	if usesManagedClone {
		return workspaceWorktreeProvenance{remote: originRemoteName, reusable: true}, nil
	}
	if ws.MRHeadRepo != nil {
		return workspaceWorktreeProvenance{}, nil
	}
	usesLocalBase, err := m.workspaceWorktreeUsesLocalBase(ctx, commonDir, ws)
	if err != nil || !usesLocalBase {
		return workspaceWorktreeProvenance{}, err
	}
	base, err := ValidateWorktreeBasePath(
		ctx, ws.WorktreePath, ws.Platform, ws.PlatformHost, ws.RepoOwner, ws.RepoName,
		m.allowsInsecureHTTP(ws.Platform, ws.PlatformHost),
	)
	if err != nil {
		return workspaceWorktreeProvenance{}, err
	}
	return workspaceWorktreeProvenance{remote: base.Remote, localBase: true, reusable: true}, nil
}

func (m *Manager) existingWorktreeUsesManagedClone(
	ctx context.Context,
	commonDir string,
	ws *Workspace,
) (bool, error) {
	if m.clones == nil {
		return false, nil
	}
	candidates, err := m.workspaceManagedCloneCandidates(ctx, ws)
	if err != nil {
		return false, err
	}
	actualDir, pathErr := canonicalFilesystemPath(commonDir)
	if pathErr == nil {
		pathMatches := false
		for _, candidate := range candidates {
			ready, readyErr := gitCloneDirReady(candidate.path)
			if readyErr != nil || !ready {
				continue
			}
			expectedDir, expectedErr := canonicalFilesystemPath(candidate.path)
			if expectedErr == nil && actualDir == expectedDir {
				pathMatches = true
				break
			}
		}
		if pathMatches {
			for _, candidate := range candidates {
				if validateBaseRemoteURLs(
					ctx, commonDir, originRemoteName, candidate.platform, candidate.platformHost,
					candidate.owner, candidate.name,
					m.allowsInsecureHTTP(candidate.platform, candidate.platformHost),
				) == nil {
					return true, nil
				}
			}
		}
	}
	return false, nil
}

type managedCloneCandidate struct {
	path         string
	platform     string
	platformHost string
	owner        string
	name         string
}

func (m *Manager) workspaceManagedCloneCandidates(
	ctx context.Context, ws *Workspace,
) ([]managedCloneCandidate, error) {
	repo, err := m.workspaceRepositoryRef(ctx, ws)
	if err != nil {
		return nil, err
	}
	cloneCtx := gitclone.WithRepositoryIdentity(ctx, repo.providerIdentity())
	candidates := make([]managedCloneCandidate, 0, 4)
	seen := make(map[string]struct{})
	appendCandidate := func(
		candidateCtx context.Context,
		platform, host, owner, name string,
	) error {
		path, err := m.clones.ClonePathForContext(
			candidateCtx, platform, host, owner, name,
		)
		if err != nil {
			return err
		}
		if _, ok := seen[path]; ok {
			return nil
		}
		seen[path] = struct{}{}
		candidates = append(candidates, managedCloneCandidate{
			path: path, platform: platform, platformHost: host,
			owner: owner, name: name,
		})
		return nil
	}
	if err := appendCandidate(
		cloneCtx,
		repo.Platform, repo.PlatformHost, repo.Owner, repo.Name,
	); err != nil {
		return nil, err
	}
	// Every bare clone in the repository's own identity namespace belongs to
	// it, including clones left at an earlier route after a rename: linked
	// worktrees cannot move between bare repositories.
	clones, err := m.clones.ClonesForContext(cloneCtx, repo.Platform)
	if err != nil {
		return nil, fmt.Errorf("list managed clones: %w", err)
	}
	for _, clone := range clones {
		if err := appendCandidate(
			cloneCtx, repo.Platform, clone.Host, clone.Owner, clone.Name,
		); err != nil {
			return nil, err
		}
	}
	return candidates, nil
}

// workspaceManagedClonePaths returns every bare clone path within the
// repository's provider-identity namespace.
func (m *Manager) workspaceManagedClonePaths(
	ctx context.Context, ws *Workspace,
) ([]string, error) {
	candidates, err := m.workspaceManagedCloneCandidates(ctx, ws)
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(candidates)+1)
	for _, candidate := range candidates {
		paths = append(paths, candidate.path)
	}
	return paths, nil
}

// withCurrentManagedCloneOrigin runs fetch after pointing a managed clone's
// origin at the workspace's current repository route, which a rename may have
// moved. The previous origin is restored when retargeting or fetch fails.
// Local bases keep their configured remote.
func (m *Manager) withCurrentManagedCloneOrigin(
	ctx context.Context,
	commonDir string,
	localBase bool,
	ws *Workspace,
	launchSpec *WorkspaceLaunchSpec,
	fetch func() error,
) error {
	if localBase {
		return fetch()
	}
	previousOriginURLs, err := gitConfigValues(ctx, commonDir, "remote.origin.url")
	if err != nil {
		return fmt.Errorf("snapshot managed clone origin: %w", err)
	}
	err = m.retargetManagedCloneOrigin(ctx, commonDir, ws, launchSpec)
	if err == nil {
		if err = fetch(); err == nil {
			return nil
		}
	}
	restoreErr := restoreGitConfigValues(
		context.WithoutCancel(ctx), commonDir,
		"remote.origin.url", previousOriginURLs,
	)
	if restoreErr != nil {
		restoreErr = fmt.Errorf("restore managed clone origin: %w", restoreErr)
	}
	return errors.Join(err, restoreErr)
}

func (m *Manager) retargetManagedCloneOrigin(
	ctx context.Context,
	commonDir string,
	ws *Workspace,
	launchSpec *WorkspaceLaunchSpec,
) error {
	var remoteURL string
	if launchSpec != nil {
		remoteURL = launchSpec.Repository.CloneURL
	} else {
		var err error
		remoteURL, err = m.workspaceSetupRemoteURL(
			ctx, ws.Platform, ws.PlatformHost, ws.RepoOwner, ws.RepoName,
		)
		if err != nil {
			return err
		}
	}
	if err := validateBaseRemoteURL(
		remoteURL, originRemoteName, ws.Platform, ws.PlatformHost, ws.RepoOwner, ws.RepoName,
		m.allowsInsecureHTTP(ws.Platform, ws.PlatformHost),
	); err != nil {
		return fmt.Errorf("validate managed clone origin after rename: %w", err)
	}
	if err := runGitWithoutHooks(
		ctx, commonDir, "remote", "set-url", "origin", remoteURL,
	); err != nil {
		return fmt.Errorf("update managed clone origin after rename: %w", err)
	}
	return nil
}

func (m *Manager) refreshExistingWorkspaceWorktree(
	ctx context.Context, scope *worktree.Scope,
	commonDir string,
	remote string,
	ws *Workspace,
	launchSpec *WorkspaceLaunchSpec,
	managedClone bool,
) (bool, error) {
	if err := m.fetchWorkspaceBase(
		ctx, commonDir, ws.Platform, ws.PlatformHost,
		ws.RepoOwner, ws.RepoName, remote, false, managedClone,
	); err != nil {
		return false, err
	}
	if err := m.syncWorkspaceBaseBranch(ctx, scope, commonDir, remote, ws, managedClone); err != nil {
		return false, err
	}
	if ws.ItemType != db.WorkspaceItemTypePullRequest {
		return false, nil
	}
	fetchErr := m.fetchWorkspaceMergeRequestHeadRef(
		ctx, commonDir, remote, ws, launchSpec, managedClone,
	)
	if fetchErr != nil {
		if ws.MRHeadRepo != nil {
			return false, fetchErr
		}
		return false, nil
	}
	return true, nil
}

func (m *Manager) workspaceWorktreeUsesLocalBase(
	ctx context.Context,
	commonDir string,
	ws *Workspace,
) (bool, error) {
	repo, err := m.workspaceRepositoryRef(ctx, ws)
	if err != nil {
		return false, err
	}
	base, ok, err := m.localWorktreeBaseDir(ctx, repo)
	if err != nil || !ok {
		return false, err
	}
	baseCommonDir, err := worktreegit.CommonDir(ctx, base.Path)
	if err != nil {
		return false, fmt.Errorf("inspect local worktree base: %w", err)
	}
	actualDir, err := canonicalFilesystemPath(commonDir)
	if err != nil {
		return false, fmt.Errorf("resolve existing worktree git dir: %w", err)
	}
	expectedDir, err := canonicalFilesystemPath(baseCommonDir)
	if err != nil {
		return false, fmt.Errorf("resolve local worktree base git dir: %w", err)
	}
	return actualDir == expectedDir, nil
}

func existingWorkspacePersistedBranch(
	ctx context.Context,
	gitDir string,
	remote string,
	ws *Workspace,
	currentBranch string,
	localBase bool,
	useMergeRequestHeadRef bool,
) (string, bool, error) {
	if workspaceRequiresExistingDirectory(ws) {
		return currentBranch, currentBranch == ws.GitHeadRef, nil
	}
	if ws.WorkspaceBranch != "" && ws.WorkspaceBranch != workspaceBranchUnknown {
		return ws.WorkspaceBranch, currentBranch == ws.WorkspaceBranch, nil
	}
	// Registration and repository provenance were checked by the caller. An
	// empty marker records adoption, including a detached checkout.
	if ws.WorkspaceBranch == "" {
		return "", true, nil
	}
	if ws.ItemType == db.WorkspaceItemTypePullRequest &&
		IsSyntheticPRWorktreeBranch(ws.ItemNumber, currentBranch) {
		ok, err := existingWorkspaceHeadMatchesCurrentHead(
			ctx, gitDir, remote, ws, currentBranch, useMergeRequestHeadRef,
		)
		return currentBranch, ok, err
	}
	if currentBranch != "" && currentBranch == ws.GitHeadRef {
		if ws.ItemType == db.WorkspaceItemTypePullRequest {
			ok, err := existingWorkspaceHeadMatchesCurrentHead(
				ctx, gitDir, remote, ws, currentBranch, useMergeRequestHeadRef,
			)
			if err != nil || !ok {
				return "", false, err
			}
			if localBase {
				return "", true, nil
			}
			return currentBranch, true, nil
		}
		headSHA, ok, err := worktreegit.RefSHA(ctx, ws.WorktreePath, "HEAD")
		if err != nil || !ok {
			return "", false, err
		}
		startSHA, ok, err := worktreegit.RefSHA(ctx, ws.WorktreePath, workspaceStartRef(ws, remote))
		if err != nil || !ok {
			return "", false, err
		}
		if headSHA != startSHA {
			return "", false, nil
		}
		return currentBranch, true, nil
	}
	return "", false, nil
}

func existingWorkspaceHeadMatchesCurrentHead(
	ctx context.Context,
	gitDir, remote string,
	ws *Workspace,
	currentBranch string,
	useMergeRequestHeadRef bool,
) (bool, error) {
	headSHA, ok, err := worktreegit.RefSHA(ctx, ws.WorktreePath, "HEAD")
	if err != nil || !ok {
		return false, err
	}
	expectedRef, err := workspaceFallbackStartRef(
		ctx, gitDir, remote, ws, useMergeRequestHeadRef,
	)
	if err != nil {
		return false, err
	}
	expectedSHA, ok, err := worktreegit.RefSHA(ctx, gitDir, expectedRef)
	if err != nil || !ok {
		return false, err
	}
	if headSHA != expectedSHA {
		return false, fmt.Errorf(
			"existing worktree branch %q points at %s, not current workspace head %s",
			currentBranch, headSHA, expectedSHA,
		)
	}
	return true, nil
}

func worktreeCurrentBranch(ctx context.Context, path string) (string, error) {
	out, err := worktreegit.CombinedOutput(ctx, path, "branch", "--show-current")
	if err != nil {
		return "", fmt.Errorf("inspect existing worktree branch: %w", err)
	}
	return strings.TrimSpace(out), nil
}

func (m *Manager) workspaceProject(ctx context.Context, ws *Workspace) (*db.Project, error) {
	return m.db.GetProjectByID(ctx, ws.ProjectID)
}

func (m *Manager) workspaceSetupGitDir(
	ctx context.Context,
	ws *Workspace,
	worktreeBasePath string,
	launchSpec *WorkspaceLaunchSpec,
) (workspaceGitDir, error) {
	if ws.ProjectID != "" {
		project, err := m.workspaceProject(ctx, ws)
		if err != nil {
			return workspaceGitDir{}, err
		}
		return workspaceGitDir{path: project.LocalPath, localBase: true}, nil
	}
	repo, err := m.workspaceRepositoryRef(ctx, ws)
	if err != nil {
		return workspaceGitDir{}, err
	}
	if launchSpec != nil {
		repo.Key = launchSpec.Repository.Key
	}
	if ws.MRHeadRepo == nil {
		if strings.TrimSpace(worktreeBasePath) != "" {
			base, err := ValidateWorktreeBasePath(
				ctx, worktreeBasePath, ws.Platform, ws.PlatformHost, ws.RepoOwner, ws.RepoName,
				m.allowsInsecureHTTP(ws.Platform, ws.PlatformHost),
			)
			return workspaceGitDir{path: base.Path, remote: base.Remote, localBase: err == nil}, err
		}
		if base, ok, err := m.localWorktreeBaseDir(ctx, repo); err != nil || ok {
			return workspaceGitDir{path: base.Path, remote: base.Remote, localBase: err == nil}, err
		}
	}

	if m.clones == nil {
		return workspaceGitDir{}, errors.New("clone manager not set")
	}

	var remoteURL string
	if launchSpec != nil {
		remoteURL = launchSpec.Repository.CloneURL
	} else {
		var err error
		remoteURL, err = m.workspaceSetupRemoteURL(
			ctx, ws.Platform, ws.PlatformHost, ws.RepoOwner, ws.RepoName,
		)
		if err != nil {
			return workspaceGitDir{}, err
		}
	}
	cloneCtx := gitclone.WithRepositoryIdentity(ctx, repo.providerIdentity())
	if err := m.clones.EnsureCloneValidated(
		cloneCtx, ws.Platform, ws.PlatformHost, ws.RepoOwner, ws.RepoName, remoteURL,
		nil,
	); err != nil {
		return workspaceGitDir{}, err
	}

	cloneDir, err := m.clones.ClonePathForContext(
		cloneCtx, ws.Platform, ws.PlatformHost, ws.RepoOwner, ws.RepoName,
	)
	if err != nil {
		return workspaceGitDir{}, err
	}
	return workspaceGitDir{path: cloneDir, remote: originRemoteName}, nil
}

func (m *Manager) workspaceSetupRemoteURL(
	ctx context.Context, platform, platformHost, owner, name string,
) (string, error) {
	repo, err := m.db.GetRepoByIdentity(ctx, db.RepoIdentity{
		Platform:     platform,
		PlatformHost: platformHost,
		Owner:        owner,
		Name:         name,
	})
	if err != nil {
		return "", fmt.Errorf("look up repo clone URL: %w", err)
	}
	if repo == nil {
		return workspaceCloneRemoteURL(nil, platform, platformHost, owner, name), nil
	}
	return workspaceCloneRemoteURL(repo.Row(), platform, platformHost, owner, name), nil
}

func (m *Manager) localWorktreeBaseDir(
	ctx context.Context, repo workspaceRepoRef,
) (WorktreeBase, bool, error) {
	if m.worktreeBaseResolver == nil {
		return WorktreeBase{}, false, nil
	}
	raw, ok, err := m.worktreeBaseResolver(ctx, WorktreeBaseRepository{
		Platform:     repo.Platform,
		PlatformHost: repo.PlatformHost,
		Key:          repo.Key,
		Owner:        repo.Owner,
		Name:         repo.Name,
	})
	if err != nil {
		return WorktreeBase{}, false, err
	}
	raw = strings.TrimSpace(raw)
	if !ok || raw == "" {
		return WorktreeBase{}, false, nil
	}
	base, err := ValidateWorktreeBasePath(
		ctx, raw, repo.Platform, repo.PlatformHost, repo.Owner, repo.Name,
		m.allowsInsecureHTTP(repo.Platform, repo.PlatformHost),
	)
	if err != nil {
		return WorktreeBase{}, false, err
	}
	return base, true, nil
}

func (m *Manager) workspaceRepositoryRef(
	ctx context.Context, ws *Workspace,
) (workspaceRepoRef, error) {
	repoRef := workspaceRepoRef{
		ID:           ws.RepoID,
		Platform:     ws.Platform,
		PlatformHost: ws.PlatformHost,
		Owner:        ws.RepoOwner,
		Name:         ws.RepoName,
	}
	if ws.RepoID == 0 {
		return repoRef, nil
	}
	repo, err := m.db.GetRepoByID(ctx, ws.RepoID)
	if err != nil {
		return workspaceRepoRef{}, fmt.Errorf("look up workspace repository: %w", err)
	}
	if repo == nil {
		return workspaceRepoRef{}, fmt.Errorf(
			"%w: workspace repository not found", ErrWorkspaceNotFound,
		)
	}
	repoRef.Key = repo.Key
	return repoRef, nil
}

// WorktreeBase is the validated local checkout and the remote resolved from its
// repository identity. Remote is resolved rather than assumed to be origin.
type WorktreeBase struct {
	// Path is the canonical filesystem path of the validated checkout.
	Path string
	// Remote is resolved from the checkout rather than assumed to be origin.
	Remote string
}

// ValidateWorktreeBasePath verifies that path is an existing local Git
// worktree whose resolved remote matches the tracked repository identity.
func ValidateWorktreeBasePath(
	ctx context.Context, path, provider, platformHost, owner, name string,
	allowInsecureHTTP bool,
) (WorktreeBase, error) {
	expanded, err := config.ExpandTilde(strings.TrimSpace(path))
	if err != nil {
		return WorktreeBase{}, fmt.Errorf("resolve path: %w", err)
	}
	abs, err := filepath.Abs(expanded)
	if err != nil {
		return WorktreeBase{}, fmt.Errorf("resolve path: %w", err)
	}
	evaluated, err := filepath.EvalSymlinks(abs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return WorktreeBase{}, fmt.Errorf("path does not exist: %s", abs)
		}
		return WorktreeBase{}, fmt.Errorf("resolve symbolic links: %w", err)
	}
	abs = evaluated
	stat, err := os.Stat(abs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return WorktreeBase{}, fmt.Errorf("path does not exist: %s", abs)
		}
		return WorktreeBase{}, fmt.Errorf("stat path: %w", err)
	}
	if !stat.IsDir() {
		return WorktreeBase{}, fmt.Errorf("path is not a directory: %s", abs)
	}
	insideWorkTree, err := worktreegit.UncappedOutput(ctx, abs, "rev-parse", "--is-inside-work-tree")
	if err != nil {
		return WorktreeBase{}, fmt.Errorf("path is not a git worktree: %w", err)
	}
	if strings.TrimSpace(insideWorkTree) != "true" {
		return WorktreeBase{}, fmt.Errorf("path is not a git worktree: %s", abs)
	}
	if err := validateNoExecutableLocalGitConfig(ctx, abs, "", false); err != nil {
		return WorktreeBase{}, err
	}
	remote, err := resolveWorktreeBaseRemote(
		ctx, abs, provider, platformHost, owner, name, allowInsecureHTTP,
	)
	if err != nil {
		return WorktreeBase{}, err
	}
	if err := validateBaseRemoteURLs(
		ctx, abs, remote, provider, platformHost, owner, name, allowInsecureHTTP,
	); err != nil {
		return WorktreeBase{}, err
	}
	if err := validateBaseFetchRefspec(ctx, abs, remote); err != nil {
		return WorktreeBase{}, err
	}
	return WorktreeBase{Path: abs, Remote: remote}, nil
}

func (m *Manager) allowsInsecureHTTP(platform, platformHost string) bool {
	return m.clones != nil && m.clones.AllowsInsecureHTTP(platform, platformHost)
}

func (m *Manager) workspaceRepo(
	ctx context.Context,
	provider, platformHost, owner, name string,
) (*db.ActiveRepo, error) {
	identity, err := workspaceRepoIdentity(provider, platformHost, owner, name)
	if err != nil {
		return nil, err
	}
	return m.db.GetRepoByIdentity(ctx, identity)
}

func workspaceRepoIdentity(
	provider, platformHost, owner, name string,
) (db.RepoIdentity, error) {
	provider = strings.TrimSpace(provider)
	if provider == "" {
		return db.RepoIdentity{}, errors.New("provider is required")
	}
	kind, err := platform.NormalizeKind(provider)
	if err != nil {
		return db.RepoIdentity{}, err
	}
	return db.RepoIdentity{
		Platform:     string(kind),
		PlatformHost: platformHost,
		RepoPath:     owner + "/" + name,
	}, nil
}

func validateNoExecutableLocalGitConfig(ctx context.Context, dir, managedHelper string, allowCredentialHelpers bool) error {
	keys, err := localGitConfigKeys(ctx, dir)
	if err != nil {
		return fmt.Errorf("inspect executable local git config: %w", err)
	}
	for _, key := range keys {
		if allowCredentialHelpers && strings.HasPrefix(strings.ToLower(key), "credential.") && strings.HasSuffix(strings.ToLower(key), ".helper") {
			continue
		}
		if strings.EqualFold(key, "credential.helper") && managedHelper != "" {
			out, err := procutil.Output(ctx, worktreegit.Command(ctx, dir, "config", "--local", "--get-all", key), "git subprocess capacity")
			if err != nil {
				return fmt.Errorf("inspect managed Git helper: %w", err)
			}
			if strings.TrimSpace(string(out)) == managedHelper {
				continue
			}
		}
		if localGitConfigKeyMayExecute(key) {
			return fmt.Errorf(
				"local git config %q may execute or rewrite git commands",
				key,
			)
		}
	}
	return nil
}

func localGitConfigKeyMayExecute(key string) bool {
	key = strings.ToLower(strings.TrimSpace(key))
	return key == "core.fsmonitor" ||
		key == "core.alternaterefscommand" ||
		key == "core.askpass" ||
		key == "core.gitproxy" ||
		key == "core.sshcommand" ||
		key == "credential.helper" ||
		key == "diff.external" ||
		key == "fetch.recursesubmodules" ||
		strings.HasPrefix(key, "http.") ||
		key == "submodule.recurse" ||
		(strings.HasPrefix(key, "credential.") &&
			strings.HasSuffix(key, ".helper")) ||
		(strings.HasPrefix(key, "diff.") &&
			(strings.HasSuffix(key, ".command") ||
				strings.HasSuffix(key, ".textconv"))) ||
		(strings.HasPrefix(key, "filter.") &&
			(strings.HasSuffix(key, ".process") ||
				strings.HasSuffix(key, ".clean") ||
				strings.HasSuffix(key, ".smudge"))) ||
		(strings.HasPrefix(key, "remote.") &&
			strings.HasSuffix(key, ".proxy")) ||
		(strings.HasPrefix(key, "url.") &&
			strings.HasSuffix(key, ".insteadof")) ||
		key == "include.path" ||
		(strings.HasPrefix(key, "includeif.") &&
			strings.HasSuffix(key, ".path")) ||
		(strings.HasPrefix(key, "protocol.") &&
			strings.HasSuffix(key, ".allow"))
}

// Managed-clone call sites pass the origin remote explicitly.
const originRemoteName = "origin"

func resolveWorktreeBaseRemote(
	ctx context.Context, dir, provider, platformHost, owner, name string,
	allowInsecureHTTP bool,
) (string, error) {
	names, err := gitRemoteNames(ctx, dir)
	if err != nil {
		return "", fmt.Errorf("list git remotes: %w", err)
	}
	var matches []string
	var unsafeMatches []string
	for _, remote := range names {
		remoteURLs, err := gitConfigValues(ctx, dir, "remote."+remote+".url")
		if err != nil {
			return "", fmt.Errorf("read %q remote: %w", remote, err)
		}
		identityMatch := false
		for _, remoteURL := range remoteURLs {
			if remoteMatchesRepositoryIdentity(remoteURL, provider, platformHost, owner, name) {
				identityMatch = true
				break
			}
		}
		if !identityMatch {
			continue
		}
		if !validGitRemoteName(remote) {
			unsafeMatches = append(unsafeMatches, remote)
			continue
		}
		matches = append(matches, remote)
	}
	if len(unsafeMatches) > 0 {
		return "", fmt.Errorf("git remote name %q is unsafe", unsafeMatches[0])
	}
	if len(matches) == 0 {
		return "", fmt.Errorf(
			"no git remote matches configured repository %q on host %q; inspected remotes: %s",
			owner+"/"+name, platformHost, strings.Join(names, ", "),
		)
	}
	if len(matches) > 1 {
		return "", fmt.Errorf(
			"git remotes %q and %q both match configured repository %q on host %q",
			matches[0], matches[1], owner+"/"+name, platformHost,
		)
	}
	return matches[0], nil
}

func remoteMatchesRepositoryIdentity(
	remoteURL, provider, platformHost, owner, name string,
) bool {
	return gitremote.RemoteHost(remoteURL) != "" &&
		gitremote.RemoteRepoPath(remoteURL) != "" &&
		platform.ValidateRemoteIdentity(platform.RepoRef{
			Platform: platform.Kind(provider),
			Host:     platformHost, Owner: owner, Name: name,
		}, remoteURL) == nil
}

func validGitRemoteName(remote string) bool {
	return remote != "" && remote[0] != '-' &&
		!strings.ContainsAny(remote, " \t\r\n")
}

func validateBaseRemoteURLs(
	ctx context.Context, dir, remote, provider, platformHost, owner, name string,
	allowInsecureHTTP bool,
) error {
	remoteURLs, err := gitConfigValues(ctx, dir, "remote."+remote+".url")
	if err != nil {
		return fmt.Errorf("read %q remote: %w", remote, err)
	}
	if len(remoteURLs) == 0 {
		return fmt.Errorf("read %q remote: no URL configured", remote)
	}
	for _, remoteURL := range remoteURLs {
		if err := validateBaseRemoteURL(
			remoteURL, remote, provider, platformHost, owner, name, allowInsecureHTTP,
		); err != nil {
			return err
		}
	}
	return nil
}

func validateBaseRemoteURL(
	remoteURL, remote, provider, platformHost, owner, name string,
	allowInsecureHTTP bool,
) error {
	if gitremote.RemoteHost(remoteURL) == "" ||
		gitremote.RemoteRepoPath(remoteURL) == "" {
		return fmt.Errorf(
			"%q remote must include a forge host and repository path", remote,
		)
	}
	if !originRemoteSchemeAllowed(remoteURL, allowInsecureHTTP) {
		// Never include the raw remote URL: it can embed credentials
		// (http://oauth2:token@host/...) and this error is persisted as
		// workspace error state and returned through the API.
		return fmt.Errorf(
			"%q remote scheme %q is not allowed (host %q)",
			remote,
			remoteURLScheme(remoteURL), gitremote.RemoteHost(remoteURL),
		)
	}
	if err := platform.ValidateRemoteIdentity(platform.RepoRef{
		Platform: platform.Kind(provider),
		Host:     platformHost,
		Owner:    owner,
		Name:     name,
	}, remoteURL); err != nil {
		return fmt.Errorf("%q remote does not match repository: %w", remote, err)
	}
	return nil
}

// remoteURLScheme returns only the scheme prefix of a remote URL. The rest
// of the URL stays out of error messages because it can embed credentials.
func remoteURLScheme(remoteURL string) string {
	scheme, _, ok := strings.Cut(remoteURL, "://")
	if !ok {
		return ""
	}
	return strings.ToLower(scheme)
}

func originRemoteSchemeAllowed(remoteURL string, allowInsecureHTTP bool) bool {
	if !strings.Contains(remoteURL, "://") {
		return true
	}
	parsed, err := url.Parse(remoteURL)
	if err != nil {
		return false
	}
	switch strings.ToLower(parsed.Scheme) {
	case "", "https", "ssh":
		return true
	case "http":
		return allowInsecureHTTP || hostIsLoopback(parsed.Host)
	default:
		return false
	}
}

func hostIsLoopback(hostport string) bool {
	host := hostport
	if parsedHost, _, err := net.SplitHostPort(hostport); err == nil {
		host = parsedHost
	}
	host = strings.Trim(strings.ToLower(host), "[]")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func remoteTrackingRef(remote, suffix string) string {
	if strings.TrimSpace(remote) == "" {
		return ""
	}
	return "refs/remotes/" + remote + "/" + suffix
}

func remoteTrackingGlob(remote string) string {
	return remoteTrackingRef(remote, "*")
}

func remoteBaseFetchRefspec(remote string) string {
	return "+refs/heads/*:" + remoteTrackingGlob(remote)
}

func remoteShorthandRef(remote, name string) string {
	if remote == "" {
		return name
	}
	return remote + "/" + name
}

func validateBaseFetchRefspec(ctx context.Context, dir, remote string) error {
	values, err := gitConfigValues(ctx, dir, "remote."+remote+".fetch")
	if err != nil {
		return fmt.Errorf("read %q fetch refspec: %w", remote, err)
	}
	for _, value := range values {
		if !fetchRefspecUpdatesRemote(value, remote) {
			return fmt.Errorf(
				"%q fetch refspec %q may update unsafe refs", remote, value,
			)
		}
	}
	remotes, err := gitRemoteNames(ctx, dir)
	if err != nil {
		return fmt.Errorf("list git remotes: %w", err)
	}
	for _, other := range remotes {
		if other == remote {
			continue
		}
		values, err := gitConfigValues(ctx, dir, "remote."+other+".fetch")
		if err != nil {
			return fmt.Errorf("read %q fetch refspec: %w", other, err)
		}
		for _, value := range values {
			destination, ok := fetchRefspecDestination(value)
			if ok && fetchRefspecOverlapsNamespace(
				destination, remoteTrackingRef(remote, ""),
			) {
				return fmt.Errorf(
					"remote %q fetch refspec %q writes into the %q tracking namespace",
					other, value, remote,
				)
			}
		}
	}
	return nil
}

func fetchRefspecUpdatesRemote(value, remote string) bool {
	source, destination, ok := fetchRefspecParts(value)
	return ok && strings.HasPrefix(source, "refs/heads/") &&
		remote != "" && strings.HasPrefix(destination, remoteTrackingRef(remote, ""))
}

func fetchRefspecDestination(value string) (string, bool) {
	_, destination, ok := fetchRefspecParts(value)
	return destination, ok
}

func fetchRefspecParts(value string) (string, string, bool) {
	refspec := strings.TrimSpace(value)
	if refspec == "" || strings.HasPrefix(refspec, "^") {
		return "", "", false
	}
	refspec = strings.TrimPrefix(refspec, "+")
	source, destination, ok := strings.Cut(refspec, ":")
	if !ok || destination == "" {
		return "", "", false
	}
	return source, destination, true
}

func fetchRefspecOverlapsNamespace(destination, namespace string) bool {
	if destination == "" || namespace == "" {
		return false
	}
	namespaceRoot := strings.TrimSuffix(namespace, "/")
	if prefix, _, wildcard := strings.Cut(destination, "*"); wildcard {
		prefix = strings.TrimSuffix(prefix, "/")
		return strings.HasPrefix(namespaceRoot, prefix) ||
			refPathPrefix(namespaceRoot, prefix)
	}
	return refPathPrefix(destination, namespaceRoot) ||
		refPathPrefix(namespaceRoot, destination)
}

func refPathPrefix(prefix, path string) bool {
	return prefix == path || strings.HasPrefix(path, prefix+"/")
}

func gitRemoteNames(ctx context.Context, dir string) ([]string, error) {
	out, err := worktreegit.UncappedOutput(ctx, dir, "remote")
	if err != nil {
		return nil, err
	}
	var names []string
	for line := range strings.SplitSeq(out, "\n") {
		if name := strings.TrimSpace(line); name != "" {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names, nil
}

func gitConfigValues(ctx context.Context, dir, key string) ([]string, error) {
	out, err := worktreegit.CombinedOutput(ctx, dir, "config", "--get-all", key)
	if err != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok && exitErr.ExitCode() == 1 {
			return nil, nil
		}
		return nil, err
	}
	var values []string
	for line := range strings.SplitSeq(out, "\n") {
		value := strings.TrimSpace(line)
		if value != "" {
			values = append(values, value)
		}
	}
	return values, nil
}

func restoreGitConfigValues(
	ctx context.Context, dir, key string, before []string,
) error {
	current, err := gitConfigValues(ctx, dir, key)
	if err != nil || slices.Equal(current, before) {
		return err
	}
	if len(current) > 0 {
		if err := runGitWithoutHooks(ctx, dir, "config", "--unset-all", key); err != nil {
			return err
		}
	}
	for _, value := range before {
		if err := runGitWithoutHooks(ctx, dir, "config", "--add", key, value); err != nil {
			return err
		}
	}
	return nil
}

func localGitConfigKeys(ctx context.Context, dir string) ([]string, error) {
	keys, err := localGitConfigKeysForScope(ctx, dir, "--local")
	if err != nil {
		return nil, err
	}
	worktreeKeys, err := localGitConfigKeysForScope(ctx, dir, "--worktree")
	if err != nil {
		return nil, err
	}
	keys = append(keys, worktreeKeys...)
	return keys, nil
}

func localGitConfigKeysForScope(
	ctx context.Context, dir, scope string,
) ([]string, error) {
	out, err := worktreegit.CombinedOutput(
		ctx, dir, "config", scope, "--name-only", "--list",
	)
	if err != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok && exitErr.ExitCode() == 1 {
			return nil, nil
		}
		if scope == "--worktree" &&
			(strings.Contains(out, "extensions.worktreeConfig") ||
				strings.Contains(out, "extension worktreeConfig") ||
				strings.Contains(out, "config.worktree")) {
			return nil, nil
		}
		return nil, err
	}
	var keys []string
	for line := range strings.SplitSeq(out, "\n") {
		key := strings.TrimSpace(line)
		if key != "" {
			keys = append(keys, key)
		}
	}
	return keys, nil
}

// addWorktree creates the workspace's worktree and branch under the
// shared repository scope, retaining provider fetch policy in Forge.
type workspaceGitFetchOptions struct {
	launchSpec *WorkspaceLaunchSpec
}

type workspaceGitDir struct {
	path      string
	remote    string
	localBase bool
}

func (m *Manager) addWorktree(
	ctx context.Context,
	gitDir workspaceGitDir,
	ws *Workspace,
	fetchOptions workspaceGitFetchOptions,
) (string, bool, error) {
	var branch string
	var restored bool
	err := m.withRepoLockForGitDir(ctx, gitDir.path, func(scope *worktree.Scope) error {
		if gitDir.localBase {
			if err := m.fetchWorkspaceBase(
				ctx, gitDir.path, ws.Platform, ws.PlatformHost,
				ws.RepoOwner, ws.RepoName,
				gitDir.remote, workspaceUsesOriginHead(ws), false,
			); err != nil {
				return err
			}
		}
		if err := m.syncWorkspaceBaseBranch(ctx, scope, gitDir.path, gitDir.remote, ws, !gitDir.localBase); err != nil {
			return err
		}
		if err := m.ensureWorkspacePathAvailable(ctx, ws); err != nil {
			return err
		}
		// The destination is absent, but Git may still reserve its branch for
		// this path after a checkout was lost. Remove only that registration.
		registration, err := scope.InspectRegistration(ctx, ws.WorktreePath)
		if err != nil {
			return err
		}
		if registration.GitDir != "" && ws.WorkspaceBranch != workspaceBranchUnknown {
			// Keep Git's HEAD, index and reflog in place until reconstruction
			// succeeds; a failed attempt must not lose the next retry's anchor.
			if _, err := scope.Recover(ctx, worktree.RecoveryRequest{Path: ws.WorktreePath, Branch: ws.WorkspaceBranch, Mode: worktree.ReconstructRegistered, Identity: workspaceIdentity(ws)}); err != nil {
				return err
			}
			restored = true
			branch = ws.WorkspaceBranch
			return nil
		}
		if _, err := scope.PruneRegistration(ctx, ws.WorktreePath); err != nil {
			return err
		}
		var addErr error
		branch, addErr = m.addWorktreeLocked(
			ctx, scope, gitDir, ws, fetchOptions,
		)
		if addErr != nil {
			return addErr
		}
		return nil
	})
	return branch, restored, err
}

// addWorktreeLocked runs the worktree-add decision tree. Callers must
// hold the per-repo lock for cloneDir before invoking this function.
func (m *Manager) addWorktreeLocked(
	ctx context.Context, scope *worktree.Scope,
	gitDir workspaceGitDir,
	ws *Workspace,
	fetchOptions workspaceGitFetchOptions,
) (string, error) {
	if branch := ws.WorkspaceBranch; branch != "" && branch != workspaceBranchUnknown {
		exists, err := localBranchExists(ctx, gitDir.path, branch)
		if err != nil {
			return "", err
		}
		if exists && ws.ItemType != db.WorkspaceItemTypeAdHoc && (ws.ProjectID == "" || ws.ItemType != db.WorkspaceItemTypeKataTask) {
			if _, err := createWorkspaceCheckout(ctx, scope, ws, managed.CreateWorktreeOptions{Branch: branch, Mode: managed.CheckoutExistingBranch}, nil); err != nil {
				return "", err
			}
			return branch, nil
		}
	}
	if spec := fetchOptions.launchSpec; spec != nil && spec.SourceRevision != "" {
		if _, exists, err := worktreegit.RefSHA(ctx, gitDir.path, spec.SourceRevision+"^{commit}"); err != nil {
			return "", err
		} else if !exists {
			run := m.branchSyncGit(ws.Platform, ws.PlatformHost, ws.RepoOwner, ws.RepoName, false)
			if _, err := run(ctx, gitDir.path, gitDir.remote, "-c", "core.hooksPath=", "fetch", "--no-tags", gitDir.remote, spec.SourceRevision); err != nil {
				return "", fmt.Errorf("fetch source revision: %w", err)
			}
		}
		if _, err := createWorkspaceCheckout(ctx, scope, ws, managed.CreateWorktreeOptions{Branch: ws.GitHeadRef, BaseRef: spec.SourceRevision + "^{commit}", Mode: managed.CheckoutNewBranch}, nil); err != nil {
			return "", err
		}
		return ws.GitHeadRef, nil
	}
	if workspaceUsesOriginHead(ws) {
		return m.addIssueWorktree(ctx, scope, gitDir, ws)
	}
	mergeRequestHeadRefFetched := false
	if ws.MRHeadRepo != nil {
		if err := m.fetchWorkspaceMergeRequestHeadRef(
			ctx, gitDir.path, gitDir.remote, ws, fetchOptions.launchSpec, !gitDir.localBase,
		); err != nil {
			return "", fmt.Errorf("fetch merge request head ref: %w", err)
		}
		mergeRequestHeadRefFetched = true
	}
	branch, err := m.addPreferredWorktree(ctx, scope, gitDir, ws)
	if err == nil {
		return branch, nil
	}
	if errors.Is(err, errWorkspaceOwnershipMarker) {
		return "", err
	}
	fallbackBranch := syntheticPRWorktreeBranch(ws.ItemNumber)
	// Providers may not retain a synthetic MR head ref. Try to populate the
	// specific ref needed for this workspace, but do not trust a local stale
	// copy when the exact refresh fails.
	var fetchHeadErr error
	useMergeRequestHeadRef := mergeRequestHeadRefFetched
	if !useMergeRequestHeadRef {
		fetchHeadErr = m.fetchWorkspaceMergeRequestHeadRef(
			ctx, gitDir.path, gitDir.remote, ws, fetchOptions.launchSpec, !gitDir.localBase,
		)
		useMergeRequestHeadRef = fetchHeadErr == nil
	}
	if !useMergeRequestHeadRef && ws.MRHeadRepo != nil {
		return "", fmt.Errorf(
			"preferred branch %q failed: %w; fallback branch %q failed: fetch merge request head ref: %w",
			ws.GitHeadRef, err, fallbackBranch, fetchHeadErr,
		)
	}
	startRef, startRefErr := workspaceFallbackStartRef(
		ctx, gitDir.path, gitDir.remote, ws, useMergeRequestHeadRef,
	)
	if startRefErr != nil {
		return "", fmt.Errorf(
			"preferred branch %q failed: %w; fallback branch %q failed: %w",
			ws.GitHeadRef, err, fallbackBranch, startRefErr,
		)
	}
	branch, fallbackErr := m.addFallbackWorktree(
		ctx, scope, gitDir, ws, fallbackBranch, startRef,
	)
	if fallbackErr == nil {
		return branch, nil
	}
	return "", fmt.Errorf(
		"preferred branch %q failed: %w; fallback branch %q failed: %w",
		ws.GitHeadRef, err, fallbackBranch, fallbackErr,
	)
}

// addFallbackWorktree keeps Forge's branch names while kwt owns collision
// selection, checkout creation, identity, and rollback. As before kwt, any
// failure other than an ownership-marker error moves on to the numbered name
// and then to a detached checkout, so one bad ref cannot end setup.
func (m *Manager) addFallbackWorktree(
	ctx context.Context, scope *worktree.Scope, gitDir workspaceGitDir,
	ws *Workspace, fallbackBranch, startRef string,
) (string, error) {
	var failures []error
	for _, candidate := range []worktree.CheckoutCandidate{
		{Branch: fallbackBranch, Mode: managed.CheckoutNewBranch},
		{Branch: fallbackBranch, Mode: managed.CheckoutNewBranch, Numbered: true},
		{Mode: managed.CheckoutDetached},
	} {
		branch, err := m.addFallbackCandidate(ctx, scope, gitDir, ws, startRef, candidate)
		if err == nil {
			if candidate.Mode == managed.CheckoutDetached {
				slog.Warn("workspace worktree checked out detached",
					"workspace_id", ws.ID, "path", ws.WorktreePath,
					"branch", fallbackBranch, "err", errors.Join(failures...))
			}
			return branch, nil
		}
		failures = append(failures, err)
		_, retained := errors.AsType[*fallbackRetainedError](err)
		if errors.Is(err, errWorkspaceOwnershipMarker) || retained || ctx.Err() != nil {
			break
		}
	}
	return "", errors.Join(failures...)
}

// fallbackRetainedError reports a failed attempt whose rollback left files at
// the workspace path, so no further candidate can be created there.
type fallbackRetainedError struct{ err error }

func (e *fallbackRetainedError) Error() string { return e.err.Error() }
func (e *fallbackRetainedError) Unwrap() error { return e.err }

func (m *Manager) addFallbackCandidate(
	ctx context.Context, scope *worktree.Scope, gitDir workspaceGitDir,
	ws *Workspace, startRef string, candidate worktree.CheckoutCandidate,
) (string, error) {
	// Each attempt names its branch outright, as kwt claims warm spares only
	// for a single explicit checkout.
	opts := managed.CreateWorktreeOptions{Branch: candidate.Branch, Mode: candidate.Mode, BaseRef: startRef}
	if candidate.Numbered {
		selected, err := scope.SelectBranchName(ctx, worktree.BranchNameRequest{Branch: candidate.Branch, Suffixes: numberedBranchSuffixes()})
		if err != nil {
			return "", err
		}
		opts.Branch = selected.Branch
	}
	result, err := createWorkspaceCheckout(ctx, scope, ws, opts, nil)
	if err != nil {
		if _, statErr := os.Lstat(ws.WorktreePath); statErr == nil {
			return "", &fallbackRetainedError{err: err}
		}
		return "", err
	}
	if result.Branch == "" || ws.MRHeadRepo != nil {
		return result.OwnedBranch, nil
	}
	// A failed probe is not an absent ref; never skip tracking on an error.
	_, tracked, err := worktreegit.RefSHA(ctx, gitDir.path, remoteTrackingRef(gitDir.remote, ws.GitHeadRef))
	if err == nil && tracked {
		err = scope.SetUpstream(ctx, managed.WorktreeUpstreamOptions{Path: ws.WorktreePath, Policy: managed.UpstreamPolicy{
			Action: managed.UpstreamTrack, Condition: managed.TrackingIfHeadMatches, Scope: managed.UpstreamRepository,
			Remote: gitDir.remote, Ref: "refs/heads/" + ws.GitHeadRef,
		}})
	} else if err != nil {
		err = fmt.Errorf("inspect fallback tracking ref: %w", err)
	}
	if err == nil {
		return result.OwnedBranch, nil
	}
	err = rollbackWorkspaceCheckout(ctx, scope, result, fmt.Errorf("configure branch upstream: %w", err))
	if _, statErr := os.Lstat(ws.WorktreePath); statErr == nil {
		return "", &fallbackRetainedError{err: err}
	}
	return "", err
}

func workspaceIdentity(ws *Workspace) worktree.IdentityPolicy {
	return worktree.IdentityPolicy{FileName: workspaceOwnershipMarkerFile, Value: ws.ID}
}

func createWorkspaceCheckout(ctx context.Context, scope *worktree.Scope, ws *Workspace, opts managed.CreateWorktreeOptions, candidates []worktree.CheckoutCandidate) (_ worktree.CreateResult, err error) {
	ctx, span := workspaceTracer.Start(ctx, "workspace.checkout")
	defer func() { tracing.EndSpan(span, err) }()
	if ws.ID == "" {
		return worktree.CreateResult{}, fmt.Errorf("%w: workspace ID is required", errWorkspaceOwnershipMarker)
	}
	opts.Path = ws.WorktreePath
	// Forge chooses tracking separately after provider and branch identity checks.
	opts.Upstream.Action = managed.UpstreamLeave
	common, err := scope.RunGit(ctx, "", "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return worktree.CreateResult{}, err
	}
	commonDir, err := canonicalFilesystemPath(strings.TrimSpace(string(common)))
	if err != nil {
		return worktree.CreateResult{}, err
	}
	req := worktree.CreateRequest{Git: opts, Candidates: candidates, Identity: workspaceIdentity(ws)}
	result, claimed, err := scope.ClaimWarm(ctx, worktree.WarmClaimRequest{Warm: workspaceWarmRequest(commonDir, ws.WorktreePath, opts.BaseRef), Create: req})
	span.SetAttributes(attribute.Bool("workspace.warm_claimed", claimed))
	if !claimed && err == nil {
		result, err = scope.Create(ctx, req)
	}
	if errors.Is(err, worktree.ErrIdentityUnavailable) {
		return result, errors.Join(errWorkspaceOwnershipMarker, err)
	}
	if err != nil {
		return result, rollbackWorkspaceCheckout(ctx, scope, result, err)
	}
	return result, nil
}

func rollbackWorkspaceCheckout(ctx context.Context, scope *worktree.Scope, result worktree.CreateResult, cause error) error {
	if result.Path == "" && result.OwnedBranch == "" {
		return cause
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_, cleanupErr := scope.Rollback(cleanupCtx, result, managed.RollbackFreshOwned)
	return errors.Join(cause, cleanupErr)
}

func (m *Manager) addIssueWorktree(
	ctx context.Context, scope *worktree.Scope, gitDir workspaceGitDir, ws *Workspace,
) (string, error) {
	workspaceBranch := ws.WorkspaceBranch
	if workspaceBranch == workspaceBranchUnknown {
		workspaceBranch = ws.GitHeadRef
	}
	if workspaceBranch == "" {
		upstream := worktreegit.Upstream{Remote: gitDir.remote, Branch: ws.GitHeadRef}
		track, err := branchUpstreamExists(ctx, gitDir.path, upstream)
		if err != nil {
			return "", err
		}
		if track {
			if err := scope.SyncBase(ctx, worktree.BaseSyncRequest{Branch: ws.GitHeadRef, SourceRef: upstream.TrackingRef()}); err != nil {
				return "", err
			}
		}
		result, err := createWorkspaceCheckout(ctx, scope, ws, managed.CreateWorktreeOptions{Branch: ws.GitHeadRef, Mode: managed.CheckoutExistingBranch}, nil)
		if err != nil {
			return "", err
		}
		if track {
			if err := scope.SetUpstream(ctx, managed.WorktreeUpstreamOptions{Path: ws.WorktreePath, Policy: managed.UpstreamPolicy{Action: managed.UpstreamTrack, Scope: managed.UpstreamRepository, Remote: gitDir.remote, Ref: "refs/heads/" + ws.GitHeadRef}}); err != nil {
				return "", rollbackWorkspaceCheckout(ctx, scope, result, fmt.Errorf("configure branch upstream: %w", err))
			}
		}
		return "", nil
	}
	exists, err := localBranchExists(ctx, gitDir.path, workspaceBranch)
	if err != nil {
		return "", err
	}
	if exists && ws.WorkspaceBranch != workspaceBranchUnknown && ws.ItemType != db.WorkspaceItemTypeAdHoc && (ws.ProjectID == "" || ws.ItemType != db.WorkspaceItemTypeKataTask) {
		if _, err := createWorkspaceCheckout(ctx, scope, ws, managed.CreateWorktreeOptions{Branch: workspaceBranch, Mode: managed.CheckoutExistingBranch}, nil); err != nil {
			return "", err
		}
		return workspaceBranch, nil
	}
	if ws.WorkspaceBranch == workspaceBranchUnknown && exists {
		return "", fmt.Errorf("branch %q already exists and may hold commits from an earlier workspace; rename or delete that branch, then retry setup", workspaceBranch)
	}
	pushed, err := branchUpstreamExists(ctx, gitDir.path, worktreegit.Upstream{Remote: gitDir.remote, Branch: ws.GitHeadRef})
	if err != nil {
		return "", err
	}
	if pushed {
		return "", fmt.Errorf("cannot create workspace: branch %q already exists on %s", ws.GitHeadRef, gitDir.remote)
	}
	startRef := workspaceStartRef(ws, gitDir.remote)
	if _, err := createWorkspaceCheckout(ctx, scope, ws, managed.CreateWorktreeOptions{Branch: workspaceBranch, BaseRef: startRef, Mode: managed.CheckoutNewBranch}, nil); err != nil {
		return "", err
	}
	return workspaceBranch, nil
}

func (m *Manager) addPreferredWorktree(
	ctx context.Context, scope *worktree.Scope, gitDir workspaceGitDir, ws *Workspace,
) (string, error) {
	if err := validateLocalBranchName(
		ctx, gitDir.path, ws.GitHeadRef,
	); err != nil {
		return "", err
	}

	if ws.MRHeadRepo != nil {
		_, err := createWorkspaceCheckout(ctx, scope, ws, managed.CreateWorktreeOptions{Branch: ws.GitHeadRef, BaseRef: workspaceStartRef(ws, gitDir.remote), Mode: managed.CheckoutNewBranch}, nil)
		if err != nil {
			return "", err
		}
		return ws.GitHeadRef, nil
	}

	startRef := workspaceStartRef(ws, gitDir.remote)
	startSHA, ok, err := worktreegit.RefSHA(ctx, gitDir.path, startRef)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("start ref %q not found", startRef)
	}

	branchRef := "refs/heads/" + ws.GitHeadRef
	branchSHA, exists, err := worktreegit.RefSHA(ctx, gitDir.path, branchRef)
	if err != nil {
		return "", err
	}
	if !exists {
		result, err := createWorkspaceCheckout(ctx, scope, ws, managed.CreateWorktreeOptions{Branch: ws.GitHeadRef, BaseRef: startRef, Mode: managed.CheckoutNewBranch}, nil)
		if err != nil {
			return "", err
		}
		if err := scope.SetUpstream(ctx, managed.WorktreeUpstreamOptions{Path: ws.WorktreePath, Policy: managed.UpstreamPolicy{Action: managed.UpstreamTrack, Scope: managed.UpstreamRepository, Remote: gitDir.remote, Ref: "refs/heads/" + ws.GitHeadRef}}); err != nil {
			return "", rollbackWorkspaceCheckout(ctx, scope, result, fmt.Errorf("configure branch upstream: %w", err))
		}
		return ws.GitHeadRef, nil
	}
	if branchSHA != startSHA {
		return "", fmt.Errorf(
			"preferred branch %q points at %s, not %s",
			ws.GitHeadRef, branchSHA, startSHA,
		)
	}
	if gitDir.localBase {
		checkedOut, err := localBranchCheckedOut(ctx, gitDir.path, ws.GitHeadRef)
		if err != nil {
			return "", fmt.Errorf("inspect checked out branch: %w", err)
		}
		if checkedOut {
			return "", fmt.Errorf(
				"preferred branch %q is already checked out",
				ws.GitHeadRef,
			)
		}
	}

	result, err := createWorkspaceCheckout(ctx, scope, ws, managed.CreateWorktreeOptions{Branch: ws.GitHeadRef, Mode: managed.CheckoutExistingBranch}, nil)
	if err != nil {
		return "", err
	}

	if !gitDir.localBase {
		if err := scope.SetUpstream(ctx, managed.WorktreeUpstreamOptions{Path: ws.WorktreePath, Policy: managed.UpstreamPolicy{Action: managed.UpstreamTrack, Scope: managed.UpstreamRepository, Remote: originRemoteName, Ref: "refs/heads/" + ws.GitHeadRef}}); err != nil {
			return "", rollbackWorkspaceCheckout(ctx, scope, result, fmt.Errorf("configure branch upstream: %w", err))
		}
	}

	// The branch already existed before this workspace was materialized. Return
	// an empty managed branch so rollback, retry, and delete cleanup remove only
	// the worktree and never delete the user's pre-existing local branch.
	return "", nil
}

func workspaceStartRef(ws *Workspace, remote string) string {
	if workspaceUsesOriginHead(ws) {
		return remoteShorthandRef(remote, "HEAD")
	}
	if ws.MRHeadRepo != nil {
		return workspaceMergeRequestHeadRef(ws)
	}
	return remoteShorthandRef(remote, ws.GitHeadRef)
}

func workspaceFallbackStartRef(
	ctx context.Context, cloneDir, remote string, ws *Workspace, useMergeRequestHeadRef bool,
) (string, error) {
	if useMergeRequestHeadRef && ws.ItemType == db.WorkspaceItemTypePullRequest {
		ref := workspaceMergeRequestHeadRef(ws)
		_, exists, err := worktreegit.RefSHA(ctx, cloneDir, ref)
		if err != nil {
			return "", fmt.Errorf("inspect merge request head ref %q: %w", ref, err)
		}
		if exists {
			return ref, nil
		}
	}
	return workspaceStartRef(ws, remote), nil
}

func workspaceMergeRequestHeadRef(ws *Workspace) string {
	return platform.MergeRequestHeadRef(platform.Kind(ws.Platform), ws.ItemNumber)
}

// RecordedBranch returns a stored workspace branch, or "" when it holds one of
// the placeholders used before the branch is known.
func RecordedBranch(branch string) string {
	if branch == workspaceBranchUnknown || branch == workspaceBranchRecoveryPending {
		return ""
	}
	return branch
}

func syntheticPRWorktreeBranch(mrNumber int) string {
	return fmt.Sprintf("kenn-forge/pr-%d", mrNumber)
}

// IsSyntheticPRWorktreeBranch reports whether branch is the synthetic PR branch
// for this merge request or one of the numbered variants addFallbackWorktree
// creates when that name is taken. Both are kenn-forge-created names for the same
// workspace head, so reuse and upstream repair must recognize either.
func IsSyntheticPRWorktreeBranch(mrNumber int, branch string) bool {
	base := syntheticPRWorktreeBranch(mrNumber)
	if branch == base {
		return true
	}
	suffix, ok := strings.CutPrefix(branch, base+"-")
	if !ok {
		return false
	}
	_, err := strconv.Atoi(suffix)
	return err == nil
}

func validateLocalBranchName(
	ctx context.Context, dir, branch string,
) error {
	cmd := procutil.CommandContext(
		ctx, "git", "check-ref-format", "--branch", branch,
	)
	if dir == "" {
		// `git check-ref-format --branch` consults cwd when it appears to be
		// inside a worktree. Run repo-independent validation somewhere neutral
		// so a broken launch cwd cannot make a valid branch look invalid.
		dir = os.TempDir()
	}
	cmd.Dir = dir
	out, err := procutil.CombinedOutput(
		ctx, cmd, "git subprocess capacity",
	)
	if err == nil {
		return nil
	}

	msg := strings.TrimSpace(string(out))
	if msg == "" {
		msg = err.Error()
	}
	return fmt.Errorf("%w %q: %s", ErrInvalidBranchName, branch, msg)
}

// Delete tears down a workspace: kills tmux, removes the git
// worktree and branch, and deletes the DB record.
// If force is false and the worktree has uncommitted changes,
// it returns the dirty file list without deleting. It checks
// before stopping anything and again right before removing the
// worktree, so files saved or commits made during shutdown are
// kept too.
//
// beforeDestructive is invoked after the dirty preflight passes
// (or is skipped because force=true) and before any destructive
// cleanup. It exists so callers can stop background processes
// that might still write to the worktree — e.g. agent shells
// launched into the workspace — without that cleanup running on
// a 409 dirty rejection. Returning an error stops deletion before
// cleanup starts. Pass nil if you have nothing to do between the
// preflight and the destructive part.
func (m *Manager) Delete(
	ctx context.Context, id string, force bool,
	beforeDestructive func(context.Context) error,
) (dirty []string, err error) {
	return m.DeleteWithOptions(ctx, id, DeleteOptions{Force: force}, beforeDestructive)
}

// DeleteOptions selects what a delete may discard.
type DeleteOptions struct {
	Force bool
	// DiscardCommits allows an unforced delete to drop commits that exist only
	// in this workspace. Uncommitted files and changes made while sessions stop
	// still refuse the delete.
	DiscardCommits bool
	// KeepCommits is for deletions nobody confirmed against the workspace's
	// commits. The delete keeps a branch it would otherwise remove when that
	// would leave commits unreachable. It fails, keeping the workspace, when a
	// detached HEAD holds them, a rebase or merge is in progress, or a
	// worktree-owned submodule has unpushed commits, stashed changes, a rebase
	// or merge in progress, or a linked worktree of its own.
	KeepCommits bool
}

// DeleteWithOptions is Delete with a choice of what it may discard.
func (m *Manager) DeleteWithOptions(
	ctx context.Context, id string, opts DeleteOptions,
	beforeDestructive func(context.Context) error,
) (dirty []string, err error) {
	force := opts.Force
	ws, err := m.db.GetWorkspace(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("get workspace: %w", err)
	}
	if ws == nil {
		return nil, ErrWorkspaceNotFound
	}

	checkLocalCommits := !force && !opts.KeepCommits && !opts.DiscardCommits &&
		!ws.ExternalWorktree && !workspaceRequiresExistingDirectory(ws)
	var before map[string]string
	if !force {
		var refsErr error
		before, refsErr = m.removedRefs(ctx, ws, "")
		if files, _ := m.unforcedDeleteBlockers(ctx, ws); len(files) > 0 {
			return files, nil
		}
		if refsErr != nil && !m.rexCheckoutRolledBack(ctx, ws) {
			// Surface ref-inspection failures (such as a damaged submodule
			// gitdir) as a dirty blocker so the UI can offer force-delete.
			return []string{fmt.Sprintf("(ref check failed: %v)", refsErr)}, nil
		}
	}
	if checkLocalCommits {
		repository, ok, err := m.workspaceRemovalRepository(ctx, ws)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return []string{fmt.Sprintf("(commit check failed: %v)", err)}, nil
		}
		if ok {
			count, err := m.workspaceLocalOnlyCommitCount(ctx, repository, ws)
			if err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				return []string{fmt.Sprintf("(commit check failed: %v)", err)}, nil
			}
			if count > 0 {
				return nil, &LocalOnlyCommitsError{Count: count}
			}
		}
	}
	if !force && opts.KeepCommits && !ws.ExternalWorktree && !workspaceRequiresExistingDirectory(ws) {
		repository, ok, err := m.workspaceRemovalRepository(ctx, ws)
		if err != nil {
			return nil, fmt.Errorf("find workspace repository: %w", err)
		}
		if ok {
			if _, err := m.keepBranchOnDelete(ctx, repository, ws); err != nil {
				return nil, err
			}
		}
	}

	if beforeDestructive != nil {
		if err := beforeDestructive(ctx); err != nil {
			return nil, err
		}
	}

	if ws.TerminalBackend == TerminalBackendRex {
		unlock := m.lockRexShell(ws.ID)
		defer unlock()
		if err := m.closeRexShell(ctx, ws, force); err != nil {
			return nil, err
		}
	}
	if err := m.cleanupWorkspaceArtifactsForDelete(ctx, ws, before, !force && opts.KeepCommits, checkLocalCommits); err != nil {
		if late, ok := errors.AsType[*dirtyWorktreeError](err); ok {
			return late.files, nil
		}
		return nil, err
	}

	if err := m.db.DeleteWorkspace(ctx, id); err != nil {
		return nil, fmt.Errorf("delete workspace record: %w", err)
	}
	m.removeWorkspaceSummaryFromCache(id)
	m.rexLocks.Delete(id)
	return nil, nil
}

// dirtyWorktreeError reports work found right before removal.
type dirtyWorktreeError struct{ files []string }

func (e *dirtyWorktreeError) Error() string {
	return "worktree has uncommitted changes: " + strings.Join(e.files, ", ")
}

// removedRefs returns the commits named by what deleting ws removes: the
// checkout's HEAD, its branches, and the HEAD, local branches, and refs/stash
// of any worktree-owned submodules. A missing ref maps to "". The map is never
// nil.
func (m *Manager) removedRefs(ctx context.Context, ws *Workspace, repository string) (map[string]string, error) {
	refs := map[string]string{}
	if ws.ExternalWorktree || workspaceRequiresExistingDirectory(ws) {
		return refs, nil
	}
	// A detached worktree inside the checkout goes away with its HEAD.
	nested, err := nestedWorktrees(ctx, ws.WorktreePath, ws.WorktreePath)
	if err != nil {
		return refs, err
	}
	for _, wt := range nested {
		if wt.Detached {
			refs["HEAD of "+wt.name] = wt.Head
		}
	}
	names := []string{"HEAD"}
	for _, branch := range workspaceRemovalBranches(ws, ws.WorkspaceBranch) {
		names = append(names, "refs/heads/"+branch.Name)
	}
	for _, name := range names {
		sha, _, err := worktreegit.RefSHA(ctx, ws.WorktreePath, name)
		if err != nil {
			return refs, fmt.Errorf("read workspace %s: %w", name, err)
		}
		refs[name] = sha
	}
	if repository == "" {
		var ok bool
		var err error
		repository, ok, err = m.workspaceRemovalRepository(ctx, ws)
		if err != nil {
			return refs, fmt.Errorf("find repository of workspace %s: %w", ws.ID, err)
		}
		if !ok {
			return refs, nil
		}
	}
	if err := m.collectSubmoduleRefs(ctx, repository, ws, refs); err != nil {
		return refs, err
	}
	return refs, nil
}

func (m *Manager) collectSubmoduleRefs(
	ctx context.Context, repository string, ws *Workspace, refs map[string]string,
) error {
	subs, err := m.workspaceSubmodules(ctx, repository, ws)
	if err != nil {
		return err
	}
	for _, sub := range subs {
		headSHA, _, err := bareGitRefSHA(ctx, sub.gitDir, "HEAD")
		if err != nil {
			return fmt.Errorf("read submodule %s HEAD: %w", sub.label, err)
		}
		refs["submodule "+sub.label+":HEAD"] = headSHA
		stashSHA, _, err := bareGitRefSHA(ctx, sub.gitDir, "refs/stash")
		if err != nil {
			return fmt.Errorf("read submodule %s stash: %w", sub.label, err)
		}
		if stashSHA != "" {
			refs["submodule "+sub.label+":refs/stash"] = stashSHA
		}
		branches, err := bareGitBranches(ctx, sub.gitDir)
		if err != nil {
			return fmt.Errorf("read submodule %s branches: %w", sub.label, err)
		}
		for refName, sha := range branches {
			refs["submodule "+sub.label+":"+refName] = sha
		}
	}
	return nil
}

// vanishedCheckoutMovedRef checks the registration that remains when a
// checkout directory disappeared while sessions were stopping. Pruning that
// registration deletes its detached HEAD and per-worktree submodule gitdirs,
// so any late detached commit or late submodule commit/stash must still refuse.
func (m *Manager) vanishedCheckoutMovedRef(
	ctx context.Context, repository string, ws *Workspace, before map[string]string,
) (string, error) {
	path, err := canonicalWorktreeListPath(ws.WorktreePath)
	if err != nil {
		return "", err
	}
	list, err := worktreegit.Output(ctx, repository, "worktree", "list", "--porcelain")
	if err != nil {
		return "", fmt.Errorf("list worktrees: %w", err)
	}
	for _, entry := range gitworktree.ParsePorcelain(string(list)) {
		entryPath, err := canonicalWorktreeListPath(entry.Path)
		if err != nil {
			return "", err
		}
		if entryPath != path {
			continue
		}
		if entry.Detached && entry.Head != "" && entry.Head != before["HEAD"] {
			return fmt.Sprintf("(HEAD moved to %.7s while sessions were stopping; deleting may lose new commits)", entry.Head), nil
		}
		break
	}
	afterSubs := map[string]string{}
	if err := m.collectSubmoduleRefs(ctx, repository, ws, afterSubs); err != nil {
		return "", err
	}
	for _, ref := range slices.Sorted(maps.Keys(afterSubs)) {
		if afterSubs[ref] != "" && afterSubs[ref] != before[ref] {
			return fmt.Sprintf("(%s moved to %.7s while sessions were stopping; deleting may lose new commits)", ref, afterSubs[ref]), nil
		}
	}
	return "", nil
}

// unforcedDeleteBlockers lists what makes a delete without force keep the
// workspace, and returns the exact nested worktree paths inspected.
// Empty blockers mean the delete goes ahead.
func (m *Manager) unforcedDeleteBlockers(ctx context.Context, ws *Workspace) ([]string, []string) {
	files, failures, nestedPaths := m.uncommittedWork(ctx, ws)
	return append(files, failures...), nestedPaths
}

// uncommittedWork lists the uncommitted files in the workspace's checkout and
// in worktrees inside it, the checks for them that failed, and the exact nested
// worktree paths inspected.
func (m *Manager) uncommittedWork(ctx context.Context, ws *Workspace) (files, failures, nestedPaths []string) {
	// Deleting a workspace on an external worktree leaves its files in place.
	if ws.ExternalWorktree {
		return nil, nil, nil
	}
	files, err := dirtyFiles(ctx, ws.WorktreePath, true)
	if err != nil {
		if m.rexCheckoutRolledBack(ctx, ws) {
			return nil, nil, nil
		}
		// Worktree may be missing/corrupt — surface as a
		// dirty-state response so the UI can offer force-delete.
		return nil, []string{fmt.Sprintf("(dirty check failed: %v)", err)}, nil
	}
	nested, failures, nestedPaths := nestedWorktreeBlockers(ctx, ws.WorktreePath)
	return append(files, nested...), failures, nestedPaths
}

// RequestRetry prepares an errored workspace for another setup
// attempt. If setup is already running, it queues one follow-up retry
// and returns startNow=false. If the workspace is not errored or
// creating, the request is discarded and startNow=false.
func (m *Manager) RequestRetry(
	ctx context.Context, id string,
) (*Workspace, bool, error) {
	ws, err := m.db.GetWorkspace(ctx, id)
	if err != nil {
		return nil, false, fmt.Errorf("get workspace: %w", err)
	}
	if ws == nil {
		return nil, false, ErrWorkspaceNotFound
	}
	started, err := m.db.StartWorkspaceRetry(ctx, ws.ID)
	if err != nil {
		return nil, false, err
	}
	if !started {
		return m.queueRetryOrStartErrored(ctx, id)
	}

	m.markRetryStarted(ctx, ws)
	return ws, true, nil
}

// StartQueuedRetryIfErrored consumes one queued retry for id. It
// starts the retry only if the workspace is still in error status at
// the time the queue is consumed; otherwise the queued retry is
// discarded.
func (m *Manager) StartQueuedRetryIfErrored(
	ctx context.Context, id string,
) (*Workspace, bool, error) {
	if !m.consumeQueuedRetry(id) {
		return nil, false, nil
	}

	ws, err := m.db.GetWorkspace(ctx, id)
	if err != nil {
		return nil, false, fmt.Errorf("get workspace: %w", err)
	}
	if ws == nil || ws.Status != "error" {
		return ws, false, nil
	}

	started, err := m.db.StartWorkspaceRetry(ctx, id)
	if err != nil {
		return nil, false, err
	}
	if !started {
		return ws, false, nil
	}

	m.markRetryStarted(ctx, ws)
	return ws, true, nil
}

func (m *Manager) queueRetryOrStartErrored(
	ctx context.Context, id string,
) (*Workspace, bool, error) {
	// Serialize the status re-check with queue consumption. If setup
	// already failed and the worker drained an empty queue, the retry
	// request must start the next setup attempt itself.
	m.retryMu.Lock()
	current, getErr := m.db.GetWorkspace(ctx, id)
	if getErr != nil {
		m.retryMu.Unlock()
		return nil, false, fmt.Errorf(
			"get workspace after retry conflict: %w", getErr,
		)
	}
	if current == nil {
		m.retryMu.Unlock()
		return nil, false, ErrWorkspaceNotFound
	}
	switch current.Status {
	case "creating":
		m.retryQueued[id] = true
		m.retryMu.Unlock()
		return current, false, nil
	case "error":
		delete(m.retryQueued, id)
		m.retryMu.Unlock()
		return m.startWorkspaceRetry(ctx, current)
	default:
		m.retryMu.Unlock()
		return nil, false, fmt.Errorf(
			"%w: workspace is not in error status",
			ErrWorkspaceInvalidState,
		)
	}
}

func (m *Manager) startWorkspaceRetry(
	ctx context.Context, ws *Workspace,
) (*Workspace, bool, error) {
	started, err := m.db.StartWorkspaceRetry(ctx, ws.ID)
	if err != nil {
		return nil, false, err
	}
	if !started {
		return m.queueRetryOrStartErrored(ctx, ws.ID)
	}

	m.markRetryStarted(ctx, ws)
	return ws, true, nil
}

func (m *Manager) consumeQueuedRetry(id string) bool {
	m.retryMu.Lock()
	defer m.retryMu.Unlock()
	if !m.retryQueued[id] {
		return false
	}
	delete(m.retryQueued, id)
	return true
}

func (m *Manager) markRetryStarted(
	ctx context.Context, ws *Workspace,
) {
	// Retain worktree, branch, and runtime rows so setup can resume in place.
	ws.Status = "creating"
	ws.ErrorMessage = nil
	m.recordSetupEvent(
		ctx,
		ws.ID, workspaceSetupStageSetup, "retrying",
		"retrying workspace setup",
	)
}

// cleanupWorkspaceArtifactsForDelete takes the removedRefs read before the
// delete stopped anything. A nil before forces the removal.
func (m *Manager) cleanupWorkspaceArtifactsForDelete(
	ctx context.Context, ws *Workspace, before map[string]string, keepCommits, checkLocalCommits bool,
) error {
	if err := m.cleanupTmuxSession(ctx, ws); err != nil {
		return err
	}
	if workspaceRequiresExistingDirectory(ws) || ws.ExternalWorktree {
		return nil
	}

	gitDir, ok, err := m.workspaceCleanupGitDir(ctx, ws)
	if err != nil {
		return err
	}
	if !ok {
		if err := quarantineOrphanedWorkspacePath(ctx, ws.WorktreePath); err != nil {
			return err
		}
		gitDir, ok, err = m.workspaceCleanupGitDir(ctx, ws)
		if err != nil {
			return err
		}
		if !ok {
			gitDir, ok, err = m.workspaceRegisteredCleanupGitDir(ctx, ws)
			if err != nil {
				return err
			}
			if !ok {
				return nil
			}
		}
	}

	return m.withRepoLockForGitDir(ctx, gitDir, func(scope *worktree.Scope) error {
		branches, err := checkedOutRemovalBranches(ctx, gitDir, ws)
		if err != nil {
			return err
		}
		if keepCommits {
			keepBranch, err := m.keepBranchOnDelete(ctx, gitDir, ws)
			if err != nil {
				return err
			}
			if keepBranch && len(branches) > 0 {
				slog.Info("keeping the branch of a deleted workspace: nothing else is known to hold its commits",
					"workspace_id", ws.ID, "branch", branches[0].Name, "repository", gitDir)
				branches = nil
			}
		}
		return m.cleanupWorkspaceArtifactsForDeleteLocked(ctx, scope, gitDir, ws, before, branches, checkLocalCommits)
	})
}

func (m *Manager) cleanupWorkspaceArtifactsForDeleteLocked(
	ctx context.Context, scope *worktree.Scope, gitDir string, ws *Workspace, before map[string]string,
	branches []managed.BranchRemoval, checkLocalCommits bool,
) error {
	state, err := scope.InspectRegistration(ctx, ws.WorktreePath)
	if err != nil {
		return err
	}
	if state.Symlink {
		return nil
	}
	for i := range branches {
		// Removal keeps a branch that moved after the delete started.
		branches[i].ExpectedOID = before["refs/heads/"+branches[i].Name]
	}
	var inspectedNested []string
	if state.Live && before != nil {
		var files []string
		files, inspectedNested = m.unforcedDeleteBlockers(ctx, ws)
		after, err := m.removedRefs(ctx, ws, gitDir)
		if err != nil && len(files) == 0 {
			files = append(files, fmt.Sprintf("(ref check failed: %v)", err))
		}
		for _, ref := range slices.Sorted(maps.Keys(after)) {
			// A renamed or deleted branch puts nothing at risk by itself.
			vanished := after[ref] == "" && ref != "HEAD"
			if after[ref] != before[ref] && !vanished {
				files = append(files, fmt.Sprintf("(%s moved to %.7s while sessions were stopping; deleting may lose new commits)", ref, after[ref]))
				break
			}
		}
		if len(files) > 0 {
			return &dirtyWorktreeError{files: files}
		}
	}
	if !state.Live && before != nil {
		moved, err := m.vanishedCheckoutMovedRef(ctx, gitDir, ws, before)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return &dirtyWorktreeError{files: []string{fmt.Sprintf("(ref check failed: %v)", err)}}
		}
		if moved != "" {
			return &dirtyWorktreeError{files: []string{moved}}
		}
	}
	if checkLocalCommits {
		count, err := m.workspaceLocalOnlyCommitCount(ctx, gitDir, ws)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return &dirtyWorktreeError{files: []string{fmt.Sprintf("(commit check failed: %v)", err)}}
		}
		if count > 0 {
			return &LocalOnlyCommitsError{Count: count}
		}
	}
	if m.beforeLockedWorktreeRemove != nil {
		m.beforeLockedWorktreeRemove()
	}
	if state.Live {
		// Unforced deletes authorize only the exact nested worktrees inspected
		// above so any worktree created afterwards makes kwt refuse removal.
		inside := inspectedNested
		if before == nil {
			nested, err := nestedWorktrees(ctx, ws.WorktreePath, ws.WorktreePath)
			if err != nil {
				return err
			}
			inside = make([]string, len(nested))
			for i, wt := range nested {
				inside[i] = wt.Path
			}
		}
		var conditions *worktree.RemovalConditions
		if len(branches) > 0 || before != nil {
			conditions = &worktree.RemovalConditions{}
			if len(branches) > 0 {
				// Require the checkout to still hold the branch we are authorizing
				// for deletion, so renaming it and reusing its name at the same
				// commit cannot delete the unrelated branch.
				conditions.Branch = branches[0].Name
			}
			if before != nil {
				conditions.RequireClean = true
				conditions.Head = before["HEAD"]
			}
		}
		// An unforced Git removal would refuse clean initialized submodules.
		result, err := scope.Remove(ctx, worktree.RemovalRequest{
			Path: ws.WorktreePath, Force: true, Authority: worktree.ExactRegisteredPath,
			Branches: branches, Nested: inside, Conditions: conditions,
		})
		if condition, ok := errors.AsType[*worktree.ConditionError](err); ok &&
			condition.Reason == worktree.ReasonBranchChanged && before == nil {
			// On a forced delete whose checked-out branch changed at the last
			// moment, keep the unrelated branch and still remove the checkout.
			result, err = scope.Remove(ctx, worktree.RemovalRequest{
				Path: ws.WorktreePath, Force: true, Authority: worktree.ExactRegisteredPath,
				Nested: inside,
			})
		}
		if condition, ok := errors.AsType[*worktree.ConditionError](err); ok {
			if condition.Reason == worktree.ReasonLocked {
				unlock := shellquote.Join("git", "worktree", "unlock", ws.WorktreePath)
				return fmt.Errorf("git has locked the worktree at %s; run `%s` and delete again: %w", ws.WorktreePath, unlock, err)
			}
			if before != nil && (condition.Reason == worktree.ReasonNestedWorktree ||
				condition.Reason == worktree.ReasonBranchChanged ||
				condition.Reason == worktree.ReasonDirty ||
				condition.Reason == worktree.ReasonHeadChanged ||
				condition.Reason == worktree.ReasonHiddenChanges) {
				return &dirtyWorktreeError{files: []string{fmt.Sprintf("(%v)", condition)}}
			}
		}
		if err != nil && (!result.CheckoutRemoved || !result.RegistrationRemoved) {
			return err
		}
		if err != nil {
			slog.Warn("workspace branch cleanup failed", "workspace_id", ws.ID, "err", err)
		}
		return nil
	}
	if len(branches) > 0 {
		currentBranches, err := checkedOutRemovalBranches(ctx, gitDir, ws)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(currentBranches, func(b managed.BranchRemoval) bool {
			return b.Name == branches[0].Name
		}) {
			branches = nil
		}
	}
	if _, err := scope.PruneRegistration(ctx, ws.WorktreePath); err != nil {
		return err
	}
	for _, branch := range branches {
		if _, err := scope.RemoveBranch(ctx, branch); err != nil {
			slog.Warn("workspace branch delete failed", "branch", branch.Name, "err", err)
		}
	}
	return nil
}

func workspaceRemovalBranches(ws *Workspace, branch string) []managed.BranchRemoval {
	var removals []managed.BranchRemoval
	for _, name := range workspaceBranchCandidates(ws, branch) {
		removals = append(removals, managed.BranchRemoval{Name: name, Force: true})
	}
	return removals
}

// checkedOutRemovalBranches returns the branches that deleting ws removes. The
// name alone does not show that a branch is the one Forge made: the user can
// rename or delete that branch and use the name again. So a branch goes only
// while the workspace has it checked out, which Git records even when the
// checkout folder is gone.
func checkedOutRemovalBranches(
	ctx context.Context, repository string, ws *Workspace,
) ([]managed.BranchRemoval, error) {
	path, err := canonicalWorktreeListPath(ws.WorktreePath)
	if err != nil {
		return nil, err
	}
	list, err := worktreegit.Output(ctx, repository, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, fmt.Errorf("list worktrees: %w", err)
	}
	for _, entry := range gitworktree.ParsePorcelain(string(list)) {
		entryPath, err := canonicalWorktreeListPath(entry.Path)
		if err != nil {
			return nil, err
		}
		if entryPath == path {
			return slices.DeleteFunc(workspaceRemovalBranches(ws, ws.WorkspaceBranch), func(branch managed.BranchRemoval) bool {
				return branch.Name != entry.Branch
			}), nil
		}
	}
	return nil, nil
}

func quarantineOrphanedWorkspacePath(
	ctx context.Context, worktreePath string,
) error {
	recoveryPath, err := nextWorkspaceRecoveryPath(worktreePath, time.Now())
	if err != nil {
		return err
	}
	moved, err := worktree.Quarantine(ctx, worktree.QuarantineOptions{
		Path: worktreePath, Destination: recoveryPath,
		Runner: procutil.GitRunner().WithConfig("core.hooksPath", "/dev/null"), RunGit: worktreegit.RunRepositoryGit,
	})
	if err != nil {
		return fmt.Errorf("preserve orphaned workspace path: %w", err)
	}
	if !moved {
		return nil
	}

	slog.Warn(
		"preserved orphaned workspace path",
		"path", worktreePath,
		"recovery_path", recoveryPath,
	)
	return nil
}

func nextWorkspaceRecoveryPath(
	worktreePath string, now time.Time,
) (string, error) {
	base := worktreePath + ".orphaned-" + now.UTC().Format("20060102T150405Z")
	for suffix := 1; ; suffix++ {
		candidate := base
		if suffix > 1 {
			candidate = fmt.Sprintf("%s-%d", base, suffix)
		}
		_, err := os.Lstat(candidate)
		if errors.Is(err, os.ErrNotExist) {
			return candidate, nil
		}
		if err != nil {
			return "", fmt.Errorf("stat workspace recovery path: %w", err)
		}
	}
}

func (m *Manager) workspaceCleanupGitDir(
	ctx context.Context, ws *Workspace,
) (string, bool, error) {
	if commonDir, err := worktreegit.CommonDir(ctx, ws.WorktreePath); err == nil {
		owned, err := m.workspaceRegistrationMatches(
			ctx, commonDir, ws.WorktreePath, ws.ID,
		)
		if err != nil {
			return "", false, err
		}
		if owned {
			return commonDir, true, nil
		}
	}
	if ws.ProjectID != "" {
		gitDir, err := m.workspaceProjectCleanupDir(ctx, ws)
		if err != nil {
			return "", false, err
		}
		if gitDir == "" {
			return "", false, nil
		}
		owned, err := m.gitDirOwnsCleanupWorktree(ctx, gitDir, ws.WorktreePath, ws.ID)
		return gitDir, owned, err
	}
	repo, err := m.workspaceRepositoryRef(ctx, ws)
	if err != nil {
		return "", false, err
	}
	if base, ok, err := m.localWorktreeBaseDir(ctx, repo); err != nil || ok {
		if err != nil {
			base, ok = WorktreeBase{}, false
		}
		if !ok && m.clones == nil {
			return base.Path, ok, nil
		}
		if ok {
			owned, err := m.gitDirOwnsCleanupWorktree(
				ctx, base.Path, ws.WorktreePath, ws.ID,
			)
			if err != nil {
				return "", false, err
			}
			if owned {
				return base.Path, true, nil
			}
		}
	}

	if m.clones != nil {
		cloneDirs, err := m.workspaceManagedClonePaths(ctx, ws)
		if err != nil {
			return "", false, err
		}
		for _, cloneDir := range cloneDirs {
			ready, err := gitCloneDirReady(cloneDir)
			if err != nil {
				return "", false, err
			}
			if !ready {
				continue
			}
			owned, err := m.gitDirOwnsCleanupWorktree(
				ctx, cloneDir, ws.WorktreePath, ws.ID,
			)
			if err != nil {
				return "", false, err
			}
			if owned {
				return cloneDir, true, nil
			}
		}
	}

	return "", false, nil
}

func (m *Manager) workspaceRegisteredCleanupGitDir(
	ctx context.Context, ws *Workspace,
) (string, bool, error) {
	if ws.ProjectID != "" {
		gitDir, err := m.workspaceProjectCleanupDir(ctx, ws)
		if err != nil {
			return "", false, err
		}
		if gitDir == "" {
			return "", false, nil
		}
		stale, err := m.gitDirHasStaleWorktreeRegistration(ctx, gitDir, ws.WorktreePath)
		return gitDir, stale, err
	}
	repo, err := m.workspaceRepositoryRef(ctx, ws)
	if err != nil {
		return "", false, err
	}
	if base, ok, err := m.localWorktreeBaseDir(ctx, repo); err == nil && ok {
		stale, err := m.gitDirHasStaleWorktreeRegistration(
			ctx, base.Path, ws.WorktreePath,
		)
		if err != nil {
			return "", false, err
		}
		if stale {
			return base.Path, true, nil
		}
	}

	if m.clones == nil {
		return "", false, nil
	}
	cloneDirs, err := m.workspaceManagedClonePaths(ctx, ws)
	if err != nil {
		return "", false, err
	}
	for _, cloneDir := range cloneDirs {
		ready, err := gitCloneDirReady(cloneDir)
		if err != nil {
			return "", false, err
		}
		if !ready {
			continue
		}
		stale, err := m.gitDirHasStaleWorktreeRegistration(
			ctx, cloneDir, ws.WorktreePath,
		)
		if err != nil {
			return "", false, err
		}
		if stale {
			return cloneDir, true, nil
		}
	}
	return "", false, nil
}

func (m *Manager) workspaceProjectCleanupDir(ctx context.Context, ws *Workspace) (string, error) {
	project, err := m.workspaceProject(ctx, ws)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(project.LocalPath); errors.Is(err, os.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	return project.LocalPath, nil
}

// observeWorkspaceRegistration is advisory: cleanup and recovery revalidate
// after acquiring their shared repository scope.
func (m *Manager) observeWorkspaceRegistration(ctx context.Context, gitDir, path string) (worktree.Registration, error) {
	repo, err := m.openRepositoryWorktrees(ctx, gitDir)
	if err != nil {
		return worktree.Registration{}, err
	}
	return repo.ObserveRegistration(ctx, path, workspaceOwnershipMarkerFile)
}

func (m *Manager) workspaceRegistrationMatches(ctx context.Context, gitDir, path, workspaceID string) (bool, error) {
	if strings.TrimSpace(path) == "" || strings.TrimSpace(workspaceID) == "" {
		return false, nil
	}
	state, err := m.observeWorkspaceRegistration(ctx, gitDir, path)
	return state.Identity == workspaceID && (!state.Exists || state.Live), err
}

func (m *Manager) gitDirOwnsCleanupWorktree(ctx context.Context, gitDir, path, workspaceID string) (bool, error) {
	state, err := m.observeWorkspaceRegistration(ctx, gitDir, path)
	return state.Live || !state.Exists && workspaceID != "" && state.Identity == workspaceID, err
}

func (m *Manager) gitDirHasStaleWorktreeRegistration(ctx context.Context, gitDir, path string) (bool, error) {
	state, err := m.observeWorkspaceRegistration(ctx, gitDir, path)
	return state.GitDir != "" && !state.Live && !state.Symlink, err
}

func (m *Manager) gitDirOwnsLinkedWorktree(ctx context.Context, gitDir, path string) (bool, error) {
	path, err := canonicalWorktreeListPath(path)
	if err != nil {
		return false, err
	}
	state, err := m.observeWorkspaceRegistration(ctx, gitDir, path)
	return state.GitDir != "", err
}

func canonicalFilesystemPath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if evaluated, err := filepath.EvalSymlinks(abs); err == nil {
		return evaluated, nil
	}
	return abs, nil
}

func (m *Manager) cleanupTmuxSession(
	ctx context.Context, ws *Workspace,
) error {
	usesPtyOwner := m.UsesPtyOwnerForWorkspace(ws)
	if usesPtyOwner {
		if m.ptyOwner == nil {
			return errors.New("pty owner backend unavailable")
		}
		if err := m.ptyOwner.Stop(ctx, ws.TmuxSession); err != nil {
			return fmt.Errorf(
				"stop pty owner session %q: %w", ws.TmuxSession, err,
			)
		}
	}

	type cleanupTarget struct {
		session string
		main    bool
	}
	var sessions []cleanupTarget
	if !usesPtyOwner && ws.TerminalBackend != TerminalBackendRex {
		sessions = append(sessions, cleanupTarget{
			session: ws.TmuxSession,
			main:    true,
		})
	}
	stored, err := m.db.ListWorkspaceRuntimeTmuxSessions(ctx, ws.ID)
	if err != nil {
		return err
	}
	for _, storedSession := range stored {
		sessions = append(sessions, cleanupTarget{
			session: storedSession.TmuxSession,
		})
	}

	var cleanupErrs []error
	for _, target := range sessions {
		if target.session == "" {
			continue
		}
		err := m.killTmuxSession(ctx, target.session)
		if err == nil || isTmuxKillSessionGone(err) {
			continue
		}
		if target.main {
			hasSession, checkErr := m.workspaceHasCreatedTmuxSession(ctx, ws)
			if checkErr != nil {
				cleanupErrs = append(cleanupErrs, checkErr)
				continue
			}
			if !hasSession {
				continue
			}
		}
		cleanupErrs = append(
			cleanupErrs,
			fmt.Errorf("kill tmux session %q: %w", target.session, err),
		)
	}
	if err := errors.Join(cleanupErrs...); err != nil {
		return err
	}
	if err := m.db.DeleteWorkspaceRuntimeSessions(ctx, ws.ID); err != nil {
		return err
	}
	return nil
}

// Get returns a workspace by ID, or nil if not found.
func (m *Manager) Get(
	ctx context.Context, id string,
) (*Workspace, error) {
	return m.db.GetWorkspace(ctx, id)
}

// GetByMRForProvider returns the workspace represented on a provider-scoped
// MR detail surface, or nil.
func (m *Manager) GetByMRForProvider(
	ctx context.Context,
	provider, platformHost, owner, name string,
	mrNumber int,
) (*Workspace, error) {
	kind, err := platform.NormalizeKind(provider)
	if err != nil {
		return nil, err
	}
	return m.db.GetWorkspaceLinkedToMRForProvider(
		ctx, string(kind), platformHost, owner, name, mrNumber,
	)
}

// GetByIssueForProvider returns the workspace for a specific provider-scoped
// issue, or nil.
func (m *Manager) GetByIssueForProvider(
	ctx context.Context,
	provider, platformHost, owner, name string,
	issueNumber int,
) (*Workspace, error) {
	kind, err := platform.NormalizeKind(provider)
	if err != nil {
		return nil, err
	}
	return m.db.GetWorkspaceByIssueForProvider(
		ctx, string(kind), platformHost, owner, name, issueNumber,
	)
}

// GetByLaunchSpecIdentity finds an existing provider-backed workspace by its
// stable repository and item identity. When the repository has been renamed,
// it adopts the verified current route before returning the workspace.
func (m *Manager) GetByLaunchSpecIdentity(
	ctx context.Context, spec WorkspaceLaunchSpec,
) (*Workspace, error) {
	existing, err := m.db.GetWorkspaceByLaunchSpecIdentity(
		ctx, spec.Repository, spec.ItemType, spec.ItemKey,
	)
	if err != nil || existing == nil {
		return existing, err
	}
	refreshed := spec
	refreshed.GitHeadRef = existing.GitHeadRef
	return m.db.PutRefreshedWorkspaceLaunchSpec(ctx, existing.ID, refreshed)
}

func (m *Manager) GetByItemKeyForProvider(
	ctx context.Context,
	provider, platformHost, owner, name, itemType, itemKey string,
) (*Workspace, error) {
	kind, err := platform.NormalizeKind(provider)
	if err != nil {
		return nil, err
	}
	return m.db.GetWorkspaceByItemKeyForProvider(
		ctx, string(kind), platformHost, owner, name, itemType, itemKey,
	)
}

// AdHocForTakenBranch finds the newest ad-hoc workspace that got a suffixed
// branch because the branch asked for already existed. The suffix comes from the
// workspace ID, so it proves the request without storing the name.
func (m *Manager) AdHocForTakenBranch(ctx context.Context, projectID string, repoID int64, itemKey string) (*Workspace, error) {
	workspaces, err := m.db.ListWorkspaces(ctx)
	if err != nil {
		return nil, err
	}
	for _, ws := range workspaces {
		if ws.ItemType != db.WorkspaceItemTypeAdHoc || ws.ProjectID != projectID || ws.RepoID != repoID || ws.ItemKey == itemKey {
			continue
		}
		// A suffix is taken only by rare chance, so a few attempts cover it. More
		// would make a name that someone typed, as in fix-2024, match too often.
		for attempt := range 10 {
			if strings.Replace(ws.ItemKey, "-"+adHocBranchHash(ws.ID, attempt), "", 1) == itemKey {
				return &ws, nil
			}
		}
	}
	return nil, nil
}

// GetSummary returns a workspace with joined MR metadata.
func (m *Manager) GetSummary(
	ctx context.Context, id string,
) (*WorkspaceSummary, error) {
	summary, err := m.db.GetWorkspaceSummary(ctx, id)
	if err != nil {
		return nil, err
	}
	if summary != nil {
		if err := m.applyExecutionSource(ctx, summary); err != nil {
			return nil, err
		}
		m.upsertWorkspaceSummaryCache(*summary)
	}
	return summary, nil
}

// ListSummaries returns all workspaces with joined MR metadata.
func (m *Manager) ListSummaries(
	ctx context.Context,
) ([]WorkspaceSummary, error) {
	summaries, err := m.db.ListWorkspaceSummaries(ctx)
	if err != nil {
		return nil, err
	}
	if len(summaries) == 0 {
		return m.cachedWorkspaceSummaries(), nil
	}
	for i := range summaries {
		if err := m.applyExecutionSource(ctx, &summaries[i]); err != nil {
			return nil, err
		}
	}
	return m.setWorkspaceSummaryCache(summaries), nil
}

func (m *Manager) cachedWorkspaceSummaries() []WorkspaceSummary {
	m.summaryCacheMu.RLock()
	defer m.summaryCacheMu.RUnlock()
	return slices.Clone(m.summaryCache)
}

func (m *Manager) setWorkspaceSummaryCache(
	summaries []WorkspaceSummary,
) []WorkspaceSummary {
	m.summaryCacheMu.Lock()
	defer m.summaryCacheMu.Unlock()
	m.summaryCache = filterDeletedWorkspaceSummaries(
		summaries,
		m.deletedSummaryIDs,
	)
	return slices.Clone(m.summaryCache)
}

func (m *Manager) upsertWorkspaceSummaryCache(summary WorkspaceSummary) {
	m.summaryCacheMu.Lock()
	defer m.summaryCacheMu.Unlock()
	if m.deletedSummaryIDs[summary.ID] {
		return
	}
	for i := range m.summaryCache {
		if m.summaryCache[i].ID == summary.ID {
			m.summaryCache[i] = summary
			return
		}
	}
	m.summaryCache = append(m.summaryCache, summary)
}

func (m *Manager) removeWorkspaceSummaryFromCache(id string) {
	m.summaryCacheMu.Lock()
	defer m.summaryCacheMu.Unlock()
	if m.deletedSummaryIDs == nil {
		m.deletedSummaryIDs = make(map[string]bool)
	}
	m.deletedSummaryIDs[id] = true
	m.summaryCache = slices.DeleteFunc(
		m.summaryCache,
		func(summary WorkspaceSummary) bool {
			return summary.ID == id
		},
	)
}

func filterDeletedWorkspaceSummaries(
	summaries []WorkspaceSummary,
	deleted map[string]bool,
) []WorkspaceSummary {
	if len(deleted) == 0 {
		return slices.Clone(summaries)
	}
	out := make([]WorkspaceSummary, 0, len(summaries))
	for _, summary := range summaries {
		if !deleted[summary.ID] {
			out = append(out, summary)
		}
	}
	return out
}

// ReapOrphanTmuxSessions kills kenn-forge-managed tmux sessions that no longer
// correspond to any durable workspace, host, or project-worktree row. This is
// a conservative startup cleanup for stale sessions left behind by crashes or
// previous bugs.
func (m *Manager) ReapOrphanTmuxSessions(ctx context.Context) error {
	workspaces, err := m.db.ListWorkspaces(ctx)
	if err != nil {
		return fmt.Errorf("list workspaces: %w", err)
	}
	live := make(map[string]bool, len(workspaces))
	for _, ws := range workspaces {
		if ws.TmuxSession == "" {
			continue
		}
		live[ws.TmuxSession] = true
	}
	storedSessions, err := m.db.ListAllWorkspaceRuntimeTmuxSessions(ctx)
	if err != nil {
		return err
	}
	for _, stored := range storedSessions {
		if stored.TmuxSession != "" {
			live[stored.TmuxSession] = true
		}
	}
	hostSessions, err := m.db.ListHostRuntimeTmuxSessions(ctx)
	if err != nil {
		return err
	}
	for _, stored := range hostSessions {
		if stored.SessionName != "" {
			live[stored.SessionName] = true
		}
	}
	projectSessions, err := m.db.ListAllProjectWorktreeTmuxSessions(ctx)
	if err != nil {
		return err
	}
	for _, stored := range projectSessions {
		if stored.SessionName != "" {
			live[stored.SessionName] = true
		}
	}

	sessions, err := m.listTmuxSessionInfos(ctx)
	if err != nil {
		if isTmuxCommandUnavailable(err) {
			return nil
		}
		return err
	}
	for _, session := range sessions {
		if !isForgeOwnedTmuxSessionName(session.name) {
			continue
		}
		if live[session.name] {
			continue
		}
		if session.owner != m.tmuxOwnerMarker() {
			continue
		}
		if err := m.killTmuxSession(ctx, session.name); err != nil &&
			!isTmuxKillSessionGone(err) {
			return fmt.Errorf(
				"kill orphan tmux session %q: %w", session.name, err,
			)
		}
	}
	return nil
}

// PruneMissingTmuxSessions reconciles persisted tmux ownership state against
// the host tmux server. Runtime-session rows whose tmux session was killed
// outside kenn-forge are removed. Ready workspaces whose primary tmux session is
// missing are marked errored so list responses stop probing dead session names
// and the UI can offer retry/delete. The hooks are asked after tmux was
// listed, so a loss during the pass can still keep a row or a workspace
// status. It reports whether anything was pruned so callers only notify
// clients about passes that changed state.
func (m *Manager) PruneMissingTmuxSessions(ctx context.Context, hooks TmuxPruneHooks) (bool, error) {
	changed := false
	// Read records first so a workspace or agent created during the tmux
	// listing waits for the next prune instead of being judged by an old list.
	workspaces, err := m.db.ListWorkspaces(ctx)
	if err != nil {
		return false, fmt.Errorf("list workspaces: %w", err)
	}
	storedSessions, err := m.db.ListAllWorkspaceRuntimeTmuxSessions(ctx)
	if err != nil {
		return false, err
	}
	sessions, err := m.listTmuxSessions(ctx)
	if err != nil {
		return false, err
	}
	// A server with zero live sessions is the bulk-gone case: machine
	// reboot, a killed tmux server, or first boot after the
	// dedicated-socket upgrade while old sessions remain on the previous
	// server. Runtime rows hold the agents that recovery resumes, and
	// base sessions are recreated lazily on terminal attach, so ready
	// workspaces stay ready and self-heal; marking them all errored would
	// invite retry, whose cleanup force-removes worktrees. Individual
	// missing sessions on a live server remain real anomalies.
	if len(sessions) == 0 {
		return false, nil
	}
	live := make(map[string]bool, len(sessions))
	for _, session := range sessions {
		live[session] = true
	}

	for _, stored := range storedSessions {
		if stored.TmuxSession == "" || live[stored.TmuxSession] {
			continue
		}
		if hooks.RetainRuntime != nil && hooks.RetainRuntime(stored) {
			continue
		}
		slog.Debug(
			"prune missing runtime tmux session",
			"workspace_id", stored.WorkspaceID,
			"target_key", stored.TargetKey,
			"tmux_session", stored.TmuxSession,
		)
		deleted, err := m.db.DeleteWorkspaceRuntimeSessionCreatedAt(
			ctx, stored.WorkspaceID, stored.SessionKey, stored.CreatedAt,
		)
		if err != nil {
			return changed, err
		}
		changed = changed || deleted
	}

	// Judging the rows can reveal a lost server, whose bases are restored
	// rather than errored.
	if hooks.HoldWorkspaceStatus != nil && hooks.HoldWorkspaceStatus() {
		return changed, nil
	}
	for _, ws := range workspaces {
		if ws.Status != "ready" ||
			ws.TmuxSession == "" ||
			live[ws.TmuxSession] {
			continue
		}
		if m.usesPtyOwnerForWorkspace(&ws) || ws.TerminalBackend == TerminalBackendRex {
			continue
		}
		unlock, err := m.terminalLocks.acquire(ctx, ws.ID)
		if err != nil {
			return changed, err
		}
		exists, err := m.tmuxSessionExists(ctx, ws.TmuxSession)
		if err != nil {
			unlock()
			return changed, err
		}
		if exists {
			unlock()
			continue
		}
		msg := "tmux session is no longer running: " + ws.TmuxSession
		slog.Debug(
			"mark workspace missing tmux session",
			"workspace_id", ws.ID,
			"tmux_session", ws.TmuxSession,
		)
		updated, err := m.db.MarkReadyWorkspaceError(ctx, ws.ID, msg)
		unlock()
		if err != nil {
			return changed, err
		}
		changed = changed || updated
	}
	return changed, nil
}

// TmuxPruneHooks carry evidence a missing-tmux prune reads after listing tmux.
type TmuxPruneHooks struct {
	// RetainRuntime reports whether to keep a runtime row whose tmux session
	// is missing.
	RetainRuntime func(db.WorkspaceRuntimeSession) bool
	// HoldWorkspaceStatus reports, once the runtime rows are judged, whether
	// base terminals are being restored, which leaves ready workspaces ready.
	HoldWorkspaceStatus func() bool
}

func isWorkspaceTmuxSessionName(session string) bool {
	for _, prefix := range []string{"forge-", "middleman-"} {
		if len(session) == len(prefix)+16 &&
			strings.HasPrefix(session, prefix) &&
			isLowerHex(session[len(prefix):]) {
			return true
		}
	}
	return false
}

func isForgeOwnedTmuxSessionName(session string) bool {
	if isWorkspaceTmuxSessionName(session) {
		return true
	}
	for _, prefix := range []string{"forge-", "middleman-"} {
		if !strings.HasPrefix(session, prefix) {
			continue
		}
		scopeAndKey := session[len(prefix):]
		separator := len(scopeAndKey) - 17
		if separator > 0 && scopeAndKey[separator] == '-' &&
			isLowerHex(scopeAndKey[separator+1:]) {
			return true
		}
	}
	return false
}

func isLowerHex(value string) bool {
	if value == "" {
		return false
	}
	for _, ch := range value {
		if (ch < '0' || ch > '9') && (ch < 'a' || ch > 'f') {
			return false
		}
	}
	return true
}

func (m *Manager) tmuxOwnerMarker() string {
	abs, err := filepath.Abs(m.worktreeDir)
	if err != nil {
		abs = m.worktreeDir
	}
	sum := sha256.Sum256([]byte(abs))
	return "kenn-forge:" + hex.EncodeToString(sum[:8])
}

// TmuxOwnerMarker returns the marker used to tag tmux sessions owned by this
// workspace manager.
func (m *Manager) TmuxOwnerMarker() string {
	return m.tmuxOwnerMarker()
}

func (m *Manager) workspaceHasCreatedTmuxSession(
	ctx context.Context, ws *Workspace,
) (bool, error) {
	if ws.Status == "ready" {
		return true, nil
	}

	events, err := m.db.ListWorkspaceSetupEvents(ctx, ws.ID)
	if err != nil {
		return false, fmt.Errorf("list workspace setup events: %w", err)
	}
	for _, event := range events {
		if event.Stage == workspaceSetupStageTmuxSession &&
			event.Outcome == "success" {
			return true, nil
		}
		if event.Stage == workspaceSetupStageSetup &&
			event.Outcome == "ready" {
			return true, nil
		}
	}
	return false, nil
}

// EnsureTmux creates a tmux session if it does not already exist,
// using the manager's configured tmux command prefix.
func (m *Manager) EnsureTmux(
	ctx context.Context, session, cwd string,
) error {
	exists, err := m.tmuxSessionExists(ctx, session)
	if err != nil {
		return fmt.Errorf("tmux has-session: %w", err)
	}
	if exists {
		owned, err := m.tmuxSessionOwnedForMutation(ctx, session)
		if err != nil {
			return err
		}
		if owned {
			killedDead, err := m.applyTmuxSessionLifecycleOptions(ctx, session)
			if err != nil {
				return err
			}
			if killedDead {
				stillExists, err := m.tmuxSessionExists(ctx, session)
				if err != nil {
					return fmt.Errorf("tmux has-session: %w", err)
				}
				if !stillExists {
					return m.newTmuxSession(ctx, session, cwd)
				}
			}
		}
		return m.configureTmuxSession(ctx, session)
	}
	return m.newTmuxSession(ctx, session, cwd)
}

func isTmuxCommandUnavailable(err error) bool {
	return errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist)
}

type tmuxSessionInfo struct {
	name  string
	owner string
}

// tmuxSessionListFormat joins the session name and owner marker with a
// colon. tmux 3.6+ sanitizes control characters in -F output (a literal
// tab prints as "_"), so the separator must be printable. A colon is
// unambiguous because tmux replaces ":" in session names with "_", so no
// live session name can contain one; the owner marker ("kenn-forge:<hex>")
// does, which is why parsing cuts at the first colon only.
const tmuxSessionListFormat = "#{session_name}:#{@forge_owner}"

func (m *Manager) listTmuxSessionInfos(
	ctx context.Context,
) ([]tmuxSessionInfo, error) {
	cmd := m.tmuxExec(
		ctx,
		"list-sessions", "-F", tmuxSessionListFormat,
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := procutil.Run(ctx, cmd, "tmux subprocess capacity")
	if err != nil {
		if isTmuxSessionAbsent(stderr.Bytes(), err) {
			return nil, nil
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		return nil, fmt.Errorf("tmux list-sessions: %w: %s", err, msg)
	}
	var sessions []tmuxSessionInfo
	for line := range strings.SplitSeq(stdout.String(), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			continue
		}
		name, owner, _ := strings.Cut(line, ":")
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		sessions = append(sessions, tmuxSessionInfo{
			name:  name,
			owner: strings.TrimSpace(owner),
		})
	}
	return sessions, nil
}

// tmuxServerIDFormat names one tmux server process: a replacement server has
// a new pid and start time even on the same socket.
const tmuxServerIDFormat = "#{pid}:#{start_time}"

// TmuxServerID identifies the running tmux server, or returns "" when none
// runs. tmux exits once its last session ends, so an empty server is gone.
func (m *Manager) TmuxServerID(ctx context.Context) (string, error) {
	cmd := m.tmuxExec(ctx, "list-sessions", "-F", tmuxServerIDFormat)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := procutil.Run(ctx, cmd, "tmux subprocess capacity"); err != nil {
		if isTmuxSessionAbsent(stderr.Bytes(), err) {
			return "", nil
		}
		return "", fmt.Errorf("tmux list-sessions: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	first, _, _ := strings.Cut(strings.TrimSpace(stdout.String()), "\n")
	return strings.TrimSpace(first), nil
}

// TmuxServerIDWithSession identifies the running tmux server only if it holds
// session, reading both in one tmux call so a replacement server cannot be
// mistaken for the one the session runs on. It returns "" otherwise. Fields
// are separated by a colon, which session names cannot contain, because some
// tmux builds replace tabs in format output.
func (m *Manager) TmuxServerIDWithSession(ctx context.Context, session string) (string, error) {
	cmd := m.tmuxExec(ctx, "list-sessions", "-F", "#{session_name}:"+tmuxServerIDFormat)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := procutil.Run(ctx, cmd, "tmux subprocess capacity"); err != nil {
		if isTmuxSessionAbsent(stderr.Bytes(), err) {
			return "", nil
		}
		return "", fmt.Errorf("tmux list-sessions: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	for line := range strings.SplitSeq(stdout.String(), "\n") {
		name, server, ok := strings.Cut(strings.TrimSpace(line), ":")
		if ok && name == session {
			return strings.TrimSpace(server), nil
		}
	}
	return "", nil
}

// TmuxSessionEnded reports whether session ended on its own: it is gone while
// the tmux server it ran on still runs. A session that still exists, or whose
// server is gone, replaced, or unknown (empty launchServer), did not.
func (m *Manager) TmuxSessionEnded(ctx context.Context, session, launchServer string) (bool, error) {
	if launchServer == "" {
		return false, nil
	}
	exists, err := m.tmuxSessionExists(ctx, session)
	if err != nil || exists {
		return false, err
	}
	current, err := m.TmuxServerID(ctx)
	if err != nil || current == "" {
		return false, err
	}
	return current == launchServer, nil
}

func (m *Manager) listTmuxSessions(
	ctx context.Context,
) ([]string, error) {
	infos, err := m.listTmuxSessionInfos(ctx)
	if err != nil {
		return nil, err
	}
	sessions := make([]string, 0, len(infos))
	for _, info := range infos {
		sessions = append(sessions, info.name)
	}
	return sessions, nil
}

// RecordRuntimeSession stores a durable runtime session identity and its
// metadata. Normal launched terminals and agents use the session scope.
func (m *Manager) RecordRuntimeSession(
	ctx context.Context,
	session db.WorkspaceRuntimeSession,
) error {
	if session.SessionKey == "" {
		return nil
	}
	return m.db.RecordWorkspaceRuntimeSession(ctx, &session)
}

func (m *Manager) PreferredWorkspaceAgentTarget(
	ctx context.Context,
	since time.Time,
	targetKeys []string,
) (string, bool, error) {
	return m.db.PreferredWorkspaceAgentTarget(ctx, since, targetKeys)
}

func (m *Manager) UpdateRuntimeSessionLabel(
	ctx context.Context,
	workspaceID string,
	sessionKey string,
	label string,
) (bool, error) {
	if sessionKey == "" {
		return false, nil
	}
	return m.db.UpdateWorkspaceRuntimeSessionLabel(
		ctx, workspaceID, sessionKey, label,
	)
}

func (m *Manager) ForgetRuntimeSession(
	ctx context.Context,
	workspaceID string,
	sessionKey string,
) error {
	if sessionKey == "" {
		return nil
	}
	return m.db.DeleteWorkspaceRuntimeSession(ctx, workspaceID, sessionKey)
}

func (m *Manager) ForgetRuntimeSessionCreatedAt(
	ctx context.Context,
	workspaceID string,
	sessionKey string,
	createdAt time.Time,
) (bool, error) {
	if sessionKey == "" {
		return false, nil
	}
	return m.db.DeleteWorkspaceRuntimeSessionCreatedAt(
		ctx, workspaceID, sessionKey, createdAt,
	)
}

// exitedRuntimeTmuxCheckTimeout bounds the tmux probe that decides whether an
// exited runtime's session is gone.
const exitedRuntimeTmuxCheckTimeout = 2 * time.Second

// ForgetRuntimeSessionAfterExit deletes an exited runtime's row once its tmux
// session, if it had one, is gone. Only the tmux probe has a deadline: the
// delete waits for SQLite's single writer under ctx, because no later pass
// deletes the row of a runtime without tmux.
func (m *Manager) ForgetRuntimeSessionAfterExit(
	ctx context.Context,
	workspaceID string,
	sessionKey string,
	createdAt time.Time,
	tmuxSession string,
) (bool, error) {
	if sessionKey == "" {
		return false, nil
	}
	tmuxSession = strings.TrimSpace(tmuxSession)
	if tmuxSession != "" {
		checkCtx, cancel := context.WithTimeout(ctx, exitedRuntimeTmuxCheckTimeout)
		exists, err := m.tmuxSessionExists(checkCtx, tmuxSession)
		cancel()
		if err != nil {
			return false, fmt.Errorf(
				"check exited runtime tmux session %q: %w",
				tmuxSession, err,
			)
		}
		if exists {
			return false, nil
		}
	}
	return m.db.DeleteWorkspaceRuntimeSessionCreatedAt(
		ctx, workspaceID, sessionKey, createdAt,
	)
}

func (m *Manager) RuntimeSessionsForWorkspace(
	ctx context.Context,
	workspaceID string,
) ([]db.WorkspaceRuntimeSession, error) {
	return m.db.ListWorkspaceRuntimeSessions(ctx, workspaceID)
}

func (m *Manager) AllRuntimeSessions(
	ctx context.Context,
) ([]db.WorkspaceRuntimeSession, error) {
	return m.db.ListAllWorkspaceRuntimeSessions(ctx)
}

func (m *Manager) RuntimeSessionKeysForWorkspace(
	ctx context.Context,
	workspaceID string,
) ([]string, error) {
	sessions, err := m.db.ListWorkspaceRuntimeSessions(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(sessions))
	for _, session := range sessions {
		if session.SessionKey != "" {
			keys = append(keys, session.SessionKey)
		}
	}
	return keys, nil
}

// StopStoredRuntimeSessionByKey cleans up a persisted runtime session even
// when the in-memory runtime manager no longer knows about it.
func (m *Manager) StopStoredRuntimeSessionByKey(
	ctx context.Context,
	workspaceID string,
	sessionKey string,
) (bool, error) {
	if sessionKey == "" {
		return false, nil
	}
	stored, err := m.db.ListWorkspaceRuntimeSessions(ctx, workspaceID)
	if err != nil {
		return false, err
	}
	for _, storedSession := range stored {
		if storedSession.SessionKey == sessionKey {
			return m.stopStoredRuntimeSession(ctx, workspaceID, storedSession)
		}
	}
	return false, nil
}

func (m *Manager) stopStoredRuntimeSession(
	ctx context.Context,
	workspaceID string,
	storedSession db.WorkspaceRuntimeSession,
) (bool, error) {
	m.runtimeTmuxMu.Lock()
	defer m.runtimeTmuxMu.Unlock()
	if storedSession.RexBlockID != "" {
		// The record stays until Rex confirms the program ended.
		if err := m.closeRuntimeRexBlock(ctx, workspaceID, storedSession.RexBlockID); err != nil {
			return true, fmt.Errorf("stop Rex terminal for %q: %w", storedSession.SessionKey, err)
		}
	} else if storedSession.TmuxSession != "" {
		if err := m.killTmuxSession(ctx, storedSession.TmuxSession); err != nil &&
			!isTmuxKillSessionGone(err) {
			return true, fmt.Errorf(
				"kill tmux session %q: %w",
				storedSession.TmuxSession, err,
			)
		}
	} else if m.ptyOwner != nil {
		if err := m.ptyOwner.Stop(ctx, storedSession.SessionKey); err != nil {
			return true, fmt.Errorf(
				"stop pty owner session %q: %w",
				storedSession.SessionKey, err,
			)
		}
	}
	if err := m.db.DeleteWorkspaceRuntimeSession(
		ctx, workspaceID, storedSession.SessionKey,
	); err != nil {
		return true, err
	}
	return true, nil
}

// rexActivityPrefix marks an activity session name as a Rex terminal's block
// ID. tmux session names cannot contain a colon.
const rexActivityPrefix = "rex:"

// TmuxSessionsForWorkspace names the terminals whose output shows whether a
// workspace is working: its base terminal, its runtime tmux sessions, and its
// Rex shell tabs and agents. TerminalPaneSnapshot reads each name. Runtime
// terminals come from stored rows, never from a naming convention, so recovery
// follows explicit ownership.
func (m *Manager) TmuxSessionsForWorkspace(
	ctx context.Context,
	workspaceID string,
	baseSession string,
) ([]string, error) {
	stored, err := m.db.ListWorkspaceRuntimeSessions(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(stored)+1)
	if baseSession != "" {
		seen[baseSession] = true
		out = append(out, baseSession)
	}
	for _, storedSession := range stored {
		session := storedSession.TmuxSession
		if storedSession.RexBlockID != "" {
			session = rexActivityPrefix + storedSession.RexBlockID
		}
		if session == "" || seen[session] {
			continue
		}
		seen[session] = true
		out = append(out, session)
	}
	return out, nil
}

// TmuxPaneTitle returns the active pane title for a session. Agents
// can update this via terminal title escape sequences, which tmux
// exposes through the pane_title format.
func (m *Manager) TmuxPaneTitle(
	ctx context.Context, session string,
) (string, error) {
	return m.tmuxPaneTitle(ctx, session)
}

// TerminalPaneSnapshot returns recent terminal output for the backend
// that owns the workspace's primary terminal.
func (m *Manager) TerminalPaneSnapshot(
	ctx context.Context, ws *db.Workspace,
	session string,
) (TerminalPaneSnapshot, error) {
	if ws != nil && ws.TerminalBackend == TerminalBackendRex {
		if session == ws.TmuxSession {
			return m.rexPaneSnapshot(ctx, ws.ID, "")
		}
		if blockID, ok := strings.CutPrefix(session, rexActivityPrefix); ok {
			return m.rexPaneSnapshot(ctx, ws.ID, blockID)
		}
	}
	if ws != nil && session == ws.TmuxSession && m.UsesPtyOwnerForWorkspace(ws) {
		if m.ptyOwner == nil {
			return TerminalPaneSnapshot{}, errors.New("pty owner backend unavailable")
		}
		status, err := m.ptyOwner.Snapshot(ctx, session)
		if err != nil {
			return TerminalPaneSnapshot{}, err
		}
		return TerminalPaneSnapshot{
			Title:  status.Title,
			Output: string(status.Output),
		}, nil
	}
	return m.tmuxPaneSnapshot(ctx, session)
}

// tmuxPaneSnapshot returns the active pane title and recent pane
// output for passive activity detection.
func (m *Manager) tmuxPaneSnapshot(
	ctx context.Context, session string,
) (TerminalPaneSnapshot, error) {
	// The title read and the capture are independent tmux reads, so run the
	// title read alongside the capture rather than before it.
	var (
		title    string
		titleErr error
		wg       sync.WaitGroup
	)
	wg.Go(func() { title, titleErr = m.tmuxPaneTitle(ctx, session) })

	cmd := m.tmuxExec(
		ctx,
		"capture-pane", "-p",
		"-t", session,
		"-S", fmt.Sprintf("-%d", tmuxCaptureScrollbackLines),
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := procutil.Run(ctx, cmd, "tmux subprocess capacity")
	wg.Wait()
	if titleErr != nil {
		return TerminalPaneSnapshot{}, titleErr
	}
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		return TerminalPaneSnapshot{}, fmt.Errorf(
			"tmux capture-pane: %w: %s", err, msg,
		)
	}
	return TerminalPaneSnapshot{
		Title:  title,
		Output: stdout.String(),
	}, nil
}

func (m *Manager) tmuxPaneTitle(
	ctx context.Context, session string,
) (string, error) {
	cmd := m.tmuxExec(
		ctx,
		"display-message", "-p",
		"-t", session,
		"#{pane_title}",
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := procutil.Run(ctx, cmd, "tmux subprocess capacity")
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		return "", fmt.Errorf("tmux display-message: %w: %s", err, msg)
	}
	return strings.TrimSpace(stdout.String()), nil
}

func (m *Manager) newTmuxSession(
	ctx context.Context, session, cwd string,
) error {
	shell := userLoginShell(ctx)
	// The pane receives the credential-sanitized full daemon
	// environment through the env-file handoff, matching runtime shell
	// sessions: benign daemon variables stay usable in the base
	// terminal while the tmux client itself stays allowlisted.
	paneCommand, cleanupHandoff, err := localruntime.NewTmuxPaneHandoff(
		filepath.Join(filepath.Dir(m.worktreeDir), "tmux-env"),
		localruntime.SessionEnvironment(
			os.Environ(), m.currentTmuxStripEnvVars(),
		),
		[]string{shell, "-l"},
	)
	if err != nil {
		return fmt.Errorf("prepare base tmux pane environment: %w", err)
	}
	created := false
	defer func() {
		if !created {
			cleanupHandoff()
		}
	}()
	dedicatedServer := config.IsDefaultTmuxCommand(m.tmuxCmd)
	args := append([]string{
		"new-session", "-d",
		"-s", session,
		"-c", cwd,
		paneCommand,
		";",
	}, localruntime.TmuxNewSessionLifecycleOptionArgs(session, dedicatedServer)...)
	out, err := m.tmuxOutput(ctx, "tmux new-session", args...)
	if err != nil {
		return err
	}
	created = true
	windowRemainOffArgs, deadPaneKillArgs := localruntime.TmuxPostCreatePaneCleanupArgs(session, out)
	if len(windowRemainOffArgs) > 0 {
		if err := runBuiltCmd(ctx, m.tmuxExec(ctx, windowRemainOffArgs...)); err != nil &&
			!localruntime.IsTmuxTargetGone(err) {
			if killErr := m.killTmuxSession(ctx, session); killErr != nil &&
				!isTmuxKillSessionGone(killErr) {
				return fmt.Errorf(
					"configure tmux initial window lifecycle: %w; cleanup new tmux session: %w",
					err, killErr,
				)
			}
			return fmt.Errorf("configure tmux initial window lifecycle: %w", err)
		}
	}
	if err := m.setTmuxOwnerMarker(ctx, session); err != nil {
		if killErr := m.killTmuxSession(ctx, session); killErr != nil &&
			!isTmuxKillSessionGone(killErr) {
			return fmt.Errorf(
				"set tmux owner marker: %w; cleanup new tmux session: %w",
				err, killErr,
			)
		}
		return fmt.Errorf("set tmux owner marker: %w", err)
	}
	if err := m.configureTmuxSession(ctx, session); err != nil {
		if killErr := m.killTmuxSession(ctx, session); killErr != nil &&
			!isTmuxKillSessionGone(killErr) {
			return fmt.Errorf(
				"configure tmux session: %w; cleanup new tmux session: %w",
				err, killErr,
			)
		}
		return fmt.Errorf("configure tmux session: %w", err)
	}
	if m.currentHideTmuxStatus() {
		if err := m.setTmuxStatus(ctx, session, false); err != nil {
			if killErr := m.killTmuxSession(ctx, session); killErr != nil &&
				!isTmuxKillSessionGone(killErr) {
				return fmt.Errorf(
					"hide tmux status: %w; cleanup new tmux session: %w",
					err, killErr,
				)
			}
			return fmt.Errorf("hide tmux status: %w", err)
		}
	}
	if len(deadPaneKillArgs) > 0 {
		if err := runBuiltCmd(ctx, m.tmuxExec(ctx, deadPaneKillArgs...)); err != nil &&
			!localruntime.IsTmuxTargetGone(err) {
			if killErr := m.killTmuxSession(ctx, session); killErr != nil &&
				!isTmuxKillSessionGone(killErr) {
				return fmt.Errorf(
					"clean up dead tmux initial panes: %w; cleanup new tmux session: %w",
					err, killErr,
				)
			}
			return fmt.Errorf("clean up dead tmux initial panes: %w", err)
		}
	}
	return nil
}

func (m *Manager) configureTmuxSession(
	ctx context.Context,
	session string,
) error {
	graphics := m.currentTmuxGraphics()
	dedicatedServer := config.IsDefaultTmuxCommand(m.tmuxCmd)
	if dedicatedServer {
		if err := m.applyTmuxServerGraphics(ctx, graphics); err != nil {
			return err
		}
		if err := m.applyTmuxMouse(ctx); err != nil {
			return err
		}
	}
	if err := m.ApplyTmuxClipboard(ctx); err != nil {
		return err
	}
	if !graphics && !dedicatedServer {
		return nil
	}
	return m.setTmuxPassthrough(ctx, localruntime.TmuxSessionTarget(session), graphics)
}

func (m *Manager) applyTmuxServerGraphics(ctx context.Context, enabled bool) error {
	value := "off"
	if enabled {
		value = "on"
	}
	if err := runBuiltCmd(
		ctx,
		m.tmuxExec(ctx, "set-option", "-q", "-g", "allow-passthrough", value),
	); err != nil {
		return fmt.Errorf("configure global tmux passthrough: %w", err)
	}
	args := []string{
		"set-option", "-q", "-s", "terminal-features[100]",
		"xterm-256color:sixel",
	}
	if !enabled {
		args = []string{
			"set-option", "-q", "-s", "-u", "terminal-features[100]",
		}
	}
	if err := runBuiltCmd(ctx, m.tmuxExec(ctx, args...)); err != nil {
		return fmt.Errorf("configure tmux SIXEL: %w", err)
	}
	return nil
}

func (m *Manager) setTmuxPassthrough(
	ctx context.Context,
	target string,
	enabled bool,
) error {
	value := "off"
	if enabled {
		value = "on"
	}
	if err := runBuiltCmd(
		ctx,
		m.tmuxExec(
			ctx,
			"set-option", "-q", "-p", "-t", target,
			"allow-passthrough", value,
		),
	); err != nil {
		return fmt.Errorf("configure tmux passthrough: %w", err)
	}
	return nil
}

func (m *Manager) unsetTmuxPassthrough(
	ctx context.Context,
	target string,
) error {
	if err := runBuiltCmd(
		ctx,
		m.tmuxExec(
			ctx,
			"set-option", "-q", "-p", "-u", "-t", target,
			"allow-passthrough",
		),
	); err != nil {
		return fmt.Errorf("clear tmux passthrough override: %w", err)
	}
	return nil
}

const tmuxPaneListFormat = "#{pane_id}"

func (m *Manager) listTmuxPanes(
	ctx context.Context,
	session string,
) ([]string, error) {
	cmd := m.tmuxExec(
		ctx,
		"list-panes", "-s", "-t", localruntime.TmuxSessionTarget(session), "-F", tmuxPaneListFormat,
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := procutil.Run(ctx, cmd, "tmux subprocess capacity")
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		return nil, fmt.Errorf("tmux list-panes: %w: %s", err, msg)
	}
	var panes []string
	for line := range strings.SplitSeq(stdout.String(), "\n") {
		pane := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if pane != "" {
			panes = append(panes, pane)
		}
	}
	return panes, nil
}

func (m *Manager) applyTmuxSessionGraphics(
	ctx context.Context,
	session string,
	dedicatedServer bool,
) error {
	panes, err := m.listTmuxPanes(ctx, session)
	if err != nil {
		return err
	}
	var errs []error
	for _, pane := range panes {
		if dedicatedServer {
			err = m.unsetTmuxPassthrough(ctx, pane)
		} else {
			err = m.setTmuxPassthrough(ctx, pane, true)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("pane %q: %w", pane, err))
		}
	}
	return errors.Join(errs...)
}

// ApplyTmuxGraphics updates the Forge-owned tmux server and every managed pane.
// Custom commands may target a user's shared server, so Forge changes only
// panes in marked Forge sessions, and only while graphics are enabled.
func (m *Manager) ApplyTmuxGraphics(ctx context.Context) error {
	dedicatedServer := config.IsDefaultTmuxCommand(m.tmuxCmd)
	enabled := m.currentTmuxGraphics()
	if !dedicatedServer && !enabled {
		return nil
	}
	infos, err := m.listTmuxSessionInfos(ctx)
	if err != nil {
		return err
	}
	if len(infos) == 0 {
		return nil
	}
	var errs []error
	if dedicatedServer {
		if err := m.applyTmuxServerGraphics(ctx, enabled); err != nil {
			errs = append(errs, err)
		}
	}
	for _, info := range infos {
		if !dedicatedServer && info.owner != m.tmuxOwnerMarker() {
			continue
		}
		if err := m.applyTmuxSessionGraphics(ctx, info.name, dedicatedServer); err != nil {
			errs = append(errs, fmt.Errorf("session %q: %w", info.name, err))
		}
	}
	return errors.Join(errs...)
}

// ApplyTmuxSessionLifecycle enforces Forge's required per-session lifecycle
// options on retained Forge sessions so user ~/.tmux.conf defaults cannot
// redirect detached clients or leave exited panes open after a restart.
func (m *Manager) ApplyTmuxSessionLifecycle(ctx context.Context) error {
	dedicatedServer := config.IsDefaultTmuxCommand(m.tmuxCmd)
	infos, err := m.listTmuxSessionInfos(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, info := range infos {
		if !dedicatedServer && info.owner != m.tmuxOwnerMarker() {
			continue
		}
		if _, err := m.applyTmuxSessionLifecycleOptions(ctx, info.name); err != nil {
			errs = append(errs, fmt.Errorf("session %q: %w", info.name, err))
		}
	}
	return errors.Join(errs...)
}

func (m *Manager) tmuxSessionOwnedForMutation(
	ctx context.Context, session string,
) (bool, error) {
	if config.IsDefaultTmuxCommand(m.tmuxCmd) {
		return true, nil
	}
	cmd := m.tmuxExec(
		ctx,
		"show-options", "-qv", "-t", localruntime.TmuxSessionTarget(session), "@forge_owner",
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := procutil.Run(ctx, cmd, "tmux subprocess capacity"); err != nil {
		if isTmuxSessionAbsent(stderr.Bytes(), err) {
			return false, nil
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		return false, fmt.Errorf("tmux show owner: %w: %s", err, msg)
	}
	return strings.TrimSpace(stdout.String()) == m.tmuxOwnerMarker(), nil
}

func (m *Manager) tmuxOutput(
	ctx context.Context, op string, args ...string,
) ([]byte, error) {
	cmd := m.tmuxExec(ctx, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := procutil.Run(ctx, cmd, "tmux subprocess capacity"); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		return nil, fmt.Errorf("%s: %w: %s", op, err, msg)
	}
	return stdout.Bytes(), nil
}

func (m *Manager) applyTmuxSessionLifecycleOptions(
	ctx context.Context, session string,
) (bool, error) {
	dedicatedServer := config.IsDefaultTmuxCommand(m.tmuxCmd)
	if err := runBuiltCmd(
		ctx,
		m.tmuxExec(ctx, localruntime.TmuxSessionLifecycleOptionArgs(session, dedicatedServer)...),
	); err != nil {
		return false, fmt.Errorf("configure tmux session lifecycle: %w", err)
	}
	listOut, err := m.tmuxOutput(
		ctx, "list tmux session panes",
		localruntime.TmuxSessionPaneListArgs(session)...,
	)
	if err != nil {
		return false, err
	}
	windowArgs, deadPaneKillArgs := localruntime.TmuxPostCreatePaneCleanupArgs(session, listOut)
	if len(windowArgs) > 0 {
		if err := runBuiltCmd(ctx, m.tmuxExec(ctx, windowArgs...)); err != nil &&
			!localruntime.IsTmuxTargetGone(err) {
			return false, fmt.Errorf("configure tmux window lifecycle: %w", err)
		}
	}
	if len(deadPaneKillArgs) > 0 {
		if err := runBuiltCmd(ctx, m.tmuxExec(ctx, deadPaneKillArgs...)); err != nil &&
			!localruntime.IsTmuxTargetGone(err) {
			return false, fmt.Errorf("clean up dead tmux session panes: %w", err)
		}
		return true, nil
	}
	return false, nil
}

// ApplyTmuxClipboard repairs drag copies for retained Forge sessions. Only the
// dedicated server enables application OSC 52 forwarding.
func (m *Manager) ApplyTmuxClipboard(ctx context.Context) error {
	sessions, err := m.listTmuxSessions(ctx)
	if err != nil {
		return err
	}
	if len(sessions) == 0 {
		return nil
	}
	if err := runBuiltCmd(ctx, m.tmuxExec(ctx, localruntime.TmuxClipboardArgs(m.tmuxCmd, config.IsDefaultTmuxCommand(m.tmuxCmd))...)); err != nil {
		return fmt.Errorf("configure tmux clipboard: %w", err)
	}
	return nil
}

// ApplyTmuxMouse updates a running Forge-owned tmux server. Custom commands
// may target a user's shared server, so Forge never changes their global
// options. A missing dedicated server has no state to update.
func (m *Manager) ApplyTmuxMouse(ctx context.Context) error {
	if !config.IsDefaultTmuxCommand(m.tmuxCmd) {
		return nil
	}
	sessions, err := m.listTmuxSessions(ctx)
	if err != nil {
		return err
	}
	if len(sessions) == 0 {
		return nil
	}
	return m.applyTmuxMouse(ctx)
}

func (m *Manager) applyTmuxMouse(ctx context.Context) error {
	value := "off"
	if m.currentTmuxMouse() {
		value = "on"
	}
	if err := runBuiltCmd(
		ctx,
		m.tmuxExec(ctx, "set-option", "-q", "-g", "mouse", value),
	); err != nil {
		return fmt.Errorf("configure tmux mouse: %w", err)
	}
	return nil
}

func (m *Manager) setTmuxOwnerMarker(
	ctx context.Context, session string,
) error {
	return runBuiltCmd(
		ctx,
		m.tmuxExec(
			ctx,
			"set-option", "-t", localruntime.TmuxSessionTarget(session),
			"@forge_owner", m.tmuxOwnerMarker(),
		),
	)
}

func (m *Manager) setTmuxStatus(
	ctx context.Context,
	session string,
	enabled bool,
) error {
	value := "off"
	if enabled {
		value = "on"
	}
	return runBuiltCmd(
		ctx,
		m.tmuxExec(ctx, "set-option", "-q", "-t", localruntime.TmuxSessionTarget(session), "status", value),
	)
}

// tmuxSessionExists runs `tmux has-session` and distinguishes a
// genuine "session absent" signal from a wrapper/binary failure.
// tmux reports session-absent by exiting 1 with one of these
// well-known stderr messages:
//
//	can't find session: <name>
//	no server running on <socket>
//	server exited unexpectedly
//
// The last one means the server, which exits with its last session,
// dropped this check while it was exiting.
//
// Stdout and stderr are captured separately so a wrapper that
// happens to emit those phrases on stdout for unrelated reasons
// cannot masquerade as session-absent. Any other failure — missing
// binary (non-ExitError), wrapper exit codes other than 1, or
// exit-1 without the canonical stderr — propagates so
// misconfiguration surfaces instead of silently falling through to
// new-session through the same broken wrapper.
func (m *Manager) tmuxSessionExists(
	ctx context.Context, session string,
) (bool, error) {
	// "=" asks for this exact name: tmux otherwise also accepts a session
	// whose name merely starts with it, such as a workspace agent's session
	// for a missing base terminal.
	cmd := m.tmuxExec(ctx, "has-session", "-t", "="+session)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := procutil.Run(ctx, cmd, "tmux subprocess capacity")
	if err == nil {
		return true, nil
	}
	if isTmuxSessionAbsent(stderr.Bytes(), err) {
		return false, nil
	}
	msg := strings.TrimSpace(stderr.String())
	if msg == "" {
		msg = strings.TrimSpace(stdout.String())
	}
	return false, fmt.Errorf("%w: %s", err, msg)
}

// isTmuxSessionAbsent reports whether a has-session failure is
// tmux's documented "session does not exist" signal. Must be both
// exit code 1 AND one of tmux's specific stderr phrases. Plain
// exit 1 is a common generic wrapper/shell failure code, and
// stdout content is not load-bearing — a wrapper could emit
// anything there for unrelated reasons.
func isTmuxSessionAbsent(stderr []byte, err error) bool {
	exitErr, ok := errors.AsType[*exec.ExitError](err)
	if !ok || exitErr.ExitCode() != 1 {
		return false
	}
	msg := string(stderr)
	return strings.Contains(msg, "can't find session") ||
		strings.Contains(msg, "no such session") ||
		strings.Contains(msg, "no current target") ||
		strings.Contains(msg, "no server running") ||
		strings.Contains(msg, "server exited unexpectedly") ||
		(strings.Contains(msg, "error connecting to") &&
			strings.Contains(msg, "No such file or directory"))
}

func isTmuxKillSessionGone(err error) bool {
	if err == nil {
		return true
	}
	return localruntime.IsTmuxKillSessionGone([]byte(err.Error()), err)
}

// killTmuxSession kills a tmux session via the manager's prefix.
// Errors are returned rather than logged — callers decide whether
// to ignore them (Delete ignores; tests assert).
func (m *Manager) killTmuxSession(
	ctx context.Context, session string,
) error {
	return runBuiltCmd(
		ctx, m.tmuxExec(ctx, "kill-session", "-t", "="+session),
	)
}

// userLoginShell resolves the current user's login shell from
// the OS user database (passwd), falling back to $SHELL, then
// /bin/sh. It skips a shell that is no longer executable: $SHELL is
// fixed when the daemon starts, and a base terminal launched with a
// shell removed since (as a system profile switch can do) exits at
// once and takes its tmux session with it.
func userLoginShell(ctx context.Context) string {
	var passwdShell string
	if u, err := user.Current(); err == nil && u.Username != "" {
		passwdShell = lookupPasswdShell(ctx, u.Username)
	}
	for _, shell := range []string{passwdShell, os.Getenv("SHELL")} {
		if shell == "" {
			continue
		}
		path, err := exec.LookPath(shell)
		if err == nil {
			return path
		}
		slog.Warn("skip unusable login shell for base terminal", "shell", shell, "err", err)
	}
	return "/bin/sh"
}

func lookupPasswdShell(ctx context.Context, username string) string {
	// getent covers Linux; macOS has no getent and keeps users out of
	// /etc/passwd, but its id -P prints the passwd line.
	for _, args := range [][]string{
		{"getent", "passwd", username},
		{"id", "-P", username},
	} {
		cmd := procutil.CommandContext(ctx, args[0], args[1:]...)
		out, err := procutil.Output(
			ctx, cmd, "shell lookup subprocess capacity",
		)
		if err == nil {
			return shellFromPasswdLine(string(out))
		}
	}
	// Fallback: read /etc/passwd directly with exact field match
	// (no grep — avoids regex injection from metacharacters in
	// usernames).
	data, err := os.ReadFile("/etc/passwd")
	if err != nil {
		return ""
	}
	prefix := username + ":"
	for line := range strings.SplitSeq(string(data), "\n") {
		if strings.HasPrefix(line, prefix) {
			return shellFromPasswdLine(line)
		}
	}
	return ""
}

func shellFromPasswdLine(line string) string {
	line = strings.TrimSpace(line)
	fields := strings.Split(line, ":")
	if len(fields) < 7 {
		return ""
	}
	shell := strings.TrimSpace(fields[len(fields)-1])
	if shell == "" || shell == "/usr/bin/false" ||
		shell == "/bin/false" || shell == "/sbin/nologin" {
		return ""
	}
	return shell
}

// runGitWithoutHooks executes a git mutation in dir and returns combined
// output on error. Internal workspace setup and cleanup paths must not run
// repo-local hooks from user-owned worktree bases; user-triggered foreground
// actions such as branch push/pull may call worktreegit.CombinedOutput directly when
// hooks are expected to run.
func runGitWithoutHooks(ctx context.Context, dir string, args ...string) error {
	_, err := worktreegit.CombinedOutput(ctx, dir, gitArgsWithoutHooks(args...)...)
	return err
}

func gitArgsWithoutHooks(args ...string) []string {
	gitArgs := make([]string, 0, len(args)+2)
	gitArgs = append(gitArgs, "-c", "core.hooksPath=/dev/null")
	return append(gitArgs, args...)
}

func (m *Manager) fetchWorkspaceBase(
	ctx context.Context,
	dir, platformName, platformHost, owner, name string,
	remote string,
	requireRemoteHead bool,
	managedClone bool,
) error {
	if remote == "" {
		return nil
	}
	run := runGitWithoutHooks
	if m.clones != nil {
		run = func(ctx context.Context, dir string, args ...string) error {
			out, err := m.clones.RunGitForRepoRemote(
				ctx, platformName, platformHost, owner, name, remote, dir, args...,
			)
			if err != nil {
				return fmt.Errorf(
					"%w: %s", err, strings.TrimSpace(string(out)),
				)
			}
			return nil
		}
	}
	if managedClone {
		run = workspaceFetchRecovery(run, dir)
	}
	return fetchWorkspaceBaseWithGit(ctx, run, dir, remote, requireRemoteHead)
}

// workspaceFetchRecovery runs inside the managed clone's repository lock.
func workspaceFetchRecovery(run func(context.Context, string, ...string) error, commonDir string) func(context.Context, string, ...string) error {
	return func(ctx context.Context, dir string, args ...string) error {
		_, err := gitclone.WithFetchLockRecoveryLocked(ctx, commonDir, func(fetchCtx context.Context) ([]byte, error) {
			return nil, run(fetchCtx, dir, args...)
		})
		return err
	}
}

// RefreshWorkspaceMergeRequestHeadRef re-fetches the merge-request head ref
// of a ready pull-request workspace into its repository, under the
// repository lock. The worktree must pass the same provenance checks and
// origin retargeting that gate reuse, so a checkout kenn-forge does not own
// is never fetched into and a renamed repository still authenticates.
func (m *Manager) RefreshWorkspaceMergeRequestHeadRef(
	ctx context.Context, ws *Workspace,
) error {
	if ws == nil || ws.ItemType != db.WorkspaceItemTypePullRequest {
		return errors.New("merge request head refresh requires a pull-request workspace")
	}
	launchSpec, err := m.RequireWorkspaceLaunchSpec(ctx, ws)
	if err != nil {
		return err
	}
	if launchSpec != nil && m.requireProviderCredential {
		ctx = gitclone.WithRequiredCredential(ctx)
	}
	commonDir, err := worktreegit.CommonDir(ctx, ws.WorktreePath)
	if err != nil {
		return fmt.Errorf("inspect workspace worktree: %w", err)
	}
	prov, err := m.existingWorkspaceWorktreeProvenance(ctx, commonDir, ws)
	if err != nil {
		return err
	}
	if !prov.reusable {
		return errors.New("workspace worktree is not owned by kenn-forge")
	}
	return m.withRepoLockForGitDir(ctx, commonDir, func(*worktree.Scope) error {
		if err := m.revalidateExistingWorkspaceWorktree(
			ctx, commonDir, prov.localBase, ws,
		); err != nil {
			return err
		}
		return m.withCurrentManagedCloneOrigin(
			ctx, commonDir, prov.localBase, ws, launchSpec, func() error {
				return m.fetchWorkspaceMergeRequestHeadRef(
					ctx, commonDir, prov.remote, ws, launchSpec, !prov.localBase,
				)
			},
		)
	})
}

func (m *Manager) fetchWorkspaceMergeRequestHeadRef(
	ctx context.Context,
	dir string,
	remote string,
	ws *Workspace,
	launchSpec *WorkspaceLaunchSpec,
	managedClone bool,
) error {
	run := runGitWithoutHooks
	runFork := run
	if m.clones != nil {
		run = func(ctx context.Context, dir string, args ...string) error {
			out, err := m.clones.RunGitForRepoRemote(
				ctx, ws.Platform, ws.PlatformHost, ws.RepoOwner, ws.RepoName,
				remote, dir, args...,
			)
			if err != nil {
				return fmt.Errorf(
					"%w: %s", err, strings.TrimSpace(string(out)),
				)
			}
			return nil
		}
		runFork = func(ctx context.Context, dir string, args ...string) error {
			out, err := m.clones.RunGitForRemote(
				ctx, ws.Platform, ws.PlatformHost,
				launchSpec.Pull.HeadRepoCloneURL, dir, args...,
			)
			if err != nil {
				return fmt.Errorf(
					"%w: %s", err, strings.TrimSpace(string(out)),
				)
			}
			return nil
		}
	}
	if managedClone {
		run = workspaceFetchRecovery(run, dir)
		runFork = workspaceFetchRecovery(runFork, dir)
	}
	return fetchWorkspaceMergeRequestHeadRefWithGit(
		ctx, run, runFork, dir, remote, ws, launchSpec,
	)
}

func fetchWorkspaceMergeRequestHeadRefWithGit(
	ctx context.Context,
	runBase func(context.Context, string, ...string) error,
	runFork func(context.Context, string, ...string) error,
	dir string,
	remote string,
	ws *Workspace,
	launchSpec *WorkspaceLaunchSpec,
) error {
	if launchSpec == nil || launchSpec.Pull == nil {
		return errors.New("pull-request launch specification is required for head fetch")
	}
	targetRef := workspaceMergeRequestHeadRef(ws)
	if ws.Platform == string(platform.KindBitbucket) {
		// Bitbucket Cloud exposes source branches, not synthetic pull refs.
		// Store the fetched branch in our local pull ref for workspace consumers.
		args := gitArgsWithoutHooks("fetch", "--no-tags", "--recurse-submodules=no")
		refspec := "+refs/heads/" + launchSpec.Pull.HeadBranch + ":" + targetRef
		switch launchSpec.Pull.HeadRepoKind {
		case "same_repo":
			return runBase(ctx, dir, append(args, remote, refspec)...)
		case "fork":
			return runFork(ctx, dir, append(args, launchSpec.Pull.HeadRepoCloneURL, refspec)...)
		default:
			return errors.New("pull-request head repository identity is unavailable")
		}
	}
	switch launchSpec.Pull.HeadRepoKind {
	case "same_repo":
		return runBase(
			ctx, dir, gitArgsWithoutHooks(
				"fetch", "--no-tags", "--recurse-submodules=no",
				remote, "+"+targetRef+":"+targetRef,
			)...,
		)
	case "fork":
		// Provider-owned pull refs survive branch and fork deletion. Prefer the
		// base repository's synthetic ref, then fall back to the live fork.
		if err := runBase(
			ctx, dir, gitArgsWithoutHooks(
				"fetch", "--no-tags", "--recurse-submodules=no",
				remote, "+"+targetRef+":"+targetRef,
			)...,
		); err == nil {
			return nil
		}
		return runFork(
			ctx, dir, gitArgsWithoutHooks(
				"fetch", "--no-tags", "--recurse-submodules=no",
				launchSpec.Pull.HeadRepoCloneURL,
				"+refs/heads/"+launchSpec.Pull.HeadBranch+":"+targetRef,
			)...,
		)
	case "unknown":
		return errors.New("pull-request head repository identity is unavailable")
	default:
		return errors.New("pull-request head repository classification is invalid")
	}
}

func fetchWorkspaceBaseWithGit(
	ctx context.Context,
	run func(context.Context, string, ...string) error,
	dir string,
	remote string,
	requireRemoteHead bool,
) error {
	// The clones-backed run bypasses runGitWithoutHooks, so hook
	// suppression must be applied here as well; on the runGitWithoutHooks
	// path the flag is duplicated, which git tolerates.
	runWithoutHooks := func(ctx context.Context, dir string, args ...string) error {
		return run(ctx, dir, gitArgsWithoutHooks(args...)...)
	}
	if err := runWithoutHooks(
		ctx, dir,
		"fetch", "--prune", "--no-tags", "--recurse-submodules=no",
		"--negotiation-tip="+remoteTrackingGlob(remote), remote,
		remoteBaseFetchRefspec(remote),
	); err != nil {
		return fmt.Errorf("fetch configured worktree base: %w", err)
	}
	if err := refreshWorkspaceBaseRemoteHeadWithGit(
		ctx, runWithoutHooks, dir, remote,
	); err != nil {
		if !requireRemoteHead {
			return nil
		}
		return err
	}
	return nil
}

func (m *Manager) syncWorkspaceBaseBranch(
	ctx context.Context, scope *worktree.Scope, dir, remote string, ws *Workspace, managedClone bool,
) (err error) {
	ctx, span := workspaceTracer.Start(ctx, "workspace.sync_base_branch")
	defer func() { tracing.EndSpan(span, err) }()
	if ws == nil || ws.ItemType != db.WorkspaceItemTypePullRequest ||
		ws.Platform == "" || ws.PlatformHost == "" ||
		ws.RepoOwner == "" || ws.RepoName == "" {
		return nil
	}
	if err := m.verifyWorkspaceRepository(ctx, ws); err != nil {
		return err
	}
	repo, err := m.workspaceRepo(
		ctx, ws.Platform, ws.PlatformHost, ws.RepoOwner, ws.RepoName,
	)
	if err != nil {
		return fmt.Errorf("look up workspace repo for base branch sync: %w", err)
	}
	if repo == nil {
		return nil
	}
	mr, err := m.db.GetMergeRequestByRepoIDAndNumber(
		ctx, repo.ID, ws.ItemNumber,
	)
	if err != nil {
		return fmt.Errorf("look up workspace merge request for base branch sync: %w", err)
	}
	if mr == nil || strings.TrimSpace(mr.BaseBranch) == "" {
		return nil
	}
	return scope.SyncBase(ctx, worktree.BaseSyncRequest{Branch: strings.TrimSpace(mr.BaseBranch), SourceRef: remoteTrackingRef(remote, strings.TrimSpace(mr.BaseBranch)), BackupPrefix: "refs/kenn-forge/base-backups/", Managed: managedClone})
}

func refreshWorkspaceBaseRemoteHeadWithGit(
	ctx context.Context,
	run func(context.Context, string, ...string) error,
	dir, remote string,
) error {
	setHeadErr := run(ctx, dir, "remote", "set-head", remote, "-a")
	if setHeadErr == nil {
		return nil
	}
	if remoteHeadRefReady(ctx, dir, remote) {
		return nil
	}
	for _, branch := range []string{"main", "master"} {
		ref := remoteTrackingRef(remote, branch)
		if gitRefExists(ctx, dir, ref) {
			if err := run(
				ctx, dir, "symbolic-ref",
				remoteTrackingRef(remote, "HEAD"), ref,
			); err != nil {
				return fmt.Errorf(
					"set configured worktree base %s/HEAD: %w", remote, err,
				)
			}
			return nil
		}
	}
	return fmt.Errorf(
		"refresh configured worktree base %s/HEAD: %w", remote, setHeadErr,
	)
}

func remoteHeadRefReady(ctx context.Context, dir, remote string) bool {
	out, err := worktreegit.UncappedOutput(
		ctx, dir, "symbolic-ref", "--quiet", remoteTrackingRef(remote, "HEAD"),
	)
	if err != nil {
		return false
	}
	return gitRefExists(ctx, dir, strings.TrimSpace(out))
}

func gitRefExists(ctx context.Context, dir, ref string) bool {
	cmd := worktreegit.Command(
		ctx, dir, "show-ref", "--verify", "--quiet", ref,
	)
	err := cmd.Run()
	return err == nil
}

// runBuiltCmd runs a pre-built exec.Cmd and wraps any failure with
// the combined output. Used for tmux invocations whose *exec.Cmd is
// assembled by tmuxExec so argv[0] access stays inside that helper.
func runBuiltCmd(ctx context.Context, cmd *exec.Cmd) error {
	out, err := procutil.CombinedOutput(
		ctx, cmd, "tmux subprocess capacity",
	)
	if err != nil {
		return fmt.Errorf(
			"%w: %s", err, strings.TrimSpace(string(out)),
		)
	}
	return nil
}

// dirtyFiles returns the list of uncommitted files in a worktree.
// showHidden also lists untracked files and submodule changes that the
// repository's settings keep out of everyday status output.
func dirtyFiles(
	ctx context.Context, worktreePath string, showHidden bool,
) ([]string, error) {
	args := []string{"-C", worktreePath, "status", "--porcelain=v1", "-z"}
	if showHidden {
		// Git passes -c, but not --untracked-files, on to submodules.
		args = []string{
			"-C", worktreePath, "-c", "status.showUntrackedFiles=normal",
			"status", "--porcelain=v1", "-z", "--ignore-submodules=none",
		}
	}
	cmd := worktreegit.Command(ctx, "", args...)
	out, err := procutil.Output(
		ctx, cmd, "git subprocess capacity",
	)
	if err != nil {
		return nil, err
	}
	// Each record is "XY path\0". X or Y is a space for changes on one
	// side only, so records must not be trimmed. Renames and copies are
	// followed by a second record that holds the source path.
	var files []string
	records := strings.Split(string(out), "\x00")
	for i := 0; i < len(records); i++ {
		record := records[i]
		if len(record) < 4 {
			continue
		}
		files = append(files, record[3:])
		if record[0] == 'R' || record[0] == 'C' ||
			record[1] == 'R' || record[1] == 'C' {
			i++
		}
	}
	return files, nil
}

func (m *Manager) setErrorWithContext(
	ctx context.Context, id string, origErr error,
) {
	msg := origErr.Error()
	if err := m.updateWorkspaceStatusWithContext(
		ctx, id, "error", &msg,
	); err != nil {
		slog.Error("failed to set workspace error status",
			"workspace_id", id, "err", err)
	}
}

func (m *Manager) recordSetupEvent(
	ctx context.Context,
	workspaceID, stage, outcome, message string,
) {
	persistCtx, cancel := m.persistenceContext(ctx)
	defer cancel()
	m.recordSetupEventWithContext(
		persistCtx, workspaceID, stage, outcome, message,
	)
}

func (m *Manager) recordSetupEventWithContext(
	ctx context.Context,
	workspaceID, stage, outcome, message string,
) {
	err := m.db.InsertWorkspaceSetupEvent(
		ctx,
		&db.WorkspaceSetupEvent{
			WorkspaceID: workspaceID,
			Stage:       stage,
			Outcome:     outcome,
			Message:     message,
		},
	)
	if err != nil {
		slog.Warn("workspace setup audit insert failed",
			"workspace_id", workspaceID,
			"stage", stage,
			"outcome", outcome,
			"err", err,
		)
	}
}

func (m *Manager) failSetup(
	ctx context.Context,
	workspaceID, stage string, origErr error,
) error {
	wrapped := wrapWorkspaceSetupError(stage, origErr)
	persistCtx, cancel := m.persistenceContext(ctx)
	defer cancel()
	m.recordSetupEventWithContext(
		persistCtx, workspaceID, stage, "failure", wrapped.Error(),
	)
	slog.Error("workspace setup failed",
		"workspace_id", workspaceID,
		"stage", stage,
		"err", wrapped,
	)
	m.setErrorWithContext(persistCtx, workspaceID, wrapped)
	return wrapped
}

// rexSetupError marks a base terminal failure that came from Rex, so setup
// does not report it as a tmux failure.
type rexSetupError struct{ error }

func (e rexSetupError) Unwrap() error { return e.error }

func wrapWorkspaceSetupError(stage string, err error) error {
	if _, ok := errors.AsType[rexSetupError](err); ok {
		return fmt.Errorf("start Rex shell: %w", err)
	}
	if procutil.IsResourceExhausted(err) {
		switch stage {
		case workspaceSetupStageClone:
			return fmt.Errorf(
				"ensure clone: host process limit reached while starting git or helper processes: %w",
				err,
			)
		case workspaceSetupStageWorktree:
			return fmt.Errorf(
				"add git worktree: host process limit reached while starting git or helper processes: %w",
				err,
			)
		case workspaceSetupStageTmuxSession:
			return fmt.Errorf(
				"tmux new-session: host process limit reached while starting tmux or shell: %w",
				err,
			)
		}
	}
	switch stage {
	case workspaceSetupStageClone:
		return fmt.Errorf("ensure clone: %w", err)
	case workspaceSetupStageWorktree:
		return fmt.Errorf("add git worktree: %w", err)
	case workspaceSetupStageTmuxSession:
		return fmt.Errorf("tmux new-session: %w", err)
	default:
		return err
	}
}

// rollbackWorktree removes a partially created worktree and its
// branch under the per-repo lock.
func (m *Manager) rollbackWorktree(
	ctx context.Context, cloneDir string, ws *Workspace,
	branch string,
) {
	cleanupCtx, cancel := cleanupContext(ctx)
	defer cancel()
	err := m.withRepoLockForGitDir(cleanupCtx, cloneDir, func(scope *worktree.Scope) error {
		result, err := scope.Remove(cleanupCtx, worktree.RemovalRequest{
			Path: ws.WorktreePath, Force: true, Authority: worktree.MatchingIdentity,
			Identity: workspaceIdentity(ws), Branches: workspaceRemovalBranches(ws, branch),
		})
		if err != nil {
			slog.Warn("rollback: worktree cleanup incomplete", "workspace_id", ws.ID, "path", ws.WorktreePath, "registration_removed", result.RegistrationRemoved, "err", err)
		}
		return nil
	})
	if err != nil {
		slog.Warn("rollback: acquire worktree lock failed",
			"path", cloneDir, "err", err)
	}
}

func gitCloneDirReady(cloneDir string) (bool, error) {
	_, err := os.Stat(filepath.Join(cloneDir, "HEAD"))
	if err == nil {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, fmt.Errorf("stat git clone dir: %w", err)
}

func isUniqueConstraintError(err error) bool {
	type sqliteCoder interface {
		error
		Code() int
	}
	coder, ok := errors.AsType[sqliteCoder](err)
	if !ok {
		return false
	}
	const sqliteConstraintUnique = 2067
	return coder.Code() == sqliteConstraintUnique
}

func workspaceBranchCandidates(
	ws *Workspace, managedBranch string,
) []string {
	if managedBranch == workspaceBranchUnknown {
		if workspaceUsesOriginHead(ws) {
			// Trust the persisted branch. The bare-form fallback
			// only applies when GitHeadRef is empty (pre-feature
			// workspaces); a slug-style workspace's bare-form
			// branch may be a user-owned local branch that
			// kenn-forge never created, so cleanup must not delete
			// it as a candidate.
			if ws.GitHeadRef != "" {
				return []string{ws.GitHeadRef}
			}
			if ws.ItemType == db.WorkspaceItemTypeKataTask {
				return nil
			}
			return []string{issueWorkspaceBranch(ws.ItemNumber)}
		}
		return []string{syntheticPRWorktreeBranch(ws.ItemNumber)}
	}
	if managedBranch == "" {
		return nil
	}
	return []string{managedBranch}
}

func (m *Manager) persistenceContext(
	ctx context.Context,
) (context.Context, context.CancelFunc) {
	return boundedDetachedContext(ctx, workspacePersistTimeout)
}

func cleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return boundedDetachedContext(ctx, workspaceCleanupTimeout)
}

func boundedDetachedContext(
	ctx context.Context, timeout time.Duration,
) (context.Context, context.CancelFunc) {
	base := context.WithoutCancel(ctx)
	if deadline, ok := ctx.Deadline(); ok {
		if time.Until(deadline) <= timeout {
			return context.WithDeadline(base, deadline)
		}
	}
	return context.WithTimeout(base, timeout)
}

func (m *Manager) updateWorkspaceStatus(
	ctx context.Context, id, status string, errMsg *string,
) error {
	persistCtx, cancel := m.persistenceContext(ctx)
	defer cancel()
	return m.updateWorkspaceStatusWithContext(
		persistCtx, id, status, errMsg,
	)
}

func (m *Manager) updateWorkspaceStatusWithContext(
	ctx context.Context, id, status string, errMsg *string,
) error {
	if status == "ready" {
		unlock, err := m.terminalLocks.acquire(ctx, id)
		if err != nil {
			return err
		}
		defer unlock()
	}
	return m.db.UpdateWorkspaceStatus(
		ctx, id, status, errMsg,
	)
}

func (m *Manager) updateWorkspaceBranch(
	ctx context.Context, id, branch string,
) error {
	persistCtx, cancel := m.persistenceContext(ctx)
	defer cancel()
	return m.db.UpdateWorkspaceBranch(
		persistCtx, id, branch,
	)
}

func (m *Manager) completeRecoveredWorkspaceSetup(
	ctx context.Context, id, branch string,
) error {
	persistCtx, cancel := m.persistenceContext(ctx)
	defer cancel()
	unlock, err := m.terminalLocks.acquire(persistCtx, id)
	if err != nil {
		return err
	}
	defer unlock()
	return m.db.CompleteRecoveredWorkspaceSetup(persistCtx, id, branch)
}

func canonicalWorktreeListPath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	current := abs
	var suffix []string
	for {
		if evaluated, err := filepath.EvalSymlinks(current); err == nil {
			return filepath.Join(append([]string{evaluated}, suffix...)...), nil
		}
		parent := filepath.Dir(current)
		if parent == current {
			return abs, nil
		}
		suffix = append([]string{filepath.Base(current)}, suffix...)
		current = parent
	}
}

func localBranchExists(
	ctx context.Context, dir, branch string,
) (bool, error) {
	cmd := worktreegit.Command(
		ctx,
		dir,
		"show-ref",
		"--verify",
		"--quiet",
		"refs/heads/"+branch,
	)
	err := procutil.Run(ctx, cmd, "git subprocess capacity")
	if err == nil {
		return true, nil
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok && exitErr.ExitCode() == 1 {
		return false, nil
	}
	return false, err
}

func localBranchCheckedOut(
	ctx context.Context, dir, branch string,
) (bool, error) {
	out, err := worktreegit.CombinedOutput(
		ctx, dir, "worktree", "list", "--porcelain",
	)
	if err != nil {
		return false, err
	}
	want := "refs/heads/" + branch
	for line := range strings.SplitSeq(out, "\n") {
		got, ok := strings.CutPrefix(line, "branch ")
		if ok && strings.TrimSpace(got) == want {
			return true, nil
		}
	}
	return false, nil
}

func (m *Manager) nextAvailableBranchName(ctx context.Context, dir, branch string) (string, error) {
	result, err := m.selectWorkspaceBranch(ctx, dir, worktree.BranchNameRequest{Branch: branch, Suffixes: numberedBranchSuffixes()})
	return result.Branch, err
}

// numberedBranchSuffixes are the -2 through -999 suffixes Forge tries when a
// branch name is taken.
func numberedBranchSuffixes() []string {
	suffixes := make([]string, 998)
	for i := range suffixes {
		suffixes[i] = strconv.Itoa(i + 2)
	}
	return suffixes
}

func (m *Manager) nextAvailableAdHocBranchName(ctx context.Context, dir, branch, workspaceID string, startAttempt int) (string, int, error) {
	suffixes := make([]string, 1000)
	for i := range suffixes {
		suffixes[i] = adHocBranchHash(workspaceID, i)
	}
	result, err := m.selectWorkspaceBranch(ctx, dir, worktree.BranchNameRequest{Branch: branch, Suffixes: suffixes, Start: startAttempt})
	if err != nil {
		return "", startAttempt, err
	}
	return result.Branch, result.Next, nil
}

func (m *Manager) selectWorkspaceBranch(ctx context.Context, dir string, req worktree.BranchNameRequest) (worktree.BranchNameResult, error) {
	common, err := worktreegit.CommonDir(ctx, dir)
	if err != nil {
		return worktree.BranchNameResult{}, err
	}
	repo, err := m.openRepositoryWorktrees(ctx, common)
	if err != nil {
		return worktree.BranchNameResult{}, err
	}
	return repo.SelectBranchName(ctx, req)
}

func adHocBranchHash(workspaceID string, attempt int) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%s:%d", workspaceID, attempt))
	return hex.EncodeToString(sum[:2])
}
