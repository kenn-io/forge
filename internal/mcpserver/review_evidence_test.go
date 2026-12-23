package mcpserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestItemReviewEvidence(t *testing.T) {
	t.Parallel()
	a := strings.Repeat("a", 40)
	b := a[:7] + strings.Repeat("b", 33)
	old := DetailEvent{EventType: "review_comment", ReviewThread: &ReviewThread{ID: "10", DiffHeadSHA: a, Resolved: true}}
	current := DetailEvent{EventType: "review_comment", ReviewThread: &ReviewThread{ID: "2", DiffHeadSHA: b}}
	backend := &fakeBackend{getPullFn: func(context.Context, ItemIdentity) (PullDetail, error) {
		return PullDetail{
			Pull:              &Pull{HeadSHA: b, ReviewDecision: "APPROVED", Repository: testRepository()},
			ReadReviewThreads: true, DetailLoaded: true, DetailFetchedAt: "2026-12-19T01:02:03Z",
			Events: []DetailEvent{current, old, old, {EventType: "review_comment"}},
		}, nil
	}}
	s := newMCPTestServer(t, backend)
	item := itemRefInput{Type: "pr", Provider: "github", PlatformRepoID: 1001, Owner: "acme", Name: "widget", Number: 7}
	for show, count := range map[bool]int{false: 0, true: 1} {
		out, err := s.getItemContext(t.Context(), getItemContextInput{
			Item: item, IncludeReviewEvidence: true, IncludeEvents: &show, EventLimit: 1,
		})
		require.NoError(t, err)
		assert := assert.New(t)
		assert.Len(out.Events, count)
		assert.Equal(b, out.PullStatus.HeadSHA)
		assert.Equal(&contextReviewEvidence{
			ReadSupported: true, Incomplete: true,
			Threads: []ReviewThread{
				{ID: "10", DiffHeadSHA: a, Resolved: true, Revision: "stale"},
				{ID: "2", DiffHeadSHA: b, Revision: "current"},
			},
		}, out.ReviewEvidence)
	}

	assert.Zero(t, backend.getPullsCalls)

	item.Type = "issue"
	_, err := s.getItemContext(t.Context(), getItemContextInput{Item: item, IncludeReviewEvidence: true})
	require.ErrorContains(t, err, "include_review_evidence")
}

func TestItemReviewEvidenceCoverage(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("b", 40)
	a := DetailEvent{EventType: "review_comment", ReviewThread: &ReviewThread{ID: "1", DiffHeadSHA: head}}
	b := DetailEvent{EventType: "review_comment", ReviewThread: &ReviewThread{ID: "1", DiffHeadSHA: head, Resolved: true}}
	empty := []ReviewThread{}
	observed := []ReviewThread{{ID: "1", DiffHeadSHA: head, Revision: "current"}}
	const fetched = "2026-12-19T01:02:03Z"
	for _, tc := range []struct {
		name              string
		supported, loaded bool
		fetched           string
		events            []DetailEvent
		want              []ReviewThread
	}{
		{"no review events", true, true, fetched, nil, empty},
		{"ordinary comment", true, true, fetched, []DetailEvent{{EventType: "issue_comment"}}, empty},
		{"unsupported", false, true, fetched, []DetailEvent{a}, observed},
		{"unloaded", true, false, fetched, []DetailEvent{a}, observed},
		{"undated", true, true, "", []DetailEvent{a}, observed},
		{"missing ID", true, true, fetched, []DetailEvent{{EventType: "review_comment", ReviewThread: &ReviewThread{DiffHeadSHA: head}}}, empty},
		{"conflicting replies", true, true, fetched, []DetailEvent{a, b, a}, empty},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := reviewEvidence(PullDetail{
				Pull: &Pull{HeadSHA: head, ReviewDecision: "APPROVED"}, ReadReviewThreads: tc.supported,
				DetailLoaded: tc.loaded, DetailFetchedAt: tc.fetched, Events: tc.events,
			})
			assert.Equal(t, &contextReviewEvidence{
				ReadSupported: tc.supported, Incomplete: true, Threads: tc.want,
			}, got)
		})
	}
}

func TestItemReviewEvidenceRevision(t *testing.T) {
	t.Parallel()
	a := strings.Repeat("a", 40)
	b := strings.Repeat("b", 64)
	for _, tc := range []struct{ head, diff, want string }{
		{a, "", "unknown"},
		{"", a, "unknown"},
		{a, a[:7], "unknown"},
		{a[:7], a[:7], "unknown"},
		{a, strings.Repeat("0", 40), "unknown"},
		{strings.Repeat("g", 40), a, "unknown"},
		{a, b, "unknown"},
		{b, strings.ToUpper(b), "current"},
		{b, strings.Repeat("c", 64), "stale"},
	} {
		got := reviewEvidence(PullDetail{
			Pull: &Pull{HeadSHA: tc.head}, ReadReviewThreads: true,
			DetailLoaded: true, DetailFetchedAt: "2026-12-19T01:02:03Z",
			Events: []DetailEvent{{EventType: "review_comment", ReviewThread: &ReviewThread{ID: "1", DiffHeadSHA: tc.diff}}},
		})
		require.Len(t, got.Threads, 1)
		assert.Equal(t, tc.want, got.Threads[0].Revision, "head %q, diff %q", tc.head, tc.diff)
		assert.Equal(t, tc.want == "unknown", got.Incomplete)
	}
}

func TestItemReviewEvidenceHubOutage(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	hub := &fakeBackend{getPullFn: func(context.Context, ItemIdentity) (PullDetail, error) {
		return PullDetail{}, &Error{Kind: "unavailable", Code: "hubUnavailable", Message: "hub unavailable", Retryable: true}
	}}
	s := newMCPTestServer(t, NewFederatedBackend(hub, &fakeBackend{}))
	result, err := connectMCPTestSession(t, s).CallTool(t.Context(), &mcp.CallToolParams{
		Name: "kenn_forge_get_item_context",
		Arguments: map[string]any{
			"item":                    itemRefInput{Type: "pr", Provider: "github", PlatformRepoID: 1001, Owner: "acme", Name: "widget", Number: 7},
			"include_review_evidence": true,
		},
	})
	require.NoError(err)
	require.True(result.IsError)
	assert.Nil(t, result.StructuredContent)
	data, err := json.Marshal(result.Meta[toolErrorMetaKey])
	require.NoError(err)
	var got toolErrorEvidence
	require.NoError(json.Unmarshal(data, &got))
	assert.Equal(t, "hubUnavailable", got.Code)
	assert.True(t, got.Retryable)
}
