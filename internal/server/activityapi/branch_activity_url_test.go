package activityapi

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"go.kenn.io/forge/internal/db"
)

func TestBitbucketBranchActivityURL(t *testing.T) {
	for _, tc := range []struct{ name, host, commit, before, after, want string }{
		{"cloud commit", "", "abc123", "", "", "https://bitbucket.org/PROJECT/widgets/commits/abc123"},
		{"cloud force push", "bitbucket.org", "", "old", "new", "https://bitbucket.org/PROJECT/widgets/commits/new"},
		{"data center commit", "code.example.test:8443", "abc123", "", "", "https://code.example.test:8443/projects/PROJECT/repos/widgets/commits/abc123"},
		{"data center force push without old head", "code.example.test", "", "", "new", "https://code.example.test/projects/PROJECT/repos/widgets/commits/new"},
		{"missing resulting commit", "bitbucket.org", "", "old", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, branchActivityURL(db.ActivityItem{Platform: "bitbucket", PlatformHost: tc.host, RepoOwner: "PROJECT", RepoName: "widgets", CommitSHA: tc.commit, BeforeSHA: tc.before, AfterSHA: tc.after}))
		})
	}
}

func TestBranchActivityURLUsesRepositoryWebURL(t *testing.T) {
	for _, tc := range []struct{ name, provider, host, web, commit, before, after, want string }{
		{"gitea over http", "gitea", "gitea.example.test:3000", "http://gitea.example.test:3000/demo/widget", "abc123", "", "", "http://gitea.example.test:3000/demo/widget/commit/abc123"},
		{"gitea force push over http", "gitea", "gitea.example.test:3000", "http://gitea.example.test:3000/demo/widget", "", "old", "new", "http://gitea.example.test:3000/demo/widget/compare/old...new"},
		{"forgejo under a path prefix", "forgejo", "code.example.test", "https://code.example.test/git/demo/widget/", "abc123", "", "", "https://code.example.test/git/demo/widget/commit/abc123"},
		{"gitlab over http", "gitlab", "gitlab.example.test", "http://gitlab.example.test/demo/widget", "abc123", "", "", "http://gitlab.example.test/demo/widget/-/commit/abc123"},
		{"gitlab force push over http", "gitlab", "gitlab.example.test", "http://gitlab.example.test/demo/widget", "", "old", "new", "http://gitlab.example.test/demo/widget/-/compare/old...new"},
		{"data center browse page over http", "bitbucket", "code.example.test:7990", "http://code.example.test:7990/projects/demo/repos/widget/browse", "abc123", "", "", "http://code.example.test:7990/projects/demo/repos/widget/commits/abc123"},
		{"credentials and query left out", "gitea", "gitea.example.test", "https://user:secret@gitea.example.test/demo/widget?tab=code#top", "abc123", "", "", "https://gitea.example.test/demo/widget/commit/abc123"},
		{"tangled force push", "tangled", "tangled.org", "", "", "old", "new", "https://tangled.org/demo/widget/compare/old...new"},
		{"tangled update without old head", "tangled", "tangled.org", "", "", "", "new", "https://tangled.org/demo/widget/commit/new"},
		{"other casing", "gitea", "gitea.example.test", "http://gitea.example.test/Demo/Widget", "abc123", "", "", "http://gitea.example.test/Demo/Widget/commit/abc123"},
		{"web url from before a rename", "gitea", "gitea.example.test", "http://gitea.example.test/demo/gadget", "abc123", "", "", "https://gitea.example.test/demo/widget/commit/abc123"},
		{"old name ending in the new one", "gitea", "gitea.example.test", "http://gitea.example.test/old-demo/widget", "abc123", "", "", "https://gitea.example.test/demo/widget/commit/abc123"},
		{"data center web url from before a rename", "bitbucket", "code.example.test", "http://code.example.test/projects/demo/repos/gadget/browse", "abc123", "", "", "https://code.example.test/projects/demo/repos/widget/commits/abc123"},
		{"no web url", "gitea", "gitea.example.test:3000", "", "abc123", "", "", "https://gitea.example.test:3000/demo/widget/commit/abc123"},
		{"script scheme", "gitea", "gitea.example.test", "javascript://gitea.example.test/demo/widget", "abc123", "", "", "https://gitea.example.test/demo/widget/commit/abc123"},
		{"no scheme", "gitea", "gitea.example.test", "gitea.example.test/demo/widget", "abc123", "", "", "https://gitea.example.test/demo/widget/commit/abc123"},
		{"no repository path", "gitea", "gitea.example.test", "http://gitea.example.test/", "abc123", "", "", "https://gitea.example.test/demo/widget/commit/abc123"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, branchActivityURL(db.ActivityItem{Platform: tc.provider, PlatformHost: tc.host, RepoOwner: "demo", RepoName: "widget", RepoWebURL: tc.web, CommitSHA: tc.commit, BeforeSHA: tc.before, AfterSHA: tc.after}))
		})
	}
}
