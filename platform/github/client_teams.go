package github

import (
	"context"

	gh "github.com/google/go-github/v93/github"
)

// ListOrgTeams reads team membership with the user's credential.
func (c *Client) ListOrgTeams(ctx context.Context, org string) ([]*gh.Team, error) {
	rows, err := collectPages(ctx, func(opts *gh.ListOptions) ([]*gh.Team, *gh.Response, error) {
		return c.writeGH().Teams.ListTeams(ctx, org, opts)
	}, c.trackWriteRate)
	return rows, mapGitHubReadError(c.platformHost, c.now, "", err)
}

// ListTeamRepositories includes repositories at every access level.
func (c *Client) ListTeamRepositories(ctx context.Context, org, slug string) ([]*gh.Repository, error) {
	rows, err := collectPages(ctx, func(opts *gh.ListOptions) ([]*gh.Repository, *gh.Response, error) {
		return c.writeGH().Teams.ListTeamReposBySlug(ctx, org, slug, opts)
	}, c.trackWriteRate)
	return rows, mapGitHubReadError(c.platformHost, c.now, "", err)
}

// ListTeamMembers reads every member of the team with the user's credential.
func (c *Client) ListTeamMembers(ctx context.Context, org, slug string) ([]*gh.User, error) {
	rows, err := collectPages(ctx, func(opts *gh.ListOptions) ([]*gh.User, *gh.Response, error) {
		return c.writeGH().Teams.ListTeamMembersBySlug(ctx, org, slug, &gh.TeamListTeamMembersOptions{
			ListOptions: *opts,
		})
	}, c.trackWriteRate)
	return rows, mapGitHubReadError(c.platformHost, c.now, "", err)
}

// ListOrgMembers reads members of the organization with the user's credential.
// GitHub returns all members when the credential belongs to the organization
// and only public members otherwise.
func (c *Client) ListOrgMembers(ctx context.Context, org string) ([]*gh.User, error) {
	rows, err := collectPages(ctx, func(opts *gh.ListOptions) ([]*gh.User, *gh.Response, error) {
		return c.writeGH().Organizations.ListMembers(ctx, org, &gh.ListMembersOptions{
			ListOptions: *opts,
		})
	}, c.trackWriteRate)
	return rows, mapGitHubReadError(c.platformHost, c.now, "", err)
}
