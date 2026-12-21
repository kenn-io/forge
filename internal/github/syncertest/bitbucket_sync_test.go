package syncertest

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/platform"
	"go.kenn.io/forge/platform/bitbucket"
	"go.kenn.io/forge/platform/bitbucketdc"
)

type staticBitbucketToken string

func (s staticBitbucketToken) Token(context.Context) (string, error) { return string(s), nil }

func (staticBitbucketToken) Invalidate(string) {}

func TestBitbucketDirectRefreshStoresCurrentReviewDecision(t *testing.T) {
	t.Parallel()

	const (
		approved         = "approved"
		changesRequested = "changes requested"
		withdrawn        = "withdrawn"
	)
	tests := []struct {
		name      string
		host      string
		newClient func(http.RoundTripper) (platform.Provider, error)
		repoJSON  string
		pullJSON  string
		// reviews maps each review state to the reviewer record a single
		// pull request response carries for it.
		reviews map[string]string
	}{
		{
			name: "data center", host: "bitbucket.example.com",
			newClient: func(transport http.RoundTripper) (platform.Provider, error) {
				return bitbucketdc.NewClient("bitbucket.example.com", staticBitbucketToken("token"), transport, nil)
			},
			repoJSON: `{"id":42,"slug":"widgets","project":{"key":"PROJECT"}}`,
			pullJSON: `{"id":7,"state":"OPEN","title":"Example","createdDate":1788220800000,"updatedDate":1788220800000,
				"fromRef":{"id":"refs/heads/feature","latestCommit":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
				"toRef":{"id":"refs/heads/main","latestCommit":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},
				"reviewers":[%s]}`,
			reviews: map[string]string{
				approved:         `{"user":{"id":101,"name":"reviewer"},"role":"REVIEWER","approved":true,"status":"APPROVED"}`,
				changesRequested: `{"user":{"id":101,"name":"reviewer"},"role":"REVIEWER","approved":false,"status":"NEEDS_WORK"}`,
				withdrawn:        `{"user":{"id":101,"name":"reviewer"},"role":"REVIEWER","approved":false,"status":"UNAPPROVED"}`,
			},
		},
		{
			name: "cloud", host: platform.DefaultBitbucketHost,
			newClient: func(transport http.RoundTripper) (platform.Provider, error) {
				return bitbucket.NewClient(platform.DefaultBitbucketHost, staticBitbucketToken("token"), transport, nil)
			},
			repoJSON: `{"uuid":"{11111111-1111-4111-8111-111111111111}","full_name":"PROJECT/widgets"}`,
			pullJSON: `{"id":7,"state":"OPEN","title":"Example","created_on":"2026-09-01T00:00:00Z","updated_on":"2026-09-01T00:00:00Z",
				"source":{"branch":{"name":"feature"},"commit":{"hash":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}},
				"destination":{"branch":{"name":"main"},"commit":{"hash":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}},
				"participants":[%s]}`,
			reviews: map[string]string{
				approved:         `{"user":{"uuid":"{22222222-2222-4222-8222-222222222222}"},"role":"REVIEWER","approved":true,"state":"approved"}`,
				changesRequested: `{"user":{"uuid":"{22222222-2222-4222-8222-222222222222}"},"role":"REVIEWER","approved":false,"state":"changes_requested"}`,
				withdrawn:        `{"user":{"uuid":"{22222222-2222-4222-8222-222222222222}"},"role":"REVIEWER","approved":false,"state":null}`,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			ctx := t.Context()
			database := openTestDB(t)
			var review string
			client, err := tt.newClient(platform.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
				body := `{"values":[],"isLastPage":true}`
				switch path.Base(r.URL.Path) {
				case "widgets", "{11111111-1111-4111-8111-111111111111}":
					body = tt.repoJSON
				case "7":
					body = fmt.Sprintf(tt.pullJSON, tt.reviews[review])
				}
				return &http.Response{
					StatusCode: http.StatusOK, Header: make(http.Header),
					Body: io.NopCloser(strings.NewReader(body)), Request: r,
				}, nil
			}))
			require.NoError(err)
			registry, err := platform.NewRegistry(client)
			require.NoError(err)
			syncer := ghclient.NewSyncerWithRegistry(registry, database, nil, []ghclient.RepoRef{{
				Platform: platform.KindBitbucket, PlatformHost: tt.host, Owner: "PROJECT", Name: "widgets",
			}}, time.Minute, nil, nil)

			for _, step := range []struct{ review, want string }{
				{approved, "APPROVED"},
				{changesRequested, "CHANGES_REQUESTED"},
				{approved, "APPROVED"},
				{withdrawn, ""},
			} {
				review = step.review
				require.NoError(syncer.SyncMROnProvider(
					ctx, platform.KindBitbucket, tt.host, "PROJECT", "widgets", 7,
				))
				stored, err := database.GetMergeRequest(ctx, "bitbucket", tt.host, "PROJECT", "widgets", 7)
				require.NoError(err)
				require.NotNil(stored)
				assert.Equal(t, step.want, stored.ReviewDecision, "after the review is %s", step.review)
			}
		})
	}
}
