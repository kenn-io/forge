package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/procutil"
	"go.kenn.io/forge/internal/testutil"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/gitsafe"
	"go.kenn.io/forge/internal/testutil/testsignal"
	"go.kenn.io/forge/internal/web"
	"go.kenn.io/forge/platform"
)

var testTmux = newTestTmuxTracker()

type testTmuxTracker struct {
	mu           sync.Mutex
	commands     map[string][]string
	shuttingDown bool
}

func newTestTmuxTracker() *testTmuxTracker {
	return &testTmuxTracker{commands: make(map[string][]string)}
}

// runMainEnv makes the test executable run the real command.
const runMainEnv = "KENN_FORGE_E2E_SERVER_TEST_RUN_MAIN"

func TestMain(m *testing.M) {
	if os.Getenv(runMainEnv) == "1" {
		main()
		os.Exit(0)
	}
	runCleanup, stopSignalCleanup := testsignal.Install(testTmux.cleanup, func(err error) {
		fmt.Fprintf(os.Stderr, "cleanup e2e-server test tmux: %v\n", err)
	})
	code := gitsafe.RunIsolatedMain(m)
	if err := runCleanup(); err != nil {
		fmt.Fprintf(os.Stderr, "cleanup e2e-server test tmux: %v\n", err)
		if code == 0 {
			code = 1
		}
	}
	stopSignalCleanup()
	os.Exit(code)
}

func (tracker *testTmuxTracker) start(
	tmuxCommand, args []string,
	afterStart func(),
) (func() error, error) {
	trackedCommand := testTmuxCommandIdentity(tmuxCommand)
	key := strings.Join(trackedCommand, "\x00")
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	if tracker.shuttingDown {
		return nil, errors.New("e2e-server test tmux cleanup has started")
	}
	tracker.commands[key] = append([]string{}, trackedCommand...)
	output, err := procutil.Command(tmuxCommand[0], args...).CombinedOutput()
	if err != nil {
		delete(tracker.commands, key)
		return nil, fmt.Errorf("start e2e-server test tmux: %w: %s", err, output)
	}
	if afterStart != nil {
		afterStart()
	}
	return func() error { return tracker.stop(key, trackedCommand) }, nil
}

func testTmuxCommandIdentity(tmuxCommand []string) []string {
	if len(tmuxCommand) >= 3 && tmuxCommand[0] == filepath.Join(tmuxCommand[1], "tmux") {
		return tmuxCommand[2:]
	}
	return tmuxCommand
}

func (tracker *testTmuxTracker) cleanup() error {
	tracker.mu.Lock()
	tracker.shuttingDown = true
	commands := make(map[string][]string, len(tracker.commands))
	for key, command := range tracker.commands {
		commands[key] = append([]string{}, command...)
	}
	tracker.mu.Unlock()
	var cleanupErr error
	for key, command := range commands {
		cleanupErr = errors.Join(cleanupErr, tracker.stop(key, command))
	}
	return cleanupErr
}

func (tracker *testTmuxTracker) stop(key string, tmuxCommand []string) error {
	args := append([]string{}, tmuxCommand[1:]...)
	args = append(args, "kill-server")
	killOutput, killErr := procutil.Command(tmuxCommand[0], args...).CombinedOutput()
	args[len(args)-1] = "list-sessions"
	listOutput, listErr := procutil.Command(tmuxCommand[0], args...).CombinedOutput()
	if listErr == nil {
		return fmt.Errorf(
			"stop e2e-server test tmux: %w: %s; server still accepts commands: %s",
			killErr, killOutput, listOutput,
		)
	}
	if _, ok := errors.AsType[*exec.ExitError](listErr); !ok {
		return fmt.Errorf("verify e2e-server test tmux stopped: %w: %s", listErr, listOutput)
	}
	if !strings.HasPrefix(strings.TrimSpace(string(listOutput)), "no server running on ") {
		return fmt.Errorf("verify e2e-server test tmux stopped: %w: %s", listErr, listOutput)
	}
	tracker.mu.Lock()
	if current, ok := tracker.commands[key]; ok && strings.Join(current, "\x00") == key {
		delete(tracker.commands, key)
	}
	tracker.mu.Unlock()
	return nil
}

func TestE2EWorkflowClientExercisesProviderWorkflowContract(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	base, ok := testutil.NewFixtureClient().(*testutil.FixtureClient)
	require.True(ok)
	fixture := newE2EWorkflowClient(base)
	registry, err := ghclient.NewProviderRegistry(map[string]ghclient.Client{
		"github.com": fixture,
	})
	require.NoError(err)
	capabilities, err := registry.Capabilities(platform.KindGitHub, "github.com")
	require.NoError(err)
	assert.True(capabilities.ReadLabels)
	assert.True(capabilities.LabelMutation)

	ref := platform.RepoRef{
		Platform: platform.KindGitHub,
		Host:     "github.com",
		Owner:    "acme",
		Name:     "widgets",
		RepoPath: "acme/widgets",
	}
	catalogReader, err := registry.WorkflowCatalogReader(platform.KindGitHub, "github.com")
	require.NoError(err)
	workflows, err := catalogReader.ListManualWorkflows(t.Context(), ref)
	require.NoError(err)
	require.Len(workflows, 2)
	assert.Equal([]string{"Release", "Maintenance"}, []string{
		workflows[0].Name,
		workflows[1].Name,
	})
	assert.Equal([]platform.WorkflowInput{
		{
			Name:        "version",
			Description: "Version to publish",
			Required:    true,
			Type:        platform.WorkflowInputString,
		},
		{
			Name:       "dry_run",
			Type:       platform.WorkflowInputBoolean,
			Default:    false,
			HasDefault: true,
		},
		{
			Name:       "channel",
			Required:   true,
			Type:       platform.WorkflowInputChoice,
			Default:    "stable",
			HasDefault: true,
			Options:    []string{"stable", "beta"},
		},
		{
			Name:     "target",
			Required: true,
			Type:     platform.WorkflowInputEnvironment,
		},
	}, workflows[0].Inputs)
	assert.Empty(workflows[1].Inputs)
	environments, err := catalogReader.ListWorkflowEnvironments(t.Context(), ref)
	require.NoError(err)
	assert.Equal([]platform.WorkflowEnvironment{
		{Name: "staging"},
		{Name: "production"},
	}, environments)

	runReader, err := registry.WorkflowRunReader(platform.KindGitHub, "github.com")
	require.NoError(err)
	page, err := runReader.ListWorkflowRuns(t.Context(), ref, platform.WorkflowRunQuery{
		WorkflowID: e2eReleaseWorkflowID,
		Event:      "workflow_dispatch",
	})
	require.NoError(err)
	require.Len(page.Items, 2)
	assert.Equal([]string{"success", "failure"}, []string{
		page.Items[0].Conclusion,
		page.Items[1].Conclusion,
	})

	dispatcher, err := registry.WorkflowDispatcher(platform.KindGitHub, "github.com")
	require.NoError(err)
	submittedInputs := map[string]any{
		"version": "v2.4.0",
		"dry_run": true,
		"channel": "beta",
		"target":  "production",
	}
	result, err := dispatcher.DispatchWorkflow(t.Context(), ref, platform.WorkflowDispatchRequest{
		WorkflowID: e2eReleaseWorkflowID,
		Ref:        "feature/caching",
		Inputs:     submittedInputs,
	})
	require.NoError(err)
	require.NotNil(result.Run)
	assert.Equal(e2eDispatchedRunID, result.Run.ID)
	submittedInputs["version"] = "mutated-after-dispatch"
	assert.Equal([]e2eWorkflowDispatch{{
		Owner:      "acme",
		Repository: "widgets",
		WorkflowID: 8101,
		Ref:        "feature/caching",
		Inputs: map[string]any{
			"version": "v2.4.0",
			"dry_run": true,
			"channel": "beta",
			"target":  "production",
		},
	}}, fixture.dispatchedRequests())

	page, err = runReader.ListWorkflowRuns(t.Context(), ref, platform.WorkflowRunQuery{
		WorkflowID: e2eReleaseWorkflowID,
		Event:      "workflow_dispatch",
		Branch:     "feature/caching",
	})
	require.NoError(err)
	require.Len(page.Items, 1)
	assert.Equal(e2eDispatchedRunID, page.Items[0].ID)
	assert.Equal("in_progress", page.Items[0].Status)
	assert.Equal("fixture-viewer", page.Items[0].Actor)
	assert.Equal("e2e-dispatched-head-sha", page.Items[0].HeadSHA)

	jobs, err := runReader.ListWorkflowRunJobs(t.Context(), ref, e2eDispatchedRunID)
	require.NoError(err)
	require.Len(jobs, 1)
	assert.Equal("publish-release", jobs[0].Name)
	require.Len(jobs[0].Steps, 2)
	assert.Equal([]string{"Prepare", "Publish"}, []string{
		jobs[0].Steps[0].Name,
		jobs[0].Steps[1].Name,
	})
	assert.Equal("in_progress", jobs[0].Steps[1].Status)
}

func TestTestTmuxTrackerRetainsFailedCleanupForRetry(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell tmux tracker probe is not supported on Windows")
	}
	require := require.New(t)
	assert := assert.New(t)
	dir := t.TempDir()
	stateFile := filepath.Join(dir, "state")
	failFile := filepath.Join(dir, "fail")
	command := filepath.Join(dir, "tmux-probe")
	require.NoError(os.WriteFile(command, []byte(`#!/bin/sh
case "$*" in
  *new-session*) : > "$KF_TEST_TMUX_STATE" ;;
  *kill-server*)
    [ ! -e "$KF_TEST_TMUX_FAIL" ] || exit 1
    rm -f "$KF_TEST_TMUX_STATE"
    ;;
  *list-sessions*)
    if [ -e "$KF_TEST_TMUX_STATE" ]; then
      exit 0
    fi
    echo "no server running on test socket" >&2
    exit 1
    ;;
esac
`), 0o700))
	t.Setenv("KF_TEST_TMUX_STATE", stateFile)
	t.Setenv("KF_TEST_TMUX_FAIL", failFile)
	require.NoError(os.WriteFile(failFile, nil, 0o600))

	tracker := newTestTmuxTracker()
	_, err := tracker.start([]string{command}, []string{"new-session"}, nil)
	require.NoError(err)
	require.Error(tracker.cleanup())
	require.FileExists(stateFile)
	require.NoError(os.Remove(failFile))
	require.NoError(tracker.cleanup())
	assert.NoFileExists(stateFile)
}

func TestTestTmuxTrackerRetainsUnverifiedListFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell tmux tracker probe is not supported on Windows")
	}
	require := require.New(t)
	dir := t.TempDir()
	stateFile := filepath.Join(dir, "state")
	command := filepath.Join(dir, "tmux-probe")
	require.NoError(os.WriteFile(command, []byte(`#!/bin/sh
case "$*" in
  *new-session*) : > "$KF_TEST_TMUX_STATE" ;;
  *kill-server*) exit 1 ;;
  *list-sessions*) echo "permission denied" >&2; exit 2 ;;
esac
`), 0o700))
	t.Setenv("KF_TEST_TMUX_STATE", stateFile)

	tracker := newTestTmuxTracker()
	_, err := tracker.start([]string{command}, []string{"new-session"}, nil)
	require.NoError(err)
	require.Error(tracker.cleanup())
	require.FileExists(stateFile)
}

func TestWriteServerInfoFile(t *testing.T) {
	require := require.New(t)
	path := filepath.Join(t.TempDir(), "server-info.json")
	info := e2eServerInfo{
		Host:    "127.0.0.1",
		Port:    43123,
		BaseURL: "http://127.0.0.1:43123",
		PID:     4242,
	}

	require.NoError(writeServerInfoFile(path, info))

	content, err := os.ReadFile(path)
	require.NoError(err)

	var got e2eServerInfo
	require.NoError(json.Unmarshal(content, &got))
	assert := assert.New(t)
	assert.Equal(info, got)
	if runtime.GOOS != "windows" {
		fileInfo, err := os.Stat(path)
		require.NoError(err)
		assert.Equal(os.FileMode(0o600), fileInfo.Mode().Perm())
	}
}

func TestInstanceTmuxCommandUsesPrivateSocketAndDefaultConfig(t *testing.T) {
	t.Setenv(e2eTmuxDirEnv, "")
	command := instanceTmuxCommand()

	require.Len(t, command, 5)
	assert := assert.New(t)
	assert.Equal("tmux", command[0])
	assert.Equal("-f", command[1])
	assert.Equal("/dev/null", command[2])
	assert.Equal("-L", command[3])
	assert.Regexp(`^mm-e2e-\d+-\d+-[0-9a-f]{8}$`, command[4])
}

func TestInstanceTmuxCommandUsesPlaywrightOwnedSocketDirectory(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "kf-e2e-tmux-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Setenv(e2eTmuxDirEnv, dir)

	command := instanceTmuxCommand()

	require.Len(t, command, 5)
	assert := assert.New(t)
	assert.Equal("tmux", command[0])
	assert.Equal("-S", command[3])
	assert.Equal(dir, filepath.Dir(command[4]))
	assert.Regexp(`^mm-e2e-\d+-\d+-[0-9a-f]{8}\.sock$`, filepath.Base(command[4]))
	assert.True(isOwnedE2ETmuxCommand(command))
}

func TestTmuxCreationGateRejectsNewSessionsAfterShutdownStarts(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell tmux gate probe is not supported on Windows")
	}
	require := require.New(t)
	assert := assert.New(t)
	const waitTimeout = 5 * time.Second
	dir := t.TempDir()
	started := filepath.Join(dir, "started")
	release := filepath.Join(dir, "release")
	logPath := filepath.Join(dir, "commands")
	command := filepath.Join(dir, "tmux-probe")
	require.NoError(os.WriteFile(command, []byte(`#!/bin/sh
case " $* " in
  *" new-session "*)
    echo new-session >> "$KF_TEST_TMUX_LOG"
    : > "$KF_TEST_TMUX_STARTED"
    while [ ! -e "$KF_TEST_TMUX_RELEASE" ]; do sleep 0.01; done
    ;;
  *" kill-server "*) echo kill-server >> "$KF_TEST_TMUX_LOG" ;;
esac
`), 0o700))
	t.Setenv("KF_TEST_TMUX_STARTED", started)
	t.Setenv("KF_TEST_TMUX_RELEASE", release)
	t.Setenv("KF_TEST_TMUX_LOG", logPath)

	gate, guarded, err := newTmuxCreationGate(dir, []string{command})
	require.NoError(err)
	firstDone := make(chan error, 1)
	go func() {
		firstDone <- procutil.Command(guarded[0], append(guarded[1:], "new-session")...).Run()
	}()
	require.Eventually(func() bool {
		_, statErr := os.Stat(started)
		return statErr == nil
	}, waitTimeout, 10*time.Millisecond)

	stopDone := make(chan struct{})
	go func() {
		gate.stop(func() {
			_ = procutil.Command(command, "kill-server").Run()
		})
		close(stopDone)
	}()
	require.Eventually(func() bool {
		_, statErr := os.Stat(filepath.Join(gate.dir, "killing"))
		return statErr == nil
	}, waitTimeout, 10*time.Millisecond)

	output, startErr := procutil.Command(
		guarded[0], append(guarded[1:], "new-session")...,
	).CombinedOutput()
	require.Error(startErr)
	assert.Contains(string(output), "e2e tmux shutdown has started")
	require.NoError(os.WriteFile(release, nil, 0o600))
	require.NoError(<-firstDone)
	select {
	case <-stopDone:
	case <-time.After(waitTimeout):
		require.Fail("tmux stop did not acquire the creation gate")
	}

	logBytes, err := os.ReadFile(logPath)
	require.NoError(err)
	assert.Equal("new-session\nkill-server\n", string(logBytes))
}

func TestPatchFixturePRSHAsUpdatesOpenPRs(t *testing.T) {
	openPR := &gh.PullRequest{
		Number: new(1),
		Head:   &gh.PullRequestBranch{},
		Base:   &gh.PullRequestBranch{},
	}
	fc := &testutil.FixtureClient{
		OpenPRs: map[string][]*gh.PullRequest{
			"acme/widgets": {openPR},
		},
	}

	patchFixturePRSHAs(fc, "acme", "widgets", 1, "head-sha", "base-sha")

	assert := assert.New(t)
	updated := fc.OpenPRs["acme/widgets"][0]
	assert.Equal("head-sha", updated.GetHead().GetSHA())
	assert.Equal("base-sha", updated.GetBase().GetSHA())
	assert.Empty(openPR.GetHead().GetSHA(), "update should replace fixture PR instead of mutating shared pointer")
}

func TestPatchFixturePRSHAsUpdatesLookupPRs(t *testing.T) {
	lookupPR := &gh.PullRequest{
		Number: new(1),
		Head:   &gh.PullRequestBranch{},
		Base:   &gh.PullRequestBranch{},
	}
	fc := &testutil.FixtureClient{
		PRs: map[string][]*gh.PullRequest{
			"acme/widgets": {lookupPR},
		},
	}

	patchFixturePRSHAs(fc, "acme", "widgets", 1, "head-sha", "base-sha")

	assert := assert.New(t)
	updated := fc.PRs["acme/widgets"][0]
	assert.Equal("head-sha", updated.GetHead().GetSHA())
	assert.Equal("base-sha", updated.GetBase().GetSHA())
	assert.Empty(lookupPR.GetHead().GetSHA(), "update should replace fixture PR instead of mutating shared pointer")
}

func TestAppStateRegistryWaitsForInFlightHandlersAfterSwap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		oldState := &appState{
			handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				close(started)
				<-release
				w.WriteHeader(http.StatusNoContent)
			}),
		}
		newState := &appState{
			handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusAccepted)
			}),
		}
		states := newAppStateRegistry(oldState)

		oldDone := make(chan struct{})
		go func() {
			defer close(oldDone)
			states.ServeHTTP(
				httptest.NewRecorder(),
				httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil),
			)
		}()
		<-started

		require := require.New(t)
		swapped := states.Swap(newState)
		require.Same(oldState, swapped)

		drained := make(chan struct{})
		go func() {
			defer close(drained)
			_ = swapped.waitForHandlers(t.Context())
		}()

		synctest.Wait()
		select {
		case <-drained:
			require.Fail("old state drained before its in-flight handler returned")
		default:
		}

		newRecorder := httptest.NewRecorder()
		states.ServeHTTP(newRecorder, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
		require.Equal(http.StatusAccepted, newRecorder.Code)

		close(release)
		<-oldDone
		<-drained
	})
}

func TestAppStateRegistryWaitsForAsyncStateCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		registry := newAppStateRegistry(nil)
		release := make(chan struct{})
		registry.closeAsync(func() {
			<-release
		})

		waited := make(chan struct{})
		go func() {
			registry.waitForClosers()
			close(waited)
		}()

		synctest.Wait()
		select {
		case <-waited:
			require.Fail(t, "state registry returned before async cleanup finished")
		default:
		}

		close(release)
		synctest.Wait()
		select {
		case <-waited:
		default:
			require.Fail(t, "state registry did not return after async cleanup finished")
		}
	})
}

// TestDefaultRoborevEndpointIsUnbindable pins the e2e server's
// roborev flag default to a loopback address with a privileged
// port. Reverting this default would re-introduce silent forwarding
// to a real local roborev daemon at 127.0.0.1:7373 during direct
// playwright runs.
func TestDefaultRoborevEndpointIsUnbindable(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)

	u, err := url.Parse(defaultRoborevEndpoint)
	require.NoError(err)
	assert.Equal("127.0.0.1", u.Hostname(),
		"default roborev endpoint must be loopback")

	port, err := strconv.Atoi(u.Port())
	require.NoError(err)
	assert.Less(port, 1024,
		"default roborev port must be privileged so it cannot be "+
			"silently bound by an unrelated developer process")
	assert.Positive(port)
}

func TestE2EGraphQLReadsStayLocal(t *testing.T) {
	previousTransport := http.DefaultTransport
	var outboundCalls int
	http.DefaultTransport = platform.RoundTripFunc(func(*http.Request) (*http.Response, error) {
		outboundCalls++
		return nil, errors.New("unexpected outbound request")
	})
	t.Cleanup(func() { http.DefaultTransport = previousTransport })

	fetcher := newE2EGraphQLFetcher(nil)
	_, _, err := fetcher.FetchPullRequestCommentVisibility(t.Context(), "acme", "widgets", 1)
	require.ErrorIs(t, err, platform.ErrMissingToken)
	_, err = fetcher.FetchIssueCommentVisibility(t.Context(), "acme", "widgets", 10)
	require.ErrorIs(t, err, platform.ErrMissingToken)
	require.Zero(t, outboundCalls)
}

func TestMixedCIFixtureSurvivesRefresh(t *testing.T) {
	require := require.New(t)
	assets, err := web.Assets()
	require.NoError(err)
	state, err := buildAppState(t.Context(), assets, appOptions{roborevEndpoint: defaultRoborevEndpoint})
	require.NoError(err)
	t.Cleanup(state.close)

	seed := httptest.NewRecorder()
	state.handler.ServeHTTP(seed, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://127.0.0.1/__e2e/pr-ci-state/mixed", nil))
	require.Equal(http.StatusOK, seed.Code, seed.Body.String())

	refresh := httptest.NewRecorder()
	state.handler.ServeHTTP(refresh, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://127.0.0.1/api/v1/pulls/github/acme/widgets/1/ci-refresh", nil))
	require.Equal(http.StatusOK, refresh.Code, refresh.Body.String())
	var detail struct {
		MergeRequest struct {
			CIChecksJSON string
		} `json:"merge_request"`
	}
	require.NoError(json.Unmarshal(refresh.Body.Bytes(), &detail))
	var checks []db.CICheck
	require.NoError(json.Unmarshal([]byte(detail.MergeRequest.CIChecksJSON), &checks))
	conclusions := make(map[string]string, len(checks))
	for _, check := range checks {
		conclusions[check.Name] = check.Conclusion
	}
	assert.Equal(t, map[string]string{
		"build-darwin":   "failure",
		"build-linux":    "success",
		"test-linux":     "success",
		"deploy-staging": "",
		"build-windows":  "skipped",
	}, conclusions)
}

func TestBuildAppStateSeedsReviewedHeadsForUTCMergeTargets(t *testing.T) {
	assets, err := web.Assets()
	require.NoError(t, err)

	state, err := buildAppState(t.Context(), assets, appOptions{
		roborevEndpoint: defaultRoborevEndpoint,
	})
	require.NoError(t, err)
	t.Cleanup(state.close)

	for _, target := range []struct {
		owner  string
		repo   string
		number int
	}{
		{owner: "acme", repo: "widgets", number: 7},
		{owner: "acme", repo: "tools", number: 1},
	} {
		t.Run(target.repo+"-"+strconv.Itoa(target.number), func(t *testing.T) {
			require := require.New(t)
			assert := assert.New(t)

			repo, err := state.database.GetRepoByIdentity(
				t.Context(), db.GitHubRepoIdentity("github.com", target.owner, target.repo),
			)
			require.NoError(err)
			require.NotNil(repo)

			mr, err := state.database.GetMergeRequestByRepoIDAndNumber(
				t.Context(), repo.ID, target.number,
			)
			require.NoError(err)
			require.NotNil(mr)

			assert.Equal(mr.PlatformHeadSHA, mr.DiffHeadSHA)
			assert.NotEmpty(mr.DiffHeadSHA)
			assert.Equal(mr.PlatformBaseSHA, mr.DiffBaseSHA)

			recorder := httptest.NewRecorder()
			request := httptest.NewRequestWithContext(t.Context(),
				http.MethodGet,
				"http://127.0.0.1/api/v1/pulls/github/"+
					target.owner+"/"+target.repo+"/"+strconv.Itoa(target.number),
				nil,
			)
			state.handler.ServeHTTP(recorder, request)
			require.Equal(http.StatusOK, recorder.Code)

			var detail map[string]any
			require.NoError(json.Unmarshal(recorder.Body.Bytes(), &detail))
			assert.Equal(mr.DiffHeadSHA, detail["reviewed_head_sha"])
		})
	}
}

// TestRunDefaultRoborevFailsClosedThroughProxy is the behavioral
// guard the test review asked for: it calls run() with the default
// roborev endpoint (no -roborev override) and verifies that the
// full e2e-server startup path wires the proxy so
// /api/roborev/api/status returns a closed-fail 502 with the
// proxy's "not reachable" error JSON, instead of silently
// forwarding the probe to a real local daemon.
//
// The test exercises run() directly (not server.New) so a later
// regression anywhere in the run() wiring — config population,
// roborev endpoint propagation, proxy registration — would break
// this test. Pairs with TestDefaultRoborevEndpointIsUnbindable
// which pins the constant value itself.
func TestRunDefaultRoborevFailsClosedThroughProxy(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)

	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)

	serverInfoFile := filepath.Join(t.TempDir(), "server-info.json")

	done := make(chan error, 1)
	go func() {
		done <- run(ctx, 0, defaultRoborevEndpoint, serverInfoFile, "github.com", false, false, "", "", false, nil)
	}()

	baseURL := waitForServerInfoBaseURL(t, serverInfoFile, done)

	resp := doHTTP(t, http.MethodGet, baseURL+"/api/roborev/api/status", nil)
	defer resp.Body.Close()

	assert.Equal(http.StatusBadGateway, resp.StatusCode,
		"default roborev endpoint must fail closed through the proxy")

	body, err := io.ReadAll(resp.Body)
	require.NoError(err)
	var payload map[string]string
	require.NoError(json.Unmarshal(body, &payload))
	assert.Contains(payload["error"], "roborev daemon is not reachable")

	// Cancel and confirm run() exits cleanly so the goroutine does
	// not outlive the test.
	cancel()
	select {
	case runErr := <-done:
		require.NoError(runErr)
	case <-time.After(10 * time.Second):
		require.Fail("run() did not exit within 10s of cancellation")
	}
}

// waitForServerInfoBaseURL polls the server-info file until run()
// writes it, then returns the BaseURL. Fails the test if run()
// returns early (done is closed with an error) or the file does
// not appear within the timeout.
func waitForServerInfoBaseURL(
	t *testing.T, path string, done <-chan error,
) string {
	t.Helper()
	return waitForServerInfo(t, path, done).BaseURL
}

// waitForServerInfo polls the server-info file until run() writes it,
// then returns the parsed info. Fails the test if run() returns early
// (done is closed with an error) or the file does not appear within
// the timeout.
func waitForServerInfo(
	t *testing.T, path string, done <-chan error,
) e2eServerInfo {
	t.Helper()
	require := require.New(t)
	// run() does SeedFixtures + SetupDiffRepo + stack detection before it
	// starts listening. Cold race-enabled startup can take over 30 seconds
	// when packages run concurrently in CI, so leave enough headroom for
	// resource contention while retaining a bounded readiness failure.
	deadline := time.After(90 * time.Second)
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case err := <-done:
			require.Failf("run exited early",
				"run() exited before server-info was written: %v", err)
		default:
		}
		data, err := os.ReadFile(path)
		if err == nil && len(data) > 0 {
			var info e2eServerInfo
			if jsonErr := json.Unmarshal(data, &info); jsonErr == nil && info.BaseURL != "" {
				return info
			}
		}
		select {
		case err := <-done:
			require.Failf("run exited early",
				"run() exited before server-info was written: %v", err)
		case <-deadline:
			require.FailNow("timed out waiting for server-info file")
		case <-ticker.C:
		}
	}
}

// TestRunPprofListenerFromEnv pins the contract the workspace-switch
// profiling harness depends on: KENN_FORGE_PPROF_ADDR makes run()
// start the diagnostics listener, report its resolved address in the
// server-info file, and serve the pprof index there.
func TestRunPprofListenerFromEnv(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)

	t.Setenv("KENN_FORGE_PPROF_ADDR", "127.0.0.1:0")

	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)

	serverInfoFile := filepath.Join(t.TempDir(), "server-info.json")

	done := make(chan error, 1)
	go func() {
		done <- run(ctx, 0, defaultRoborevEndpoint, serverInfoFile, "github.com", false, false, "", "", false, nil)
	}()

	info := waitForServerInfo(t, serverInfoFile, done)
	require.NotEmpty(info.PprofAddr,
		"server info must report the resolved pprof listener address")

	resp := doHTTP(t, http.MethodGet, "http://"+info.PprofAddr+"/debug/pprof/", nil)
	defer resp.Body.Close()
	assert.Equal(http.StatusOK, resp.StatusCode)

	cancel()
	select {
	case runErr := <-done:
		require.NoError(runErr)
	case <-time.After(10 * time.Second):
		require.Fail("run() did not exit within 10s of cancellation")
	}
}

func TestRunCancellationStopsPrivateTmuxBeforeShutdown(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}
	// unix socket path length requires a short OS temp root
	tmuxDir, err := os.MkdirTemp("/tmp", "kf-e2e-tmux-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(tmuxDir) })
	t.Setenv(e2eTmuxDirEnv, tmuxDir)

	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	serverInfoFile := filepath.Join(t.TempDir(), "server-info.json")
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, 0, defaultRoborevEndpoint, serverInfoFile, "github.com", false, false, "", "", false, nil)
	}()
	info := waitForServerInfo(t, serverInfoFile, done)
	tmuxCommand := startPrivateE2ETmuxServer(t, info.ConfigPath)

	cancel()
	select {
	case runErr := <-done:
		require.NoError(t, runErr)
	case <-time.After(10 * time.Second):
		require.Fail(t, "run() did not exit within 10s of cancellation")
	}
	requirePrivateTmuxServerStopped(t, tmuxCommand)
}

func TestE2EServerTestMainStopsPrivateTmuxOnSIGTERM(t *testing.T) {
	if os.Getenv("KENN_FORGE_E2E_SIGNAL_HELPER") == "1" {
		tmuxCommand := instanceTmuxCommand()
		args := append([]string{}, tmuxCommand[1:]...)
		args = append(args, "new-session", "-d", "-s", "signal-cleanup", "sleep 30")
		encoded, err := json.Marshal(tmuxCommand)
		if err != nil {
			os.Exit(3)
		}
		_, err = testTmux.start(tmuxCommand, args, func() {
			if writeErr := os.WriteFile(os.Getenv("KENN_FORGE_E2E_SIGNAL_READY"), encoded, 0o600); writeErr != nil {
				os.Exit(4)
			}
			// Hold tracker.mu through the parent's SIGTERM delivery.
			var release [1]byte
			if _, readErr := io.ReadFull(os.Stdin, release[:]); readErr != nil {
				os.Exit(5)
			}
		})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		select {}
	}
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not support the tmux signal-cleanup probe")
	}
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}

	require := require.New(t)
	// unix socket path length requires a short OS temp root
	tmuxDir, err := os.MkdirTemp("/tmp", "kf-e2e-tmux-")
	require.NoError(err)
	t.Cleanup(func() { _ = os.RemoveAll(tmuxDir) })
	readyFile := filepath.Join(t.TempDir(), "ready.json")
	// Model the interval after WriteFile creates the ready file but before it
	// writes the JSON payload.
	require.NoError(os.WriteFile(readyFile, nil, 0o600))
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := procutil.CommandContext(ctx, os.Args[0], "-test.run=^TestE2EServerTestMainStopsPrivateTmuxOnSIGTERM$")
	release, err := cmd.StdinPipe()
	require.NoError(err)
	t.Cleanup(func() { _ = release.Close() })
	cmd.Env = append(os.Environ(),
		"KENN_FORGE_E2E_SIGNAL_HELPER=1",
		"KENN_FORGE_E2E_SIGNAL_READY="+readyFile,
		e2eTmuxDirEnv+"="+tmuxDir,
	)
	require.NoError(cmd.Start())
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
	})

	deadline := time.After(5 * time.Second)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		data, readErr := os.ReadFile(readyFile)
		if readErr == nil {
			var tmuxCommand []string
			if jsonErr := json.Unmarshal(data, &tmuxCommand); jsonErr == nil && len(tmuxCommand) > 0 {
				t.Cleanup(func() { killTmuxServer(tmuxCommand) })
				require.NoError(cmd.Process.Signal(syscall.SIGTERM))
				_, err = release.Write([]byte{1})
				require.NoError(err)
				waitErr := cmd.Wait()
				var exitErr *exec.ExitError
				require.ErrorAs(waitErr, &exitErr)
				require.Equal(143, exitErr.ExitCode())
				requirePrivateTmuxServerStopped(t, tmuxCommand)
				return
			}
		}
		select {
		case <-deadline:
			require.FailNow("signal helper did not create its private tmux server")
		case <-ticker.C:
		}
	}
}

// TestResetSwapsFixtureState pins the /__e2e/reset contract that the
// Playwright server pool depends on: a reset discards mutations made
// against the old state, serves the rebuilt state on the same port,
// reports the new config path, honors option overrides, and rejects
// malformed bodies instead of silently resetting to defaults.
func TestResetSwapsFixtureState(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)

	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)

	serverInfoFile := filepath.Join(t.TempDir(), "server-info.json")
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, 0, defaultRoborevEndpoint, serverInfoFile, "github.com", false, false, "", "", false, nil)
	}()
	baseURL := waitForServerInfoBaseURL(t, serverInfoFile, done)

	infoBefore := readInfoFile(t, serverInfoFile)

	seededDetail := getJSON(t, baseURL+"/api/v1/pulls/github/acme/widgets/1")
	seededMR, ok := seededDetail["merge_request"].(map[string]any)
	require.True(ok, "detail payload missing merge_request")
	seededCIStatus := seededMR["CIStatus"]

	// Mutate old-state fixture data away from the seeded value.
	resp := doHTTP(t, http.MethodPost, baseURL+"/__e2e/pr-ci-state/mixed", nil)
	resp.Body.Close()
	require.Equal(http.StatusOK, resp.StatusCode)
	mutatedDetail := getJSON(t, baseURL+"/api/v1/pulls/github/acme/widgets/1")
	mutatedMR, ok := mutatedDetail["merge_request"].(map[string]any)
	require.True(ok, "detail payload missing merge_request")
	require.NotEqual(seededCIStatus, mutatedMR["CIStatus"], "fixture mutation must change CI status")

	// Malformed JSON must fail loudly, not reset.
	resp = doHTTP(t, http.MethodPost, baseURL+"/__e2e/reset", strings.NewReader("{not json"))
	resp.Body.Close()
	assert.Equal(http.StatusBadRequest, resp.StatusCode)

	// A real reset succeeds and reports a fresh config path.
	resp = doHTTP(t, http.MethodPost, baseURL+"/__e2e/reset", nil)
	var resetInfo e2eServerInfo
	require.NoError(json.NewDecoder(resp.Body).Decode(&resetInfo))
	resp.Body.Close()
	require.Equal(http.StatusOK, resp.StatusCode)
	assert.Equal(infoBefore.BaseURL, resetInfo.BaseURL, "reset must keep the listener and port")
	assert.NotEqual(infoBefore.ConfigPath, resetInfo.ConfigPath, "reset must rebuild the seeded config")

	// The mutation must not survive into the rebuilt state.
	detail := getJSON(t, baseURL+"/api/v1/pulls/github/acme/widgets/1")
	mr, ok := detail["merge_request"].(map[string]any)
	require.True(ok, "detail payload missing merge_request")
	assert.Equal(seededCIStatus, mr["CIStatus"], "seeded CI state must be restored after reset")

	// Option overrides apply to the rebuilt state.
	resp = doHTTP(
		t,
		http.MethodPost,
		baseURL+"/__e2e/reset",
		strings.NewReader(`{"default_platform_host":"ghe.example.com"}`),
	)
	resp.Body.Close()
	require.Equal(http.StatusOK, resp.StatusCode)
	repos := getJSONList(t, baseURL+"/api/v1/repos")
	foundEnterprise := false
	for _, repo := range repos {
		row, ok := repo.(map[string]any)
		if !ok {
			continue
		}
		if row["Owner"] == "enterprise" && row["Name"] == "service" {
			foundEnterprise = true
		}
	}
	assert.True(foundEnterprise, "host override must reseed the enterprise repo set")

	cancel()
	select {
	case runErr := <-done:
		require.NoError(runErr)
	case <-time.After(10 * time.Second):
		require.Fail("run() did not exit within 10s of cancellation")
	}
}

func TestResetStopsOldPrivateTmuxServerBeforeReturning(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}
	require := require.New(t)
	// unix socket path length requires a short OS temp root
	tmuxDir, err := os.MkdirTemp("/tmp", "kf-e2e-tmux-")
	require.NoError(err)
	t.Cleanup(func() { _ = os.RemoveAll(tmuxDir) })
	t.Setenv(e2eTmuxDirEnv, tmuxDir)

	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	serverInfoFile := filepath.Join(t.TempDir(), "server-info.json")
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, 0, defaultRoborevEndpoint, serverInfoFile, "github.com", false, false, "", "", false, nil)
	}()
	info := waitForServerInfo(t, serverInfoFile, done)
	oldTmuxCommand := startPrivateE2ETmuxServer(t, info.ConfigPath)

	resp := doHTTP(t, http.MethodPost, info.BaseURL+"/__e2e/reset", nil)
	resp.Body.Close()
	require.Equal(http.StatusOK, resp.StatusCode)
	requirePrivateTmuxServerStopped(t, oldTmuxCommand)

	cancel()
	select {
	case runErr := <-done:
		require.NoError(runErr)
	case <-time.After(10 * time.Second):
		require.Fail("run() did not exit within 10s of cancellation")
	}
}

func startPrivateE2ETmuxServer(t *testing.T, configPath string) []string {
	t.Helper()
	cfg, err := config.Load(configPath)
	require.NoError(t, err)
	tmuxCommand := cfg.TmuxCommand()
	require.True(t, isOwnedE2ETmuxCommand(tmuxCommand))
	args := append([]string{}, tmuxCommand[1:]...)
	args = append(args, "new-session", "-d", "-s", "forge-e2e-shutdown-test", "sleep 30")
	stop, err := testTmux.start(tmuxCommand, args, nil)
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, stop())
	})
	return testTmuxCommandIdentity(tmuxCommand)
}

func requirePrivateTmuxServerStopped(t *testing.T, tmuxCommand []string) {
	t.Helper()
	args := append([]string{}, tmuxCommand[1:]...)
	args = append(args, "list-sessions")
	output, err := procutil.Command(tmuxCommand[0], args...).CombinedOutput()
	require.Error(t, err, "private tmux server still accepts commands: %s", output)
}

func readInfoFile(t *testing.T, path string) e2eServerInfo {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var info e2eServerInfo
	require.NoError(t, json.Unmarshal(data, &info))
	return info
}

func getJSON(t *testing.T, url string) map[string]any {
	t.Helper()
	resp := doHTTP(t, http.MethodGet, url, nil)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var payload map[string]any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&payload))
	return payload
}

func getJSONList(t *testing.T, url string) []any {
	t.Helper()
	resp := doHTTP(t, http.MethodGet, url, nil)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var payload []any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&payload))
	return payload
}

func doHTTP(t *testing.T, method, rawURL string, body io.Reader) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, rawURL, body)
	require.NoError(t, err)
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	require.NoError(t, err)
	return resp
}

func TestMarkdownVideoFixtureServesWebMClipAsWebM(t *testing.T) {
	assets, err := web.Assets()
	require.NoError(t, err)
	clipPath := filepath.Join(t.TempDir(), "demo.webm")
	require.NoError(t, os.WriteFile(clipPath, []byte("webm"), 0o600))
	state, err := buildAppState(t.Context(), assets, appOptions{
		roborevEndpoint: defaultRoborevEndpoint,
		markdownVideo:   clipPath,
	})
	require.NoError(t, err)
	t.Cleanup(state.close)

	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet,
		"http://127.0.0.1/api/v1/repo/github/acme/widgets/markdown-media?source="+
			url.QueryEscape("https://github.com/user-attachments/assets/e2e-demo-video"), nil)
	recorder := httptest.NewRecorder()
	state.handler.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	assert.Equal(t, "video/webm", recorder.Header().Get("Content-Type"))
}

func TestMarkdownVideoFixtureServesRanges(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	assets, err := web.Assets()
	require.NoError(err)
	clip := make([]byte, 100)
	for i := range clip {
		clip[i] = byte(i)
	}
	clipPath := filepath.Join(t.TempDir(), "demo.mp4")
	require.NoError(os.WriteFile(clipPath, clip, 0o600))

	state, err := buildAppState(t.Context(), assets, appOptions{
		roborevEndpoint: defaultRoborevEndpoint,
		markdownVideo:   clipPath,
	})
	require.NoError(err)
	t.Cleanup(state.close)

	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet,
		"http://127.0.0.1/api/v1/repo/github/acme/widgets/markdown-media?source="+
			url.QueryEscape("https://github.com/user-attachments/assets/e2e-demo-video"), nil)
	request.Header.Set("Range", "bytes=10-19")
	recorder := httptest.NewRecorder()
	state.handler.ServeHTTP(recorder, request)

	require.Equal(http.StatusPartialContent, recorder.Code, recorder.Body.String())
	assert.Equal("video/mp4", recorder.Header().Get("Content-Type"))
	assert.Equal("bytes 10-19/100", recorder.Header().Get("Content-Range"))
	assert.Equal([]byte{10, 11, 12, 13, 14, 15, 16, 17, 18, 19}, recorder.Body.Bytes())

	repo, err := state.database.GetRepoByIdentity(t.Context(), db.GitHubRepoIdentity("github.com", "acme", "widgets"))
	require.NoError(err)
	require.NotNil(repo)
	issue, err := state.database.GetIssueByRepoIDAndNumber(t.Context(), repo.ID, e2eMarkdownVideoIssueNumber)
	require.NoError(err)
	require.NotNil(issue)
	assert.Contains(issue.Body, "\n\nhttps://github.com/user-attachments/assets/e2e-demo-video\n\n")
}

func TestMarkdownVideoFixtureAbsentWithoutFlag(t *testing.T) {
	require := require.New(t)
	assets, err := web.Assets()
	require.NoError(err)
	state, err := buildAppState(t.Context(), assets, appOptions{roborevEndpoint: defaultRoborevEndpoint})
	require.NoError(err)
	t.Cleanup(state.close)

	repo, err := state.database.GetRepoByIdentity(t.Context(), db.GitHubRepoIdentity("github.com", "acme", "widgets"))
	require.NoError(err)
	require.NotNil(repo)
	issue, err := state.database.GetIssueByRepoIDAndNumber(t.Context(), repo.ID, e2eMarkdownVideoIssueNumber)
	require.NoError(err)
	assert.Nil(t, issue)
}

func TestRunRejectsMarkdownVideoInterruptWithoutClip(t *testing.T) {
	err := run(t.Context(), 0, defaultRoborevEndpoint, "", "github.com", false, false, "", "", true, nil)
	require.ErrorContains(t, err, "-markdown-video-interrupt needs -markdown-video")
}

func TestBuildAppStateFixedNowFreezesTimestamps(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)

	_, err := parseFixedNow("not-a-timestamp")
	require.Error(err)

	fixed := time.Date(2026, 4, 28, 12, 0, 0, 0, time.UTC)
	assets, err := web.Assets()
	require.NoError(err)
	state, err := buildAppState(t.Context(), assets, appOptions{
		roborevEndpoint: defaultRoborevEndpoint,
		fixedNow:        &fixed,
	})
	require.NoError(err)
	t.Cleanup(state.close)

	repo, err := state.database.GetRepoByIdentity(t.Context(), db.GitHubRepoIdentity("github.com", "acme", "widgets"))
	require.NoError(err)
	require.NotNil(repo)

	pr, err := state.database.GetMergeRequestByRepoIDAndNumber(t.Context(), repo.ID, 1)
	require.NoError(err)
	require.NotNil(pr)
	assert.Equal(time.Date(2026, 4, 18, 12, 0, 0, 0, time.UTC), pr.CreatedAt.UTC())
	assert.Equal(time.Date(2026, 4, 28, 10, 0, 0, 0, time.UTC), pr.UpdatedAt.UTC())

	rr := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://127.0.0.1/api/v1/rate-limits", nil)
	state.handler.ServeHTTP(rr, req)
	require.Equal(http.StatusOK, rr.Code, rr.Body.String())
	var rates struct {
		ProviderPools map[string]struct {
			REST struct {
				Remaining int    `json:"remaining"`
				ResetAt   string `json:"reset_at"`
				Known     bool   `json:"known"`
			} `json:"rest"`
			GraphQL struct {
				Remaining int    `json:"remaining"`
				ResetAt   string `json:"reset_at"`
				Known     bool   `json:"known"`
			} `json:"graphql"`
		} `json:"provider_pools"`
		LocalCeilings map[string]struct {
			ResetAt string `json:"reset_at"`
		} `json:"local_ceilings"`
	}
	require.NoError(json.Unmarshal(rr.Body.Bytes(), &rates))
	pool, ok := rates.ProviderPools["github.com"]
	require.True(ok, "missing github.com pool: %+v", rates.ProviderPools)
	assert.True(pool.REST.Known)
	assert.Equal(4200, pool.REST.Remaining)
	assert.Equal("2026-04-28T12:45:00Z", pool.REST.ResetAt)
	assert.True(pool.GraphQL.Known)
	assert.Equal(4800, pool.GraphQL.Remaining)
	assert.Equal("2026-04-28T12:40:00Z", pool.GraphQL.ResetAt)
	ceiling, ok := rates.LocalCeilings["github.com"]
	require.True(ok, "missing github.com ceiling: %+v", rates.LocalCeilings)
	assert.Equal("2026-04-28T13:00:00Z", ceiling.ResetAt)

	require.NoError(state.database.InsertWorkspace(t.Context(), &db.Workspace{
		ID:              "ws-fixed-now",
		Platform:        "github",
		PlatformHost:    "github.com",
		RepoOwner:       "acme",
		RepoName:        "widgets",
		ItemType:        db.WorkspaceItemTypePullRequest,
		ItemNumber:      1,
		ItemKey:         "1",
		GitHeadRef:      "feature/caching",
		WorkspaceBranch: "feature/caching",
		WorktreePath:    filepath.Join(state.worktreeDir, "ws-fixed-now"),
		Status:          "ready",
		CreatedAt:       fixed,
	}))
	ws, err := state.database.GetWorkspace(t.Context(), "ws-fixed-now")
	require.NoError(err)
	require.NotNil(ws)
	assert.Equal(fixed, ws.CreatedAt.UTC())
}

func TestE2EServerMainIgnoresCallerGitSettings(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and launches the e2e server")
	}
	if runtime.GOOS == "windows" {
		t.Skip("the server's scratch directory follows TMPDIR only on POSIX")
	}
	require := require.New(t)
	root := gitfixture.ScratchDir(t)
	hooks := filepath.Join(root, "hooks")
	require.NoError(os.Mkdir(hooks, 0o755))
	marker := filepath.Join(root, "hook-ran")
	hook := "#!/bin/sh\ntouch \"$TEST_GIT_HOOK_MARKER\"\n"
	require.NoError(os.WriteFile(filepath.Join(hooks, "pre-commit"), []byte(hook), 0o755))
	config := filepath.Join(root, "global.gitconfig")
	runner := gitsafe.Runner()
	_, stderr, err := runner.Run(t.Context(), root, nil, "config", "--file", config, "core.hooksPath", hooks)
	require.NoError(err, string(stderr))
	home := filepath.Join(root, "home")
	xdg := filepath.Join(root, "xdg")
	require.NoError(os.MkdirAll(filepath.Join(xdg, "git"), 0o755))
	require.NoError(os.Mkdir(home, 0o755))
	require.NoError(os.WriteFile(filepath.Join(xdg, "git", "ignore"), []byte("README.md\n"), 0o600))

	// Prove the caller's Git settings affect a repository.
	runner.Env = append(runner.Env, "GIT_CONFIG_GLOBAL="+config, "TEST_GIT_HOOK_MARKER="+marker, "HOME="+home, "XDG_CONFIG_HOME="+xdg)
	_, stderr, err = runner.Run(t.Context(), root, nil, "init", "control")
	require.NoError(err, string(stderr))
	ignored, err := runner.Output(t.Context(), filepath.Join(root, "control"), "check-ignore", "README.md")
	require.NoError(err)
	require.Equal("README.md", strings.TrimSpace(string(ignored)))
	_, stderr, err = runner.Run(t.Context(), filepath.Join(root, "control"), nil,
		"-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--allow-empty", "-m", "control")
	require.NoError(err, string(stderr))
	require.FileExists(marker)
	require.NoError(os.Remove(marker))

	binary, err := os.Executable()
	require.NoError(err)

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	t.Cleanup(cancel)
	infoFile := filepath.Join(root, "server-info.json")
	tempRoot := filepath.Join(root, "tmp")
	require.NoError(os.Mkdir(tempRoot, 0o700))
	cmd := procutil.CommandContext(ctx, binary, "-server-info-file", infoFile)
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return cmd.Process.Signal(syscall.SIGTERM)
	}
	cmd.WaitDelay = 15 * time.Second
	cmd.Env = append(os.Environ(), runMainEnv+"=1", "GIT_CONFIG_GLOBAL="+config, "TEST_GIT_HOOK_MARKER="+marker, "HOME="+home, "XDG_CONFIG_HOME="+xdg, "TMPDIR="+tempRoot)
	cmd.Stderr = os.Stderr
	require.NoError(cmd.Start())
	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
		close(done)
	}()
	stopped := false
	stopServer := func() (error, bool) {
		if stopped {
			return nil, true
		}
		stopped = true
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case runErr := <-done:
			return runErr, true
		case <-time.After(15 * time.Second):
			_ = cmd.Process.Kill()
			return <-done, false
		}
	}
	// Shut down gracefully before t.TempDir cleanup so background monitors
	// (such as gh auth token writing under HOME) exit before root is removed.
	t.Cleanup(func() {
		_, _ = stopServer()
	})
	waitForServerInfo(t, infoFile, done)
	_, err = os.Stat(marker)
	require.ErrorIs(err, os.ErrNotExist)
	runErr, graceful := stopServer()
	require.True(graceful, "e2e-server did not exit within 15s of SIGTERM")
	require.NoError(runErr)
}

func TestE2EServerBlocksRemoteGitClonesAndHydratesToolsPR2(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	assets, err := web.Assets()
	require.NoError(err)
	state, err := buildAppState(t.Context(), assets, appOptions{roborevEndpoint: defaultRoborevEndpoint})
	require.NoError(err)
	t.Cleanup(state.close)

	cloneErr := state.clones.EnsureClone(
		t.Context(), "github", "github.com", "acme", "tools", "https://github.com/acme/tools.git",
	)
	require.Error(cloneErr)
	assert.Contains(cloneErr.Error(), "remote git transport disabled")

	syncReq := httptest.NewRequestWithContext(
		t.Context(), http.MethodPost, "http://127.0.0.1/api/v1/pulls/github/acme/tools/2/sync/async", nil,
	)
	syncRec := httptest.NewRecorder()
	state.handler.ServeHTTP(syncRec, syncReq)
	require.Equal(http.StatusAccepted, syncRec.Code, syncRec.Body.String())

	require.Eventually(func() bool {
		getReq := httptest.NewRequestWithContext(
			t.Context(), http.MethodGet, "http://127.0.0.1/api/v1/pulls/github/acme/tools/2", nil,
		)
		getRec := httptest.NewRecorder()
		state.handler.ServeHTTP(getRec, getReq)
		if getRec.Code != http.StatusOK {
			return false
		}
		var detail struct {
			DetailLoaded bool `json:"detail_loaded"`
		}
		return json.Unmarshal(getRec.Body.Bytes(), &detail) == nil && detail.DetailLoaded
	}, 5*time.Second, 20*time.Millisecond, "acme/tools#2 should hydrate locally without remote git network access")
}

func TestOpenE2EDatabaseUsesEphemeralSyncAndIsolatesCopies(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	ctx := t.Context()

	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	_, err := openE2EDatabase(canceledCtx, filepath.Join(t.TempDir(), "canceled.db"))
	require.ErrorIs(err, context.Canceled)

	first, err := openE2EDatabase(ctx, filepath.Join(t.TempDir(), "first.db"))
	require.NoError(err)
	t.Cleanup(func() { require.NoError(first.Close()) })

	var syncMode int64
	require.NoError(first.WriteDB().QueryRowContext(ctx, "PRAGMA synchronous").Scan(&syncMode))
	assert.Zero(syncMode, "e2e fixture database must run with PRAGMA synchronous=OFF")

	identity := db.GitHubRepoIdentity("github.com", "acme", "isolated-template")
	identity.Key = platform.RepositoryIDKey(987654)
	_, err = e2eObserveRepo(ctx, first, identity)
	require.NoError(err)

	second, err := openE2EDatabase(ctx, filepath.Join(t.TempDir(), "second.db"))
	require.NoError(err)
	t.Cleanup(func() { require.NoError(second.Close()) })

	require.NoError(second.WriteDB().QueryRowContext(ctx, "PRAGMA synchronous").Scan(&syncMode))
	assert.Zero(syncMode, "copied e2e fixture database must also run with PRAGMA synchronous=OFF")

	leaked, err := second.GetRepoByIdentity(ctx, identity)
	require.NoError(err)
	assert.Nil(leaked, "mutations in one fixture database must not appear in another copy")
}
