package github

import (
	"encoding/json"
	"testing"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/platform"
)

func TestNormalizeReviewCommentEventUsesReviewThreadDedupeKey(t *testing.T) {
	id := int64(222)
	comment := &gh.PullRequestComment{ID: &id}

	event := NormalizeReviewCommentEvent(platform.RepoRef{
		Owner: "acme",
		Name:  "widget",
	}, 7, comment)

	assert.Equal(t, "review_comment:222", event.DedupeKey)
}

func TestNormalizeCommentEventsPreserveHTMLURL(t *testing.T) {
	assert := assert.New(t)
	commentID := int64(123)
	commentURL := "https://github.com/acme/widget/pull/7#issuecomment-123"
	issueComment := &gh.IssueComment{
		ID:      &commentID,
		HTMLURL: &commentURL,
	}

	prEvent := NormalizeCommentEvent(platform.RepoRef{Owner: "acme", Name: "widget"}, 7, issueComment)
	issueEvent := NormalizeIssueCommentEvent(platform.RepoRef{Owner: "acme", Name: "widget"}, 9, issueComment)

	assert.Equal(commentURL, prEvent.DirectURL)
	assert.Equal(commentURL, issueEvent.DirectURL)
}

func TestNormalizeReviewCommentEventPreservesHTMLURL(t *testing.T) {
	commentID := int64(456)
	commentURL := "https://github.com/acme/widget/pull/7#discussion_r456"
	comment := &gh.PullRequestComment{
		ID:      &commentID,
		HTMLURL: &commentURL,
	}

	event := NormalizeReviewCommentEvent(platform.RepoRef{Owner: "acme", Name: "widget"}, 7, comment)

	assert.Equal(t, commentURL, event.DirectURL)
}

func TestNormalizeCommitEventUsesCommitterForRebasedCommit(t *testing.T) {
	const payload = `{
  "sha": "abcdef1234567890",
  "author": {"login": "original-author"},
  "committer": {"login": "rebase-committer"},
  "commit": {
    "message": "feat: rewrite commit",
    "author": {"name": "original-author", "date": "2026-09-03T02:21:43Z"},
    "committer": {"name": "rebase-committer", "date": "2026-09-03T04:52:04Z"}
  }
}`
	var commit gh.RepositoryCommit
	require.NoError(t, json.Unmarshal([]byte(payload), &commit))

	event := NormalizeCommitEvent(platform.RepoRef{Owner: "acme", Name: "widget"}, 7, &commit)
	assert := assert.New(t)
	assert.Equal("rebase-committer", event.Author)
	assert.Equal(time.Date(2026, 9, 3, 4, 52, 4, 0, time.UTC), event.CreatedAt)
	assert.JSONEq(`{"commit_author":"original-author"}`, event.MetadataJSON)
	assert.Equal("feat: rewrite commit", event.Body)
	assert.Equal("abcdef1234567890", event.Summary)
	assert.Equal("commit-abcdef123456", event.DedupeKey)
}

func TestNormalizeCommitEventFallbacks(t *testing.T) {
	authoredAt := time.Date(2026, 9, 3, 2, 21, 43, 0, time.UTC)
	committedAt := time.Date(2026, 9, 3, 4, 52, 4, 0, time.UTC)
	user := func(login, accountType string) *gh.User { return &gh.User{Login: new(login), Type: new(accountType)} }
	signature := func(name string, date time.Time) *gh.CommitAuthor {
		return &gh.CommitAuthor{Name: new(name), Date: &gh.Timestamp{Time: date}}
	}

	cases := []struct {
		name            string
		author          *gh.User
		committer       *gh.User
		commitAuthor    *gh.CommitAuthor
		commitCommitter *gh.CommitAuthor
		wantAuthor      string
		wantCreatedAt   time.Time
		wantMetadata    string
	}{
		{
			name:            "associated committer login is preferred",
			author:          user("original-author", ""),
			committer:       user("rebase-committer", "Bot"),
			commitAuthor:    signature("original-name", authoredAt),
			commitCommitter: signature("rebase-name", committedAt),
			wantAuthor:      "rebase-committer",
			wantCreatedAt:   committedAt,
			wantMetadata:    `{"actor_account_type":"bot","commit_author":"original-author"}`,
		},
		{
			name:            "web-flow committer is displayed as reported",
			author:          user("original-author", ""),
			committer:       user("web-flow", ""),
			commitAuthor:    signature("original-name", authoredAt),
			commitCommitter: signature("web-flow", committedAt),
			wantAuthor:      "web-flow",
			wantCreatedAt:   committedAt,
			wantMetadata:    `{"commit_author":"original-author"}`,
		},
		{
			name:            "committer signature is preferred over linked author",
			author:          user("original-author", "User"),
			committer:       user("", "Bot"),
			commitAuthor:    signature("original-name", authoredAt),
			commitCommitter: signature("rebase-committer", committedAt),
			wantAuthor:      "rebase-committer",
			wantCreatedAt:   committedAt,
			wantMetadata:    `{"commit_author":"original-author"}`,
		},
		{
			name:          "author login is used when committer identity is absent",
			author:        user("original-author", "Bot"),
			commitAuthor:  signature("original-name", authoredAt),
			wantAuthor:    "original-author",
			wantCreatedAt: authoredAt,
			wantMetadata:  `{"actor_account_type":"bot","commit_author":"original-author"}`,
		},
		{
			name:          "nested author name is used without associated users",
			commitAuthor:  signature("original-author", authoredAt),
			wantAuthor:    "original-author",
			wantCreatedAt: authoredAt,
			wantMetadata:  `{"commit_author":"original-author"}`,
		},
		{
			name:            "author date is used when committer date is absent",
			author:          user("original-author", ""),
			committer:       user("rebase-committer", ""),
			commitAuthor:    signature("original-name", authoredAt),
			commitCommitter: &gh.CommitAuthor{Name: new("rebase-name")},
			wantAuthor:      "rebase-committer",
			wantCreatedAt:   authoredAt,
			wantMetadata:    `{"commit_author":"original-author"}`,
		},
		{
			name:            "committer date is used without committer identity",
			author:          user("original-author", ""),
			commitAuthor:    signature("original-name", authoredAt),
			commitCommitter: &gh.CommitAuthor{Date: &gh.Timestamp{Time: committedAt}},
			wantAuthor:      "original-author",
			wantCreatedAt:   committedAt,
			wantMetadata:    `{"commit_author":"original-author"}`,
		},
		{
			name:            "committer signature is preferred without linked users",
			commitAuthor:    signature("original-name", authoredAt),
			commitCommitter: signature("committer-name", committedAt),
			wantAuthor:      "committer-name",
			wantCreatedAt:   committedAt,
			wantMetadata:    `{"commit_author":"original-name"}`,
		},
		{
			name:            "same normalized identity preserves known author",
			author:          user("alice", ""),
			committer:       user("alice", ""),
			commitAuthor:    signature("original-name", authoredAt),
			commitCommitter: signature("committer-name", committedAt),
			wantAuthor:      "alice",
			wantCreatedAt:   committedAt,
			wantMetadata:    `{"commit_author":"alice"}`,
		},
		{
			name: "all identity and date fields absent remain empty",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			commit := &gh.RepositoryCommit{
				Author:    tc.author,
				Committer: tc.committer,
				Commit: &gh.Commit{
					Author:    tc.commitAuthor,
					Committer: tc.commitCommitter,
				},
			}
			event := NormalizeCommitEvent(platform.RepoRef{}, 1, commit)
			assert := assert.New(t)
			assert.Equal(tc.wantAuthor, event.Author)
			assert.Equal(tc.wantCreatedAt, event.CreatedAt)
			if tc.wantMetadata == "" {
				assert.Empty(event.MetadataJSON)
			} else {
				assert.JSONEq(tc.wantMetadata, event.MetadataJSON)
			}
		})
	}
}

func TestNormalizePullRequestPreservesOptionalMergeMetrics(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	changedFiles := 17
	mergeCommitSHA := "abc123"
	pull := &gh.PullRequest{
		ID: new(int64(123)), Number: new(42), State: new("closed"),
		ChangedFiles: &changedFiles, MergeCommitSHA: &mergeCommitSHA,
	}

	normalized, err := NormalizePullRequest(platform.RepoRef{}, pull)
	require.NoError(err)
	require.NotNil(normalized.FilesChanged)
	assert.Equal(changedFiles, *normalized.FilesChanged)
	assert.Equal(mergeCommitSHA, normalized.MergeCommitSHA)

	unknown, err := NormalizePullRequest(platform.RepoRef{}, &gh.PullRequest{})
	require.NoError(err)
	assert.Nil(unknown.FilesChanged)
	assert.Empty(unknown.MergeCommitSHA)
}

func TestNativeStackFingerprintReportsEncodingError(t *testing.T) {
	t.Parallel()

	fingerprint, err := NativeStackFingerprint(NativeStack{
		ID: 1, Number: 7, Members: []NativeStackMember{{Position: 1, PullRequestNumber: 3, HeadRef: "caf\xe9"}},
	})

	require.ErrorContains(t, err, "encode stack 7")
	assert.Empty(t, fingerprint)
}

func TestNormalizeTimelineEventKeepsMetadataWithInvalidUTF8(t *testing.T) {
	t.Parallel()

	event := NormalizeTimelineEvent(platform.RepoRef{}, 7, PullRequestTimelineEvent{
		EventType: "renamed_title", PreviousTitle: "caf\xe9", CurrentTitle: "tea",
	})

	assert.JSONEq(t, `{"previous_title":"caf\ufffd","current_title":"tea"}`, event.MetadataJSON)
}

func TestNormalizeIssueTimelineEventCrossReferenced(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	createdAt := time.Date(2024, 6, 1, 12, 30, 0, 0, time.UTC)

	event := NormalizeIssueTimelineEvent(platform.RepoRef{Owner: "kenn-io", Name: "roborev"}, 859, PullRequestTimelineEvent{
		NodeID:            "CRE_1",
		EventType:         "cross_referenced",
		Actor:             "mariusvniekerk",
		CreatedAt:         createdAt,
		SourceType:        "PullRequest",
		SourceOwner:       "kenn-io",
		SourceRepo:        "roborev",
		SourceRepoID:      9876543210,
		SourceNumber:      860,
		SourceTitle:       "Add global review guidelines",
		SourceURL:         "https://github.com/kenn-io/roborev/pull/860",
		IsCrossRepository: false,
		WillCloseTarget:   false,
	})

	require.NotNil(event)
	assert.Equal("cross_referenced", event.EventType)
	assert.Equal("mariusvniekerk", event.Author)
	assert.Equal("Referenced from kenn-io/roborev#860", event.Summary)
	assert.Equal(createdAt, event.CreatedAt)
	assert.Equal("timeline-CRE_1", event.DedupeKey)
	assert.Contains(event.MetadataJSON, `"source_repo_id":9876543210`)
	assert.Contains(event.MetadataJSON, `"source_type":"PullRequest"`)
	assert.Contains(event.MetadataJSON, `"source_title":"Add global review guidelines"`)
	assert.Contains(event.MetadataJSON, `"source_url":"https://github.com/kenn-io/roborev/pull/860"`)
}

func TestNormalizeIssue_ExtractsAssignees(t *testing.T) {
	require := require.New(t)

	ghIssue := &gh.Issue{
		ID:      new(int64(123)),
		Number:  new(42),
		Title:   new("Test issue"),
		State:   new("open"),
		HTMLURL: new("https://github.com/owner/repo/issues/42"),
		Body:    new("Issue body"),
		User:    &gh.User{Login: new("author")},
		Assignees: []*gh.User{
			{Login: new("alice")},
			{Login: new("bob")},
		},
		CreatedAt: &gh.Timestamp{Time: time.Now()},
		UpdatedAt: &gh.Timestamp{Time: time.Now()},
	}

	issue, err := NormalizeIssue(platform.RepoRef{}, ghIssue)
	require.NoError(err)
	require.Equal([]string{"alice", "bob"}, issue.Assignees)
}

func TestNormalizeIssue_EmptyAssignees(t *testing.T) {
	require := require.New(t)

	ghIssue := &gh.Issue{
		ID:        new(int64(123)),
		Number:    new(42),
		Title:     new("Test issue"),
		State:     new("open"),
		HTMLURL:   new("https://github.com/owner/repo/issues/42"),
		Body:      new("Issue body"),
		User:      &gh.User{Login: new("author")},
		CreatedAt: &gh.Timestamp{Time: time.Now()},
		UpdatedAt: &gh.Timestamp{Time: time.Now()},
	}

	issue, err := NormalizeIssue(platform.RepoRef{}, ghIssue)
	require.NoError(err)
	require.Empty(issue.Assignees)
}

func TestNormalizeIssue_NilAssigneeInList(t *testing.T) {
	require := require.New(t)

	ghIssue := &gh.Issue{
		ID:      new(int64(123)),
		Number:  new(42),
		Title:   new("Test issue"),
		State:   new("open"),
		HTMLURL: new("https://github.com/owner/repo/issues/42"),
		Body:    new("Issue body"),
		User:    &gh.User{Login: new("author")},
		Assignees: []*gh.User{
			nil,
			{Login: new("alice")},
			{Login: nil},
		},
		CreatedAt: &gh.Timestamp{Time: time.Now()},
		UpdatedAt: &gh.Timestamp{Time: time.Now()},
	}

	issue, err := NormalizeIssue(platform.RepoRef{}, ghIssue)
	require.NoError(err)
	require.Equal([]string{"alice"}, issue.Assignees)
}

func TestNormalizePullRequestExtractsAssigneesAndRequestedReviewers(t *testing.T) {
	tests := []struct {
		name          string
		assignees     []*gh.User
		reviewers     []*gh.User
		teams         []*gh.Team
		wantAssignees []string
		wantReviewers []string
		wantTeams     []string
	}{
		{
			name:          "fields absent stay nil so persistence preserves prior values",
			assignees:     nil,
			reviewers:     nil,
			teams:         nil,
			wantAssignees: nil,
			wantReviewers: nil,
			wantTeams:     nil,
		},
		{
			name:          "explicit empty arrays become known-empty sets",
			assignees:     []*gh.User{},
			reviewers:     []*gh.User{},
			teams:         []*gh.Team{},
			wantAssignees: []string{},
			wantReviewers: []string{},
			wantTeams:     []string{},
		},
		{
			name: "logins extracted and nil or empty entries skipped",
			assignees: []*gh.User{
				{Login: new("alice")},
				nil,
				{Login: new("")},
				{Login: new("bob")},
			},
			reviewers:     []*gh.User{{Login: new("carol")}},
			teams:         []*gh.Team{{Name: new("Core developers"), Slug: new("core")}},
			wantAssignees: []string{"alice", "bob"},
			wantReviewers: []string{"carol"},
			wantTeams:     []string{"core"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ghPR := &gh.PullRequest{
				ID:                 new(int64(1)),
				Number:             new(7),
				Assignees:          tc.assignees,
				RequestedReviewers: tc.reviewers,
				RequestedTeams:     tc.teams,
			}
			mr, err := NormalizePullRequest(platform.RepoRef{Owner: "acme", Name: "widget"}, ghPR)
			require.NoError(t, err)
			assert.Equal(t, tc.wantAssignees, mr.Assignees)
			assert.Equal(t, tc.wantReviewers, mr.RequestedReviewers)
			assert.Equal(t, tc.wantTeams, mr.RequestedTeams)
		})
	}
}

func TestNormalizeAuthorAssociations(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	for _, association := range []*string{nil, new("MEMBER"), new("FIRST_TIMER"), new("FUTURE_VALUE")} {
		pr, err := NormalizePullRequest(platform.RepoRef{}, &gh.PullRequest{AuthorAssociation: association}) //nolint:staticcheck // Removed from Events payloads only; this data comes from REST detail or GraphQL.
		require.NoError(err)
		assert.Equal(association, pr.AuthorAssociation)
		issue, err := NormalizeIssue(platform.RepoRef{}, &gh.Issue{AuthorAssociation: association}) //nolint:staticcheck // Removed from Events payloads only; this data comes from REST detail or GraphQL.
		require.NoError(err)
		assert.Equal(association, issue.AuthorAssociation)
		review := NormalizeReviewEvent(platform.RepoRef{}, 1, &gh.PullRequestReview{AuthorAssociation: association}) //nolint:staticcheck // Removed from Events payloads only; this data comes from REST detail or GraphQL.
		assert.Equal(association, review.AuthorAssociation)
		comment := NormalizeReviewCommentEvent(platform.RepoRef{}, 1, &gh.PullRequestComment{AuthorAssociation: association}) //nolint:staticcheck // Removed from Events payloads only; this data comes from REST detail or GraphQL.
		assert.Equal(association, comment.AuthorAssociation)
	}
}

func TestGitHubPlatformRepositoryReportsPrivacy(t *testing.T) {
	tests := []struct {
		name       string
		visibility *string
		private    *bool
		want       *bool
	}{
		{name: "private", visibility: new("private"), private: new(true), want: new(true)},
		{name: "public", visibility: new("public"), private: new(false), want: new(false)},
		{name: "internal repositories set private but are not private", visibility: new("internal"), private: new(true), want: new(false)},
		{name: "private without visibility", private: new(true), want: new(true)},
		{name: "public without visibility", private: new(false), want: new(false)},
		{name: "empty visibility falls back to private", visibility: new(""), private: new(true), want: new(true)},
		{name: "omitted privacy stays unknown"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := GitHubPlatformRepository("github.com", "acme", &gh.Repository{
				Name: new("widget"), Visibility: tt.visibility, Private: tt.private,
			})
			assert.Equal(t, tt.want, repo.Private)
		})
	}
}

func TestNormalizeCommentAndReviewRetainActorType(t *testing.T) {
	comment := NormalizeCommentEvent(platform.RepoRef{}, 1, &gh.IssueComment{User: &gh.User{Login: new("robot"), Type: new("Bot")}})
	assert.Contains(t, comment.MetadataJSON, `"actor_account_type":"bot"`)
	review := NormalizeReviewEvent(platform.RepoRef{}, 1, &gh.PullRequestReview{User: &gh.User{Login: new("maintainer"), Type: new("User")}})
	assert.Contains(t, review.MetadataJSON, `"actor_account_type":"user"`)
	reviewComment := NormalizeReviewCommentEvent(platform.RepoRef{}, 1, &gh.PullRequestComment{User: &gh.User{Type: new("User")}})
	assert.JSONEq(t, `{"actor_account_type":"user"}`, reviewComment.MetadataJSON)
}
