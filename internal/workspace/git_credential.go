package workspace

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/kballard/go-shellquote"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/gitclone"
	"go.kenn.io/forge/internal/workspace/worktreegit"
	"go.kenn.io/kwt/worktree"
)

// ErrGitCredentialNotServed means Forge holds no credential it may hand to
// Git for this request.
var ErrGitCredentialNotServed = errors.New("forge serves no git credential for this request")

// gitCredentialMarker identifies Forge's own helper line, so rewriting it
// keeps every other helper at the same key.
const gitCredentialMarker = " git-credential --workspace "

// gitCredentialPostBuffer is 100 MiB.
const gitCredentialPostBuffer = "104857600"

// SetGitCredentialHelper makes workspaces for same-repository pull requests
// ask this Forge for a token when the user's other Git sign-ins give none.
// dataDir is this Forge's resolved data directory: the helper runs inside the
// worktree, where a relative data_dir would point elsewhere.
func (m *Manager) SetGitCredentialHelper(executable, configPath, dataDir string) {
	m.gitCredentialCommand = []string{executable, configPath, dataDir}
}

// gitCredentialRemote returns the URL ws's worktree pushes to when Forge may
// answer Git's credential request for it. A fork's workspace never qualifies,
// nor does one built from the user's own checkout: Forge's setting there would
// fail the checks that retry and PR refresh run on that checkout.
func (m *Manager) gitCredentialRemote(
	ctx context.Context, ws *Workspace, dir string,
) (remoteURL *url.URL, commonDir string, err error) {
	if ws.ExternalWorktree || ws.ProjectID != "" ||
		ws.ItemType != db.WorkspaceItemTypePullRequest || workspaceFollowsPullHeadRef(ws) {
		return nil, "", ErrGitCredentialNotServed
	}
	commonDir, err = worktreegit.CommonDir(ctx, dir)
	if err != nil {
		return nil, "", err
	}
	managed, err := m.existingWorktreeUsesManagedClone(ctx, commonDir, ws)
	if err != nil {
		return nil, "", err
	}
	if !managed {
		return nil, "", ErrGitCredentialNotServed
	}
	remote := "origin"
	upstream, err := worktreegit.CurrentUpstream(ctx, dir)
	switch {
	case err == nil:
		remote = upstream.Remote
	case !errors.Is(err, worktreegit.ErrNoUpstream):
		return nil, "", err
	}
	remoteURL, err = m.clones.PushRemoteURL(
		ctx, ws.Platform, ws.PlatformHost, ws.RepoOwner, ws.RepoName, remote, dir,
	)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %w", ErrGitCredentialNotServed, err)
	}
	return remoteURL, commonDir, nil
}

// configureGitCredentialHelper records Forge's helper in the worktree's own
// Git settings, scoped to its push URL. The settings hold no token.
func (m *Manager) configureGitCredentialHelper(
	ctx context.Context, ws *Workspace, dir string,
) error {
	if len(m.gitCredentialCommand) == 0 {
		return nil
	}
	remoteURL, commonDir, err := m.gitCredentialRemote(ctx, ws, dir)
	if errors.Is(err, ErrGitCredentialNotServed) {
		return nil
	}
	if err != nil {
		return err
	}
	helper := "!KENN_FORGE_DATA_DIR=" + shellquote.Join(m.gitCredentialCommand[2]) + " " +
		shellquote.Join(m.gitCredentialCommand[0]) + gitCredentialMarker +
		shellquote.Join(ws.ID, "--config", m.gitCredentialCommand[1])
	return m.withRepoLockForGitDir(ctx, commonDir, func(*worktree.Scope) error {
		if err := enableWorktreeConfig(ctx, commonDir); err != nil {
			return err
		}
		if _, err := worktreegit.CombinedOutput(
			ctx, dir, "config", "--worktree", "--replace-all",
			"credential."+remoteURL.String()+".helper", helper, gitCredentialMarker,
		); err != nil {
			return fmt.Errorf("configure workspace git credential helper: %w", err)
		}
		// Past its post buffer, 1 MiB by default, Git streams a push that it
		// cannot resend after a 401, so the helper's answer never gets used.
		if _, err := worktreegit.CombinedOutput(
			ctx, dir, "config", "--worktree",
			"http."+remoteURL.String()+".postBuffer", gitCredentialPostBuffer,
		); err != nil {
			return fmt.Errorf("configure workspace git post buffer: %w", err)
		}
		return nil
	})
}

// GitCredential answers Git's request from a workspace for the given protocol
// and host, with the credential Forge's own push would use.
func (m *Manager) GitCredential(
	ctx context.Context, workspaceID, protocol, host string,
) (username, password string, err error) {
	// The same launch specification check Push branch passes.
	ws, _, err := m.validateBranchSyncLaunchSpec(ctx, workspaceID)
	if err != nil {
		return "", "", err
	}
	if ws == nil {
		return "", "", ErrWorkspaceNotFound
	}
	remoteURL, _, err := m.gitCredentialRemote(ctx, ws, ws.WorktreePath)
	if err != nil {
		return "", "", err
	}
	if protocol != remoteURL.Scheme || !strings.EqualFold(host, remoteURL.Host) {
		return "", "", ErrGitCredentialNotServed
	}
	username, password, err = m.clones.PushCredential(
		ctx, ws.Platform, ws.PlatformHost, ws.RepoOwner, ws.RepoName,
	)
	if errors.Is(err, gitclone.ErrCredentialUnavailable) {
		return "", "", fmt.Errorf("%w: %w", ErrGitCredentialNotServed, err)
	}
	return username, password, err
}
