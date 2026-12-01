package github

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/testutil/reposeed"
)

func newRateLimitTestClient(t *testing.T, handler http.HandlerFunc) func() Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v3/repos/acme/widget" {
			_, _ = w.Write([]byte(`{"id":42,"name":"widget","full_name":"acme/widget","owner":{"login":"acme"},"default_branch":"main"}`))
			return
		}
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	return func() Client {
		t.Helper()
		client, err := NewClient(testTokenSource("token"), "github.com", nil, nil, WithBaseURLForTesting(server.URL))
		require.NoError(t, err)
		return client
	}
}

func TestListRateLimitRefusalKeepsValidator(t *testing.T) {
	for _, endpoint := range []string{"pulls", "issues"} {
		for _, kind := range []string{"primary", "secondary", "permission"} {
			t.Run(endpoint+"/"+kind, func(t *testing.T) {
				require := require.New(t)
				var phase atomic.Int32
				var cleanMatch atomic.Value
				var clean304 atomic.Bool
				newClient := newRateLimitTestClient(t, func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/api/v3/repos/acme/widget/" + endpoint:
						if phase.Load() == 1 {
							switch kind {
							case "primary":
								w.Header().Set("X-RateLimit-Remaining", "0")
								w.Header().Set("X-RateLimit-Reset", "1")
							case "secondary":
								w.Header().Set("Retry-After", "0")
							}
							w.WriteHeader(http.StatusForbidden)
							if kind == "secondary" {
								_, _ = w.Write([]byte(`{"message":"refused","documentation_url":"https://docs.github.com/secondary-rate-limits"}`))
							} else {
								_, _ = w.Write([]byte(`{"message":"refused"}`))
							}
							return
						}
						match := r.Header.Get("If-None-Match")
						if phase.Load() == 2 {
							cleanMatch.Store(match)
						}
						if match == `"list"` {
							if phase.Load() == 2 {
								clean304.Store(true)
							}
							w.WriteHeader(http.StatusNotModified)
							return
						}
						w.Header().Set("ETag", `"list"`)
						_, _ = w.Write([]byte(`[]`))
					default:
						_, _ = w.Write([]byte(`[]`))
					}
				})
				client := newClient()
				repo := RepoRef{Owner: "acme", Name: "widget", PlatformHost: "github.com"}
				syncer := NewSyncer(map[string]Client{"github.com": client}, openTestDB(t), nil, []RepoRef{repo}, time.Hour, nil, nil)
				require.NoError(syncer.syncRepo(t.Context(), repo))
				phase.Store(1)
				err := syncer.syncRepo(t.Context(), repo)
				require.Error(err)
				require.True(strings.Contains(err.Error(), strings.TrimSuffix(endpoint, "s")), "%v", err)
				problems := syncer.repoSyncProblems()
				require.Len(problems, 1)
				require.Contains(problems[0].Error, "refused")
				phase.Store(2)
				require.NoError(syncer.syncRepo(t.Context(), repo))
				want := `"list"`
				if kind == "permission" {
					want = ""
				}
				require.Equal(want, cleanMatch.Load(), fmt.Sprintf("%s clean request", endpoint))
				require.Equal(kind != "permission", clean304.Load())
			})
		}
	}
}

func TestListRateLimitAfterFirstPageEvictsValidator(t *testing.T) {
	require := require.New(t)
	var phase atomic.Int32
	var cleanPages atomic.Int32
	newClient := newRateLimitTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/repos/acme/widget/issues":
			page := r.URL.Query().Get("page")
			if phase.Load() == 0 {
				w.Header().Set("ETag", `"old"`)
				_, _ = w.Write([]byte(`[]`))
				return
			}
			if phase.Load() == 2 {
				if r.Header.Get("If-None-Match") != "" {
					w.WriteHeader(http.StatusNotModified)
					return
				}
				cleanPages.Add(1)
			}
			if page == "2" {
				if phase.Load() == 1 {
					w.Header().Set("X-RateLimit-Remaining", "0")
					w.Header().Set("X-RateLimit-Reset", "1")
					w.WriteHeader(http.StatusForbidden)
					_, _ = w.Write([]byte(`{"message":"rate limited"}`))
					return
				}
				_, _ = w.Write([]byte(`[]`))
				return
			}
			w.Header().Set("ETag", `"new"`)
			w.Header().Set("Link", fmt.Sprintf(`<http://%s%s?state=open&per_page=100&page=2>; rel="next"`, r.Host, r.URL.Path))
			_, _ = w.Write([]byte(`[]`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	})
	client := newClient()
	repo := RepoRef{Owner: "acme", Name: "widget", PlatformHost: "github.com"}
	syncer := NewSyncer(map[string]Client{"github.com": client}, openTestDB(t), nil, []RepoRef{repo}, time.Hour, nil, nil)
	require.NoError(syncer.syncRepo(t.Context(), repo))
	phase.Store(1)
	require.Error(syncer.syncRepo(t.Context(), repo))
	phase.Store(2)
	require.NoError(syncer.syncRepo(t.Context(), repo))
	require.Equal(int32(2), cleanPages.Load())
}

func TestPaginatedListRateLimitKeepsRestoredDetector(t *testing.T) {
	for _, endpoint := range []string{"pulls", "issues"} {
		for _, detectorChanged := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/detector-changed-%t", endpoint, detectorChanged), func(t *testing.T) {
				require := require.New(t)
				var refuse atomic.Bool
				var listPages, detector304, detectorReads, refusedList atomic.Int32
				newClient := newRateLimitTestClient(t, func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/api/v3/repos/acme/widget/" + endpoint:
						if refuse.Load() {
							if r.URL.Query().Get("state") == "all" {
								detectorReads.Add(1)
								if detectorChanged {
									w.Header().Set("ETag", `"changed"`)
									_, _ = w.Write([]byte(`[]`))
									return
								}
							} else {
								refusedList.Add(1)
							}
							w.Header().Set("X-RateLimit-Remaining", "0")
							w.Header().Set("X-RateLimit-Reset", "1")
							w.WriteHeader(http.StatusForbidden)
							_, _ = w.Write([]byte(`{"message":"rate limited"}`))
							return
						}
						if r.URL.Query().Get("state") == "all" {
							if r.Header.Get("If-None-Match") == `"detector"` {
								detector304.Add(1)
								w.WriteHeader(http.StatusNotModified)
								return
							}
							w.Header().Set("ETag", `"detector"`)
							_, _ = w.Write([]byte(`[]`))
							return
						}
						listPages.Add(1)
						if r.URL.Query().Get("page") != "2" {
							w.Header().Set("Link", fmt.Sprintf(`<http://%s%s?state=open&per_page=100&page=2>; rel="next"`, r.Host, r.URL.Path))
						}
						_, _ = w.Write([]byte(`[]`))
					default:
						_, _ = w.Write([]byte(`[]`))
					}
				})
				d := openTestDB(t)
				repo := RepoRef{Owner: "acme", Name: "widget", PlatformHost: "github.com"}
				newProcess := func() *Syncer {
					client := newClient()
					syncer := NewSyncer(map[string]Client{"github.com": client}, d, nil, []RepoRef{repo}, time.Hour, nil, nil)
					syncer.seedListETags(t.Context())
					return syncer
				}
				syncer := newProcess()
				require.NoError(syncer.syncRepo(t.Context(), repo))
				require.NoError(syncer.syncRepo(t.Context(), repo))
				saved, err := d.ListRepoListETags(t.Context(), "github")
				require.NoError(err)
				require.Len(saved, 1)
				require.True(saved[0].Detector)
				require.Equal(`"detector"`, saved[0].ETag)
				pages := listPages.Load()

				syncer = newProcess()
				refuse.Store(true)
				require.Error(syncer.syncRepo(t.Context(), repo))
				require.Equal(int32(1), detectorReads.Load())
				require.Equal(int32(1), refusedList.Load())
				afterRefusal, err := d.ListRepoListETags(t.Context(), "github")
				require.NoError(err)
				require.Equal(saved, afterRefusal)

				refuse.Store(false)
				require.NoError(syncer.syncRepo(t.Context(), repo))
				require.Equal(int32(1), detector304.Load())
				require.Equal(pages, listPages.Load())
			})
		}
	}
}

func TestNativeStackListLocallyRefusedAfterFirstPageEvictsValidator(t *testing.T) {
	require := require.New(t)
	var phase atomic.Int32
	var laterPages atomic.Int32
	var cleanMatch atomic.Value
	reset := time.Now().Add(2 * time.Second).Truncate(time.Second)
	newClient := newRateLimitTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/repos/acme/widget/pulls":
			if r.URL.Query().Get("page") == "2" {
				laterPages.Add(1)
			}
			if phase.Load() == 1 {
				w.Header().Set("ETag", `"changed"`)
				w.Header().Set("Link", fmt.Sprintf(`<http://%s%s?state=open&per_page=100&page=2>; rel="next"`, r.Host, r.URL.Path))
				w.Header().Set("X-RateLimit-Remaining", "0")
				w.Header().Set("X-RateLimit-Reset", fmt.Sprint(reset.Unix()))
			} else {
				match := r.Header.Get("If-None-Match")
				if phase.Load() == 2 {
					cleanMatch.Store(match)
				}
				if match != "" {
					w.WriteHeader(http.StatusNotModified)
					return
				}
				w.Header().Set("ETag", `"old"`)
			}
			_, _ = w.Write([]byte(`[]`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	})
	client := newClient()
	repo := RepoRef{Owner: "acme", Name: "widget", PlatformHost: "github.com"}
	syncer := NewSyncer(map[string]Client{"github.com": client}, openTestDB(t), nil, []RepoRef{repo}, time.Hour, nil, nil)
	syncer.SetPreferGitHubNativeStacks(true)
	require.NoError(syncer.syncRepo(t.Context(), repo))
	phase.Store(1)
	err := syncer.syncRepo(t.Context(), repo)
	require.ErrorContains(err, "not making remote request")
	require.Zero(laterPages.Load())
	timer := time.NewTimer(time.Until(reset.Add(time.Second)))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	phase.Store(2)
	require.NoError(syncer.syncRepo(t.Context(), repo))
	require.Equal("", cleanMatch.Load())
}

func TestDirectIndexRateLimitEvictsWithoutObservations(t *testing.T) {
	require := require.New(t)
	var phase atomic.Int32
	var cleanMatch atomic.Value
	newClient := newRateLimitTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v3/repos/acme/widget/pulls" {
			_, _ = w.Write([]byte(`[]`))
			return
		}
		if phase.Load() == 1 {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", "1")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"rate limited"}`))
			return
		}
		match := r.Header.Get("If-None-Match")
		if phase.Load() == 2 {
			cleanMatch.Store(match)
		}
		if match == `"list"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"list"`)
		_, _ = w.Write([]byte(`[]`))
	})
	client := newClient()
	repo := RepoRef{Owner: "acme", Name: "widget", PlatformHost: "github.com"}
	database := openTestDB(t)
	syncer := NewSyncer(map[string]Client{"github.com": client}, database, nil, []RepoRef{repo}, time.Hour, nil, nil)
	require.NoError(syncer.syncRepo(t.Context(), repo))
	repoID, err := reposeed.Seed(t.Context(), database, verifiedDBRepoIdentity(platformRepoRef(repo)))
	require.NoError(err)
	phase.Store(1)
	require.Error(syncer.indexSyncRepo(t.Context(), repo, repoID, false))
	phase.Store(2)
	require.NoError(syncer.syncRepo(t.Context(), repo))
	require.Equal("", cleanMatch.Load())
}
