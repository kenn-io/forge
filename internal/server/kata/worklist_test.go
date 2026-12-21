package kata

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/kata"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/platform"
)

func TestKataWorklistRechecks(t *testing.T) {
	const (
		project = "01J00000000000000000000001"
		other   = "01J00000000000000000000002"
		task    = "01J00000000000000000000003"
		prereq  = "01J00000000000000000000004"
		extra   = "01J00000000000000000000005"
	)
	const taskJSON = `{"uid":"` + task + `","project_uid":"` + project + `","project_id":7,"revision":3,"status":"open","owner":"private","metadata":{"work.attention":"needs-human"}}`
	const edge = `{"type":"blocks","from":{"uid":"` + prereq + `"},"to":{"uid":"` + task + `"}}`
	const closed = `{"issue":{"uid":"` + prereq + `","project_uid":"` + other + `","project_id":8,"revision":1,"status":"closed","closed_reason":"%s","body":"private"},"close_event_uid":"01J00000000000000000000006","close_evidence":%s}`
	var mu sync.Mutex
	var links, ready, detail string
	calls := map[string]int{}
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Empty(t, r.URL.RawQuery)
		calls[r.URL.Path]++
		switch r.URL.Path {
		case "/api/v1/health":
			_, _ = fmt.Fprint(w, `{"ok":true}`)
		case "/api/v1/issues/" + task:
			_, _ = fmt.Fprintf(w, `{"issue":%s,"links":%s,"lease":{"holder":"private"},"pending_claims":[{}]}`, taskJSON, links)
		case "/api/v1/issues/" + extra:
			// A second task sees the same prerequisite after it reopens.
			_, _ = fmt.Fprintf(w, `{"issue":%s,"links":[{"type":"blocks","from":{"uid":"%s","status":"open"},"to":{"uid":"%s"}}]}`,
				strings.Replace(taskJSON, task, extra, 1), prereq, extra)
		case "/api/v1/issues/" + prereq:
			if detail == "partial" {
				w.WriteHeader(http.StatusPartialContent)
				_, _ = fmt.Fprintf(w, closed, "done", "[]")
				return
			}
			if detail == "oversize" {
				w.Header().Set("Content-Length", "134217729")
				w.WriteHeader(http.StatusOK)
				return
			}
			if detail == "" {
				http.Error(w, "private", http.StatusForbidden)
				return
			}
			_, _ = fmt.Fprint(w, detail)
		case "/api/v1/projects/7/ready":
			if ready == "partial" {
				w.WriteHeader(http.StatusPartialContent)
				_, _ = fmt.Fprint(w, `{"issues":[]}`)
				return
			}
			_, _ = fmt.Fprint(w, ready)
		default:
			assert.Fail(t, "unexpected read", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(daemon.Close)
	configureKataLinkTestDaemon(t, daemon.URL)
	srv, database := setupTestServer(t)
	var checks []WorklistCheck
	for i, host := range []string{"one.example.test", "two.example.test", "three.example.test"} {
		id := insertKataProviderSubject(t, database, platform.KindGitLab, host, "repo", 1, db.KataLinkSubjectIssue, "external")
		if i != 2 {
			_, err := database.CreateKataIssueLink(t.Context(), db.KataIssueLink{
				Subject:  db.KataLinkSubject{Kind: db.KataLinkSubjectIssue, RepoID: id, ProviderItemExternalID: "external"},
				DaemonID: "primary", ProjectUID: project, IssueUID: task,
			})
			require.NoError(t, err)
		}
		checks = append(checks, WorklistCheck{
			Subject: db.WorkspaceSubjectKey{RepoID: id, ItemType: "issue", ItemNumber: 1}, DaemonID: "primary",
			Task:     kata.TaskKey{ProjectUID: project, IssueUID: task},
			Requires: []kata.TaskKey{{ProjectUID: other, IssueUID: prereq}},
		})
	}
	read := func(edges, body, list string) kata.WorklistEvidence {
		t.Helper()
		mu.Lock()
		links, detail, ready = edges, body, list
		clear(calls)
		mu.Unlock()
		rows := srv.CheckWorklist(t.Context(), checks)
		require.Len(t, rows, 3)
		require.Equal(t, rows[0], rows[1])
		require.Equal(t, "link_mismatch", rows[2].UnknownReason)
		mu.Lock()
		defer mu.Unlock()
		require.Equal(t, 1, calls["/api/v1/health"])
		require.Equal(t, 1, calls["/api/v1/issues/"+task])
		require.Equal(t, 1, calls["/api/v1/projects/7/ready"])
		require.LessOrEqual(t, calls["/api/v1/issues/"+prereq], 1)
		wire, err := json.Marshal(rows)
		require.NoError(t, err)
		require.NotContains(t, string(wire), "private")
		require.NotContains(t, string(wire), extra)
		return rows[0]
	}
	const readyList = `{"issues":[` + taskJSON + `]}`
	const edges = "[" + edge + "]"
	assert := assert.New(t)
	for _, tc := range []struct {
		reason, evidence string
		present          *bool
	}{
		{"wontfix", "[]", new(false)},
		{"superseded", `[{"type":"superseded-by","issue_ref":"private"}]`, new(true)},
		{"audit-no-change", `[{"type":"no-change-audit","rationale":"private"}]`, new(true)},
		{"done", `[{"type":"test","command":""}]`, nil},
		{"done", `[{"type":"test","command":"private"}]`, new(true)},
	} {
		row := read(edges, fmt.Sprintf(closed, tc.reason, tc.evidence), readyList)
		assert.Equal(new(true), row.Ready)
		assert.Equal(new(true), row.SameRevision)
		assert.Equal(new(true), row.LinksMatch)
		assert.Equal(new(true), row.Owned)
		assert.Equal(new(true), row.Claimed)
		assert.Equal(new(true), row.PendingClaim)
		assert.Equal("needs-human", row.Attention)
		require.Len(t, row.Requires, 1)
		dep := row.Requires[0]
		assert.Equal("closed", dep.Status)
		assert.Equal(tc.reason, dep.ClosedReason)
		assert.Equal(tc.present, dep.EvidencePresent)
	}
	reopened := read(edges, `{"issue":{"uid":"`+prereq+`","project_uid":"`+other+`","project_id":8,"revision":2,"status":"open"}}`, `{"issues":[]}`)
	assert.Equal("open", reopened.Requires[0].Status)
	assert.Empty(reopened.Requires[0].ClosedReason)
	assert.Nil(reopened.Requires[0].EvidencePresent)
	assert.Equal(new(false), reopened.Ready)
	denied := read(edges, "", strings.Replace(readyList, `"revision":3`, `"revision":4`, 1))
	assert.Equal(new(true), denied.Ready)
	assert.Equal(new(false), denied.SameRevision)
	assert.Equal(int64(4), denied.ReadyRevision)
	assert.NotEmpty(denied.Requires[0].UnknownReason)
	changed := read(strings.Replace(edges, prereq, extra, 1), "", readyList)
	assert.Equal(new(false), changed.LinksMatch)
	assert.Equal(new(1), changed.UnexpectedLinks)
	assert.Equal(new(false), changed.Requires[0].Linked)
	assert.Empty(changed.Requires[0].Status)
	mu.Lock()
	assert.Zero(calls["/api/v1/issues/"+prereq])
	mu.Unlock()
	assert.Empty(read(edges, "partial", readyList).Requires[0].Status)
	assert.Nil(read(edges, "oversize", readyList).Requires[0].EvidencePresent)
	withheld := strings.Replace(fmt.Sprintf(closed, "done", "[]"), `,"close_evidence":[]`, "", 1)
	assert.Nil(read(edges, withheld, readyList).Requires[0].EvidencePresent)
	wrongProject := read(edges, strings.Replace(fmt.Sprintf(closed, "done", "[]"), other, project, 1), readyList)
	assert.Nil(wrongProject.LinksMatch)
	assert.Empty(wrongProject.Requires[0].Status)
	assert.Nil(read("["+edge+","+edge+"]", "", readyList).LinksMatch)
	noEvent := strings.Replace(fmt.Sprintf(closed, "done", "[]"), "01J00000000000000000000006", "", 1)
	assert.Nil(read(edges, noEvent, readyList).Requires[0].EvidencePresent)
	disputed := fmt.Sprintf(closed, "done", `[{"type":"test","command":"private"}]`)
	disputed = strings.TrimSuffix(disputed, "}") + `,"verification":{"open_refutations":[{"target":"private"}]}}`
	assert.Equal(new(true), read(edges, disputed, readyList).Requires[0].Contested)
	assert.Nil(read("[]", "", "partial").Ready)
	incomplete := read("null", "", "{}")
	assert.Nil(incomplete.LinksMatch)
	assert.Nil(incomplete.Ready)
	assert.NotEmpty(incomplete.UnknownReason)
	// Reconcile conflicting peer status even when one lookup is shared.
	second := checks[1]
	second.Task.IssueUID = extra
	_, err := database.CreateKataIssueLink(t.Context(), db.KataIssueLink{
		Subject:  db.KataLinkSubject{Kind: db.KataLinkSubjectIssue, RepoID: second.Subject.RepoID, ProviderItemExternalID: "external"},
		DaemonID: "primary", ProjectUID: project, IssueUID: extra,
	})
	require.NoError(t, err)
	mu.Lock()
	clear(calls)
	links, detail, ready = edges, fmt.Sprintf(closed, "done", `[{"type":"test","command":"private"}]`), readyList
	mu.Unlock()
	rows := srv.CheckWorklist(t.Context(), []WorklistCheck{checks[0], second})
	require.Len(t, rows, 2)
	for _, row := range rows {
		require.Len(t, row.Requires, 1)
		assert.Equal("status_conflict", row.Requires[0].UnknownReason)
		assert.Empty(row.Requires[0].Status)
		assert.Nil(row.Requires[0].EvidencePresent)
	}
	assert.Nil(rows[1].Claimed)
	assert.Nil(rows[1].PendingClaim)
	mu.Lock()
	assert.Equal(1, calls["/api/v1/issues/"+prereq])
	mu.Unlock()
	daemon.Close()
	assert.Equal("unavailable", srv.CheckWorklist(t.Context(), checks)[0].UnknownReason)
}

func TestKataWorklistReadyDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		transport := &stopObservingTransport{started: make(chan struct{}), ended: make(chan error, 1)}
		client := &kataDaemonClient{client: &http.Client{Transport: transport}, baseURL: "https://kata.example.test"}
		ctx, cancel := context.WithTimeout(t.Context(), kataLinkHydrationTimeout)
		defer cancel()
		assert.Nil(t, client.readyRevisions(ctx, 7, "project"))
		assert.ErrorIs(t, <-transport.ended, context.DeadlineExceeded)
	})
}

func TestKataWorklistLinkLookupFailure(t *testing.T) {
	database := dbtest.Open(t)
	handler := New(Deps{DB: database})
	lookup := func(repoID int64) string {
		t.Helper()
		rows := handler.CheckWorklist(t.Context(), []WorklistCheck{{
			Subject:  db.WorkspaceSubjectKey{RepoID: repoID, ItemType: "issue", ItemNumber: 1},
			DaemonID: "primary", Task: kata.TaskKey{ProjectUID: "project", IssueUID: testKataIssueUID},
		}})
		require.Len(t, rows, 1)
		return rows[0].UnknownReason
	}
	synced := insertKataProviderSubject(t, database, platform.KindGitHub, platform.DefaultGitHubHost, "synced", 1, db.KataLinkSubjectIssue, "external")
	unsynced := insertKataProviderSubject(t, database, platform.KindGitHub, platform.DefaultGitHubHost, "unsynced", 1, db.KataLinkSubjectIssue, "")
	assert.Equal(t, "link_mismatch", lookup(synced))
	assert.Equal(t, "unavailable", lookup(unsynced))
	require.NoError(t, database.Close())
	assert.Equal(t, "unavailable", lookup(synced))
}
