package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAPIVerbScopesPaths(t *testing.T) {
	for _, tt := range []struct {
		name     string
		basePath string
		path     string
		want     string
	}{
		{name: "unprefixed", path: "/kata/daemons", want: "/api/v1/kata/daemons"},
		{name: "relative", path: "kata/daemons", want: "/api/v1/kata/daemons"},
		{name: "prefixed", path: "/api/v1/kata/daemons", want: "/api/v1/kata/daemons"},
		{
			name: "base path, query, and encoded owner", basePath: "/forge",
			path: "/host/gitlab.example.com/pulls/gl/Group%2FSubGroup/project/7?limit=3&search=one%20two",
			want: "/forge/api/v1/host/gitlab.example.com/pulls/gl/Group%2FSubGroup/project/7?limit=3&search=one+two",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, err := io.WriteString(w, r.RequestURI)
				assert.NoError(t, err)
			}))
			t.Cleanup(daemon.Close)
			configPath := archiveCLITestConfig(t, daemon.URL, tt.basePath, "")
			var stdout bytes.Buffer
			cmd := newRootCommand(cliOptions{Stdout: &stdout, Stderr: io.Discard})
			cmd.SetArgs([]string{"api", "--config", configPath, "GET", tt.path})

			require.NoError(t, cmd.Execute())
			assert.Equal(t, tt.want, stdout.String())
		})
	}
}

func TestSyncRejectsSlashOnlyServer(t *testing.T) {
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Failf(t, "unexpected local request", "%s", r.URL.Path)
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(daemon.Close)
	t.Setenv("KENN_FORGE_HOME", filepath.Dir(archiveCLITestConfig(t, daemon.URL, "", "local-token")))
	check := func(args ...string) {
		t.Helper()
		cmd := newRootCommand(cliOptions{Stdout: io.Discard, Stderr: io.Discard})
		cmd.SetArgs(args)
		assert.Error(t, cmd.ExecuteContext(t.Context()))
	}
	t.Setenv("KENN_FORGE_SERVER", "")
	check("--server", "/", "sync")
	t.Setenv("KENN_FORGE_SERVER", "/")
	check("sync")
}

func TestControlCommandsDiscoverLocalDaemon(t *testing.T) {
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer local-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		assert.Equal(t, "/forge/api/v1/pulls", r.URL.Path)
		_, err := io.WriteString(w, `[]`)
		assert.NoError(t, err)
	}))
	t.Cleanup(daemon.Close)
	configPath := archiveCLITestConfig(t, daemon.URL, "/forge/", "local-token")
	t.Setenv("KENN_FORGE_HOME", filepath.Dir(configPath))
	t.Setenv("KENN_FORGE_SERVER", "")

	run := func(args ...string) string {
		t.Helper()
		var stdout bytes.Buffer
		cmd := newRootCommand(cliOptions{Stdout: &stdout, Stderr: io.Discard})
		cmd.SetArgs(args)
		require.NoError(t, cmd.ExecuteContext(t.Context()))
		return stdout.String()
	}
	run("--server", daemon.URL, "pulls")
	run("pulls")
	assert.Contains(t, run("quickstart"), daemon.URL+"/forge/api/v1")
	t.Setenv("KENN_FORGE_SERVER", daemon.URL+"/forge/")
	assert.Contains(t, run("api", "GET", "/pulls", "--output", "yaml"), "[]")

	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Empty(t, r.Header.Get("Authorization"))
		assert.Equal(t, "/custom/api/v1/pulls", r.URL.Path)
		_, err := io.WriteString(w, `["remote"]`)
		assert.NoError(t, err)
	}))
	t.Cleanup(remote.Close)
	assert.JSONEq(t, `["remote"]`, run("--server", remote.URL+"/custom", "api", "GET", "/pulls"))

	private := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, password, ok := r.BasicAuth(); !ok || user != "me" || password != "pw" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `[]`)
	}))
	t.Cleanup(private.Close)
	run("--server", strings.Replace(private.URL, "://", "://me:pw@", 1), "pulls")
}
