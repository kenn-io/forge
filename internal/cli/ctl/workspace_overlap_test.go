package ctl

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v4"
)

const (
	overlapHead = "0123456789abcdef0123456789abcdef01234567"
	overlapRepo = `{"provider":"github","platform_host":"git.example.test","platform_repo_id":7}`
)

func overlapFixture(id, paths string) string {
	return fmt.Sprintf(`{"id":%q,"repo":%s,"status":"ready","item_type":"issue","worktree_path":"/secret","git_head_ref":"recorded","changes":{"observed_at":"2026-01-01T00:00:00Z","head":%q,"branch":"topic","paths":%s}}`, id, overlapRepo, overlapHead, paths)
}

func runOverlap(t *testing.T, first, second string, args ...string) (map[string]any, []string, error) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	var calls []string
	cmd := newCommand(commandDeps{
		Stdout: &stdout, Stderr: &stderr, Request: func(_ context.Context, _ cliConfig, method, target string, _ []string) ([]byte, error) {
			calls = append(calls, method+" "+strings.TrimPrefix(target, "https://forge.test"))
			if len(calls) == 1 {
				return []byte(first), nil
			}
			switch second {
			case "offline":
				return nil, apiStatusError{Status: "503 Service Unavailable", Body: []byte("secret")}
			case "timeout":
				return nil, context.DeadlineExceeded
			}
			return []byte(second), nil
		},
	})
	cmd.SetArgs(append([]string{"--server", "https://forge.test", "workspaces", "overlap"}, args...))
	err := cmd.ExecuteContext(t.Context())
	for _, s := range []string{"secret", "recorded", "unrelated.go"} {
		assert.NotContains(t, stdout.String()+stderr.String(), s)
	}
	var result map[string]any
	if err != nil {
		assert.Empty(t, stdout.String())
		return nil, calls, err
	}
	if args[len(args)-1] == "yaml" {
		require.NoError(t, yaml.Unmarshal(stdout.Bytes(), &result))
	} else {
		require.NoError(t, json.Unmarshal(stdout.Bytes(), &result))
	}
	return result, calls, nil
}

func TestWorkspaceOverlap(t *testing.T) {
	for _, format := range []string{"json", "yaml", "jsonl"} {
		t.Run(format, func(t *testing.T) {
			assert := assert.New(t)
			report, calls, err := runOverlap(t, overlapFixture("a", `["a.go","unrelated.go"]`), overlapFixture("b", `["a.go","b,c.go"," b.go"]`), "a", "b", "--path", "b,c.go", "--path", " b.go", "--path", "b,c.go", "--output", format)
			require.NoError(t, err)
			assert.Equal([]string{"GET /api/v1/workspaces/a?changes=true", "GET /api/v1/workspaces/b?changes=true"}, calls)
			assert.Equal("same_name", report["branch"])
			assert.Equal("same", report["repository"])
			assert.Equal([]any{"a.go"}, report["observed_overlap"])
			assert.Equal([]any{" b.go", "b,c.go"}, report["planned_overlap"])
			candidate := report["candidate"].(map[string]any)
			assert.Equal("topic", candidate["branch"])
			assert.Equal("a", candidate["id"])
			assert.Equal("git.example.test", candidate["repo"].(map[string]any)["platform_host"])
			assert.Equal(overlapHead, candidate["head"])
			assert.Contains(candidate, "observed_at")
			assert.Contains(candidate, "repo")
		})
	}
}

func TestWorkspaceOverlapBase(t *testing.T) {
	assert := assert.New(t)
	withBase := func(s string) string {
		return strings.Replace(s, `"paths":`, `"base":"`+overlapHead+`","committed_paths":["old","moved"],"paths":`, 1)
	}
	a, b := overlapFixture("a", `[]`), overlapFixture("b", `["dirty"]`)
	report, calls, err := runOverlap(t, withBase(a), withBase(b), "a", "b", "--base", overlapHead, "--path", "moved")
	require.NoError(t, err)
	assert.Equal("since_base", report["scope"])
	assert.Contains(calls[1], "?changes=true&changes_base="+overlapHead)
	assert.Equal([]any{"moved"}, report["planned_overlap"])
	assert.Equal([]any{"moved", "old"}, report["observed_overlap"])
	report, _, err = runOverlap(t, withBase(a), b, "a", "b", "--base", overlapHead, "--path", "dirty")
	require.NoError(t, err)
	assert.NotContains(report, "observed_overlap")
	assert.Equal([]any{"dirty"}, report["planned_overlap"])
	assert.Equal("base_unavailable", report["peer"].(map[string]any)["base_reason"])
	mismatched := strings.Replace(withBase(b), `"base":"`+overlapHead, `"base":"`+strings.Repeat("a", 40), 1)
	report, _, err = runOverlap(t, withBase(a), mismatched, "a", "b", "--base", overlapHead, "--path", "moved")
	require.NoError(t, err)
	assert.NotContains(report, "planned_overlap")
	assert.NotContains(report, "observed_overlap")
}

func TestWorkspaceOverlapIdentity(t *testing.T) {
	const cloud = `{"provider":"bitbucket","platform_host":"bitbucket.org","bitbucket_repository_uuid":"550e8400-e29b-41d4-a716-446655440000"}`
	for _, tc := range []struct{ name, first, second, want string }{
		{"route renamed", overlapRepo, strings.Replace(overlapRepo, "{", `{"name":"new",`, 1), "same"},
		{"different host", overlapRepo, strings.Replace(overlapRepo, "git.", "other.", 1), "different_repository"},
		{"different provider", overlapRepo, strings.Replace(overlapRepo, "github", "gitlab", 1), "different_repository"},
		{"route reused", overlapRepo, strings.Replace(overlapRepo, "7", "8", 1), "different_repository"},
		{"bitbucket cloud", cloud, cloud, "same"},
		{"bitbucket cloud fork", cloud, strings.Replace(cloud, "550e", "551e", 1), "different_repository"},
		{"conflicting keys", cloud, strings.Replace(cloud, "{", `{"platform_repo_id":7,`, 1), "unknown"},
		{"unverified", "{}", "{}", "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := strings.Replace(overlapFixture("a", `["a"]`), overlapRepo, tc.first, 1)
			b := strings.Replace(overlapFixture("b", `["a"]`), overlapRepo, tc.second, 1)
			report, _, err := runOverlap(t, a, b, "a", "b", "--path", "a")
			require.NoError(t, err)
			assert := assert.New(t)
			assert.Equal(tc.want, report["repository"])
			if tc.want != "same" {
				assert.Equal("unknown", report["branch"])
				assert.NotContains(report, "observed_overlap")
				assert.NotContains(report, "planned_overlap")
			} else {
				assert.Equal("same_name", report["branch"])
				assert.Equal([]any{"a"}, report["observed_overlap"])
			}
		})
	}
}

func TestWorkspaceOverlapUnknown(t *testing.T) {
	assert := assert.New(t)
	a, b := overlapFixture("a", `[]`), overlapFixture("b", `["b"]`)
	for _, unavailable := range []string{
		fmt.Sprintf(`{"id":"a","repo":%s}`, overlapRepo),
		strings.Replace(a, "observed_at", "missing", 1),
		strings.Replace(a, overlapHead, "", 1),
		strings.Replace(a, `"paths":[]`, `"reason":"not_ready"`, 1),
	} {
		report, _, err := runOverlap(t, unavailable, b, "a", "b", "--path", "b")
		require.NoError(t, err)
		assert.Equal("unknown", report["branch"])
		assert.NotContains(report, "observed_overlap")
		assert.Contains(report["candidate"], "reason")
		assert.Equal([]any{"b"}, report["planned_overlap"])
	}
	for i, unknownBranch := range []string{
		strings.Replace(a, `"branch":"topic",`, "", 1),
		strings.Replace(a, `"issue"`, `"pull_request","mr_head_repo_kind":"fork"`, 1),
		strings.Replace(a, `"issue"`, `"pull_request"`, 1),
	} {
		report, _, err := runOverlap(t, unknownBranch, b, "a", "b", "--path", "b")
		require.NoError(t, err)
		assert.Equal("unknown", report["branch"])
		assert.Equal([]any{}, report["observed_overlap"])
		if i == 0 {
			assert.True(report["candidate"].(map[string]any)["detached"].(bool))
		}
		assert.Equal([]any{"b"}, report["planned_overlap"])
	}
	for _, failure := range []string{"offline", "timeout", "{secret", a} {
		_, calls, err := runOverlap(t, a, failure, "a", "b")
		require.Error(t, err)
		assert.ErrorContains(err, "peer")
		assert.NotContains(err.Error(), "secret")
		assert.Len(calls, 2)
	}
}

func TestWorkspaceOverlapTargets(t *testing.T) {
	assert := assert.New(t)
	first, second := strings.Repeat("1", 32), strings.Repeat("2", 32)
	for _, args := range [][]string{
		{"a", "a"},
		{"..", "b"},
		{"a", "."},
		{"bad/a", "bad/b"},
		{first + "/a", "b"},
		{first + "/a", first + "/a"},
		{"a", "b", "--base", "main"},
		{"a", "b", "--base", ""},
		{"a", "b", "--path", "/absolute"},
		{"a", "b", "--path", "."},
		{"a", "b", "--path", "a/../b"},
		{"a", "b", "--path", "a//b"},
		{"a", "b", "--path", "a\x00b"},
	} {
		_, calls, err := runOverlap(t, "", "", args...)
		require.Error(t, err)
		assert.Empty(calls)
	}
	a := overlapFixture("a", "[]")
	report, calls, err := runOverlap(t, a, a, first+"/a", second+"/a")
	require.NoError(t, err)
	assert.Equal([]string{"GET /api/v1/fleet/hosts/" + first + "/workspaces/a?changes=true", "GET /api/v1/fleet/hosts/" + second + "/workspaces/a?changes=true"}, calls)
	assert.Equal([]any{}, report["observed_overlap"])
	assert.NotContains(report, "planned_overlap")
}

func TestWorkspaceOverlapHTTP(t *testing.T) {
	assert := assert.New(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(http.MethodGet, r.Method)
		switch r.URL.RequestURI() {
		case "/api/v1/workspaces":
			_, _ = w.Write([]byte(`{"workspaces":[]}`))
		case "/api/v1/workspaces/a":
			_, _ = w.Write([]byte(`{"id":"a"}`))
		case "/api/v1/workspaces/a?changes=true":
			_, _ = w.Write([]byte(overlapFixture("a", `[]`)))
		case "/api/v1/workspaces/b?changes=true":
			_, _ = w.Write([]byte(overlapFixture("b", `["dir/name"]`)))
		default:
			http.Error(w, "private failure", http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	run := func(args ...string) (string, error) {
		var stdout, stderr bytes.Buffer
		cmd := newCommand(commandDeps{Stdout: &stdout, Stderr: &stderr})
		cmd.SetArgs(append([]string{"--server", srv.URL, "workspaces"}, args...))
		err := cmd.ExecuteContext(t.Context())
		assert.NotContains(stderr.String(), "private failure")
		return stdout.String(), err
	}
	body, err := run()
	require.NoError(t, err)
	assert.JSONEq(`{"workspaces":[]}`, body)
	body, err = run("get", "a")
	require.NoError(t, err)
	assert.JSONEq(`{"id":"a"}`, body)
	body, err = run("overlap", "a", "missing")
	assert.ErrorContains(err, "peer workspace unavailable (HTTP 404)")
	assert.Empty(body)
	body, err = run("overlap", "a", "b", "--path", "dir/name")
	require.NoError(t, err)
	var report map[string]any
	require.NoError(t, json.Unmarshal([]byte(body), &report))
	assert.Equal([]any{}, report["observed_overlap"])
	assert.Equal([]any{"dir/name"}, report["planned_overlap"])
}

func TestWorkspaceOverlapLocalProject(t *testing.T) {
	project := func(id string) string {
		return strings.Replace(overlapFixture(id, `["same"]`), `"repo":`+overlapRepo, `"repo":{},"project_id":"project"`, 1)
	}
	a, b := project("a"), project("b")
	first, second := strings.Repeat("a", 32), strings.Repeat("b", 32)
	assert := assert.New(t)
	report, _, err := runOverlap(t, a, b, first+"/a", first+"/b", "--path", "same")
	require.NoError(t, err)
	assert.Equal("same", report["repository"])
	assert.Equal([]any{"same"}, report["planned_overlap"])
	assert.Equal([]any{"same"}, report["observed_overlap"])
	report, _, err = runOverlap(t, a, b, first+"/a", second+"/b")
	require.NoError(t, err)
	assert.Equal("unknown", report["repository"])
	assert.NotContains(report, "observed_overlap")
	report, _, err = runOverlap(t, a, strings.Replace(b, "{}", overlapRepo, 1), "a", "b")
	require.NoError(t, err)
	assert.Equal("unknown", report["repository"])
}
