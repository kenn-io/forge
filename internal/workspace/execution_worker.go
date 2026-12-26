package workspace

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/kballard/go-shellquote"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/devbox"
	"go.kenn.io/forge/internal/procutil"
	"go.kenn.io/forge/internal/workspace/worktreegit"
	managed "go.kenn.io/kit/git/managed"
	"go.kenn.io/kwt/worktree"
)

var ErrExecutionIdentity = errors.New("execution worker commit identity is not configured correctly")

func (m *Manager) SetExecutionWorker(worker config.ExecutionWorker, executable string) {
	m.executionWorker = worker
	m.credentialHelper = "!" + shellquote.Join(executable, "devbox", "credential", "--socket", worker.BrokerSocket)
}

func (m *Manager) applyExecutionSource(ctx context.Context, summary *WorkspaceSummary) error {
	if !m.executionWorker.Enabled || summary == nil || summary.ItemType == db.WorkspaceItemTypeAdHoc {
		return nil
	}
	spec, err := m.db.GetWorkspaceLaunchSpec(ctx, summary.ID)
	if err != nil {
		return err
	}
	if spec == nil {
		return nil
	}
	summary.SourceItemVisible = spec.SourceVisible
	summary.SourceTitle, summary.SourceURL = new(spec.SourceTitle), new(spec.SourceURL)
	if spec.Pull != nil {
		summary.MRTitle, summary.MRHeadBranch = new(spec.SourceTitle), new(spec.Pull.HeadBranch)
	}
	return nil
}

func (m *Manager) configureExecutionWorktree(ctx context.Context, dir, remote string, localProject bool) error {
	if !m.executionWorker.Enabled {
		return nil
	}
	commonDir, err := worktreegit.CommonDir(ctx, dir)
	if err != nil {
		return err
	}
	return m.withRepoLockForGitDir(ctx, commonDir, func(scope *worktree.Scope) error {
		settings := [][]string{
			{"config", "--local", "user.useConfigOnly", "true"},
			{"config", "--local", "user.name", m.executionWorker.CommitName},
			{"config", "--local", "user.email", m.executionWorker.CommitEmail},
		}
		if !localProject {
			settings = append(settings,
				[]string{"config", "--local", "credential.useHttpPath", "true"},
				[]string{"config", "--local", "--replace-all", "credential.helper", ""},
				[]string{"config", "--local", "--add", "credential.helper", m.credentialHelper},
			)
		}
		for _, args := range settings {
			if _, err := scope.RunGit(ctx, dir, args...); err != nil {
				return fmt.Errorf("configure execution worktree: %w", err)
			}
		}
		if err := m.validateExecutionIdentity(ctx, dir, localProject); err != nil {
			return err
		}
		branch, err := worktreegit.UncappedOutput(ctx, dir, "branch", "--show-current")
		if err != nil {
			return err
		}
		branch = strings.TrimSpace(branch)
		if branch != "" && remote != "" {
			tracked, _ := worktreegit.ConfigValue(ctx, dir, "branch."+branch+".remote")
			if strings.TrimSpace(tracked) == "" {
				// A newly created development branch can be pushed from Forge before
				// it exists remotely. It tracks the workspace's own remote, which a
				// local worktree base may name something other than origin.
				// Existing tracking choices remain intact.
				return scope.SetUpstream(ctx, managed.WorktreeUpstreamOptions{Path: dir, Policy: managed.UpstreamPolicy{Action: managed.UpstreamTrack, Scope: managed.UpstreamRepository, Remote: remote, Ref: "refs/heads/" + branch}})
			}
		}
		return nil
	})
}

func (m *Manager) ValidateExecutionIdentity(ctx context.Context, workspaceID, dir string) error {
	if !m.executionWorker.Enabled {
		return nil
	}
	ws, err := m.db.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return err
	}
	if ws == nil {
		return ErrWorkspaceNotFound
	}
	return m.validateExecutionIdentity(ctx, dir, ws.ProjectID != "")
}

func (m *Manager) validateExecutionIdentity(ctx context.Context, dir string, localProject bool) error {
	if !m.executionWorker.Enabled {
		return nil
	}
	for _, setting := range []struct{ key, value string }{
		{"user.name", m.executionWorker.CommitName},
		{"user.email", m.executionWorker.CommitEmail},
		{"user.useConfigOnly", "true"},
	} {
		out, err := procutil.Output(ctx, worktreegit.Command(ctx, dir, "config", "--get", setting.key), "git subprocess capacity")
		if err != nil || strings.TrimSpace(string(out)) != setting.value {
			return fmt.Errorf("%w: %s must match the enrolled developer", ErrExecutionIdentity, setting.key)
		}
	}
	return validateNoExecutableLocalGitConfig(ctx, dir, m.credentialHelper, localProject)
}

// ExecutionPushState observes the local branch and upstream without a network mutation.
func (m *Manager) ExecutionPushState(ctx context.Context, summary *WorkspaceSummary) *devbox.PushState {
	if !m.executionWorker.Enabled || summary == nil || summary.Status != "ready" {
		return nil
	}
	upstream, err := worktreegit.CurrentUpstream(ctx, summary.WorktreePath)
	if err != nil || !m.executionPushRemote(ctx, summary, upstream.Remote) {
		return nil
	}
	out, err := worktreegit.UncappedOutput(ctx, summary.WorktreePath, "rev-parse", "HEAD", "@{upstream}")
	if err != nil {
		return nil
	}
	refs := strings.Fields(out)
	if len(refs) != 2 {
		return nil
	}
	return &devbox.PushState{Repository: summary.RepoOwner + "/" + summary.RepoName, Branch: upstream.Branch, OID: refs[0], Pushed: refs[0] == refs[1]}
}

// executionPushRemote reports whether pushes to remote go to the workspace's
// repository: every fetch and push URL must match the repository identity,
// since Git pushes to remote.<name>.pushurl when set. The remote's name proves
// nothing; a local worktree base's origin can be a fork.
func (m *Manager) executionPushRemote(ctx context.Context, summary *WorkspaceSummary, remote string) bool {
	insecure := m.allowsInsecureHTTP(summary.Platform, summary.PlatformHost)
	if validateBaseRemoteURLs(
		ctx, summary.WorktreePath, remote, summary.Platform, summary.PlatformHost,
		summary.RepoOwner, summary.RepoName, insecure,
	) != nil {
		return false
	}
	pushURLs, err := gitConfigValues(ctx, summary.WorktreePath, "remote."+remote+".pushurl")
	if err != nil {
		return false
	}
	for _, pushURL := range pushURLs {
		if validateBaseRemoteURL(
			pushURL, remote, summary.Platform, summary.PlatformHost,
			summary.RepoOwner, summary.RepoName, insecure,
		) != nil {
			return false
		}
	}
	return true
}
