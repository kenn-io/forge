package syncertest

import (
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/gitclone"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/platform"
	"go.kenn.io/forge/platform/tangled"
)

// noCLI is a machine without the tangled CLI. Sync never writes.
func noCLI(context.Context, string, ...string) ([]byte, error) {
	return nil, tangled.ErrCLINotInstalled
}

// tangledTicketAPI serves one repository with one pull request whose state
// the test changes between syncs.
type tangledTicketAPI struct {
	state string
	// head is the submitted commit, when there is a patch. patchLost makes
	// Tangled leave the patch out of an otherwise successful answer.
	head string
	// base is the commit the patch applies to, or a placeholder when empty.
	base      string
	patchLost bool
	// patchedAt is when the patch was made, in the pull request's own second
	// when empty.
	patchedAt string
	// issues is how many open issues the repository has, numbered from 101.
	issues int
	calls  map[string]int
	// commentsLost makes Tangled leave comments out of the full list.
	commentsLost bool
	// comments is how many comments each ticket has, one when zero.
	comments int
}

func (a *tangledTicketAPI) RoundTrip(r *http.Request) (*http.Response, error) {
	const (
		repo  = "did:plc:repowidgets"
		owner = "did:plc:owner"
		uri   = "at://" + repo + "/org.tangled.track.ticket/7"
		value = `"title":{"text":"Add gears"},"targetBranch":"main","createdAt":"2026-01-02T03:04:05Z"`
	)
	name := strings.TrimPrefix(r.URL.Path, "/xrpc/")
	enriched, target := name == "org.tangled.query.enrichResponse", ""
	countsPatches := false
	if enriched {
		var body struct {
			XRPC   string `json:"xrpc"`
			Params struct {
				URI string `json:"uri"`
			} `json:"params"`
			Enrich []struct {
				Source string `json:"source"`
				Type   string `json:"type"`
			} `json:"enrich"`
		}
		if err := json.UnmarshalRead(r.Body, &body); err != nil {
			return nil, err
		}
		name, target = body.XRPC, body.Params.URI
		for _, link := range body.Enrich {
			if link.Source == "org.tangled.review.patch:subject" && link.Type == "org.tangled.query.enrichResponse#count" {
				countsPatches = true
			}
		}
	}
	if a.calls == nil {
		a.calls = make(map[string]int)
	}
	a.calls[name]++
	reply, data := `{"items":[],"total":0}`, `{}`
	switch name {
	case "org.tangled.repo.listIssues":
		items := make([]string, 0, a.issues)
		for i := range a.issues {
			items = append(items, `{"uri":"at://`+repo+`/org.tangled.track.ticket/`+strconv.Itoa(101+i)+`","author":"`+owner+`","state":"open","commentCount":1,"value":{"title":{"text":"Fix gears"},"createdAt":"2026-01-02T03:04:05Z"}}`)
		}
		reply = `{"items":[` + strings.Join(items, ",") + `]}`
	case "org.tangled.temp.review.listPatches":
		switch {
		case a.patchLost:
			reply = `{"items":[],"total":1}`
		case a.head != "":
			patchedAt := a.patchedAt
			if patchedAt == "" {
				patchedAt = "2026-01-02T03:04:05Z"
			}
			base := a.base
			if base == "" {
				base = strings.Repeat("b", 40)
			}
			reply = `{"total":1,"items":[{"value":{"base":{"oid":"` + base + `"},"head":{"oid":"` + a.head + `"},"createdAt":"` + patchedAt + `"}}]}`
		}
	case "org.tangled.repo.getRepoByRepoDid", "org.tangled.temp.repo.getRepoByName":
		reply = `{"uri":"at://` + repo + `/org.tangled.repo.manifest/self","git":{"defaultBranch":"main","isEmpty":false},"value":{"declaration":{"owner":"` + owner + `","name":"widgets"},"createdAt":"2026-01-01T00:00:00Z"}}`
	case "org.tangled.temp.identity.resolveActor":
		reply = `{"actor":{"did":"` + owner + `","handle":"owner.example"}}`
	case "org.tangled.repo.listPulls":
		if a.state == "open" {
			reply = `{"items":[{"uri":"` + uri + `","author":"` + owner + `","state":"open","commentCount":1,"value":{` + value + `}}]}`
			if a.head != "" && countsPatches {
				data = `{"` + uri + `":{"org.tangled.review.patch:subject":{"org.tangled.query.enrichResponse#count":1}}}`
			}
		}
	case "org.tangled.track.getTicketView":
		if target != uri {
			// Issues are closed once they leave the open list.
			state := "closed"
			if a.issues > 0 {
				state = "open"
			}
			reply = `{"state":"` + state + `","author":{"did":"` + owner + `","handle":"owner.example"},"title":{"text":"Fix gears"},"createdAt":"2026-01-02T03:04:05Z"}`
			break
		}
		reply = `{"state":` + strconv.Quote(a.state) + `,"author":{"did":"` + owner + `","handle":"owner.example"},` + value + `}`
	case "org.tangled.temp.track.listTicketEvents":
		reply = `{"events":[{"$type":"org.tangled.temp.track.listTicketEvents#eventStateChanged","actor":"` + owner + `","createdAt":"2026-01-05T00:00:00Z","state":"closed"}]}`
	case "org.tangled.feed.listComments":
		if enriched && a.commentsLost {
			reply = `{"total":1,"items":[]}`
			break
		}
		comments := make([]string, 0, max(a.comments, 1))
		for i := range cap(comments) {
			comments = append(comments, `{"uri":"at://c/`+strconv.Itoa(1+i)+`","editor":"`+owner+`","body":{"text":"hello"},"createdAt":"2026-01-04T00:00:00Z"}`)
		}
		reply = `{"total":` + strconv.Itoa(len(comments)) + `,"items":[` + strings.Join(comments, ",") + `]}`
	}
	if enriched {
		reply = `{"output":` + reply + `,"data":` + data + `}`
	}
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(reply)), Request: r}, nil
}

// syncOnce runs one list pass. The syncers here have no budget, so the detail
// queue does not run.
func syncOnce(t *testing.T, syncer *ghclient.Syncer) string {
	t.Helper()
	syncer.RunOnce(t.Context())
	return syncer.Status().LastError
}

func TestTangledSyncFollowsACloseAndAReopen(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	ctx := t.Context()
	d := openTestDB(t)
	api := &tangledTicketAPI{state: "open"}
	provider, err := tangled.NewClient(platform.DefaultTangledHost, api, nil, noCLI)
	require.NoError(err)
	registry, err := platform.NewRegistry(provider)
	require.NoError(err)
	key, err := platform.ParseRepositoryDID("did:plc:repowidgets")
	require.NoError(err)
	repo := ghclient.RepoRef{
		Platform: platform.KindTangled, PlatformHost: platform.DefaultTangledHost,
		Owner: "owner.example", Name: "widgets", RepoPath: "owner.example/widgets", Key: key,
	}
	syncer := ghclient.NewSyncerWithRegistry(registry, d, nil, []ghclient.RepoRef{repo}, time.Minute, nil, nil)

	stateAfterSync := func() (string, time.Time) {
		t.Helper()
		require.Empty(syncOnce(t, syncer))
		mr, err := d.GetMergeRequest(ctx, "tangled", "tangled.org", "owner.example", "widgets", 7)
		require.NoError(err)
		require.NotNil(mr)
		return string(mr.State), mr.LastActivityAt
	}
	state, _ := stateAfterSync()
	assert.Equal("open", state)

	api.state = "closed"
	state, closedActivity := stateAfterSync()
	assert.Equal("closed", state)
	assert.Equal(time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC), closedActivity)

	api.state = "open"
	state, reopenedActivity := stateAfterSync()
	assert.Equal("open", state)
	assert.Equal(closedActivity, reopenedActivity, "a list without comment times must not move activity backwards")

	repos, err := d.ListRepos(ctx)
	require.NoError(err)
	require.Len(repos, 1)
	assert.Equal(key, repos[0].Key)
}

func TestTangledListSyncFetchesASubmittedHeadForItsDiff(t *testing.T) {
	require := require.New(t)
	d := openTestDB(t)
	key, err := platform.ParseRepositoryDID("did:plc:repowidgets")
	require.NoError(err)
	repo := ghclient.RepoRef{
		Platform: platform.KindTangled, PlatformHost: platform.DefaultTangledHost,
		Owner: "owner.example", Name: "widgets", RepoPath: "owner.example/widgets", Key: key,
	}
	ctx := gitclone.WithRepositoryIdentity(t.Context(), platform.RepositoryIdentity{
		Provider: "tangled", PlatformHost: platform.DefaultTangledHost, Key: key,
	})

	work := gitfixture.NewRepository(t, true)
	base := strings.TrimSpace(string(gitfixture.Run(t, work.Dir, "rev-parse", "HEAD")))
	gitfixture.Run(t, work.Dir, "checkout", "-b", "gears")
	gitfixture.Run(t, work.Dir, "commit", "--allow-empty", "-m", "add gears")
	head := strings.TrimSpace(string(gitfixture.Run(t, work.Dir, "rev-parse", "HEAD")))
	// Tangled serves a submitted head by commit ID but advertises no ref for it.
	gitfixture.Run(t, work.Dir, "push", "origin", head+":refs/hidden/7")
	gitfixture.Run(t, work.Remote, "config", "transfer.hideRefs", "refs/hidden")
	gitfixture.Run(t, work.Remote, "config", "uploadpack.allowAnySHA1InWant", "true")
	clones := gitclone.New(t.TempDir(), nil)
	t.Cleanup(clones.Wait)
	require.NoError(clones.EnsureClone(ctx, "tangled", "tangled.org", "owner.example", "widgets", work.Remote))
	cloneDir, err := clones.ClonePathForContext(ctx, "tangled", "tangled.org", "owner.example", "widgets")
	require.NoError(err)
	gitfixture.Run(t, cloneDir, "config", "url."+work.Remote+".insteadOf", "https://tangled.org/owner.example/widgets")

	provider, err := tangled.NewClient(platform.DefaultTangledHost, &tangledTicketAPI{state: "open", head: head, base: base}, nil, noCLI)
	require.NoError(err)
	registry, err := platform.NewRegistry(provider)
	require.NoError(err)
	syncer := ghclient.NewSyncerWithRegistry(registry, d, clones, []ghclient.RepoRef{repo}, time.Minute, nil, nil)
	require.Empty(syncOnce(t, syncer))

	mr, err := d.GetMergeRequest(ctx, "tangled", "tangled.org", "owner.example", "widgets", 7)
	require.NoError(err)
	require.NotNil(mr)
	shas, err := d.GetDiffSHAsByRepoID(ctx, mr.RepoID, 7)
	require.NoError(err)
	require.NotNil(shas)
	require.Equal(head, shas.DiffHeadSHA)
	require.Equal(base, shas.MergeBaseSHA)
}

func TestTangledSyncKeepsAStoredHeadWhenItsPatchIsLost(t *testing.T) {
	require := require.New(t)
	d := openTestDB(t)
	key, err := platform.ParseRepositoryDID("did:plc:repowidgets")
	require.NoError(err)
	repo := ghclient.RepoRef{
		Platform: platform.KindTangled, PlatformHost: platform.DefaultTangledHost,
		Owner: "owner.example", Name: "widgets", RepoPath: "owner.example/widgets", Key: key,
	}
	api := &tangledTicketAPI{state: "open", head: strings.Repeat("a", 40)}
	// Each sync starts a new client, as a restart does, so nothing is remembered.
	syncAfterRestart := func() (string, string, string) {
		provider, err := tangled.NewClient(platform.DefaultTangledHost, api, nil, noCLI)
		require.NoError(err)
		registry, err := platform.NewRegistry(provider)
		require.NoError(err)
		syncErr := syncOnce(t, ghclient.NewSyncerWithRegistry(registry, d, nil, []ghclient.RepoRef{repo}, time.Minute, nil, nil))
		mr, err := d.GetMergeRequest(t.Context(), "tangled", "tangled.org", "owner.example", "widgets", 7)
		require.NoError(err)
		require.NotNil(mr)
		return string(mr.State), mr.PlatformHeadSHA, syncErr
	}
	_, head, syncErr := syncAfterRestart()
	require.Empty(syncErr)
	require.Equal(api.head, head)

	api.patchLost = true
	for _, state := range []string{"open", "closed"} {
		api.state = state
		stored, head, syncErr := syncAfterRestart()
		require.NotEmpty(syncErr, "the lost patch must be reported")
		require.Equal(api.head, head)
		require.Equal("open", stored)
	}

	api.patchLost = false
	stored, head, syncErr := syncAfterRestart()
	require.Empty(syncErr)
	require.Equal("closed", stored)
	require.Equal(api.head, head)
}

func TestTangledSyncFollowsAPullRequestWhoseNewestPatchWasDeleted(t *testing.T) {
	require := require.New(t)
	d := openTestDB(t)
	key, err := platform.ParseRepositoryDID("did:plc:repowidgets")
	require.NoError(err)
	repo := ghclient.RepoRef{
		Platform: platform.KindTangled, PlatformHost: platform.DefaultTangledHost,
		Owner: "owner.example", Name: "widgets", RepoPath: "owner.example/widgets", Key: key,
	}
	first, second := strings.Repeat("a", 40), strings.Repeat("c", 40)
	api := &tangledTicketAPI{state: "open", head: second, patchedAt: "2026-01-03T00:00:00Z"}
	provider, err := tangled.NewClient(platform.DefaultTangledHost, api, nil, noCLI)
	require.NoError(err)
	registry, err := platform.NewRegistry(provider)
	require.NoError(err)
	syncer := ghclient.NewSyncerWithRegistry(registry, d, nil, []ghclient.RepoRef{repo}, time.Minute, nil, nil)
	require.Empty(syncOnce(t, syncer))

	api.state, api.head, api.patchedAt = "closed", first, ""
	require.Empty(syncOnce(t, syncer))

	mr, err := d.GetMergeRequest(t.Context(), "tangled", "tangled.org", "owner.example", "widgets", 7)
	require.NoError(err)
	require.NotNil(mr)
	require.Equal("closed", string(mr.State))
	require.Equal(first, mr.PlatformHeadSHA)
	require.Equal(time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC), mr.UpdatedAt, "the stored time must not move backwards")
}

func TestTangledListSyncLeavesIssueTimelinesToTheDetailQueue(t *testing.T) {
	require := require.New(t)
	d := openTestDB(t)
	key, err := platform.ParseRepositoryDID("did:plc:repowidgets")
	require.NoError(err)
	repo := ghclient.RepoRef{
		Platform: platform.KindTangled, PlatformHost: platform.DefaultTangledHost,
		Owner: "owner.example", Name: "widgets", RepoPath: "owner.example/widgets", Key: key,
	}
	api := &tangledTicketAPI{state: "closed", issues: 5}
	provider, err := tangled.NewClient(platform.DefaultTangledHost, api, nil, noCLI)
	require.NoError(err)
	registry, err := platform.NewRegistry(provider)
	require.NoError(err)
	syncer := ghclient.NewSyncerWithRegistry(registry, d, nil, []ghclient.RepoRef{repo}, time.Minute, nil, nil)

	require.Empty(syncOnce(t, syncer))

	require.Zero(api.calls["org.tangled.feed.listComments"], "a list that reads every timeline can outgrow the hourly budget")
	require.Equal(5, syncer.Status().DetailRefreshOverdue, "the detail queue must still have every issue to read")
}

func TestTangledItemsAreReadOnceMoreAfterTheyClose(t *testing.T) {
	for name, readWhileOpen := range map[string]bool{"never read while open": false, "read while open": true} {
		t.Run(name, func(t *testing.T) {
			require := require.New(t)
			d := openTestDB(t)
			key, err := platform.ParseRepositoryDID("did:plc:repowidgets")
			require.NoError(err)
			repo := ghclient.RepoRef{
				Platform: platform.KindTangled, PlatformHost: platform.DefaultTangledHost,
				Owner: "owner.example", Name: "widgets", RepoPath: "owner.example/widgets", Key: key,
			}
			api := &tangledTicketAPI{
				state: "open", head: strings.Repeat("a", 40), issues: 1, commentsLost: !readWhileOpen,
			}
			provider, err := tangled.NewClient(platform.DefaultTangledHost, api, nil, noCLI)
			require.NoError(err)
			registry, err := platform.NewRegistry(provider)
			require.NoError(err)
			syncer := ghclient.NewSyncerWithRegistry(registry, d, nil, []ghclient.RepoRef{repo}, time.Minute, nil,
				map[string]*ghclient.SyncBudget{
					ghclient.RateBucketKey("tangled", "tangled.org", "host"): ghclient.NewSyncBudget(1000),
				})
			type stored struct {
				state    string
				read     bool
				comments int
			}
			items := func() [2]stored {
				issue, err := d.GetIssue(t.Context(), "tangled", "tangled.org", "owner.example", "widgets", 101)
				require.NoError(err)
				require.NotNil(issue)
				issueEvents, err := d.ListIssueEvents(t.Context(), issue.ID)
				require.NoError(err)
				pull, err := d.GetMergeRequest(t.Context(), "tangled", "tangled.org", "owner.example", "widgets", 7)
				require.NoError(err)
				require.NotNil(pull)
				pullEvents, err := d.ListMREvents(t.Context(), pull.ID)
				require.NoError(err)
				out := [2]stored{
					{state: issue.State, read: issue.DetailFetchedAt != nil},
					{state: string(pull.State), read: pull.DetailFetchedAt != nil},
				}
				for _, event := range issueEvents {
					if event.EventType == "issue_comment" {
						out[0].comments++
					}
				}
				for _, event := range pullEvents {
					if event.EventType == "issue_comment" {
						out[1].comments++
					}
				}
				return out
			}
			both := func(item stored) [2]stored { return [2]stored{item, item} }
			opened := stored{state: "open"}
			if readWhileOpen {
				opened = stored{state: "open", read: true, comments: 1}
			}
			syncer.RunOnce(t.Context())
			require.Equal(both(opened), items())

			// The close follows the read above, though Tangled dates it earlier:
			// its clock says nothing about what Forge has read. The comments fail
			// to load at first, which must neither hide the close nor end the retries.
			api.state, api.issues, api.commentsLost, api.comments = "closed", 0, true, 2
			closed := opened
			closed.state = "closed"
			for range 2 {
				syncer.RunOnce(t.Context())
				require.Equal(both(closed), items())
			}

			api.commentsLost = false
			syncer.RunOnce(t.Context())
			require.Equal(both(stored{state: "closed", read: true, comments: 2}), items())
			reads := api.calls["org.tangled.feed.listComments"]
			syncer.RunOnce(t.Context())
			require.Equal(reads, api.calls["org.tangled.feed.listComments"], "a closed item needs no read after its final one")
		})
	}
}
