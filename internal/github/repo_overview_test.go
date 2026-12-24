package github

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/gitclone"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"
	"go.kenn.io/forge/platform/bitbucketdc"
	"go.kenn.io/forge/platform/forgejo"
	"go.kenn.io/forge/platform/gitea"
	"go.kenn.io/forge/platform/gitlab"
)

func overviewVersions(overview db.RepoOverview) []string {
	tags := make([]string, 0, len(overview.Releases))
	for _, release := range overview.Releases {
		tags = append(tags, release.TagName)
	}
	return tags
}

func storedOverview(t *testing.T, database *db.DB) db.RepoOverview {
	t.Helper()
	summaries, err := database.ListRepoSummaries(t.Context())
	require.NoError(t, err)
	require.Len(t, summaries, 1)
	return summaries[0].Overview
}

func TestSyncRepoOverviewKeepsBackportFirstInHistory(t *testing.T) {
	t.Parallel()
	database := openTestDB(t)
	repoID, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "owner", "repo"))
	require.NoError(t, err)
	client := &mockClient{
		listReleases:  []*gh.RepositoryRelease{{TagName: "v1.9.1"}, {TagName: "v2.0.0"}},
		latestRelease: &gh.RepositoryRelease{TagName: "v2.0.0"},
	}
	work := gitfixture.NewRepository(t, true)
	gitfixture.Run(t, work.Dir, "tag", "v1.9.1")
	gitfixture.Run(t, work.Dir, "commit", "--allow-empty", "-m", "major release")
	gitfixture.Run(t, work.Dir, "tag", "v2.0.0")
	gitfixture.Run(t, work.Dir, "push", "--tags", "origin", "main")
	clones := gitclone.New(t.TempDir(), nil)
	t.Cleanup(clones.Wait)
	require.NoError(t, clones.EnsureClone(t.Context(), "github", "github.com", "owner", "repo", work.Remote))
	syncer := NewSyncer(map[string]Client{"github.com": client}, database, clones, nil, time.Minute, nil, nil)
	repo := RepoRef{PlatformHost: "github.com", Owner: "owner", Name: "repo"}
	check := func(tag string, count int) {
		t.Helper()
		syncer.syncRepoOverview(t.Context(), client, repo, repoID, true)
		overview := storedOverview(t, database)
		require.NotNil(t, overview.LatestRelease)
		assert.Equal(t, tag, overview.LatestRelease.TagName)
		assert.Equal(t, []string{"v1.9.1", "v2.0.0"}, overviewVersions(overview))
		require.NotNil(t, overview.CommitsSinceRelease)
		assert.Equal(t, count, *overview.CommitsSinceRelease)
	}
	check("v2.0.0", 0)

	client.latestRelease = nil
	client.latestReleaseErr = &gh.ErrorResponse{Response: &http.Response{StatusCode: http.StatusInternalServerError}}
	check("v2.0.0", 0)
	client.latestReleaseErr = &gh.ErrorResponse{Response: &http.Response{StatusCode: http.StatusNotFound}}
	check("v1.9.1", 1)
}

func TestSyncRepoOverviewLooksPastGitHubDrafts(t *testing.T) {
	t.Parallel()
	published := []string{"v3", "v2", "v1"}
	for _, tt := range []struct {
		name      string
		drafts    int
		published []string
		readErrAt int
		want      []string
		wantReads int
	}{
		{name: "no drafts", published: published, want: published, wantReads: 1},
		{name: "drafts leave enough on the first page", drafts: 7, published: published, want: published, wantReads: 1},
		{name: "drafts hide some releases", drafts: 9, published: published, want: published, wantReads: 2},
		{name: "drafts fill the first page", drafts: 10, published: published, want: published, wantReads: 2},
		{name: "one release in a complete list", drafts: 11, published: []string{"v1"}, want: []string{"v1"}, wantReads: 2},
		{name: "only drafts in a complete list", drafts: 11, want: []string{"nightly"}, wantReads: 2},
		{name: "some releases at the limit", drafts: 98, published: published, want: []string{"v3", "v2"}, wantReads: 2},
		{name: "no release within the limit", drafts: 100, published: published, want: []string{"v0"}, wantReads: 2},
		{name: "second read fails", drafts: 9, published: published, readErrAt: 2, want: []string{"v0"}, wantReads: 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			database := openTestDB(t)
			repoID, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "owner", "repo"))
			require.NoError(err)
			known := db.RepoRelease{TagName: "v0"}
			require.NoError(database.UpsertRepoOverview(t.Context(), repoID, db.RepoOverview{
				LatestRelease: &known, Releases: []db.RepoRelease{known},
			}))

			var releases []*gh.RepositoryRelease
			for range tt.drafts {
				releases = append(releases, &gh.RepositoryRelease{TagName: "draft", Draft: true})
			}
			for _, tag := range tt.published {
				releases = append(releases, &gh.RepositoryRelease{TagName: tag})
			}
			reads := 0
			client := &mockClient{
				listReleasesFn: func(_ context.Context, _, _ string, perPage int) ([]*gh.RepositoryRelease, bool, error) {
					reads++
					if reads == tt.readErrAt {
						return nil, false, errors.New("releases unavailable")
					}
					if perPage < len(releases) {
						return releases[:perPage], true, nil
					}
					return releases, false, nil
				},
				listTags: []*gh.RepositoryTag{{Name: new("nightly")}},
			}
			syncer := NewSyncer(map[string]Client{"github.com": client}, database, nil, nil, time.Minute, nil, nil)

			syncer.syncRepoOverview(t.Context(), client, RepoRef{PlatformHost: "github.com", Owner: "owner", Name: "repo"}, repoID, false)

			overview := storedOverview(t, database)
			assert.Equal(t, tt.want, overviewVersions(overview))
			require.NotNil(overview.LatestRelease)
			assert.Equal(t, tt.want[0], overview.LatestRelease.TagName)
			assert.Equal(t, tt.wantReads, reads)
		})
	}
}

func TestSyncRepoOverviewDropsUnsafeGitHubLink(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	database := openTestDB(t)
	repoID, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "owner", "repo"))
	require.NoError(err)
	client := &mockClient{listReleases: []*gh.RepositoryRelease{
		{TagName: "v2", HTMLURL: "javascript:alert(1)"},
		{TagName: "v1", HTMLURL: "https://github.com/owner/repo/releases/tag/v1"},
	}}
	syncer := NewSyncer(map[string]Client{"github.com": client}, database, nil, nil, time.Minute, nil, nil)

	syncer.syncRepoOverview(t.Context(), client, RepoRef{PlatformHost: "github.com", Owner: "owner", Name: "repo"}, repoID, false)

	overview := storedOverview(t, database)
	require.Len(overview.Releases, 2)
	assert.Empty(t, overview.Releases[0].URL)
	assert.Equal(t, "https://github.com/owner/repo/releases/tag/v1", overview.Releases[1].URL)
}

func TestDisplayPlatformReleasesStableFallback(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		tags []string
		want string
	}{
		{[]string{"v3.0.0-rc1", "v2.9.1"}, "v2.9.1"},
		{[]string{"v2.0.0-rc1", "v3.0.0-rc1"}, "v2.0.0-rc1"},
		{[]string{"2027.01.05", "2026.12.1"}, "2027.01.05"},
		{[]string{"v1", "spring", "v2"}, "v2"},
		{[]string{"v1.9.1-ee", "v2.0.0-ee", "v0.1.0"}, "v2.0.0-ee"},
	} {
		var releases []platform.Release
		for _, tag := range tt.tags {
			releases = append(releases, platform.Release{TagName: tag, Prerelease: strings.HasSuffix(tag, "-rc1")})
		}
		_, latest := displayPlatformReleases(releases, 3)
		assert.Equal(t, tt.want, latest.TagName, tt.tags)
	}
}

func TestSyncProviderRepoOverviewVersions(t *testing.T) {
	t.Parallel()
	giteaReleases := map[string]string{"/api/v1/repos/team/widgets/releases": `[
		{"id":3,"tag_name":"v3","draft":true},
		{"id":2,"tag_name":"v2","prerelease":true},
		{"id":1,"tag_name":"v1"}]`}
	known := []string{"v0"}
	for _, tt := range []struct {
		name       string
		kind       platform.Kind
		responses  map[string]string
		want       []string
		wantURL    string
		wantLatest string
	}{
		{
			name: "gitea backports fill recent history", kind: platform.KindGitea,
			want: []string{"v1.9.3", "v1.9.2", "v1.9.1"}, wantLatest: "1.10.0",
			responses: map[string]string{"/api/v1/repos/team/widgets/releases": `[
 {"id":4,"tag_name":"v1.9.3"},
 {"id":3,"tag_name":"v1.9.2"},
 {"id":2,"tag_name":"v1.9.1"},
 {"id":1,"tag_name":"1.10.0"}]`},
		},
		{name: "gitea draft", kind: platform.KindGitea, responses: giteaReleases, want: []string{"v2", "v1"}, wantLatest: "v1"},
		{name: "forgejo draft", kind: platform.KindForgejo, responses: giteaReleases, want: []string{"v2", "v1"}, wantLatest: "v1"},
		{
			name: "gitea tags fail", kind: platform.KindGitea, want: known,
			responses: map[string]string{"/api/v1/repos/team/widgets/releases": `[]`},
		},
		{
			name: "gitea has no versions", kind: platform.KindGitea, want: []string{},
			responses: map[string]string{
				"/api/v1/repos/team/widgets/releases": `[]`,
				"/api/v1/repos/team/widgets/tags":     `[]`,
			},
		},
		{
			name: "gitlab release", kind: platform.KindGitLab, want: []string{"v1"},
			wantURL: "https://git.example.com/team/widgets/-/releases/v1",
			responses: map[string]string{"/api/v4/projects/42/releases": `[
				{"tag_name":"v2","upcoming_release":true,"released_at":"2099-01-01T00:00:00Z"},
				{"tag_name":"v1","released_at":"2026-04-03T10:00:00Z","_links":{"self":"https://git.example.com/team/widgets/-/releases/v1"}}]`},
		},
		{
			name: "bitbucket data center tags", kind: platform.KindBitbucket, want: []string{"v10", "v9"},
			responses: map[string]string{"/rest/api/latest/projects/team/repos/widgets/tags": `{
				"values":[{"id":"refs/tags/v10","displayId":"v10","latestCommit":"bbb"},{"id":"refs/tags/v9","displayId":"v9","latestCommit":"aaa"}],
				"isLastPage":true}`},
		},
		{
			name: "gitea release with an unsafe link", kind: platform.KindGitea, want: []string{"v1"},
			responses: map[string]string{"/api/v1/repos/team/widgets/releases": `[{"id":1,"tag_name":"v1","html_url":"javascript:alert(1)"}]`},
		},
		{
			name: "gitlab release with an unsafe link", kind: platform.KindGitLab, want: []string{"v1"},
			responses: map[string]string{"/api/v4/projects/42/releases": `[{"tag_name":"v1","_links":{"self":"javascript:alert(1)"}}]`},
		},
		{
			name: "gitlab tag with an unsafe link", kind: platform.KindGitLab, want: []string{"v1"},
			responses: map[string]string{
				"/api/v4/projects/42/releases":        `[]`,
				"/api/v4/projects/42/repository/tags": `[{"name":"v1","commit":{"web_url":"javascript:alert(1)"}}]`,
			},
		},
		{name: "bitbucket data center tags fail", kind: platform.KindBitbucket, want: known},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			database := openTestDB(t)
			repo := RepoRef{
				Platform: tt.kind, PlatformHost: "git.example.com", Owner: "team", Name: "widgets",
				RepoPath: "team/widgets", Key: platform.RepositoryIDKey(42),
			}
			repoID, err := reposeed.Seed(t.Context(), database, verifiedDBRepoIdentity(platformRepoRef(repo)))
			require.NoError(err)
			release := db.RepoRelease{TagName: "v0"}
			require.NoError(database.UpsertRepoOverview(t.Context(), repoID, db.RepoOverview{
				LatestRelease: &release, Releases: []db.RepoRelease{release},
			}))
			transport := platform.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
				status, body := http.StatusInternalServerError, `{}`
				if stored, ok := tt.responses[r.URL.Path]; ok {
					status, body = http.StatusOK, stored
				}
				return &http.Response{
					StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}},
					Body: io.NopCloser(strings.NewReader(body)), Request: r,
				}, nil
			})
			var provider platform.Provider
			token := testTokenSource("token")
			switch tt.kind {
			case platform.KindGitea:
				provider, err = gitea.NewClient(repo.PlatformHost, token, gitea.WithTransport(transport))
			case platform.KindForgejo:
				provider, err = forgejo.NewClient(repo.PlatformHost, token, forgejo.WithTransport(transport))
			case platform.KindGitLab:
				provider, err = gitlab.NewClient(repo.PlatformHost, token, gitlab.WithTransport(transport))
			default:
				provider, err = bitbucketdc.NewClient(repo.PlatformHost, token, transport, nil)
			}
			require.NoError(err)
			registry, err := platform.NewRegistry(provider)
			require.NoError(err)
			syncer := NewSyncerWithRegistry(registry, database, nil, []RepoRef{repo}, time.Minute, nil, nil)
			t.Cleanup(syncer.Stop)

			syncer.syncProviderRepoOverview(t.Context(), repo, repoID, false)

			overview := storedOverview(t, database)
			assert.Equal(t, tt.want, overviewVersions(overview))
			if len(tt.want) == 0 {
				assert.Nil(t, overview.LatestRelease)
				return
			}
			require.NotNil(overview.LatestRelease)
			wantLatest := tt.wantLatest
			if wantLatest == "" {
				wantLatest = tt.want[0]
			}
			assert.Equal(t, wantLatest, overview.LatestRelease.TagName)
			assert.Equal(t, tt.wantURL, overview.LatestRelease.URL)
		})
	}
}
