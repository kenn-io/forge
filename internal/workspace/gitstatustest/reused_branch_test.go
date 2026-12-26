package gitstatustest

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/workspace"
)

// A branch's name does not show that it is the one Forge made: the user can
// rename or delete that branch and use the name again.
func TestDeleteRemovesOnlyTheBranchTheWorkspaceHasOut(t *testing.T) {
	for name, tt := range map[string]struct {
		steps      [][]string
		folderGone bool
		kept       []string
	}{
		"still on its branch":                      {kept: []string{}},
		"still on its branch with the folder gone": {folderGone: true, kept: []string{}},
		"renamed, then the name reused": {
			steps: [][]string{{"branch", "-m", "topic-v2"}, {"branch", "topic", "main"}},
			kept:  []string{"topic", "topic-v2"},
		},
		"renamed, then the name reused, with the folder gone": {
			steps: [][]string{{"branch", "-m", "topic-v2"}, {"branch", "topic", "main"}}, folderGone: true,
			kept: []string{"topic", "topic-v2"},
		},
		"deleted, then the name reused": {
			steps: [][]string{{"checkout", "--detach"}, {"branch", "-D", "topic"}, {"branch", "topic", "main"}},
			kept:  []string{"topic"},
		},
	} {
		for mode, opts := range map[string]workspace.DeleteOptions{
			"confirmed": {}, "after a merge": {KeepCommits: true}, "forced": {Force: true},
		} {
			if tt.folderGone && !opts.Force {
				continue
			}
			t.Run(name+" "+mode, func(t *testing.T) {
				require := require.New(t)
				f := newLocalCommitsFixture(t)
				ws := f.workspace(t, "topic")
				for _, step := range tt.steps {
					gitfixture.Run(t, ws.WorktreePath, step...)
				}
				if tt.folderGone {
					require.NoError(os.RemoveAll(ws.WorktreePath))
				}

				blockers, err := f.manager.DeleteWithOptions(t.Context(), ws.ID, opts, nil)

				require.NoError(err)
				require.Empty(blockers)
				require.NoDirExists(ws.WorktreePath)
				branches := gitfixture.Run(t, f.repo, "branch", "--list", "--format=%(refname:short)", "topic*")
				require.Equal(tt.kept, strings.Fields(string(branches)))
			})
		}
	}
}

func TestLocalOnlyCommitsIgnoresReusedBranchName(t *testing.T) {
	f := newLocalCommitsFixture(t)
	ws := f.workspace(t, "topic")
	gitfixture.Run(t, ws.WorktreePath, "branch", "-m", "topic-v2")
	gitfixture.Run(t, f.repo, "checkout", "-b", "topic", "main")
	commitFiles(t, f.repo, "unrelated")
	gitfixture.Run(t, f.repo, "checkout", "main")

	assert.Equal(t, 0, f.count(t, false, ws.ID), "the delete keeps both branches")
}
