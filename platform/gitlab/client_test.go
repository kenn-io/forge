package gitlab

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"go.kenn.io/forge/internal/platformdb"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	ghsync "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/ratelimit"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"
)

func TestClientLooksUpProjectByRawPathAndUsesNumericIDAfterLookup(t *testing.T) {
	assert := assert.New(t)
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.EscapedPath())
		switch r.URL.EscapedPath() {
		case "/api/v4/projects/group%2Fsubgroup%2Fproject":
			writeJSON(w, `{
				"id": 42,
				"path": "project",
				"path_with_namespace": "group/subgroup/project",
				"name": "Project",
				"description": "tracked",
				"default_branch": "main",
				"web_url": "https://gitlab.example.com/group/subgroup/project",
				"http_url_to_repo": "https://gitlab.example.com/group/subgroup/project.git",
				"created_at": "2026-04-01T10:00:00Z",
				"updated_at": "2026-04-02T10:00:00Z"
			}`)
		case "/api/v4/projects/42/merge_requests":
			assert.Equal("opened", r.URL.Query().Get("state"))
			assert.Equal("true", r.URL.Query().Get("with_merge_status_recheck"))
			writeJSON(w, `[{"id": 1001, "iid": 7, "project_id": 42, "title": "Use ids", "state": "opened"}]`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := newTestClient(t, server.URL)
	ref := platform.RepoRef{Platform: platform.KindGitLab, Host: "gitlab.example.com", RepoPath: "group/subgroup/project"}

	repo, err := client.GetRepository(t.Context(), ref)
	require.NoError(t, err)
	assert.Equal(platform.RepositoryIDKey(42), repo.Ref.Key)
	assert.Equal("group/subgroup", repo.Ref.Owner)
	assert.Equal("project", repo.Ref.Name)

	mrs, err := client.ListOpenMergeRequests(t.Context(), repo.Ref)
	require.NoError(t, err)
	require.Len(t, mrs, 1)
	assert.Equal(7, mrs[0].Number)
	assert.Equal([]string{
		"/api/v4/projects/group%2Fsubgroup%2Fproject",
		"/api/v4/projects/42/merge_requests",
	}, paths)
}

func TestClientGetRepositoryWithPinnedIDFetchesProjectByIDAndReturnsRenamedRoute(t *testing.T) {
	assert := assert.New(t)
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.EscapedPath())
		if r.URL.EscapedPath() != "/api/v4/projects/1001" {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, `{
			"id": 1001,
			"path": "new-name",
			"path_with_namespace": "new-group/new-name",
			"name": "New Name"
		}`)
	}))
	defer server.Close()

	client := newTestClient(t, server.URL)
	repo, err := client.GetRepository(t.Context(), platform.RepoRef{
		Platform: platform.KindGitLab, Host: "gitlab.example.com",
		RepoPath: "old-group/old-name", Key: platform.RepositoryIDKey(1001),
	})
	require.NoError(t, err)

	assert.Equal([]string{"/api/v4/projects/1001"}, paths)
	assert.Equal("new-group", repo.Ref.Owner)
	assert.Equal("new-name", repo.Ref.Name)
	assert.Equal("new-group/new-name", repo.Ref.RepoPath)
	assert.Equal(platform.RepositoryIDKey(1001), repo.Ref.Key)
}

func TestForegroundTimeoutDoesNotApplyToRepositoryReads(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, `{
			"id": 42,
			"path": "project",
			"path_with_namespace": "group/project",
			"name": "Project"
		}`)
	}))
	defer server.Close()

	client := newTestClient(t, server.URL, WithForegroundTimeoutForTesting(time.Nanosecond)) //nolint:kennlint // deadlinetest: the foreground budget must expire immediately; repository reads must ignore it
	_, err := client.GetRepository(t.Context(), platform.RepoRef{RepoPath: "group/project"})

	require.NoError(t, err)
}

func TestClientListOpenMergeRequestsPopulatesForkHeadRepoCloneURL(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.EscapedPath())
		switch r.URL.EscapedPath() {
		case "/api/v4/projects/42/merge_requests":
			writeJSON(w, `[
				{"id": 1001, "iid": 7, "project_id": 42, "source_project_id": 77, "target_project_id": 42, "source_branch": "feature/auth", "target_branch": "main", "title": "Fork base", "state": "opened"},
				{"id": 1002, "iid": 8, "project_id": 42, "source_project_id": 77, "target_project_id": 42, "source_branch": "feature/auth-ui", "target_branch": "feature/auth", "title": "Fork tip", "state": "opened"},
				{"id": 1003, "iid": 9, "project_id": 42, "source_project_id": 42, "target_project_id": 42, "source_branch": "feature/local", "target_branch": "main", "title": "Local", "state": "opened"},
				{"id": 1004, "iid": 10, "project_id": 42, "target_project_id": 42, "source_branch": "feature/deleted", "target_branch": "main", "title": "Deleted fork", "state": "opened"}
			]`)
		case "/api/v4/projects/77":
			writeJSON(w, `{
				"id": 77,
				"path": "project",
				"path_with_namespace": "fork/project",
				"http_url_to_repo": "https://gitlab.example.com/fork/project.git"
			}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := newTestClient(t, server.URL)
	ref := platform.RepoRef{
		Platform: platform.KindGitLab,
		Host:     "gitlab.example.com",
		RepoPath: "group/project",
		Key:      platform.RepositoryIDKey(42),
		CloneURL: "https://gitlab.example.com/group/project.git",
	}

	mrs, err := client.ListOpenMergeRequests(t.Context(), ref)
	require.NoError(err)
	require.Len(mrs, 4)
	assert.Equal("https://gitlab.example.com/fork/project.git", mrs[0].HeadRepoCloneURL)
	assert.Equal("https://gitlab.example.com/fork/project.git", mrs[1].HeadRepoCloneURL)
	assert.Equal("https://gitlab.example.com/group/project.git", mrs[2].HeadRepoCloneURL)
	assert.False(mrs[2].HeadRepoCloneURLUnknown)
	assert.Empty(mrs[3].HeadRepoCloneURL)
	assert.True(mrs[3].HeadRepoCloneURLUnknown)
	assert.Equal([]string{
		"/api/v4/projects/42/merge_requests",
		"/api/v4/projects/77",
	}, paths)
}

// TestClientListOpenMergeRequestsEnrichmentStaysOptional verifies that the
// per-MR source-project clone URL lookups inside the open-MR list run on the
// optional budget, not the essential reserve, and that a budget-refused
// lookup degrades to an unknown head repo instead of discarding the fetched
// list. Otherwise a repository with many uncached fork MRs could drain the
// discovery reserve on enrichment or lose the whole list to one refusal.
func TestClientListOpenMergeRequestsEnrichmentStaysOptional(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	var forkLookups atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case "/api/v4/projects/42/merge_requests":
			writeJSON(w, `[
				{"id": 1001, "iid": 7, "project_id": 42, "source_project_id": 77, "target_project_id": 42, "source_branch": "feature/auth", "target_branch": "main", "title": "Fork MR", "state": "opened"}
			]`)
		case "/api/v4/projects/77":
			forkLookups.Add(1)
			writeJSON(w, `{
				"id": 77,
				"path": "project",
				"path_with_namespace": "fork/project",
				"http_url_to_repo": "https://gitlab.example.com/fork/project.git"
			}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	// Reserve of 3: enough that a wrongly-essential enrichment lookup would
	// succeed on the reserve; the optional ceiling is fully spent.
	budget := ghsync.NewSyncBudgetWithEssentialReserve(30)
	budget.Spend(27)
	client := newTestClient(t, server.URL, WithTransport(ghsync.WrapSyncBudgetTransport(http.DefaultTransport, budget)))
	ref := platform.RepoRef{
		Platform: platform.KindGitLab,
		Host:     "gitlab.example.com",
		RepoPath: "group/project",
		Key:      platform.RepositoryIDKey(42),
		CloneURL: "https://gitlab.example.com/group/project.git",
	}

	ctx := ghsync.WithEssentialSyncBudget(ghsync.WithSyncBudget(t.Context()))
	mrs, err := client.ListOpenMergeRequests(ctx, ref)
	require.NoError(err,
		"a budget-refused enrichment must not discard the fetched list")
	require.Len(mrs, 1)
	assert.True(mrs[0].HeadRepoCloneURLUnknown,
		"refused enrichment must degrade to an unknown head repo")
	assert.Empty(mrs[0].HeadRepoCloneURL)
	assert.Zero(forkLookups.Load(),
		"enrichment must not spend the essential reserve")
}

func TestClientListOpenMergeRequestsContinuesWhenForkHeadRepoLookupFails(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusNotFound} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			assert := assert.New(t)
			require := require.New(t)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.EscapedPath() {
				case "/api/v4/projects/42/merge_requests":
					writeJSON(w, `[
						{"id": 1001, "iid": 7, "project_id": 42, "source_project_id": 77, "target_project_id": 42, "source_branch": "feature/auth", "target_branch": "main", "title": "Fork base", "state": "opened"}
					]`)
				case "/api/v4/projects/77":
					http.Error(w, http.StatusText(status), status)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()

			client := newTestClient(t, server.URL)
			ref := platform.RepoRef{
				Platform: platform.KindGitLab,
				Host:     "gitlab.example.com",
				Owner:    "group",
				Name:     "project",
				RepoPath: "group/project",
				Key:      platform.RepositoryIDKey(42),
				CloneURL: "https://gitlab.example.com/group/project.git",
			}

			mrs, err := client.ListOpenMergeRequests(t.Context(), ref)
			require.NoError(err)
			require.Len(mrs, 1)
			assert.Equal(7, mrs[0].Number)
			assert.Empty(mrs[0].HeadRepoCloneURL)
			assert.True(mrs[0].HeadRepoCloneURLUnknown,
				"an unavailable fork project must preserve any stored clone URL")

			database := dbtest.Open(t)
			repoID, err := reposeed.Seed(t.Context(), database, platformdb.DBRepoIdentity(ref))
			require.NoError(err)
			known := platformdb.DBMergeRequest(repoID, mrs[0])
			known.HeadRepoCloneURL = "https://gitlab.example.com/fork/project.git"
			known.HeadRepoCloneURLUnknown = false
			_, err = database.UpsertMergeRequest(t.Context(), known)
			require.NoError(err)
			_, err = database.UpsertMergeRequest(t.Context(), platformdb.DBMergeRequest(repoID, mrs[0]))
			require.NoError(err)
			stored, err := database.GetMergeRequestByRepoIDAndNumber(t.Context(), repoID, 7)
			require.NoError(err)
			require.NotNil(stored)
			assert.Equal("https://gitlab.example.com/fork/project.git", stored.HeadRepoCloneURL)
		})
	}
}

func TestClientListOpenMergeRequestsPropagatesTransientForkHeadRepoLookupFailures(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case "/api/v4/projects/42/merge_requests":
			writeJSON(w, `[
				{"id": 1001, "iid": 7, "project_id": 42, "source_project_id": 404, "target_project_id": 42, "source_branch": "feature/auth", "target_branch": "main", "title": "Fork base", "state": "opened"}
			]`)
		case "/api/v4/projects/404":
			http.Error(w, "temporary failure", http.StatusBadGateway)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := newTestClient(t, server.URL)
	ref := platform.RepoRef{
		Platform: platform.KindGitLab,
		Host:     "gitlab.example.com",
		RepoPath: "group/project",
		Key:      platform.RepositoryIDKey(42),
		CloneURL: "https://gitlab.example.com/group/project.git",
	}

	_, err := client.ListOpenMergeRequests(t.Context(), ref)
	require.Error(err)
	var platformErr *platform.Error
	assert.NotErrorAs(err, &platformErr)
	assert.Contains(err.Error(), "temporary failure")
}

func TestClientGetMergeRequestContinuesWhenForkHeadRepoLookupFails(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case "/api/v4/projects/42/merge_requests/7/approvals":
			writeJSON(w, `{}`)
		case "/api/v4/projects/42/merge_requests/7":
			writeJSON(w, `{
				"id": 1001,
				"iid": 7,
				"project_id": 42,
				"source_project_id": 77,
				"target_project_id": 42,
				"source_branch": "feature/auth",
				"target_branch": "main",
				"title": "Fork base",
				"state": "opened"
			}`)
		case "/api/v4/projects/77":
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := newTestClient(t, server.URL)
	ref := platform.RepoRef{
		Platform: platform.KindGitLab,
		Host:     "gitlab.example.com",
		RepoPath: "group/project",
		Key:      platform.RepositoryIDKey(42),
		CloneURL: "https://gitlab.example.com/group/project.git",
	}

	mr, err := client.GetMergeRequest(t.Context(), ref, 7)
	require.NoError(err)
	assert.Equal(7, mr.Number)
	assert.Empty(mr.HeadRepoCloneURL)
}

func TestClientGetMergeRequestWithoutApproval(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"no approvers":         `{"approved":true}`,
		"not approved":         `{"approved":false,"approved_by":[{"user":{"username":"ada"}}]}`,
		"endpoint unavailable": "",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v4/projects/42/merge_requests/7" {
					writeJSON(w, `{"id":1001,"iid":7,"project_id":42,"source_project_id":42}`)
					return
				}
				if r.URL.Path == "/api/v4/projects/42/merge_requests/7/approvals" && body != "" {
					writeJSON(w, body)
					return
				}
				http.NotFound(w, r)
			}))
			defer server.Close()
			mr, err := newTestClient(t, server.URL).GetMergeRequest(t.Context(), projectRef(), 7)
			require.NoError(t, err)
			assert.Equal(t, 7, mr.Number)
			assert.Empty(t, mr.ReviewDecision)
		})
	}
}

func TestClientGetMergeRequestUsesMergedByFallback(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case "/api/v4/projects/42/merge_requests/7/approvals":
			writeJSON(w, `{}`)
		case "/api/v4/projects/42/merge_requests/7":
			writeJSON(w, `{
				"id": 1001,
				"iid": 7,
				"project_id": 42,
				"title": "Merged legacy MR",
				"state": "merged",
				"web_url": "https://gitlab.example.com/group/project/-/merge_requests/7",
				"author": {"username": "ada"},
				"source_branch": "feature",
				"target_branch": "main",
				"sha": "abc",
				"created_at": "2026-04-01T10:00:00Z",
				"updated_at": "2026-04-02T10:00:00Z",
				"merged_at": "2026-04-02T10:00:00Z",
				"merged_by": {"username": "legacy-admin"}
			}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := newTestClient(t, server.URL)
	ref := platform.RepoRef{Platform: platform.KindGitLab, Host: "gitlab.example.com", Key: platform.RepositoryIDKey(42)}

	mr, err := client.GetMergeRequest(t.Context(), ref, 7)
	require.NoError(err)
	assert.Equal("legacy-admin", mr.MergedBy)
}

func TestClientRecordsRateLimitRequests(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	database := dbtest.Open(t)

	resetAt := time.Now().Add(30 * time.Minute).Unix()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("RateLimit-Limit", "600")
		w.Header().Set("RateLimit-Remaining", "599")
		w.Header().Set("RateLimit-Reset", strconv.FormatInt(resetAt, 10))
		writeJSON(w, `{
			"id": 42,
			"path": "project",
			"path_with_namespace": "group/project",
			"name": "Project"
		}`)
	}))
	defer server.Close()

	rt := ratelimit.NewPlatformRateTracker(database, "gitlab", "gitlab.example.com", "host", "rest")
	client := newTestClient(t, server.URL, WithRateTracker(rt))
	_, err := client.GetRepository(t.Context(), platform.RepoRef{
		Platform: platform.KindGitLab,
		Host:     "gitlab.example.com",
		RepoPath: "group/project",
	})
	require.NoError(err)

	rt.Flush()
	row, err := database.GetPlatformRateLimit("gitlab", "gitlab.example.com", "host", "rest")
	require.NoError(err)
	require.NotNil(row)
	assert.Equal("gitlab", row.Platform)
	assert.Equal(1, row.RequestsHour)
	assert.Equal(600, row.RateLimit)
	assert.Equal(599, row.RateRemaining)
	require.NotNil(row.RateResetAt)
	assert.Equal(resetAt, row.RateResetAt.Unix())
}

func TestClientDoesNotSynthesizeRateLimitResetWhenHeaderMissing(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	database := dbtest.Open(t)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("RateLimit-Limit", "600")
		w.Header().Set("RateLimit-Remaining", "599")
		// Deliberately no RateLimit-Reset header: the provider did not
		// observe a reset time for this response.
		writeJSON(w, `{
			"id": 42,
			"path": "project",
			"path_with_namespace": "group/project",
			"name": "Project"
		}`)
	}))
	defer server.Close()

	rt := ratelimit.NewPlatformRateTracker(database, "gitlab", "gitlab.example.com", "host", "rest")
	client := newTestClient(t, server.URL, WithRateTracker(rt))
	_, err := client.GetRepository(t.Context(), platform.RepoRef{
		Platform: platform.KindGitLab,
		Host:     "gitlab.example.com",
		RepoPath: "group/project",
	})
	require.NoError(err)

	// A missing reset header must be recorded as unknown (nil), never as a
	// non-nil zero timestamp. The rate tracker's nil-for-unknown contract is
	// what keeps the archive budget ceiling at zero: any non-nil resetAt within
	// the coming hour reads as a live provider signal to release surplus, and a
	// fabricated or year-one reset would falsely trigger that release even
	// though no provider ever reported it.
	resetAt := rt.ResetAt()
	require.Nil(resetAt)

	budget := ghsync.NewSyncBudget(1000)
	assert.False(budget.CanSpendArchive(1, time.Now(), resetAt, 100))
}

func TestClientSyncBudgetChargesOnlyMarkedRoundTrips(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		writeJSON(w, `{"id":42,"path":"project","path_with_namespace":"group/project","name":"Project"}`)
	}))
	defer server.Close()

	budget := ghsync.NewSyncBudget(100)
	client := newTestClient(t, server.URL, WithTransport(ghsync.WrapSyncBudgetTransport(http.DefaultTransport, budget)))
	ref := platform.RepoRef{
		Platform: platform.KindGitLab, Host: "gitlab.example.com", RepoPath: "group/project",
	}
	_, err := client.GetRepository(t.Context(), ref)
	require.NoError(err)
	assert.Equal(0, budget.Spent())

	_, err = client.GetRepository(ghsync.WithSyncBudget(t.Context()), ref)
	require.NoError(err)
	assert.Equal(1, budget.Spent())
	assert.Zero(budget.ArchiveSpent())

	_, err = client.GetRepository(ghsync.WithArchiveSyncBudget(t.Context()), ref)
	require.NoError(err)
	assert.Equal(2, budget.Spent())
	assert.Equal(1, budget.ArchiveSpent())
	assert.Equal(3, requests)
}

func TestClientArchiveAttemptAllowanceCapsProviderRetries(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	var mu sync.Mutex
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		requests++
		mu.Unlock()
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer server.Close()

	budget := ghsync.NewSyncBudget(100)
	// Retries stay enabled here: the pinned GitLab SDK retries 5xx up to five
	// times, so without a per-attempt ceiling one admitted archive request
	// could make six wire attempts and overspend the protected live floor.
	client, err := NewClient(
		"gitlab.example.com", testTokenSource("token"),
		WithBaseURLForTesting(server.URL+"/api/v4"), WithTransport(ghsync.WrapSyncBudgetTransport(http.DefaultTransport, budget)))
	require.NoError(err)
	ref := platform.RepoRef{
		Platform: platform.KindGitLab, Host: "gitlab.example.com", RepoPath: "group/project",
	}
	ctx := ghsync.WithArchiveAttemptAllowance(ghsync.WithArchiveSyncBudget(t.Context()), 2, 0)

	_, err = client.GetRepository(ctx, ref)
	require.Error(err)
	require.ErrorIs(err, platform.ErrArchiveAttemptBudget)

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(2, requests, "SDK retries must not exceed the admitted allowance")
	assert.Equal(2, budget.ArchiveSpent())
}

func TestClientDoesNotRetryPostAfterAmbiguousFailure(t *testing.T) {
	for _, tc := range []struct {
		name      string
		lostReply bool
	}{
		{name: "server error"},
		{name: "lost reply", lostReply: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var posts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if posts.Add(1) == 1 && !tc.lostReply {
					http.Error(w, "bad gateway", http.StatusBadGateway)
					return
				}
				writeJSON(w, `{"id": 1, "body": "hello"}`)
			}))
			defer server.Close()
			transport := platform.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
				resp, err := http.DefaultTransport.RoundTrip(r)
				if err != nil || !tc.lostReply {
					return resp, err
				}
				_ = resp.Body.Close()
				return nil, &net.OpError{Op: "read", Net: "tcp", Err: syscall.EAGAIN}
			})
			client, err := NewClient("gitlab.example.com", testTokenSource("token"), WithBaseURLForTesting(server.URL+"/api/v4"), WithTransport(transport))
			require.NoError(t, err)
			_, err = client.CreateMergeRequestComment(t.Context(), projectRef(), 7, "hello")
			require.Error(t, err)
			require.EqualValues(t, 1, posts.Load())
		})
	}
}

func TestClientDoesNotRetryNXDOMAIN(t *testing.T) {
	var attempts atomic.Int32
	transport := platform.RoundTripFunc(func(*http.Request) (*http.Response, error) {
		attempts.Add(1)
		return nil, &net.OpError{
			Op:  "dial",
			Net: "tcp",
			Err: &net.DNSError{
				Err:        "no such host",
				Name:       "missing.example",
				IsNotFound: true,
			},
		}
	})
	client, err := NewClient(
		"gitlab.example.com",
		testTokenSource("token"),
		WithBaseURLForTesting("https://missing.example/api/v4"),
		WithTransport(transport),
	)
	require.NoError(t, err)

	_, err = client.GetRepository(t.Context(), projectRef())
	require.Error(t, err)
	require.EqualValues(t, 1, attempts.Load())
}

func TestClientReadsTokenSourceForEachRequest(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	source := newMutableTestTokenSource("first-token")
	var tokens []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tokens = append(tokens, r.Header.Get("Private-Token"))
		assert.Equal("/api/v4/projects/group%2Fproject", r.URL.EscapedPath())
		writeJSON(w, `{
			"id": 42,
			"path": "project",
			"path_with_namespace": "group/project",
			"name": "Project"
		}`)
	}))
	defer server.Close()

	client, err := NewClient(
		"gitlab.example.com",
		source,
		WithBaseURLForTesting(server.URL+"/api/v4"), WithTransport(http.DefaultTransport))
	require.NoError(err)
	ref := platform.RepoRef{
		Platform: platform.KindGitLab,
		Host:     "gitlab.example.com",
		RepoPath: "group/project",
	}

	_, err = client.GetRepository(t.Context(), ref)
	require.NoError(err)
	source.token = "second-token"
	_, err = client.GetRepository(t.Context(), ref)
	require.NoError(err)

	assert.Equal([]string{"first-token", "second-token"}, tokens)
}

func TestClientRejectsAlreadyEscapedProjectPathBeforeDoubleEscaping(t *testing.T) {
	client := newTestClient(t, "http://127.0.0.1")

	_, err := client.GetRepository(t.Context(), platform.RepoRef{
		Platform: platform.KindGitLab,
		Host:     "gitlab.example.com",
		RepoPath: "group%2Fproject",
	})

	require.Error(t, err)
	assert.ErrorIs(t, err, platform.ErrInvalidRepoRef)
}

func TestPreviewNamespaceUsesGroupFirstFallbackPaginatesAndFiltersArchived(t *testing.T) {
	assert := assert.New(t)
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.EscapedPath())
		assert.Equal("false", r.URL.Query().Get("archived"))
		assert.Equal("true", r.URL.Query().Get("include_subgroups"))
		switch r.URL.Query().Get("page") {
		case "", "1":
			w.Header().Set("X-Next-Page", "2")
			writeJSON(w, `[
				{"id": 1, "path": "one", "path_with_namespace": "kenn-forge/one", "archived": false},
				{"id": 2, "path": "old", "path_with_namespace": "kenn-forge/old", "archived": true}
			]`)
		case "2":
			writeJSON(w, `[{"id": 3, "path": "two", "path_with_namespace": "kenn-forge/subgroup/two", "archived": false}]`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := newTestClient(t, server.URL)
	preview, err := client.PreviewNamespace(t.Context(), "kenn-forge", PreviewOptions{Limit: 10})
	require.NoError(t, err)

	require.Len(t, preview.Repositories, 2)
	assert.Equal(3, preview.ScannedCount)
	assert.Equal(2, preview.ReturnedCount)
	assert.False(preview.Truncated)
	assert.Empty(preview.PartialErrors)
	assert.Equal([]string{"kenn-forge/one", "kenn-forge/subgroup/two"}, []string{
		preview.Repositories[0].Ref.RepoPath,
		preview.Repositories[1].Ref.RepoPath,
	})
	assert.Equal([]string{
		"/api/v4/groups/kenn-forge/projects",
		"/api/v4/groups/kenn-forge/projects",
	}, paths)
}

func TestListRepositoriesIncludesArchivedProjects(t *testing.T) {
	assert := assert.New(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Empty(r.URL.Query().Get("archived"),
			"configuration enumeration must not filter archived projects server-side")
		writeJSON(w, `[
			{"id": 1, "path": "one", "path_with_namespace": "kenn-forge/one", "archived": false},
			{"id": 2, "path": "old", "path_with_namespace": "kenn-forge/old", "archived": true}
		]`)
	}))
	defer server.Close()

	client := newTestClient(t, server.URL)
	repos, err := client.ListRepositories(
		t.Context(), "kenn-forge",
		platform.RepositoryListOptions{IncludeArchived: true},
	)
	require.NoError(t, err)

	require.Len(t, repos, 2)
	assert.False(repos[0].Archived)
	assert.True(repos[1].Archived)
}

func TestListRepositoriesFiltersArchivedByDefault(t *testing.T) {
	assert := assert.New(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal("false", r.URL.Query().Get("archived"),
			"default listings must filter archived server-side, before any limit applies")
		writeJSON(w, `[
			{"id": 1, "path": "one", "path_with_namespace": "kenn-forge/one", "archived": false}
		]`)
	}))
	defer server.Close()

	client := newTestClient(t, server.URL)
	repos, err := client.ListRepositories(
		t.Context(), "kenn-forge", platform.RepositoryListOptions{},
	)
	require.NoError(t, err)

	require.Len(t, repos, 1)
	assert.False(repos[0].Archived)
}

func TestPreviewNamespaceFallsBackToUserProjectsAfterGroupNotFound(t *testing.T) {
	assert := assert.New(t)
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.EscapedPath())
		switch r.URL.EscapedPath() {
		case "/api/v4/groups/alice/projects":
			http.NotFound(w, r)
		case "/api/v4/users/alice/projects":
			writeJSON(w, `[
				{"id": 10, "path": "tool", "path_with_namespace": "alice/tool", "archived": false},
				{"id": 11, "path": "foreign", "path_with_namespace": "someone/foreign", "archived": false}
			]`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := newTestClient(t, server.URL)
	preview, err := client.PreviewNamespace(t.Context(), "alice", PreviewOptions{})
	require.NoError(t, err)

	require.Len(t, preview.Repositories, 1)
	assert.Equal("alice/tool", preview.Repositories[0].Ref.RepoPath)
	assert.Equal(2, preview.ScannedCount)
	assert.Equal(1, preview.ReturnedCount)
	assert.Equal([]string{"/api/v4/groups/alice/projects", "/api/v4/users/alice/projects"}, paths)
}

func TestPreviewNamespaceMatchesCaseInsensitivelyAndPreservesCanonicalCasing(t *testing.T) {
	t.Run("group and subgroup", func(t *testing.T) {
		assert := assert.New(t)
		require := require.New(t)
		var paths []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			paths = append(paths, r.URL.EscapedPath())
			if r.URL.EscapedPath() != "/api/v4/groups/org%2Fsubgroup/projects" {
				http.NotFound(w, r)
				return
			}
			writeJSON(w, `[
				{"id": 1, "path": "Repo-One", "path_with_namespace": "Org/SubGroup/Repo-One", "archived": false},
				{"id": 2, "path": "Nested", "path_with_namespace": "Org/SubGroup/Deep/Nested", "archived": false},
				{"id": 3, "path": "Repo-Other", "path_with_namespace": "Org/SubGroup-Other/Repo-Other", "archived": false},
				{"id": 4, "path": "Shared", "path_with_namespace": "External/Shared", "archived": false}
			]`)
		}))
		t.Cleanup(server.Close)

		client := newTestClient(t, server.URL)
		preview, err := client.PreviewNamespace(t.Context(), "org/subgroup", PreviewOptions{Limit: 10})
		require.NoError(err)

		assert.Equal([]string{"/api/v4/groups/org%2Fsubgroup/projects"}, paths)
		assert.Equal(4, preview.ScannedCount)
		assert.Equal(2, preview.ReturnedCount)
		require.Len(preview.Repositories, 2)
		assert.Equal("Org/SubGroup", preview.Repositories[0].Ref.Owner)
		assert.Equal("Repo-One", preview.Repositories[0].Ref.Name)
		assert.Equal("Org/SubGroup/Repo-One", preview.Repositories[0].Ref.RepoPath)
		assert.Equal("Org/SubGroup/Deep", preview.Repositories[1].Ref.Owner)
		assert.Equal("Nested", preview.Repositories[1].Ref.Name)
		assert.Equal("Org/SubGroup/Deep/Nested", preview.Repositories[1].Ref.RepoPath)
	})

	t.Run("user fallback", func(t *testing.T) {
		assert := assert.New(t)
		require := require.New(t)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.EscapedPath() {
			case "/api/v4/groups/alice/projects":
				http.NotFound(w, r)
			case "/api/v4/users/alice/projects":
				writeJSON(w, `[
					{"id": 10, "path": "Tool", "path_with_namespace": "Alice/Tool", "archived": false},
					{"id": 11, "path": "Other", "path_with_namespace": "Alice-Bot/Other", "archived": false},
					{"id": 12, "path": "Foreign", "path_with_namespace": "Someone/Foreign", "archived": false}
				]`)
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(server.Close)

		client := newTestClient(t, server.URL)
		preview, err := client.PreviewNamespace(t.Context(), "alice", PreviewOptions{Limit: 10})
		require.NoError(err)

		assert.Equal(3, preview.ScannedCount)
		assert.Equal(1, preview.ReturnedCount)
		require.Len(preview.Repositories, 1)
		assert.Equal("Alice", preview.Repositories[0].Ref.Owner)
		assert.Equal("Tool", preview.Repositories[0].Ref.Name)
		assert.Equal("Alice/Tool", preview.Repositories[0].Ref.RepoPath)
	})

	t.Run("path boundary excludes sibling prefix", func(t *testing.T) {
		assert := assert.New(t)
		require := require.New(t)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.EscapedPath() != "/api/v4/groups/org%2Fsub/projects" {
				http.NotFound(w, r)
				return
			}
			writeJSON(w, `[
				{"id": 20, "path": "repo", "path_with_namespace": "Org/Sub-Other/repo", "archived": false},
				{"id": 21, "path": "repo", "path_with_namespace": "Org/Sub/repo", "archived": false}
			]`)
		}))
		t.Cleanup(server.Close)

		client := newTestClient(t, server.URL)
		preview, err := client.PreviewNamespace(t.Context(), "org/sub", PreviewOptions{Limit: 10})
		require.NoError(err)

		assert.Equal(2, preview.ScannedCount)
		assert.Equal(1, preview.ReturnedCount)
		require.Len(preview.Repositories, 1)
		assert.Equal("Org/Sub/repo", preview.Repositories[0].Ref.RepoPath)
	})
}

func TestPreviewNamespaceHonorsCancellationAndForegroundTimeout(t *testing.T) {
	t.Run("canceled context returns before request", func(t *testing.T) {
		requested := false
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requested = true
			writeJSON(w, `[]`)
		}))
		defer server.Close()

		client := newTestClient(t, server.URL)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		_, err := client.PreviewNamespace(ctx, "kenn-forge", PreviewOptions{})

		require.Error(t, err)
		require.ErrorIs(t, err, context.Canceled)
		assert.False(t, requested)
	})

	t.Run("foreground timeout cancels slow request", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		}))
		defer server.Close()

		client := newTestClient(t, server.URL, WithForegroundTimeoutForTesting(time.Nanosecond)) //nolint:kennlint // deadlinetest: the namespace preview must return the foreground deadline error
		_, err := client.PreviewNamespace(t.Context(), "kenn-forge", PreviewOptions{})

		require.Error(t, err)
		require.ErrorIs(t, err, context.DeadlineExceeded)
	})
}

func TestPreviewNamespaceTruncatesAtLimitAndCapsAtHardLimit(t *testing.T) {
	assert := assert.New(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		limit, err := strconv.Atoi(r.URL.Query().Get("per_page"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if limit > maxPreviewLimit {
			http.Error(w, "limit too high", http.StatusBadRequest)
			return
		}

		writeJSON(w, `[
			{"id": 1, "path": "one", "path_with_namespace": "kenn-forge/one"},
			{"id": 2, "path": "two", "path_with_namespace": "kenn-forge/two"},
			{"id": 3, "path": "three", "path_with_namespace": "kenn-forge/three"}
		]`)
	}))
	defer server.Close()

	client := newTestClient(t, server.URL)
	preview, err := client.PreviewNamespace(t.Context(), "kenn-forge", PreviewOptions{Limit: 2_000})
	require.NoError(t, err)

	assert.Equal(maxPreviewLimit, preview.Limit)
	assert.Equal(3, preview.ScannedCount)
	assert.Equal(3, preview.ReturnedCount)
	assert.True(preview.Truncated)
}

// serveGitLabProjects serves projects with GitLab's offset pagination: page N
// starts at (N-1)*per_page, and the server may cap per_page.
func serveGitLabProjects(
	t *testing.T, user bool, maxPerPage int, projects func(page int) []string,
) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user && strings.Contains(r.URL.Path, "/groups/") {
			http.NotFound(w, r)
			return
		}
		page, pageErr := strconv.Atoi(r.URL.Query().Get("page"))
		perPage, sizeErr := strconv.Atoi(r.URL.Query().Get("per_page"))
		if pageErr != nil || sizeErr != nil {
			http.Error(w, "bad page", http.StatusBadRequest)
			return
		}
		perPage = min(perPage, maxPerPage)
		all := projects(page)
		start := min((page-1)*perPage, len(all))
		end := min(start+perPage, len(all))
		if end < len(all) {
			w.Header().Set("X-Next-Page", strconv.Itoa(page+1))
		}
		writeJSON(w, "["+strings.Join(all[start:end], ",")+"]")
	}))
	t.Cleanup(server.Close)
	return server
}

func gitLabProjectJSON(id int, namespace string) string {
	return fmt.Sprintf(`{"id":%d,"path":"p%d","path_with_namespace":"%s/p%d"}`, id, id, namespace, id)
}

func TestPreviewNamespacePagesReturnEachProjectOnce(t *testing.T) {
	own := make([]string, 0, 201)
	for id := 1; id <= 201; id++ {
		own = append(own, gitLabProjectJSON(id, "demo"))
	}
	shared := append([]string{gitLabProjectJSON(900, "elsewhere")}, own...)
	for _, tc := range []struct {
		name       string
		limit      int
		maxPerPage int
		projects   func(page int) []string
		wantLast   int
	}{
		{name: "one page", limit: 100, maxPerPage: 100, projects: func(int) []string { return own }, wantLast: 100},
		{name: "one past a page", limit: 101, maxPerPage: 100, projects: func(int) []string { return own }, wantLast: 101},
		{name: "half a page more", limit: 150, maxPerPage: 100, projects: func(int) []string { return own }, wantLast: 150},
		{name: "two pages", limit: 200, maxPerPage: 100, projects: func(int) []string { return own }, wantLast: 200},
		{name: "default limit skips a shared project", limit: 0, maxPerPage: 100, projects: func(int) []string { return shared }, wantLast: 200},
		{name: "server caps the page size", limit: 101, maxPerPage: 30, projects: func(int) []string { return own }, wantLast: 101},
		{
			name: "project created between pages", limit: 150, maxPerPage: 100,
			projects: func(page int) []string {
				if page == 1 {
					return own
				}
				return append([]string{gitLabProjectJSON(901, "demo")}, own...)
			},
			wantLast: 150,
		},
	} {
		for _, user := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/user=%t", tc.name, user), func(t *testing.T) {
				server := serveGitLabProjects(t, user, tc.maxPerPage, tc.projects)
				client := newTestClient(t, server.URL)
				preview, err := client.PreviewNamespace(t.Context(), "demo", PreviewOptions{Limit: tc.limit})
				require.NoError(t, err)

				want := make([]string, 0, tc.wantLast)
				for id := 1; id <= tc.wantLast; id++ {
					want = append(want, fmt.Sprintf("demo/p%d", id))
				}
				got := make([]string, 0, len(preview.Repositories))
				for _, repo := range preview.Repositories {
					got = append(got, repo.Ref.RepoPath)
				}
				assert.Equal(t, want, got)
			})
		}
	}
}

func TestListRepositoriesReportsLaterPageFailure(t *testing.T) {
	for _, user := range []bool{false, true} {
		t.Run(fmt.Sprintf("user=%t", user), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if user && strings.Contains(r.URL.Path, "/groups/") {
					http.NotFound(w, r)
					return
				}
				if r.URL.Query().Get("page") == "2" {
					http.Error(w, "no access", http.StatusForbidden)
					return
				}
				w.Header().Set("X-Next-Page", "2")
				writeJSON(w, "["+gitLabProjectJSON(1, "demo")+"]")
			}))
			defer server.Close()

			client := newTestClient(t, server.URL)
			repos, err := client.ListRepositories(t.Context(), "demo", platform.RepositoryListOptions{})
			require.ErrorIs(t, err, platform.ErrPermissionDenied)
			assert.Empty(t, repos)
		})
	}
}

func TestPreviewNamespaceReturnsPartialMetadataAfterLaterPageFailure(t *testing.T) {
	newRequire := require.New
	assert := assert.New(t)
	require := require.New(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("page") {
		case "", "1":
			w.Header().Set("X-Next-Page", "2")
			writeJSON(w, `[{"id": 1, "path": "one", "path_with_namespace": "kenn-forge/one"}]`)
		case "2":
			http.Error(w, "temporary upstream failure", http.StatusTeapot)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := newTestClient(t, server.URL)
	preview, err := client.PreviewNamespace(t.Context(), "kenn-forge", PreviewOptions{Limit: 10})
	require.NoError(err)

	require.Len(preview.Repositories, 1)
	assert.True(preview.Truncated)
	require.Len(preview.PartialErrors, 1)
	assert.Equal("kenn-forge", preview.PartialErrors[0].Namespace)
	assert.Equal(int64(2), preview.PartialErrors[0].Page)
	assert.Equal("upstream_error", preview.PartialErrors[0].Code)

	for _, user := range []bool{false, true} {
		t.Run(fmt.Sprintf("user=%t", user), func(t *testing.T) {
			require := newRequire(t)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if user && strings.Contains(r.URL.Path, "/groups/") {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("X-Next-Page", "2")
				writeJSON(w, `[{"id":1,"path":"one","path_with_namespace":"group/one"}]`)
			}))
			defer server.Close()
			transport := platform.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.URL.Query().Get("page") == "2" {
					return nil, &platform.Error{Code: platform.ErrCodeRateLimited}
				}
				return http.DefaultTransport.RoundTrip(req)
			})
			client := newTestClient(t, server.URL, WithTransport(transport))
			_, err := client.PreviewNamespace(t.Context(), "group", PreviewOptions{Limit: 10})
			require.ErrorIs(err, platform.ErrRateLimited)
		})
	}
}

func TestReadClientFetchesMergeRequestsIssuesEventsReleasesTagsAndPipelines(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	var releaseRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case "/api/v4/projects/42/merge_requests":
			assert.Equal("true", r.URL.Query().Get("with_merge_status_recheck"))
			if r.URL.Query().Get("page") == "2" {
				writeJSON(w, `[]`)
				return
			}
			w.Header().Set("X-Next-Page", "2")
			writeJSON(w, `[{"id": 1001, "iid": 7, "project_id": 42, "title": "MR one", "state": "opened", "pipeline": {"id": 501, "status": "running"}}]`)
		case "/api/v4/projects/42/merge_requests/7/approvals":
			writeJSON(w, `{}`)
		case "/api/v4/projects/42/merge_requests/7":
			writeJSON(w, `{"id": 1001, "iid": 7, "project_id": 42, "title": "MR detail", "state": "opened", "source_branch": "feature", "target_branch": "main", "sha": "abc", "draft": false, "work_in_progress": true, "pipeline": {"id": 501, "sha": "abc", "status": "success"}}`)
		case "/api/v4/projects/42/merge_requests/7/discussions":
			writeJSON(w, `[
				{"id": "disc1", "notes": [
					{"id": 1, "body": "visible", "system": false, "author": {"username": "alice"}, "created_at": "2026-04-01T10:00:00Z"},
					{"id": 2, "body": "merged", "system": true, "author": {"username": "maintainer"}, "created_at": "2026-04-01T10:30:00Z"}
				]}
			]`)
		case "/api/v4/projects/42/merge_requests/7/commits":
			writeJSON(w, `[{"id": "abcdef123456", "title": "commit title", "message": "commit body", "author_name": "Alice", "created_at": "2026-04-01T09:00:00Z"}]`)
		case "/api/v4/projects/42/issues":
			writeJSON(w, `[{"id": 2001, "iid": 5, "project_id": 42, "title": "Issue one", "state": "opened", "user_notes_count": 2}]`)
		case "/api/v4/projects/42/issues/5":
			writeJSON(w, `{"id": 2001, "iid": 5, "project_id": 42, "title": "Issue detail", "state": "opened"}`)
		case "/api/v4/projects/42/issues/5/discussions":
			writeJSON(w, `[
				{"id": "disc10", "notes": [{"id": 10, "body": "issue note", "system": false, "author": {"username": "bob"}, "created_at": "2026-04-02T10:00:00Z"}]}
			]`)
		case "/api/v4/projects/42/issues/5/related_merge_requests":
			writeJSON(w, `[{"id":3001,"iid":11,"project_id":77,"title":"Fix issue one","web_url":"https://gitlab.example.com/acme/tools/-/merge_requests/11","references":{"full":"acme/tools!11"},"updated_at":"2026-04-02T11:00:00Z"}]`)
		case "/api/v4/projects/42/releases":
			assert.Equal("3", r.URL.Query().Get("per_page"))
			releaseRequests.Add(1)
			w.Header().Set("X-Next-Page", "2")
			writeJSON(w, `[{"tag_name": "v1.2.0"}, {"tag_name": "v1.1.0"}, {"tag_name": "v1.0.0", "name": "One", "released_at": "2026-04-03T10:00:00Z", "created_at": "2026-04-03T09:00:00Z", "commit": {"id": "abc"}}]`)
		case "/api/v4/projects/42/repository/tags":
			writeJSON(w, `[{"name": "v1.0.0", "target": "abc", "commit": {"web_url": "https://gitlab.example.com/project/-/commit/abc"}}]`)
		case "/api/v4/projects/42/pipelines":
			writeJSON(w, `[{"id": 501, "sha": "abc", "status": "running", "web_url": "https://gitlab.example.com/project/-/pipelines/501"}]`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := newTestClient(t, server.URL)
	ref := platform.RepoRef{Platform: platform.KindGitLab, Host: "gitlab.example.com", RepoPath: "kenn-forge/project", Key: platform.RepositoryIDKey(42)}

	mrs, err := client.ListOpenMergeRequests(t.Context(), ref)
	require.NoError(err)
	require.Len(mrs, 1)
	assert.Equal(7, mrs[0].Number)
	assert.Empty(mrs[0].CIStatus)

	mr, err := client.GetMergeRequest(t.Context(), ref, 7)
	require.NoError(err)
	assert.Equal("MR detail", mr.Title)
	assert.True(mr.IsDraft)
	assert.Equal("success", mr.CIStatus)

	mrEvents, err := client.ListMergeRequestEvents(t.Context(), ref, 7)
	require.NoError(err)
	require.Len(mrEvents, 3)
	assert.Equal("issue_comment", mrEvents[0].EventType)
	assert.Equal("merged", mrEvents[1].EventType)
	assert.Equal("maintainer", mrEvents[1].Author)
	assert.Equal("commit", mrEvents[2].EventType)

	issues, err := client.ListOpenIssues(t.Context(), ref)
	require.NoError(err)
	require.Len(issues, 1)
	assert.Equal(5, issues[0].Number)

	issue, err := client.GetIssue(t.Context(), ref, 5)
	require.NoError(err)
	assert.Equal("Issue detail", issue.Title)

	issueEvents, err := client.ListIssueEvents(t.Context(), ref, 5)
	require.NoError(err)
	require.Len(issueEvents, 2)
	assert.Equal("issue_comment", issueEvents[0].EventType)
	assert.Equal("cross_referenced", issueEvents[1].EventType)
	assert.JSONEq(`{
		"source_type":"PullRequest",
		"source_owner":"acme",
		"source_repo":"tools",
		"source_number":11,
		"source_title":"Fix issue one",
		"source_url":"https://gitlab.example.com/acme/tools/-/merge_requests/11",
		"is_cross_repository":true
	}`, issueEvents[1].MetadataJSON)

	releases, err := client.ListReleases(t.Context(), ref)
	require.NoError(err)
	assert.Equal(int32(1), releaseRequests.Load())
	require.Len(releases, 3)
	assert.Equal("v1.2.0", releases[0].TagName)

	tags, err := client.ListTags(t.Context(), ref)
	require.NoError(err)
	require.Len(tags, 1)
	assert.Equal("abc", tags[0].SHA)

	checks, err := client.ListCIChecks(t.Context(), ref, "abc")
	require.NoError(err)
	require.Len(checks, 1)
	assert.Equal("in_progress", checks[0].Status)
	assert.Empty(checks[0].Conclusion)
}

func TestListTagsReadsOnePage(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		w.Header().Set("X-Next-Page", strconv.Itoa(requests+1))
		if requests == 3 {
			w.Header().Del("X-Next-Page")
		}
		writeJSON(w, `[{"name": "v`+strconv.Itoa(4-requests)+`"}]`)
	}))
	t.Cleanup(server.Close)

	tags, err := newTestClient(t, server.URL).ListTags(t.Context(), platform.RepoRef{
		Platform: platform.KindGitLab, Host: "gitlab.example.com", RepoPath: "team/widgets", Key: platform.RepositoryIDKey(42),
	})

	require.NoError(err)
	require.Len(tags, 1)
	assert.Equal(t, "v3", tags[0].Name)
	assert.Equal(t, 1, requests)
}

func TestListReleasesLooksPastScheduledReleases(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name      string
		scheduled int
		want      []string
		wantErr   error
		wantSizes []string
	}{
		{name: "scheduled release hides one", scheduled: 1, want: []string{"v3", "v2", "v1"}, wantSizes: []string{"3", "100"}},
		{name: "scheduled releases fill the first page", scheduled: 3, want: []string{"v3", "v2", "v1"}, wantSizes: []string{"3", "100"}},
		{name: "some releases at the limit", scheduled: 99, want: []string{"v3"}, wantSizes: []string{"3", "100"}},
		{name: "no release within the limit", scheduled: 100, wantErr: platform.ErrPageLimit, wantSizes: []string{"3", "100"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			var rows []string
			for range tt.scheduled {
				rows = append(rows, `{"tag_name":"later","upcoming_release":true}`)
			}
			rows = append(rows, `{"tag_name":"v3"}`, `{"tag_name":"v2"}`, `{"tag_name":"v1"}`)
			var sizes []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sizes = append(sizes, r.URL.Query().Get("per_page"))
				size, err := strconv.Atoi(r.URL.Query().Get("per_page"))
				assert.NoError(t, err)
				if size < len(rows) {
					w.Header().Set("X-Next-Page", "2")
				}
				writeJSON(w, "["+strings.Join(rows[:min(size, len(rows))], ",")+"]")
			}))
			t.Cleanup(server.Close)

			releases, err := newTestClient(t, server.URL).ListReleases(t.Context(), platform.RepoRef{
				Platform: platform.KindGitLab, Host: "gitlab.example.com", RepoPath: "team/widgets", Key: platform.RepositoryIDKey(42),
			})

			require.ErrorIs(err, tt.wantErr)
			var tags []string
			for _, release := range releases {
				tags = append(tags, release.TagName)
			}
			assert.Equal(t, tt.want, tags)
			assert.Equal(t, tt.wantSizes, sizes)
		})
	}
}

func TestReadClientSeparatesDiscussionEventsFromReviewThreads(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	discussionsJSON := `[
		{
			"id": "discussion-1",
			"notes": [
				{
					"id": 101,
					"body": "inline note",
					"system": false,
					"author": {"username": "reviewer"},
					"resolvable": true,
					"resolved": false,
					"created_at": "2026-05-10T12:00:00Z",
					"updated_at": "2026-05-10T12:00:00Z",
					"position": {
						"base_sha": "base",
						"start_sha": "base",
						"head_sha": "head",
						"position_type": "text",
						"new_path": "src/main.go",
						"new_line": 9
					}
				},
				{
					"id": 102,
					"body": "discussion reply",
					"system": false,
					"author": {"username": "author"},
					"resolvable": true,
					"resolved": false,
					"created_at": "2026-05-10T12:01:00Z",
					"updated_at": "2026-05-10T12:01:00Z"
				}
			]
		}
	]`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case "/api/v4/projects/42/merge_requests/7/discussions":
			writeJSON(w, discussionsJSON)
		case "/api/v4/projects/42/merge_requests/7/commits":
			writeJSON(w, `[]`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := newTestClient(t, server.URL)
	ref := platform.RepoRef{Platform: platform.KindGitLab, Host: "gitlab.example.com", Key: platform.RepositoryIDKey(42)}

	events, err := client.ListMergeRequestEvents(t.Context(), ref, 7)
	require.NoError(err)
	require.Len(events, 1)
	assert.Equal("issue_comment", events[0].EventType)
	assert.Equal("discussion reply", events[0].Body)
	assert.Equal("discussion-1", events[0].ThreadID)

	threads, err := client.ListMergeRequestReviewThreads(t.Context(), ref, 7)
	require.NoError(err)
	require.Len(threads, 1)
	assert.Equal("discussion-1", threads[0].ProviderThreadID)
	assert.Equal("101", threads[0].ProviderCommentID)
	assert.Equal("inline note", threads[0].Body)
	assert.Equal("src/main.go", threads[0].Range.Path)
	assert.Equal(9, threads[0].Range.Line)
}

func TestListCIChecksReturnsEmptyWhenNoPipelineExists(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/v4/projects/42/pipelines", r.URL.EscapedPath())
		writeJSON(w, `[]`)
	}))
	defer server.Close()

	client := newTestClient(t, server.URL)
	checks, err := client.ListCIChecks(t.Context(), platform.RepoRef{
		Platform: platform.KindGitLab,
		Host:     "gitlab.example.com",
		RepoPath: "kenn-forge/project",
		Key:      platform.RepositoryIDKey(42),
	}, "missing")

	require.NoError(t, err)
	assert.Empty(t, checks)
}

// Every case also has a newer passing tag pipeline (102) on the merge request's
// head commit, which a lookup by commit alone would return.
func TestListMergeRequestCIChecksUsesTheHeadPipeline(t *testing.T) {
	for _, tc := range []struct {
		name         string
		mrSHA        string
		headPipeline string
		// parents are the parents of commit "built"; reading it is an error when nil.
		parents []string
		want    []int64
	}{
		{
			name: "pipeline on the head commit", mrSHA: "head",
			headPipeline: `{"id": 101, "project_id": 42, "sha": "head", "ref": "refs/merge-requests/7/head", "status": "failed"}`,
			want:         []int64{101},
		},
		{
			name: "pipeline on the head commit in a fork", mrSHA: "head",
			headPipeline: `{"id": 101, "project_id": 99, "sha": "head", "ref": "feature", "status": "failed"}`,
			want:         []int64{101},
		},
		{
			name: "merged results pipeline for the head", mrSHA: "head",
			headPipeline: `{"id": 101, "project_id": 42, "sha": "built", "ref": "refs/merge-requests/7/merge", "status": "failed"}`,
			parents:      []string{"base", "head"},
			want:         []int64{101},
		},
		{
			name: "merged results pipeline for an older head", mrSHA: "head",
			headPipeline: `{"id": 101, "project_id": 42, "sha": "built", "ref": "refs/merge-requests/7/merge", "status": "success"}`,
			parents:      []string{"base", "old-head"},
		},
		{
			name: "merged results pipeline for an older head on a target that is now the head", mrSHA: "head",
			headPipeline: `{"id": 101, "project_id": 42, "sha": "built", "ref": "refs/merge-requests/7/merge", "status": "success"}`,
			parents:      []string{"head", "old-head"},
		},
		{
			name: "branch pipeline for a commit dropped from the head", mrSHA: "head",
			headPipeline: `{"id": 101, "project_id": 42, "sha": "built", "ref": "feature", "status": "success"}`,
			parents:      []string{"head"},
		},
		{
			name: "head moved past the requested commit", mrSHA: "new-head",
			headPipeline: `{"id": 101, "project_id": 42, "sha": "new-head", "ref": "refs/merge-requests/7/head", "status": "success"}`,
		},
		{
			name: "no head pipeline", mrSHA: "head",
			headPipeline: `null`,
			want:         []int64{102},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch path := r.URL.EscapedPath(); {
				case path == "/api/v4/projects/42/merge_requests/7":
					writeJSON(w, fmt.Sprintf(`{"iid": 7, "sha": %q, "head_pipeline": %s}`, tc.mrSHA, tc.headPipeline))
				case path == "/api/v4/projects/42/repository/commits/built" && tc.parents != nil:
					writeJSON(w, fmt.Sprintf(`{"id": "built", "parent_ids": ["%s"]}`, strings.Join(tc.parents, `", "`)))
				case path == "/api/v4/projects/42/pipelines" && r.URL.Query().Get("sha") == "head":
					writeJSON(w, `[{"id": 102, "sha": "head", "ref": "v1.0", "status": "success"}]`)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()

			checks, err := newTestClient(t, server.URL).ListMergeRequestCIChecks(t.Context(), platform.RepoRef{
				Platform: platform.KindGitLab, Host: "gitlab.example.com", Key: platform.RepositoryIDKey(42),
			}, 7, "head")
			require.NoError(t, err)
			var got []int64
			for _, check := range checks {
				got = append(got, check.PlatformID)
			}
			assert.Equal(t, tc.want, got)
		})
	}
}

func newTestClient(t *testing.T, serverURL string, opts ...ClientOption) *Client {
	t.Helper()
	allOpts := append([]ClientOption{
		WithTransport(http.DefaultTransport),
		WithBaseURLForTesting(serverURL + "/api/v4"),
		WithoutRetriesForTesting(),
		WithOptionalRequestContext(ghsync.WithoutEssentialSyncBudget),
	}, opts...)
	client, err := NewClient("gitlab.example.com", testTokenSource("token"), allOpts...)
	require.NoError(t, err)
	return client
}

func writeJSON(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprint(w, body)
}

func TestMapGitLabError(t *testing.T) {
	err := mapGitLabError("get_repository", errors.New("plain failure"))

	var platformErr *platform.Error
	require.ErrorAs(t, err, &platformErr)
	assert.Equal(t, platform.ErrCodeProviderContract, platformErr.Code)
	assert.Equal(t, "get_repository", platformErr.Capability)

	until := time.Now().Add(time.Minute)
	limited := &platform.Error{Code: platform.ErrCodeRateLimited, Provider: platform.KindGitLab, PlatformHost: "gitlab.example.com", ResetAt: &until, Err: fmt.Errorf("HTTP 429, wait 2m0s: %w", platform.ErrBackgroundPaused)}
	err = mapGitLabError("get_repository", fmt.Errorf("request: %w", limited))
	require.ErrorAs(t, err, &platformErr)
	assert.Equal(t, platform.ErrCodeRateLimited, platformErr.Code)
	assert.Equal(t, &until, platformErr.ResetAt)
	require.ErrorIs(t, err, platform.ErrRateLimited)
	require.ErrorIs(t, err, platform.ErrBackgroundPaused)
	assert.Contains(t, err.Error(), "gitlab/gitlab.example.com")
	assert.Contains(t, err.Error(), "get_repository")
	assert.Contains(t, err.Error(), "HTTP 429, wait 2m0s")
}

func TestMapGitLabIssueValidationError(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusUnprocessableEntity} {
		err := mapGitLabError("create_issue", gitlabStatusError("gitlab.example.com", status))
		var mapped *platform.Error
		require.ErrorAs(t, err, &mapped)
		assert.Equal(t, platform.ErrCodeInvalidArgument, mapped.Code)
	}
}

func TestMapGitLabServerErrorIsTransient(t *testing.T) {
	err := mapGitLabError("create_issue", gitlabStatusError("gitlab.example.com", http.StatusBadGateway))

	var platformErr *platform.Error
	require.ErrorAs(t, err, &platformErr)
	assert.Equal(t, platform.ErrCodeTransient, platformErr.Code)
}

func TestProjectPathRejectsEscapedSlashVariants(t *testing.T) {
	badPaths := []string{
		"group%2Fproject",
		"group%2fproject",
		"group%252Fsubgroup/project",
		"group%252fsubgroup/project",
		url.PathEscape("group/project"),
	}
	for _, path := range badPaths {
		t.Run(path, func(t *testing.T) {
			_, err := rawProjectPath(platform.RepoRef{RepoPath: path})
			require.Error(t, err)
			require.ErrorIs(t, err, platform.ErrInvalidRepoRef)
		})
	}
}

func TestClientGetMergeRequestRequestedChangesOverridesApproval(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		approvalsBody string
	}{
		{
			name:          "approved by two reviewers but another requested changes",
			approvalsBody: `{"approved":true,"approved_by":[{"user":{"username":"ada"}},{"user":{"username":"lin"}}]}`,
		},
		{
			name:          "approvals incomplete with requested changes",
			approvalsBody: `{"approved":false,"approved_by":[]}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.EscapedPath() {
				case "/api/v4/projects/42/merge_requests/7":
					writeJSON(w, `{"id":1001,"iid":7,"project_id":42,"source_project_id":42,"state":"opened","detailed_merge_status":"requested_changes"}`)
				case "/api/v4/projects/42/merge_requests/7/approvals":
					writeJSON(w, tc.approvalsBody)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()

			mr, err := newTestClient(t, server.URL).GetMergeRequest(t.Context(), projectRef(), 7)
			require.NoError(t, err)
			assert.Equal(t, "changes_requested", mr.ReviewDecision)
			assert.Equal(t, "blocked", mr.MergeableState)
		})
	}
}

func TestClientListMergeRequestAndIssueStateEvents(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case "/api/v4/projects/42/merge_requests/7/discussions":
			writeJSON(w, `[{"id":"d1","notes":[{"id":2,"body":"merged","system":true,"author":{"username":"merger"},"created_at":"2026-06-03T00:00:00Z"}]}]`)
		case "/api/v4/projects/42/merge_requests/7/commits":
			writeJSON(w, `[]`)
		case "/api/v4/projects/42/merge_requests/7/resource_state_events":
			if r.URL.Query().Get("page") == "2" {
				writeJSON(w, `[{"id":903,"state":"merged","user":{"username":"merger"},"created_at":"2026-06-03T00:00:00Z"}]`)
				return
			}
			w.Header().Set("X-Next-Page", "2")
			writeJSON(w, `[
				{"id":901,"state":"closed","user":{"username":"alice"},"created_at":"2026-06-01T10:00:00Z"},
				{"id":902,"state":"reopened","user":{"username":"bob"},"created_at":"2026-06-02T10:00:00Z"}
			]`)
		case "/api/v4/projects/42/issues/5/discussions",
			"/api/v4/projects/42/issues/5/related_merge_requests":
			writeJSON(w, `[]`)
		case "/api/v4/projects/42/issues/5/resource_state_events":
			writeJSON(w, `[
				{"id":801,"state":"closed","user":{"username":"alice"},"created_at":"2026-06-01T10:00:00Z"},
				{"id":802,"state":"reopened","user":{"username":"bob"},"created_at":"2026-06-02T10:00:00Z"}
			]`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := newTestClient(t, server.URL)
	mrEvents, err := client.ListMergeRequestEvents(t.Context(), projectRef(), 7)
	require.NoError(err)
	// Legacy merged note kept, state-event duplicate merged skipped, closed + reopened included.
	require.Len(mrEvents, 3)
	assert.Equal("merged", mrEvents[0].EventType)
	assert.Equal("closed", mrEvents[1].EventType)
	assert.Equal("alice", mrEvents[1].Author)
	assert.Equal("reopened", mrEvents[2].EventType)
	assert.Equal("bob", mrEvents[2].Author)

	issueEvents, err := client.ListIssueEvents(t.Context(), projectRef(), 5)
	require.NoError(err)
	require.Len(issueEvents, 2)
	assert.Equal("closed", issueEvents[0].EventType)
	assert.Equal("alice", issueEvents[0].Author)
	assert.Equal("reopened", issueEvents[1].EventType)
	assert.Equal("bob", issueEvents[1].Author)
}

func TestClientStateEventsPropagatesServerError(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case "/api/v4/projects/42/merge_requests/7/discussions",
			"/api/v4/projects/42/merge_requests/7/commits":
			writeJSON(w, `[]`)
		case "/api/v4/projects/42/merge_requests/7/resource_state_events":
			http.Error(w, "upstream down", http.StatusBadGateway)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	_, err := newTestClient(t, server.URL).ListMergeRequestEvents(t.Context(), projectRef(), 7)
	require.Error(t, err)
}

func TestClientStateEventsPropagatesLaterPageNotFound(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case "/api/v4/projects/42/merge_requests/7/discussions",
			"/api/v4/projects/42/merge_requests/7/commits":
			writeJSON(w, `[]`)
		case "/api/v4/projects/42/merge_requests/7/resource_state_events":
			if r.URL.Query().Get("page") == "2" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("X-Next-Page", "2")
			writeJSON(w, `[{"id":901,"state":"closed","user":{"username":"alice"},"created_at":"2026-06-01T10:00:00Z"}]`)
		case "/api/v4/projects/42":
			writeJSON(w, `{"id":42,"path":"project","path_with_namespace":"group/project","merge_requests_access_level":"enabled"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	_, err := newTestClient(t, server.URL).ListMergeRequestEvents(t.Context(), projectRef(), 7)
	require.Error(t, err)
}
