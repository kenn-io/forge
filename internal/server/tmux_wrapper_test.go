package server

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	serverfake "go.kenn.io/forge/internal/testutil/serverfake"

	shellquote "github.com/kballard/go-shellquote"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/apiclient"
	"go.kenn.io/forge/internal/apiclient/generated"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/federationauth"
	"go.kenn.io/forge/internal/gitclone"

	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/procutil"
	"go.kenn.io/forge/internal/providerplane"
	"go.kenn.io/forge/internal/server/routepolicy"
	"go.kenn.io/forge/internal/server/spokeapi"
	"go.kenn.io/forge/internal/server/workspaceapi"
	"go.kenn.io/forge/internal/testutil"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/platform"
)

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// writeTmuxRecorder creates an executable fake-tmux script at a
// fresh temp path. The script appends NUL-delimited argv to
// record. For has-session it emits tmux's "can't find session"
// stderr and exits 1 (so EnsureTmux's isTmuxSessionAbsent check
// sees the canonical signal and proceeds to new-session); all
// other invocations exit 0. Returns the script path and the record
// path.
func writeTmuxRecorder(t *testing.T) (script, record string) {
	t.Helper()
	dir := t.TempDir()
	record = filepath.Join(dir, "record")
	script = filepath.Join(dir, "fake-tmux")
	// Control paths are baked into the script and dynamic pane title /
	// output values are read from files derived from the record path:
	// tmux clients run with the non-secret allowlist environment, so
	// fixtures cannot smuggle state through custom env vars.
	body := "#!/bin/sh\n" +
		"TMUX_RECORD=" + shellquote.Join(record) + "\n" +
		`printf '%s\0' "$#" "$@" >> "$TMUX_RECORD"` + "\n" +
		`session_file="${TMUX_RECORD}.sessions"` + "\n" +
		`new_session=""` + "\n" +
		`prev=""` + "\n" +
		`for a in "$@"; do` + "\n" +
		`  if [ "$prev" = "-s" ]; then new_session="$a"; fi` + "\n" +
		`  if [ "$a" = "list-sessions" ]; then` + "\n" +
		`    [ -f "$session_file" ] && cat "$session_file"` + "\n" +
		`    exit 0` + "\n" +
		`  fi` + "\n" +
		`  if [ "$a" = "has-session" ]; then` + "\n" +
		`    echo "can't find session: sim" >&2` + "\n" +
		`    exit 1` + "\n" +
		`  fi` + "\n" +
		`  if [ "$a" = "display-message" ]; then` + "\n" +
		`    if [ -f "${TMUX_RECORD}.pane-title" ]; then` + "\n" +
		`      cat "${TMUX_RECORD}.pane-title"` + "\n" +
		`    else` + "\n" +
		`      printf '\n'` + "\n" +
		`    fi` + "\n" +
		`    exit 0` + "\n" +
		`  fi` + "\n" +
		`  if [ "$a" = "capture-pane" ]; then` + "\n" +
		`    if [ -f "${TMUX_RECORD}.pane-output" ]; then` + "\n" +
		`      cat "${TMUX_RECORD}.pane-output"` + "\n" +
		`    else` + "\n" +
		`      printf '\n'` + "\n" +
		`    fi` + "\n" +
		`    exit 0` + "\n" +
		`  fi` + "\n" +
		`  prev="$a"` + "\n" +
		"done\n" +
		`if [ -n "$new_session" ]; then printf '%s\n' "$new_session" >> "$session_file"; fi` + "\n" +
		"exit 0\n"
	require.NoError(t, os.WriteFile(script, []byte(body), 0o755))
	return script, record
}

// setTmuxRecorderPaneTitle sets the value the fake tmux returns for
// display-message pane-title probes.
func setTmuxRecorderPaneTitle(t *testing.T, record, title string) {
	t.Helper()
	require.NoError(t, os.WriteFile(
		record+".pane-title", []byte(title+"\n"), 0o644,
	))
}

// setTmuxRecorderPaneOutput sets the value the fake tmux returns for
// capture-pane probes.
func setTmuxRecorderPaneOutput(t *testing.T, record, output string) {
	t.Helper()
	require.NoError(t, os.WriteFile(
		record+".pane-output", []byte(output+"\n"), 0o644,
	))
}

func argAfter(argv []string, flag string) (string, bool) {
	for i, arg := range argv {
		if arg == flag && i+1 < len(argv) {
			return argv[i+1], true
		}
	}
	return "", false
}

// setupWrapperServer constructs a full server wired with a
// recording-script tmux command, a bare repo, and a seeded PR.
// Returns a generated API client pointed at the httptest server,
// the httptest baseURL (needed for WebSocket dialing), and the
// record-file path.
func setupWrapperServer(t *testing.T) (client *apiclient.Client, baseURL, record string) {
	t.Helper()
	script, record := writeTmuxRecorder(t)
	client, baseURL = setupWrapperServerWithScript(t, script)
	return client, baseURL, record
}

// setupWrapperServerWithScript is setupWrapperServer parameterized
// by the tmux-command path. Tests that want a non-default wrapper
// (e.g. one that fails has-session with a non-1 exit code) write
// their own script first and call this helper instead.
func setupWrapperServerWithScript(
	t *testing.T, script string,
) (client *apiclient.Client, baseURL string) {
	t.Helper()
	client, baseURL, _ = setupWrapperServerWithScriptAndDB(
		t, script,
	)
	return client, baseURL
}

func setupWrapperServerWithScriptAndDB(
	t *testing.T, script string,
) (client *apiclient.Client, baseURL string, database *db.DB) {
	t.Helper()
	client, baseURL, database, _ = setupWrapperServerWithScriptAndDBAndServer(
		t, script,
	)
	return client, baseURL, database
}

func setupWrapperServerWithScriptAndDBAndServer(
	t *testing.T, script string,
) (
	client *apiclient.Client,
	baseURL string,
	database *db.DB,
	srv *Server,
) {
	t.Helper()
	return setupWrapperServerWithOptions(t, script, ServerOptions{})
}

// workspaceRefreshClock is a workspace clock that a test can move past the
// enrichment TTL. Without it, a read refreshes terminal activity at most once
// every five seconds, so one slow tmux probe on a loaded runner can push new
// output past a test's wait.
type workspaceRefreshClock struct{ offset atomic.Int64 }

func (c *workspaceRefreshClock) now() time.Time {
	return time.Now().Add(time.Duration(c.offset.Load()))
}

// expire makes the next workspace read start a fresh terminal probe.
func (c *workspaceRefreshClock) expire() {
	c.offset.Add(int64(workspaceapi.EnrichmentTTL))
}

func setupWrapperServerWithOptions(
	t *testing.T, script string, options ServerOptions,
) (
	client *apiclient.Client,
	baseURL string,
	database *db.DB,
	srv *Server,
) {
	t.Helper()
	if testing.Short() {
		t.Skip("e2e tests skipped in short mode")
	}

	dir := t.TempDir()
	database = dbtest.Open(t)

	bareDir := filepath.Join(dir, "clones")
	require.NoError(t, os.MkdirAll(bareDir, 0o755))
	clones := gitclone.New(bareDir, nil)
	t.Cleanup(clones.Wait)
	bare, err := clones.ClonePathForContext(
		gitclone.WithRepositoryIdentity(t.Context(), platform.RepositoryIdentity{Key: platform.RepositoryIDKey(testutil.FixtureRepoID("acme", "widget"))}),
		"github", "github.com", "acme", "widget",
	)
	require.NoError(t, err)
	tmpWork := filepath.Join(dir, "work")
	gitfixture.Run(t, dir, "init", "--bare", "--initial-branch=main", bare)
	gitfixture.Run(t, dir, "clone", bare, tmpWork)
	gitfixture.Run(t, tmpWork, "config", "user.email", "test@test.com")
	gitfixture.Run(t, tmpWork, "config", "user.name", "Test")
	require.NoError(t, os.WriteFile(
		filepath.Join(tmpWork, "base.txt"),
		[]byte("base\n"), 0o644,
	))
	gitfixture.Run(t, tmpWork, "add", ".")
	gitfixture.Run(t, tmpWork, "commit", "-m", "base commit")
	gitfixture.Run(t, tmpWork, "push", "origin", "main")
	gitfixture.Run(t, tmpWork, "checkout", "-b", "feature")
	require.NoError(t, os.WriteFile(
		filepath.Join(tmpWork, "new.txt"),
		[]byte("new\n"), 0o644,
	))
	gitfixture.Run(t, tmpWork, "add", ".")
	gitfixture.Run(t, tmpWork, "commit", "-m", "feature commit")
	gitfixture.Run(t, tmpWork, "push", "origin", "feature")

	// Point bare origin at itself so EnsureClone fetch works.
	gitfixture.Run(t, bare, "remote", "add", "origin", bare)

	worktreeDir := filepath.Join(dir, "worktrees")

	repos := []ghclient.RepoRef{
		{Platform: "github", Owner: "acme", Name: "widget", PlatformHost: "github.com"},
	}
	mock := &serverfake.MockGH{}
	syncer := ghclient.NewSyncer(
		map[string]ghclient.Client{"github.com": mock},
		database, nil, repos, time.Minute, nil, nil,
	)
	t.Cleanup(syncer.Stop)

	cfg := &config.Config{
		Tmux: config.Tmux{
			Command: []string{script, "wrap"},
		},
	}
	options.Clones = clones
	options.WorktreeDir = worktreeDir
	srv = New(database, syncer, nil, "/", cfg, options)
	serverfake.SeedPR(t, database, "acme", "widget", 1)

	// Real listener — WebSocket Dial needs a real TCP endpoint.
	// The generated API client also points at this URL rather than
	// the in-process roundtripper used elsewhere, because we cannot
	// split HTTP and WebSocket transports per-request.
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- srv.Serve(ln)
	}()
	baseURL = "http://" + ln.Addr().String()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(
			context.WithoutCancel(t.Context()), 5*time.Second,
		)
		defer cancel()
		require.NoError(t, srv.Shutdown(ctx))
		select {
		case err := <-serveErr:
			require.ErrorIs(t, err, http.ErrServerClosed)
		case <-ctx.Done():
			require.FailNow(t, "workspace wrapper server did not stop")
		}
	})

	// Wrap the underlying TCP transport with the same Content-Type
	// shim setupTestClient uses — the server's CSRF check rejects
	// non-GET requests without Content-Type (e.g. DELETE with no
	// body) as 415 Unsupported Media Type. The shim runs in addition
	// to the normal transport, which still reaches the httptest
	// server over TCP so WebSocket upgrades continue to work.
	httpClient := &http.Client{
		Transport: serverfake.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.Method != http.MethodGet && req.Header.Get("Content-Type") == "" {
				req.Header.Set("Content-Type", "application/json")
			}
			return http.DefaultTransport.RoundTrip(req)
		}),
	}
	client, err = apiclient.NewWithHTTPClient(baseURL, httpClient)
	require.NoError(t, err)

	return client, baseURL, database, srv
}

func TestTmuxWrapperNewSession(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	acquireRootWorkspaceGitSlot(t)

	require := require.New(t)
	assert := assert.New(t)
	client, _, record := setupWrapperServer(t)

	createResp, err := client.HTTP.CreateWorkspaceWithResponse(t.Context(), &generated.CreateWorkspaceRequestOptions{Body: &generated.CreateWorkspaceInputBody{
		Provider:     "github",
		PlatformHost: "github.com",
		Owner:        "acme",
		Name:         "widget",
		MrNumber:     1,
	}})
	require.NoError(err)
	require.Equal(http.StatusAccepted, createResp.StatusCode)
	require.NotNil(createResp.JSON202)

	// Workspace setup runs asynchronously. Poll the record file
	// until the new-session invocation shows up within the setup budget.
	var argvs [][]string
	require.Eventually(
		func() bool {
			argvs = serverfake.ReadTmuxRecord(t, record)
			for _, argv := range argvs {
				if len(argv) >= 2 && argv[1] == "new-session" {
					return true
				}
			}
			return false
		},
		workspaceSetupWait, 50*time.Millisecond,
		"new-session argv not recorded",
	)

	var newSession []string
	for _, argv := range argvs {
		if len(argv) >= 2 && argv[1] == "new-session" {
			newSession = argv
			break
		}
	}

	// "wrap" prefix, then "new-session -d -s <id> -c <path> <handoff> ; <lifecycle options>"
	// where <handoff> is the /bin/sh env-file bootstrap that delivers
	// the credential-sanitized environment and login shell to the pane.
	require.GreaterOrEqual(len(newSession), 9)
	assert.Equal("wrap", newSession[0])
	assert.Equal("new-session", newSession[1])
	assert.Equal("-d", newSession[2])
	assert.Equal("-s", newSession[3])
	assert.NotEmpty(newSession[4])
	assert.Equal("-c", newSession[5])
	assert.NotEmpty(newSession[6])
	assert.Contains(newSession[7], "/bin/sh ")
	assert.Equal(";", newSession[8])
}

func TestWorkspaceResponseIncludesTmuxWorkingState(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	acquireRootWorkspaceGitSlot(t)
	require := require.New(t)
	assert := assert.New(t)
	client, _, record := setupWrapperServer(t)
	setTmuxRecorderPaneTitle(t, record, "⠴ t3code-b5014b03")
	setTmuxRecorderPaneOutput(t, record, "stable output")
	ctx := t.Context()

	createResp, err := client.HTTP.CreateWorkspaceWithResponse(ctx, &generated.CreateWorkspaceRequestOptions{Body: &generated.CreateWorkspaceInputBody{
		Provider:     "github",
		PlatformHost: "github.com",
		Owner:        "acme",
		Name:         "widget",
		MrNumber:     1,
	}})
	require.NoError(err)
	require.Equal(http.StatusAccepted, createResp.StatusCode)
	require.NotNil(createResp.JSON202)
	wsID := createResp.JSON202.ID

	waitForWorkspaceReady(t, ctx, client, wsID)

	// Failed activity enrichment waits for the next five-second refresh.
	// Allow that retry before declaring the fixture baseline unavailable.
	got := waitForWorkspaceActivity(t, client, ctx, wsID, func(activity workspaceActivityResponse) bool {
		return activity.TmuxPaneTitle != nil && activity.TmuxWorking
	})
	require.NotNil(got.TmuxPaneTitle)
	assert.Equal("⠴ t3code-b5014b03", *got.TmuxPaneTitle)
	assert.True(got.TmuxWorking)

	var listed struct {
		Workspaces []struct {
			ID            string  `json:"id"`
			TmuxPaneTitle *string `json:"tmux_pane_title"`
			TmuxWorking   bool    `json:"tmux_working"`
		} `json:"workspaces"`
	}
	listCtx, cancel := context.WithTimeout(ctx, workspaceActivityWait)
	defer cancel()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		listResp, listErr := client.HTTP.ListWorkspacesRaw(listCtx, client.Transport)
		require.NoError(listErr)
		listed.Workspaces = nil
		decodeErr := json.NewDecoder(listResp.Body).Decode(&listed)
		_ = listResp.Body.Close()
		require.Equal(http.StatusOK, listResp.StatusCode)
		require.NoError(decodeErr)
		if len(listed.Workspaces) == 1 &&
			listed.Workspaces[0].TmuxPaneTitle != nil &&
			listed.Workspaces[0].TmuxWorking {
			break
		}
		select {
		case <-listCtx.Done():
			require.NoError(listCtx.Err(), "listed workspace activity did not converge")
		case <-ticker.C:
		}
	}
	require.Len(listed.Workspaces, 1)
	assert.Equal(wsID, listed.Workspaces[0].ID)
	require.NotNil(listed.Workspaces[0].TmuxPaneTitle)
	assert.Equal("⠴ t3code-b5014b03", *listed.Workspaces[0].TmuxPaneTitle)
	assert.True(listed.Workspaces[0].TmuxWorking)
}

func TestFilteredActivityIncrementalPollRetainsWorkspaceSubject(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	acquireRootWorkspaceGitSlot(t)

	require := require.New(t)
	assert := assert.New(t)
	script, record := writeTmuxRecorder(t)
	setTmuxRecorderPaneOutput(t, record, "baseline output")
	clock := &workspaceRefreshClock{}
	client, _, database, srv := setupWrapperServerWithOptions(t, script, ServerOptions{WorkspaceNow: clock.now})
	srv.cfgMu.Lock()
	srv.cfg.Activity.UseWorkspaceActivityForRecency = true
	srv.cfgMu.Unlock()
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)

	repo, err := database.GetRepoByIdentity(ctx, serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)
	require.NotNil(repo)
	mr, err := database.GetMergeRequestByRepoIDAndNumber(ctx, repo.ID, 1)
	require.NoError(err)
	require.NotNil(mr)
	require.NoError(database.UpsertMREvents(ctx, []db.MREvent{{
		MergeRequestID: mr.ID,
		EventType:      "issue_comment",
		Author:         "search-reviewer",
		Body:           "matches only provider event fields",
		CreatedAt:      now,
		DedupeKey:      "searched-workspace-comment",
	}}))

	createResp, err := client.HTTP.CreateWorkspaceWithResponse(ctx, &generated.CreateWorkspaceRequestOptions{Body: &generated.CreateWorkspaceInputBody{
		Provider: "github", PlatformHost: "github.com",
		Owner: "acme", Name: "widget", MrNumber: 1,
	}})
	require.NoError(err)
	require.Equal(http.StatusAccepted, createResp.StatusCode)
	require.NotNil(createResp.JSON202)
	workspaceID := createResp.JSON202.ID
	waitForWorkspaceReady(t, ctx, client, workspaceID)

	waitForWorkspaceActivity(t, client, ctx, workspaceID, func(activity workspaceActivityResponse) bool {
		return activity.TmuxActivitySource == "none" && activity.TmuxLastOutputAt == nil
	})
	setTmuxRecorderPaneOutput(t, record, "changed output")

	search := "search-reviewer"
	since := now.Add(-time.Hour).Format(time.RFC3339)
	probe, err := client.HTTP.ListActivityWithResponse(ctx, &generated.ListActivityRequestOptions{Query: &generated.ListActivityQuery{Search: &search, Since: &since}})
	require.NoError(err)
	require.Equalf(http.StatusOK, probe.StatusCode, "activity response: %s", probe.Body)
	var initial *generated.ListActivityResp
	require.Eventually(func() bool {
		clock.expire()
		response, requestErr := client.HTTP.ListActivityWithResponse(ctx, &generated.ListActivityRequestOptions{Query: &generated.ListActivityQuery{Search: &search, Since: &since}})
		if requestErr != nil || response.JSON200 == nil || response.JSON200.WorkspaceActivity == nil {
			return false
		}
		initial = response
		return len(response.JSON200.WorkspaceActivity) == 1
	}, 8*time.Second, 100*time.Millisecond, "workspace activity did not observe changed tmux output")
	require.NotNil(initial)
	require.NotNil(initial.JSON200)
	require.NotNil(initial.JSON200.Items)
	require.Len(initial.JSON200.Items, 1)
	require.NotNil(initial.JSON200.WorkspaceActivity)
	require.Len(initial.JSON200.WorkspaceActivity, 1)
	initialWorkspace := initial.JSON200.WorkspaceActivity[0]
	assert.EqualValues(1, initialWorkspace.ItemNumber)
	require.NotNil(initialWorkspace.Workspace)
	assert.Equal(workspaceID, initialWorkspace.Workspace.ID)

	after := initial.JSON200.Items[0].Cursor
	incremental, err := client.HTTP.ListActivityWithResponse(ctx, &generated.ListActivityRequestOptions{Query: &generated.ListActivityQuery{Search: &search, Since: &since, After: &after}})
	require.NoError(err)
	require.Equal(http.StatusOK, incremental.StatusCode)
	require.NotNil(incremental.JSON200)
	require.NotNil(incremental.JSON200.Items)
	assert.Empty(incremental.JSON200.Items)
	require.NotNil(incremental.JSON200.WorkspaceActivity)
	require.Len(incremental.JSON200.WorkspaceActivity, 1)
	incrementalWorkspace := incremental.JSON200.WorkspaceActivity[0]
	assert.EqualValues(1, incrementalWorkspace.ItemNumber)
	require.NotNil(incrementalWorkspace.Workspace)
	assert.Equal(workspaceID, incrementalWorkspace.Workspace.ID)

	author := mr.Author
	authorInitial, err := client.HTTP.ListActivityWithResponse(ctx, &generated.ListActivityRequestOptions{Query: &generated.ListActivityQuery{Author: &author, Since: &since}})
	require.NoError(err)
	require.Equal(http.StatusOK, authorInitial.StatusCode)
	require.NotNil(authorInitial.JSON200)
	require.NotNil(authorInitial.JSON200.Items)
	require.NotEmpty(authorInitial.JSON200.Items)

	authorAfter := authorInitial.JSON200.Items[0].Cursor
	authorIncremental, err := client.HTTP.ListActivityWithResponse(ctx, &generated.ListActivityRequestOptions{Query: &generated.ListActivityQuery{Author: &author, Since: &since, After: &authorAfter}})
	require.NoError(err)
	require.Equal(http.StatusOK, authorIncremental.StatusCode)
	require.NotNil(authorIncremental.JSON200)
	require.NotNil(authorIncremental.JSON200.Items)
	assert.Empty(authorIncremental.JSON200.Items)
	require.NotNil(authorIncremental.JSON200.WorkspaceActivity)
	require.Len(authorIncremental.JSON200.WorkspaceActivity, 1)
	authorWorkspace := authorIncremental.JSON200.WorkspaceActivity[0]
	assert.EqualValues(1, authorWorkspace.ItemNumber)
	require.NotNil(authorWorkspace.Workspace)
	assert.Equal(workspaceID, authorWorkspace.Workspace.ID)
}

func TestWorkspaceActivitySearchFindsOlderSubjectsPastSafetyCap(t *testing.T) {
	for _, projection := range []generated.ListActivityQueryProjection{
		generated.ListActivityQueryProjectionFull, generated.ListActivityQueryProjectionCollapsed,
	} {
		t.Run(string(projection), func(t *testing.T) {
			serverfake.RunParallelServerTest(t)
			acquireRootWorkspaceGitSlot(t)

			require := require.New(t)
			assert := assert.New(t)
			script, record := writeTmuxRecorder(t)
			setTmuxRecorderPaneOutput(t, record, "baseline output")
			clock := &workspaceRefreshClock{}
			client, _, database, srv := setupWrapperServerWithOptions(t, script, ServerOptions{WorkspaceNow: clock.now})
			const safetyCap = 5
			srv.activityapi.SafetyCap = safetyCap
			srv.cfgMu.Lock()
			srv.cfg.Activity.UseWorkspaceActivityForRecency = true
			srv.cfgMu.Unlock()
			ctx := t.Context()
			now := time.Now().UTC().Truncate(time.Second)

			repo, err := database.GetRepoByIdentity(ctx, serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget"))
			require.NoError(err)
			require.NotNil(repo)
			mr, err := database.GetMergeRequestByRepoIDAndNumber(ctx, repo.ID, 1)
			require.NoError(err)
			require.NotNil(mr)
			require.NoError(database.UpsertMREvents(ctx, []db.MREvent{{
				MergeRequestID: mr.ID, EventType: "issue_comment", Author: "search-reviewer",
				Body: "matches only provider event fields", CreatedAt: now, DedupeKey: "older-workspace-comment",
			}}))
			createResp, err := client.HTTP.CreateWorkspaceWithResponse(ctx, &generated.CreateWorkspaceRequestOptions{Body: &generated.CreateWorkspaceInputBody{
				Provider: "github", PlatformHost: "github.com",
				Owner: "acme", Name: "widget", MrNumber: 1,
			}})
			require.NoError(err)
			require.Equal(http.StatusAccepted, createResp.StatusCode)
			require.NotNil(createResp.JSON202)
			waitForWorkspaceReady(t, ctx, client, createResp.JSON202.ID)
			waitForWorkspaceActivity(t, client, ctx, createResp.JSON202.ID, func(activity workspaceActivityResponse) bool {
				return activity.TmuxActivitySource == "none" && activity.TmuxLastOutputAt == nil
			})

			setTmuxRecorderPaneOutput(t, record, "changed output")
			clock.expire()
			waitForWorkspaceActivity(t, client, ctx, createResp.JSON202.ID, func(activity workspaceActivityResponse) bool {
				return activity.TmuxLastOutputAt != nil
			})

			// More newer matching subjects, each with a newer matching event,
			// than the safety cap reads, so only the SQL search reaches PR 1.
			newer := now.Add(time.Minute)
			_, err = database.WriteDB().ExecContext(ctx, `
				WITH RECURSIVE n(i) AS (VALUES (1) UNION ALL SELECT i + 1 FROM n WHERE i < ?)
				INSERT INTO forge_merge_requests (
					repo_id, platform_id, number, url, title, author, state,
					created_at, updated_at, last_activity_at
				)
				SELECT ?, i + 100000, i + 100, 'https://github.com/acme/widget/pull/' || (i + 100),
				       'search-reviewer parent ' || i, 'testuser', 'open', ?, ?, ?
				FROM n`, safetyCap+1, repo.ID, newer, newer, newer)
			require.NoError(err)
			_, err = database.WriteDB().ExecContext(ctx, `
				INSERT INTO forge_mr_events (merge_request_id, repo_id, event_type, author, body, created_at, dedupe_key)
				SELECT id, repo_id, 'issue_comment', 'search-reviewer', 'newer match', ?, 'newer-' || id
				FROM forge_merge_requests WHERE number > 100`, newer)
			require.NoError(err)

			search := "search-reviewer"
			since := now.Add(-time.Hour).Format(time.RFC3339)
			limit := int64(1)
			var cursor *string
			for page := range 2 {
				response, err := client.HTTP.ListActivityWithResponse(ctx, &generated.ListActivityRequestOptions{Query: &generated.ListActivityQuery{
					Search: &search, Since: &since, Limit: &limit, Projection: &projection, SubjectBefore: cursor,
				}})
				require.NoError(err)
				require.NotNil(response.JSON200)
				require.NotNil(response.JSON200.NextSubjectCursor, "page %d", page)
				assert.Len(response.JSON200.ItemActivity, 1, "page %d keeps its cursor limit", page)
				require.Len(response.JSON200.WorkspaceActivity, 1, "page %d", page)
				assert.EqualValues(1, response.JSON200.WorkspaceActivity[0].ItemNumber)
				cursor = response.JSON200.NextSubjectCursor
			}
		})
	}
}

func TestActivityAuthorsIncludeWorkspaceOnlySubject(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	acquireRootWorkspaceGitSlot(t)

	require := require.New(t)
	assert := assert.New(t)
	script, record := writeTmuxRecorder(t)
	setTmuxRecorderPaneOutput(t, record, "baseline output")
	clock := &workspaceRefreshClock{}
	client, _, database, srv := setupWrapperServerWithOptions(t, script, ServerOptions{WorkspaceNow: clock.now})
	srv.cfgMu.Lock()
	srv.cfg.Activity.UseWorkspaceActivityForRecency = true
	srv.cfgMu.Unlock()
	ctx := t.Context()

	repo, err := database.GetRepoByIdentity(
		ctx, serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget"),
	)
	require.NoError(err)
	require.NotNil(repo)
	mr, err := database.GetMergeRequestByRepoIDAndNumber(ctx, repo.ID, 1)
	require.NoError(err)
	require.NotNil(mr)

	mr.Author = "{one}"
	_, err = database.WriteDB().ExecContext(ctx, "UPDATE forge_merge_requests SET author = ? WHERE id = ?", mr.Author, mr.ID)
	require.NoError(err)
	_, err = database.WriteDB().ExecContext(ctx, "INSERT INTO forge_bitbucket_names(uuid, name) VALUES (?, ?)", mr.Author, "Cat Ruiz")
	require.NoError(err)

	createResp, err := client.HTTP.CreateWorkspaceWithResponse(ctx, &generated.CreateWorkspaceRequestOptions{Body: &generated.CreateWorkspaceInputBody{
		Provider: "github", PlatformHost: "github.com",
		Owner: "acme", Name: "widget", MrNumber: 1,
	}})
	require.NoError(err)
	require.Equal(http.StatusAccepted, createResp.StatusCode)
	require.NotNil(createResp.JSON202)
	waitForWorkspaceReady(t, ctx, client, createResp.JSON202.ID)

	waitForWorkspaceActivity(t, client, ctx, createResp.JSON202.ID, func(activity workspaceActivityResponse) bool {
		return activity.TmuxActivitySource == "none" && activity.TmuxLastOutputAt == nil
	})
	// Provider activity is seeded at CreatedAt. Start at the next whole second
	// to exclude it using the same precision as terminal activity timestamps.
	since := mr.CreatedAt.Add(time.Second).Format(time.RFC3339)
	setTmuxRecorderPaneOutput(t, record, "workspace-only activity")

	params := &generated.ListActivityAuthorsQuery{Since: &since}
	var response *generated.ListActivityAuthorsResp
	require.Eventually(func() bool {
		clock.expire()
		got, requestErr := client.HTTP.ListActivityAuthorsWithResponse(ctx, &generated.ListActivityAuthorsRequestOptions{Query: params})
		if requestErr != nil || got.JSON200 == nil || got.JSON200.Authors == nil {
			return false
		}
		response = got
		for _, author := range got.JSON200.Authors {
			if strings.EqualFold(author, mr.Author) {
				return true
			}
		}
		return false
	}, 8*time.Second, 100*time.Millisecond, "workspace-only author was not listed")
	require.NotNil(response)
	require.NotNil(response.JSON200)
	require.NotNil(response.JSON200.Authors)
	assert.Equal([]string{mr.Author}, response.JSON200.Authors)
	assert.Equal("Cat Ruiz", response.JSON200.DisplayNames[mr.Author])

	missingRepo := "github|github.com/acme/missing"
	params.Repo = &missingRepo
	scoped, err := client.HTTP.ListActivityAuthorsWithResponse(ctx, &generated.ListActivityAuthorsRequestOptions{Query: params})
	require.NoError(err)
	require.Equal(http.StatusOK, scoped.StatusCode)
	require.NotNil(scoped.JSON200)
	require.NotNil(scoped.JSON200.Authors)
	assert.Empty(scoped.JSON200.Authors)

	future := time.Now().UTC().Add(time.Hour).Format(time.RFC3339Nano)
	params.Repo = nil
	params.Since = &future
	outOfRange, err := client.HTTP.ListActivityAuthorsWithResponse(ctx, &generated.ListActivityAuthorsRequestOptions{Query: params})
	require.NoError(err)
	require.Equal(http.StatusOK, outOfRange.StatusCode)
	require.NotNil(outOfRange.JSON200)
	require.NotNil(outOfRange.JSON200.Authors)
	assert.Empty(outOfRange.JSON200.Authors)
}

func TestFederatedActivityIncludesNodeWorkspaceOnlySubject(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	acquireRootWorkspaceGitSlot(t)

	require := require.New(t)
	script, record := writeTmuxRecorder(t)
	setTmuxRecorderPaneOutput(t, record, "baseline output")
	clock := &workspaceRefreshClock{}
	client, _, database, srv := setupWrapperServerWithOptions(t, script, ServerOptions{WorkspaceNow: clock.now})
	srv.cfgMu.Lock()
	srv.cfg.Fleet.Enabled = true
	srv.cfgMu.Unlock()

	repo, err := database.GetRepoByIdentity(
		t.Context(), serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget"),
	)
	require.NoError(err)
	require.NotNil(repo)
	mr, err := database.GetMergeRequestByRepoIDAndNumber(t.Context(), repo.ID, 1)
	require.NoError(err)
	require.NotNil(mr)

	createResp, err := client.HTTP.CreateWorkspaceWithResponse(t.Context(), &generated.CreateWorkspaceRequestOptions{Body: &generated.CreateWorkspaceInputBody{
		Provider: "github", PlatformHost: "github.com",
		Owner: "acme", Name: "widget", MrNumber: 1,
	}})
	require.NoError(err)
	require.Equal(http.StatusAccepted, createResp.StatusCode)
	require.NotNil(createResp.JSON202)
	waitForWorkspaceReady(t, t.Context(), client, createResp.JSON202.ID)
	waitForWorkspaceActivity(t, client, t.Context(), createResp.JSON202.ID, func(activity workspaceActivityResponse) bool {
		return activity.TmuxActivitySource == "none" && activity.TmuxLastOutputAt == nil
	})

	// hubAuthor is the author the hub reports for the workspace's pull request.
	// Empty means a hub that cannot answer the workspace state query.
	var hubAuthor atomic.Pointer[string]
	hubAuthor.Store(new(mr.Author))
	providerClient := providerPlaneClientFunc(func(
		_ context.Context, scope federationauth.Scope, request *http.Request,
	) (*http.Response, error) {
		require.Equal(federationauth.ScopeProviderRead, scope)
		body := `{"items":[],"item_activity":[],"workspace_activity":[],"use_workspace_activity_for_recency":true}`
		switch request.URL.Path {
		case "/api/v1/activity/authors":
			body = `{"authors":["hub author"],"use_workspace_activity_for_recency":true}`
		case "/api/v1/federation/provider/workspace-state/query":
			author := *hubAuthor.Load()
			if author == "" {
				return nil, providerplane.ErrHubUnavailable
			}
			var query generated.FederationWorkspaceProviderStateRequest
			require.NoError(json.NewDecoder(request.Body).Decode(&query))
			require.Len(query.Workspaces, 1)
			body = `{"workspaces":[{"id":"` + query.Workspaces[0].ID + `","item_author":"` + author + `"}]}`
			if author == "{one}" {
				body = `{"workspaces":[{"id":"` + query.Workspaces[0].ID + `","item_author":"{one}","item_author_display_name":"Lee Chen"}]}`
			}
		default:
			require.Equal("/api/v1/activity", request.URL.Path)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(body)),
		}, nil
	})
	srv.providerSource = &spokeapi.HubProviderSource{Client: providerClient}
	srv.providerProxy = routepolicy.NewProviderProxy(providerClient, t.Context())
	srv.providerRouteSpoke = true

	// Provider activity is seeded at CreatedAt. Start at the next whole second
	// to exclude it using the same precision as terminal activity timestamps.
	since := mr.CreatedAt.Add(time.Second).Format(time.RFC3339)
	setTmuxRecorderPaneOutput(t, record, "workspace-only activity")
	var response *generated.ListActivityResp
	require.Eventually(func() bool {
		clock.expire()
		got, requestErr := client.HTTP.ListActivityWithResponse(t.Context(), &generated.ListActivityRequestOptions{Query: &generated.ListActivityQuery{Since: &since}})
		if requestErr != nil || got.JSON200 == nil || got.JSON200.WorkspaceActivity == nil {
			return false
		}
		response = got
		return len(got.JSON200.WorkspaceActivity) == 1
	}, 8*time.Second, 100*time.Millisecond)
	require.NotNil(response)
	require.Len(response.JSON200.WorkspaceActivity, 1)
	require.Equal(createResp.JSON202.ID, response.JSON200.WorkspaceActivity[0].Workspace.ID)
	for _, test := range []struct {
		name      string
		hubAuthor string
		expected  string
		names     map[string]string
	}{
		{"the hub's author replaces an outdated local copy", "lee", "lee", nil},
		{"the hub supplies a display name for an account ID", "{one}", "{one}", map[string]string{"{one}": "Lee Chen"}},
		{"a hub that cannot say keeps the local author", "", mr.Author, nil},
	} {
		hubAuthor.Store(&test.hubAuthor)
		authors, err := client.HTTP.ListActivityAuthorsWithResponse(t.Context(), &generated.ListActivityAuthorsRequestOptions{Query: &generated.ListActivityAuthorsQuery{Since: &since}})
		require.NoError(err)
		require.Equal(http.StatusOK, authors.StatusCode, test.name)
		require.NotNil(authors.JSON200)
		require.Equal([]string{"hub author", test.expected}, authors.JSON200.Authors, test.name)
		require.Equal(test.names, authors.JSON200.DisplayNames, test.name)
		if test.hubAuthor == "" {
			continue // Activity rows need the hub.
		}
		// The row shows the name while the author filter still matches the ID.
		rows, err := client.HTTP.ListActivityWithResponse(t.Context(), &generated.ListActivityRequestOptions{Query: &generated.ListActivityQuery{Since: &since, Author: &test.expected}})
		require.NoError(err)
		require.NotNil(rows.JSON200, test.name)
		require.Len(rows.JSON200.WorkspaceActivity, 1, test.name)
		require.Equal(new(cmp.Or(test.names[test.expected], test.expected)), rows.JSON200.WorkspaceActivity[0].ItemAuthor, test.name)
	}
}

func TestWorkspaceActivityNumberSearchIncludesEventlessSubject(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	acquireRootWorkspaceGitSlot(t)

	require := require.New(t)
	assert := assert.New(t)
	script, record := writeTmuxRecorder(t)
	setTmuxRecorderPaneOutput(t, record, "baseline output")
	clock := &workspaceRefreshClock{}
	client, _, database, srv := setupWrapperServerWithOptions(t, script, ServerOptions{WorkspaceNow: clock.now})
	srv.cfgMu.Lock()
	srv.cfg.Activity.UseWorkspaceActivityForRecency = true
	srv.cfgMu.Unlock()
	ctx := t.Context()

	repo, err := database.GetRepoByIdentity(
		ctx, serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget"),
	)
	require.NoError(err)
	require.NotNil(repo)
	mr, err := database.GetMergeRequestByRepoIDAndNumber(ctx, repo.ID, 1)
	require.NoError(err)
	require.NotNil(mr)
	mr.Title = "Unrelated title"
	_, err = database.UpsertMergeRequest(ctx, mr)
	require.NoError(err)

	createResp, err := client.HTTP.CreateWorkspaceWithResponse(ctx, &generated.CreateWorkspaceRequestOptions{Body: &generated.CreateWorkspaceInputBody{
		Provider: "github", PlatformHost: "github.com",
		Owner: "acme", Name: "widget", MrNumber: 1,
	}})
	require.NoError(err)
	require.Equal(http.StatusAccepted, createResp.StatusCode)
	require.NotNil(createResp.JSON202)
	workspaceID := createResp.JSON202.ID
	waitForWorkspaceReady(t, ctx, client, workspaceID)

	waitForWorkspaceActivity(t, client, ctx, workspaceID, func(activity workspaceActivityResponse) bool {
		return activity.TmuxActivitySource == "none" && activity.TmuxLastOutputAt == nil
	})
	// Provider activity is seeded at CreatedAt. Start at the next whole second
	// to exclude it using the same precision as terminal activity timestamps.
	since := mr.CreatedAt.Add(time.Second).Format(time.RFC3339)
	setTmuxRecorderPaneOutput(t, record, "changed output")

	for _, search := range []string{"1", "#1"} {
		var response *generated.ListActivityResp
		require.Eventually(func() bool {
			clock.expire()
			got, requestErr := client.HTTP.ListActivityWithResponse(ctx, &generated.ListActivityRequestOptions{Query: &generated.ListActivityQuery{Search: &search, Since: &since}})
			if requestErr != nil || got.JSON200 == nil || got.JSON200.WorkspaceActivity == nil {
				return false
			}
			response = got
			return len(got.JSON200.WorkspaceActivity) == 1
		}, 8*time.Second, 100*time.Millisecond, "workspace activity did not match %q", search)
		require.NotNil(response)
		require.NotNil(response.JSON200)
		require.NotNil(response.JSON200.Items)
		assert.Empty(response.JSON200.Items, "provider Activity must remain outside the window")
		require.NotNil(response.JSON200.WorkspaceActivity)
		require.Len(response.JSON200.WorkspaceActivity, 1)
		workspaceSubject := response.JSON200.WorkspaceActivity[0]
		assert.EqualValues(1, workspaceSubject.ItemNumber)
		assert.Equal("Unrelated title", workspaceSubject.ItemTitle)
		require.NotNil(workspaceSubject.Workspace)
		assert.Equal(workspaceID, workspaceSubject.Workspace.ID)
	}
}

const workspaceActivityWait = 10 * time.Second

type workspaceActivityResponse struct {
	TmuxPaneTitle      *string `json:"tmux_pane_title"`
	TmuxWorking        bool    `json:"tmux_working"`
	TmuxActivitySource string  `json:"tmux_activity_source"`
	TmuxLastOutputAt   *string `json:"tmux_last_output_at"`
}

func waitForWorkspaceActivity(
	t *testing.T, client *apiclient.Client, ctx context.Context, workspaceID string,
	matches func(workspaceActivityResponse) bool,
) workspaceActivityResponse {
	t.Helper()
	waitCtx, cancel := context.WithTimeout(ctx, workspaceActivityWait)
	defer cancel()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		activity := getRawWorkspaceActivity(t, client, waitCtx, workspaceID)
		if matches(activity) {
			return activity
		}
		select {
		case <-waitCtx.Done():
			require.NoError(t, waitCtx.Err(), "workspace activity did not converge: %+v", activity)
		case <-ticker.C:
		}
	}
}

func getRawWorkspaceActivity(
	t *testing.T,
	client *apiclient.Client,
	ctx context.Context,
	wsID string,
) workspaceActivityResponse {
	t.Helper()
	resp, err := client.HTTP.GetWorkspaceRaw(ctx, client.Transport, &generated.GetWorkspaceRequestOptions{PathParams: &generated.GetWorkspacePath{ID: wsID}})
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	var got workspaceActivityResponse
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&got))
	return got
}

func TestWorkspaceCreateFailureLogsAndPersistsAuditEvent(t *testing.T) { //nolint:paralleltest // swaps slog.Default to capture logs
	assert := assert.New(t)
	require := require.New(t)

	dir := t.TempDir()
	script := filepath.Join(dir, "fake-tmux")
	body := "#!/bin/sh\n" +
		`for a in "$@"; do` + "\n" +
		`  if [ "$a" = "has-session" ]; then` + "\n" +
		`    echo "can't find session: sim" >&2` + "\n" +
		`    exit 1` + "\n" +
		`  fi` + "\n" +
		`  if [ "$a" = "new-session" ]; then` + "\n" +
		`    echo "wrapper failed" >&2` + "\n" +
		`    exit 42` + "\n" +
		`  fi` + "\n" +
		"done\n" +
		"exit 0\n"
	require.NoError(os.WriteFile(script, []byte(body), 0o755))

	var logBuf lockedBuffer
	orig := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, nil)))
	t.Cleanup(func() { slog.SetDefault(orig) })

	client, _, database := setupWrapperServerWithScriptAndDB(
		t, script,
	)
	ctx := t.Context()

	createResp, err := client.HTTP.CreateWorkspaceWithResponse(ctx, &generated.CreateWorkspaceRequestOptions{Body: &generated.CreateWorkspaceInputBody{
		Provider:     "github",
		PlatformHost: "github.com",
		Owner:        "acme",
		Name:         "widget",
		MrNumber:     1,
	}})
	require.NoError(err)
	require.Equal(http.StatusAccepted, createResp.StatusCode)
	require.NotNil(createResp.JSON202)
	wsID := createResp.JSON202.ID

	failed := waitForWorkspaceStatus(t, ctx, client, wsID, "error")
	require.NotNil(failed.ErrorMessage)
	assert.Contains(*failed.ErrorMessage, "tmux new-session")
	assert.Contains(*failed.ErrorMessage, "wrapper failed")

	rows, err := database.ReadDB().QueryContext(ctx, `
		SELECT stage, outcome, message
		FROM forge_workspace_setup_events
		WHERE workspace_id = ?
		ORDER BY id`, wsID,
	)
	require.NoError(err)
	defer rows.Close()

	type auditEvent struct {
		stage   string
		outcome string
		message string
	}

	var events []auditEvent
	for rows.Next() {
		var ev auditEvent
		require.NoError(rows.Scan(&ev.stage, &ev.outcome, &ev.message))
		events = append(events, ev)
	}
	require.NoError(rows.Err())
	require.NotEmpty(events)
	last := events[len(events)-1]
	assert.Equal("tmux_session", last.stage)
	assert.Equal("failure", last.outcome)
	assert.Contains(last.message, "wrapper failed")

	logs := logBuf.String()
	assert.Contains(logs, "workspace setup failed")
	assert.Contains(logs, wsID)
	assert.Contains(logs, "tmux_session")
}

func TestWorkspaceShutdownCancellationPersistsFailureViaAPI(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	acquireRootWorkspaceGitSlot(t)

	assert := assert.New(t)
	require := require.New(t)

	dir := t.TempDir()
	record := filepath.Join(dir, "record")
	script := filepath.Join(dir, "fake-tmux")
	body := "#!/bin/sh\n" +
		"TMUX_RECORD=" + shellquote.Join(record) + "\n" +
		`printf '%s\0' "$#" "$@" >> "$TMUX_RECORD"` + "\n" +
		`for a in "$@"; do` + "\n" +
		`  if [ "$a" = "has-session" ]; then` + "\n" +
		`    echo "can't find session: sim" >&2` + "\n" +
		`    exit 1` + "\n" +
		`  fi` + "\n" +
		`  if [ "$a" = "new-session" ]; then` + "\n" +
		`    while :; do sleep 1; done` + "\n" +
		`  fi` + "\n" +
		"done\n" +
		"exit 0\n"
	require.NoError(os.WriteFile(script, []byte(body), 0o755))

	client, _, database, srv := setupWrapperServerWithScriptAndDBAndServer(
		t, script,
	)
	ctx := t.Context()

	createResp, err := client.HTTP.CreateWorkspaceWithResponse(ctx, &generated.CreateWorkspaceRequestOptions{Body: &generated.CreateWorkspaceInputBody{
		Provider:     "github",
		PlatformHost: "github.com",
		Owner:        "acme",
		Name:         "widget",
		MrNumber:     1,
	}})
	require.NoError(err)
	require.Equal(http.StatusAccepted, createResp.StatusCode)
	require.NotNil(createResp.JSON202)
	wsID := createResp.JSON202.ID

	require.Eventually(
		func() bool {
			argvs := serverfake.ReadTmuxRecord(t, record)
			for _, argv := range argvs {
				if len(argv) >= 2 && argv[1] == "new-session" {
					return true
				}
			}
			return false
		},
		workspaceSetupWait,
		50*time.Millisecond,
	)

	shutdownCtx, cancel := context.WithTimeout(
		t.Context(), 5*time.Second,
	)
	defer cancel()
	require.NoError(srv.Shutdown(shutdownCtx))

	restartSyncer := ghclient.NewSyncer(
		map[string]ghclient.Client{"github.com": &serverfake.MockGH{}},
		database, nil, serverfake.DefaultTestRepos, time.Minute, nil, nil,
	)
	t.Cleanup(restartSyncer.Stop)
	restarted := New(
		database, restartSyncer, nil, "/",
		nil, ServerOptions{WorktreeDir: filepath.Join(dir, "restart-worktrees")},
	)
	t.Cleanup(func() { serverfake.GracefulShutdown(t, restarted) })
	restartedClient := setupTestClient(t, restarted)

	getResp, err := restartedClient.HTTP.GetWorkspaceWithResponse(ctx, &generated.GetWorkspaceRequestOptions{PathParams: &generated.GetWorkspacePath{ID: wsID}})
	require.NoError(err)
	require.Equal(http.StatusOK, getResp.StatusCode)
	require.NotNil(getResp.JSON200)
	assert.Equal("error", getResp.JSON200.Status)
	require.NotNil(getResp.JSON200.ErrorMessage)
	assert.Contains(*getResp.JSON200.ErrorMessage, "tmux new-session")

	rows, err := database.ReadDB().QueryContext(ctx, `
		SELECT stage, outcome, message
		FROM forge_workspace_setup_events
		WHERE workspace_id = ?
		ORDER BY id`, wsID,
	)
	require.NoError(err)
	defer rows.Close()

	type auditEvent struct {
		stage   string
		outcome string
		message string
	}

	var events []auditEvent
	for rows.Next() {
		var ev auditEvent
		require.NoError(rows.Scan(&ev.stage, &ev.outcome, &ev.message))
		events = append(events, ev)
	}
	require.NoError(rows.Err())
	require.Len(events, 2)
	assert.Equal("setup", events[0].stage)
	assert.Equal("started", events[0].outcome)
	assert.Equal("tmux_session", events[1].stage)
	assert.Equal("failure", events[1].outcome)
	assert.Contains(events[1].message, "tmux new-session")
}

func TestWorkspaceSetupFailureRollbackCleansWorktreeViaAPI(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	acquireRootWorkspaceGitSlot(t)
	assert := assert.New(t)
	require := require.New(t)

	dir := t.TempDir()
	script := filepath.Join(dir, "fake-tmux")
	body := "#!/bin/sh\n" +
		`for a in "$@"; do` + "\n" +
		`  if [ "$a" = "has-session" ]; then` + "\n" +
		`    echo "can't find session: sim" >&2` + "\n" +
		`    exit 1` + "\n" +
		`  fi` + "\n" +
		`  if [ "$a" = "new-session" ]; then` + "\n" +
		`    echo "wrapper failed" >&2` + "\n" +
		`    exit 42` + "\n" +
		`  fi` + "\n" +
		"done\n" +
		"exit 0\n"
	require.NoError(os.WriteFile(script, []byte(body), 0o755))

	client, _, database, srv := setupWrapperServerWithScriptAndDBAndServer(
		t, script,
	)
	ctx := t.Context()
	clonePath, err := srv.clones.ClonePathForContext(
		gitclone.WithRepositoryIdentity(ctx, platform.RepositoryIdentity{Key: platform.RepositoryIDKey(testutil.FixtureRepoID("acme", "widget"))}),
		"github", "github.com", "acme", "widget",
	)
	require.NoError(err)
	featureSHA := gitfixture.SHA(t, clonePath, "refs/heads/feature")

	createResp, err := client.HTTP.CreateWorkspaceWithResponse(ctx, &generated.CreateWorkspaceRequestOptions{Body: &generated.CreateWorkspaceInputBody{
		Provider:     "github",
		PlatformHost: "github.com",
		Owner:        "acme",
		Name:         "widget",
		MrNumber:     1,
	}})
	require.NoError(err)
	require.Equal(http.StatusAccepted, createResp.StatusCode)
	require.NotNil(createResp.JSON202)
	wsID := createResp.JSON202.ID

	failed := waitForWorkspaceStatus(t, ctx, client, wsID, "error")
	require.NotNil(failed)
	assert.Equal(featureSHA, gitfixture.SHA(t, clonePath, "refs/heads/feature"))
	assert.Eventually(
		func() bool {
			_, err := os.Stat(failed.WorktreePath)
			return os.IsNotExist(err)
		},
		5*time.Second,
		50*time.Millisecond,
	)

	stored, err := database.GetWorkspace(ctx, wsID)
	require.NoError(err)
	require.NotNil(stored)
	assert.Equal("error", stored.Status)
	assert.Empty(stored.WorkspaceBranch)
}

func TestWorkspaceRetryWhileCreatingQueuesAndRunsAfterFailureViaAPI(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	acquireRootWorkspaceGitSlot(t)

	assert := assert.New(t)
	require := require.New(t)

	dir := t.TempDir()
	record := filepath.Join(dir, "record")
	release := filepath.Join(dir, "release-first")
	countFile := filepath.Join(dir, "new-session-count")
	script := filepath.Join(dir, "fake-tmux")
	body := "#!/bin/sh\n" +
		"TMUX_RECORD=" + shellquote.Join(record) + "\n" +
		"TMUX_RELEASE=" + shellquote.Join(release) + "\n" +
		"TMUX_COUNT=" + shellquote.Join(countFile) + "\n" +
		`printf '%s\0' "$#" "$@" >> "$TMUX_RECORD"` + "\n" +
		`for a in "$@"; do` + "\n" +
		`  if [ "$a" = "has-session" ]; then` + "\n" +
		`    echo "can't find session: sim" >&2` + "\n" +
		`    exit 1` + "\n" +
		`  fi` + "\n" +
		`  if [ "$a" = "new-session" ]; then` + "\n" +
		`    count=0` + "\n" +
		`    if [ -f "$TMUX_COUNT" ]; then count=$(cat "$TMUX_COUNT"); fi` + "\n" +
		`    count=$((count + 1))` + "\n" +
		`    printf '%s' "$count" > "$TMUX_COUNT"` + "\n" +
		`    if [ "$count" = "1" ]; then` + "\n" +
		`      while [ ! -f "$TMUX_RELEASE" ]; do sleep 0.05; done` + "\n" +
		`      echo "first setup failed" >&2` + "\n" +
		`      exit 42` + "\n" +
		`    fi` + "\n" +
		`  fi` + "\n" +
		"done\n" +
		"exit 0\n"
	require.NoError(os.WriteFile(script, []byte(body), 0o755))

	client, _, database := setupWrapperServerWithScriptAndDB(
		t, script,
	)
	ctx := t.Context()

	createResp, err := client.HTTP.CreateWorkspaceWithResponse(ctx, &generated.CreateWorkspaceRequestOptions{Body: &generated.CreateWorkspaceInputBody{
		Provider:     "github",
		PlatformHost: "github.com",
		Owner:        "acme",
		Name:         "widget",
		MrNumber:     1,
	}})
	require.NoError(err)
	require.Equal(http.StatusAccepted, createResp.StatusCode)
	require.NotNil(createResp.JSON202)
	wsID := createResp.JSON202.ID

	require.Eventually(
		func() bool {
			argvs := serverfake.ReadTmuxRecord(t, record)
			for _, argv := range argvs {
				if len(argv) >= 2 && argv[1] == "new-session" {
					return true
				}
			}
			return false
		},
		workspaceSetupWait,
		50*time.Millisecond,
	)

	// Recovery verifies the saved clone's provider identity. Keep its origin
	// canonical while directing fixture fetches to the local repository.
	clonePath := strings.TrimSpace(string(gitfixture.Run(t, createResp.JSON202.WorktreePath,
		"rev-parse", "--git-common-dir")))
	gitfixture.Run(t, clonePath, "config", "url."+clonePath+".insteadOf", "https://github.com/acme/widget.git")
	gitfixture.Run(t, clonePath, "remote", "set-url", "origin", "https://github.com/acme/widget.git")

	retryResp, err := client.HTTP.RetryWorkspaceWithResponse(ctx, &generated.RetryWorkspaceRequestOptions{PathParams: &generated.RetryWorkspacePath{ID: wsID}})
	require.NoError(err)
	require.Equal(http.StatusAccepted, retryResp.StatusCode)
	require.NotNil(retryResp.JSON202)
	assert.Equal("creating", retryResp.JSON202.Status)

	require.NoError(os.WriteFile(release, []byte("go\n"), 0o644))

	var ready *generated.WorkspaceResponse
	var pollErr error
	require.Eventually(
		func() bool {
			getResp, getErr := client.HTTP.GetWorkspaceWithResponse(ctx, &generated.GetWorkspaceRequestOptions{PathParams: &generated.GetWorkspacePath{ID: wsID}})
			if getErr != nil {
				pollErr = getErr
				return true
			}
			if getResp.StatusCode != http.StatusOK || getResp.JSON200 == nil {
				return false
			}
			if getResp.JSON200.Status != "ready" {
				return false
			}
			ready = getResp.JSON200
			return true
		},
		15*time.Second,
		50*time.Millisecond,
	)
	require.NoError(pollErr)
	require.NotNil(ready)
	assert.Nil(ready.ErrorMessage)

	argvs := serverfake.ReadTmuxRecord(t, record)
	var newSessionCount int
	for _, argv := range argvs {
		if len(argv) >= 2 && argv[1] == "new-session" {
			newSessionCount++
		}
	}
	assert.Equal(2, newSessionCount)

	events, err := database.ListWorkspaceSetupEvents(ctx, wsID)
	require.NoError(err)
	var retryEvents int
	for _, event := range events {
		if event.Stage == "setup" && event.Outcome == "retrying" {
			retryEvents++
		}
	}
	assert.Equal(1, retryEvents)
}

func TestWorkspaceShutdownCancellationDoesNotPersistAfterDeadlineBudgetExhausted(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	acquireRootWorkspaceGitSlot(t)

	assert := assert.New(t)
	require := require.New(t)

	dir := t.TempDir()
	record := filepath.Join(dir, "record")
	script := filepath.Join(dir, "fake-tmux")
	body := "#!/bin/sh\n" +
		"TMUX_RECORD=" + shellquote.Join(record) + "\n" +
		`printf '%s\0' "$#" "$@" >> "$TMUX_RECORD"` + "\n" +
		`for a in "$@"; do` + "\n" +
		`  if [ "$a" = "has-session" ]; then` + "\n" +
		`    echo "can't find session: sim" >&2` + "\n" +
		`    exit 1` + "\n" +
		`  fi` + "\n" +
		`  if [ "$a" = "new-session" ]; then` + "\n" +
		`    while :; do sleep 1; done` + "\n" +
		`  fi` + "\n" +
		"done\n" +
		"exit 0\n"
	require.NoError(os.WriteFile(script, []byte(body), 0o755))

	client, baseURL, database, srv := setupWrapperServerWithScriptAndDBAndServer(
		t, script,
	)

	createResp, err := client.HTTP.CreateWorkspaceWithResponse(t.Context(), &generated.CreateWorkspaceRequestOptions{Body: &generated.CreateWorkspaceInputBody{
		Provider:     "github",
		PlatformHost: "github.com",
		Owner:        "acme",
		Name:         "widget",
		MrNumber:     1,
	}})
	require.NoError(err)
	require.Equal(http.StatusAccepted, createResp.StatusCode)
	require.NotNil(createResp.JSON202)
	wsID := createResp.JSON202.ID

	require.Eventually(
		func() bool {
			argvs := serverfake.ReadTmuxRecord(t, record)
			for _, argv := range argvs {
				if len(argv) >= 2 && argv[1] == "new-session" {
					return true
				}
			}
			return false
		},
		workspaceSetupWait,
		50*time.Millisecond,
	)

	tx, err := database.WriteDB().BeginTx(t.Context(), nil)
	require.NoError(err)
	t.Cleanup(func() { _ = tx.Rollback() })

	origHandler := srv.handler
	blockStarted := make(chan struct{}, 1)
	blockRelease := make(chan struct{})
	srv.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/block" {
			select {
			case blockStarted <- struct{}{}:
			default:
			}
			<-blockRelease
			w.WriteHeader(http.StatusOK)
			return
		}
		origHandler.ServeHTTP(w, r)
	})

	blockErrCh := make(chan error, 1)
	go func() {
		resp, err := http.Get(baseURL + "/block")
		if err == nil && resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		blockErrCh <- err
	}()

	select {
	case <-blockStarted:
	case <-time.After(2 * time.Second):
		require.FailNow("blocking request never started")
	}

	// Release the request once the HTTP drain starts, so Shutdown reaches the workspace stop.
	srv.bgMu.Lock()
	httpSrv := srv.httpSrv
	srv.bgMu.Unlock()
	require.NotNil(httpSrv)
	var releaseOnce sync.Once
	httpSrv.RegisterOnShutdown(func() { releaseOnce.Do(func() { close(blockRelease) }) })

	shutdownCtx, cancel := context.WithTimeout( //nolint:kennlint // deadlinetest: the deadline is the expected result; the held setup transaction keeps Shutdown waiting until it fires
		t.Context(), 400*time.Millisecond,
	)
	defer cancel()
	err = srv.Shutdown(shutdownCtx)
	require.ErrorIs(err, context.DeadlineExceeded)

	require.NoError(tx.Rollback())

	require.NoError(<-blockErrCh)

	ws, err := database.GetWorkspace(t.Context(), wsID)
	require.NoError(err)
	require.NotNil(ws)
	assert.Equal("creating", ws.Status)
	assert.Nil(ws.ErrorMessage)

	events, err := database.ListWorkspaceSetupEvents(
		t.Context(), wsID,
	)
	require.NoError(err)
	require.Len(events, 1)
	assert.Equal("setup", events[0].Stage)
	assert.Equal("started", events[0].Outcome)

	longCtx, longCancel := context.WithTimeout(
		t.Context(), 2*time.Second,
	)
	defer longCancel()
	require.NoError(srv.Shutdown(longCtx))
}

func TestTmuxWrapperAttachSession(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	acquireRootWorkspaceGitSlot(t)

	require := require.New(t)
	assert := assert.New(t)
	client, baseURL, record := setupWrapperServer(t)
	ctx := t.Context()

	createResp, err := client.HTTP.CreateWorkspaceWithResponse(ctx, &generated.CreateWorkspaceRequestOptions{Body: &generated.CreateWorkspaceInputBody{
		Provider:     "github",
		PlatformHost: "github.com",
		Owner:        "acme",
		Name:         "widget",
		MrNumber:     1,
	}})
	require.NoError(err)
	require.Equal(http.StatusAccepted, createResp.StatusCode)
	require.NotNil(createResp.JSON202)
	wsID := createResp.JSON202.ID

	// Poll for status == "ready".
	waitForWorkspaceReady(t, ctx, client, wsID)

	// Connect to the WebSocket terminal endpoint using the
	// httptest baseURL (the generated client cannot upgrade to
	// WebSocket, so we dial directly with coder/websocket).
	wsURL := strings.Replace(baseURL, "http://", "ws://", 1) +
		"/ws/v1/workspaces/" + wsID + "/terminal"
	dialCtx, dialCancel := context.WithTimeout(
		ctx, 3*time.Second,
	)
	defer dialCancel()
	u, err := url.Parse(wsURL)
	require.NoError(err)
	conn, httpResp, err := websocket.Dial(
		dialCtx, u.String(), nil,
	)
	require.NoError(err)
	if httpResp != nil && httpResp.Body != nil {
		httpResp.Body.Close()
	}
	defer conn.Close(websocket.StatusNormalClosure, "done")

	// The recording script exits 0 immediately, so the PTY
	// closes and the handler sends an "exited" message. Read
	// until the connection closes or 3s elapses.
	readCtx, readCancel := context.WithTimeout(
		ctx, 3*time.Second,
	)
	defer readCancel()
	for {
		_, _, readErr := conn.Read(readCtx)
		if readErr != nil {
			break
		}
	}

	// The recorded argv should contain an attach-session invocation
	// with our "wrap" prefix.
	var attach []string
	for _, argv := range serverfake.ReadTmuxRecord(t, record) {
		if len(argv) >= 3 &&
			argv[1] == "-u" &&
			argv[2] == "attach-session" {
			attach = argv
			break
		}
	}
	require.NotNil(attach, "attach-session argv not recorded")
	require.Len(attach, 6)
	assert.Equal("wrap", attach[0])
	assert.Equal("-u", attach[1])
	assert.Equal("attach-session", attach[2])
	assert.Equal("-E", attach[3])
	assert.Equal("-t", attach[4])
	assert.NotEmpty(attach[5])
}

func TestTerminalRouteE2EPropagatesWorkspaceID(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	acquireRootWorkspaceGitSlot(t)
	assert := assert.New(t)
	_, baseURL, _ := setupWrapperServer(t)

	resp, err := http.Get(
		baseURL + "/api/v1/workspaces/not-present/terminal",
	)
	require.NoError(t, err)
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)

	assert.Equal(http.StatusNotFound, resp.StatusCode)
	assert.Contains(string(body), "workspace not found")
}

func TestWorkspaceSetupResourceExhaustionGetsHelpfulErrorViaAPI(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	acquireRootWorkspaceGitSlot(t)
	assert := assert.New(t)
	require := require.New(t)

	dir := t.TempDir()
	record := filepath.Join(dir, "record")
	script := filepath.Join(dir, "fake-tmux")
	body := "#!/bin/sh\n" +
		"TMUX_RECORD=" + shellquote.Join(record) + "\n" +
		`printf '%s\0' "$#" "$@" >> "$TMUX_RECORD"` + "\n" +
		`for a in "$@"; do` + "\n" +
		`  if [ "$a" = "new-session" ]; then` + "\n" +
		`    echo "fork/exec /opt/homebrew/bin/tmux: resource temporarily unavailable" >&2` + "\n" +
		`    exit 1` + "\n" +
		`  fi` + "\n" +
		`  if [ "$a" = "has-session" ]; then` + "\n" +
		`    echo "can't find session: sim" >&2` + "\n" +
		`    exit 1` + "\n" +
		`  fi` + "\n" +
		"done\n" +
		"exit 0\n"
	require.NoError(os.WriteFile(script, []byte(body), 0o755))

	client, _, _ := setupWrapperServerWithScriptAndDB(t, script)
	ctx := t.Context()

	createResp, err := client.HTTP.CreateWorkspaceWithResponse(ctx, &generated.CreateWorkspaceRequestOptions{Body: &generated.CreateWorkspaceInputBody{
		Provider:     "github",
		PlatformHost: "github.com",
		Owner:        "acme",
		Name:         "widget",
		MrNumber:     1,
	}})
	require.NoError(err)
	require.Equal(http.StatusAccepted, createResp.StatusCode)
	require.NotNil(createResp.JSON202)
	wsID := createResp.JSON202.ID

	failed := waitForWorkspaceStatus(t, ctx, client, wsID, "error")
	require.NotNil(failed)
	require.NotNil(failed.ErrorMessage)
	assert.Contains(*failed.ErrorMessage, "host process limit reached")
}

func TestWorkspaceListReturnsWhileSubprocessCapacityIsHeld(t *testing.T) { //nolint:paralleltest // swaps the procutil default limiter
	assert := assert.New(t)
	require := require.New(t)

	restoreLimiter := procutil.SetDefaultLimiterForTest(
		procutil.NewLimiterWithAcquireTimeout(1, time.Minute),
	)
	t.Cleanup(restoreLimiter)

	client, _, _ := setupWrapperServer(t)
	ctx := t.Context()

	createResp, err := client.HTTP.CreateWorkspaceWithResponse(ctx, &generated.CreateWorkspaceRequestOptions{Body: &generated.CreateWorkspaceInputBody{
		Provider:     "github",
		PlatformHost: "github.com",
		Owner:        "acme",
		Name:         "widget",
		MrNumber:     1,
	}})
	require.NoError(err)
	require.Equal(http.StatusAccepted, createResp.StatusCode)
	require.NotNil(createResp.JSON202)
	waitForWorkspaceReady(t, ctx, client, createResp.JSON202.ID)

	releaseHeld, err := procutil.TryAcquire(
		t.Context(), "test-held subprocess capacity",
	)
	require.NoError(err)
	defer releaseHeld()

	type listResult struct {
		resp *http.Response
		err  error
	}
	listDone := make(chan listResult, 1)
	go func() {
		resp, listErr := client.HTTP.ListWorkspacesRaw(ctx, client.Transport) //nolint:bodyclose // the receiver closes the body after reading listDone.
		listDone <- listResult{resp: resp, err: listErr}
	}()

	select {
	case got := <-listDone:
		require.NoError(got.err)
		defer got.resp.Body.Close()
		require.Equal(http.StatusOK, got.resp.StatusCode)

		var listed struct {
			Workspaces []struct {
				ID string `json:"id"`
			} `json:"workspaces"`
		}
		require.NoError(json.NewDecoder(got.resp.Body).Decode(&listed))
		require.Len(listed.Workspaces, 1)
		assert.Equal(createResp.JSON202.ID, listed.Workspaces[0].ID)
	case <-time.After(5 * time.Second):
		require.Fail("workspace list waited for subprocess capacity")
	}

	releaseHeld()
}

func TestWorkspaceSetupLimiterTimeoutSurfacesResourceExhaustionViaAPI(t *testing.T) { //nolint:paralleltest // swaps the procutil default limiter
	assert := assert.New(t)
	require := require.New(t)

	restoreLimiter := procutil.SetDefaultLimiterForTest(
		procutil.NewLimiterWithAcquireTimeout(1, 25*time.Millisecond), //nolint:kennlint // deadlinetest: the held process slot must expire to surface resource exhaustion
	)
	t.Cleanup(restoreLimiter)

	client, _, _ := setupWrapperServer(t)
	ctx := t.Context()

	releaseHeld, err := procutil.TryAcquire(
		t.Context(), "test-held subprocess capacity",
	)
	require.NoError(err)
	defer releaseHeld()

	createResp, err := client.HTTP.CreateWorkspaceWithResponse(ctx, &generated.CreateWorkspaceRequestOptions{Body: &generated.CreateWorkspaceInputBody{
		Provider:     "github",
		PlatformHost: "github.com",
		Owner:        "acme",
		Name:         "widget",
		MrNumber:     1,
	}})
	require.NoError(err)
	require.Equal(http.StatusAccepted, createResp.StatusCode)
	require.NotNil(createResp.JSON202)

	failed := waitForWorkspaceStatus(t, ctx, client, createResp.JSON202.ID, "error")
	require.NotNil(failed)
	require.NotNil(failed.ErrorMessage)
	assert.Contains(*failed.ErrorMessage, "host process limit reached")
	assert.Contains(*failed.ErrorMessage, "subprocess capacity")
}

// TestTmuxWrapperKillSession proves the configured tmux.command
// prefix reaches the kill-session exec issued by DELETE /workspaces/{id}.
// This complements TestTmuxWrapperNewSession and TestTmuxWrapperAttachSession —
// together they cover all three tmux verbs that cross the HTTP boundary.
func TestTmuxWrapperKillSession(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	acquireRootWorkspaceGitSlot(t)

	require := require.New(t)
	assert := assert.New(t)
	client, _, record := setupWrapperServer(t)
	ctx := t.Context()

	createResp, err := client.HTTP.CreateWorkspaceWithResponse(ctx, &generated.CreateWorkspaceRequestOptions{Body: &generated.CreateWorkspaceInputBody{
		Provider:     "github",
		PlatformHost: "github.com",
		Owner:        "acme",
		Name:         "widget",
		MrNumber:     1,
	}})
	require.NoError(err)
	require.Equal(http.StatusAccepted, createResp.StatusCode)
	require.NotNil(createResp.JSON202)
	wsID := createResp.JSON202.ID

	// Poll for status == "ready" before deleting so the tmux
	// session is known to exist from the manager's perspective.
	waitForWorkspaceReady(t, ctx, client, wsID)

	force := true
	delResp, err := client.HTTP.DeleteWorkspaceWithResponse(ctx, &generated.DeleteWorkspaceRequestOptions{PathParams: &generated.DeleteWorkspacePath{ID: wsID}, Query: &generated.DeleteWorkspaceQuery{Force: &force}})
	require.NoError(err)
	require.Equal(http.StatusNoContent, delResp.StatusCode)

	// The recorded argv should contain a kill-session invocation
	// with our "wrap" prefix.
	var kill []string
	for _, argv := range serverfake.ReadTmuxRecord(t, record) {
		if len(argv) >= 2 && argv[1] == "kill-session" {
			kill = argv
			break
		}
	}
	require.NotNil(kill, "kill-session argv not recorded")
	require.Len(kill, 4)
	assert.Equal("wrap", kill[0])
	assert.Equal("kill-session", kill[1])
	assert.Equal("-t", kill[2])
	assert.NotEmpty(kill[3])
}

func TestDeleteWorkspacePreservesRowWhenTmuxKillFails(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	acquireRootWorkspaceGitSlot(t)
	require := require.New(t)
	assert := assert.New(t)

	dir := t.TempDir()
	script := filepath.Join(dir, "fake-tmux")
	body := "#!/bin/sh\n" +
		`for a in "$@"; do` + "\n" +
		`  if [ "$a" = "has-session" ]; then` + "\n" +
		`    echo "can't find session: sim" >&2` + "\n" +
		`    exit 1` + "\n" +
		`  fi` + "\n" +
		`  if [ "$a" = "kill-session" ]; then` + "\n" +
		`    echo "permission denied" >&2` + "\n" +
		`    exit 1` + "\n" +
		`  fi` + "\n" +
		"done\n" +
		"exit 0\n"
	require.NoError(os.WriteFile(script, []byte(body), 0o755))

	client, _, _ := setupWrapperServerWithScriptAndDB(t, script)
	ctx := t.Context()

	createResp, err := client.HTTP.CreateWorkspaceWithResponse(ctx, &generated.CreateWorkspaceRequestOptions{Body: &generated.CreateWorkspaceInputBody{
		Provider:     "github",
		PlatformHost: "github.com",
		Owner:        "acme",
		Name:         "widget",
		MrNumber:     1,
	}})
	require.NoError(err)
	require.Equal(http.StatusAccepted, createResp.StatusCode)
	require.NotNil(createResp.JSON202)
	wsID := createResp.JSON202.ID

	waitForWorkspaceReady(t, ctx, client, wsID)

	force := true
	delResp, err := client.HTTP.DeleteWorkspaceWithResponse(ctx, &generated.DeleteWorkspaceRequestOptions{PathParams: &generated.DeleteWorkspacePath{ID: wsID}, Query: &generated.DeleteWorkspaceQuery{Force: &force}})
	require.Error(err)
	require.NotNil(delResp)
	require.Equal(http.StatusInternalServerError, delResp.StatusCode)
	require.NotNil(delResp.Error)
	require.NotNil(delResp.Error.Detail)
	assert.Contains(
		*delResp.Error.Detail,
		"kill tmux session",
	)
	assert.Contains(
		*delResp.Error.Detail,
		"permission denied",
	)

	getResp, err := client.HTTP.GetWorkspaceWithResponse(ctx, &generated.GetWorkspaceRequestOptions{PathParams: &generated.GetWorkspacePath{ID: wsID}})
	require.NoError(err)
	require.Equal(http.StatusOK, getResp.StatusCode)
	require.NotNil(getResp.JSON200)
	assert.Equal(wsID, getResp.JSON200.ID)
}

func TestDeleteErroredWorkspaceAllowsUnavailableTmux(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	acquireRootWorkspaceGitSlot(t)

	require := require.New(t)
	assert := assert.New(t)

	dir := t.TempDir()
	script := filepath.Join(dir, "fake-tmux")
	body := "#!/bin/sh\n" +
		`for a in "$@"; do` + "\n" +
		`  if [ "$a" = "has-session" ]; then` + "\n" +
		`    echo "can't find session: sim" >&2` + "\n" +
		`    exit 1` + "\n" +
		`  fi` + "\n" +
		`  if [ "$a" = "new-session" ]; then` + "\n" +
		`    echo "tmux unavailable" >&2` + "\n" +
		`    exit 127` + "\n" +
		`  fi` + "\n" +
		`  if [ "$a" = "kill-session" ]; then` + "\n" +
		`    echo "tmux unavailable" >&2` + "\n" +
		`    exit 127` + "\n" +
		`  fi` + "\n" +
		"done\n" +
		"exit 0\n"
	require.NoError(os.WriteFile(script, []byte(body), 0o755))

	client, _, _ := setupWrapperServerWithScriptAndDB(t, script)
	ctx := t.Context()

	createResp, err := client.HTTP.CreateWorkspaceWithResponse(ctx, &generated.CreateWorkspaceRequestOptions{Body: &generated.CreateWorkspaceInputBody{
		Provider:     "github",
		PlatformHost: "github.com",
		Owner:        "acme",
		Name:         "widget",
		MrNumber:     1,
	}})
	require.NoError(err)
	require.Equal(http.StatusAccepted, createResp.StatusCode)
	require.NotNil(createResp.JSON202)
	wsID := createResp.JSON202.ID

	require.Eventually(
		func() bool {
			getResp, getErr := client.HTTP.GetWorkspaceWithResponse(ctx, &generated.GetWorkspaceRequestOptions{PathParams: &generated.GetWorkspacePath{ID: wsID}})
			if getErr != nil || getResp.JSON200 == nil {
				return false
			}
			return getResp.JSON200.Status == "error"
		},
		5*time.Second, 50*time.Millisecond,
	)

	force := true
	delResp, err := client.HTTP.DeleteWorkspaceWithResponse(ctx, &generated.DeleteWorkspaceRequestOptions{PathParams: &generated.DeleteWorkspacePath{ID: wsID}, Query: &generated.DeleteWorkspaceQuery{Force: &force}})
	require.NoError(err)
	require.Equal(http.StatusNoContent, delResp.StatusCode)

	getResp, err := client.HTTP.GetWorkspaceWithResponse(ctx, &generated.GetWorkspaceRequestOptions{PathParams: &generated.GetWorkspacePath{ID: wsID}})
	require.Error(err)
	require.NotNil(getResp)
	assert.Equal(http.StatusNotFound, getResp.StatusCode)
}

// TestTmuxWrapperAttachSurfacesWrapperFailure exercises the
// error-propagation path end-to-end. Workspace setup uses a wrapper
// that succeeds for new-session (so the workspace reaches "ready")
// but fails has-session with exit code 127 — the kind of exit a
// broken wrapper like systemd-run would produce. Under the old
// boolean-only tmuxSessionExists, this silently passed through as
// "session absent" and the bug hid behind a confusing new-session
// failure. With the bool/error split plus the exit-code-1 carve-out,
// the terminal handler sees the error and closes the WebSocket with
// StatusInternalError.
func TestTmuxWrapperAttachSurfacesWrapperFailure(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	acquireRootWorkspaceGitSlot(t)

	record := filepath.Join(t.TempDir(), "record")
	body := "#!/bin/sh\n" +
		"TMUX_RECORD=" + shellquote.Join(record) + "\n" +
		`printf '%s\0' "$#" "$@" >> "$TMUX_RECORD"` + "\n" +
		`for a in "$@"; do` + "\n" +
		`  if [ "$a" = "has-session" ]; then exit 127; fi` + "\n" +
		"done\n" +
		"exit 0\n"
	attachWebsocketAndExpectInternalError(t, body)
}

// attachWebsocketAndExpectInternalError drives the end-to-end
// attach path with a custom fake-tmux script, asserting the
// WebSocket is closed by the handler with StatusInternalError
// rather than attaching to a session. Callers provide the script
// body; the helper handles server setup, workspace creation,
// ready-polling, dial, and close-status assertion.
func attachWebsocketAndExpectInternalError(t *testing.T, scriptBody string) {
	t.Helper()
	assert := assert.New(t)
	require := require.New(t)

	dir := t.TempDir()
	script := filepath.Join(dir, "fake-tmux")
	require.NoError(os.WriteFile(script, []byte(scriptBody), 0o755))

	client, baseURL := setupWrapperServerWithScript(t, script)
	ctx := t.Context()

	createResp, err := client.HTTP.CreateWorkspaceWithResponse(ctx, &generated.CreateWorkspaceRequestOptions{Body: &generated.CreateWorkspaceInputBody{
		Provider:     "github",
		PlatformHost: "github.com",
		Owner:        "acme",
		Name:         "widget",
		MrNumber:     1,
	}})
	require.NoError(err)
	require.Equal(http.StatusAccepted, createResp.StatusCode)
	require.NotNil(createResp.JSON202)
	wsID := createResp.JSON202.ID

	waitForWorkspaceReady(t, ctx, client, wsID)

	wsURL := strings.Replace(baseURL, "http://", "ws://", 1) +
		"/ws/v1/workspaces/" + wsID + "/terminal"
	dialCtx, dialCancel := context.WithTimeout(
		ctx, 3*time.Second,
	)
	defer dialCancel()
	u, err := url.Parse(wsURL)
	require.NoError(err)
	conn, httpResp, err := websocket.Dial(
		dialCtx, u.String(), nil,
	)
	require.NoError(err)
	if httpResp != nil && httpResp.Body != nil {
		httpResp.Body.Close()
	}
	defer conn.Close(websocket.StatusNormalClosure, "done")

	readCtx, readCancel := context.WithTimeout(
		ctx, 3*time.Second,
	)
	defer readCancel()
	_, _, readErr := conn.Read(readCtx)
	require.Error(readErr)
	assert.Equal(
		websocket.StatusInternalError,
		websocket.CloseStatus(readErr),
	)
}

// TestTmuxWrapperAttachSurfacesExit1Failure covers the second half
// of the session-absent heuristic at the HTTP layer: exit code 1
// without tmux's "can't find session" or "no server running"
// stderr must be treated as a real wrapper failure, not as
// "session absent, please create one." This is the common case the
// reviewer flagged — shell wrappers often exit 1 for their own
// generic errors.
func TestTmuxWrapperAttachSurfacesExit1Failure(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	acquireRootWorkspaceGitSlot(t)

	record := filepath.Join(t.TempDir(), "record")
	body := "#!/bin/sh\n" +
		"TMUX_RECORD=" + shellquote.Join(record) + "\n" +
		`printf '%s\0' "$#" "$@" >> "$TMUX_RECORD"` + "\n" +
		`for a in "$@"; do` + "\n" +
		`  if [ "$a" = "has-session" ]; then` + "\n" +
		`    echo "wrapper failed" >&2` + "\n" +
		`    exit 1` + "\n" +
		`  fi` + "\n" +
		"done\n" +
		"exit 0\n"
	attachWebsocketAndExpectInternalError(t, body)
}

// TestTmuxWrapperAttachIgnoresAbsencePhraseOnStdout verifies that
// the absent-session heuristic is stderr-only at the HTTP layer:
// a wrapper that exits 1 with the tmux phrase on stdout (and an
// unrelated stderr message) must surface as an error, not as
// "session absent." Pairs with the unit-level
// TestManagerEnsureTmuxIgnoresAbsencePhraseOnStdout.
func TestTmuxWrapperAttachIgnoresAbsencePhraseOnStdout(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	acquireRootWorkspaceGitSlot(t)

	record := filepath.Join(t.TempDir(), "record")
	body := "#!/bin/sh\n" +
		"TMUX_RECORD=" + shellquote.Join(record) + "\n" +
		`printf '%s\0' "$#" "$@" >> "$TMUX_RECORD"` + "\n" +
		`for a in "$@"; do` + "\n" +
		`  if [ "$a" = "has-session" ]; then` + "\n" +
		`    echo "can't find session: sim"` + "\n" + // stdout only
		`    echo "real failure" >&2` + "\n" +
		`    exit 1` + "\n" +
		`  fi` + "\n" +
		"done\n" +
		"exit 0\n"
	attachWebsocketAndExpectInternalError(t, body)
}
