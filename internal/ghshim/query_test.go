package ghshim

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/procutil"
)

func TestUnsupportedInvocationsDelegate(t *testing.T) {
	assert := assert.New(t)
	t.Parallel()
	for _, args := range [][]string{
		{"auth", "token"},
		{"pr", "checks", "1", "--json", "state"},
		{"pr", "list", "--json", "author"},
		{"pr", "list", "--json", "title", "--jq", ".[].title"},
		{"pr", "list", "--json", "number", "--search", "draft:true"},
		{"pr", "list", "--json", "number", "--limit", "0"},
		{"pr", "list", "--json", "number", "--limit", "1001"},
		{"pr", "view", "branch", "--json", "number"},
		{"pr", "view", "0", "--json", "number"},
		{"pr", "view", "07", "--json", "number"},
		{"pr", "view", "+7", "--json", "number"},
		{"pr", "view", "1", "--json", "number", "--comments"},
		{"pr", "view", "1", "--json", "number", "--state", "open"},
		{"pr", "list"},
		{"pr", "list", "--json", ""},
		{"pr", "list", "--json", "number", "extra"},
		{"issue", "list", "--json", "number"},
		{"issue", "view", "1", "--json", "headRefName"},
		{"issue", "view", "07", "--json", "number"},
		{"issue", "view", "--json", "number"},
	} {
		_, _, ok := Parse(args)
		assert.False(ok, args)
	}
}

// Exercise the real gh exporter against a synthetic GraphQL endpoint. Expected
// bytes come from gh, not a second implementation of its JSON conventions.
func TestJSONMatchesRealGH(t *testing.T) {
	binary, err := exec.LookPath("gh")
	if err != nil {
		t.Skip("gh is not installed")
	}
	repo := db.Repo{Platform: "github", PlatformHost: "github.localhost", Owner: "acme", Name: "widget"}
	nonUTCLoc := func(t *testing.T) *time.Location {
		t.Helper()
		parsed, err := time.Parse(time.RFC3339, "2026-01-01T00:00:00-05:00")
		require.NoError(t, err)
		return parsed.Location()
	}(t)

	t.Run("pull requests", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			command string
			graph   string
			rest    string
			empty   bool
			mutate  func(*db.MergeRequest)
		}{
			{
				name:    "open fork list with labels and escaping",
				command: "list",
				graph:   `{"additions":12,"baseRefName":"main","baseRefOid":"base000","body":"hello\nworld\r\n\t\b\f\u2028\u2029 café 日本語","changedFiles":2,"closed":false,"closedAt":null,"createdAt":"2026-01-01T00:00:00Z","deletions":3,"fullDatabaseId":"9007199254740993","headRefName":"topic","headRefOid":"abc","id":"PR_kwDO7","isCrossRepository":true,"isDraft":true,"labels":{"nodes":[{"id":"LA_1","name":"bug","description":"Something <broken> & \"bad\"","color":"d73a4a"},{"id":"LA_2","name":"docs","description":"","color":"0075ca"}]},"mergeCommit":null,"mergedAt":null,"number":7,"state":"OPEN","title":"Fix <tag> & quote \"","updatedAt":"2026-01-02T00:00:00Z","url":"https://github.localhost/acme/widget/pull/7"}`,
				rest:    `{"id":9007199254740993,"node_id":"PR_kwDO7","number":7,"title":"Fix <tag> & quote \"","body":"hello\nworld\r\n\t\b\f\u2028\u2029 café 日本語","state":"open","html_url":"https://github.localhost/acme/widget/pull/7","draft":true,"additions":12,"deletions":3,"changed_files":2,"merge_commit_sha":"test-merge-sha-ignored","head":{"ref":"topic","sha":"abc","repo":{"clone_url":"https://github.localhost/forker/widget.git"}},"base":{"ref":"main","sha":"base000"},"labels":[{"node_id":"LA_1","name":"bug","description":"Something <broken> & \"bad\"","color":"d73a4a"},{"node_id":"LA_2","name":"docs","description":"","color":"0075ca"}],"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-02T00:00:00Z"}`,
				mutate: func(mr *db.MergeRequest) {
					// Prove non-UTC locations normalize to Z like GitHub GraphQL.
					mr.CreatedAt = mr.CreatedAt.In(nonUTCLoc)
					mr.UpdatedAt = mr.UpdatedAt.In(nonUTCLoc)
				},
			},
			{
				name:    "merged same-repo view with zero diff and empty labels",
				command: "view",
				graph:   `{"additions":0,"baseRefName":"main","baseRefOid":"base000","body":"","changedFiles":0,"closed":true,"closedAt":"2026-01-02T00:00:00Z","createdAt":"2026-01-01T00:00:00Z","deletions":0,"fullDatabaseId":"42","headRefName":"topic","headRefOid":"abc","id":"PR_kwDO8","isCrossRepository":false,"isDraft":false,"labels":{"nodes":[]},"mergeCommit":{"oid":"merge999"},"mergedAt":"2026-01-02T00:00:00Z","number":7,"state":"MERGED","title":"Merged","updatedAt":"2026-01-02T00:00:00Z","url":"https://github.localhost/acme/widget/pull/7"}`,
				rest:    `{"id":42,"node_id":"PR_kwDO8","number":7,"title":"Merged","body":"","state":"closed","html_url":"https://github.localhost/acme/widget/pull/7","additions":0,"deletions":0,"changed_files":0,"merge_commit_sha":"merge999","head":{"ref":"topic","sha":"abc","repo":{"clone_url":"https://github.localhost/acme/widget.git"}},"base":{"ref":"main","sha":"base000"},"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-02T00:00:00Z","closed_at":"2026-01-02T00:00:00Z","merged_at":"2026-01-02T00:00:00Z"}`,
				mutate: func(mr *db.MergeRequest) {
					closedLocal := mr.ClosedAt.In(nonUTCLoc)
					mergedLocal := mr.MergedAt.In(nonUTCLoc)
					mr.ClosedAt = &closedLocal
					mr.MergedAt = &mergedLocal
				},
			},
			{
				name:    "closed unmerged view hides test merge commit sha",
				command: "view",
				graph:   `{"additions":5,"baseRefName":"main","baseRefOid":"base000","body":"closing","changedFiles":1,"closed":true,"closedAt":"2026-01-03T00:00:00Z","createdAt":"2026-01-01T00:00:00Z","deletions":1,"fullDatabaseId":"43","headRefName":"topic","headRefOid":"abc","id":"PR_kwDO9","isCrossRepository":false,"isDraft":false,"labels":{"nodes":[]},"mergeCommit":null,"mergedAt":null,"number":7,"state":"CLOSED","title":"Closed","updatedAt":"2026-01-03T00:00:00Z","url":"https://github.localhost/acme/widget/pull/7"}`,
				rest:    `{"id":43,"node_id":"PR_kwDO9","number":7,"title":"Closed","body":"closing","state":"closed","html_url":"https://github.localhost/acme/widget/pull/7","additions":5,"deletions":1,"changed_files":1,"merge_commit_sha":"stale-test-merge","head":{"ref":"topic","sha":"abc","repo":{"clone_url":"https://github.localhost/acme/widget.git"}},"base":{"ref":"main","sha":"base000"},"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-03T00:00:00Z","closed_at":"2026-01-03T00:00:00Z"}`,
			},
			{
				name:    "empty list",
				command: "list",
				empty:   true,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				require := require.New(t)
				assert := assert.New(t)
				var graphqlHits atomic.Int64
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Host != "api.github.localhost" || r.URL.Path != "/graphql" {
						http.Error(w, "unexpected endpoint", http.StatusInternalServerError)
						return
					}
					graphqlHits.Add(1)
					w.Header().Set("Content-Type", "application/json")
					if tc.command == "list" {
						nodes := tc.graph
						total := 1
						if tc.empty {
							nodes = ""
							total = 0
						}
						fmt.Fprintf(w, `{"data":{"repository":{"pullRequests":{"nodes":[%s],"totalCount":%d,"pageInfo":{"hasNextPage":false}}}}}`, nodes, total)
					} else {
						fmt.Fprintf(w, `{"data":{"repository":{"pullRequest":%s}}}`, tc.graph)
					}
				}))
				defer server.Close()
				args := []string{"pr", tc.command, "--repo", "github.localhost/acme/widget", "--json", Fields, "--json", "number"}
				if tc.command == "view" {
					args = append(args, "7")
				}
				expected := runRealGH(t, binary, server.URL, args)
				require.Positive(graphqlHits.Load(), "real gh must hit the synthetic GraphQL server")

				q, _, ok := Parse(args)
				require.True(ok)
				var pulls []db.MergeRequest
				if !tc.empty {
					var pr gh.PullRequest
					require.NoError(json.Unmarshal([]byte(tc.rest), &pr))
					stored := db.MergeRequest{
						PlatformID: pr.GetID(), PlatformExternalID: pr.GetNodeID(),
						Number: pr.GetNumber(), Title: pr.GetTitle(), Body: pr.GetBody(),
						State: db.MergeRequestState(pr.GetState()), URL: pr.GetHTMLURL(),
						IsDraft: pr.GetDraft(), HeadBranch: pr.GetHead().GetRef(),
						PlatformHeadSHA: pr.GetHead().GetSHA(), BaseBranch: pr.GetBase().GetRef(),
						PlatformBaseSHA:  pr.GetBase().GetSHA(),
						HeadRepoCloneURL: pr.GetHead().GetRepo().GetCloneURL(),
						Additions:        pr.GetAdditions(), Deletions: pr.GetDeletions(),
						FilesChanged: pr.ChangedFiles, MergeCommitSHA: pr.GetMergeCommitSHA(),
						CreatedAt: pr.GetCreatedAt().Time, UpdatedAt: pr.GetUpdatedAt().Time,
					}
					if pr.ClosedAt != nil {
						stored.ClosedAt = &pr.ClosedAt.Time
					}
					if pr.MergedAt != nil {
						// Keep REST's closed state: the stored merge time alone must
						// produce gh's MERGED output.
						stored.MergedAt = &pr.MergedAt.Time
					}
					for _, l := range pr.Labels {
						stored.Labels = append(stored.Labels, db.Label{
							PlatformExternalID: l.GetNodeID(),
							Name:               l.GetName(),
							Description:        l.GetDescription(),
							Color:              l.GetColor(),
						})
					}
					if tc.mutate != nil {
						tc.mutate(&stored)
					}
					pulls = []db.MergeRequest{stored}
				}
				actual, err := Encode(q, repo, pulls)
				require.NoError(err)
				assert.Equal(string(expected), string(actual))
			})
		}
	})

	t.Run("issues", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			graph string
			issue db.Issue
		}{
			{
				name:  "open issue view with labels and escaping",
				graph: `{"__typename":"Issue","body":"line1\nline2\u2028\u2029 <xml> & \"q\"","closed":false,"closedAt":null,"createdAt":"2026-01-01T00:00:00Z","id":"I_kwDO10","labels":{"nodes":[{"id":"LA_1","name":"bug","description":"Crash <here>","color":"d73a4a"}]},"number":10,"state":"OPEN","title":"Issue <10> & more","updatedAt":"2026-01-02T00:00:00Z","url":"https://github.localhost/acme/widget/issues/10"}`,
				issue: db.Issue{
					PlatformExternalID: "I_kwDO10", Number: 10,
					Title: "Issue <10> & more", Body: "line1\nline2\u2028\u2029 <xml> & \"q\"",
					State: "open", URL: "https://github.localhost/acme/widget/issues/10",
					CreatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).In(nonUTCLoc),
					UpdatedAt: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC).In(nonUTCLoc),
					Labels:    []db.Label{{PlatformExternalID: "LA_1", Name: "bug", Description: "Crash <here>", Color: "d73a4a"}},
				},
			},
			{
				name:  "closed issue view with empty labels",
				graph: `{"__typename":"Issue","body":"","closed":true,"closedAt":"2026-01-03T00:00:00Z","createdAt":"2026-01-01T00:00:00Z","id":"I_kwDO11","labels":{"nodes":[]},"number":11,"state":"CLOSED","title":"Done","updatedAt":"2026-01-03T00:00:00Z","url":"https://github.localhost/acme/widget/issues/11"}`,
				issue: db.Issue{
					PlatformExternalID: "I_kwDO11", Number: 11,
					Title: "Done", Body: "", State: "closed",
					URL:       "https://github.localhost/acme/widget/issues/11",
					CreatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
					UpdatedAt: time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC),
					ClosedAt:  new(time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC).In(nonUTCLoc)),
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				require := require.New(t)
				assert := assert.New(t)
				var graphqlHits atomic.Int64
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Host != "api.github.localhost" || r.URL.Path != "/graphql" {
						http.Error(w, "unexpected endpoint", http.StatusInternalServerError)
						return
					}
					graphqlHits.Add(1)
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprintf(w, `{"data":{"repository":{"hasIssuesEnabled":true,"issue":%s}}}`, tc.graph)
				}))
				defer server.Close()
				args := []string{"issue", "view", strconv.Itoa(tc.issue.Number), "--repo", "github.localhost/acme/widget", "--json", IssueFields}
				expected := runRealGH(t, binary, server.URL, args)
				require.Positive(graphqlHits.Load(), "real gh must hit the synthetic GraphQL server")

				q, _, ok := Parse(args)
				require.True(ok)
				actual, err := EncodeIssue(q, tc.issue)
				require.NoError(err)
				assert.Equal(string(expected), string(actual))
			})
		}
	})
}

func runRealGH(t *testing.T, binary, proxyURL string, args []string) []byte {
	t.Helper()
	cmd := procutil.CommandContext(t.Context(), binary, args...)
	// Point FORGE_GH_CONFIG at a nonexistent path so even if gh on PATH is a
	// Forge shim, it delegates directly to the real gh against the fake proxy.
	cmd.Env = append(os.Environ(),
		"GH_TOKEN=fixture", "GITHUB_TOKEN=fixture", "GH_ENTERPRISE_TOKEN=fixture",
		"GH_CONFIG_DIR="+t.TempDir(),
		"FORGE_GH_CONFIG="+filepath.Join(t.TempDir(), "missing.toml"),
		"KENN_FORGE_HOME="+t.TempDir(),
		"HTTP_PROXY="+proxyURL, "HTTPS_PROXY="+proxyURL, "NO_PROXY=",
		"GH_DEBUG=", "GH_FORCE_TTY=", "CLICOLOR_FORCE=", "NO_COLOR=1", "GH_PROMPT_DISABLED=1",
	)
	output, err := cmd.Output()
	require.NoError(t, err)
	return output
}

// Missing or inconsistent stored fields must fail closed so the query delegates
// to gh instead of emitting fabricated defaults.
func TestEncodeRejectsIncompleteOrInconsistentFields(t *testing.T) {
	now := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	repo := db.Repo{Platform: "github", PlatformHost: "github.com", Owner: "acme", Name: "widget"}
	zero := 0
	four := 4
	base := db.MergeRequest{
		PlatformID: 100, PlatformExternalID: "PR_1", Number: 7,
		Title: "Title", URL: "https://github.com/acme/widget/pull/7",
		State: db.MergeRequestStateOpen, HeadBranch: "topic", BaseBranch: "main",
		PlatformHeadSHA: "head1", PlatformBaseSHA: "base1",
		HeadRepoCloneURL: "https://github.com/acme/widget.git",
		CreatedAt:        now, UpdatedAt: now,
	}

	for _, tc := range []struct {
		name   string
		mutate func(*db.MergeRequest)
		field  string
		ok     bool
		want   string
	}{
		{"merged without merge time", func(pr *db.MergeRequest) { pr.State = db.MergeRequestStateMerged; pr.ClosedAt = &now }, "mergedAt", false, ""},
		{"merged without close time", func(pr *db.MergeRequest) { pr.State = db.MergeRequestStateMerged; pr.MergedAt = &now }, "closedAt", false, ""},
		{"closed without close time", func(pr *db.MergeRequest) { pr.State = db.MergeRequestStateClosed }, "closedAt", false, ""},
		{"open with stale close time", func(pr *db.MergeRequest) { pr.State = db.MergeRequestStateOpen; pr.ClosedAt = &now }, "closedAt", false, ""},
		{"merged with times", func(pr *db.MergeRequest) {
			pr.State = db.MergeRequestStateMerged
			pr.MergedAt = &now
			pr.ClosedAt = &now
		}, "mergedAt", true, ""},
		{"closed pull request has no merge time", func(pr *db.MergeRequest) { pr.State = db.MergeRequestStateClosed; pr.ClosedAt = &now }, "mergedAt", true, ""},
		{"open pull request has no close time", func(pr *db.MergeRequest) {}, "closedAt", true, ""},
		{"missing head branch", func(pr *db.MergeRequest) { pr.HeadBranch = "" }, "headRefName", false, ""},
		{"missing base branch", func(pr *db.MergeRequest) { pr.BaseBranch = "" }, "baseRefName", false, ""},
		{"missing base sha", func(pr *db.MergeRequest) { pr.PlatformBaseSHA = "" }, "baseRefOid", false, ""},
		{"missing node id", func(pr *db.MergeRequest) { pr.PlatformExternalID = "" }, "id", false, ""},
		{"missing platform id", func(pr *db.MergeRequest) { pr.PlatformID = 0 }, "fullDatabaseId", false, ""},
		{"unknown diff stats rejects additions", func(pr *db.MergeRequest) { pr.Additions = 0; pr.Deletions = 0; pr.FilesChanged = nil }, "additions", false, ""},
		{"unknown diff stats rejects deletions", func(pr *db.MergeRequest) { pr.Additions = 0; pr.Deletions = 0; pr.FilesChanged = nil }, "deletions", false, ""},
		{"repaired filesChanged with zero diff stats rejects additions", func(pr *db.MergeRequest) { pr.Additions = 0; pr.Deletions = 0; pr.FilesChanged = &four }, "additions", false, ""},
		{"repaired filesChanged with zero diff stats rejects deletions", func(pr *db.MergeRequest) { pr.Additions = 0; pr.Deletions = 0; pr.FilesChanged = &four }, "deletions", false, ""},
		{"zero filesChanged allows zero additions", func(pr *db.MergeRequest) { pr.Additions = 0; pr.Deletions = 0; pr.FilesChanged = &zero }, "additions", true, "{\"additions\":0}\n"},
		{"positive additions allows zero deletions", func(pr *db.MergeRequest) { pr.Additions = 3; pr.Deletions = 0; pr.FilesChanged = nil }, "deletions", true, "{\"deletions\":0}\n"},
		{"nil changedFiles rejected", func(pr *db.MergeRequest) { pr.FilesChanged = nil }, "changedFiles", false, ""},
		{"merged without merge commit sha rejected", func(pr *db.MergeRequest) {
			pr.State = db.MergeRequestStateMerged
			pr.MergedAt = &now
			pr.MergeCommitSHA = ""
		}, "mergeCommit", false, ""},
		{"open with stale test merge sha returns null", func(pr *db.MergeRequest) { pr.MergeCommitSHA = "test-sha" }, "mergeCommit", true, "{\"mergeCommit\":null}\n"},
		{"unknown head repo rejects isCrossRepository", func(pr *db.MergeRequest) { pr.HeadRepoCloneURL = "" }, "isCrossRepository", false, ""},
		{"stale head repo rejects isCrossRepository", func(pr *db.MergeRequest) { pr.HeadRepoIdentityStale = true }, "isCrossRepository", false, ""},
		{"label without node id rejected", func(pr *db.MergeRequest) { pr.Labels = []db.Label{{Name: "bug", Color: "d73a4a"}} }, "labels", false, ""},
		{"label with node id accepted", func(pr *db.MergeRequest) {
			pr.Labels = []db.Label{{PlatformExternalID: "LA_1", Name: "bug", Color: "d73a4a"}}
		}, "labels", true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := base
			tc.mutate(&pr)
			out, err := Encode(Query{Command: "view", Fields: []string{tc.field}}, repo, []db.MergeRequest{pr})
			if tc.ok {
				require.NoError(t, err)
				if tc.want != "" {
					assert.Equal(t, tc.want, string(out))
				}
			} else {
				require.Error(t, err)
			}
		})
	}
}

func TestEncodeIssueRejectsIncompleteOrInconsistentFields(t *testing.T) {
	now := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	base := db.Issue{
		PlatformExternalID: "I_1", Number: 5, Title: "Bug",
		URL: "https://github.com/acme/widget/issues/5", State: "open",
		CreatedAt: now, UpdatedAt: now,
	}
	for _, tc := range []struct {
		name   string
		mutate func(*db.Issue)
		field  string
		ok     bool
	}{
		{"closed without close time", func(i *db.Issue) { i.State = "closed" }, "closedAt", false},
		{"open with stale close time", func(i *db.Issue) { i.ClosedAt = &now }, "closedAt", false},
		{"closed with close time", func(i *db.Issue) { i.State = "closed"; i.ClosedAt = &now }, "closedAt", true},
		{"missing node id", func(i *db.Issue) { i.PlatformExternalID = "" }, "id", false},
		{"label without node id", func(i *db.Issue) { i.Labels = []db.Label{{Name: "bug"}} }, "labels", false},
		{"label with node id", func(i *db.Issue) { i.Labels = []db.Label{{PlatformExternalID: "LA_1", Name: "bug"}} }, "labels", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issue := base
			tc.mutate(&issue)
			_, err := EncodeIssue(Query{Command: "issue_view", Number: issue.Number, Fields: []string{tc.field}}, issue)
			if tc.ok {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}
