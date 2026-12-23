package db_test

import (
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/platform"
)

// loadReferenceLinks reads the links an archive snapshot exports for the pull request.
func loadReferenceLinks(t *testing.T, database *db.DB, repoIDs []int64, mrID int64) []db.ArchiveSnapshotReference {
	t.Helper()
	tx, err := database.ReadDB().BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
	require.NoError(t, err)
	defer tx.Rollback()
	links, err := db.LoadArchiveSnapshotReferences(t.Context(), tx, repoIDs, []int64{mrID})
	require.NoError(t, err)
	return links
}

func seedReferenceTestIssue(t *testing.T, database *db.DB, repoID int64) int64 {
	t.Helper()
	issueID, err := database.UpsertIssue(t.Context(), &db.Issue{
		RepoID: repoID, PlatformID: 9, Number: 9, Title: "Synthetic issue", State: "open",
		CreatedAt: renameTestTime, UpdatedAt: renameTestTime, LastActivityAt: renameTestTime,
	})
	require.NoError(t, err)
	return issueID
}

// referenceTestEvent is a GitHub cross-reference from pull request 7 of the
// repository with provider ID sourceRepoID, which had the path demo/name.
func referenceTestEvent(issueID int64, key string, at time.Time, name string, sourceRepoID int64) db.IssueEvent {
	return db.IssueEvent{
		IssueID: issueID, EventType: "cross_referenced", DedupeKey: key, CreatedAt: at,
		MetadataJSON: fmt.Sprintf(
			`{"source_type":"PullRequest","source_owner":"demo","source_repo":%q,"source_repo_id":%d,"source_number":7,"source_url":"https://%s/demo/%s/pull/7#%s"}`,
			name, sourceRepoID, renameTestHost, name, key,
		),
	}
}

func TestIssueReferenceCitesTheLatestEventInAnyWriteOrder(t *testing.T) {
	t.Parallel()

	first := renameTestTime.Add(time.Hour)
	second := first.Add(time.Hour)
	// Keys sort against the event times, so key order cannot pick the winner.
	times := map[string]time.Time{"z-first": first, "a-second": second, "b-tied": second}
	for _, tt := range []struct {
		name string
		// staleKey, when set, first stores the mismatched pair older versions
		// left behind: this event's key with the second event's time.
		staleKey string
		writes   []string
		wantKey  string
	}{
		{"oldest first", "", []string{"z-first", "a-second"}, "a-second"},
		{"newest first", "", []string{"a-second", "z-first"}, "a-second"},
		{"oldest replayed", "", []string{"z-first", "a-second", "z-first"}, "a-second"},
		{"equal times", "", []string{"a-second", "b-tied"}, "b-tied"},
		{"equal times, other order", "", []string{"b-tied", "a-second"}, "b-tied"},
		{"stored mismatch, no replay", "z-first", nil, "z-first"},
		{"stored mismatch, newest replayed", "z-first", []string{"a-second"}, "a-second"},
		{"stored mismatch, newest replayed first", "z-first", []string{"a-second", "z-first"}, "a-second"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert := assert.New(t)
			require := require.New(t)
			database := dbtest.Open(t)
			repoID := observeRenameTestRepo(t, database, renameTestRef(platform.KindGitHub, "alpha"))
			mrID, _ := seedRenameTestMR(t, database, repoID, 7)
			issueID := seedReferenceTestIssue(t, database, repoID)
			write := func(key string) {
				t.Helper()
				require.NoError(database.UpsertIssueEvents(t.Context(), []db.IssueEvent{
					referenceTestEvent(issueID, key, times[key], "alpha", 42),
				}))
			}
			if tt.staleKey != "" {
				write("z-first")
				write("a-second")
				_, err := database.WriteDB().ExecContext(t.Context(), `
					UPDATE forge_issue_pr_references SET observed_event_key = ?, observed_at = ?
					WHERE issue_id = ?`, tt.staleKey, second, issueID)
				require.NoError(err)
			}
			for _, key := range tt.writes {
				write(key)
			}

			links := loadReferenceLinks(t, database, []int64{repoID}, mrID)
			require.Len(links, 1)
			assert.Equal(tt.wantKey, links[0].EventKey)
			assert.Equal(times[tt.wantKey], links[0].ObservedAt.UTC())
			if tt.staleKey == "" {
				assert.Equal("https://"+renameTestHost+"/demo/alpha/pull/7#"+tt.wantKey, links[0].URL)
			}
		})
	}
}

func TestIssueReferencesAcrossARenameMakeOneLink(t *testing.T) {
	t.Parallel()

	database := dbtest.Open(t)
	repoID := observeRenameTestRepo(t, database, renameTestRef(platform.KindGitHub, "alpha"))
	mrID, _ := seedRenameTestMR(t, database, repoID, 7)
	issueID := seedReferenceTestIssue(t, database, repoID)
	write := func(key string, hour int, name string) {
		t.Helper()
		require.NoError(t, database.UpsertIssueEvents(t.Context(), []db.IssueEvent{
			referenceTestEvent(issueID, key, renameTestTime.Add(time.Duration(hour)*time.Hour), name, 42),
		}))
	}
	write("z-before", 1, "alpha")
	require.Equal(t, repoID, observeRenameTestRepo(t, database, renameTestRef(platform.KindGitHub, "zulu")))
	write("a-after", 2, "zulu")

	links := loadReferenceLinks(t, database, []int64{repoID}, mrID)
	require.Len(t, links, 1)
	assert.Equal(t, "a-after", links[0].EventKey)
	assert.Equal(t, renameTestTime.Add(2*time.Hour), links[0].ObservedAt.UTC())
}

func TestIssueReferenceResolvesItsSourceRepositoryByID(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name         string
		formerInUse  bool
		sourceRepoID int64
		wantLinked   bool
	}{
		{"renamed repository", false, 42, true},
		{"another repository took the former path", true, 42, true},
		{"unknown repository at a tracked path", true, 77, false},
		{"no recorded ID falls back to the path", true, 0, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			database := dbtest.Open(t)
			repoID := observeRenameTestRepo(t, database, renameTestRef(platform.KindGitHub, "alpha"))
			require.Equal(t, repoID, observeRenameTestRepo(t, database, renameTestRef(platform.KindGitHub, "zulu")))
			mrID, _ := seedRenameTestMR(t, database, repoID, 7)
			issueID := seedReferenceTestIssue(t, database, repoID)
			repoIDs := []int64{repoID}
			var occupantMR int64
			if tt.formerInUse {
				occupant := renameTestRef(platform.KindGitHub, "alpha")
				occupant.Key = platform.RepositoryIDKey(43)
				occupantID := observeRenameTestRepo(t, database, occupant)
				repoIDs = append(repoIDs, occupantID)
				occupantMR, _ = seedRenameTestMR(t, database, occupantID, 7)
			}

			require.NoError(t, database.UpsertIssueEvents(t.Context(), []db.IssueEvent{
				referenceTestEvent(issueID, "event", renameTestTime, "alpha", tt.sourceRepoID),
			}))

			links := loadReferenceLinks(t, database, repoIDs, mrID)
			if tt.wantLinked {
				assert.Len(t, links, 1)
			} else {
				assert.Empty(t, links)
			}
			if tt.formerInUse {
				occupantLinks := loadReferenceLinks(t, database, repoIDs, occupantMR)
				if tt.sourceRepoID == 0 {
					assert.Len(t, occupantLinks, 1)
				} else {
					assert.Empty(t, occupantLinks)
				}
			}
		})
	}
}

func TestIssueReferenceTakesItsRepositoryFromTheCitedEvent(t *testing.T) {
	t.Parallel()

	// Repository 42 held demo/alpha first; repository 43 takes the path later.
	type write struct {
		key          string
		hour         int
		sourceRepoID int64
	}
	for _, tt := range []struct {
		name            string
		before, after   []write
		misboundTo42    bool
		want42, want43  []string
		replayAfterward []write
	}{
		{
			name:   "42 then 43",
			after:  []write{{"from-42", 1, 42}, {"from-43", 2, 43}},
			want43: []string{"from-43"},
		},
		{
			name:   "43 then 42",
			after:  []write{{"from-43", 2, 43}, {"from-42", 1, 42}},
			want43: []string{"from-43"},
		},
		{
			name:   "43 then 42, 42 is the latest",
			after:  []write{{"from-43", 1, 43}, {"from-42", 2, 42}},
			want42: []string{"from-42"},
		},
		{
			name:            "stored under the wrong repository, latest replayed",
			after:           []write{{"from-43", 2, 43}},
			misboundTo42:    true,
			replayAfterward: []write{{"from-43", 2, 43}},
			want43:          []string{"from-43"},
		},
		{
			name:  "latest event names an untracked repository",
			after: []write{{"from-42", 1, 42}, {"from-77", 2, 77}},
		},
		{
			name:   "no IDs, same event replayed after the path moved",
			before: []write{{"from-42", 1, 0}},
			after:  []write{{"from-42", 1, 0}},
			want42: []string{"from-42"},
		},
		{
			name:   "no IDs, new event after the path moved",
			before: []write{{"from-42", 1, 0}},
			after:  []write{{"from-43", 2, 0}},
			want43: []string{"from-43"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			database := dbtest.Open(t)
			repo42 := observeRenameTestRepo(t, database, renameTestRef(platform.KindGitHub, "alpha"))
			mr42, _ := seedRenameTestMR(t, database, repo42, 7)
			issueID := seedReferenceTestIssue(t, database, repo42)
			save := func(writes []write) {
				t.Helper()
				for _, w := range writes {
					require.NoError(database.UpsertIssueEvents(t.Context(), []db.IssueEvent{referenceTestEvent(
						issueID, w.key, renameTestTime.Add(time.Duration(w.hour)*time.Hour), "alpha", w.sourceRepoID,
					)}))
				}
			}

			save(tt.before)
			require.Equal(repo42, observeRenameTestRepo(t, database, renameTestRef(platform.KindGitHub, "zulu")))
			occupant := renameTestRef(platform.KindGitHub, "alpha")
			occupant.Key = platform.RepositoryIDKey(43)
			repo43 := observeRenameTestRepo(t, database, occupant)
			mr43, _ := seedRenameTestMR(t, database, repo43, 7)
			save(tt.after)
			if tt.misboundTo42 {
				_, err := database.WriteDB().ExecContext(t.Context(),
					`UPDATE forge_issue_pr_references SET source_repo_id = ? WHERE issue_id = ?`, repo42, issueID)
				require.NoError(err)
			}
			save(tt.replayAfterward)

			keys := func(mrID int64) []string {
				var got []string
				for _, link := range loadReferenceLinks(t, database, []int64{repo42, repo43}, mrID) {
					got = append(got, link.EventKey)
				}
				return got
			}
			assert.Equal(t, tt.want42, keys(mr42), "links of repository 42")
			assert.Equal(t, tt.want43, keys(mr43), "links of repository 43")
		})
	}
}
