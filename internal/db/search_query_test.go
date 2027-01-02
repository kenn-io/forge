package db

import (
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/kit/search/textmatch/textmatchtest"
)

func TestParseSearchQuery(t *testing.T) {
	t.Parallel()

	tests := []struct {
		search string
		want   SearchQuery
	}{
		{search: "fix bug", want: SearchQuery{Include: []string{"fix", "bug"}}},
		{search: "!alice", want: SearchQuery{Exclude: []string{"alice"}}},
		{search: "NOT alice", want: SearchQuery{Exclude: []string{"alice"}}},
		{search: "! alice", want: SearchQuery{Exclude: []string{"alice"}}},
		{search: "fix NOT alice bug", want: SearchQuery{Include: []string{"fix", "bug"}, Exclude: []string{"alice"}}},
		{search: `!"needs review" fix`, want: SearchQuery{Include: []string{"fix"}, Exclude: []string{"needs review"}}},
		{search: `NOT "needs review"`, want: SearchQuery{Exclude: []string{"needs review"}}},
		// Lowercase "not" and quoted operators are ordinary words.
		{search: "do not merge", want: SearchQuery{Include: []string{"do", "not", "merge"}}},
		{search: `"NOT" "!"`, want: SearchQuery{Include: []string{"NOT", "!"}}},
		// "!" only negates at the start of a term.
		{search: "wow!", want: SearchQuery{Include: []string{"wow!"}}},
		// A dangling operator is ignored while the query is still being typed.
		{search: "fix NOT", want: SearchQuery{Include: []string{"fix"}}},
		{search: "fix !", want: SearchQuery{Include: []string{"fix"}}},
		{search: "can't", want: SearchQuery{Include: []string{"can't"}}},
		// GitHub team mentions parse separately from free text and normalize case.
		{
			search: "@Acme/Payments fix",
			want: SearchQuery{
				Include:      []string{"fix"},
				IncludeTeams: []SearchTeam{{Org: "acme", Slug: "payments"}},
			},
		},
		{
			search: "!@acme/bots NOT @acme/contractors",
			want: SearchQuery{
				ExcludeTeams: []SearchTeam{
					{Org: "acme", Slug: "bots"},
					{Org: "acme", Slug: "contractors"},
				},
			},
		},
		{
			search: "@acme/backend @acme/oncall",
			want: SearchQuery{
				IncludeTeams: []SearchTeam{
					{Org: "acme", Slug: "backend"},
					{Org: "acme", Slug: "oncall"},
				},
			},
		},
		// Bare @handle mentions parse as org/user handles (empty slug); quoted and malformed handles stay literal.
		{
			search: "@Acme !@alice @dependabot[bot] !@Renovate[bot]",
			want: SearchQuery{
				IncludeTeams: []SearchTeam{{Org: "acme"}, {Org: "dependabot[bot]"}},
				ExcludeTeams: []SearchTeam{{Org: "alice"}, {Org: "renovate[bot]"}},
			},
		},
		{search: `"@acme/payments" "@acme" "@dependabot[bot]"`, want: SearchQuery{Include: []string{"@acme/payments", "@acme", "@dependabot[bot]"}}},
		{search: `!"@acme/payments"`, want: SearchQuery{Exclude: []string{"@acme/payments"}}},
		{search: "@acme/ @/team @acme/a/b @acme/bot[bot]", want: SearchQuery{Include: []string{"@acme/", "@/team", "@acme/a/b", "@acme/bot[bot]"}}},
		// Dotted usernames parse as bare @handle mentions; leading/trailing/bare dots stay literal.
		{
			search: "@Jane.Doe !@john.m.smith @jane.doe[bot] !@Build.Bot[bot]",
			want: SearchQuery{
				IncludeTeams: []SearchTeam{{Org: "jane.doe"}, {Org: "jane.doe[bot]"}},
				ExcludeTeams: []SearchTeam{{Org: "john.m.smith"}, {Org: "build.bot[bot]"}},
			},
		},
		{search: "@. @.. @.alice @alice. @acme/.team @acme/team.", want: SearchQuery{Include: []string{"@.", "@..", "@.alice", "@alice.", "@acme/.team", "@acme/team."}}},
		// Unicode spaces split unquoted terms while staying literal inside quotes.
		{search: "ログイン\u3000修正", want: SearchQuery{Include: []string{"ログイン", "修正"}}},
		{search: "fix\u00a0bug", want: SearchQuery{Include: []string{"fix", "bug"}}},
		{search: "\"ログイン\u3000修正\" !draft", want: SearchQuery{Include: []string{"ログイン\u3000修正"}, Exclude: []string{"draft"}}},
	}
	for _, tt := range tests {
		t.Run(tt.search, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, ParseSearchQuery(tt.search))
		})
	}
}

func TestTitleSearchFollowsTextMatchExamples(t *testing.T) {
	t.Parallel()

	d := openTestDB(t)
	repoID := insertTestRepo(t, d, "owner", "repo")
	numbers := map[string]int{}
	for _, example := range textmatchtest.Examples() {
		if numbers[example.Text] != 0 {
			continue
		}
		number := len(numbers) + 1
		numbers[example.Text] = number
		insertTestMRWithOptions(t, d, testMR(repoID, number, withMRTitle(example.Text)))
		insertTestIssueWithOptions(t, d, testIssue(repoID, number, withIssueTitle(example.Text)))
	}

	for _, example := range textmatchtest.Examples() {
		t.Run(fmt.Sprintf("%+q in %+q", example.Query, example.Text), func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			assert := assert.New(t)
			number := numbers[example.Text]

			prs, err := d.ListMergeRequests(t.Context(), ListMergeRequestsOpts{TitleContains: example.Query})
			require.NoError(err)
			assert.Equal(example.Match, slices.ContainsFunc(prs, func(pr MergeRequest) bool {
				return pr.Number == number
			}), "pull requests")

			issues, err := d.ListIssues(t.Context(), ListIssuesOpts{TitleContains: example.Query})
			require.NoError(err)
			assert.Equal(example.Match, slices.ContainsFunc(issues, func(issue Issue) bool {
				return issue.Number == number
			}), "issues")

			query := SearchQuery{Include: []string{example.Query}}
			assert.Equal(example.Match, query.Matches(example.Text), "in memory")
		})
	}
}

func TestListSearchComparesTextLiterallyAndIgnoresCase(t *testing.T) {
	t.Parallel()

	d := openTestDB(t)
	repoID := insertTestRepo(t, d, "owner", "repo")
	titles := map[int]string{
		1: "Repair build_id at 50%",
		2: "Repair buildXid at 500",
		3: `Repair build\id`,
		4: "Repair CAFÉ export",
		5: "Repair CAFE export",
		6: "Straße closure",
		7: "Port the Istanbul parser",
		8: "Port the İSTANBUL parser",
	}
	for number, title := range titles {
		insertTestMRWithOptions(t, d, testMR(repoID, number, withMRTitle(title)))
		insertTestIssueWithOptions(t, d, testIssue(repoID, number, withIssueTitle(title)))
	}

	for _, tt := range []struct {
		search string
		want   []int
	}{
		{search: `"build_id"`, want: []int{1}},
		{search: `!"build_id"`, want: []int{2, 3, 4, 5, 6, 7, 8}},
		{search: `"50%"`, want: []int{1}},
		{search: `!"50%"`, want: []int{2, 3, 4, 5, 6, 7, 8}},
		{search: `"build\id"`, want: []int{3}},
		{search: `!"build\id"`, want: []int{1, 2, 4, 5, 6, 7, 8}},
		{search: "café", want: []int{4, 5}},
		{search: "CAFÉ", want: []int{4, 5}},
		{search: "cafe", want: []int{4, 5}},
		{search: "!café", want: []int{1, 2, 3, 6, 7, 8}},
		{search: "STRAßE", want: []int{6}},
		{search: "strasse", want: []int{6}},
		{search: "İstanbul", want: []int{7, 8}},
		{search: "istanbul", want: []int{7, 8}},
	} {
		t.Run(tt.search, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			assert := assert.New(t)

			prs, err := d.ListMergeRequests(t.Context(), ListMergeRequestsOpts{Search: tt.search})
			require.NoError(err)
			var got []int
			for _, pr := range prs {
				got = append(got, pr.Number)
			}
			assert.ElementsMatch(tt.want, got, "pull requests")

			issues, err := d.ListIssues(t.Context(), ListIssuesOpts{Search: tt.search})
			require.NoError(err)
			got = nil
			for _, issue := range issues {
				got = append(got, issue.Number)
			}
			assert.ElementsMatch(tt.want, got, "issues")

			activity, err := d.ListActivity(t.Context(), ListActivityOpts{
				Search: tt.search, ItemTypes: []string{"pr"}, Limit: 50,
			})
			require.NoError(err)
			got = nil
			for _, item := range activity {
				got = append(got, item.ItemNumber)
			}
			assert.ElementsMatch(tt.want, got, "activity")

			subjects, err := d.ListActivitySubjects(t.Context(), ListActivitySubjectsOpts{
				Search: tt.search, ItemTypes: []string{"issue"}, Limit: 50,
			})
			require.NoError(err)
			got = nil
			for _, subject := range subjects {
				got = append(got, subject.Subject.Key.ItemNumber)
			}
			assert.ElementsMatch(tt.want, got, "activity subjects")

			got = nil
			for number, title := range titles {
				if ParseSearchQuery(tt.search).Matches(title) {
					got = append(got, number)
				}
			}
			assert.ElementsMatch(tt.want, got, "in memory")
		})
	}
}

func TestListSearchHandlesDottedAuthorsAndUnicodeWhitespace(t *testing.T) {
	t.Parallel()

	d := openTestDB(t)
	repoID := insertTestRepo(t, d, "owner", "repo")
	type itemSpec struct {
		number int
		title  string
		author string
	}
	items := []itemSpec{
		{number: 1, title: "ログイン画面の修正", author: "jane.doe"},
		{number: 2, title: "ログインの調査", author: "john.smith"},
		{number: 3, title: "ログイン\u3000修正", author: "alice"},
		{number: 4, title: "Repair widget", author: "jane.doe"},
	}
	for _, item := range items {
		insertTestMRWithOptions(t, d, testMR(repoID, item.number, withMRTitle(item.title), withMRAuthor(item.author)))
		insertTestIssueWithOptions(t, d, testIssue(repoID, item.number, withIssueTitle(item.title), withIssueAuthor(item.author)))
	}

	for _, tt := range []struct {
		name   string
		search string
		want   []int
	}{
		{name: "dotted author include", search: "@jane.doe", want: []int{1, 4}},
		{name: "dotted author exclude", search: "!@jane.doe", want: []int{2, 3}},
		{name: "full-width space splits unquoted terms", search: "ログイン\u3000修正", want: []int{1, 3}},
		{name: "full-width space stays literal in quotes", search: "\"ログイン\u3000修正\"", want: []int{3}},
		{name: "non-breaking space splits unquoted terms", search: "Repair\u00a0widget", want: []int{4}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			assert := assert.New(t)

			prs, err := d.ListMergeRequests(t.Context(), ListMergeRequestsOpts{Search: tt.search})
			require.NoError(err)
			var got []int
			for _, pr := range prs {
				got = append(got, pr.Number)
			}
			assert.ElementsMatch(tt.want, got, "pull requests")

			issues, err := d.ListIssues(t.Context(), ListIssuesOpts{Search: tt.search})
			require.NoError(err)
			got = nil
			for _, issue := range issues {
				got = append(got, issue.Number)
			}
			assert.ElementsMatch(tt.want, got, "issues")

			activity, err := d.ListActivity(t.Context(), ListActivityOpts{
				Search: tt.search, ItemTypes: []string{"pr"}, Limit: 50,
			})
			require.NoError(err)
			got = nil
			for _, item := range activity {
				got = append(got, item.ItemNumber)
			}
			assert.ElementsMatch(tt.want, got, "activity")
		})
	}
}
