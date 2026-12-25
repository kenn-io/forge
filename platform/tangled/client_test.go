package tangled_test

import (
	"encoding/json/v2"
	"io"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/platform"
	"go.kenn.io/forge/platform/tangled"
)

const (
	repoDID   = "did:plc:repowidgets"
	ownerDID  = "did:plc:owner"
	authorDID = "did:plc:author"
	forkDID   = "did:plc:forkwidgets"
	headOne   = "1111111111111111111111111111111111111111"
	headTwo   = "2222222222222222222222222222222222222222"
	baseSHA   = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func repoRef(t *testing.T) platform.RepoRef {
	t.Helper()
	key, err := platform.ParseRepositoryDID(repoDID)
	require.NoError(t, err)
	return platform.RepoRef{
		Platform: platform.KindTangled, Host: "tangled.org", Owner: "owner.example", Name: "widgets",
		RepoPath: "owner.example/widgets", Key: key,
	}
}

// fakeAPI answers XRPC calls by method name. Enriched calls are answered
// under the inner method's name, and calls records every name in order. A
// request that sends a cursor is answered under "name@cursor".
type fakeAPI struct {
	replies map[string]string
	status  int
	calls   []string
}

func (f *fakeAPI) RoundTrip(r *http.Request) (*http.Response, error) {
	name := strings.TrimPrefix(r.URL.Path, "/xrpc/")
	if name == "org.tangled.query.enrichResponse" {
		var body struct {
			XRPC   string `json:"xrpc"`
			Params struct {
				Cursor string `json:"cursor"`
			} `json:"params"`
		}
		if err := json.UnmarshalRead(r.Body, &body); err != nil {
			return nil, err
		}
		name = body.XRPC
		if body.Params.Cursor != "" {
			name += "@" + body.Params.Cursor
		}
	}
	f.calls = append(f.calls, name)
	reply, ok := f.replies[name]
	status := http.StatusOK
	switch {
	case f.status != 0:
		status = f.status
	case !ok:
		status, reply = http.StatusNotFound, `{"error":"RecordNotFound","message":"record not found"}`
	}
	return &http.Response{
		StatusCode: status, Header: make(http.Header),
		Body: io.NopCloser(strings.NewReader(reply)), Request: r,
	}, nil
}

func newClient(t *testing.T, api *fakeAPI) *tangled.Client {
	t.Helper()
	client, err := tangled.NewClient("tangled.org", api, nil)
	require.NoError(t, err)
	return client
}

const accountsData = `"` + authorDID + `":{"org.tangled.actor.profile:.repo":{"blue.microcosm.identity.resolveMiniDoc":{"did":"` + authorDID + `","handle":"author.example"}}}`

func pullList(patchCount string) string {
	uri := "at://" + repoDID + "/org.tangled.track.ticket/7"
	return `{"output":{"items":[{"uri":"` + uri + `","author":"` + authorDID + `","state":"open","commentCount":2,"value":{
		"title":{"text":"Add gears"},"body":{"text":"Details"},"state":"open","targetBranch":"main",
		"tangledLabels":[{"key":"area-web"},{"key":"unlisted"}],"assignees":["did:plc:nohandle"],"createdAt":"2026-01-02T03:04:05Z"}}]},
		"data":{` + accountsData + `,"` + uri + `":{"org.tangled.review.patch:subject":{"org.tangled.query.enrichResponse#count":` + patchCount + `}}}}`
}

func patchList(total, head, created string) string {
	return `{"output":{"total":` + total + `,"items":[{"value":{"base":{"oid":"` + baseSHA + `"},"head":{"oid":"` + head + `"},
		"source":{"repo":"` + forkDID + `","branch":"gears"},"createdAt":"` + created + `"}}]},
		"data":{"` + forkDID + `":{"org.tangled.repo.manifest:.":{"org.tangled.repo.defs#repoViewBasic":{"slug":"widgets","owner":{"did":"` + authorDID + `","handle":"author.example"}}}}}}`
}

const labelList = `{"output":{"items":[{"uri":"at://` + repoDID + `/org.tangled.label.definition/area-web","value":{"name":"area:web","color":"#8B5CF6"}}]},"data":{}}`

func TestOpenPullRequestsReadPatchesOnlyWhenTheirCountChanges(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	api := &fakeAPI{replies: map[string]string{
		"org.tangled.repo.listPulls":          pullList("1"),
		"org.tangled.label.listDefinitions":   labelList,
		"org.tangled.temp.review.listPatches": patchList("1", headOne, "2026-01-02T04:00:00Z"),
	}}
	client := newClient(t, api)

	first, err := client.ListOpenMergeRequests(t.Context(), repoRef(t))
	require.NoError(err)
	require.Len(first, 1)
	mr := first[0]
	assert.Equal(7, mr.Number)
	assert.Equal("open", mr.State)
	assert.Equal("author.example", mr.Author)
	assert.Equal([]string{"did:plc:nohandle"}, mr.Assignees, "an account without a verified handle keeps its DID")
	assert.Equal("https://tangled.org/owner.example/widgets/pulls/7", mr.URL)
	assert.Equal("main", mr.BaseBranch)
	assert.Equal("gears", mr.HeadBranch)
	assert.Equal(headOne, mr.HeadSHA)
	assert.Equal(baseSHA, mr.BaseSHA)
	assert.Equal("https://tangled.org/author.example/widgets", mr.HeadRepoCloneURL)
	assert.False(mr.HeadRepoCloneURLUnknown)
	assert.Equal(time.Date(2026, 1, 2, 4, 0, 0, 0, time.UTC), mr.UpdatedAt)
	assert.True(mr.LastActivityAt.IsZero(), "the list does not say when the comments were written")
	require.Len(mr.Labels, 2)
	assert.Equal("area:web", mr.Labels[0].Name)
	assert.Equal("8B5CF6", mr.Labels[0].Color)
	assert.Equal("unlisted", mr.Labels[1].Name)

	api.calls = nil
	unchanged, err := client.ListOpenMergeRequests(t.Context(), repoRef(t))
	require.NoError(err)
	assert.Equal(headOne, unchanged[0].HeadSHA)
	assert.True(unchanged[0].HeadRepoCloneURLUnknown, "a renamed fork must not get its old address back")
	assert.NotContains(api.calls, "org.tangled.temp.review.listPatches")

	api.replies["org.tangled.repo.listPulls"] = pullList("2")
	api.replies["org.tangled.temp.review.listPatches"] = patchList("2", headTwo, "2026-01-03T00:00:00Z")
	pushed, err := client.ListOpenMergeRequests(t.Context(), repoRef(t))
	require.NoError(err)
	assert.Equal(headTwo, pushed[0].HeadSHA)
	assert.Equal(time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC), pushed[0].UpdatedAt)
}

func ticketView(state, targetBranch string) string {
	return `{"output":{"uri":"at://` + repoDID + `/org.tangled.track.ticket/7","author":{"did":"` + authorDID + `","handle":"author.example"},
		"title":{"text":"Add gears"},"state":"` + state + `","targetBranch":"` + targetBranch + `","createdAt":"2026-01-02T03:04:05Z"},"data":{}}`
}

const stateEvents = `{"output":{"events":[
	{"$type":"org.tangled.temp.track.listTicketEvents#eventStateChanged","actor":"did:plc:other","createdAt":"2026-01-04T00:00:00Z","state":"closed"},
	{"$type":"org.tangled.temp.track.listTicketEvents#eventStateChanged","actor":"did:plc:other","createdAt":"2026-01-05T00:00:00Z","state":"open"},
	{"$type":"org.tangled.temp.track.listTicketEvents#eventStateChanged","actor":"` + authorDID + `","createdAt":"2026-01-06T00:00:00Z","state":"completed"},
	{"$type":"org.tangled.temp.track.listTicketEvents#eventTitleChanged","actor":"` + authorDID + `","createdAt":"2026-01-03T00:00:00Z","from":{"text":"Gears"},"to":{"text":"Add gears"}},
	{"$type":"org.tangled.temp.track.listTicketEvents#eventMentioned","actor":"` + authorDID + `","createdAt":"2026-01-03T00:00:00Z"}
	]},"data":{` + accountsData + `}}`

func TestCompletedPullRequestIsMergedByWhoCompletedIt(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	client := newClient(t, &fakeAPI{replies: map[string]string{
		"org.tangled.track.getTicketView":         ticketView("completed", "main"),
		"org.tangled.feed.listComments":           `{"total":3,"items":[{"createdAt":"2026-01-07T00:00:00Z"}]}`,
		"org.tangled.temp.track.listTicketEvents": stateEvents,
		"org.tangled.temp.review.listPatches":     patchList("1", headOne, "2026-01-02T04:00:00Z"),
	}})

	mr, err := client.GetMergeRequest(t.Context(), repoRef(t), 7)
	require.NoError(err)

	mergedAt := time.Date(2026, 1, 6, 0, 0, 0, 0, time.UTC)
	assert.Equal("merged", mr.State)
	assert.Equal("author.example", mr.MergedBy)
	require.NotNil(mr.MergedAt)
	assert.Equal(mergedAt, *mr.MergedAt)
	assert.Equal(3, mr.CommentCount)
	assert.Equal(time.Date(2026, 1, 7, 0, 0, 0, 0, time.UTC), mr.LastActivityAt)
	assert.Equal(time.Date(2026, 1, 2, 4, 0, 0, 0, time.UTC), mr.UpdatedAt)
}

func TestReopenedTicketsCountTheReopenAsActivityAndAreNotClosed(t *testing.T) {
	reopenedAt := time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)
	replies := func(target string) map[string]string {
		return map[string]string{
			"org.tangled.track.getTicketView":         ticketView("open", target),
			"org.tangled.feed.listComments":           `{"total":0,"items":[]}`,
			"org.tangled.temp.track.listTicketEvents": stateEvents,
			"org.tangled.temp.review.listPatches":     patchList("1", headOne, "2026-01-02T04:00:00Z"),
		}
	}

	mr, err := newClient(t, &fakeAPI{replies: replies("main")}).GetMergeRequest(t.Context(), repoRef(t), 7)
	require.NoError(t, err)
	assert.Equal(t, reopenedAt, mr.LastActivityAt)
	assert.Equal(t, time.Date(2026, 1, 2, 4, 0, 0, 0, time.UTC), mr.UpdatedAt)
	assert.Nil(t, mr.ClosedAt)

	issue, err := newClient(t, &fakeAPI{replies: replies("")}).GetIssue(t.Context(), repoRef(t), 7)
	require.NoError(t, err)
	assert.Equal(t, reopenedAt, issue.LastActivityAt)
	assert.Nil(t, issue.ClosedAt)
	assert.Empty(t, issue.ClosedBy)
}

func TestTimelineReadsEveryPageOrFails(t *testing.T) {
	const otherData = `"did:plc:other":{"org.tangled.actor.profile:.repo":{"blue.microcosm.identity.resolveMiniDoc":{"handle":"other.example"}}}`
	comment := func(uri, editor string) string {
		return `{"uri":"` + uri + `","editor":"` + editor + `","body":{"text":"hi"},"createdAt":"2026-01-02T05:00:00Z"}`
	}
	event := func(actor, at, state string) string {
		return `{"$type":"org.tangled.temp.track.listTicketEvents#eventStateChanged","actor":"` + actor + `","createdAt":"` + at + `","state":"` + state + `"}`
	}
	pages := map[string]string{
		"org.tangled.feed.listComments":              `{"output":{"cursor":"c2","items":[` + comment("at://c/1", authorDID) + `]},"data":{` + accountsData + `}}`,
		"org.tangled.feed.listComments@c2":           `{"output":{"items":[` + comment("at://c/2", "did:plc:other") + `]},"data":{` + otherData + `}}`,
		"org.tangled.temp.track.listTicketEvents":    `{"output":{"cursor":"e2","events":[` + event(authorDID, "2026-01-03T00:00:00Z", "closed") + `]},"data":{` + accountsData + `}}`,
		"org.tangled.temp.track.listTicketEvents@e2": `{"output":{"events":[` + event("did:plc:other", "2026-01-04T00:00:00Z", "open") + `]},"data":{` + otherData + `}}`,
	}

	events, err := newClient(t, &fakeAPI{replies: pages}).ListIssueEvents(t.Context(), repoRef(t), 7)
	require.NoError(t, err)
	var got []string
	for _, event := range events {
		got = append(got, event.EventType+" "+event.Author)
	}
	assert.Equal(t, []string{
		"issue_comment author.example", "issue_comment other.example", "closed author.example", "reopened other.example",
	}, got)

	for _, second := range []string{"org.tangled.feed.listComments@c2", "org.tangled.temp.track.listTicketEvents@e2"} {
		broken := maps.Clone(pages)
		delete(broken, second)
		_, err := newClient(t, &fakeAPI{replies: broken}).ListIssueEvents(t.Context(), repoRef(t), 7)
		require.Error(t, err, second)
	}
}

func TestTicketKindDecidesWhichReadFindsIt(t *testing.T) {
	for name, target := range map[string]string{"pull request": "main", "issue": ""} {
		t.Run(name, func(t *testing.T) {
			client := newClient(t, &fakeAPI{replies: map[string]string{
				"org.tangled.track.getTicketView":         ticketView("open", target),
				"org.tangled.feed.listComments":           `{"total":0,"items":[]}`,
				"org.tangled.temp.track.listTicketEvents": `{"output":{"events":[]},"data":{}}`,
				"org.tangled.temp.review.listPatches":     patchList("1", headOne, "2026-01-02T04:00:00Z"),
			}})

			_, pullErr := client.GetMergeRequest(t.Context(), repoRef(t), 7)
			_, issueErr := client.GetIssue(t.Context(), repoRef(t), 7)

			if target != "" {
				require.NoError(t, pullErr)
				require.ErrorIs(t, issueErr, platform.ErrNotFound)
			} else {
				require.ErrorIs(t, pullErr, platform.ErrNotFound)
				require.NoError(t, issueErr)
			}
		})
	}
}

func TestTimelineThreadsRepliesAndKeepsTicketHistory(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	comments := `{"output":{"items":[
		{"uri":"at://c/1","editor":"` + authorDID + `","body":{"text":"first"},"createdAt":"2026-01-02T05:00:00Z"},
		{"uri":"at://c/2","editor":"` + authorDID + `","body":{"text":"second"},"replyTo":{"uri":"at://c/1"},"createdAt":"2026-01-02T06:00:00Z"},
		{"uri":"at://c/3","editor":"` + authorDID + `","body":{"text":"third"},"replyTo":{"uri":"at://c/2"},"createdAt":"2026-01-02T07:00:00Z"}
		]},"data":{` + accountsData + `}}`
	client := newClient(t, &fakeAPI{replies: map[string]string{
		"org.tangled.feed.listComments":           comments,
		"org.tangled.temp.track.listTicketEvents": stateEvents,
	}})

	events, err := client.ListMergeRequestEvents(t.Context(), repoRef(t), 7)
	require.NoError(err)
	var kinds []string
	keys := map[string]bool{}
	for _, event := range events {
		kinds = append(kinds, event.EventType)
		keys[event.DedupeKey] = true
	}
	// Sync writes the merge itself, and mentions have no event in Forge.
	assert.Equal([]string{"issue_comment", "issue_comment", "issue_comment", "closed", "reopened", "renamed_title"}, kinds)
	assert.Len(keys, len(events), "every event needs its own key")
	assert.Equal("at://c/1", events[2].ThreadID)
	assert.JSONEq(`{"previous_title":"Gears","current_title":"Add gears"}`, events[5].MetadataJSON)

	issueEvents, err := client.ListIssueEvents(t.Context(), repoRef(t), 7)
	require.NoError(err)
	assert.Equal("closed", issueEvents[5].EventType, "a completed issue is closed, not merged")
}

func TestRepositoryKeepsItsDIDAndCurrentRoute(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	record := `{"uri":"at://` + repoDID + `/org.tangled.repo.manifest/self","defaultBranch":"main","value":{
		"declaration":{"owner":"` + ownerDID + `","name":"Gadgets"},"visibility":"private","createdAt":"2026-01-01T00:00:00Z"}}`
	api := &fakeAPI{replies: map[string]string{
		"org.tangled.repo.getRepoByRepoDid":      record,
		"org.tangled.temp.identity.resolveActor": `{"actor":{"did":"` + ownerDID + `","handle":"new-owner.example"}}`,
	}}

	repo, err := newClient(t, api).GetRepository(t.Context(), repoRef(t))
	require.NoError(err)

	did, ok := repo.Ref.Key.DID()
	require.True(ok)
	assert.Equal(repoDID, did)
	assert.Equal("new-owner.example/gadgets", repo.Ref.RepoPath)
	assert.Equal("https://tangled.org/new-owner.example/gadgets", repo.CloneURL)
	assert.Equal("main", repo.DefaultBranch)
	require.NotNil(repo.Private)
	assert.True(*repo.Private)
	require.NoError(platform.ValidateCanonicalRepoRef(repo.Ref))
}

func TestRateLimitIsReportedAsRateLimited(t *testing.T) {
	client := newClient(t, &fakeAPI{status: http.StatusTooManyRequests})
	_, err := client.ListOpenIssues(t.Context(), repoRef(t))
	require.ErrorIs(t, err, platform.ErrRateLimited)
}
