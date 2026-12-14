//go:build !windows

package main

import (
	"bufio"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json/v2"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/gitsafe"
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

type singleConnListener struct {
	conn net.Conn
	once sync.Once
	done chan struct{}
}

func (l *singleConnListener) Accept() (net.Conn, error) {
	var c net.Conn
	l.once.Do(func() { c = l.conn })
	if c != nil {
		return c, nil
	}
	<-l.done
	return nil, net.ErrClosed
}

func (l *singleConnListener) Close() error {
	select {
	case <-l.done:
	default:
		close(l.done)
	}
	return nil
}

func (l *singleConnListener) Addr() net.Addr { return l.conn.LocalAddr() }

// startFakeGitHubProxy serves api.github.com over a local HTTP CONNECT proxy
// using a self-signed test CA so tests can run the real gh CLI offline.
func startFakeGitHubProxy(t *testing.T, handler http.Handler) (proxyURL, caFile string) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	now := time.Now()
	caTemplate := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "forge-test-ca"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	require.NoError(t, err)
	caCert, err := x509.ParseCertificate(caDER)
	require.NoError(t, err)

	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	leafTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "api.github.com"},
		DNSNames:     []string{"api.github.com", "github.com"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTemplate, caCert, &leafKey.PublicKey, caKey)
	require.NoError(t, err)
	tlsCert := tls.Certificate{Certificate: [][]byte{leafDER, caDER}, PrivateKey: leafKey}
	tlsConfig := &tls.Config{Certificates: []tls.Certificate{tlsCert}, MinVersion: tls.VersionTLS12}

	caFile = filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), 0o600))

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	var (
		wg     sync.WaitGroup
		srvMu  sync.Mutex
		inners []*http.Server
		conns  []net.Conn
	)
	proxy := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodConnect {
				http.Error(w, "CONNECT required", http.StatusMethodNotAllowed)
				return
			}
			hijacker, ok := w.(http.Hijacker)
			if !ok {
				http.Error(w, "hijack unsupported", http.StatusInternalServerError)
				return
			}
			rawConn, rw, err := hijacker.Hijack()
			if err != nil {
				return
			}
			if _, err := io.WriteString(rw, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
				_ = rawConn.Close()
				return
			}
			if err := rw.Flush(); err != nil {
				_ = rawConn.Close()
				return
			}
			if rw.Reader.Buffered() > 0 {
				rawConn = &bufferedConn{Conn: rawConn, reader: rw.Reader}
			}
			tlsConn := tls.Server(rawConn, tlsConfig)
			connListener := &singleConnListener{conn: tlsConn, done: make(chan struct{})}
			inner := &http.Server{
				Handler:           handler,
				ReadHeaderTimeout: 5 * time.Second,
				ConnState: func(_ net.Conn, state http.ConnState) {
					if state == http.StateClosed || state == http.StateHijacked {
						_ = connListener.Close()
					}
				},
			}
			srvMu.Lock()
			inners = append(inners, inner)
			conns = append(conns, tlsConn)
			srvMu.Unlock()
			wg.Go(func() {
				_ = inner.Serve(connListener)
				_ = tlsConn.Close()
			})
		}),
	}
	go func() { _ = proxy.Serve(listener) }()
	t.Cleanup(func() {
		_ = proxy.Close()
		srvMu.Lock()
		for _, inner := range inners {
			_ = inner.Close()
		}
		for _, conn := range conns {
			_ = conn.Close()
		}
		srvMu.Unlock()
		wg.Wait()
	})
	return "http://" + listener.Addr().String(), caFile
}

type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.reader.Read(p) }

func TestDevboxGitHubServiceAccountWithRealGH(t *testing.T) {
	if _, err := exec.LookPath("gh"); err != nil {
		t.Skip("gh CLI is required")
	}

	dir, err := os.MkdirTemp("/tmp", "forge-broker-real-gh-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "broker.sock")
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
	require.NoError(t, err)
	broker := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/v1/credentials", r.URL.Path)
			_, _ = fmt.Fprintf(w, `{"token":"svc-token","app_slug":"example-app","service":true,"expires_at":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		}),
	}
	brokerDone := make(chan struct{})
	go func() { defer close(brokerDone); _ = broker.Serve(listener) }()
	t.Cleanup(func() { _ = broker.Close(); <-brokerDone })

	type gqlRequest struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	var mu sync.Mutex
	var graphqlRequests []gqlRequest
	var createdHead string
	var bareRemoteDir string

	apiHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "token svc-token", r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/graphql" {
			http.NotFound(w, r)
			return
		}
		var req gqlRequest
		if !assert.NoError(t, json.UnmarshalRead(r.Body, &req)) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		graphqlRequests = append(graphqlRequests, req)
		remoteDir := bareRemoteDir
		mu.Unlock()

		switch {
		case strings.Contains(req.Query, "mutation PullRequestCreate"):
			head := ""
			if input, ok := req.Variables["input"].(map[string]any); ok {
				head, _ = input["headRefName"].(string)
			}
			if remoteDir != "" {
				if _, err := gitsafe.Runner().Output(t.Context(), remoteDir, "show-ref", "--verify", "refs/heads/"+head); err != nil {
					_, _ = fmt.Fprintf(w, `{"errors":[{"message":"head branch %q does not exist on remote"}]}`, head)
					return
				}
			}
			mu.Lock()
			createdHead = head
			mu.Unlock()
			_, _ = io.WriteString(w, `{"data":{"createPullRequest":{"pullRequest":{"url":"https://github.com/example/project/pull/77"}}}}`)
		case strings.Contains(req.Query, "mutation PullRequestClose"):
			_, _ = io.WriteString(w, `{"data":{"closePullRequest":{"pullRequest":{"id":"PR_42"}}}}`)
		case strings.Contains(req.Query, "RepositoryInfo"):
			_, _ = io.WriteString(w, `{"data":{"repository":{"id":"REPO_1","name":"project","owner":{"login":"example"},"defaultBranchRef":{"name":"main"},"isPrivate":true,"viewerPermission":"WRITE","mergeCommitAllowed":true,"rebaseMergeAllowed":true,"squashMergeAllowed":true,"hasIssuesEnabled":true}}}`)
		case strings.Contains(req.Query, "PullRequestForBranch"):
			_, _ = io.WriteString(w, `{"data":{"repository":{"pullRequests":{"nodes":[]},"defaultBranchRef":{"name":"main"}}}}`)
		case strings.Contains(req.Query, "pullRequest(number:"):
			num, ok := req.Variables["pr_number"].(float64)
			if !ok {
				num, _ = req.Variables["number"].(float64)
			}
			switch int(num) {
			case 42:
				// Same-repository PR authored by the App.
				_, _ = io.WriteString(w, `{"data":{"repository":{"pullRequest":{"id":"PR_42","number":42,"url":"https://github.com/example/project/pull/42","state":"OPEN","title":"Same-repo fix","baseRefName":"main","headRefName":"fix/same-repo","headRefOid":"1111111111111111111111111111111111111111","baseRefOid":"2222222222222222222222222222222222222222","isCrossRepository":false,"author":{"__typename":"Bot","login":"example-app"},"headRepository":{"id":"REPO_1","name":"project"},"headRepositoryOwner":{"id":"ORG_1","login":"example"}}}}}`)
			case 43:
				// Same-repository PR authored by a human maintainer.
				_, _ = io.WriteString(w, `{"data":{"repository":{"pullRequest":{"id":"PR_43","number":43,"url":"https://github.com/example/project/pull/43","state":"OPEN","title":"Maintainer fix","baseRefName":"main","headRefName":"fix/human","headRefOid":"3333333333333333333333333333333333333333","baseRefOid":"2222222222222222222222222222222222222222","isCrossRepository":false,"author":{"__typename":"User","login":"maintainer-a"},"headRepository":{"id":"REPO_1","name":"project"},"headRepositoryOwner":{"id":"ORG_1","login":"example"}}}}}`)
			case 99:
				// Contributor fork PR.
				_, _ = io.WriteString(w, `{"data":{"repository":{"pullRequest":{"id":"PR_99","number":99,"url":"https://github.com/example/project/pull/99","state":"OPEN","title":"Fork PR title","baseRefName":"main","headRefName":"fork-branch","headRefOid":"4444444444444444444444444444444444444444","baseRefOid":"2222222222222222222222222222222222222222","isCrossRepository":true,"author":{"__typename":"User","login":"outside-user"},"headRepository":{"id":"REPO_FORK","name":"secret-fork"},"headRepositoryOwner":{"id":"USER_FORK","login":"outside-user"}}}}}`)
			case 100:
				// Deleted contributor fork PR.
				_, _ = io.WriteString(w, `{"data":{"repository":{"pullRequest":{"id":"PR_100","number":100,"url":"https://github.com/example/project/pull/100","state":"CLOSED","title":"Deleted fork PR","baseRefName":"main","headRefName":"fork-branch","headRefOid":"5555555555555555555555555555555555555555","baseRefOid":"2222222222222222222222222222222222222222","isCrossRepository":true,"author":{"__typename":"User","login":"outside-user"},"headRepository":null,"headRepositoryOwner":null}}}}`)
			default:
				t.Logf("unmatched pullRequest number: query=%s vars=%#v", req.Query, req.Variables)
				_, _ = io.WriteString(w, `{"data":{"repository":{"pullRequest":null}}}`)
			}
		default:
			t.Logf("unmatched GraphQL query: %s vars=%v", req.Query, req.Variables)
			_, _ = io.WriteString(w, `{"data":{}}`)
		}
	})

	proxyURL, caFile := startFakeGitHubProxy(t, apiHandler)
	t.Setenv("HTTPS_PROXY", proxyURL)
	t.Setenv("https_proxy", proxyURL)
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("http_proxy", "")
	t.Setenv("ALL_PROXY", "")
	t.Setenv("all_proxy", "")
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	t.Setenv("SSL_CERT_FILE", caFile)
	t.Setenv("GH_NO_UPDATE_NOTIFIER", "1")

	t.Run("same-repo pr view with json and jq", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		cmd := &cobra.Command{}
		cmd.SetOut(&stdout)
		cmd.SetErr(&stderr)
		err := runDevboxGitHub(t.Context(), cmd, socket, "example/project", []string{
			"pr", "view", "43", "--json", "state,baseRefName,headRefOid", "--jq", `[.state, .baseRefName, .headRefOid] | join(" ")`,
		})
		require.NoError(t, err, stderr.String())
		assert.Equal(t, "OPEN main 3333333333333333333333333333333333333333\n", stdout.String())
	})

	t.Run("live and deleted fork PRs are rejected without leaking metadata or running forwarded command", func(t *testing.T) {
		for _, num := range []string{"99", "100"} {
			mu.Lock()
			before := len(graphqlRequests)
			mu.Unlock()
			var stdout, stderr bytes.Buffer
			cmd := &cobra.Command{}
			cmd.SetOut(&stdout)
			cmd.SetErr(&stderr)
			err := runDevboxGitHub(t.Context(), cmd, socket, "example/project", []string{"pr", "view", num, "--json", "title,body"})
			require.ErrorContains(t, err, "cross-repository")
			assert.NotContains(t, err.Error(), "outside-user")
			assert.NotContains(t, err.Error(), "secret-fork")
			assert.Empty(t, stdout.String())
			mu.Lock()
			calls := len(graphqlRequests) - before
			mu.Unlock()
			assert.Equal(t, 1, calls, "only the pre-flight inspection query may run for rejected fork PR #%s", num)
		}
	})

	t.Run("pr close checks both same-repo and App author with real gh JSON format", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		cmd := &cobra.Command{}
		cmd.SetOut(&stdout)
		cmd.SetErr(&stderr)
		require.NoError(t, runDevboxGitHub(t.Context(), cmd, socket, "example/project", []string{"pr", "close", "42"}), stderr.String())

		stdout.Reset()
		stderr.Reset()
		err := runDevboxGitHub(t.Context(), cmd, socket, "example/project", []string{"pr", "close", "43"})
		require.ErrorContains(t, err, "maintainer-a")

		stdout.Reset()
		stderr.Reset()
		err = runDevboxGitHub(t.Context(), cmd, socket, "example/project", []string{"pr", "close", "99"})
		require.ErrorContains(t, err, "cross-repository")
		assert.NotContains(t, err.Error(), "outside-user")
	})

	t.Run("pr create resolves same-repo head branch and rejects fork head syntax", func(t *testing.T) {
		mu.Lock()
		before := len(graphqlRequests)
		mu.Unlock()
		var stdout, stderr bytes.Buffer
		cmd := &cobra.Command{}
		cmd.SetOut(&stdout)
		cmd.SetErr(&stderr)
		err := runDevboxGitHub(t.Context(), cmd, socket, "example/project", []string{
			"pr", "create", "--title", "Fix", "--body", "Details", "--base", "main", "--head", "contributor:feature",
		})
		require.ErrorContains(t, err, "cross-repository")
		mu.Lock()
		assert.Len(t, graphqlRequests, before, "rejected fork head must not call GitHub")
		mu.Unlock()

		stdout.Reset()
		stderr.Reset()
		err = runDevboxGitHub(t.Context(), cmd, socket, "example/project", []string{
			"pr", "create", "--title", "Fix", "--body", "Details", "--base", "main", "--head", "fix/same-repo",
		})
		require.NoError(t, err, stderr.String())
		assert.Contains(t, stdout.String(), "https://github.com/example/project/pull/77")
		mu.Lock()
		assert.Equal(t, "fix/same-repo", createdHead)
		mu.Unlock()
	})

	t.Run("pr create without --head preserves native gh branch checks and rejects fork remotes", func(t *testing.T) {
		remoteDir := filepath.Join(gitfixture.ScratchDir(t), "remote.git")
		gitfixture.Run(t, filepath.Dir(remoteDir), "init", "--bare", remoteDir)
		sameRepo := gitfixture.NewRepository(t, false)
		gitfixture.Run(t, sameRepo.Dir, "push", remoteDir, "HEAD:refs/heads/main")
		gitfixture.Run(t, sameRepo.Dir, "remote", "add", "origin", "https://github.com/example/project.git")
		gitfixture.Run(t, sameRepo.Dir, "update-ref", "refs/remotes/origin/main", "HEAD")
		gitfixture.Run(t, sameRepo.Dir, "checkout", "-b", "fix/local-branch")
		gitfixture.Run(t, sameRepo.Dir, "commit", "--allow-empty", "-m", "local fix")
		t.Setenv("GIT_CONFIG_COUNT", "1")
		t.Setenv("GIT_CONFIG_KEY_0", "url."+remoteDir+".pushInsteadOf")
		t.Setenv("GIT_CONFIG_VALUE_0", "https://github.com/example/project.git")
		t.Chdir(sameRepo.Dir)

		mu.Lock()
		createdHead = ""
		bareRemoteDir = remoteDir
		mu.Unlock()
		t.Cleanup(func() {
			mu.Lock()
			bareRemoteDir = ""
			mu.Unlock()
		})

		// An unpushed branch is not masked by an injected --head flag: with
		// GH_PROMPT_DISABLED=1, real gh aborts before calling PullRequestCreate.
		var stdout, stderr bytes.Buffer
		cmd := &cobra.Command{}
		cmd.SetOut(&stdout)
		cmd.SetErr(&stderr)
		err := runDevboxGitHub(t.Context(), cmd, socket, "example/project", []string{
			"pr", "create", "--title", "Fix unpushed", "--body", "Details", "--base", "main",
		})
		require.Error(t, err)
		assert.Contains(t, stderr.String(), "must first push the current branch")
		mu.Lock()
		assert.Empty(t, createdHead, "unpushed branch must not create a PR")
		mu.Unlock()

		// Once pushed to the admitted repository, pr create without --head
		// succeeds and resolves the pushed branch on the remote.
		gitfixture.Run(t, sameRepo.Dir, "push", remoteDir, "HEAD:refs/heads/fix/local-branch")
		gitfixture.Run(t, sameRepo.Dir, "update-ref", "refs/remotes/origin/fix/local-branch", "HEAD")
		gitfixture.Run(t, sameRepo.Dir, "config", "branch.fix/local-branch.remote", "origin")
		gitfixture.Run(t, sameRepo.Dir, "config", "branch.fix/local-branch.merge", "refs/heads/fix/local-branch")
		stdout.Reset()
		stderr.Reset()
		err = runDevboxGitHub(t.Context(), cmd, socket, "example/project", []string{
			"pr", "create", "--title", "Fix pushed", "--body", "Details", "--base", "main",
		})
		require.NoError(t, err, stderr.String())
		assert.Contains(t, stdout.String(), "https://github.com/example/project/pull/77")
		mu.Lock()
		assert.Equal(t, "fix/local-branch", createdHead)
		mu.Unlock()

		// A branch with pushRemote pointing at a fork must be rejected even when origin matches.
		gitfixture.Run(t, sameRepo.Dir, "remote", "add", "fork", "https://github.com/contributor/project.git")
		gitfixture.Run(t, sameRepo.Dir, "config", "branch.fix/local-branch.pushRemote", "fork")
		mu.Lock()
		before := len(graphqlRequests)
		mu.Unlock()
		stdout.Reset()
		stderr.Reset()
		err = runDevboxGitHub(t.Context(), cmd, socket, "example/project", []string{
			"pr", "create", "--title", "Fix pushRemote fork", "--body", "Details", "--base", "main",
		})
		require.ErrorContains(t, err, "cross-repository")
		mu.Lock()
		assert.Len(t, graphqlRequests, before, "fork pushRemote must be rejected before calling GitHub")
		mu.Unlock()

		forkRepo := gitfixture.NewRepository(t, false)
		gitfixture.Run(t, forkRepo.Dir, "remote", "add", "origin", "https://github.com/contributor/project.git")
		gitfixture.Run(t, forkRepo.Dir, "checkout", "-b", "fix/from-fork")
		t.Chdir(forkRepo.Dir)

		mu.Lock()
		before = len(graphqlRequests)
		mu.Unlock()
		stdout.Reset()
		stderr.Reset()
		err = runDevboxGitHub(t.Context(), cmd, socket, "example/project", []string{
			"pr", "create", "--title", "Fix from fork", "--body", "Details", "--base", "main",
		})
		require.ErrorContains(t, err, "cross-repository")
		mu.Lock()
		assert.Len(t, graphqlRequests, before, "fork remote must be rejected before calling GitHub")
		mu.Unlock()
	})
}
