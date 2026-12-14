//go:build !windows

package main

import (
	"bytes"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDevboxGitHubPullRequestActions(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "forge-broker-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "broker.sock")
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
	require.NoError(t, err)
	var brokerCalls atomic.Int32
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		brokerCalls.Add(1)
		assert.Equal(t, "/v1/credentials", r.URL.Path)
		var body bytes.Buffer
		_, err := body.ReadFrom(r.Body)
		assert.NoError(t, err)
		assert.JSONEq(t, `{"repository":"example/project","profile":"pr"}`, body.String())
		_, _ = fmt.Fprintf(w, `{"token":"test-token","app_slug":"example-app","expires_at":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	})}
	done := make(chan struct{})
	go func() { defer close(done); _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close(); <-done })
	require.NoError(t, os.WriteFile(filepath.Join(dir, "gh"), []byte("#!/bin/sh\nif [ \"$2\" = view ]; then printf '%s|%s|%s' \"$*\" \"$GH_TOKEN\" \"$GH_REPO\" > \"$VIEW_LOG\"; printf '%s' \"$AUTHOR_JSON\"; exit \"${VIEW_EXIT:-0}\"; fi\nprintf '%s|%s|%s' \"$*\" \"$GH_TOKEN\" \"$GH_REPO\"\n"), 0o755))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("VIEW_LOG", filepath.Join(dir, "view"))
	t.Setenv("AUTHOR_JSON", `{"url":"https://github.com/example/project/pull/42","author":{"login":"app/example-app","is_bot":true}}`)
	for _, tc := range []struct{ action, helpFlag string }{
		{"close", "--help"},
		{"close", "-h"},
	} {
		t.Run(tc.action+" help "+tc.helpFlag, func(t *testing.T) {
			before := brokerCalls.Load()
			var output bytes.Buffer
			cmd := &cobra.Command{}
			cmd.SetOut(&output)
			err := runDevboxGitHub(t.Context(), cmd, socket, "example/project", []string{"pr", tc.action, "42", tc.helpFlag})
			require.NoError(t, err)
			assert.Contains(t, output.String(), "pr "+tc.action+" 42 "+tc.helpFlag)
			assert.Equal(t, before, brokerCalls.Load())
		})
	}

	for _, tc := range []struct {
		action string
		args   []string
		want   string
	}{
		{"close", []string{"pr", "close", "feature"}, "pr close https://github.com/example/project/pull/42"},
		{"reopen", []string{"pr", "reopen", "42"}, "pr reopen https://github.com/example/project/pull/42"},
		{"ready", []string{"pr", "ready", "42"}, "pr ready https://github.com/example/project/pull/42"},
		{"comment starting with dash", []string{"pr", "reopen", "--comment=-message", "42"}, "pr reopen https://github.com/example/project/pull/42 --comment=-message"},
		{"ready current branch", []string{"pr", "ready"}, "pr ready https://github.com/example/project/pull/42"},
	} {
		t.Run(tc.action, func(t *testing.T) {
			var output bytes.Buffer
			cmd := &cobra.Command{}
			cmd.SetOut(&output)
			err := runDevboxGitHub(t.Context(), cmd, socket, "example/project", tc.args)
			require.NoError(t, err)
			assert.Equal(t, tc.want+"|test-token|github.com/example/project", output.String())
			if tc.action == "ready current branch" {
				view, err := os.ReadFile(filepath.Join(dir, "view"))
				require.NoError(t, err)
				assert.Equal(t, "pr view --json author,url|test-token|github.com/example/project", string(view))
			}
		})
	}
	t.Run("view uses selector and repository", func(t *testing.T) {
		var output bytes.Buffer
		cmd := &cobra.Command{}
		cmd.SetOut(&output)
		require.NoError(t, runDevboxGitHub(t.Context(), cmd, socket, "example/project", []string{"pr", "ready", "-R", "example/other", "--", "--template=forged"}))
		view, err := os.ReadFile(filepath.Join(dir, "view"))
		require.NoError(t, err)
		assert.Equal(t, "pr view --json author,url --repo example/other -- --template=forged|test-token|github.com/example/project", string(view))
		assert.Equal(t, "pr ready https://github.com/example/project/pull/42 --repo=example/other|test-token|github.com/example/project", output.String())
	})
	for _, tc := range []struct{ action, json, want string }{
		{"close", `{"url":"https://github.com/example/project/pull/42","author":{"login":"alice","is_bot":false}}`, "alice"},
		{"reopen", `{"url":"https://github.com/example/project/pull/42","author":{"login":"alice","is_bot":false}}`, "alice"},
		{"ready", `{"url":"https://github.com/example/project/pull/42","author":{"login":"alice","is_bot":false}}`, "alice"},
		{"close", `{"url":"https://github.com/example/project/pull/42","author":{"login":"app/other-app","is_bot":true}}`, "app/other-app"},
		{"close", `invalid`, "read pull request author"},
	} {
		t.Run(tc.action+"/"+tc.want, func(t *testing.T) {
			t.Setenv("AUTHOR_JSON", tc.json)
			var output bytes.Buffer
			cmd := &cobra.Command{}
			cmd.SetOut(&output)
			err := runDevboxGitHub(t.Context(), cmd, socket, "example/project", []string{"pr", tc.action, "42"})
			require.ErrorContains(t, err, tc.want)
			assert.Empty(t, output.String())
		})
	}
	t.Run("failed view", func(t *testing.T) {
		t.Setenv("VIEW_EXIT", "1")
		var output bytes.Buffer
		cmd := &cobra.Command{}
		cmd.SetOut(&output)
		require.ErrorContains(t, runDevboxGitHub(t.Context(), cmd, socket, "example/project", []string{"pr", "close", "42"}), "look up pull request author")
		assert.Empty(t, output.String())
	})
	for _, tc := range []struct{ action, flag string }{
		{"close", "--delete-branch"},
		{"ready", "--undo"},
	} {
		t.Run(tc.action+" rejects "+tc.flag, func(t *testing.T) {
			viewLog := filepath.Join(t.TempDir(), "view")
			t.Setenv("VIEW_LOG", viewLog)
			before := brokerCalls.Load()
			var output bytes.Buffer
			cmd := &cobra.Command{}
			cmd.SetOut(&output)
			err := runDevboxGitHub(t.Context(), cmd, socket, "example/project", []string{"pr", tc.action, "42", tc.flag})
			require.ErrorContains(t, err, tc.flag)
			assert.Equal(t, before, brokerCalls.Load())
			assert.NoFileExists(t, viewLog)
			assert.Empty(t, output.String())
		})
	}
	t.Run("help false still checks author", func(t *testing.T) {
		t.Setenv("AUTHOR_JSON", `{"url":"https://github.com/example/project/pull/42","author":{"login":"alice","is_bot":false}}`)
		before := brokerCalls.Load()
		var output bytes.Buffer
		cmd := &cobra.Command{}
		cmd.SetOut(&output)
		err := runDevboxGitHub(t.Context(), cmd, socket, "example/project", []string{"pr", "close", "42", "--help=false"})
		require.ErrorContains(t, err, "alice")
		assert.Equal(t, before+1, brokerCalls.Load())
		assert.Empty(t, output.String())
	})
	t.Run("reject merge before broker request", func(t *testing.T) {
		before := brokerCalls.Load()
		var output bytes.Buffer
		cmd := &cobra.Command{}
		cmd.SetOut(&output)
		err := runDevboxGitHub(t.Context(), cmd, socket, "example/project", []string{"pr", "merge", "42"})
		require.ErrorContains(t, err, "supported GitHub commands")
		assert.Equal(t, before, brokerCalls.Load())
		assert.Empty(t, output.String())
	})
	t.Run("developer account keeps pr list access", func(t *testing.T) {
		var output bytes.Buffer
		cmd := &cobra.Command{}
		cmd.SetOut(&output)
		require.NoError(t, runDevboxGitHub(t.Context(), cmd, socket, "example/project", []string{"pr", "list", "--state", "open"}))
		assert.Equal(t, "pr list --state open|test-token|github.com/example/project", output.String())
	})
}

func TestDevboxGitHubServiceAccountPullRequestIsolation(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "forge-broker-svc-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "broker.sock")
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
	require.NoError(t, err)
	var brokerCalls atomic.Int32
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		brokerCalls.Add(1)
		assert.Equal(t, "/v1/credentials", r.URL.Path)
		_, _ = fmt.Fprintf(w, `{"token":"svc-token","app_slug":"example-app","service":true,"expires_at":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	})}
	done := make(chan struct{})
	go func() { defer close(done); _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close(); <-done })

	// Distinguish the wrapper's pre-flight inspection (`gh pr view --json ...isCrossRepository...`)
	// from the forwarded PR command (including `pr view <url> --json ...`).
	ghScript := `#!/bin/sh
if [ "$1" = pr ] && [ "$2" = view ] && [ "$3" = --json ]; then
  case "$4" in
    *isCrossRepository*)
      printf '%s|%s|%s' "$*" "$GH_TOKEN" "$GH_REPO" > "$VIEW_LOG"
      printf '%s' "$PR_JSON"
      exit "${VIEW_EXIT:-0}"
      ;;
  esac
fi
printf '%s|%s|%s' "$*" "$GH_TOKEN" "$GH_REPO"
`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "gh"), []byte(ghScript), 0o755))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	sameRepoHumanJSON := `{"url":"https://github.com/example/project/pull/42","isCrossRepository":false,"author":{"login":"maintainer-a","is_bot":false},"headRepository":{"name":"project"},"headRepositoryOwner":{"login":"example"}}`
	sameRepoAppJSON := `{"url":"https://github.com/example/project/pull/42","isCrossRepository":false,"author":{"login":"app/example-app","is_bot":true},"headRepository":{"name":"project"},"headRepositoryOwner":{"login":"example"}}`
	t.Setenv("PR_JSON", sameRepoHumanJSON)

	t.Run("rejects pr list", func(t *testing.T) {
		viewLog := filepath.Join(t.TempDir(), "view")
		t.Setenv("VIEW_LOG", viewLog)
		var output bytes.Buffer
		cmd := &cobra.Command{}
		cmd.SetOut(&output)
		err := runDevboxGitHub(t.Context(), cmd, socket, "example/project", []string{"pr", "list", "--state", "open"})
		require.ErrorContains(t, err, "service accounts cannot list pull requests")
		assert.Empty(t, output.String())
		assert.NoFileExists(t, viewLog)
	})

	t.Run("allows same-repo pr create with flags", func(t *testing.T) {
		var output bytes.Buffer
		cmd := &cobra.Command{}
		cmd.SetOut(&output)
		args := []string{"pr", "create", "--title", "Fix bug", "--body", "Details", "--label", "autopr", "--label", "bug", "--head", "fix/bug", "--repo", "github.com/example/project"}
		require.NoError(t, runDevboxGitHub(t.Context(), cmd, socket, "example/project", args))
		assert.Equal(t, "pr create --body=Details --head=fix/bug --label=autopr --label=bug --title=Fix bug|svc-token|github.com/example/project", output.String())
	})

	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"fork head syntax", []string{"pr", "create", "--title", "x", "--head", "contributor:feature"}, "cross-repository"},
		{"combined short flag fork head", []string{"pr", "create", "-dH", "contributor:feature"}, "cross-repository"},
		{"other repo flag", []string{"pr", "create", "-R", "example/other", "--title", "x"}, "admitted repository"},
		{"positional argument", []string{"pr", "create", "extra"}, "at most 0 positional"},
		{"unknown flag", []string{"pr", "create", "--unknown-flag"}, "unknown flag"},
	} {
		t.Run("pr create rejects "+tc.name, func(t *testing.T) {
			var output bytes.Buffer
			cmd := &cobra.Command{}
			cmd.SetOut(&output)
			err := runDevboxGitHub(t.Context(), cmd, socket, "example/project", tc.args)
			require.ErrorContains(t, err, tc.want)
			assert.Empty(t, output.String())
		})
	}

	t.Run("allows same-repo pr view, checks, edit, comment by any author", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			args     []string
			wantView string
			wantOut  string
		}{
			{
				name:     "view with json and jq",
				args:     []string{"pr", "view", "42", "--json", "state,baseRefName,headRefOid", "--jq", `.state`},
				wantView: "pr view --json url,isCrossRepository,headRepository,headRepositoryOwner -- 42",
				wantOut:  "pr view https://github.com/example/project/pull/42 --jq=.state --json=state,baseRefName,headRefOid",
			},
			{
				name:     "view current branch",
				args:     []string{"pr", "view", "--comments"},
				wantView: "pr view --json url,isCrossRepository,headRepository,headRepositoryOwner",
				wantOut:  "pr view https://github.com/example/project/pull/42 --comments=true",
			},
			{
				name:     "view admitted url with suffix",
				args:     []string{"pr", "view", "https://github.com/Example/Project/pull/42/files", "--json", "mergeable"},
				wantView: "pr view --json url,isCrossRepository,headRepository,headRepositoryOwner -- https://github.com/Example/Project/pull/42/files",
				wantOut:  "pr view https://github.com/example/project/pull/42 --json=mergeable",
			},
			{
				name:     "checks",
				args:     []string{"pr", "checks", "42", "--json", "name,state,bucket,link", "--required"},
				wantView: "pr view --json url,isCrossRepository,headRepository,headRepositoryOwner -- 42",
				wantOut:  "pr checks https://github.com/example/project/pull/42 --json=name,state,bucket,link --required=true",
			},
			{
				name:     "edit with repeatable labels",
				args:     []string{"pr", "edit", "42", "--add-label", "a", "--add-label", "b,c", "--title", "Updated"},
				wantView: "pr view --json url,isCrossRepository,headRepository,headRepositoryOwner -- 42",
				wantOut:  "pr edit https://github.com/example/project/pull/42 --add-label=a --add-label=b,c --title=Updated",
			},
			{
				name:     "comment",
				args:     []string{"pr", "comment", "42", "--body", "-dash-body"},
				wantView: "pr view --json url,isCrossRepository,headRepository,headRepositoryOwner -- 42",
				wantOut:  "pr comment https://github.com/example/project/pull/42 --body=-dash-body",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				viewLog := filepath.Join(t.TempDir(), "view")
				t.Setenv("VIEW_LOG", viewLog)
				var output bytes.Buffer
				cmd := &cobra.Command{}
				cmd.SetOut(&output)
				require.NoError(t, runDevboxGitHub(t.Context(), cmd, socket, "example/project", tc.args))
				view, err := os.ReadFile(viewLog)
				require.NoError(t, err)
				assert.Equal(t, tc.wantView+"|svc-token|github.com/example/project", string(view))
				assert.Equal(t, tc.wantOut+"|svc-token|github.com/example/project", output.String())
			})
		}
	})

	t.Run("close, reopen, ready require both same-repo and App author", func(t *testing.T) {
		for _, action := range []string{"close", "reopen", "ready"} {
			t.Run(action+" allowed for same-repo App PR", func(t *testing.T) {
				t.Setenv("PR_JSON", sameRepoAppJSON)
				viewLog := filepath.Join(t.TempDir(), "view")
				t.Setenv("VIEW_LOG", viewLog)
				var output bytes.Buffer
				cmd := &cobra.Command{}
				cmd.SetOut(&output)
				require.NoError(t, runDevboxGitHub(t.Context(), cmd, socket, "example/project", []string{"pr", action, "42"}))
				view, err := os.ReadFile(viewLog)
				require.NoError(t, err)
				assert.Equal(t, "pr view --json author,url,isCrossRepository,headRepository,headRepositoryOwner -- 42|svc-token|github.com/example/project", string(view))
				assert.Equal(t, "pr "+action+" https://github.com/example/project/pull/42|svc-token|github.com/example/project", output.String())
			})
			t.Run(action+" rejected for same-repo non-App PR", func(t *testing.T) {
				t.Setenv("PR_JSON", sameRepoHumanJSON)
				viewLog := filepath.Join(t.TempDir(), "view")
				t.Setenv("VIEW_LOG", viewLog)
				var output bytes.Buffer
				cmd := &cobra.Command{}
				cmd.SetOut(&output)
				err := runDevboxGitHub(t.Context(), cmd, socket, "example/project", []string{"pr", action, "42"})
				require.ErrorContains(t, err, "maintainer-a")
				assert.Empty(t, output.String())
			})
		}
	})

	t.Run("rejects fork and cross-repository PRs without leaking metadata", func(t *testing.T) {
		forkCases := []struct {
			name string
			json string
			want string
		}{
			{
				name: "live contributor fork",
				json: `{"url":"https://github.com/example/project/pull/99","isCrossRepository":true,"author":{"login":"outside-user","is_bot":false},"headRepository":{"name":"secret-fork"},"headRepositoryOwner":{"login":"outside-user"}}`,
				want: "cross-repository",
			},
			{
				name: "deleted fork null headRepository",
				json: `{"url":"https://github.com/example/project/pull/99","isCrossRepository":true,"author":{"login":"outside-user","is_bot":false},"headRepository":null,"headRepositoryOwner":null}`,
				want: "cross-repository",
			},
			{
				name: "headRepository owner mismatch even if isCrossRepository false",
				json: `{"url":"https://github.com/example/project/pull/99","isCrossRepository":false,"author":{"login":"app/example-app","is_bot":true},"headRepository":{"name":"project"},"headRepositoryOwner":{"login":"outside-user"}}`,
				want: "cross-repository",
			},
			{
				name: "headRepository name mismatch",
				json: `{"url":"https://github.com/example/project/pull/99","isCrossRepository":false,"author":{"login":"app/example-app","is_bot":true},"headRepository":{"name":"other-project"},"headRepositoryOwner":{"login":"example"}}`,
				want: "cross-repository",
			},
			{
				name: "resolved PR URL in another repository",
				json: `{"url":"https://github.com/other/repo/pull/99","isCrossRepository":false,"author":{"login":"app/example-app","is_bot":true},"headRepository":{"name":"repo"},"headRepositoryOwner":{"login":"other"}}`,
				want: "admitted repository",
			},
		}
		for _, action := range []string{"view", "checks", "edit", "comment", "close", "reopen", "ready"} {
			for _, tc := range forkCases {
				t.Run(action+"/"+tc.name, func(t *testing.T) {
					t.Setenv("PR_JSON", tc.json)
					viewLog := filepath.Join(t.TempDir(), "view")
					t.Setenv("VIEW_LOG", viewLog)
					var output bytes.Buffer
					cmd := &cobra.Command{}
					cmd.SetOut(&output)
					err := runDevboxGitHub(t.Context(), cmd, socket, "example/project", []string{"pr", action, "99"})
					require.ErrorContains(t, err, tc.want)
					assert.NotContains(t, err.Error(), "outside-user")
					assert.NotContains(t, err.Error(), "secret-fork")
					assert.Empty(t, output.String())
				})
			}
		}
	})

	t.Run("rejects foreign repo flags, foreign URLs, fork branch selectors, and extra args before gh", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			args []string
			want string
		}{
			{"foreign -R", []string{"pr", "view", "-R", "other/repo", "42"}, "admitted repository"},
			{"foreign URL selector", []string{"pr", "view", "https://github.com/other/repo/pull/42"}, "admitted repository"},
			{"non-https URL selector", []string{"pr", "view", "http://github.com/example/project/pull/42"}, "admitted repository"},
			{"fork owner:branch selector", []string{"pr", "view", "contributor:feature"}, "cross-repository"},
			{"extra positional arg", []string{"pr", "view", "42", "99"}, "at most 1 positional"},
			{"unknown flag on view", []string{"pr", "view", "42", "--bogus"}, "unknown flag"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				viewLog := filepath.Join(t.TempDir(), "view")
				t.Setenv("VIEW_LOG", viewLog)
				var output bytes.Buffer
				cmd := &cobra.Command{}
				cmd.SetOut(&output)
				err := runDevboxGitHub(t.Context(), cmd, socket, "example/project", tc.args)
				require.ErrorContains(t, err, tc.want)
				assert.Empty(t, output.String())
				assert.NoFileExists(t, viewLog)
			})
		}
	})

	t.Run("help runs without token", func(t *testing.T) {
		var output bytes.Buffer
		cmd := &cobra.Command{}
		cmd.SetOut(&output)
		require.NoError(t, runDevboxGitHub(t.Context(), cmd, socket, "example/project", []string{"pr", "view", "--help"}))
		assert.Equal(t, "pr view --help||", output.String())
	})
}
