package github

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
)

// liveStackRepoEnv names a disposable repository for the stack auto-merge
// test. The test merges two pull requests into its default branch: the first
// adds a file and the second removes it, so the tree ends where it started.
// The repository must allow squash merges and auto-merge, and its default
// branch must require a status check that its CI reports on pull requests.
const liveStackRepoEnv = "KENN_FORGE_LIVE_GITHUB_STACK_REPO"

const liveStackPullStateQuery = `
query($owner: String!, $repo: String!, $number: Int!) {
  repository(owner: $owner, name: $repo) {
    pullRequest(number: $number) {
      id
      state
      mergedAt
      mergeStateStatus
      stack { number }
      autoMergeRequest { enabledAt }
      stackAutoMerge: autoMergeRequest(includeStack: true) { enabledAt }
    }
  }
}`

const liveEnableStackAutoMergeMutation = `
mutation($pullRequestId: ID!) {
  enablePullRequestAutoMerge(input: {pullRequestId: $pullRequestId, mergeMethod: SQUASH, includeStack: true}) {
    pullRequest {
      autoMergeRequest(includeStack: true) { enabledAt }
    }
  }
}`

type liveStackPullState struct {
	ID               string                   `json:"id"`
	State            string                   `json:"state"`
	MergedAt         *time.Time               `json:"mergedAt"`
	MergeStateStatus string                   `json:"mergeStateStatus"`
	Stack            *struct{ Number int }    `json:"stack"`
	AutoMergeRequest *graphQLAutoMergeRequest `json:"autoMergeRequest"`
	StackAutoMerge   *graphQLAutoMergeRequest `json:"stackAutoMerge"`
}

// TestLiveStackAutoMergeMergesTheWholeStack checks that GitHub's
// enablePullRequestAutoMerge with includeStack merges a native stack once its
// checks pass, which would let Forge drop its own wait-then-merge worker for
// stacked pull requests. It also records that the mutation Forge sends today,
// without includeStack, is still refused for a stacked pull request.
func TestLiveStackAutoMergeMergesTheWholeStack(t *testing.T) {
	if os.Getenv("KENN_FORGE_LIVE_GITHUB_TESTS") != "1" {
		t.Skip("set KENN_FORGE_LIVE_GITHUB_TESTS=1 to validate against GitHub")
	}
	owner, repo, ok := strings.Cut(strings.TrimSpace(os.Getenv(liveStackRepoEnv)), "/")
	if !ok || owner == "" || repo == "" {
		t.Skipf("set %s=owner/repo to a disposable repository", liveStackRepoEnv)
	}
	token := strings.TrimSpace(os.Getenv("KENN_FORGE_GITHUB_TOKEN"))
	if token == "" {
		token = strings.TrimSpace(os.Getenv("GITHUB_TOKEN"))
	}
	if token == "" {
		t.Skip("set KENN_FORGE_GITHUB_TOKEN or GITHUB_TOKEN to validate against GitHub")
	}

	require := require.New(t)
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Minute)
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
	rest := client.gh

	ghRepo, _, err := rest.Repositories.Get(ctx, owner, repo)
	require.NoError(err)
	require.True(ghRepo.GetAllowAutoMerge(), "the repository must allow auto-merge")
	base := ghRepo.GetDefaultBranch()
	baseRef, _, err := rest.Git.GetRef(ctx, owner, repo, "heads/"+base)
	require.NoError(err)

	run := time.Now().UTC().Format("20060102-150405")
	lower := "forge-live-stack-automerge/" + run + "-lower"
	upper := "forge-live-stack-automerge/" + run + "-upper"
	path := "forge-live-stack-automerge-" + run + ".txt"

	var pulls []int
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Minute)
		defer cleanupCancel()
		for _, number := range pulls {
			pr, _, err := rest.PullRequests.Get(cleanupCtx, owner, repo, number)
			if err == nil && pr.GetState() == "open" {
				_, _, _ = rest.PullRequests.Edit(cleanupCtx, owner, repo, number, &gh.PullRequest{State: new("closed")})
			}
		}
		for _, branch := range []string{upper, lower} {
			_, _ = rest.Git.DeleteRef(cleanupCtx, owner, repo, "heads/"+branch)
		}
	})

	_, _, err = rest.Git.CreateRef(ctx, owner, repo, gh.CreateRef{
		Ref: "refs/heads/" + lower, SHA: baseRef.GetObject().GetSHA(),
	})
	require.NoError(err)
	added, _, err := rest.Repositories.CreateFile(ctx, owner, repo, path, &gh.RepositoryContentFileOptions{
		Message: new("test: add stack auto-merge marker"),
		Content: []byte("Written by Forge's live stack auto-merge test.\n"),
		Branch:  new(lower),
	})
	require.NoError(err)
	_, _, err = rest.Git.CreateRef(ctx, owner, repo, gh.CreateRef{
		Ref: "refs/heads/" + upper, SHA: added.GetSHA(),
	})
	require.NoError(err)
	_, _, err = rest.Repositories.DeleteFile(ctx, owner, repo, path, &gh.RepositoryContentFileOptions{
		Message: new("test: remove stack auto-merge marker"),
		SHA:     new(added.GetContent().GetSHA()),
		Branch:  new(upper),
	})
	require.NoError(err)

	body := new("Opened by Forge's live stack auto-merge test. It merges itself or the test closes it.")
	lowerPR, _, err := rest.PullRequests.Create(ctx, owner, repo, gh.CreatePullRequest{
		Title: new("test: stack auto-merge lower " + run), Head: lower, Base: base, Body: body,
	})
	require.NoError(err)
	pulls = append(pulls, lowerPR.GetNumber())
	upperPR, _, err := rest.PullRequests.Create(ctx, owner, repo, gh.CreatePullRequest{
		Title: new("test: stack auto-merge upper " + run), Head: upper, Base: lower, Body: body,
	})
	require.NoError(err)
	pulls = append(pulls, upperPR.GetNumber())
	t.Logf("opened %s and %s", lowerPR.GetHTMLURL(), upperPR.GetHTMLURL())

	stack, _, err := rest.PullRequests.CreateStack(ctx, owner, repo, gh.PullRequestCreateStackRequest{
		PullRequests: []int{lowerPR.GetNumber(), upperPR.GetNumber()},
	})
	require.NoError(err)
	t.Logf("created stack %d", stack.Number)

	readState := func(number int) liveStackPullState {
		t.Helper()
		var resp struct {
			Errors []graphQLError `json:"errors"`
			Data   struct {
				Repository struct {
					PullRequest liveStackPullState `json:"pullRequest"`
				} `json:"repository"`
			} `json:"data"`
		}
		require.NoError(client.postWriteGraphQL(ctx, graphQLRequest{
			Query:     liveStackPullStateQuery,
			Variables: map[string]any{"owner": owner, "repo": repo, "number": number},
		}, &resp))
		require.Empty(resp.Errors, "pull request state query")
		return resp.Data.Repository.PullRequest
	}

	// Wait for GitHub to compute merge state, so a refusal below is about
	// the stack and not a pull request whose mergeability is still unknown.
	var upperState liveStackPullState
	require.Eventually(func() bool {
		upperState = readState(upperPR.GetNumber())
		return upperState.Stack != nil && upperState.MergeStateStatus != "UNKNOWN"
	}, 2*time.Minute, 5*time.Second, "GitHub should report the upper pull request in a stack with a known merge state")
	lowerState := readState(lowerPR.GetNumber())
	t.Logf("before enabling: lower %s, upper %s", lowerState.MergeStateStatus, upperState.MergeStateStatus)

	// The mutation Forge sends today has no includeStack.
	var plain struct {
		Errors []graphQLError `json:"errors"`
	}
	require.NoError(client.postWriteGraphQL(ctx, graphQLRequest{
		Query: enablePullRequestAutoMergeMutation,
		Variables: map[string]any{
			"pullRequestId": upperState.ID, "mergeMethod": "SQUASH",
			"commitHeadline": nil, "commitBody": nil, "expectedHeadOid": nil,
		},
	}, &plain))
	require.Len(plain.Errors, 1, "GitHub should refuse auto-merge without includeStack on a stacked pull request")
	t.Logf("without includeStack: %s: %s", plain.Errors[0].Type, plain.Errors[0].Message)

	var enabled struct {
		Errors []graphQLError `json:"errors"`
		Data   struct {
			EnablePullRequestAutoMerge struct {
				PullRequest struct {
					AutoMergeRequest *graphQLAutoMergeRequest `json:"autoMergeRequest"`
				} `json:"pullRequest"`
			} `json:"enablePullRequestAutoMerge"`
		} `json:"data"`
	}
	enabledAt := time.Now()
	require.NoError(client.postWriteGraphQL(ctx, graphQLRequest{
		Query:     liveEnableStackAutoMergeMutation,
		Variables: map[string]any{"pullRequestId": upperState.ID},
	}, &enabled))
	require.Empty(enabled.Errors, "GitHub should enable auto-merge with includeStack on the top of the stack")
	require.NotNil(enabled.Data.EnablePullRequestAutoMerge.PullRequest.AutoMergeRequest,
		"the mutation should return the stack auto-merge request")

	lowerState = readState(lowerPR.GetNumber())
	upperState = readState(upperPR.GetNumber())
	t.Logf("after enabling: lower plain=%v stack=%v; upper plain=%v stack=%v",
		lowerState.AutoMergeRequest != nil, lowerState.StackAutoMerge != nil,
		upperState.AutoMergeRequest != nil, upperState.StackAutoMerge != nil)
	require.True(lowerState.State == "MERGED" || lowerState.StackAutoMerge != nil,
		"the lower pull request should be covered by the stack auto-merge request")
	require.True(upperState.State == "MERGED" || upperState.StackAutoMerge != nil,
		"the upper pull request should report the stack auto-merge request")

	require.Eventually(func() bool {
		lowerState = readState(lowerPR.GetNumber())
		upperState = readState(upperPR.GetNumber())
		if lowerState.State == "CLOSED" || upperState.State == "CLOSED" {
			return true
		}
		return lowerState.State == "MERGED" && upperState.State == "MERGED"
	}, 30*time.Minute, 15*time.Second, "GitHub should merge the whole stack once its checks pass")
	require.Equal("MERGED", lowerState.State, "lower pull request")
	require.Equal("MERGED", upperState.State, "upper pull request")
	t.Logf("merged: lower at %s, upper at %s, %s after enabling",
		lowerState.MergedAt.Format(time.RFC3339), upperState.MergedAt.Format(time.RFC3339),
		upperState.MergedAt.Sub(enabledAt).Round(time.Second))
	require.False(upperState.MergedAt.Before(*lowerState.MergedAt), "the stack merges bottom up")

	_, _, resp, err := rest.Repositories.GetContents(ctx, owner, repo, path, &gh.RepositoryContentGetOptions{Ref: base})
	require.Error(err, "the stack should leave %s with no marker file", base)
	require.Equal(404, resp.StatusCode, fmt.Sprintf("reading %s on %s", path, base))
}
