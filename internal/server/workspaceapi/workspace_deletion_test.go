package workspaceapi

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/kballard/go-shellquote"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/workspacetest"
	"go.kenn.io/forge/internal/workspace"
	"go.kenn.io/forge/platform"
)

func TestDeleteWorkspaceRejectsConcurrentSetup(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	database := dbtest.Open(t)
	base := t.TempDir()
	insertDeletionTestWorkspace(
		t, database, "ws-creating", filepath.Join(base, "missing"), "creating",
	)
	handler := New(Deps{
		DB:         database,
		Workspaces: workspacetest.NewManager(t, database, base),
	})

	_, err := handler.DeleteWorkspace(t.Context(), &DeleteWorkspaceInput{
		ID: "ws-creating",
	})
	problem, ok := errors.AsType[*httpapi.ProblemError](err)
	require.True(ok, "want *ProblemError, got %T", err)
	assert.Equal(http.StatusConflict, problem.Status)
	assert.Equal(httpapi.CodeWorkspaceSetupInProgress, problem.Code)
	assert.Contains(problem.Detail, "setup is still in progress")

	got, err := database.GetWorkspace(t.Context(), "ws-creating")
	require.NoError(err)
	require.NotNil(got)
	assert.Equal("creating", got.Status)
}

func TestDeleteWorkspaceReportsDeletionAlreadyInProgress(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	database := dbtest.Open(t)
	base := t.TempDir()
	insertDeletionTestWorkspace(
		t, database, "ws-deleting", filepath.Join(base, "missing"), "deleting",
	)
	handler := New(Deps{
		DB:         database,
		Workspaces: workspacetest.NewManager(t, database, base),
	})

	_, err := handler.DeleteWorkspace(t.Context(), &DeleteWorkspaceInput{
		ID: "ws-deleting",
	})
	problem, ok := errors.AsType[*httpapi.ProblemError](err)
	require.True(ok, "want *ProblemError, got %T", err)
	assert.Equal(http.StatusConflict, problem.Status)
	assert.Equal(httpapi.CodeWorkspaceDeletionInProgress, problem.Code)
	assert.Contains(problem.Detail, "deletion already in progress")
}

func insertDeletionTestWorkspace(
	t *testing.T, database *db.DB, id, path, status string,
) {
	t.Helper()
	require.NoError(t, database.InsertWorkspace(t.Context(), &db.Workspace{
		ID:              id,
		Platform:        "github",
		PlatformHost:    "github.com",
		RepoOwner:       "acme",
		RepoName:        "widget",
		ItemType:        db.WorkspaceItemTypePullRequest,
		ItemNumber:      42,
		GitHeadRef:      "feature/delete",
		WorkspaceBranch: "kenn-forge/pr-42",
		WorktreePath:    path,
		TmuxSession:     "kenn-forge-" + id,
		Status:          status,
	}))
}

func TestQueueWorkspaceDeletionPersistsFailure(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	database := dbtest.Open(t)
	base := t.TempDir()
	worktreePath := filepath.Join(base, "ws-dirty")
	require.NoError(os.MkdirAll(worktreePath, 0o755))
	runGit(t, worktreePath, "init")
	require.NoError(os.WriteFile(
		filepath.Join(worktreePath, "notes.txt"), []byte("keep me\n"), 0o644,
	))
	insertDeletionTestWorkspace(t, database, "ws-dirty", worktreePath, "ready")

	var mu sync.Mutex
	var events []Event
	handler := New(Deps{
		DB:         database,
		Workspaces: workspacetest.NewManager(t, database, base),
		Broadcast: func(event Event) uint64 {
			mu.Lock()
			events = append(events, event)
			mu.Unlock()
			return 1
		},
	})
	handler.Start(t.Context(), true)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Second)
		defer cancel()
		require.NoError(handler.Shutdown(ctx))
	})

	require.NoError(handler.QueueWorkspaceDeletion("ws-dirty"))
	mu.Lock()
	require.NotEmpty(events)
	assert.Equal("workspace_status", events[0].Type)
	mu.Unlock()

	require.Eventually(func() bool {
		got, err := database.GetWorkspace(t.Context(), "ws-dirty")
		return err == nil && got != nil && got.Status == "deletion_failed"
	}, 3*time.Second, 10*time.Millisecond)
	got, err := database.GetWorkspace(t.Context(), "ws-dirty")
	require.NoError(err)
	require.NotNil(got)
	require.NotNil(got.ErrorMessage)
	assert.Contains(*got.ErrorMessage, "notes.txt")
}

func TestQueueWorkspaceDeletionIsIdempotentAfterRemoval(t *testing.T) {
	t.Parallel()
	database := dbtest.Open(t)
	handler := New(Deps{
		DB:         database,
		Workspaces: workspacetest.NewManager(t, database, t.TempDir()),
	})

	require.NoError(t, handler.QueueWorkspaceDeletion("already-removed"))
}

func TestQueueWorkspaceForceDeletionRemovesDirtyWorkspaceRecord(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	database := dbtest.Open(t)
	base := t.TempDir()
	worktreePath := filepath.Join(base, "ws-dirty-force")
	require.NoError(os.MkdirAll(worktreePath, 0o755))
	runGit(t, worktreePath, "init")
	require.NoError(os.WriteFile(
		filepath.Join(worktreePath, "notes.txt"), []byte("discard me\n"), 0o644,
	))
	insertDeletionTestWorkspace(t, database, "ws-dirty-force", worktreePath, "ready")
	handler := New(Deps{
		DB:         database,
		Workspaces: workspacetest.NewManager(t, database, base),
	})
	handler.Start(t.Context(), true)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Second)
		defer cancel()
		require.NoError(handler.Shutdown(ctx))
	})

	require.NoError(handler.queueWorkspaceForceDeletion("ws-dirty-force"))
	require.Eventually(func() bool {
		got, err := database.GetWorkspace(t.Context(), "ws-dirty-force")
		return err == nil && got == nil
	}, 3*time.Second, 10*time.Millisecond)
	assert.DirExists(worktreePath, "an unregistered Git root is not a managed worktree")
}

func TestPRMonitorPreservesDirtyUnresolvedWorkspace(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	database := dbtest.Open(t)
	base := t.TempDir()
	worktreePath := filepath.Join(base, "ws-unresolved-dirty")
	require.NoError(os.MkdirAll(worktreePath, 0o755))
	runGit(t, worktreePath, "init")
	require.NoError(os.WriteFile(
		filepath.Join(worktreePath, "notes.txt"), []byte("keep me\n"), 0o644,
	))
	insertDeletionTestWorkspace(
		t, database, "ws-unresolved-dirty", worktreePath, "ready",
	)
	original := db.RepoIdentity{
		Platform: "github", PlatformHost: "github.com",
		Key: platform.RepositoryIDKey(1001), Owner: "acme", Name: "widget",
	}
	_, err := database.ObserveRepository(
		t.Context(), original,
	)
	require.NoError(err)
	original.Name = "widget-original"
	_, err = database.ObserveRepository(
		t.Context(), original,
	)
	require.NoError(err)
	_, err = database.ObserveRepository(
		t.Context(), db.RepoIdentity{
			Platform: "github", PlatformHost: "github.com",
			Key: platform.RepositoryIDKey(1002), Owner: "acme", Name: "widget",
		},
	)
	require.NoError(err)

	var eventsMu sync.Mutex
	var events []Event
	handler := New(Deps{
		DB: database, Workspaces: workspacetest.NewManager(t, database, base),
		Broadcast: func(event Event) uint64 {
			eventsMu.Lock()
			defer eventsMu.Unlock()
			events = append(events, event)
			return uint64(len(events))
		},
	})
	handler.Start(t.Context(), true)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Second)
		defer cancel()
		require.NoError(handler.Shutdown(ctx))
	})
	require.NotNil(handler.workspacePRMonitor)
	_, err = handler.workspacePRMonitor.RunOnce(t.Context())
	require.NoError(err)

	require.Eventually(func() bool {
		got, getErr := database.GetWorkspace(t.Context(), "ws-unresolved-dirty")
		return getErr == nil && got != nil && got.Status == "deletion_failed"
	}, 3*time.Second, 10*time.Millisecond)
	require.Eventually(func() bool {
		eventsMu.Lock()
		defer eventsMu.Unlock()
		return len(events) >= 2
	}, 3*time.Second, 10*time.Millisecond)
	got, err := database.GetWorkspace(t.Context(), "ws-unresolved-dirty")
	require.NoError(err)
	require.NotNil(got)
	require.NotNil(got.ErrorMessage)
	assert.Contains(*got.ErrorMessage, "notes.txt")
	assert.FileExists(filepath.Join(worktreePath, "notes.txt"))
	eventsMu.Lock()
	events = nil
	eventsMu.Unlock()
	_, err = handler.workspacePRMonitor.RunOnce(t.Context())
	require.NoError(err)
	eventsMu.Lock()
	assert.Empty(events, "automatic retirement must not re-admit a deletion failure")
	eventsMu.Unlock()
}

func TestDeleteWorkspaceDirtyPreservesReadyStatus(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	database := dbtest.Open(t)
	base := t.TempDir()
	worktreePath := filepath.Join(base, "ws-dirty")
	require.NoError(os.MkdirAll(worktreePath, 0o755))
	runGit(t, worktreePath, "init")
	require.NoError(os.WriteFile(
		filepath.Join(worktreePath, "notes.txt"), []byte("keep me\n"), 0o644,
	))
	insertDeletionTestWorkspace(t, database, "ws-dirty", worktreePath, "ready")

	handler := New(Deps{
		DB:         database,
		Workspaces: workspacetest.NewManager(t, database, base),
	})
	_, err := handler.DeleteWorkspace(t.Context(), &DeleteWorkspaceInput{ID: "ws-dirty"})
	problem, ok := errors.AsType[*httpapi.ProblemError](err)
	require.True(ok, "want *ProblemError, got %T", err)
	assert.Equal(http.StatusConflict, problem.Status)
	assert.Equal(httpapi.CodeWorktreeDirty, problem.Code)

	got, err := database.GetWorkspace(t.Context(), "ws-dirty")
	require.NoError(err)
	require.NotNil(got)
	assert.Equal("ready", got.Status)
	assert.Nil(got.ErrorMessage)
}

// An edit saved while sessions stop arrives after the deletion was admitted.
// The user gets the dirty-worktree conflict, sees why the deletion failed, and
// can still force it.
func TestDeleteWorkspaceReportsEditSavedDuringShutdown(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	database := dbtest.Open(t)
	base := t.TempDir()
	repo := gitfixture.NewRepository(t, false)
	gitfixture.Run(t, repo.Dir, "remote", "add", "origin", "https://github.com/acme/widget.git")
	worktreePath := filepath.Join(base, "ws-late-edit")
	gitfixture.Run(t, repo.Dir, "worktree", "add", worktreePath, "-b", "kenn-forge/pr-42", "HEAD")
	insertDeletionTestWorkspace(t, database, "ws-late-edit", worktreePath, "ready")
	notes := filepath.Join(worktreePath, "notes.txt")
	script := filepath.Join(base, "saving-tmux")
	require.NoError(os.WriteFile(
		script, []byte("#!/bin/sh\necho 'keep me' > "+shellquote.Join(notes)+"\n"), 0o755,
	))
	manager := workspacetest.NewManager(t, database, base)
	manager.SetTmuxCommand([]string{script})
	manager.SetWorktreeBasePathResolver(func(context.Context, workspace.WorktreeBaseRepository) (string, bool, error) {
		return repo.Dir, true, nil
	})
	handler := New(Deps{DB: database, Workspaces: manager})

	_, err := handler.DeleteWorkspace(t.Context(), &DeleteWorkspaceInput{ID: "ws-late-edit"})

	problem, ok := errors.AsType[*httpapi.ProblemError](err)
	require.True(ok, "want *ProblemError, got %T", err)
	assert.Equal(http.StatusConflict, problem.Status)
	assert.Equal(httpapi.CodeWorktreeDirty, problem.Code)
	assert.Contains(problem.Detail, "notes.txt")
	assert.FileExists(notes)
	got, err := database.GetWorkspace(t.Context(), "ws-late-edit")
	require.NoError(err)
	require.NotNil(got)
	assert.Equal("deletion_failed", got.Status)
	require.NotNil(got.ErrorMessage)
	assert.Contains(*got.ErrorMessage, "notes.txt")

	_, err = handler.DeleteWorkspace(t.Context(), &DeleteWorkspaceInput{ID: "ws-late-edit", Force: true})
	require.NoError(err)
	assert.NoDirExists(worktreePath)
}

func TestDeleteWorkspaceRefusesUnpushedCommitsUnlessConfirmed(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	database := dbtest.Open(t)
	base := t.TempDir()
	repo := gitfixture.NewRepository(t, false)
	gitfixture.Run(t, repo.Dir, "remote", "add", "origin", "https://github.com/acme/widget.git")
	worktreePath := filepath.Join(base, "ws-unpushed")
	gitfixture.Run(t, repo.Dir, "worktree", "add", worktreePath, "-b", "kenn-forge/pr-42", "HEAD")
	gitfixture.Run(t, worktreePath, "commit", "--allow-empty", "-m", "unpushed one")
	gitfixture.Run(t, worktreePath, "commit", "--allow-empty", "-m", "unpushed two")
	insertDeletionTestWorkspace(t, database, "ws-unpushed", worktreePath, "ready")

	manager := workspacetest.NewManager(t, database, base)
	manager.SetWorktreeBasePathResolver(func(context.Context, workspace.WorktreeBaseRepository) (string, bool, error) {
		return repo.Dir, true, nil
	})
	handler := New(Deps{DB: database, Workspaces: manager})

	_, err := handler.DeleteWorkspace(t.Context(), &DeleteWorkspaceInput{ID: "ws-unpushed"})
	problem, ok := errors.AsType[*httpapi.ProblemError](err)
	require.True(ok, "want *ProblemError, got %T", err)
	assert.Equal(http.StatusConflict, problem.Status)
	assert.Equal(httpapi.CodeWorkspaceHasLocalCommits, problem.Code)
	assert.Equal(2, problem.Details["commitCount"])
	assert.DirExists(worktreePath)

	got, err := database.GetWorkspace(t.Context(), "ws-unpushed")
	require.NoError(err)
	require.NotNil(got)
	assert.Equal("ready", got.Status)
	assert.Nil(got.ErrorMessage)

	_, err = handler.DeleteWorkspace(t.Context(), &DeleteWorkspaceInput{
		ID:             "ws-unpushed",
		DiscardCommits: true,
	})
	require.NoError(err)
	assert.NoDirExists(worktreePath)
	got, err = database.GetWorkspace(t.Context(), "ws-unpushed")
	require.NoError(err)
	assert.Nil(got)
}

// When the last other reference to a commit disappears while sessions stop,
// deletion refuses after admission and marks the workspace deletion_failed so
// other checks still treat it as holding the commit.
func TestDeleteWorkspaceReportsLocalCommitsAppearingDuringShutdown(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	database := dbtest.Open(t)
	base := t.TempDir()
	repo := gitfixture.NewRepository(t, false)
	gitfixture.Run(t, repo.Dir, "remote", "add", "origin", "https://github.com/acme/widget.git")
	worktreePath := filepath.Join(base, "ws-late-commit-risk")
	gitfixture.Run(t, repo.Dir, "worktree", "add", worktreePath, "-b", "kenn-forge/pr-42", "HEAD")
	gitfixture.Run(t, worktreePath, "commit", "--allow-empty", "-m", "shared")
	gitfixture.Run(t, repo.Dir, "branch", "backup", "kenn-forge/pr-42")
	insertDeletionTestWorkspace(t, database, "ws-late-commit-risk", worktreePath, "ready")

	script := filepath.Join(base, "drop-backup-tmux")
	require.NoError(os.WriteFile(
		script,
		[]byte("#!/bin/sh\ngit -C "+shellquote.Join(repo.Dir)+" branch -D backup >/dev/null 2>&1\n"),
		0o755,
	))
	manager := workspacetest.NewManager(t, database, base)
	manager.SetTmuxCommand([]string{script})
	manager.SetWorktreeBasePathResolver(func(context.Context, workspace.WorktreeBaseRepository) (string, bool, error) {
		return repo.Dir, true, nil
	})
	handler := New(Deps{DB: database, Workspaces: manager})

	_, err := handler.DeleteWorkspace(t.Context(), &DeleteWorkspaceInput{ID: "ws-late-commit-risk"})
	problem, ok := errors.AsType[*httpapi.ProblemError](err)
	require.True(ok, "want *ProblemError, got %T", err)
	assert.Equal(http.StatusConflict, problem.Status)
	assert.Equal(httpapi.CodeWorkspaceHasLocalCommits, problem.Code)
	assert.Equal(1, problem.Details["commitCount"])
	assert.DirExists(worktreePath)

	got, err := database.GetWorkspace(t.Context(), "ws-late-commit-risk")
	require.NoError(err)
	require.NotNil(got)
	assert.Equal("deletion_failed", got.Status)
	require.NotNil(got.ErrorMessage)
	assert.Contains(*got.ErrorMessage, "1 commit")

	_, err = handler.DeleteWorkspace(t.Context(), &DeleteWorkspaceInput{
		ID:             "ws-late-commit-risk",
		DiscardCommits: true,
	})
	require.NoError(err)
	assert.NoDirExists(worktreePath)
}

func TestDeleteWorkspacePersistsFailureAfterAdmission(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	database := dbtest.Open(t)
	base := t.TempDir()
	script := filepath.Join(base, "failing-tmux")
	require.NoError(os.WriteFile(
		script,
		[]byte("#!/bin/sh\necho 'permission denied' >&2\nexit 1\n"),
		0o755,
	))
	insertDeletionTestWorkspace(
		t, database, "ws-failure", filepath.Join(base, "missing"), "ready",
	)
	manager := workspacetest.NewManager(t, database, base)
	manager.SetTmuxCommand([]string{script})
	var events []Event
	handler := New(Deps{
		DB:         database,
		Workspaces: manager,
		Broadcast: func(event Event) uint64 {
			events = append(events, event)
			return 1
		},
	})

	_, err := handler.DeleteWorkspace(t.Context(), &DeleteWorkspaceInput{
		ID: "ws-failure", Force: true,
	})
	require.Error(err)
	assert.Contains(err.Error(), "permission denied")

	got, err := database.GetWorkspace(t.Context(), "ws-failure")
	require.NoError(err)
	require.NotNil(got)
	assert.Equal("deletion_failed", got.Status)
	require.NotNil(got.ErrorMessage)
	assert.Contains(*got.ErrorMessage, "permission denied")
	require.Len(events, 2)
	assert.Equal("workspace_status", events[0].Type)
	assert.Equal("workspace_status", events[1].Type)
}

func TestDeleteWorkspacePublishesConfirmedIdentity(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	database := dbtest.Open(t)
	base := t.TempDir()
	insertDeletionTestWorkspace(
		t, database, "ws-delete", filepath.Join(base, "missing"), "ready",
	)
	var events []Event
	handler := New(Deps{
		DB:         database,
		Workspaces: workspacetest.NewManager(t, database, base),
		Broadcast: func(event Event) uint64 {
			events = append(events, event)
			return 1
		},
	})

	_, err := handler.DeleteWorkspace(t.Context(), &DeleteWorkspaceInput{
		ID: "ws-delete", Force: true,
	})
	require.NoError(err)
	got, err := database.GetWorkspace(t.Context(), "ws-delete")
	require.NoError(err)
	assert.Nil(got)

	require.Len(events, 3)
	assert.Equal("workspace_status", events[0].Type)
	assert.Equal("workspace_deleted", events[1].Type)
	deleted, ok := events[1].Data.(workspaceDeletedEventData)
	require.True(ok)
	assert.Equal(workspaceDeletedEventData{
		WorkspaceID:  "ws-delete",
		Provider:     "github",
		PlatformHost: "github.com",
		Owner:        "acme",
		Name:         "widget",
		RepoPath:     "acme/widget",
		Number:       42,
		ItemType:     db.WorkspaceItemTypePullRequest,
	}, deleted)
	assert.Equal("workspace_status", events[2].Type)

	_, err = handler.DeleteWorkspace(t.Context(), &DeleteWorkspaceInput{
		ID: "ws-delete", Force: true,
	})
	require.NoError(err)
	assert.Len(events, 3, "an idempotent retry must not publish a second deletion")
}

func TestStartMarksInterruptedWorkspaceDeletionFailed(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	database := dbtest.Open(t)
	insertDeletionTestWorkspace(t, database, "ws-interrupted", t.TempDir(), "deleting")
	handler := New(Deps{DB: database})
	handler.Start(t.Context(), true)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Second)
		defer cancel()
		require.NoError(handler.Shutdown(ctx))
	})

	got, err := database.GetWorkspace(t.Context(), "ws-interrupted")
	require.NoError(err)
	require.NotNil(got)
	assert.Equal("deletion_failed", got.Status)
	require.NotNil(got.ErrorMessage)
	assert.Equal(interruptedWorkspaceDeletionMessage, *got.ErrorMessage)
}

func TestStartMarksInterruptedWorkspaceSetupFailed(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	database := dbtest.Open(t)
	insertDeletionTestWorkspace(t, database, "ws-interrupted", t.TempDir(), "creating")
	handler := New(Deps{DB: database})
	handler.Start(t.Context(), true)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Second)
		defer cancel()
		require.NoError(handler.Shutdown(ctx))
	})

	got, err := database.GetWorkspace(t.Context(), "ws-interrupted")
	require.NoError(err)
	require.NotNil(got)
	assert.Equal("error", got.Status)
	require.NotNil(got.ErrorMessage)
	assert.Equal(interruptedWorkspaceSetupMessage, *got.ErrorMessage)
}
