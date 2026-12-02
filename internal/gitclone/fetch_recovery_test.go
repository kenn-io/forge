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
		{"locations", []string{"-C", "/repo", "--git-dir=/git", "--work-tree", "/work", "-c", "user.name=Fixture", "-ccustom.option=value", "fetch"}, []string{"-C", "/repo", "--git-dir=/git", "--work-tree", "/work"}, false},
		{"unknown global", []string{"--unknown-option=private-value", "status"}, nil, true},
		{"incomplete location", []string{"-C"}, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, _, err := gitRepositoryOptions(tc.args)
			if tc.invalid {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}
