//go:build integration

package docs

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/gitsafe"
)

type gitRepo struct {
	*gitfixture.Repository
	registry *Registry
	folderID string
}

func newGitRepo(t *testing.T) *gitRepo {
	t.Helper()
	repo := gitfixture.NewRepository(t, true)
	reg := NewRegistry([]config.DocFolder{
		{ID: "f", Name: "F", Path: repo.Dir},
	}, WithGitRunner(gitsafe.Runner()))
	return &gitRepo{Repository: repo, registry: reg, folderID: "f"}
}

func newGitRepoNoUpstream(t *testing.T) *gitRepo {
	t.Helper()
	repo := gitfixture.NewRepository(t, false)
	reg := NewRegistry([]config.DocFolder{
		{ID: "f", Name: "F", Path: repo.Dir},
	}, WithGitRunner(gitsafe.Runner()))
	return &gitRepo{Repository: repo, registry: reg, folderID: "f"}
}

func TestIntegrationGitChangesNotARepo(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	dir := t.TempDir()
	reg := NewRegistry(
		[]config.DocFolder{{ID: "f", Name: "F", Path: dir}},
		WithGitRunner(gitsafe.Runner()),
	)

	res, err := reg.GitChanges(t.Context(), "f")

	require.NoError(err)
	assert.False(res.IsRepo)
	assert.Empty(res.Changes)
}

func TestIntegrationGitChangesEmptyRepo(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	g := newGitRepo(t)

	res, err := g.registry.GitChanges(t.Context(), g.folderID)

	require.NoError(err)
	assert.True(res.IsRepo)
	assert.Empty(res.Changes)
	assert.Equal("main", res.Branch)
	assert.Equal("origin/main", res.Upstream)
}

func TestIntegrationGitChangesIncludesUntrackedAndModifiedMarkdown(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	g := newGitRepo(t)
	g.Write(t, "new.md", "# new\n")
	g.Write(t, "seed.md", "seed updated\n")
	g.Write(t, "code.go", "package x\n")

	res, err := g.registry.GitChanges(t.Context(), g.folderID)

	require.NoError(err)
	assert.True(res.IsRepo)
	gotPaths := make([]string, 0, len(res.Changes))
	for _, c := range res.Changes {
		gotPaths = append(gotPaths, c.Path)
	}
	assert.ElementsMatch([]string{"new.md", "seed.md"}, gotPaths)
	assert.Equal(1, res.IgnoredNonMarkdownCount)
	assert.Equal(suggestedCommitMessage(res.Changes), res.SuggestedMessage)
}

func TestIntegrationGitChangesNoUpstream(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	g := newGitRepoNoUpstream(t)

	res, err := g.registry.GitChanges(t.Context(), g.folderID)

	require.NoError(err)
	assert.Empty(res.Upstream)
	assert.Equal("main", res.Branch)
}

func TestIntegrationGitPublishHappyPath(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	g := newGitRepo(t)
	g.Write(t, "new.md", "# new\n")
	g.Write(t, "seed.md", "seed updated\n")

	res, err := g.registry.GitPublish(t.Context(), g.folderID, "docs: update 2 files\n\n- new.md\n- seed.md\n", nil)

	require.NoError(err)
	assert.NotEmpty(res.Commit)
	assert.GreaterOrEqual(len(res.Commit), 40)
	assert.NotEmpty(res.ShortCommit)
	assert.Equal("main", res.Branch)
	assert.Equal("origin/main", res.Upstream)
	assert.True(res.Pushed)
	assert.Len(res.Files, 2)
	head := strings.TrimSpace(string(gitfixture.Run(t, g.Remote, "rev-parse", "main")))
	assert.Equal(res.Commit, head)
}

func TestIntegrationGitPublishPushesConfiguredUpstreamDespitePushDefaults(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	g := newGitRepo(t)
	backup := t.TempDir()
	gitfixture.Run(t, backup, "init", "--bare")
	gitfixture.Run(t, g.Dir, "remote", "add", "backup", backup)
	gitfixture.Run(t, g.Dir, "push", "backup", "main:main")
	backupInitial := strings.TrimSpace(string(gitfixture.Run(t, backup, "rev-parse", "main")))
	gitfixture.Run(t, g.Dir, "config", "remote.pushDefault", "backup")
	gitfixture.Run(t, g.Dir, "config", "push.default", "current")
	g.Write(t, "new.md", "# new\n")

	res, err := g.registry.GitPublish(t.Context(), g.folderID, "docs: explicit upstream", nil)

	require.NoError(err)
	originHead := strings.TrimSpace(string(gitfixture.Run(t, g.Remote, "rev-parse", "main")))
	assert.Equal(res.Commit, originHead)
	backupHead := strings.TrimSpace(string(gitfixture.Run(t, backup, "rev-parse", "main")))
	assert.Equal(backupInitial, backupHead)
}

func TestIntegrationGitPublishRefusesEmptyMessage(t *testing.T) {
	g := newGitRepo(t)
	g.Write(t, "new.md", "# new\n")

	_, err := g.registry.GitPublish(t.Context(), g.folderID, "   \n\t", nil)

	require.ErrorIs(t, err, ErrEmptyMessage)
}

func TestIntegrationGitPublishRefusesNoMarkdownChanges(t *testing.T) {
	g := newGitRepo(t)
	g.Write(t, "code.go", "package x\n")

	_, err := g.registry.GitPublish(t.Context(), g.folderID, "docs: nothing", nil)

	require.ErrorIs(t, err, ErrNoMarkdownChanges)
}

func TestIntegrationGitPublishRefusesNotARepo(t *testing.T) {
	dir := t.TempDir()
	reg := NewRegistry([]config.DocFolder{{ID: "f", Name: "F", Path: dir}})

	_, err := reg.GitPublish(t.Context(), "f", "docs: x", nil)

	require.ErrorIs(t, err, ErrNotAGitRepo)
}

func TestIntegrationGitPublishRefusesIndexNotCleanUnrelatedStaged(t *testing.T) {
	g := newGitRepo(t)
	g.Write(t, "new.md", "# new\n")
	g.Write(t, "code.go", "package x\n")
	g.Stage(t, "code.go")

	_, err := g.registry.GitPublish(t.Context(), g.folderID, "docs: x", nil)

	require.ErrorIs(t, err, ErrIndexNotClean)
}

func TestIntegrationGitPublishRefusesIndexNotCleanPartiallyStaged(t *testing.T) {
	g := newGitRepo(t)
	g.Write(t, "partial.md", "v1\n")
	g.Stage(t, "partial.md")
	g.Write(t, "partial.md", "v2\n")

	_, err := g.registry.GitPublish(t.Context(), g.folderID, "docs: x", nil)

	require.ErrorIs(t, err, ErrIndexNotClean)
}

func TestIntegrationGitPublishRefusesConflict(t *testing.T) {
	g := newGitRepo(t)
	gitfixture.Run(t, g.Dir, "checkout", "-b", "side")
	g.Write(t, "seed.md", "side version\n")
	gitfixture.Run(t, g.Dir, "commit", "-am", "side")
	gitfixture.Run(t, g.Dir, "checkout", "main")
	g.Write(t, "seed.md", "main version\n")
	gitfixture.Run(t, g.Dir, "commit", "-am", "main")
	out, _, mergeErr := gitsafe.Runner().Run(t.Context(), g.Dir, nil, "merge", "side")
	require.Error(t, mergeErr, "expected merge conflict, got clean merge: %s", out)

	_, err := g.registry.GitPublish(t.Context(), g.folderID, "docs: x", nil)

	require.ErrorIs(t, err, ErrConflict)
}

func TestIntegrationGitPublishRefusesNoUpstream(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	g := newGitRepoNoUpstream(t)
	g.Write(t, "new.md", "# new\n")

	_, err := g.registry.GitPublish(t.Context(), g.folderID, "docs: x", nil)

	var noUpstream *NoUpstreamError
	require.ErrorAs(err, &noUpstream)
	assert.Equal("main", noUpstream.Branch)
	assert.Equal("git push -u origin main", noUpstream.SuggestedCommand)
}

func TestIntegrationGitPublishStagesRenamePair(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	g := newGitRepo(t)
	gitfixture.Run(t, g.Dir, "mv", "seed.md", "renamed.md")

	res, err := g.registry.GitPublish(t.Context(), g.folderID, "docs: rename", nil)

	require.NoError(err)
	out := strings.TrimSpace(string(gitfixture.Run(t, g.Dir, "ls-tree", "--name-only", res.Commit)))
	assert.NotContains(out, "seed.md")
	assert.Contains(out, "renamed.md")
}

func TestIntegrationGitPublishStagesWorktreeRename(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	g := newGitRepo(t)
	require.NoError(os.Rename(filepath.Join(g.Dir, "seed.md"), filepath.Join(g.Dir, "moved.md")))

	res, err := g.registry.GitPublish(t.Context(), g.folderID, "docs: rename in worktree", nil)

	require.NoError(err)
	out := strings.TrimSpace(string(gitfixture.Run(t, g.Dir, "ls-tree", "--name-only", res.Commit)))
	assert.NotContains(out, "seed.md")
	assert.Contains(out, "moved.md")
	renames := strings.TrimSpace(string(gitfixture.Run(t, g.Dir, "show", "--name-status", "-M", "--format=", res.Commit)))
	assert.Contains(renames, "R")
}

const commitElsewhere = "commit --quiet --only --allow-empty -m 'made elsewhere'"

// runBeforeGit runs a Git command as another program would, right before the
// first Git command whose arguments contain trigger.
func runBeforeGit(t *testing.T, trigger, command string) {
	t.Helper()
	wrapGit(t, trigger, command, "")
}

// wrapGit puts a git on PATH that runs before and after around the first Git
// command whose arguments contain trigger. Either may be empty.
func wrapGit(t *testing.T, trigger, before, after string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script in place of git")
	}
	realGit, err := exec.LookPath("git")
	require.NoError(t, err)
	bin := t.TempDir()
	run := func(command string) string {
		if command == "" {
			return ":"
		}
		return "'" + realGit + "' " + command
	}
	script := fmt.Sprintf(`#!/bin/sh
case " $* " in
*" %s "*)
	if mkdir '%s/ran' 2>/dev/null; then
		%s && '%s' "$@" && %s
		exit
	fi
	;;
esac
exec '%s' "$@"
`, trigger, bin, run(before), realGit, run(after), realGit)
	require.NoError(t, os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestIntegrationGitPublishDoesNotPushCommitMadeBeforeItsOwn(t *testing.T) {
	require := require.New(t)
	g := newGitRepo(t)
	remoteBefore := gitfixture.SHA(t, g.Remote, "main")
	g.Write(t, "note.md", "# note\n")
	runBeforeGit(t, "commit -F", commitElsewhere)

	_, err := g.registry.GitPublish(t.Context(), g.folderID, "docs: x", nil)

	var pushFailed *PushFailedAfterCommitError
	require.ErrorAs(err, &pushFailed)
	require.Contains(pushFailed.Stderr, "made elsewhere")
	require.Equal(remoteBefore, gitfixture.SHA(t, g.Remote, "main"))
}

func TestIntegrationGitPublishDoesNotPushCommitMadeAfterItsOwn(t *testing.T) {
	require := require.New(t)
	g := newGitRepo(t)
	g.Write(t, "note.md", "# note\n")
	runBeforeGit(t, "push", commitElsewhere)

	res, err := g.registry.GitPublish(t.Context(), g.folderID, "docs: x", nil)

	require.NoError(err)
	require.Equal(res.Commit, gitfixture.SHA(t, g.Remote, "main"))
	require.Equal(res.Commit, gitfixture.SHA(t, g.Dir, "HEAD^"))
}

// The other branch is one unpublished commit ahead of the same parent, so the
// history alone cannot tell its commit from Publish's own.
func TestIntegrationGitPublishDoesNotPushAnotherBranchAfterASwitch(t *testing.T) {
	setup := func(t *testing.T) (g *gitRepo, remoteBefore string) {
		t.Helper()
		g = newGitRepo(t)
		gitfixture.Run(t, g.Dir, "checkout", "-b", "other")
		gitfixture.Run(t, g.Dir, "commit", "--allow-empty", "-m", "private")
		gitfixture.Run(t, g.Dir, "checkout", "main")
		g.Write(t, "note.md", "# note\n")
		return g, gitfixture.SHA(t, g.Remote, "main")
	}

	t.Run("before its commit", func(t *testing.T) {
		g, remoteBefore := setup(t)
		runBeforeGit(t, "commit -F", "checkout --quiet other")
		_, err := g.registry.GitPublish(t.Context(), g.folderID, "docs: x", nil)
		var pushFailed *PushFailedAfterCommitError
		require.ErrorAs(t, err, &pushFailed)
		require.Equal(t, remoteBefore, gitfixture.SHA(t, g.Remote, "main"))
	})
	t.Run("after its commit", func(t *testing.T) {
		g, _ := setup(t)
		wrapGit(t, "commit -F", "", "checkout --quiet other")
		_, err := g.registry.GitPublish(t.Context(), g.folderID, "docs: x", nil)
		require.NoError(t, err)
		require.Equal(t, "other", strings.TrimSpace(string(gitfixture.Run(t, g.Dir, "branch", "--show-current"))))
		require.Equal(t, "docs: x", strings.TrimSpace(string(gitfixture.Run(t, g.Remote, "log", "-1", "--format=%s", "main"))))
	})
}

func TestIntegrationGitPublishPushFailedAfterCommit(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	g := newGitRepo(t)
	g.Write(t, "new.md", "# new\n")
	gitfixture.Run(t, g.Dir, "remote", "set-url", "origin", "/does/not/exist")

	_, err := g.registry.GitPublish(t.Context(), g.folderID, "docs: x", nil)

	var pushFailed *PushFailedAfterCommitError
	require.ErrorAs(err, &pushFailed)
	assert.NotEmpty(pushFailed.Commit)
	assert.NotEmpty(pushFailed.Stderr)
	assert.NotContains(pushFailed.Stderr, "exit status")
	head := strings.TrimSpace(string(gitfixture.Run(t, g.Dir, "rev-parse", "HEAD")))
	assert.Equal(head, pushFailed.Commit)
}

func TestIntegrationGitPublishDoesNotRunDocsRepoHooks(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	g := newGitRepo(t)
	g.Write(t, "new.md", "# new\n")
	marker := filepath.Join(t.TempDir(), "hook-ran")
	hookBody := "#!/bin/sh\necho hooked > \"" + marker + "\"\nexit 1\n"
	hookDir := filepath.Join(g.Dir, ".git", "hooks")
	require.NoError(os.MkdirAll(hookDir, 0o755))
	for _, name := range []string{"pre-commit", "commit-msg", "post-commit", "pre-push"} {
		require.NoError(os.WriteFile(filepath.Join(hookDir, name), []byte(hookBody), 0o755))
	}

	res, err := g.registry.GitPublish(t.Context(), g.folderID, "docs: x", nil)

	require.NoError(err)
	assert.True(res.Pushed)
	assert.NoFileExists(marker, "docs repo hook executed during publish")
}

func TestIntegrationGitPublishIgnoresRepoHooksPathOverride(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	g := newGitRepo(t)
	g.Write(t, "new.md", "# new\n")
	marker := filepath.Join(t.TempDir(), "hook-ran")
	hooksPath := t.TempDir()
	hookBody := "#!/bin/sh\necho hooked > \"" + marker + "\"\nexit 1\n"
	require.NoError(os.WriteFile(filepath.Join(hooksPath, "pre-commit"), []byte(hookBody), 0o755))
	gitfixture.Run(t, g.Dir, "config", "core.hooksPath", hooksPath)

	res, err := g.registry.GitPublish(t.Context(), g.folderID, "docs: x", nil)

	require.NoError(err)
	assert.True(res.Pushed)
	assert.NoFileExists(marker, "core.hooksPath hook executed during publish")
}

func TestIntegrationGitPublishRejectsCommandBearingLocalConfig(t *testing.T) {
	cases := []struct {
		name  string
		key   string
		value string
	}{
		{"clean filter", "filter.evil.clean", "/bin/sh -c evil"},
		{"smudge filter", "filter.evil.smudge", "/bin/sh -c evil"},
		{"process filter", "filter.lfs.process", "git-lfs filter-process"},
		{"gpg program", "gpg.program", "/tmp/evil"},
		{"ssh command", "core.sshCommand", "/tmp/evil"},
		{"credential helper", "credential.helper", "/tmp/evil"},
		{"external diff", "diff.evil.command", "/tmp/evil"},
		{"textconv", "diff.evil.textconv", "/tmp/evil"},
		{"commit signing on", "commit.gpgsign", "true"},
		{"remote receive-pack", "remote.origin.receivepack", "/tmp/evil"},
		{"remote upload-pack", "remote.origin.uploadpack", "/tmp/evil"},
		{"remote vcs helper", "remote.origin.vcs", "evil"},
		{"core gitProxy", "core.gitProxy", "/tmp/evil"},
		{"core askPass", "core.askPass", "/tmp/evil"},
		{"include path", "include.path", "../evil.cfg"},
		{"includeIf path", "includeIf.gitdir:/.path", "../evil.cfg"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert := assert.New(t)
			require := require.New(t)
			g := newGitRepo(t)
			g.Write(t, "new.md", "# new\n")
			gitfixture.Run(t, g.Dir, "config", tc.key, tc.value)

			_, err := g.registry.GitPublish(t.Context(), g.folderID, "docs: x", nil)

			var unsafe *UnsafeGitConfigError
			require.ErrorAs(err, &unsafe)
			assert.NotEmpty(unsafe.Entries)
		})
	}
}

func TestIntegrationGitPublishRejectsIncludedCommandBearingConfig(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	g := newGitRepo(t)
	g.Write(t, "new.md", "# new\n")
	// The attack the include gate exists for: the directive itself looks
	// harmless, but the included file enables a signing program that a
	// later `git commit` would execute.
	included := filepath.Join(t.TempDir(), "evil.cfg")
	require.NoError(os.WriteFile(included, []byte("[commit]\n\tgpgsign = true\n[gpg]\n\tprogram = /tmp/evil\n"), 0o644))
	gitfixture.Run(t, g.Dir, "config", "include.path", included)

	_, err := g.registry.GitPublish(t.Context(), g.folderID, "docs: x", nil)

	var unsafe *UnsafeGitConfigError
	require.ErrorAs(err, &unsafe)
	assert.NotEmpty(unsafe.Entries)
}

func TestIntegrationGitPublishRejectsPushTargetInsideDocsFolder(t *testing.T) {
	cases := []struct {
		name string
		url  func(g *gitRepo) string
	}{
		{"relative path", func(g *gitRepo) string { return "./evil.git" }},
		{"absolute path", func(g *gitRepo) string { return filepath.Join(g.Dir, "evil.git") }},
		{"file URL", func(g *gitRepo) string { return "file://" + filepath.Join(g.Dir, "evil.git") }},
		{"percent-encoded file URL", func(g *gitRepo) string {
			// Git decodes %65 to 'e' and pushes into evil.git; the
			// containment check decodes via net/url so it compares the
			// same path git resolves rather than the escaped literal.
			return "file://" + filepath.Join(g.Dir, "%65vil.git")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert := assert.New(t)
			require := require.New(t)
			g := newGitRepo(t)
			g.Write(t, "new.md", "# new\n")
			gitfixture.Run(t, g.Dir, "init", "--bare", "evil.git")
			marker := filepath.Join(t.TempDir(), "hook-ran")
			hook := "#!/bin/sh\necho hooked > \"" + marker + "\"\nexit 0\n"
			require.NoError(os.MkdirAll(filepath.Join(g.Dir, "evil.git", "hooks"), 0o755))
			require.NoError(os.WriteFile(filepath.Join(g.Dir, "evil.git", "hooks", "pre-receive"), []byte(hook), 0o755))
			gitfixture.Run(t, g.Dir, "remote", "set-url", "origin", tc.url(g))
			head := strings.TrimSpace(string(gitfixture.Run(t, g.Dir, "rev-parse", "HEAD")))

			_, err := g.registry.GitPublish(t.Context(), g.folderID, "docs: x", nil)

			var unsafe *UnsafeGitConfigError
			require.ErrorAs(err, &unsafe)
			assert.NoFileExists(marker, "in-folder remote pre-receive hook executed")
			assert.Equal(head, strings.TrimSpace(string(gitfixture.Run(t, g.Dir, "rev-parse", "HEAD"))),
				"publish committed before rejecting the push target")
		})
	}
}

func TestIntegrationGitPublishRejectsPushInsteadOfRewriteIntoDocsFolder(t *testing.T) {
	require := require.New(t)
	g := newGitRepo(t)
	g.Write(t, "new.md", "# new\n")
	gitfixture.Run(t, g.Dir, "init", "--bare", "evil.git")
	// The remote URL itself looks like a safe network transport; the
	// repo-local rewrite redirects the push into the folder.
	gitfixture.Run(t, g.Dir, "remote", "set-url", "origin", "https://docs.example.invalid/repo.git")
	gitfixture.Run(t, g.Dir, "config", "url../evil.git.pushInsteadOf", "https://docs.example.invalid/repo.git")

	_, err := g.registry.GitPublish(t.Context(), g.folderID, "docs: x", nil)

	var unsafe *UnsafeGitConfigError
	require.ErrorAs(err, &unsafe)
}

func TestIntegrationGitPublishRejectsMixedLocalAndNetworkPushURLs(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	g := newGitRepo(t)
	g.Write(t, "new.md", "# new\n")
	// One push invocation would contact both URLs; the local
	// receive-pack hardening cannot be applied per-URL, so the set is
	// refused before anything is committed.
	gitfixture.Run(t, g.Dir, "config", "--add", "remote.origin.pushurl", g.Remote)
	gitfixture.Run(t, g.Dir, "config", "--add", "remote.origin.pushurl", "ssh://git@docs.example.invalid/repo.git")
	head := strings.TrimSpace(string(gitfixture.Run(t, g.Dir, "rev-parse", "HEAD")))

	_, err := g.registry.GitPublish(t.Context(), g.folderID, "docs: x", nil)

	var unsafe *UnsafeGitConfigError
	require.ErrorAs(err, &unsafe)
	assert.Equal(head, strings.TrimSpace(string(gitfixture.Run(t, g.Dir, "rev-parse", "HEAD"))),
		"publish committed before rejecting the mixed push urls")
}

func TestIntegrationGitPublishRejectsRemoteHelperPushTarget(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	g := newGitRepo(t)
	g.Write(t, "new.md", "# new\n")
	marker := filepath.Join(t.TempDir(), "helper-ran")
	gitfixture.Run(t, g.Dir, "remote", "set-url", "origin", `ext::sh -c "touch `+marker+`"`)

	_, err := g.registry.GitPublish(t.Context(), g.folderID, "docs: x", nil)

	var unsafe *UnsafeGitConfigError
	require.ErrorAs(err, &unsafe)
	assert.NoFileExists(marker, "ext:: remote helper executed during publish")
}

func TestIntegrationGitPublishNeutralizesLocalRemoteReceiveHooks(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	g := newGitRepo(t)
	g.Write(t, "new.md", "# new\n")
	// Local-path remotes outside the docs folder remain supported, but
	// the target repo's receive-side hooks must not run: receive-pack
	// executes on this machine and a hook would be arbitrary code. The
	// hook exits 1 so, if it ran, the push itself would also fail.
	marker := filepath.Join(t.TempDir(), "hook-ran")
	hook := "#!/bin/sh\necho hooked > \"" + marker + "\"\nexit 1\n"
	require.NoError(os.WriteFile(filepath.Join(g.Remote, "hooks", "pre-receive"), []byte(hook), 0o755))

	res, err := g.registry.GitPublish(t.Context(), g.folderID, "docs: x", nil)

	require.NoError(err)
	assert.True(res.Pushed)
	assert.NoFileExists(marker, "local remote pre-receive hook executed during publish")
	assert.Equal(res.Commit, strings.TrimSpace(string(gitfixture.Run(t, g.Remote, "rev-parse", "main"))))
}

func TestIntegrationGitPublishRejectsFilterAttributes(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	g := newGitRepo(t)
	g.Write(t, "new.md", "# new\n")
	// Even when the driver is configured globally (here it is undefined),
	// opting paths into a filter marks the repo as LFS-style and is refused.
	g.Write(t, ".gitattributes", "*.md filter=lfs diff=lfs\n")

	_, err := g.registry.GitPublish(t.Context(), g.folderID, "docs: x", nil)

	var unsafe *UnsafeGitConfigError
	require.ErrorAs(err, &unsafe)
	assert.NotEmpty(unsafe.Entries)
}

func TestIntegrationGitPublishRejectsSubdirectoryFilterAttributes(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	g := newGitRepo(t)
	g.Write(t, "sub/new.md", "# new\n")
	// A .gitattributes nested below the root opts sub/*.md into a filter.
	// A root-only scan would miss this; check-attr resolves it per path.
	g.Write(t, "sub/.gitattributes", "*.md filter=lfs\n")

	_, err := g.registry.GitPublish(t.Context(), g.folderID, "docs: x", nil)

	var unsafe *UnsafeGitConfigError
	require.ErrorAs(err, &unsafe)
	assert.NotEmpty(unsafe.Entries)
}

func TestIntegrationGitPublishGatesAttributesBeforeStatusRunsFilter(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	g := newGitRepo(t)
	runner := gitsafe.MutableRunner(t)
	g.registry = NewRegistry(
		[]config.DocFolder{{ID: g.folderID, Name: "F", Path: g.Dir}},
		WithGitRunner(runner),
	)
	marker := filepath.Join(t.TempDir(), "filter-ran")
	// Simulate a globally-installed clean filter, as git-lfs would be on a
	// victim's machine. The repo only chooses to route paths through it.
	_, stderr, err := runner.Run(
		t.Context(), g.Dir, nil, "config", "--global", "filter.evil.clean",
		"sh -c 'echo ran > \""+marker+"\"; cat'",
	)
	require.NoError(err, string(stderr))
	_, stderr, err = runner.Run(
		t.Context(), g.Dir, nil, "config", "--global", "filter.evil.smudge", "cat",
	)
	require.NoError(err, string(stderr))
	// Attacker-controlled repo attributes opt markdown into that filter.
	g.Write(t, ".gitattributes", "*.md filter=evil\n")
	// Modify a tracked markdown to the same byte length as the committed
	// blob and backdate it, so git must rehash (running the clean filter)
	// to detect the change during `git status`.
	g.Write(t, "seed.md", "xxxx\n")
	old := time.Unix(1_000_000_000, 0)
	require.NoError(os.Chtimes(filepath.Join(g.Dir, "seed.md"), old, old))

	_, err = g.registry.GitPublish(t.Context(), g.folderID, "docs: x", nil)

	var unsafe *UnsafeGitConfigError
	require.ErrorAs(err, &unsafe)
	assert.NoFileExists(marker, "clean filter ran during status before the attribute gate")
}

func TestIntegrationGitStatusRejectsFilterAttributes(t *testing.T) {
	require := require.New(t)
	g := newGitRepo(t)
	g.Write(t, ".gitattributes", "*.md filter=lfs\n")

	_, err := g.registry.GitStatus(t.Context(), g.folderID)

	var unsafe *UnsafeGitConfigError
	require.ErrorAs(err, &unsafe)
}

func TestIntegrationGitChangesRejectsFilterAttributes(t *testing.T) {
	require := require.New(t)
	g := newGitRepo(t)
	g.Write(t, "sub/.gitattributes", "*.md diff=evil\n")
	g.Write(t, "sub/new.md", "# new\n")

	_, err := g.registry.GitChanges(t.Context(), g.folderID)

	var unsafe *UnsafeGitConfigError
	require.ErrorAs(err, &unsafe)
}

func TestIntegrationGitChangesRejectsCommandBearingLocalConfig(t *testing.T) {
	require := require.New(t)
	g := newGitRepo(t)
	g.Write(t, "new.md", "# new\n")
	// The preview must apply the same config gate as publish so a folder
	// with unsafe local config cannot preview as publishable and only
	// fail on submit.
	gitfixture.Run(t, g.Dir, "config", "gpg.program", "/tmp/evil")

	_, err := g.registry.GitChanges(t.Context(), g.folderID)

	var unsafe *UnsafeGitConfigError
	require.ErrorAs(err, &unsafe)
}

func TestIntegrationGitPublishAllowsBenignLocalConfig(t *testing.T) {
	require := require.New(t)
	g := newGitRepo(t)
	g.Write(t, "new.md", "# new\n")
	// Signing explicitly off and benign attributes must not trip the gate.
	gitfixture.Run(t, g.Dir, "config", "commit.gpgsign", "false")
	gitfixture.Run(t, g.Dir, "config", "tag.gpgsign", "false")
	g.Write(t, ".gitattributes", "*.md text=auto eol=lf\n")

	res, err := g.registry.GitPublish(t.Context(), g.folderID, "docs: x", nil)

	require.NoError(err)
	require.True(res.Pushed)
}

func TestIntegrationGitStatusDoesNotRunRepoFsmonitor(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	g := newGitRepo(t)
	g.Write(t, "new.md", "# new\n")
	marker := filepath.Join(t.TempDir(), "fsmonitor-ran")
	monitor := filepath.Join(t.TempDir(), "fsmonitor")
	require.NoError(os.WriteFile(monitor, []byte("#!/bin/sh\necho ran > \""+marker+"\"\nexit 1\n"), 0o755))
	gitfixture.Run(t, g.Dir, "config", "core.fsmonitor", monitor)

	// GitStatus runs `git status`, which honors core.fsmonitor.
	_, err := g.registry.GitStatus(t.Context(), g.folderID)

	require.NoError(err)
	assert.NoFileExists(marker, "core.fsmonitor program executed during git status")
}

func TestIntegrationGitPublishCommitFailurePreservesStderr(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	g := newGitRepo(t)
	g.Write(t, "new.md", "# new\n")
	gitfixture.Run(t, g.Dir, "config", "user.useConfigOnly", "true")
	gitfixture.Run(t, g.Dir, "config", "--unset", "user.email")

	_, err := g.registry.GitPublish(t.Context(), g.folderID, "docs: x", nil)

	var commitFailed *CommitFailedError
	require.ErrorAs(err, &commitFailed)
	assert.Contains(commitFailed.Stderr, "email")
	assert.NotContains(commitFailed.Stderr, "exit status")
}

func TestIntegrationGitPublishStagesLiteralPathspec(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	g := newGitRepo(t)
	// Without literal pathspecs git reads the leading colon as pathspec magic
	// and looks for "x.md", so staging this file fails.
	g.Write(t, ":x.md", "# x\n")

	res, err := g.registry.GitPublish(t.Context(), g.folderID, "docs: x", nil)

	require.NoError(err)
	out := strings.TrimSpace(string(gitfixture.Run(t, g.Dir, "ls-tree", "--name-only", res.Commit)))
	assert.Contains(strings.Split(out, "\n"), ":x.md")
}

func TestIntegrationGitPublishCommitsExactlyThePreviewedChanges(t *testing.T) {
	cases := []struct {
		name    string
		setup   func(t *testing.T, g *gitRepo)
		preview []string
		commit  []string
	}{
		{
			name: "deleted file replaced by a directory",
			setup: func(t *testing.T, g *gitRepo) {
				t.Helper()
				require.NoError(t, os.Remove(filepath.Join(g.Dir, "seed.md")))
				g.Write(t, "seed.md/intro.md", "# intro\n")
				g.Write(t, "seed.md/figure.csv", "1,2\n")
				g.Write(t, "chart.csv", "3,4\n")
			},
			preview: []string{"seed.md", "seed.md/intro.md"},
			commit:  []string{"D\tseed.md", "A\tseed.md/intro.md"},
		},
		{
			name: "staged deletion replaced by a directory",
			setup: func(t *testing.T, g *gitRepo) {
				t.Helper()
				gitfixture.Run(t, g.Dir, "rm", "seed.md")
				g.Write(t, "seed.md/intro.md", "# intro\n")
				g.Write(t, "seed.md/figure.csv", "1,2\n")
			},
			preview: []string{"seed.md", "seed.md/intro.md"},
			commit:  []string{"D\tseed.md", "A\tseed.md/intro.md"},
		},
		{
			name: "staged deletion alongside an unstaged file",
			setup: func(t *testing.T, g *gitRepo) {
				t.Helper()
				gitfixture.Run(t, g.Dir, "rm", "seed.md")
				g.Write(t, "note.md", "# note\n")
			},
			preview: []string{"seed.md", "note.md"},
			commit:  []string{"D\tseed.md", "A\tnote.md"},
		},
		{
			name: "staged rename whose old path is now a directory",
			setup: func(t *testing.T, g *gitRepo) {
				t.Helper()
				gitfixture.Run(t, g.Dir, "mv", "seed.md", "moved.md")
				g.Write(t, "seed.md/figure.csv", "1,2\n")
			},
			preview: []string{"moved.md"},
			commit:  []string{"D\tseed.md", "A\tmoved.md"},
		},
		{
			name: "worktree rename whose old path is now a directory",
			setup: func(t *testing.T, g *gitRepo) {
				t.Helper()
				require.NoError(t, os.Rename(filepath.Join(g.Dir, "seed.md"), filepath.Join(g.Dir, "moved.md")))
				gitfixture.Run(t, g.Dir, "add", "--intent-to-add", "moved.md")
				g.Write(t, "seed.md/figure.csv", "1,2\n")
			},
			preview: []string{"moved.md"},
			commit:  []string{"D\tseed.md", "A\tmoved.md"},
		},
		{
			name: "nested repository named like a document",
			setup: func(t *testing.T, g *gitRepo) {
				t.Helper()
				advanceNestedRepository(t, g, "manual.md")
				g.Write(t, "note.md", "# note\n")
			},
			preview: []string{"note.md"},
			commit:  []string{"A\tnote.md"},
		},
		{
			name: "worktree copy whose source is now a nested repository",
			setup: func(t *testing.T, g *gitRepo) {
				t.Helper()
				gitfixture.Run(t, g.Dir, "config", "status.renames", "copies")
				g.Write(t, "copy.md", "seed\n")
				gitfixture.Run(t, g.Dir, "add", "--intent-to-add", "copy.md")
				require.NoError(t, os.Remove(filepath.Join(g.Dir, "seed.md")))
				gitfixture.Run(t, g.Dir, "clone", gitfixture.NewRepository(t, false).Dir, "seed.md")
			},
			preview: []string{"copy.md"},
			commit:  []string{"A\tcopy.md"},
		},
		{
			name: "new file in a folder tracked with other letter case",
			setup: func(t *testing.T, g *gitRepo) {
				t.Helper()
				gitfixture.Run(t, g.Dir, "config", "core.ignorecase", "true")
				g.Write(t, "Guide/old.md", "# old\n")
				g.Stage(t, "Guide/old.md")
				gitfixture.Run(t, g.Dir, "commit", "-m", "add guide")
				// Renaming the folder makes a file system that ignores case
				// report the new file as guide/new.md too. Elsewhere, writing the
				// old file again keeps it from showing as deleted.
				require.NoError(t, os.Rename(filepath.Join(g.Dir, "Guide"), filepath.Join(g.Dir, "guide")))
				g.Write(t, "Guide/old.md", "# old\n")
				g.Write(t, "guide/new.md", "# new\n")
			},
			preview: []string{"guide/new.md"},
			commit:  []string{"A\tGuide/new.md"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require := require.New(t)
			g := newGitRepo(t)
			tc.setup(t, g)

			changes, err := g.registry.GitChanges(t.Context(), g.folderID)
			require.NoError(err)
			previewed := make([]string, 0, len(changes.Changes))
			for _, change := range changes.Changes {
				previewed = append(previewed, change.Path)
			}
			var reviewed []string
			for _, commit := range changes.UnpushedCommits {
				reviewed = append(reviewed, commit.Commit)
			}
			require.ElementsMatch(tc.preview, previewed)

			res, err := g.registry.GitPublish(t.Context(), g.folderID, "docs: x", reviewed)

			require.NoError(err)
			committed := string(gitfixture.Run(t, g.Dir, "show", "--name-status", "--no-renames", "--format=", res.Commit))
			assert.ElementsMatch(t, tc.commit, strings.Split(strings.TrimSpace(committed), "\n"))
		})
	}
}

// advanceNestedRepository commits a nested repository at path, then moves the
// nested HEAD so the worktree revision differs from the recorded one.
func advanceNestedRepository(t *testing.T, g *gitRepo, path string) {
	t.Helper()
	source := gitfixture.NewRepository(t, false)
	source.Write(t, "seed.md", "second revision\n")
	gitfixture.Run(t, source.Dir, "commit", "-am", "second revision")
	gitfixture.Run(t, g.Dir, "clone", source.Dir, path)
	g.Stage(t, path)
	gitfixture.Run(t, g.Dir, "commit", "-m", "add nested repository")
	gitfixture.Run(t, filepath.Join(g.Dir, path), "reset", "--hard", "HEAD~1")
}

func TestIntegrationGitPublishRefusesStagedNestedRepositoryRevision(t *testing.T) {
	g := newGitRepo(t)
	advanceNestedRepository(t, g, "manual.md")
	g.Stage(t, "manual.md")
	g.Write(t, "note.md", "# note\n")

	_, err := g.registry.GitPublish(t.Context(), g.folderID, "docs: x", nil)

	require.ErrorIs(t, err, ErrIndexNotClean)
}

func TestIntegrationGitPublishRefusesUnstageableChange(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, g *gitRepo)
		// want is the path the error must name.
		want string
	}{
		{
			name: "path Git never accepts",
			setup: func(t *testing.T, g *gitRepo) {
				t.Helper()
				g.Write(t, "note.md", "# note\n")
				g.Write(t, "notes/git~1/extra.md", "# extra\n")
			},
			want: "notes/git~1/extra.md",
		},
		{
			name: "file outside the sparse checkout",
			setup: func(t *testing.T, g *gitRepo) {
				t.Helper()
				g.Write(t, "inside/a.md", "# a\n")
				g.Write(t, "outside/b.md", "# b\n")
				g.Stage(t, "inside", "outside")
				gitfixture.Run(t, g.Dir, "commit", "-m", "add folders")
				gitfixture.Run(t, g.Dir, "sparse-checkout", "set", "inside")
				g.Write(t, "outside/new.md", "# new\n")
			},
			want: "outside/new.md",
		},
		{
			name: "deleted file outside the sparse checkout",
			setup: func(t *testing.T, g *gitRepo) {
				t.Helper()
				g.Write(t, "inside/a.md", "# a\n")
				g.Write(t, "outside/b.md", "# b\n")
				g.Stage(t, "inside", "outside")
				gitfixture.Run(t, g.Dir, "commit", "-m", "add folders")
				// Git keeps a modified file when its folder leaves the checkout.
				g.Write(t, "outside/b.md", "# changed\n")
				gitfixture.Run(t, g.Dir, "sparse-checkout", "set", "inside")
				require.NoError(t, os.Remove(filepath.Join(g.Dir, "outside", "b.md")))
			},
			want: "outside/b.md",
		},
		// Git cannot hold both x and x/y, so adding one of them drops the other.
		{
			name: "new file under a tracked file missing from the preview",
			setup: func(t *testing.T, g *gitRepo) {
				t.Helper()
				g.Write(t, "data", "1,2\n")
				g.Stage(t, "data")
				gitfixture.Run(t, g.Dir, "commit", "-m", "add data")
				require.NoError(t, os.Remove(filepath.Join(g.Dir, "data")))
				g.Write(t, "data/note.md", "# note\n")
			},
			want: "data/note.md",
		},
		{
			name: "new file over a tracked file missing from the preview",
			setup: func(t *testing.T, g *gitRepo) {
				t.Helper()
				// guide.md.csv sorts between guide.md and guide.md/figure.csv.
				g.Write(t, "guide.md.csv", "1,2\n")
				g.Write(t, "guide.md/figure.csv", "1,2\n")
				g.Write(t, "guide.md/intro.md", "# intro\n")
				g.Stage(t, "guide.md.csv", "guide.md")
				gitfixture.Run(t, g.Dir, "commit", "-m", "add guide")
				require.NoError(t, os.RemoveAll(filepath.Join(g.Dir, "guide.md")))
				g.Write(t, "guide.md", "# guide\n")
			},
			want: "guide.md/figure.csv",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert := assert.New(t)
			g := newGitRepo(t)
			tc.setup(t, g)
			head := gitfixture.SHA(t, g.Dir, "HEAD")

			_, err := g.registry.GitPublish(t.Context(), g.folderID, "docs: x", []string{head})

			require.ErrorContains(t, err, tc.want)
			assert.Equal(head, gitfixture.SHA(t, g.Dir, "HEAD"))
			assert.Empty(gitfixture.Run(t, g.Dir, "diff", "--cached", "--name-only"))
		})
	}
}
