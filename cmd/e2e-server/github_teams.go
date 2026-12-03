package main

import (
	"context"
	"strings"

	gh "github.com/google/go-github/v93/github"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/testutil"
)

var _ ghclient.TeamReader = (*e2eWorkflowClient)(nil)

func (c *e2eWorkflowClient) ListOrgTeams(_ context.Context, org string) ([]*gh.Team, error) {
	if !strings.EqualFold(org, "acme") {
		return nil, nil
	}
	return []*gh.Team{{Slug: new("platform"), Name: new("Platform")}}, nil
}

func (c *e2eWorkflowClient) ListTeamRepositories(_ context.Context, org, slug string) ([]*gh.Repository, error) {
	if !strings.EqualFold(org, "acme") || slug != "platform" {
		return nil, nil
	}
	repos := make([]*gh.Repository, 0, 2)
	for _, name := range []string{"widgets", "tools"} {
		repos = append(repos, &gh.Repository{ID: new(testutil.FixtureRepoID("acme", name)), FullName: new("acme/" + name)})
	}
	return repos, nil
}

func (c *e2eWorkflowClient) ListTeamMembers(_ context.Context, org, slug string) ([]*gh.User, error) {
	if !strings.EqualFold(org, "acme") || slug != "platform" {
		return nil, nil
	}
	return []*gh.User{{Login: new("ada")}, {Login: new("gina")}}, nil
}

func (c *e2eWorkflowClient) ListOrgMembers(_ context.Context, org string) ([]*gh.User, error) {
	if !strings.EqualFold(org, "acme") {
		return nil, nil
	}
	return []*gh.User{{Login: new("ada")}, {Login: new("gina")}, {Login: new("reviewer")}}, nil
}
