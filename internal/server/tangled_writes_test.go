package server

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/server/operationapi"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/internal/testutil/serverfake"
	"go.kenn.io/forge/platform"
	"go.kenn.io/forge/platform/tangled"
)

const tangledTestDID = "did:plc:repowidgets"

// tangledIssueAPI serves the comments of one ticket, whose only patch was
// deleted if it is a pull request.
type tangledIssueAPI struct{ comments map[string]string }

func (a *tangledIssueAPI) RoundTrip(r *http.Request) (*http.Response, error) {
	name, enriched := strings.TrimPrefix(r.URL.Path, "/xrpc/"), false
	if name == "org.tangled.query.enrichResponse" {
		var body struct {
			XRPC string `json:"xrpc"`
		}
		if err := json.UnmarshalRead(r.Body, &body); err != nil {
			return nil, err
		}
		name, enriched = body.XRPC, true
	}
	reply := `{}`
	switch name {
	case "org.tangled.bobbin.awaitRecord":
		reply = `{"status":"indexed"}`
	case "org.tangled.temp.track.listTicketEvents":
		reply = `{"events":[]}`
	case "org.tangled.track.getTicketView":
		reply = `{"state":"open","author":{"handle":"author.example"},"title":{"text":"Add gears"},"targetBranch":"main","createdAt":"2026-01-02T03:04:05Z"}`
	case "org.tangled.temp.review.listPatches":
		reply = `{"items":[],"total":0}`
	case "org.tangled.feed.listComments":
		items := make([]string, 0, len(a.comments))
		for uri, body := range a.comments {
			items = append(items, fmt.Sprintf(`{"uri":%q,"editor":"did:plc:author","body":{"text":%q},"createdAt":"2026-01-02T05:00:00Z"}`, uri, body))
		}
		reply = `{"items":[` + strings.Join(items, ",") + `]}`
	}
	if enriched {
		reply = `{"output":` + reply + `,"data":{}}`
	}
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(reply)), Request: r}, nil
}

func newTangledServer(t *testing.T, api http.RoundTripper, cli tangled.CLI) (*Server, *db.DB, db.Repo) {
	t.Helper()
	database := dbtest.Open(t)
	client, err := tangled.NewClient(platform.DefaultTangledHost, api, nil, cli)
	require.NoError(t, err)
	registry, err := platform.NewRegistry(client)
	require.NoError(t, err)
	key, err := platform.ParseRepositoryDID(tangledTestDID)
	require.NoError(t, err)
	repoID, err := reposeed.Seed(t.Context(), database, db.RepoIdentity{
		Platform: "tangled", PlatformHost: "tangled.org", Owner: "owner.example", Name: "widgets", RepoPath: "owner.example/widgets", Key: key,
	})
	require.NoError(t, err)
	repo, err := database.GetRepoByID(t.Context(), repoID)
	require.NoError(t, err)
	syncer := ghclient.NewSyncerWithRegistry(registry, database, nil, []ghclient.RepoRef{{
		Platform: platform.KindTangled, PlatformHost: "tangled.org", Owner: "owner.example", Name: "widgets", RepoPath: "owner.example/widgets", Key: key,
	}}, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	srv := New(database, syncer, nil, "/", &config.Config{}, ServerOptions{})
	t.Cleanup(func() { serverfake.GracefulShutdown(t, srv) })
	return srv, database, *repo
}

func TestTangledWritesAreOfferedOnlyWithACLILogin(t *testing.T) {
	for name, test := range map[string]struct {
		cli    tangled.CLI
		code   string
		reason string
	}{
		"logged in": {cli: func(context.Context, string, ...string) ([]byte, error) {
			return []byte(`[{"current":true,"handle":"author.example","valid":true,"status":"valid"}]`), nil
		}},
		"logged out": {
			cli: func(context.Context, string, ...string) ([]byte, error) {
				return nil, &tangled.CLIError{Message: "Not logged in; run `tangled auth login <handle>`"}
			},
			code: operationapi.AvailabilityCodeMissingWriteCredential, reason: "tangled auth login",
		},
		"not installed": {
			cli:  func(context.Context, string, ...string) ([]byte, error) { return nil, tangled.ErrCLINotInstalled },
			code: operationapi.AvailabilityCodeMissingWriteCredential, reason: "Install the tangled CLI",
		},
	} {
		t.Run(name, func(t *testing.T) {
			srv, _, repo := newTangledServer(t, &tangledIssueAPI{}, test.cli)
			operation := srv.operationapi.RepoOperations(repo).AddComment
			require.Equal(t, test.code == "", operation.Available)
			require.Equal(t, test.code, operation.Code)
			require.Contains(t, operation.UnavailableReason, test.reason)
			require.False(t, srv.operationapi.RepoOperations(repo).MergePR.Available)
		})
	}
}

// The browser reads the comment's ID as a double and sends it back in a URL.
func TestAPostedTangledCommentCanBeEditedByTheIDForgeReturns(t *testing.T) {
	const uri = "at://" + tangledTestDID + "/org.tangled.feed.comment/3n5y2kvfyebmi"
	api := &tangledIssueAPI{comments: map[string]string{}}
	srv, database, repo := newTangledServer(t, api, func(_ context.Context, stdin string, _ ...string) ([]byte, error) {
		api.comments[uri] = stdin
		return []byte(`{"uri":"` + uri + `","cid":"c1"}`), nil
	})
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	issueID, err := database.UpsertIssue(t.Context(), &db.Issue{
		RepoID: repo.ID, PlatformID: 7, Number: 7, Title: "Add gears", State: "open", CreatedAt: at, UpdatedAt: at, LastActivityAt: at,
	})
	require.NoError(t, err)
	send := func(method, path, body string) map[string]any {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), method, "/api/v1/issues/tangled/owner.example/widgets/7/comments"+path, strings.NewReader(`{"body":"`+body+`"}`))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		srv.ServeHTTP(res, req)
		require.Less(t, res.Code, 300, res.Body.String())
		var event map[string]any
		require.NoError(t, json.Unmarshal(res.Body.Bytes(), &event))
		return event
	}

	posted := send(http.MethodPost, "", "Looks good")
	id, ok := posted["PlatformID"].(float64)
	require.True(t, ok)
	send(http.MethodPatch, fmt.Sprintf("/%.0f", id), "Fixed")

	require.Equal(t, "Fixed", api.comments[uri])
	events, err := database.ListIssueEvents(t.Context(), issueID)
	require.NoError(t, err)
	require.Len(t, events, 1)
	require.Equal(t, "Fixed", events[0].Body)
}

// Deleting the newest patch moves the update time that Tangled reports back.
func TestATangledTitleEditIsStoredAfterItsNewestPatchWasDeleted(t *testing.T) {
	srv, database, repo := newTangledServer(t, &tangledIssueAPI{}, func(context.Context, string, ...string) ([]byte, error) {
		return []byte(`{"uri":"at://` + tangledTestDID + `/org.tangled.track.ticket/7","cid":"c1"}`), nil
	})
	patchedAt := time.Date(2026, 1, 9, 0, 0, 0, 0, time.UTC)
	_, err := database.UpsertMergeRequest(t.Context(), &db.MergeRequest{
		RepoID: repo.ID, PlatformID: 7, Number: 7, Title: "Add gears", State: "open", HeadBranch: "gears", BaseBranch: "main",
		CreatedAt: patchedAt.Add(-time.Hour), UpdatedAt: patchedAt, LastActivityAt: patchedAt,
	})
	require.NoError(t, err)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPatch, "/api/v1/pulls/tangled/owner.example/widgets/7", strings.NewReader(`{"title":"Add more gears"}`))
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()

	srv.ServeHTTP(res, req)

	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	mr, err := database.GetMergeRequestByRepoIDAndNumber(t.Context(), repo.ID, 7)
	require.NoError(t, err)
	require.Equal(t, "Add more gears", mr.Title)
	require.Equal(t, patchedAt, mr.UpdatedAt)
}
