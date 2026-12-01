package gitclone

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGitRepositoryOptions(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    []string
		want    []string
		invalid bool
	}{
		{"ignored globals", []string{"--no-pager", "-p", "--paginate", "-P", "--no-replace-objects", "--no-lazy-fetch", "--no-advice", "--exec-path=/tools", "--no-optional-locks", "--literal-pathspecs", "--glob-pathspecs", "--noglob-pathspecs", "--icase-pathspecs", "status"}, nil, false},
		{"locations", []string{"-C", "/repo", "--git-dir=/git", "--work-tree", "/work", "-c", "core.worktree=/work", "-c", "user.name=Fixture", "fetch"}, []string{"-C", "/repo", "--git-dir=/git", "--work-tree", "/work", "-c", "core.worktree=/work"}, false},
		{"harmless core settings", []string{"-c", "core.quotepath=false", "-c", "core.filemode=false", "-c", "core.autocrlf=input", "status"}, nil, false},
		{"unknown core setting", []string{"-c", "core.unknown=value", "status"}, nil, true},
		{"custom config", []string{"-c", "custom.unknown=value", "status"}, nil, false},
		{"config include", []string{"-c", "include.path=/config", "status"}, nil, true},
		{"unknown global", []string{"--unknown-option=private-value", "status"}, nil, true},
		{"incomplete location", []string{"-C"}, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := gitRepositoryOptions(tc.args)
			if tc.invalid {
				require.Error(t, err)
				assert.NotContains(t, err.Error(), "private-value")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}
