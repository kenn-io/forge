package worktreediff

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/gitsafe"
)

func TestWorktreeCommitsReadAttributionAndSubjects(t *testing.T) {
	t.Parallel()

	type identity struct{ name, email string }
	writer := identity{"Writer", "writer@example.com"}
	integrator := identity{"Integrator", "integrator@example.com"}

	for _, tc := range []struct {
		name string
		// config is a repository setting, as key and value, made before the commit.
		config            [2]string
		author, committer identity
		message           string
		wantSubject       string
	}{
		{name: "author and committer differ", author: writer, committer: integrator, message: "Backport fix\n\nBody\n", wantSubject: "Backport fix"},
		{
			name:    "separators inside names, emails, and subject",
			author:  identity{"Zoë O'Neil,\t\x1f|\\0 Jr", "zoë+a|b\x1f@example.com"},
			message: "a\tb\x1fc|d %x00 \x1b[31m\n", committer: integrator, wantSubject: "a\tb\x1fc|d %x00 \x1b[31m",
		},
		{name: "empty subject", author: writer, committer: integrator, message: "", wantSubject: ""},
		{name: "long subject is cut between characters", author: writer, committer: integrator, message: "x" + strings.Repeat("é", 300), wantSubject: "x" + strings.Repeat("é", 255)},
		{
			name: "Latin-1 log output", config: [2]string{"i18n.logOutputEncoding", "ISO-8859-1"},
			author: identity{"Zoë", "writer@example.com"}, committer: integrator,
			message: "Café fix\n", wantSubject: "Café fix",
		},
		{
			name: "Latin-1 commit", config: [2]string{"i18n.commitEncoding", "ISO-8859-1"},
			author: writer, committer: integrator, message: "Caf\xe9 fix\n", wantSubject: "Café fix",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			assert := assert.New(t)
			work := setupDiffTotalsRepo(t)
			if tc.config[0] != "" {
				gitfixture.Run(t, work, "config", tc.config[0], tc.config[1])
			}
			message := filepath.Join(t.TempDir(), "message")
			require.NoError(os.WriteFile(message, []byte(tc.message), 0o600))
			runner := gitsafe.Runner()
			_, stderr, err := runner.WithEnv(append(
				runner.Env,
				"GIT_AUTHOR_NAME="+tc.author.name, "GIT_AUTHOR_EMAIL="+tc.author.email,
				"GIT_COMMITTER_NAME="+tc.committer.name, "GIT_COMMITTER_EMAIL="+tc.committer.email,
			)).Run(t.Context(), work, nil,
				"commit", "--allow-empty", "--allow-empty-message", "--cleanup=verbatim", "-F", message)
			require.NoError(err, string(stderr))

			commits, ok, err := CommitsAgainstMergeTarget(t.Context(), work, "main")

			require.NoError(err)
			require.True(ok)
			require.Len(commits, 2)
			assert.Equal(tc.wantSubject, commits[0].Message)
			assert.Equal(tc.author.name, commits[0].AuthorName)
			assert.Equal(tc.author.email, commits[0].AuthorEmail)
			assert.Equal(tc.committer.name, commits[0].CommitterName)
			assert.Equal(tc.committer.email, commits[0].CommitterEmail)
			assert.Equal("feature commit", commits[1].Message)
		})
	}
}
