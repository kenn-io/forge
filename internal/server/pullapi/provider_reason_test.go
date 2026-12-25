package pullapi

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/platform"
)

var (
	_ platform.ReviewerDirectory          = (*incompletePullProvider)(nil)
	_ platform.MergeRequestContentMutator = (*incompletePullProvider)(nil)
	_ platform.ReadyForReviewMutator      = (*incompletePullProvider)(nil)
)

type incompletePullProvider struct {
	*deferredMergeTestProvider
	platform.StateMutator
	platform.IssueContentMutator
	platform.ReviewerMutator
}

func (p *incompletePullProvider) Capabilities() platform.Capabilities {
	caps := p.deferredMergeTestProvider.Capabilities()
	caps.StateMutation, caps.ReviewerMutation, caps.ReadyForReview = true, true, true
	return caps
}

func (*incompletePullProvider) ListReviewerAccounts(context.Context, platform.RepoRef, int) (platform.ReviewerAccounts, error) {
	return platform.ReviewerAccounts{}, errors.New("directory offline")
}

func (*incompletePullProvider) MarkReadyForReview(context.Context, platform.RepoRef, int) (platform.MergeRequest, error) {
	return platform.MergeRequest{}, nil
}

func (*incompletePullProvider) EditMergeRequestContent(context.Context, platform.RepoRef, int, *string, *string, *string) (platform.MergeRequest, error) {
	return platform.MergeRequest{}, nil
}

func TestIncompletePullResponses(t *testing.T) {
	ref := platform.RepoRef{Platform: platform.KindGitLab, Host: "gitlab.example.com", Owner: "group", Name: "project", RepoPath: "group/project", Key: platform.RepositoryIDKey(4242)}
	provider := &incompletePullProvider{deferredMergeTestProvider: &deferredMergeTestProvider{ref: ref}}
	s, _, _, _ := newDeferredMergeRouteServer(t, provider, ref, time.Now(), nil)
	_, err := s.handler.getReviewerAccounts(t.Context(), &reviewerAccountsInput{Provider: "gitlab", PlatformHost: ref.Host, Owner: ref.Owner, Name: ref.Name, Number: 7})
	require.ErrorContains(t, err, "reviewer list")
	_, err = s.handler.readyForReview(t.Context(), &repoNumberInput{Provider: "gitlab", PlatformHost: ref.Host, Owner: ref.Owner, Name: ref.Name, Number: 7})
	require.ErrorContains(t, err, "ready for review")
	edit := &editPRContentInput{Provider: "gitlab", PlatformHost: ref.Host, Owner: ref.Owner, Name: ref.Name, Number: 7}
	edit.Body.Title = new("New title")
	_, err = s.handler.editPRContent(t.Context(), edit)
	assert.ErrorContains(t, err, "refresh the edited pull request")
}
