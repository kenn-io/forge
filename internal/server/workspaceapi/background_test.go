package workspaceapi

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/workspace"
	"go.kenn.io/forge/platform"
)

func TestPublishWorkspacePRAssociationUpdatesBroadcastsInvalidation(t *testing.T) {
	t.Parallel()
	var events []Event
	h := New(Deps{Broadcast: func(event Event) uint64 {
		events = append(events, event)
		return uint64(len(events))
	}})

	h.publishWorkspacePRAssociationUpdates([]workspace.WorkspacePRAssociation{{
		WorkspaceID: "ws-1", Provider: platform.KindGitHub,
		PlatformHost: "github.com", RepoPath: "acme/widget", Owner: "acme", Name: "widget",
		IssueNumber: 7, PRNumber: 42, AssociatedAt: time.Date(2026, 7, 23, 12, 0, 0, 0, time.UTC),
	}})

	require.Len(t, events, 3)
	assert.Equal(t, Event{Type: "workspace_pr_associated", Data: workspacePRAssociatedPayload{
		WorkspaceID: "ws-1", Provider: "github", PlatformHost: "github.com", RepoPath: "acme/widget",
		Owner: "acme", Name: "widget", IssueNumber: 7, PRNumber: 42, AssociatedAt: "2026-07-23T12:00:00Z",
	}}, events[0])
	assert.Equal(t, Event{Type: "workspace_status", Data: map[string]string{"id": "ws-1"}}, events[1])
	assert.Equal(t, Event{Type: "data_changed", Data: struct{}{}}, events[2])
}

func TestPublishWorkspacePushedHeadResultBroadcastsDomainEvents(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	var events []Event
	h := New(Deps{Broadcast: func(event Event) uint64 {
		events = append(events, event)
		return uint64(len(events))
	}})
	observedAt := time.Date(2026, 7, 23, 12, 0, 0, 0, time.UTC)

	h.publishWorkspacePushedHeadResult(t.Context(), workspace.PushedHeadPassResult{
		HeadChanges: []workspace.PushedHeadUpdate{{
			WorkspaceID: "ws-pr", RepoID: 1, Provider: platform.KindGitHub,
			PlatformHost: "github.com", RepoPath: "acme/widget",
			Owner: "acme", Name: "widget", Number: 42,
			OldSHA: "old", NewSHA: "new", RemoteName: "origin",
			BranchName: "feature", TrackingRef: "refs/remotes/origin/feature",
			ObservedAt: observedAt,
		}},
	})

	require.Len(events, 1)
	assert.Equal("workspace_pushed_head_changed", events[0].Type)
}

// A refreshed pull ref changes the workspace's ahead/behind counts, so open
// views must refetch it and the refetch must not be served the old counts.
func TestPublishWorkspaceHeadRefRefreshedInvalidatesCachedCounts(t *testing.T) {
	t.Parallel()
	var events []Event
	now := time.Date(2026, 7, 23, 12, 0, 0, 0, time.UTC)
	h := New(Deps{
		Now: func() time.Time { return now },
		Broadcast: func(event Event) uint64 {
			events = append(events, event)
			return uint64(len(events))
		},
	})
	stale := 1
	h.workspaceEnrichmentCache = map[string]workspaceEnrichmentCacheEntry{"ws-fork": {
		response:              workspaceResponse{ID: "ws-fork", CommitsAhead: &stale},
		hasDivergence:         true,
		divergenceRefreshedAt: now,
		tmuxRefreshedAt:       now,
	}}
	_, due := h.cachedWorkspaceEnrichment("ws-fork", workspaceEnrichmentFull)
	require.False(t, due, "fixture entry must start fresh")

	h.publishWorkspaceHeadRefRefreshed("ws-fork")

	require.Len(t, events, 1)
	assert.Equal(t, Event{Type: "workspace_status", Data: map[string]string{"id": "ws-fork"}}, events[0])
	cached, due := h.cachedWorkspaceEnrichment("ws-fork", workspaceEnrichmentFull)
	assert.Nil(t, cached)
	assert.True(t, due)
}
