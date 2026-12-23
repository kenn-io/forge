package pullapi

import (
	"context"
	"time"

	"go.kenn.io/forge/internal/platformdb"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/server/httpapi"
)

type setLabelsOutput = httpapi.BodyOutput[httpapi.ItemLabelsResponse]

type setPullLabelsInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	Body         httpapi.SetLabelsRequest
}

// writePullLabels replaces a pull request's labels. Callers hold the item's
// labels lock.
func (s *Handler) writePullLabels(
	ctx context.Context,
	input *setPullLabelsInput,
	checkCatalog []string,
) (*setLabelsOutput, error) {
	repo, mr, names, err := s.resolveRequestedLabelNames(
		ctx,
		input.Provider,
		input.PlatformHost,
		input.Owner,
		input.Name,
		input.Number,
		input.Body.LabelNames(), checkCatalog,
	)
	if err != nil {
		return nil, err
	}

	if s.syncer == nil {
		return nil, unsupportedCapabilityProblem(*repo, capabilityLabelMutation)
	}
	mutator, err := s.syncer.LabelMutator(repoProviderKind(*repo), repoProviderHost(*repo))
	if err != nil {
		return nil, unsupportedCapabilityProblem(*repo, capabilityLabelMutation)
	}
	providerLabels, err := mutator.SetMergeRequestLabels(
		ctx, platformRepoRefFromDB(*repo), input.Number, names,
	)
	if err != nil {
		return nil, httpapi.ProviderCallProblemWithDetail(
			err,
			string(repoProviderKind(*repo)), repoProviderHost(*repo),
			"provider API error: "+err.Error(),
		)
	}
	labels := platformdb.DBLabels(providerLabels, time.Now().UTC())
	if err := s.db.ReplaceMergeRequestLabels(ctx, repo.ID, mr.ID, labels); err != nil {
		return nil, httpapi.Internal("save pull labels failed")
	}
	// Re-read the stored rows: the label store merges provider responses
	// with the repo label catalog, so providers that return bare names
	// (GitLab) still yield color and description here.
	stored, err := s.visibleMergeRequest(ctx, repo.ID, input.Number)
	if err != nil || stored == nil {
		return nil, httpapi.Internal("get pull failed")
	}
	return &setLabelsOutput{Body: httpapi.ItemLabelsResponse{Labels: stored.Labels}}, nil
}

func (s *Handler) resolveRequestedLabelNames(
	ctx context.Context,
	provider string,
	platformHost string,
	owner string,
	name string,
	number int,
	names, checkCatalog []string,
) (*db.Repo, *db.MergeRequest, []string, error) {
	repo, err := s.lookupRepoByProviderRoute(ctx, provider, platformHost, owner, name)
	if err != nil {
		return nil, nil, nil, providerRouteLookupError(err)
	}
	caps := s.capabilitiesForRepo(repo.Repo)
	if !capabilityEnabled(caps, capabilityReadLabels) {
		return nil, nil, nil, unsupportedCapabilityProblem(repo.Repo, capabilityReadLabels)
	}
	if !capabilityEnabled(caps, capabilityLabelMutation) {
		return nil, nil, nil, unsupportedCapabilityProblem(repo.Repo, capabilityLabelMutation)
	}
	mr, err := s.requireVisibleMergeRequest(ctx, repo.Row(), number)
	if err != nil {
		return nil, nil, nil, err
	}
	resolved, err := httpapi.ResolveLabelNames(ctx, s.db, s.syncer, repo.Repo, names, checkCatalog)
	if err != nil {
		return nil, nil, nil, err
	}
	return repo.Row(), mr, resolved, nil
}
