package providerapi

import (
	"context"
	"errors"
	"net/http"
	"uuid"

	"go.kenn.io/forge/internal/mcpserver"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/server/itemapi"
	"go.kenn.io/forge/internal/server/spokeapi"
	"go.kenn.io/forge/internal/server/workspaceapi"
	"go.kenn.io/forge/worklist"
)

func FederationWorkflowProblem(err error) error {
	backendErr, ok := errors.AsType[*mcpserver.Error](err)
	if !ok {
		return httpapi.Internal(err.Error())
	}
	status := http.StatusInternalServerError
	switch backendErr.Kind {
	case "invalid_request":
		status = http.StatusBadRequest
	case "unauthorized":
		status = http.StatusUnauthorized
	case "forbidden":
		status = http.StatusForbidden
	case "not_found":
		status = http.StatusNotFound
	case "conflict":
		status = http.StatusConflict
	case "rate_limited":
		status = http.StatusTooManyRequests
	case "unavailable":
		status = http.StatusServiceUnavailable
	}
	code := httpapi.ProblemCode(backendErr.Code)
	if code == "" {
		code = httpapi.CodeInternalError
	}
	return httpapi.NewProblem(status, code, backendErr.Message, backendErr.Details)
}

func repoNumberFromHost(input *repoNumberHostInput) itemapi.RepoNumberInput {
	return itemapi.RepoNumberInput{
		Provider:     input.Provider,
		PlatformHost: input.PlatformHost,
		Owner:        input.Owner,
		Name:         input.Name,
		Number:       input.Number,
	}
}

type repoNumberHostInput struct {
	Provider     string `path:"provider"`
	PlatformHost string `path:"platform_host"`
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
}

type resolveItemHostInput struct {
	Provider     string `path:"provider"`
	PlatformHost string `path:"platform_host"`
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	ItemType     string `query:"item_type" enum:"pr,issue" doc:"Optional item type hint for providers whose issues and merge requests have separate number spaces."`
}

type getRepoHostInput struct {
	Provider     string `path:"provider"`
	PlatformHost string `path:"platform_host"`
	Owner        string `path:"owner"`
	Name         string `path:"name"`
}

type commentAutocompleteHostInput struct {
	Provider     string `path:"provider"`
	PlatformHost string `path:"platform_host"`
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Trigger      string `query:"trigger"`
	Q            string `query:"q"`
	Limit        int    `query:"limit"`
	ItemType     string `query:"item_type" enum:"pr,issue" doc:"Optional item the comment targets; requires item_number."`
	ItemNumber   int64  `query:"item_number" doc:"Optional item number the comment targets; requires item_type."`
}

type createIssueWorkspaceHostInput struct {
	Provider     string `path:"provider"`
	PlatformHost string `path:"platform_host"`
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	Body         struct {
		PlatformRepoID          int64     `json:"platform_repo_id,omitempty"`
		BitbucketRepositoryUUID uuid.UUID `json:"bitbucket_repository_uuid,omitzero" doc:"Bitbucket Cloud repository UUID; set instead of platform_repo_id for Bitbucket Cloud"`
		TangledRepositoryDID    string    `json:"tangled_repository_did,omitzero" doc:"Tangled repository DID; set instead of platform_repo_id for Tangled"`
		GitHeadRef              *string   `json:"git_head_ref,omitempty"`
		ReuseExistingBranch     bool      `json:"reuse_existing_branch,omitempty"`
		ReuseExistingDirectory  bool      `json:"reuse_existing_directory,omitempty"`
		SuppressAutoAssign      bool      `json:"suppress_auto_assign,omitempty"`
	}
}

type createAdHocWorkspaceHostInput struct {
	Provider     string `path:"provider"`
	PlatformHost string `path:"platform_host"`
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Body         struct {
		PlatformRepoID          int64     `json:"platform_repo_id,omitempty" doc:"Expected stable repository ID from the catalog"`
		BitbucketRepositoryUUID uuid.UUID `json:"bitbucket_repository_uuid,omitzero" doc:"Bitbucket Cloud repository UUID; set instead of platform_repo_id for Bitbucket Cloud"`
		TangledRepositoryDID    string    `json:"tangled_repository_did,omitzero" doc:"Tangled repository DID; set instead of platform_repo_id for Tangled"`
		Branch                  *string   `json:"branch,omitempty" doc:"Branch for the new worktree; generated when empty"`
		SourceRevision          string    `json:"source_revision,omitempty" pattern:"^([0-9a-f]{40})?$" doc:"Full commit ID for a reproducible new workspace"`
		ReuseExistingBranch     bool      `json:"reuse_existing_branch,omitempty"`
	}
}

func (s *Handlers) resolveItemOnHost(ctx context.Context, input *resolveItemHostInput) (*itemapi.ResolveItemOutput, error) {
	next := itemapi.ResolveItemInput{
		Provider:     input.Provider,
		PlatformHost: input.PlatformHost,
		Owner:        input.Owner,
		Name:         input.Name,
		Number:       input.Number,
		ItemType:     input.ItemType,
	}
	return s.ResolveItem(ctx, &next)
}

func (s *Handlers) getRepoOnHost(ctx context.Context, input *getRepoHostInput) (*itemapi.GetRepoOutput, error) {
	next := itemapi.GetRepoInput{
		Provider:     input.Provider,
		PlatformHost: input.PlatformHost,
		Owner:        input.Owner,
		Name:         input.Name,
	}
	return s.GetRepo(ctx, &next)
}

func (s *Handlers) listRepoLabelsOnHost(ctx context.Context, input *getRepoHostInput) (*itemapi.ListRepoLabelsOutput, error) {
	next := itemapi.GetRepoInput{
		Provider:     input.Provider,
		PlatformHost: input.PlatformHost,
		Owner:        input.Owner,
		Name:         input.Name,
	}
	return s.ListRepoLabels(ctx, &next)
}

func (s *Handlers) listRepoSecurityAlertsOnHost(ctx context.Context, input *getRepoHostInput) (*itemapi.ListRepoSecurityAlertsOutput, error) {
	next := itemapi.GetRepoInput{
		Provider:     input.Provider,
		PlatformHost: input.PlatformHost,
		Owner:        input.Owner,
		Name:         input.Name,
	}
	return s.ListRepoSecurityAlerts(ctx, &next)
}

func (s *Handlers) getCommentAutocompleteOnHost(ctx context.Context, input *commentAutocompleteHostInput) (*itemapi.CommentAutocompleteOutput, error) {
	// The conversion fails to compile when either route gains a field the other lacks.
	next := itemapi.CommentAutocompleteInput(*input)
	return s.GetCommentAutocomplete(ctx, &next)
}

func (s *Handlers) syncPROnHost(ctx context.Context, input *repoNumberHostInput) (*itemapi.SyncPROutput, error) {
	next := repoNumberFromHost(input)
	return s.SyncPR(ctx, &next)
}

func (s *Handlers) syncPRCIOnHost(ctx context.Context, input *repoNumberHostInput) (*itemapi.SyncPRCIOutput, error) {
	next := repoNumberFromHost(input)
	return s.SyncPRCI(ctx, &next)
}

func (s *Handlers) enqueuePRSyncOnHost(ctx context.Context, input *repoNumberHostInput) (*itemapi.AcceptedOutput, error) {
	next := repoNumberFromHost(input)
	return s.EnqueuePRSync(ctx, &next)
}

type syncIssueHostInput struct {
	Provider     string `path:"provider"`
	PlatformHost string `path:"platform_host"`
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	IfChanged    bool   `query:"if_changed" doc:"Check GitHub for changes; other providers return the local copy."`
}

func (s *Handlers) syncIssueOnHost(ctx context.Context, input *syncIssueHostInput) (*itemapi.SyncIssueOutput, error) {
	next := itemapi.SyncIssueInput{Provider: input.Provider, PlatformHost: input.PlatformHost, Owner: input.Owner, Name: input.Name, Number: input.Number, IfChanged: input.IfChanged}
	return s.SyncIssue(ctx, &next)
}

func (s *Handlers) enqueueIssueSyncOnHost(ctx context.Context, input *repoNumberHostInput) (*itemapi.AcceptedOutput, error) {
	next := itemapi.IssueRepoNumberInput(repoNumberFromHost(input))
	return s.EnqueueIssueSync(ctx, &next)
}

func (s *Handlers) createIssueWorkspaceOnHost(ctx context.Context, input *createIssueWorkspaceHostInput) (*workspaceapi.CreateWorkspaceOutput, error) {
	next := workspaceapi.CreateIssueWorkspaceInput{
		Provider:     input.Provider,
		PlatformHost: input.PlatformHost,
		Owner:        input.Owner,
		Name:         input.Name,
		Number:       input.Number,
		Body:         input.Body,
	}
	return (*s.WorkspaceAPI).CreateIssueWorkspace(ctx, &next)
}

func (s *Handlers) createAdHocWorkspaceOnHost(ctx context.Context, input *createAdHocWorkspaceHostInput) (*workspaceapi.CreateWorkspaceOutput, error) {
	next := workspaceapi.CreateAdHocWorkspaceInput{
		Provider:     input.Provider,
		PlatformHost: input.PlatformHost,
		Owner:        input.Owner,
		Name:         input.Name,
		Body:         input.Body,
	}
	return (*s.WorkspaceAPI).CreateAdHocWorkspace(ctx, &next)
}

type federationWorklistPutItem struct {
	Item        spokeapi.FederationWorkflowItemIdentity `json:"item"`
	Score       *int                                    `json:"score,omitempty"`
	Section     string                                  `json:"section"`
	Note        string                                  `json:"note"`
	Caveat      string                                  `json:"caveat"`
	CaveatLevel string                                  `json:"caveat_level,omitempty" enum:"info,warning,critical"`
}

type federationWorklistPut struct {
	WorklistID  int64                       `json:"worklist_id,omitempty"`
	Title       string                      `json:"title"`
	Recipe      string                      `json:"recipe"`
	CreatedBy   string                      `json:"created_by"`
	WorkspaceID string                      `json:"workspace_id"`
	Items       []federationWorklistPutItem `json:"items" nullable:"false"`
}

type FederationPutWorklistInput struct {
	Body federationWorklistPut
}

type FederationPutWorklistOutput = httpapi.BodyOutput[mcpserver.WorklistPutResult]

type FederationClearWorklistMarksInput struct {
	ID int64 `path:"id"`
}

type FederationClearWorklistMarksOutput = httpapi.BodyOutput[mcpserver.WorklistMarksCleared]

func (put federationWorklistPut) Mcp() mcpserver.WorklistPut {
	items := make([]mcpserver.WorklistPutItem, 0, len(put.Items))
	for _, item := range put.Items {
		items = append(items, mcpserver.WorklistPutItem{
			Item: mcpserver.ItemIdentity(item.Item), Score: item.Score,
			Section: item.Section, Note: item.Note, Caveat: item.Caveat,
			CaveatLevel: worklist.CaveatLevel(item.CaveatLevel),
		})
	}
	return mcpserver.WorklistPut{
		WorklistID: put.WorklistID, Title: put.Title, Recipe: put.Recipe,
		CreatedBy: put.CreatedBy, WorkspaceID: put.WorkspaceID, Items: items,
	}
}
