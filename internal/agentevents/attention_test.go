package agentevents

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAttentionWorking(t *testing.T) {
	now := time.Date(2026, 12, 20, 1, 0, 0, 0, time.UTC)
	threshold := 20 * time.Minute
	for _, tc := range []struct {
		state      string
		age, after time.Duration
		want       bool
	}{
		{"working", threshold, threshold, true},
		{"working", threshold - time.Second, threshold, false},
		{"working", -time.Second, threshold, false},
		{"working", time.Hour, 0, false},
		{"waiting", time.Hour, threshold, false},
		{"idle", time.Hour, threshold, false},
		{"input", time.Hour, threshold, false},
		{"approval", time.Hour, threshold, false},
		{"done", time.Hour, threshold, false},
	} {
		assert.Equal(t, tc.want, possibleStall(Session{State: tc.state, UpdatedAt: now.Add(-tc.age)}, now, tc.after), tc)
	}
	assert.False(t, possibleStall(Session{State: "working"}, now, threshold))
}

func TestAttentionLinkedChecks(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	const repoA = `{"provider":"github","platform_host":"a.example","platform_repo_id":1,"repo_path":"team/project"}`
	const repoB = `{"provider":"github","platform_host":"b.example","platform_repo_id":1,"repo_path":"team/project"}`
	const cloud = `{"provider":"bitbucket","platform_host":"bitbucket.org","bitbucket_repository_uuid":"5a4d22a4-d31c-42a9-8bfd-2a17f3e7ea71","repo_path":"team/project"}`
	const head = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const pushed = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	var stage atomic.Int32
	var reads atomic.Int32
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(http.MethodGet, r.Method)
		pass := stage.Load()
		switch r.URL.Path {
		case "/api/v1/workspaces/w1/agent-sessions":
			_, _ = io.WriteString(w, reports)
		case "/api/v1/workspaces/w1/targets":
			if pass == 0 {
				_, _ = io.WriteString(w, `{"targets":[]}`)
				return
			}
			if pass == 6 {
				http.Error(w, "private", http.StatusServiceUnavailable)
				return
			}
			_, _ = fmt.Fprintf(w, `{"targets":[{"type":"issue","number":42},{"type":"pr","number":42,"repo":%s},{"type":"pr","number":42,"repo":%s},{"type":"pr","number":42,"repo":%s},{"type":"pr","number":42,"repo":%s}]}`, repoB, repoA, repoA, cloud)
		case "/api/v1/pulls":
			reads.Add(1)
			q := r.URL.Query()
			assert.Equal("42", q.Get("numbers"))
			assert.Equal("open", q.Get("state"))
			assert.Equal("failed_ci", q.Get("attributes"))
			var repo string
			switch q.Get("repo") {
			case "github|a.example/team/project":
				repo = repoA
			case "github|b.example/team/project":
				repo = repoB
			case "bitbucket|bitbucket.org/team/project":
				repo = cloud
			default:
				assert.Fail("unscoped pull request")
			}
			if pass == 3 {
				_, _ = io.WriteString(w, "[]")
				return
			}
			sha := head
			observed := `"2026-01-02T00:00:00Z"`
			switch pass {
			case 2:
				observed = `"2026-01-02T01:00:00Z"`
			case 4:
				sha = pushed
			case 5:
				observed = "null"
			case 7:
				if repo == repoA {
					repo = repoB
				} else {
					repo = repoA
				}
			}
			_, _ = fmt.Fprintf(w, `[{"Number":42,"State":"open","repo":%s,"platform_head_sha":%q,"ci_observed_at":%s,"Title":"private"}]`, repo, sha, observed)
		default:
			assert.Fail("unexpected request", r.URL.Path)
		}
	})
	var out bytes.Buffer
	watch := watcher{opts: Options{Workspaces: []string{"w1"}}, previous: make(map[string]Snapshot), output: jsontext.NewEncoder(&out)}
	for i := range int32(8) {
		stage.Store(i)
		require.NoError(watch.refresh(t.Context(), client, "change"))
		if i == 1 {
			assert.Equal(int32(3), reads.Load())
		}
	}
	assert.NotContains(out.String(), "private")
	assert.Contains(out.String(), `"bitbucket_repository_uuid":"5a4d22a4-d31c-42a9-8bfd-2a17f3e7ea71"`)
	var snapshots []Snapshot
	for line := range strings.Lines(out.String()) {
		var snapshot Snapshot
		require.NoError(json.Unmarshal([]byte(line), &snapshot))
		snapshots = append(snapshots, snapshot)
	}
	require.Len(snapshots, 7)
	assert.Empty(snapshots[0].Failures)
	require.Len(snapshots[1].Failures, 3)
	for _, failure := range snapshots[1].Failures {
		assert.Equal(head, failure.HeadSHA)
		assert.True(failure.Repo.Valid())
	}
	assert.Empty(snapshots[2].Failures)
	require.Len(snapshots[3].Failures, 3)
	assert.Equal(pushed, snapshots[3].Failures[0].HeadSHA)
	for _, snapshot := range snapshots[4:] {
		assert.Empty(snapshot.Failures)
		require.Len(snapshot.Unknown, 1)
		assert.Equal("ci", snapshot.Unknown[0].Component)
		assert.Len(snapshot.Sessions, 2)
	}
	assert.Equal(503, snapshots[5].Unknown[0].HTTPStatus)
}

func TestAttentionRefreshHints(t *testing.T) {
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for _, event := range []string{"workspace_pr_associated", "workspace_pushed_head_changed", "pr_ci_refreshed", "pr_detail_refreshed", "data_changed"} {
		pending := make(chan hint, 1)
		stream := "id: 13\nevent: " + event + "\ndata: {}\n\n"
		require.ErrorIs(t, readStream(strings.NewReader(stream), pending, timer), ErrDisconnected)
		require.Len(t, pending, 1, event)
		assert.False(t, (<-pending).stale, event)
	}
}
