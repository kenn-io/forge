package github

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
)

func TestLiveReviewThreadGraphQLQueriesValidateAgainstGitHub(t *testing.T) {
	if os.Getenv("KENN_FORGE_LIVE_GITHUB_TESTS") != "1" {
		t.Skip("set KENN_FORGE_LIVE_GITHUB_TESTS=1 to validate against GitHub")
	}
	token := strings.TrimSpace(os.Getenv("KENN_FORGE_GITHUB_TOKEN"))
	if token == "" {
		token = strings.TrimSpace(os.Getenv("GITHUB_TOKEN"))
	}
	if token == "" {
		t.Skip("set KENN_FORGE_GITHUB_TOKEN or GITHUB_TOKEN to validate against GitHub")
	}

	require := require.New(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	httpClient := oauth2.NewClient(
		t.Context(),
		oauth2.StaticTokenSource(&oauth2.Token{AccessToken: token}),
	)
	client, err := NewClient(ClientConfig{
		Host: "github.com", Read: httpClient, Write: httpClient,
		Notifications: httpClient, Clock: time.Now,
	})
	require.NoError(err)

	issues, _, _, err := client.ListInventoryIssuesPage(ctx, "kenn-io", "forge", "created", "", "")
	require.NoError(err, "archive issue GraphQL query should validate against GitHub")
	require.NotEmpty(issues)
	require.NotNil(issues[0].AuthorAssociation) //nolint:staticcheck // This is a GraphQL detail result.
	threads, _, _, err := client.ListInventoryReviewThreadsPage(
		ctx, "github.com", "kenn-io", "forge", 830, "",
	)
	require.NoError(err, "review-thread GraphQL query should validate against GitHub")
	require.NotEmpty(threads, "live review fixture should contain a review thread")
	require.NotEmpty(threads[0].Comments, "live review fixture should contain a review comment")
	require.NotNil(threads[0].Comments[0].AuthorAssociation, "review authors retain their repository association")
	require.False(threads[0].Comments[0].CreatedAt.IsZero(),
		"review-thread GraphQL query should return comment creation time")
	require.False(threads[0].Comments[0].UpdatedAt.IsZero(),
		"review-thread GraphQL query should return comment update time")

	comments, _, _, err := client.listReviewThreadCommentsPage(
		ctx, "kenn-io", "forge", 830,
		githubArchiveReviewCursor{
			Host: "github.com", Owner: "kenn-io", Repo: "forge", Number: 830,
			Phase: "comments", Thread: archiveReviewThreadCursor(threads[0]),
		},
	)
	require.NoError(err, "review-thread comment GraphQL query should validate against GitHub")
	require.NotEmpty(comments, "live review fixture should return its review thread")
	require.NotEmpty(comments[0].Comments, "live review fixture should contain a review comment")
	require.NotNil(comments[0].Comments[0].AuthorAssociation, "paginated comments retain association")
	require.False(comments[0].Comments[0].CreatedAt.IsZero(),
		"paginated review-comment query should return creation time")
	require.False(comments[0].Comments[0].UpdatedAt.IsZero(),
		"paginated review-comment query should return update time")

	var autoMergeState struct {
		Errors []graphQLError `json:"errors"`
	}
	require.NoError(client.postWriteGraphQL(ctx, graphQLRequest{
		Query:     pullRequestAutoMergeStateQuery,
		Variables: map[string]any{"owner": "kenn-io", "repo": "forge", "number": 830},
	}, &autoMergeState))
	require.Empty(autoMergeState.Errors, "auto-merge state query should validate against GitHub")

	// A pull request ID that resolves to nothing lets GitHub validate the
	// auto-merge mutation without enabling it anywhere: a document GitHub
	// rejects fails validation before it can look the ID up.
	var autoMerge struct {
		Errors []graphQLError `json:"errors"`
	}
	require.NoError(client.postWriteGraphQL(ctx, graphQLRequest{
		Query: enablePullRequestAutoMergeMutation,
		Variables: map[string]any{
			"pullRequestId": "PR_doesnotexist", "mergeMethod": "SQUASH",
			"commitHeadline": nil, "commitBody": nil, "expectedHeadOid": nil,
		},
	}, &autoMerge))
	require.Len(autoMerge.Errors, 1)
	require.Equal("NOT_FOUND", autoMerge.Errors[0].Type,
		"auto-merge mutation should validate and fail only on the missing pull request")

	var disable struct {
		Errors []graphQLError `json:"errors"`
	}
	require.NoError(client.postWriteGraphQL(ctx, graphQLRequest{
		Query:     disablePullRequestAutoMergeMutation,
		Variables: map[string]any{"pullRequestId": "PR_doesnotexist"},
	}, &disable))
	require.Len(disable.Errors, 1)
	require.Equal("NOT_FOUND", disable.Errors[0].Type,
		"disable auto-merge mutation should validate and fail only on the missing pull request")

	var stackState struct {
		Errors []graphQLError `json:"errors"`
	}
	require.NoError(client.postWriteGraphQL(ctx, graphQLRequest{
		Query:     pullRequestStackAutoMergeStateQuery,
		Variables: map[string]any{"owner": "kenn-io", "repo": "forge", "number": 830},
	}, &stackState))
	require.Empty(stackState.Errors, "stack auto-merge state query should validate against GitHub")

	for name, mutation := range map[string]string{
		"enable stack auto-merge":  enableStackAutoMergeMutation,
		"disable stack auto-merge": disableStackAutoMergeMutation,
	} {
		var stackMutation struct {
			Errors []graphQLError `json:"errors"`
		}
		require.NoError(client.postWriteGraphQL(ctx, graphQLRequest{
			Query: mutation,
			Variables: map[string]any{
				"pullRequestId": "PR_doesnotexist", "mergeMethod": "SQUASH",
				"commitHeadline": nil, "commitBody": nil, "expectedHeadOid": nil,
			},
		}, &stackMutation))
		require.Len(stackMutation.Errors, 1, name)
		require.Equal("NOT_FOUND", stackMutation.Errors[0].Type,
			"%s mutation should validate and fail only on the missing pull request", name)
	}

	var entry struct {
		Errors []graphQLError `json:"errors"`
	}
	require.NoError(client.postWriteGraphQL(ctx, graphQLRequest{
		Query:     pullRequestNodeIDQuery,
		Variables: map[string]any{"owner": "kenn-io", "repo": "forge", "number": 830},
	}, &entry))
	require.Empty(entry.Errors, "pull request node ID query should validate against GitHub")

	var dequeue struct {
		Errors []graphQLError `json:"errors"`
	}
	require.NoError(client.postWriteGraphQL(ctx, graphQLRequest{
		Query:     dequeuePullRequestMutation,
		Variables: map[string]any{"id": "PR_doesnotexist"},
	}, &dequeue))
	require.Len(dequeue.Errors, 1)
	require.Equal("NOT_FOUND", dequeue.Errors[0].Type,
		"dequeue mutation should validate and fail only on the missing pull request")
}
