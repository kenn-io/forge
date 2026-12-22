package ctl

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v4"
)

const (
	overlapHead = "0123456789abcdef0123456789abcdef01234567"
	overlapRepo = `{"provider":"github","platform_host":"git.example.test","owner":"acme","name":"widget","platform_repo_id":7}`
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
				return nil, apiStatusError{Status: "503 Service Unavailable", Body: []byte("offline")}
			case "timeout":
				return nil, context.DeadlineExceeded
			}
			return []byte(second), nil
		},
	})
	cmd.SetArgs(append([]string{"--server", "https://forge.test", "workspaces", "overlap"}, args...))
	err := cmd.ExecuteContext(t.Context())
	for _, s := range []string{"/secret", "recorded", "unrelated.go"} {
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

func TestWorkspaceOverlapIdentity(t *testing.T) {
	const cloud = `{"provider":"bitbucket","platform_host":"bitbucket.org","bitbucket_repository_uuid":"550e8400-e29b-41d4-a716-446655440000"}`
	for _, tc := range []struct{ name, first, second, want string }{
		{"route renamed", overlapRepo, strings.Replace(overlapRepo, "widget", "gadget", 1), "same"},
		{"different host", overlapRepo, strings.Replace(overlapRepo, "git.", "other.", 1), "different_repository"},
		{"different provider", overlapRepo, strings.Replace(overlapRepo, "github", "gitlab", 1), "different_repository"},
		{"route reused", overlapRepo, strings.Replace(overlapRepo, "7", "8", 1), "different_repository"},
		{"bitbucket cloud", cloud, cloud, "same"},
		{"bitbucket cloud fork", cloud, strings.Replace(cloud, "550e", "551e", 1), "different_repository"},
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
				assert.NotContains(report, "observed_overlap")
				assert.NotContains(report, "planned_overlap")
			} else {
				assert.Equal([]any{"a"}, report["observed_overlap"])
			}
		})
	}
}

func TestWorkspaceOverlapUnavailable(t *testing.T) {
	assert := assert.New(t)
	a, b := overlapFixture("a", `["b"]`), overlapFixture("b", `["b"]`)
	unobserved := func(id, reason string) string {
		return fmt.Sprintf(`{"id":%q,"repo":%s,"changes":{"observed_at":"2026-01-01T00:00:00Z","reason":%q}}`, id, overlapRepo, reason)
	}
	report, _, err := runOverlap(t, unobserved("a", "not_ready"), b, "a", "b", "--path", "b")
	require.NoError(t, err)
	candidate := report["candidate"].(map[string]any)
	assert.Equal("not_ready", candidate["reason"])
	assert.NotContains(candidate, "detached")
	assert.NotContains(report, "observed_overlap")
	assert.Equal([]any{"b"}, report["planned_overlap"])

	// A daemon from before this command answers without an observation.
	for _, peer := range []string{unobserved("b", "unavailable"), fmt.Sprintf(`{"id":"b","repo":%s}`, overlapRepo)} {
		report, _, err = runOverlap(t, a, peer, "a", "b", "--path", "b")
		require.NoError(t, err)
		assert.Equal("unavailable", report["peer"].(map[string]any)["reason"])
		assert.NotContains(report, "observed_overlap")
		assert.NotContains(report, "planned_overlap")
	}

	report, _, err = runOverlap(t, strings.Replace(a, `"branch":"topic",`, "", 1), b, "a", "b")
	require.NoError(t, err)
	assert.Equal(true, report["candidate"].(map[string]any)["detached"])

	for _, failure := range []string{"offline", "timeout", "{"} {
		_, calls, err := runOverlap(t, a, failure, "a", "b")
		require.ErrorContains(t, err, "workspace b")
		assert.Len(calls, 2)
	}
}

func TestWorkspaceOverlapRejectsArguments(t *testing.T) {
	for _, args := range [][]string{
		{"a", "a"},
		{"a", "b", "--path", "/absolute"},
		{"a", "b", "--path", "."},
		{"a", "b", "--path", "a/../b"},
		{"a", "b", "--path", "a//b"},
	} {
		_, calls, err := runOverlap(t, "", "", args...)
		require.Error(t, err)
		assert.Empty(t, calls)
	}
}

func TestWorkspaceOverlapLocalProject(t *testing.T) {
	project := func(id, projectID string) string {
		return strings.Replace(overlapFixture(id, `["same"]`), `"repo":`+overlapRepo, fmt.Sprintf(`"repo":{},"project_id":%q`, projectID), 1)
	}
	assert := assert.New(t)
	report, _, err := runOverlap(t, project("a", "project"), project("b", "project"), "a", "b", "--path", "same")
	require.NoError(t, err)
	assert.Equal("same", report["repository"])
	assert.Equal([]any{"same"}, report["planned_overlap"])
	assert.Equal([]any{"same"}, report["observed_overlap"])
	report, _, err = runOverlap(t, project("a", "project"), project("b", "other"), "a", "b")
	require.NoError(t, err)
	assert.Equal("unknown", report["repository"])
	assert.NotContains(report, "observed_overlap")
}
