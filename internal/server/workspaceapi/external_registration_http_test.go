package workspaceapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/projects"
	"go.kenn.io/forge/internal/ptyowner"
	"go.kenn.io/forge/internal/server/authapi"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"
)

const registrationURL = "/api/v1/external-agent-registrations"

func (f *externalSessionFixture) directRequest(t *testing.T, method, path string, body any, forwarded bool, headers ...map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	payload, err := json.Marshal(body)
	require.NoError(t, err)
	req := httptest.NewRequestWithContext(t.Context(), method, path, bytes.NewReader(payload))
	req.Host = "127.0.0.1:8080"
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer example")
	for _, extra := range headers {
		for key, value := range extra {
			req.Header.Set(key, value)
		}
	}
	if forwarded {
		req.Header.Set("X-Forwarded-For", "192.0.2.1")
	}
	res := httptest.NewRecorder()
	policy := authapi.NewDaemonRequestPolicy(authapi.DaemonAccessOptions{Token: "example"})
	policy.Admit(res, req, authapi.HostCheckOptions{Bind: config.HostKey{Host: "127.0.0.1", Port: "8080"}}, true)
	f.mux.ServeHTTP(res, req)
	return res
}

func TestExternalRegistrationHTTP(t *testing.T) {
	f := newExternalSessionFixture(t)
	cfg := f.handler.configSnapshot()
	cfg.AdoptExternalAgents = false
	f.handler.ApplyConfig(cfg)
	repo, err := f.database.GetActiveRepoByID(t.Context(), f.repoID)
	require.NoError(t, err)
	input := map[string]any{"agent": "claude", "session_id": "private-session", "repo": repo.Identity()}
	res := f.directRequest(t, http.MethodPost, registrationURL, input, false)
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	var receipt map[string]any
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &receipt))
	delete(receipt, "$schema")
	require.Len(t, receipt, 5)
	require.NotEmpty(t, receipt["id"])
	require.NotEmpty(t, receipt["registered_at"])
	require.Equal(t, "claude", receipt["agent"])
	repoNumber, _ := repo.Key.ID()
	require.Equal(t, map[string]any{"provider": "github", "platform_host": "github.com", "platform_repo_id": float64(repoNumber)}, receipt["repo"])
	require.Equal(t, "unknown", receipt["observation"])
	require.NotContains(t, res.Body.String(), "private-session")
	require.JSONEq(t, res.Body.String(), f.directRequest(t, http.MethodPost, registrationURL, input, false).Body.String())
	require.Equal(t, http.StatusForbidden, f.directRequest(t, http.MethodGet, registrationURL, nil, true).Code)
	hook := map[string]any{"session_id": "private-session", "cwd": f.worktree, "hook_event_name": "UserPromptSubmit"}
	list := func() string {
		res := f.directRequest(t, http.MethodGet, registrationURL, nil, false)
		require.Equal(t, http.StatusOK, res.Code, res.Body.String())
		require.NotContains(t, res.Body.String(), "private-session")
		require.NotContains(t, res.Body.String(), f.worktree)
		return res.Body.String()
	}
	const hookURL = "/api/v1/agent-hooks/claude"
	require.Equal(t, http.StatusOK, f.directRequest(t, http.MethodPost, hookURL, hook, true).Code)
	require.Contains(t, list(), "unknown")
	require.Equal(t, http.StatusOK, f.directRequest(t, http.MethodPost, hookURL, hook, false).Code)
	require.Contains(t, list(), "observed")
	hook["hook_event_name"] = "SessionEnd"
	require.Equal(t, http.StatusOK, f.directRequest(t, http.MethodPost, hookURL, hook, false).Code)
	require.Contains(t, list(), "ended")
	id := receipt["id"].(string)
	require.Equal(t, http.StatusForbidden, f.directRequest(t, http.MethodDelete, registrationURL+"/"+id, nil, true).Code)
	require.Equal(t, http.StatusForbidden, f.directRequest(t, http.MethodPost, registrationURL, input, true).Code)
	for range 2 {
		require.Equal(t, http.StatusNoContent, f.directRequest(t, http.MethodDelete, registrationURL+"/"+id, nil, false).Code)
	}
	var empty struct {
		Registrations []any `json:"registrations"`
	}
	require.NoError(t, json.Unmarshal([]byte(list()), &empty))
	require.NotNil(t, empty.Registrations)
	require.Empty(t, empty.Registrations)
}

func TestExternalRegistrationIdentity(t *testing.T) {
	f := newExternalSessionFixture(t)
	ctx := t.Context()
	repo, err := f.database.GetActiveRepoByID(ctx, f.repoID)
	require.NoError(t, err)
	post := func(session string, identity platform.RepositoryIdentity) *httptest.ResponseRecorder {
		return f.directRequest(t, http.MethodPost, registrationURL, map[string]any{"agent": "claude", "session_id": session, "repo": identity}, false)
	}
	other := db.RepoIdentity{Platform: "github", PlatformHost: "second.example", Owner: "acme", Name: "widget", Key: repo.Key}
	require.Equal(t, http.StatusNotFound, post("same", other.ProviderIdentity()).Code)
	_, err = reposeed.Seed(ctx, f.database, other)
	require.NoError(t, err)
	hook := map[string]any{"session_id": "same", "cwd": f.worktree, "hook_event_name": "UserPromptSubmit"}
	require.Equal(t, http.StatusOK, f.directRequest(t, http.MethodPost, "/api/v1/agent-hooks/claude", hook, false).Code)
	require.Equal(t, http.StatusConflict, post("same", other.ProviderIdentity()).Code)
	require.Equal(t, http.StatusOK, post("same", repo.Identity()).Code)
	require.Equal(t, http.StatusConflict, post("same", other.ProviderIdentity()).Code)
	require.Equal(t, http.StatusBadRequest, post("bad\nsession", repo.Identity()).Code)
	f.hook(t, "claude", "untrusted", "SessionStart", nil)
	require.Equal(t, http.StatusConflict, post("untrusted", repo.Identity()).Code)
	f.hook(t, "claude", "thread", "SessionStart", map[string]string{"X-Kenn-Forge-T3code-Thread": "t3-thread"})
	require.Equal(t, http.StatusConflict, post("thread", repo.Identity()).Code)
	for _, provider := range []string{"github", "gitlab", "gitea", "forgejo", "bitbucket", "bitbucket-cloud"} {
		identity := db.RepoIdentity{Platform: strings.TrimSuffix(provider, "-cloud"), PlatformHost: provider + ".example", Owner: "acme", Name: "widget", Key: platform.RepositoryIDKey(1)}
		if provider == "bitbucket-cloud" {
			identity.PlatformHost = "bitbucket.org"
			identity.Key = platform.RepositoryUUIDKey(uuid.MustParse("11111111-1111-4111-8111-111111111111"))
		}
		_, err = reposeed.Seed(ctx, f.database, identity)
		require.NoError(t, err)
		res := post(provider, identity.ProviderIdentity())
		require.Equal(t, http.StatusOK, res.Code, res.Body.String())
		var receipt struct {
			Repo platform.RepositoryIdentity `json:"repo"`
		}
		require.NoError(t, json.Unmarshal(res.Body.Bytes(), &receipt))
		require.Equal(t, identity.ProviderIdentity(), receipt.Repo)
	}
	// Reusing the route must not move an existing observation.
	_, err = reposeed.Seed(ctx, f.database, db.RepoIdentity{Platform: "github", PlatformHost: "github.com", Owner: "acme", Name: "widget", Key: platform.RepositoryIDKey(88)})
	require.NoError(t, err)
	list := f.directRequest(t, http.MethodGet, registrationURL, nil, false)
	require.Equal(t, http.StatusOK, list.Code)
	var observed struct {
		Registrations []struct {
			Repo        *platform.RepositoryIdentity `json:"repo"`
			Observation string                       `json:"observation"`
		} `json:"registrations"`
	}
	require.NoError(t, json.Unmarshal(list.Body.Bytes(), &observed))
	require.Len(t, observed.Registrations, 7)
	require.Nil(t, observed.Registrations[0].Repo)
	require.Equal(t, "stale", observed.Registrations[0].Observation)
}

func TestExternalRegistrationRacesAdoption(t *testing.T) {
	f := newExternalSessionFixture(t)
	ctx := t.Context()
	repo, err := f.database.GetActiveRepoByID(ctx, f.repoID)
	require.NoError(t, err)
	hook := map[string]any{"session_id": "racing", "cwd": f.worktree, "hook_event_name": "UserPromptSubmit"}
	require.Equal(t, http.StatusOK, f.directRequest(t, http.MethodPost, "/api/v1/agent-hooks/claude", hook, false).Code)
	candidate, err := f.database.GetExternalAgentSession(ctx, "claude", "racing")
	require.NoError(t, err)
	require.NotNil(t, candidate)
	f.openPull(t, "feature/login", f.head)
	done := make(chan error, 1)
	go func() { done <- f.handler.adoptExternalSession(ctx, candidate, nil) }()
	input := map[string]any{"agent": "claude", "session_id": "racing", "repo": repo.Identity()}
	post := f.directRequest(t, http.MethodPost, registrationURL, input, false)
	require.NoError(t, <-done)
	if post.Code == http.StatusOK {
		rows, err := f.database.ListWorkspaces(ctx)
		require.NoError(t, err)
		require.Empty(t, rows)
		var receipt struct {
			ID string `json:"id"`
		}
		require.NoError(t, json.Unmarshal(post.Body.Bytes(), &receipt))
		require.Equal(t, http.StatusNoContent, f.directRequest(t, http.MethodDelete, registrationURL+"/"+receipt.ID, nil, false).Code)
		f.pass(t)
	} else {
		require.Equal(t, http.StatusConflict, post.Code, post.Body.String())
	}
	_, rows := f.adopted(t)
	require.Len(t, rows, 1)
	require.Equal(t, http.StatusConflict, f.directRequest(t, http.MethodPost, registrationURL, input, false).Code)
}

func TestExternalRegistrationUnavailableCheckout(t *testing.T) {
	f := newExternalSessionFixture(t)
	gone := filepath.Join(f.worktree, "gone")
	origin, err := f.handler.externalOrigin(t.Context(), gone)
	require.NoError(t, err)
	require.Nil(t, origin)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = f.handler.externalOrigin(ctx, f.worktree)
	require.ErrorIs(t, err, context.Canceled)
}

func TestExternalRegistrationDoesNotFollowMovedOrigin(t *testing.T) {
	f := newExternalSessionFixture(t)
	ctx := t.Context()
	repo, err := f.database.GetActiveRepoByID(ctx, f.repoID)
	require.NoError(t, err)
	other := db.RepoIdentity{Platform: "github", PlatformHost: "second.example", Owner: "acme", Name: "widget", Key: repo.Key}
	_, err = reposeed.Seed(ctx, f.database, other)
	require.NoError(t, err)
	cfg := f.handler.configSnapshot()
	cfg.KnownPlatformHosts = append(cfg.KnownPlatformHosts, projects.KnownPlatformHost{Platform: "github", Host: "second.example"})
	f.handler.ApplyConfig(cfg)
	hook := map[string]any{"session_id": "native", "cwd": f.worktree, "hook_event_name": "UserPromptSubmit"}
	require.Equal(t, http.StatusOK, f.directRequest(t, http.MethodPost, "/api/v1/agent-hooks/claude", hook, false).Code)
	gitfixture.Run(t, f.worktree, "remote", "set-url", "origin", "git@second.example:acme/widget.git")
	// A stale event cannot be retargeted just because its old path now matches.
	input := map[string]any{"agent": "claude", "session_id": "native", "repo": other.ProviderIdentity()}
	require.Equal(t, http.StatusConflict, f.directRequest(t, http.MethodPost, registrationURL, input, false).Code)
	hook["transcript_path"] = f.transcript
	require.Equal(t, http.StatusOK, f.directRequest(t, http.MethodPost, "/api/v1/agent-hooks/claude", hook, false, runningAgentHeaders()).Code)
	require.Equal(t, http.StatusOK, f.directRequest(t, http.MethodPost, registrationURL, input, false).Code)
	gitfixture.Run(t, f.worktree, "remote", "set-url", "origin", "git@github.com:acme/widget.git")
	require.Contains(t, f.directRequest(t, http.MethodGet, registrationURL, nil, false).Body.String(), "stale")
	f.openPull(t, "feature/login", f.head)
	f.pass(t)
	ws, err := f.database.ListWorkspaces(ctx)
	require.NoError(t, err)
	require.Empty(t, ws)
	// The original host gets a distinct session with the same native ID.
	// It has no conversation of its own until its first prompt.
	delete(hook, "transcript_path")
	hook["hook_event_name"] = "SessionStart"
	require.Equal(t, http.StatusOK, f.directRequest(t, http.MethodPost, "/api/v1/agent-hooks/claude", hook, false).Code)
	f.pass(t)
	ws, err = f.database.ListWorkspaces(ctx)
	require.NoError(t, err)
	require.Empty(t, ws)
	hook["hook_event_name"] = "UserPromptSubmit"
	require.Equal(t, http.StatusOK, f.directRequest(t, http.MethodPost, "/api/v1/agent-hooks/claude", hook, false).Code)
	f.pass(t)
	created, chats := f.adopted(t)
	require.Equal(t, f.repoID, created.RepoID)
	require.Len(t, chats, 1)
}

func TestExternalRegistrationLocalOnly(t *testing.T) {
	f := newExternalSessionFixture(t)
	response := httptest.NewRecorder()
	f.mux.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, registrationURL, nil))
	require.Equal(t, http.StatusForbidden, response.Code)
	worker := http.NewServeMux()
	f.handler.RegisterExecution(humago.NewWithPrefix(worker, "/api/v1", huma.DefaultConfig("worker", "1")))
	response = httptest.NewRecorder()
	worker.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, registrationURL, nil))
	require.Equal(t, http.StatusNotFound, response.Code)
}

func TestExternalRegistrationRefusesStoredConversations(t *testing.T) {
	f := newExternalSessionFixture(t)
	ctx := t.Context()
	repo, err := f.database.GetActiveRepoByID(ctx, f.repoID)
	require.NoError(t, err)
	require.NoError(t, f.database.InsertWorkspace(ctx, &db.Workspace{ID: "existing", RepoID: f.repoID, Platform: "github", PlatformHost: "github.com", RepoOwner: "acme", RepoName: "widget", ItemType: db.WorkspaceItemTypeAdHoc, ItemKey: "feature", Status: "ready", WorktreePath: f.worktree}))
	require.NoError(t, f.database.UpsertWorkspaceRuntimeSession(ctx, &db.WorkspaceRuntimeSession{WorkspaceID: "existing", SessionKey: "owned", TargetKey: "claude-chat", Label: "Claude", Kind: "acp", Scope: "session", DisplayRegion: "workflow", CreatedAt: time.Now().UTC()}))
	_, err = f.database.RecordWorkspaceRuntimeConversation(ctx, "owned", "claude", "native")
	require.NoError(t, err)
	input := map[string]any{"agent": "claude", "session_id": "native", "repo": repo.Identity()}
	res := f.directRequest(t, http.MethodPost, registrationURL, input, false)
	require.Equal(t, http.StatusConflict, res.Code, res.Body.String())
	paths, err := ptyowner.NewSessionPaths(f.acpSessionsDir, "owned")
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(paths.Dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(paths.Dir, "session.json"), []byte(`{"SessionID":"imported","LoadSession":true,"Import":true}`), 0o600))
	input["session_id"] = "imported"
	res = f.directRequest(t, http.MethodPost, registrationURL, input, false)
	require.Equal(t, http.StatusConflict, res.Code, res.Body.String())
}

func TestExternalRegistrationPrecedesT3Inventory(t *testing.T) {
	f := newT3InventoryFixture(t)
	ctx := t.Context()
	repo, err := f.database.GetActiveRepoByID(ctx, f.repoID)
	require.NoError(t, err)
	r, err := f.database.RegisterExternalAgent(ctx, "claude", "native", repo.Identity())
	require.NoError(t, err)
	api := externalSessionFixture{mux: f.mux}
	hook := map[string]any{"session_id": "native", "cwd": f.worktree, "hook_event_name": "UserPromptSubmit"}
	response := api.directRequest(t, http.MethodPost, "/api/v1/agent-hooks/claude", hook, false, map[string]string{"X-Kenn-Forge-T3code-Thread": inventoryThreadID})
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	f.openPull(t, "feature/login", f.head)
	f.setThread(f.worktree, nil)
	f.pass(t)
	require.Empty(t, f.sessions(t))
	other := gitfixture.NewRepository(t, false)
	gitfixture.Run(t, other.Dir, "remote", "add", "origin", "git@github.com:acme/other.git")
	_, err = reposeed.Seed(ctx, f.database, db.GitHubRepoIdentity("github.com", "acme", "other"))
	require.NoError(t, err)
	hook["cwd"] = other.Dir
	response = api.directRequest(t, http.MethodPost, "/api/v1/agent-hooks/claude", hook, false)
	require.Equal(t, http.StatusOK, response.Code)
	f.pass(t)
	require.Empty(t, f.sessions(t))
	require.NoError(t, f.database.DeleteExternalAgentRegistration(ctx, r.ID))
	f.pass(t)
	require.Len(t, f.sessions(t), 1)
}

func TestExternalRegistrationT3Evidence(t *testing.T) {
	f := newExternalSessionFixture(t)
	ctx := t.Context()
	repo, err := f.database.GetActiveRepoByID(ctx, f.repoID)
	require.NoError(t, err)
	post := func(session string, status int) ExternalAgentRegistrationResponse {
		t.Helper()
		res := f.directRequest(t, http.MethodPost, registrationURL, map[string]any{
			"agent": "claude", "session_id": session, "repo": repo.Identity(),
		}, false)
		require.Equal(t, status, res.Code, res.Body.String())
		var receipt ExternalAgentRegistrationResponse
		if status == http.StatusOK {
			require.NoError(t, json.Unmarshal(res.Body.Bytes(), &receipt))
		}
		return receipt
	}
	report := func(session, event, thread string) {
		t.Helper()
		res := f.directRequest(t, http.MethodPost, "/api/v1/agent-hooks/claude", map[string]any{
			"session_id": session, "cwd": f.worktree, "hook_event_name": event,
		}, false, map[string]string{"X-Kenn-Forge-T3code-Thread": thread})
		require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	}
	report("prior", "SessionStart", "already-linked")
	post("prior", http.StatusConflict)
	receipt := post("native", http.StatusOK)
	require.Equal(t, "unknown", receipt.Observation)
	check := func(state string) {
		t.Helper()
		res := f.directRequest(t, http.MethodGet, registrationURL, nil, false)
		require.Equal(t, http.StatusOK, res.Code)
		var out ExternalAgentRegistrationsResponse
		require.NoError(t, json.Unmarshal(res.Body.Bytes(), &out))
		require.Len(t, out.Registrations, 1)
		receipt.Observation = state
		require.Equal(t, receipt, out.Registrations[0])
		if state == "stale" {
			post("native", http.StatusConflict)
		} else {
			require.Equal(t, receipt, post("native", http.StatusOK))
		}
	}
	report("native", "UserPromptSubmit", "new-link")
	check("observed")
	report("native", "SessionEnd", "")
	check("ended")
	gitfixture.Run(t, f.worktree, "remote", "remove", "origin")
	check("stale")
	gitfixture.Run(t, f.worktree, "remote", "add", "origin", "git@github.com:acme/widget.git")
	check("ended")
	// A runtime actually owning the thread is a conflict even when it
	// has not yet learned its agent's native conversation ID.
	require.NoError(t, f.database.InsertWorkspace(ctx, &db.Workspace{
		ID: "existing", RepoID: f.repoID, Platform: "github", PlatformHost: "github.com", RepoOwner: "acme", RepoName: "widget",
		ItemType: db.WorkspaceItemTypeAdHoc, ItemKey: "feature", Status: "ready", WorktreePath: f.worktree,
	}))
	require.NoError(t, f.database.UpsertWorkspaceRuntimeSession(ctx, &db.WorkspaceRuntimeSession{
		WorkspaceID: "existing", SessionKey: "held", TargetKey: "t3code", Label: "T3 Code", Kind: "t3code", Scope: "session",
		T3CodeThreadID: "new-link", T3CodeEnvironmentID: "env-test", CreatedAt: time.Now().UTC(),
	}))
	check("stale")
	require.NoError(t, f.database.DeleteWorkspaceRuntimeSession(ctx, "existing", "held"))
	check("ended")
	require.NoError(t, f.database.UpsertWorkspaceRuntimeSession(ctx, &db.WorkspaceRuntimeSession{
		WorkspaceID: "existing", SessionKey: "terminal", TargetKey: "claude", Label: "Claude", Kind: "agent",
		Scope: "session", DisplayRegion: "terminal", CreatedAt: time.Now().UTC(),
	}))
	_, err = f.database.RecordWorkspaceRuntimeConversation(ctx, "terminal", "claude", "native")
	require.NoError(t, err)
	check("stale")
	require.NoError(t, f.database.DeleteWorkspaceRuntimeSession(ctx, "existing", "terminal"))
	check("ended")
	require.Equal(t, http.StatusNoContent, f.directRequest(t, http.MethodDelete, registrationURL+"/"+receipt.ID, nil, false).Code)
	post("native", http.StatusConflict)

}
