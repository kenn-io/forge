package server

import (
	"testing"

	serverfake "go.kenn.io/forge/internal/testutil/serverfake"

	jsonv2 "encoding/json/v2"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"
)

func TestRelayItemChangesAreNotHeldBack(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	srv := newTestServer(t)
	t.Cleanup(func() { serverfake.GracefulShutdown(t, srv) })
	repoID, err := reposeed.Seed(t.Context(), srv.db, db.RepoIdentity{
		Platform: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(1001), Owner: "team", Name: "project",
	})
	require.NoError(err)

	srv.syncevents.BroadcastRelayRefresh(t.Context(), repoID, "repository_refs", 0)
	srv.syncevents.BroadcastRelayRefresh(t.Context(), repoID, "repository_refs", 0)
	srv.syncevents.BroadcastRelayRefresh(t.Context(), repoID, "pull_request_checks", 8)
	srv.syncevents.BroadcastRelayRefresh(t.Context(), repoID, "issue", 9)
	srv.syncevents.BroadcastRelayRefresh(t.Context(), repoID, "issue", 10)

	events, _, stale := srv.Hub().ReplaySnapshotSince(0)
	require.False(stale)
	var sent []string
	for _, event := range events {
		assert.Equal("data_changed", event.Event.Type)
		payload, err := jsonv2.Marshal(event.Event.Data)
		require.NoError(err)
		sent = append(sent, string(payload))
	}
	assert.Equal([]string{`{}`, `{"immediate":true}`, `{"immediate":true}`}, sent,
		"later pushes and checks wait for the interval; each changed issue is sent at once")
}

func TestRelayWorkflowActivitySignalsOnlyActions(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	srv := newTestServer(t)
	t.Cleanup(func() { serverfake.GracefulShutdown(t, srv) })
	repoID, err := reposeed.Seed(t.Context(), srv.db, db.RepoIdentity{
		Platform: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(1001), Owner: "team", Name: "project",
	})
	require.NoError(err)
	srv.syncevents.BroadcastRelayRefresh(t.Context(), repoID, "workflow_runs", 0)
	events, _, stale := srv.Hub().ReplaySnapshotSince(0)
	require.False(stale)
	require.Len(events, 1)
	assert.Equal("workflow_runs_changed", events[0].Event.Type)
	payload, err := jsonv2.Marshal(events[0].Event.Data)
	require.NoError(err)
	assert.JSONEq(`{"provider":"github","platform_host":"github.com","platform_repo_id":1001}`, string(payload))
}
