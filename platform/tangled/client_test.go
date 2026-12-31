package tangled_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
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
// under the inner method's name, with only the payloads they ask for, and
// calls records every name in order. A
// request that sends a cursor is answered under "name@cursor".
type fakeAPI struct {
	replies map[string]string
	status  int
	mu      sync.Mutex
	calls   []string
	// failing names methods that answer 503.
	failing map[string]bool
}

func (f *fakeAPI) RoundTrip(r *http.Request) (*http.Response, error) {
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	name, ticket := strings.TrimPrefix(r.URL.Path, "/xrpc/"), ""
	enriched := name == "org.tangled.query.enrichResponse"
	var links []payloadLink
	if enriched {
		var body struct {
			XRPC   string `json:"xrpc"`
			Params struct {
				Cursor string `json:"cursor"`
				Ticket string `json:"ticket"`
			} `json:"params"`
			Enrich []payloadLink `json:"enrich"`
		}
		if err := json.UnmarshalRead(r.Body, &body); err != nil {
			return nil, err
		}
		links = body.Enrich
		name, ticket = body.XRPC, body.Params.Ticket[strings.LastIndex(body.Params.Ticket, "/")+1:]
		if body.Params.Cursor != "" {
			name += "@" + body.Params.Cursor
		}
	}
	if ticket != "" && f.failing[name+" "+ticket] {
		name += " " + ticket
	}
	f.mu.Lock()
	f.calls = append(f.calls, name)
	f.mu.Unlock()
	reply, ok := f.replies[name]
	status := http.StatusOK
	switch {
	case f.status != 0:
		status = f.status
	case f.failing[name]:
		status, reply = http.StatusServiceUnavailable, `{}`
	case !ok:
		status, reply = http.StatusNotFound, `{"error":"RecordNotFound","message":"record not found"}`
	case enriched:
		var err error
		if reply, err = keepRequested(reply, links); err != nil {
			return nil, err
		}
	}
	return &http.Response{
		StatusCode: status, Header: make(http.Header),
		Body: io.NopCloser(strings.NewReader(reply)), Request: r,
	}, nil
}

type payloadLink struct {
	Source string `json:"source"`
	Type   string `json:"type"`
}

// keepRequested drops the payloads that no link asks for, as Tangled does.
func keepRequested(reply string, links []payloadLink) (string, error) {
	var response struct {
		Output jsontext.Value                                  `json:"output"`
		Data   map[string]map[string]map[string]jsontext.Value `json:"data"`
	}
	if err := json.Unmarshal([]byte(reply), &response); err != nil {
		return "", err
	}
	for _, sources := range response.Data {
		for source, payloads := range sources {
			maps.DeleteFunc(payloads, func(kind string, _ jsontext.Value) bool {
				return !slices.Contains(links, payloadLink{Source: source, Type: kind})
			})
		}
	}
	kept, err := json.Marshal(response)
	return string(kept), err
}

// noCLI is a machine without the tangled CLI. Reads never need it.
func noCLI(context.Context, string, ...string) ([]byte, error) {
	return nil, tangled.ErrCLINotInstalled
}

func newClient(t *testing.T, api *fakeAPI) *tangled.Client {
	t.Helper()
	client, err := tangled.NewClient("tangled.org", api, nil, noCLI)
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
	assert.Equal("closed:2026-01-06T00:00:00Z", issueEvents[5].DedupeKey, "close detection stores the same closure under this key")
}

func TestRepositoryKeepsItsDIDAndCurrentRoute(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	record := `{"uri":"at://` + repoDID + `/org.tangled.repo.manifest/self","git":{"defaultBranch":"main","isEmpty":false},"value":{
		"declaration":{"owner":"` + ownerDID + `","name":"Gadgets"},"visibility":"private","createdAt":"2026-01-01T00:00:00Z"}}`
	api := &fakeAPI{replies: map[string]string{
		"org.tangled.repo.getRepoByRepoDid":      record,
		"org.tangled.temp.repo.getRepoByName":    record,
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

func TestInterruptedPullRequestListKeepsThePatchesItRead(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	const patches = "org.tangled.temp.review.listPatches"
	item := func(number string) string {
		return `{"uri":"at://` + repoDID + `/org.tangled.track.ticket/` + number + `","author":"` + authorDID + `","state":"open","value":{"targetBranch":"main","createdAt":"2026-01-02T03:04:05Z"}}`
	}
	count := func(number string) string {
		return `"at://` + repoDID + `/org.tangled.track.ticket/` + number + `":{"org.tangled.review.patch:subject":{"org.tangled.query.enrichResponse#count":1}}`
	}
	api := &fakeAPI{
		replies: map[string]string{
			"org.tangled.repo.listPulls": `{"output":{"items":[` + item("7") + `,` + item("8") + `]},"data":{` + count("7") + `,` + count("8") + `}}`,
			patches:                      patchList("1", headOne, "2026-01-02T04:00:00Z"),
		},
		failing: map[string]bool{patches + " 8": true},
	}
	client := newClient(t, api)
	_, err := client.ListOpenMergeRequests(t.Context(), repoRef(t))
	require.Error(err)

	api.failing, api.calls = nil, nil
	pulls, err := client.ListOpenMergeRequests(t.Context(), repoRef(t))
	require.NoError(err)
	reads := 0
	for _, call := range api.calls {
		if call == patches {
			reads++
		}
	}
	assert.Equal(1, reads, "only the patch that failed is read again")
	require.Len(pulls, 2)
	for _, pull := range pulls {
		assert.Equal(headOne, pull.HeadSHA)
		assert.Equal("https://tangled.org/author.example/widgets", pull.HeadRepoCloneURL, "no list has delivered this address yet")
	}
}

func TestListsSurviveALabelFailure(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	api := &fakeAPI{replies: map[string]string{
		"org.tangled.repo.listPulls":          pullList("1"),
		"org.tangled.repo.listIssues":         strings.ReplaceAll(pullList("0"), `"targetBranch":"main",`, ""),
		"org.tangled.label.listDefinitions":   labelList,
		"org.tangled.temp.review.listPatches": patchList("1", headOne, "2026-01-02T04:00:00Z"),
	}}
	client := newClient(t, api)
	_, err := client.ListOpenMergeRequests(t.Context(), repoRef(t))
	require.NoError(err)

	api.failing = map[string]bool{"org.tangled.label.listDefinitions": true}
	pulls, err := client.ListOpenMergeRequests(t.Context(), repoRef(t))
	require.NoError(err)
	require.Len(pulls, 1)
	assert.Equal("area:web", pulls[0].Labels[0].Name)
	issues, err := client.ListOpenIssues(t.Context(), repoRef(t))
	require.NoError(err)
	require.Len(issues, 1)
	assert.Equal("area:web", issues[0].Labels[0].Name)
}

func TestAPullRequestWithAMalformedPatchIsNotRead(t *testing.T) {
	good := patchList("1", headOne, "2026-01-02T04:00:00Z")
	malformed := map[string]string{
		"no source branch": strings.Replace(good, `"branch":"gears"`, `"branch":""`, 1),
		"no source repo":   strings.Replace(good, `"repo":"`+forkDID+`"`, `"repo":""`, 1),
		"no base":          strings.Replace(good, baseSHA, "", 1),
	}
	for _, head := range []string{"", "--all", "HEAD", "refs/heads/main", headOne[:12]} {
		malformed["head "+head] = patchList("1", head, "2026-01-02T04:00:00Z")
	}
	for name, patches := range malformed {
		client := newClient(t, &fakeAPI{replies: map[string]string{
			"org.tangled.repo.listPulls":              pullList("1"),
			"org.tangled.track.getTicketView":         ticketView("open", "main"),
			"org.tangled.feed.listComments":           `{"items":[]}`,
			"org.tangled.temp.track.listTicketEvents": `{"output":{"events":[]},"data":{}}`,
			"org.tangled.temp.review.listPatches":     patches,
		}})
		pulls, err := client.ListOpenMergeRequests(t.Context(), repoRef(t))
		require.NoError(t, err, "one malformed patch must not cost the rest of the list")
		assert.Empty(t, pulls, name)
		_, err = client.GetMergeRequest(t.Context(), repoRef(t), 7)
		require.ErrorContains(t, err, "could not load the latest patch", name)
	}
}

func TestAPatchWithoutASourceKeepsItsCommits(t *testing.T) {
	patches := strings.Replace(patchList("1", headOne, "2026-01-02T04:00:00Z"), `"source":{"repo":"`+forkDID+`","branch":"gears"},`, "", 1)
	pulls, err := newClient(t, &fakeAPI{replies: map[string]string{
		"org.tangled.repo.listPulls":          pullList("1"),
		"org.tangled.temp.review.listPatches": patches,
	}}).ListOpenMergeRequests(t.Context(), repoRef(t))
	require.NoError(t, err)
	require.Len(t, pulls, 1)
	assert.Equal(t, headOne, pulls[0].HeadSHA)
	assert.Empty(t, pulls[0].HeadBranch)
	assert.True(t, pulls[0].HeadRepoCloneURLUnknown)
}

func TestRepositoriesAreNeverReadWithoutTheirDefaultBranch(t *testing.T) {
	const record = `{"uri":"at://` + repoDID + `/org.tangled.repo.manifest/self","value":{"declaration":{"owner":"` + ownerDID + `","name":"Widgets"}}`
	api := &fakeAPI{replies: map[string]string{
		"org.tangled.temp.identity.resolveActor": `{"actor":{"did":"` + ownerDID + `","handle":"owner.example"}}`,
		"org.tangled.repo.getRepoByRepoDid":      record + `}`,
		// Lists carry no Git information.
		"org.tangled.repo.listRepos":          `{"output":{"total":1,"items":[` + record + `}]},"data":{}}`,
		"org.tangled.temp.repo.getRepoByName": record + `,"git":{"defaultBranch":"trunk","isEmpty":true}}`,
	}}
	client := newClient(t, api)
	byName := repoRef(t)
	byName.Key = platform.RepositoryKey{}

	listed, err := client.ListRepositories(t.Context(), "owner.example", platform.RepositoryListOptions{})
	require.NoError(t, err)
	require.Len(t, listed, 1)
	assert.Equal(t, "trunk", listed[0].DefaultBranch)
	for _, ref := range []platform.RepoRef{repoRef(t), byName} {
		repo, err := client.GetRepository(t.Context(), ref)
		require.NoError(t, err)
		assert.Equal(t, listed[0], repo)
	}

	for reply, message := range map[string]string{
		record + `}`:                            "default branch",
		record + `,"git":{"defaultBranch":""}}`: "default branch",
		strings.Replace(record, repoDID, forkDID, 1) + `,"git":{"defaultBranch":"trunk"}}`: "not " + repoDID,
	} {
		api.replies["org.tangled.temp.repo.getRepoByName"] = reply
		_, err = client.GetRepository(t.Context(), repoRef(t))
		require.ErrorContains(t, err, message)
		_, err = client.ListRepositories(t.Context(), "owner.example", platform.RepositoryListOptions{})
		require.ErrorContains(t, err, message)
	}
}

func TestClosedTicketWithoutHistoryIsNotReadAsComplete(t *testing.T) {
	for _, state := range []string{"completed", "closed"} {
		for _, target := range []string{"main", ""} {
			client := newClient(t, &fakeAPI{replies: map[string]string{
				"org.tangled.track.getTicketView":         ticketView(state, target),
				"org.tangled.feed.listComments":           `{"items":[]}`,
				"org.tangled.temp.track.listTicketEvents": `{"output":{"events":[]},"data":{}}`,
				"org.tangled.temp.review.listPatches":     patchList("1", headOne, "2026-01-02T04:00:00Z"),
			}})
			var err error
			if target != "" {
				_, err = client.GetMergeRequest(t.Context(), repoRef(t), 7)
			} else {
				_, err = client.GetIssue(t.Context(), repoRef(t), 7)
			}
			require.ErrorContains(t, err, "no state change")
		}
	}
}

func TestCommentsMissingFromTheirListFailTheRead(t *testing.T) {
	comments := func(total string) string {
		return `{"output":{"total":` + total + `,"items":[{"uri":"at://` + authorDID + `/org.tangled.feed.comment/1","body":{"text":"hi"},"createdAt":"2026-01-02T05:00:00Z"}]},"data":{` + accountsData + `}}`
	}
	api := &fakeAPI{replies: map[string]string{
		"org.tangled.feed.listComments":           comments("2"),
		"org.tangled.temp.track.listTicketEvents": `{"output":{"events":[]},"data":{}}`,
	}}
	client := newClient(t, api)
	_, err := client.ListMergeRequestEvents(t.Context(), repoRef(t), 7)
	require.ErrorContains(t, err, "1 of 2 records")

	api.replies["org.tangled.feed.listComments"] = comments("1")
	events, err := client.ListMergeRequestEvents(t.Context(), repoRef(t), 7)
	require.NoError(t, err)
	require.Len(t, events, 1)
	assert.Equal(t, "author.example", events[0].Author, "a comment without an editor belongs to the account in its URI")
}

func TestOnlyTangledSourcesAreForks(t *testing.T) {
	for source, fork := range map[string]bool{
		`{"$type":"org.tangled.repo.defs#sourceTangled","did":"` + forkDID + `"}`:                     true,
		`{"$type":"org.tangled.repo.defs#sourceExternal","uri":"https://forge.example/acme/widgets"}`: false,
		`null`: false,
	} {
		record := `{"uri":"at://` + repoDID + `/org.tangled.repo.manifest/self","git":{"defaultBranch":"main"},"value":{
			"declaration":{"owner":"` + ownerDID + `","name":"widgets"},"source":` + source + `,"createdAt":"2026-01-01T00:00:00Z"}}`
		repo, err := newClient(t, &fakeAPI{replies: map[string]string{
			"org.tangled.repo.getRepoByRepoDid":      record,
			"org.tangled.temp.repo.getRepoByName":    record,
			"org.tangled.temp.identity.resolveActor": `{"actor":{"did":"` + ownerDID + `","handle":"owner.example"}}`,
		}}).GetRepository(t.Context(), repoRef(t))
		require.NoError(t, err)
		assert.Equal(t, fork, repo.Fork, source)
	}
}

func TestIncompleteRepositoryAndLabelListsFail(t *testing.T) {
	repos := `{"output":{"total":2,"items":[{"uri":"at://` + repoDID + `/org.tangled.repo.manifest/self","value":{"declaration":{"owner":"` + ownerDID + `","name":"widgets"}}}]},"data":{}}`
	client := newClient(t, &fakeAPI{replies: map[string]string{
		"org.tangled.temp.identity.resolveActor": `{"actor":{"did":"` + ownerDID + `","handle":"owner.example"}}`,
		"org.tangled.repo.listRepos":             repos,
		"org.tangled.label.listDefinitions":      strings.Replace(labelList, `"items"`, `"total":2,"items"`, 1),
	}})
	_, err := client.ListRepositories(t.Context(), "owner.example", platform.RepositoryListOptions{})
	require.ErrorContains(t, err, "1 of 2 records")
	_, err = client.ListLabels(t.Context(), repoRef(t))
	require.ErrorContains(t, err, "1 of 2 records")
}

func TestIncompleteLabelsStillNameItems(t *testing.T) {
	assert := assert.New(t)
	short := strings.Replace(labelList, `"items"`, `"total":2,"items"`, 1)
	api := &fakeAPI{replies: map[string]string{
		"org.tangled.repo.listPulls":          pullList("1"),
		"org.tangled.label.listDefinitions":   short,
		"org.tangled.temp.review.listPatches": patchList("1", headOne, "2026-01-02T04:00:00Z"),
	}}
	client := newClient(t, api)
	labelNames := func() []string {
		pulls, err := client.ListOpenMergeRequests(t.Context(), repoRef(t))
		require.NoError(t, err)
		require.Len(t, pulls, 1)
		return []string{pulls[0].Labels[0].Name, pulls[0].Labels[1].Name}
	}
	assert.Equal([]string{"area:web", "unlisted"}, labelNames(), "the labels that arrived are used")

	api.replies["org.tangled.label.listDefinitions"] = strings.NewReplacer("area-web", "unlisted", "area:web", "found:later").Replace(short)
	assert.Equal([]string{"area:web", "found:later"}, labelNames(), "remembered labels fill in what is missing")
}

func TestMissingNewestCommentFailsTheItemRead(t *testing.T) {
	client := newClient(t, &fakeAPI{replies: map[string]string{
		"org.tangled.track.getTicketView":         ticketView("open", ""),
		"org.tangled.feed.listComments":           `{"total":1,"items":[]}`,
		"org.tangled.temp.track.listTicketEvents": `{"output":{"events":[]},"data":{}}`,
	}})
	_, err := client.GetIssue(t.Context(), repoRef(t), 7)
	require.ErrorContains(t, err, "newest comment")
}

func TestListKeepsThePatchADetailReadFound(t *testing.T) {
	require := require.New(t)
	api := &fakeAPI{replies: map[string]string{
		"org.tangled.repo.listPulls":              pullList("1"),
		"org.tangled.label.listDefinitions":       labelList,
		"org.tangled.track.getTicketView":         ticketView("open", "main"),
		"org.tangled.feed.listComments":           `{"items":[]}`,
		"org.tangled.temp.track.listTicketEvents": `{"output":{"events":[]},"data":{}}`,
		"org.tangled.temp.review.listPatches":     patchList("1", headOne, "2026-01-02T04:00:00Z"),
	}}
	client := newClient(t, api)
	_, err := client.ListOpenMergeRequests(t.Context(), repoRef(t))
	require.NoError(err)

	// One patch was deleted and another submitted, so the count is the same.
	api.replies["org.tangled.temp.review.listPatches"] = patchList("1", headTwo, "2026-01-02T05:00:00Z")
	_, err = client.GetMergeRequest(t.Context(), repoRef(t), 7)
	require.NoError(err)
	pulls, err := client.ListOpenMergeRequests(t.Context(), repoRef(t))
	require.NoError(err)
	require.Equal(headTwo, pulls[0].HeadSHA)
}

// beforePatchRead calls hook once, before a patch of one ticket is read.
type beforePatchRead struct {
	*fakeAPI
	ticket string
	hook   func()
}

func (b *beforePatchRead) RoundTrip(r *http.Request) (*http.Response, error) {
	if b.hook != nil && r.Body != nil {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		if strings.Contains(string(body), "listPatches") && strings.Contains(string(body), "/"+b.ticket+`"`) {
			hook := b.hook
			b.hook = nil
			hook()
		}
	}
	return b.fakeAPI.RoundTrip(r)
}

func TestOverlappingListKeepsThePatchADetailReadFound(t *testing.T) {
	require := require.New(t)
	uri := func(number string) string { return "at://" + repoDID + "/org.tangled.track.ticket/" + number }
	list := func(numbers ...string) string {
		var items, counts []string
		for _, number := range numbers {
			items = append(items, `{"uri":"`+uri(number)+`","author":"`+authorDID+`","state":"open","value":{"targetBranch":"main","createdAt":"2026-01-02T03:04:05Z"}}`)
			counts = append(counts, `"`+uri(number)+`":{"org.tangled.review.patch:subject":{"org.tangled.query.enrichResponse#count":1}}`)
		}
		return `{"output":{"items":[` + strings.Join(items, ",") + `]},"data":{` + strings.Join(counts, ",") + `}}`
	}
	api := &beforePatchRead{ticket: "8", fakeAPI: &fakeAPI{replies: map[string]string{
		"org.tangled.repo.listPulls":              list("7"),
		"org.tangled.label.listDefinitions":       labelList,
		"org.tangled.track.getTicketView":         ticketView("open", "main"),
		"org.tangled.feed.listComments":           `{"items":[]}`,
		"org.tangled.temp.track.listTicketEvents": `{"output":{"events":[]},"data":{}}`,
		"org.tangled.temp.review.listPatches":     patchList("1", headOne, "2026-01-02T04:00:00Z"),
	}}}
	client, err := tangled.NewClient("tangled.org", api, nil, noCLI)
	require.NoError(err)
	_, err = client.ListOpenMergeRequests(t.Context(), repoRef(t))
	require.NoError(err)

	api.replies["org.tangled.repo.listPulls"] = list("7", "8")
	api.replies["org.tangled.temp.review.listPatches"] = patchList("1", headTwo, "2026-01-02T05:00:00Z")
	api.hook = func() {
		_, err := client.GetMergeRequest(t.Context(), repoRef(t), 7)
		require.NoError(err)
	}
	_, err = client.ListOpenMergeRequests(t.Context(), repoRef(t))
	require.NoError(err)

	pulls, err := client.ListOpenMergeRequests(t.Context(), repoRef(t))
	require.NoError(err)
	require.Equal(headTwo, pulls[0].HeadSHA)
}
