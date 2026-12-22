package github

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBotLogin(t *testing.T) {
	for _, tt := range []struct{ login, typename, want string }{
		{"dependabot", "Bot", "dependabot[bot]"},
		{"dependabot[bot]", "Bot", "dependabot[bot]"},
		{"copilot-pull-request-reviewer", "Bot", "copilot-pull-request-reviewer[bot]"},
		{"copilot-swe-agent", "Bot", "copilot-swe-agent[bot]"},
		{"copilot-swe-agent", "User", "copilot-swe-agent"},
		{"octocat", "User", "octocat"},
		{"acme", "Organization", "acme"},
		{"octocat", "", "octocat"},
	} {
		assert.Equal(t, tt.want, BotLogin(tt.login, tt.typename), "%s %s", tt.typename, tt.login)
	}
}

func TestActorLogin(t *testing.T) {
	for _, tt := range []struct {
		login, accountType string
		id                 int64
		want               string
	}{
		{"Copilot", "Bot", 198982749, "copilot-swe-agent[bot]"},
		{"Copilot", "Bot", 175728472, "copilot-pull-request-reviewer[bot]"},
		{"Copilot", "Bot", 7, "Copilot"},
		{"Copilot", "User", 198982749, "Copilot"},
		{"copilot-swe-agent[bot]", "Bot", 198982749, "copilot-swe-agent[bot]"},
		{"dependabot[bot]", "Bot", 49699333, "dependabot[bot]"},
		{"octocat", "User", 583231, "octocat"},
	} {
		user := &gh.User{Login: &tt.login, Type: &tt.accountType, ID: &tt.id}
		assert.Equal(t, tt.want, ActorLogin(user), "%s %s %d", tt.accountType, tt.login, tt.id)
	}
	assert.Empty(t, ActorLogin(nil))
}

// GitHub gets assignee and reviewer logins back in later requests, so they
// stay as GitHub wrote them.
func TestCopilotAssigneesAndReviewersKeepProviderLogin(t *testing.T) {
	copilot := &gh.User{Login: new("Copilot"), Type: new("Bot"), ID: new(int64(198982749))}
	pr, err := NormalizePullRequest(testRepoRef(), &gh.PullRequest{
		User: copilot, Assignees: []*gh.User{copilot}, RequestedReviewers: []*gh.User{copilot},
	})
	require.NoError(t, err)
	assert.Equal(t, "copilot-swe-agent[bot]", pr.Author)
	assert.Equal(t, []string{"Copilot"}, pr.Assignees)
	assert.Equal(t, []string{"Copilot"}, pr.RequestedReviewers)
}

// loginWithoutType finds an actor selection whose bot logins cannot be told
// from user logins.
var loginWithoutType = regexp.MustCompile(`(actor|author|deletedCommentAuthor|enabledBy) *\{\s*login\s*\}`)

// identityClient serves the responses in order.
func identityClient(t *testing.T, responses ...string) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if !assert.NoError(t, err) || !assert.NotEmpty(t, responses) {
			return
		}
		assert.NotRegexp(t, loginWithoutType, strings.ReplaceAll(string(body), `\n`, " "))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(responses[0]))
		responses = responses[1:]
	}))
	t.Cleanup(srv.Close)
	return &Client{
		now:             time.Now,
		graphQLContext:  func(ctx context.Context) context.Context { return ctx },
		httpClient:      srv.Client(),
		graphQLEndpoint: srv.URL,
	}
}

func TestGraphQLClientReadsUseRESTBotLogins(t *testing.T) {
	const bot = `{"__typename":"Bot","login":"automation"}`
	const want = "automation[bot]"

	t.Run("pull request timeline", func(t *testing.T) {
		c := identityClient(t, `{"data":{"repository":{"pullRequest":{"timelineItems":{"nodes":[
			{"__typename":"CommentDeletedEvent","id":"CDE_1","actor":`+bot+`,"deletedCommentAuthor":`+bot+`},
			{"__typename":"AssignedEvent","id":"AE_1","actor":`+bot+`,"assignee":`+bot+`}
		]}}}}}`)
		events, err := c.ListPullRequestTimelineEvents(t.Context(), "acme", "widget", 7)
		require.NoError(t, err)
		require.Len(t, events, 2)
		assert.Equal(t, want, events[0].Actor)
		assert.Equal(t, want, events[0].DeletedCommentAuthor)
		assert.Equal(t, want, events[1].Actor)
		assert.Equal(t, want, events[1].Assignee)
	})
	t.Run("issue timeline", func(t *testing.T) {
		c := identityClient(t, `{"data":{"repository":{"issue":{"timelineItems":{"nodes":[
			{"__typename":"AssignedEvent","id":"AE_1","actor":`+bot+`,"assignee":`+bot+`}
		]}}}}}`)
		events, err := c.ListIssueTimelineEvents(t.Context(), "acme", "widget", 7)
		require.NoError(t, err)
		require.Len(t, events, 1)
		assert.Equal(t, want, events[0].Actor)
		assert.Equal(t, want, events[0].Assignee)
	})
	t.Run("issue inventory", func(t *testing.T) {
		c := identityClient(t, `{"data":{"repository":{"issues":{"nodes":[
			{"id":"I_1","databaseId":1,"number":7,"state":"OPEN","author":`+bot+`}
		]}}}}`)
		issues, _, _, err := c.ListInventoryIssuesPage(t.Context(), "acme", "widget", "created", "", "")
		require.NoError(t, err)
		require.Len(t, issues, 1)
		assert.Equal(t, want, issues[0].GetUser().GetLogin())
	})
	t.Run("review threads", func(t *testing.T) {
		c := identityClient(t, `{"data":{"repository":{"pullRequest":{"reviewThreads":{"edges":[{"cursor":"c1","node":{
			"id":"PRRT_1","comments":{"nodes":[{"id":"PRRC_1","fullDatabaseId":"3312100450","author":`+bot+`,
				"pullRequestReview":{"databaseId":null,"fullDatabaseId":"6459550240"}}]}}}]}}}}}`)
		threads, err := c.ListPullRequestReviewThreads(t.Context(), "acme", "widget", 7)
		require.NoError(t, err)
		require.Len(t, threads, 1)
		require.Len(t, threads[0].Comments, 1)
		assert.Equal(t, want, threads[0].Comments[0].AuthorLogin)
		assert.Equal(t, int64(6459550240), threads[0].Comments[0].ReviewDatabaseID)
	})
	t.Run("ready for review", func(t *testing.T) {
		c := identityClient(t, `{"data":{"repository":{"pullRequest":{"id":"PR_1"}}}}`,
			`{"data":{"markPullRequestReadyForReview":{"pullRequest":{"databaseId":1,"number":7,"state":"OPEN","author":`+bot+`}}}}`)
		pr, err := c.MarkPullRequestReadyForReview(t.Context(), "acme", "widget", 7)
		require.NoError(t, err)
		assert.Equal(t, want, pr.GetUser().GetLogin())
		assert.Equal(t, "Bot", pr.GetUser().GetType())
	})
	t.Run("auto-merge", func(t *testing.T) {
		c := identityClient(t, `{"data":{"repository":{"pullRequest":{"id":"PR_1","autoMergeRequest":{"enabledBy":`+bot+`}}}}}`)
		state, err := c.PullRequestAutoMergeState(t.Context(), "acme", "widget", 7)
		require.NoError(t, err)
		assert.Equal(t, want, state.EnabledBy)
	})
}
