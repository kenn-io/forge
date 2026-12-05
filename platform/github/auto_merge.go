package github

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"go.kenn.io/forge/platform"
)

const pullRequestAutoMergeStateQuery = `
query($owner: String!, $repo: String!, $number: Int!) {
  repository(owner: $owner, name: $repo) {
    autoMergeAllowed
    pullRequest(number: $number) {
      id
      mergeStateStatus
      autoMergeRequest {
        enabledAt
      }
    }
  }
}`

// pullRequestStackAutoMergeStateQuery also reads native stack membership and
// the auto-merge request that covers a stack. Only github.com has native
// stacks; Enterprise Server's schema has neither field.
const pullRequestStackAutoMergeStateQuery = `
query($owner: String!, $repo: String!, $number: Int!) {
  repository(owner: $owner, name: $repo) {
    autoMergeAllowed
    pullRequest(number: $number) {
      id
      mergeStateStatus
      stack {
        number
      }
      autoMergeRequest {
        enabledAt
      }
      stackAutoMergeRequest: autoMergeRequest(includeStack: true) {
        enabledAt
      }
    }
  }
}`

// enableStackAutoMergeMutation turns on auto-merge for a pull request and
// the unmerged pull requests below it in its native stack.
const enableStackAutoMergeMutation = `
mutation($pullRequestId: ID!, $mergeMethod: PullRequestMergeMethod, $commitHeadline: String, $commitBody: String, $expectedHeadOid: GitObjectID) {
  enablePullRequestAutoMerge(input: {pullRequestId: $pullRequestId, mergeMethod: $mergeMethod, commitHeadline: $commitHeadline, commitBody: $commitBody, expectedHeadOid: $expectedHeadOid, includeStack: true}) {
    pullRequest {
      autoMergeRequest(includeStack: true) {
        enabledAt
      }
    }
  }
}`

// disableStackAutoMergeMutation turns off the auto-merge request that covers
// a pull request's native stack, for every pull request it covers.
const disableStackAutoMergeMutation = `
mutation($pullRequestId: ID!) {
  disablePullRequestAutoMerge(input: {pullRequestId: $pullRequestId, includeStack: true}) {
    pullRequest {
      autoMergeRequest(includeStack: true) {
        enabledAt
      }
    }
  }
}`

const enablePullRequestAutoMergeMutation = `
mutation($pullRequestId: ID!, $mergeMethod: PullRequestMergeMethod, $commitHeadline: String, $commitBody: String, $expectedHeadOid: GitObjectID) {
  enablePullRequestAutoMerge(input: {pullRequestId: $pullRequestId, mergeMethod: $mergeMethod, commitHeadline: $commitHeadline, commitBody: $commitBody, expectedHeadOid: $expectedHeadOid}) {
    pullRequest {
      autoMergeRequest {
        enabledAt
      }
    }
  }
}`

const disablePullRequestAutoMergeMutation = `
mutation($pullRequestId: ID!) {
  disablePullRequestAutoMerge(input: {pullRequestId: $pullRequestId}) {
    pullRequest {
      autoMergeRequest {
        enabledAt
      }
    }
  }
}`

// AutoMergeAPI reads and changes GitHub auto-merge on a pull request.
type AutoMergeAPI interface {
	PullRequestAutoMergeState(ctx context.Context, owner, repo string, number int) (platform.AutoMergeState, error)
	EnablePullRequestAutoMerge(
		ctx context.Context, owner, repo string, number int,
		commitTitle, commitMessage, method, expectedHeadSHA string,
	) error
	DisablePullRequestAutoMerge(ctx context.Context, owner, repo string, number int) error
}

type graphQLAutoMergeRequest struct {
	EnabledAt string `json:"enabledAt"`
}

type pullRequestAutoMergeStateResponse struct {
	Errors []graphQLError `json:"errors"`
	Data   struct {
		Repository *struct {
			AutoMergeAllowed bool                       `json:"autoMergeAllowed"`
			PullRequest      *autoMergeStatePullRequest `json:"pullRequest"`
		} `json:"repository"`
	} `json:"data"`
}

type autoMergeStatePullRequest struct {
	ID               string                   `json:"id"`
	MergeStateStatus string                   `json:"mergeStateStatus"`
	Stack            *struct{}                `json:"stack"`
	AutoMergeRequest *graphQLAutoMergeRequest `json:"autoMergeRequest"`
	// StackAutoMergeRequest is the request that covers the pull request's
	// native stack. GitHub reports it on every pull request it covers, while
	// AutoMergeRequest is set only on the one it was enabled on.
	StackAutoMergeRequest *graphQLAutoMergeRequest `json:"stackAutoMergeRequest"`
}

// inStack reports a pull request in a native stack. GitHub refuses auto-merge
// for one unless the mutation includes the stack.
func (pr *autoMergeStatePullRequest) inStack() bool {
	return pr.Stack != nil
}

// autoMergeOn reports an auto-merge request that will merge the pull request.
func (pr *autoMergeStatePullRequest) autoMergeOn() bool {
	return pr.AutoMergeRequest != nil || pr.StackAutoMergeRequest != nil
}

// readPullRequestAutoMergeState reads the repository's auto-merge setting and
// the pull request's node ID and auto-merge state, as the write credential
// that would enable it.
func (c *Client) readPullRequestAutoMergeState(
	ctx context.Context, owner, repo string, number int,
) (pullRequestAutoMergeStateResponse, error) {
	read := func(query string) (pullRequestAutoMergeStateResponse, error) {
		var state pullRequestAutoMergeStateResponse
		err := c.postWriteGraphQL(ctx, graphQLRequest{
			Query:     query,
			Variables: map[string]any{"owner": owner, "repo": repo, "number": number},
		}, &state)
		return state, err
	}
	query := pullRequestAutoMergeStateQuery
	if c.platformHost == "github.com" {
		query = pullRequestStackAutoMergeStateQuery
	}
	state, err := read(query)
	// A credential without native stacks in its schema rejects the stack
	// fields; its pull requests cannot be in a native stack, so the plain
	// read answers for them.
	if err == nil && query == pullRequestStackAutoMergeStateQuery && len(state.Errors) > 0 &&
		IsNativeStackSchemaRejection(errors.New(joinGraphQLErrorMessages(state.Errors))) {
		state, err = read(pullRequestAutoMergeStateQuery)
	}
	if err != nil {
		return state, fmt.Errorf("reading auto-merge on %s/%s#%d: %w", owner, repo, number, err)
	}
	if len(state.Errors) > 0 {
		return state, fmt.Errorf(
			"reading auto-merge on %s/%s#%d: %s",
			owner, repo, number, joinGraphQLErrorMessages(state.Errors),
		)
	}
	if state.Data.Repository == nil || state.Data.Repository.PullRequest == nil ||
		state.Data.Repository.PullRequest.ID == "" {
		return state, fmt.Errorf("reading auto-merge on %s/%s#%d: pull request not found", owner, repo, number)
	}
	return state, nil
}

// PullRequestAutoMergeState reports the repository's auto-merge setting,
// whether GitHub could merge the pull request now, and whether auto-merge is
// on. GitHub refuses auto-merge for a pull request it can already merge
// ("Pull request is in clean status"), for example one whose pending checks
// are not required.
func (c *Client) PullRequestAutoMergeState(
	ctx context.Context, owner, repo string, number int,
) (platform.AutoMergeState, error) {
	state, err := c.readPullRequestAutoMergeState(ctx, owner, repo, number)
	if err != nil {
		return platform.AutoMergeState{}, err
	}
	pr := state.Data.Repository.PullRequest
	return platform.AutoMergeState{
		RepositoryAllows: state.Data.Repository.AutoMergeAllowed,
		MergeableNow:     mergeableNow(pr.MergeStateStatus),
		Enabled:          pr.autoMergeOn(),
	}, nil
}

// mergeableNow reports a merge state in which GitHub would merge the pull
// request at once and so refuses to enable auto-merge for it.
func mergeableNow(mergeStateStatus string) bool {
	switch mergeStateStatus {
	case "CLEAN", "HAS_HOOKS", "UNSTABLE":
		return true
	default:
		return false
	}
}

// EnablePullRequestAutoMerge asks GitHub to merge the pull request once its
// requirements pass. On a branch with a merge queue GitHub adds it to the
// queue instead and ignores the method, title, and message. Auto-merge that
// is already on counts as success. A platform.ErrCodeConflict error carries
// GitHub's refusal, such as a pull request that can already merge. For a pull
// request in a native stack it also turns auto-merge on for the pull requests
// below it, which GitHub merges together once all of them pass.
func (c *Client) EnablePullRequestAutoMerge(
	ctx context.Context, owner, repo string, number int,
	commitTitle, commitMessage, method, expectedHeadSHA string,
) error {
	state, err := c.readPullRequestAutoMergeState(ctx, owner, repo, number)
	if err != nil {
		return err
	}
	pr := state.Data.Repository.PullRequest
	if pr.autoMergeOn() {
		return nil
	}
	mutation := enablePullRequestAutoMergeMutation
	if pr.inStack() {
		mutation = enableStackAutoMergeMutation
	}

	variables := map[string]any{
		"pullRequestId":   pr.ID,
		"mergeMethod":     strings.ToUpper(method),
		"commitHeadline":  nil,
		"commitBody":      nil,
		"expectedHeadOid": nil,
	}
	if commitTitle != "" {
		variables["commitHeadline"] = commitTitle
	}
	if commitMessage != "" {
		variables["commitBody"] = commitMessage
	}
	if expectedHeadSHA != "" {
		variables["expectedHeadOid"] = expectedHeadSHA
	}
	var result struct {
		Errors []graphQLError `json:"errors"`
		Data   struct {
			EnablePullRequestAutoMerge *struct {
				PullRequest *struct {
					AutoMergeRequest *graphQLAutoMergeRequest `json:"autoMergeRequest"`
				} `json:"pullRequest"`
			} `json:"enablePullRequestAutoMerge"`
		} `json:"data"`
	}
	if err := c.postWriteGraphQL(ctx, graphQLRequest{
		Query:     mutation,
		Variables: variables,
	}, &result); err != nil {
		return fmt.Errorf("enabling auto-merge on %s/%s#%d: %w", owner, repo, number, err)
	}
	enabled := result.Data.EnablePullRequestAutoMerge
	if enabled != nil && enabled.PullRequest != nil && enabled.PullRequest.AutoMergeRequest != nil {
		return nil
	}
	if len(result.Errors) > 0 {
		err := fmt.Errorf(
			"enabling auto-merge on %s/%s#%d: %s",
			owner, repo, number, joinGraphQLErrorMessages(result.Errors),
		)
		if !graphQLRefusal(result.Errors) {
			return err
		}
		return &platform.Error{
			Code:         platform.ErrCodeConflict,
			Provider:     platform.KindGitHub,
			PlatformHost: c.platformHost,
			Capability:   "auto_merge_mutation",
			Err:          err,
		}
	}
	return fmt.Errorf("enabling auto-merge on %s/%s#%d: GitHub's answer shows no auto-merge request", owner, repo, number)
}

// graphQLRefusal reports that every error is one GitHub returns when it
// refuses a mutation without applying it. GitHub refuses auto-merge it cannot
// apply with UNPROCESSABLE ("Pull request is already merged"); NOT_FOUND and
// FORBIDDEN fail before anything runs. Any other error, or one without a
// type, may come from a mutation that ran, so its outcome stays unknown.
func graphQLRefusal(errs []graphQLError) bool {
	for _, e := range errs {
		switch e.Type {
		case "UNPROCESSABLE", "NOT_FOUND", "FORBIDDEN":
		default:
			return false
		}
	}
	return true
}

// DisablePullRequestAutoMerge turns off auto-merge as the write credential.
// Auto-merge already off counts as success. For a pull request in a native
// stack it turns off the request that covers the stack, which stops the
// merge for every pull request in it.
func (c *Client) DisablePullRequestAutoMerge(ctx context.Context, owner, repo string, number int) error {
	state, err := c.readPullRequestAutoMergeState(ctx, owner, repo, number)
	if err != nil {
		return err
	}
	pr := state.Data.Repository.PullRequest
	if !pr.autoMergeOn() {
		return nil
	}
	mutation := disablePullRequestAutoMergeMutation
	if pr.inStack() {
		mutation = disableStackAutoMergeMutation
	}
	var result struct {
		Errors []graphQLError `json:"errors"`
		Data   struct {
			DisablePullRequestAutoMerge *struct {
				PullRequest *struct {
					AutoMergeRequest *graphQLAutoMergeRequest `json:"autoMergeRequest"`
				} `json:"pullRequest"`
			} `json:"disablePullRequestAutoMerge"`
		} `json:"data"`
	}
	if err := c.postWriteGraphQL(ctx, graphQLRequest{
		Query:     mutation,
		Variables: map[string]any{"pullRequestId": pr.ID},
	}, &result); err != nil {
		return fmt.Errorf("disabling auto-merge on %s/%s#%d: %w", owner, repo, number, err)
	}
	disabled := result.Data.DisablePullRequestAutoMerge
	if disabled != nil && disabled.PullRequest != nil && disabled.PullRequest.AutoMergeRequest == nil {
		return nil
	}
	if len(result.Errors) > 0 {
		err := fmt.Errorf("disabling auto-merge on %s/%s#%d: %s", owner, repo, number, joinGraphQLErrorMessages(result.Errors))
		if !graphQLRefusal(result.Errors) {
			return err
		}
		return &platform.Error{
			Code: platform.ErrCodeConflict, Provider: platform.KindGitHub,
			PlatformHost: c.platformHost, Capability: "auto_merge_mutation",
			Err: err,
		}
	}
	return fmt.Errorf("disabling auto-merge on %s/%s#%d: GitHub's answer does not confirm auto-merge is off", owner, repo, number)
}

// postWriteGraphQL sends a GraphQL request as the write credential.
func (c *Client) postWriteGraphQL(ctx context.Context, payload graphQLRequest, dest any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(
		c.graphQLContext(ctx), http.MethodPost, c.graphQLEndpoint, bytes.NewReader(body),
	)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.writeHTTPClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	c.trackWriteGraphQLRateHeaders(resp)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("graphql status %s", resp.Status)
	}
	return json.UnmarshalRead(resp.Body, dest, json.MatchCaseInsensitiveNames(true))
}

// AutoMergeState reports whether the repository allows auto-merge and
// whether it is on for the pull request.
func (p *Provider) AutoMergeState(
	ctx context.Context, ref platform.RepoRef, number int,
) (platform.AutoMergeState, error) {
	client, ok := p.client.(AutoMergeAPI)
	if !ok {
		return platform.AutoMergeState{}, platform.UnsupportedCapability(platform.KindGitHub, p.host, "auto_merge_mutation")
	}
	return client.PullRequestAutoMergeState(ctx, ref.Owner, ref.Name, number)
}

// EnableAutoMerge asks GitHub to merge the pull request once its
// requirements pass.
func (p *Provider) EnableAutoMerge(
	ctx context.Context,
	ref platform.RepoRef,
	number int,
	commitTitle string,
	commitMessage string,
	method string,
	expectedHeadSHA string,
) error {
	client, ok := p.client.(AutoMergeAPI)
	if !ok {
		return platform.UnsupportedCapability(platform.KindGitHub, p.host, "auto_merge_mutation")
	}
	return client.EnablePullRequestAutoMerge(
		ctx, ref.Owner, ref.Name, number, commitTitle, commitMessage, method, expectedHeadSHA,
	)
}

var (
	_ AutoMergeAPI              = (*Client)(nil)
	_ platform.AutoMergeMutator = (*Provider)(nil)
)

// DisableAutoMerge cancels the provider's pending automatic merge.
func (p *Provider) DisableAutoMerge(ctx context.Context, ref platform.RepoRef, number int) error {
	client, ok := p.client.(AutoMergeAPI)
	if !ok {
		return platform.UnsupportedCapability(platform.KindGitHub, p.host, "auto_merge_mutation")
	}
	return client.DisablePullRequestAutoMerge(ctx, ref.Owner, ref.Name, number)
}
