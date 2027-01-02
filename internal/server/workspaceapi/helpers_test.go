package workspaceapi

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"go.kenn.io/forge/internal/db"
)

func TestMRHeadRepoKind(t *testing.T) {
	t.Parallel()
	unknown := ""
	fork := "https://example.com/attacker/repo.git"

	tests := []struct {
		name       string
		itemType   string
		mrHeadRepo *string
		want       string
	}{
		{
			name:       "pull request same repo",
			itemType:   db.WorkspaceItemTypePullRequest,
			mrHeadRepo: nil,
			want:       mrHeadRepoKindSameRepo,
		},
		{
			name:       "pull request fork",
			itemType:   db.WorkspaceItemTypePullRequest,
			mrHeadRepo: &fork,
			want:       mrHeadRepoKindFork,
		},
		{
			name:       "pull request unknown repo identity",
			itemType:   db.WorkspaceItemTypePullRequest,
			mrHeadRepo: &unknown,
			want:       mrHeadRepoKindUnknown,
		},
		{
			name:       "non pull request workspace is unset",
			itemType:   db.WorkspaceItemTypeIssue,
			mrHeadRepo: nil,
			want:       "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, mrHeadRepoKind(tt.itemType, tt.mrHeadRepo))
		})
	}
}

func TestToWorkspaceResponseSetsMRHeadRepoKind(t *testing.T) {
	t.Parallel()
	fork := "https://example.com/attacker/repo.git"

	tests := []struct {
		name              string
		itemType          string
		mrHeadRepo        *string
		sourceItemVisible bool
		want              string
	}{
		{
			name:              "same repo pull request",
			itemType:          db.WorkspaceItemTypePullRequest,
			mrHeadRepo:        nil,
			sourceItemVisible: true,
			want:              mrHeadRepoKindSameRepo,
		},
		{
			name:              "fork pull request",
			itemType:          db.WorkspaceItemTypePullRequest,
			mrHeadRepo:        &fork,
			sourceItemVisible: true,
			want:              mrHeadRepoKindFork,
		},
		{
			name:              "removed pull request",
			itemType:          db.WorkspaceItemTypePullRequest,
			mrHeadRepo:        &fork,
			sourceItemVisible: false,
			want:              "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			summary := &db.WorkspaceSummary{
				ID:                "ws-1",
				ItemType:          tt.itemType,
				MRHeadRepo:        tt.mrHeadRepo,
				SourceItemVisible: tt.sourceItemVisible,
			}
			got := toWorkspaceResponse(summary)
			assert.Equal(t, tt.want, got.MRHeadRepoKind)
		})
	}
}

func TestWorkspaceResponseBranchHidesPlaceholders(t *testing.T) {
	t.Parallel()
	for stored, want := range map[string]string{
		"kenn-forge/pr-7":                        "kenn-forge/pr-7",
		"":                                       "",
		"__kenn_forge_unknown__":                 "",
		"__kenn_forge_recovery_pending__..state": "",
	} {
		assert.Equal(t, want, toWorkspaceResponse(&db.WorkspaceSummary{WorkspaceBranch: stored}).WorkspaceBranch)
	}
}

func TestToWorkspaceResponseCarriesRepoWebURL(t *testing.T) {
	t.Parallel()
	got := toWorkspaceResponse(&db.WorkspaceSummary{
		ID:           "ws-gitea",
		Platform:     "gitea",
		PlatformHost: "gitea.example.test:3000",
		RepoOwner:    "acme",
		RepoName:     "widgets",
		RepoWebURL:   "http://gitea.example.test:3000/acme/widgets",
	})
	assert.Equal(t, "http://gitea.example.test:3000/acme/widgets", got.Repo.WebURL)

	gotUnsafe := toWorkspaceResponse(&db.WorkspaceSummary{
		ID:           "ws-unsafe",
		Platform:     "bitbucket",
		PlatformHost: "bitbucket.example.com",
		RepoOwner:    "ACME",
		RepoName:     "widgets",
		RepoWebURL:   "javascript:alert(1)",
	})
	assert.Equal(t, "https://bitbucket.example.com/projects/ACME/repos/widgets", gotUnsafe.Repo.WebURL)
}
