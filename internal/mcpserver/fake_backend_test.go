package mcpserver

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/platform"
)

func (b *fakeBackend) DispatchStore() DispatchStore { return b.dispatchStore }

type fakeBackend struct {
	workspacesDisabled           bool
	lookupWorkspacesFn           func(context.Context, ItemIdentity) (WorkspaceLookupResult, error)
	allAgentSessionsFn           func(context.Context) ([]WorkspaceAgentReports, error)
	dispatchStore                DispatchStore
	kataTargetsAvailableFn       func() bool
	addWorkspaceTargetFn         func(context.Context, string, WorkspaceTargetRequest) (WorkspaceTarget, error)
	listWorkspaceTargetsFn       func(context.Context, string) (WorkspaceTargets, error)
	removeWorkspaceTargetFn      func(context.Context, string, string, int64) error
	listRepositoriesFn           func(context.Context, RepositoryListOptions) ([]RepositorySummary, error)
	resolveRepositoryRouteFn     func(context.Context, RepositoryIdentity) (RepositoryIdentity, error)
	listActivityFn               func(context.Context, ActivityQuery) (ActivityPage, error)
	listPullsFn                  func(context.Context, ItemListQuery) ([]Pull, error)
	listIssuesFn                 func(context.Context, ItemListQuery) ([]Issue, error)
	getPullFn                    func(context.Context, ItemIdentity) (PullDetail, error)
	getPullsCalls                int
	getIssueFn                   func(context.Context, ItemIdentity) (IssueDetail, error)
	getPullDiffFn                func(context.Context, ItemIdentity, bool) (Diff, error)
	getPullStackFn               func(context.Context, ItemIdentity) (Stack, error)
	putWorklistFn                func(context.Context, WorklistPut) (WorklistPutResult, error)
	getWorklistFn                func(context.Context, int64) (Worklist, error)
	listWorklistsFn              func(context.Context, bool) ([]WorklistSummary, error)
	dismissWorklistFn            func(context.Context, int64) (WorklistDismissal, error)
	clearWorklistMarksFn         func(context.Context, int64) (WorklistMarksCleared, error)
	importWorklistFn             func(context.Context, string) (WorklistImportResult, error)
	listLaunchTargetsFn          func(context.Context) ([]LaunchTarget, error)
	preferredWorkspaceAgentFn    func(context.Context, time.Time, []string) (string, bool, error)
	listWorkspaceAgentSessionsFn func(context.Context, string) ([]WorkspaceAgentSession, error)
	getWorkspaceFn               func(context.Context, string) (Workspace, error)
	createPullWorkspaceFn        func(context.Context, ItemIdentity, bool) (Workspace, error)
	createIssueWorkspaceFn       func(context.Context, ItemIdentity, bool) (Workspace, error)
	createAdHocWorkspaceFn       func(context.Context, RepositoryIdentity, string) (Workspace, error)
	createKataWorkspaceFn        func(context.Context, WorkspaceKataTarget) (Workspace, error)
	launchWorkspaceRuntimeFn     func(context.Context, string, string, string) (RuntimeSession, error)
	getWorkspaceRuntimeFn        func(context.Context, string) (WorkspaceRuntime, error)
	submitAgentMessageFn         func(context.Context, AgentMessageRequest) (AgentMessageResult, error)
	submitInitialMessageFn       func(context.Context, InitialMessageRequest) (InitialMessageStatus, error)
	getInitialMessageFn          func(context.Context, string, string) (InitialMessageStatus, error)
}

func (b *fakeBackend) ResolveRepositoryRoute(
	ctx context.Context, repo RepositoryIdentity,
) (RepositoryIdentity, error) {
	if b.resolveRepositoryRouteFn != nil {
		return b.resolveRepositoryRouteFn(ctx, repo)
	}
	return RepositoryIdentity{}, &Error{Kind: "not_found", Code: "repoNotFound", Message: "no tracked repository"}
}

func (b *fakeBackend) PutWorklist(ctx context.Context, put WorklistPut) (WorklistPutResult, error) {
	if b.putWorklistFn != nil {
		return b.putWorklistFn(ctx, put)
	}
	return WorklistPutResult{}, nil
}

func (b *fakeBackend) GetWorklist(ctx context.Context, id int64) (Worklist, error) {
	if b.getWorklistFn != nil {
		return b.getWorklistFn(ctx, id)
	}
	return Worklist{}, nil
}

func (b *fakeBackend) ListWorklists(ctx context.Context, includeDismissed bool) ([]WorklistSummary, error) {
	if b.listWorklistsFn != nil {
		return b.listWorklistsFn(ctx, includeDismissed)
	}
	return nil, nil
}

func (b *fakeBackend) DismissWorklist(ctx context.Context, id int64) (WorklistDismissal, error) {
	if b.dismissWorklistFn != nil {
		return b.dismissWorklistFn(ctx, id)
	}
	return WorklistDismissal{}, nil
}

func (b *fakeBackend) ClearWorklistMarks(ctx context.Context, id int64) (WorklistMarksCleared, error) {
	if b.clearWorklistMarksFn != nil {
		return b.clearWorklistMarksFn(ctx, id)
	}
	return WorklistMarksCleared{}, nil
}

func (b *fakeBackend) ImportWorklist(ctx context.Context, fragment string) (WorklistImportResult, error) {
	if b.importWorklistFn != nil {
		return b.importWorklistFn(ctx, fragment)
	}
	return WorklistImportResult{}, nil
}

func (b *fakeBackend) ListRepositories(ctx context.Context, opts RepositoryListOptions) ([]RepositorySummary, error) {
	if b.listRepositoriesFn != nil {
		return b.listRepositoriesFn(ctx, opts)
	}
	return nil, nil
}

func (b *fakeBackend) ListActivity(ctx context.Context, query ActivityQuery) (ActivityPage, error) {
	if b.listActivityFn != nil {
		return b.listActivityFn(ctx, query)
	}
	return ActivityPage{}, nil
}

func (b *fakeBackend) ListPulls(ctx context.Context, query ItemListQuery) ([]Pull, error) {
	if b.listPullsFn != nil {
		return b.listPullsFn(ctx, query)
	}
	return nil, nil
}

func (b *fakeBackend) ListIssues(ctx context.Context, query ItemListQuery) ([]Issue, error) {
	if b.listIssuesFn != nil {
		return b.listIssuesFn(ctx, query)
	}
	return nil, nil
}

func (b *fakeBackend) GetPull(ctx context.Context, item ItemIdentity) (PullDetail, error) {
	if b.getPullFn != nil {
		return b.getPullFn(ctx, item)
	}
	return PullDetail{}, nil
}

func (b *fakeBackend) GetPulls(ctx context.Context, items []ItemIdentity) ([]PullDetail, error) {
	b.getPullsCalls++
	out := make([]PullDetail, 0, len(items))
	for _, item := range items {
		detail, err := b.GetPull(ctx, item)
		if err != nil {
			return nil, err
		}
		out = append(out, detail)
	}
	return out, nil
}

func (b *fakeBackend) GetIssue(ctx context.Context, item ItemIdentity) (IssueDetail, error) {
	if b.getIssueFn != nil {
		return b.getIssueFn(ctx, item)
	}
	return IssueDetail{}, nil
}

func (b *fakeBackend) GetPullDiff(ctx context.Context, item ItemIdentity, patches bool) (Diff, error) {
	if b.getPullDiffFn != nil {
		return b.getPullDiffFn(ctx, item, patches)
	}
	return Diff{}, nil
}

func (b *fakeBackend) GetPullStack(ctx context.Context, item ItemIdentity) (Stack, error) {
	if b.getPullStackFn != nil {
		return b.getPullStackFn(ctx, item)
	}
	return Stack{}, &Error{Kind: "not_found", Code: "notFound", Message: "not stacked"}
}

func (b *fakeBackend) ListLaunchTargets(ctx context.Context) ([]LaunchTarget, error) {
	if b.listLaunchTargetsFn != nil {
		return b.listLaunchTargetsFn(ctx)
	}
	return nil, nil
}

func (b *fakeBackend) PreferredWorkspaceAgentTarget(
	ctx context.Context, since time.Time, targetKeys []string,
) (string, bool, error) {
	if b.preferredWorkspaceAgentFn != nil {
		return b.preferredWorkspaceAgentFn(ctx, since, targetKeys)
	}
	return "", false, nil
}

func (b *fakeBackend) ListWorkspaceAgentSessions(ctx context.Context, workspaceID string) ([]WorkspaceAgentSession, error) {
	if b.listWorkspaceAgentSessionsFn != nil {
		return b.listWorkspaceAgentSessionsFn(ctx, workspaceID)
	}
	return nil, nil
}

func (b *fakeBackend) GetWorkspace(ctx context.Context, workspaceID string) (Workspace, error) {
	if b.getWorkspaceFn != nil {
		return b.getWorkspaceFn(ctx, workspaceID)
	}
	return Workspace{}, nil
}

func (b *fakeBackend) CreatePullWorkspace(ctx context.Context, item ItemIdentity, suppress bool) (Workspace, error) {
	if b.createPullWorkspaceFn != nil {
		return b.createPullWorkspaceFn(ctx, item, suppress)
	}
	return Workspace{}, nil
}

func (b *fakeBackend) CreateIssueWorkspace(ctx context.Context, item ItemIdentity, suppress bool) (Workspace, error) {
	if b.createIssueWorkspaceFn != nil {
		return b.createIssueWorkspaceFn(ctx, item, suppress)
	}
	return Workspace{}, nil
}

func (b *fakeBackend) CreateAdHocWorkspace(ctx context.Context, repo RepositoryIdentity, branch string) (Workspace, error) {
	if b.createAdHocWorkspaceFn != nil {
		return b.createAdHocWorkspaceFn(ctx, repo, branch)
	}
	return Workspace{}, nil
}

func (b *fakeBackend) CreateKataWorkspace(ctx context.Context, target WorkspaceKataTarget) (Workspace, error) {
	if b.createKataWorkspaceFn != nil {
		return b.createKataWorkspaceFn(ctx, target)
	}
	return Workspace{}, nil
}

func (b *fakeBackend) LaunchWorkspaceRuntime(ctx context.Context, workspaceID, targetKey, initialMessage string) (RuntimeSession, error) {
	if b.launchWorkspaceRuntimeFn != nil {
		return b.launchWorkspaceRuntimeFn(ctx, workspaceID, targetKey, initialMessage)
	}
	return RuntimeSession{}, nil
}

func (b *fakeBackend) GetWorkspaceRuntime(ctx context.Context, workspaceID string) (WorkspaceRuntime, error) {
	if b.getWorkspaceRuntimeFn != nil {
		return b.getWorkspaceRuntimeFn(ctx, workspaceID)
	}
	return WorkspaceRuntime{}, nil
}

func (b *fakeBackend) SubmitAgentMessage(ctx context.Context, req AgentMessageRequest) (AgentMessageResult, error) {
	if b.submitAgentMessageFn != nil {
		return b.submitAgentMessageFn(ctx, req)
	}
	return AgentMessageResult{}, nil
}

func (b *fakeBackend) SubmitInitialMessage(ctx context.Context, req InitialMessageRequest) (InitialMessageStatus, error) {
	if b.submitInitialMessageFn != nil {
		return b.submitInitialMessageFn(ctx, req)
	}
	return InitialMessageStatus{}, nil
}

func (b *fakeBackend) GetInitialMessage(ctx context.Context, workspaceID, runtimeKey string) (InitialMessageStatus, error) {
	if b.getInitialMessageFn != nil {
		return b.getInitialMessageFn(ctx, workspaceID, runtimeKey)
	}
	return InitialMessageStatus{}, nil
}

func newMCPTestServer(t *testing.T, backend Backend) *Server {
	t.Helper()
	server, err := New(Options{Backend: backend, Version: "test"})
	require.NoError(t, err)
	server.agentHandoffPollInterval = time.Millisecond
	t.Cleanup(func() { require.NoError(t, server.Close()) })
	return server
}

func testRepository() RepositoryIdentity {
	return RepositoryIdentity{
		Provider: "github", PlatformHost: "github.com",
		Key:      platform.RepositoryIDKey(1001),
		RepoPath: "acme/widget", Owner: "acme", Name: "widget",
	}
}

func testItemIdentity(itemType string, number int) ItemIdentity {
	return ItemIdentity{
		Type: itemType, Provider: "github", PlatformHost: "github.com",
		RepoKey: platform.RepositoryIDKey(1001),
		Owner:   "acme", Name: "widget", Number: number,
	}
}

func (b *fakeBackend) WorkspacesDisabled() bool { return b.workspacesDisabled }

func (b *fakeBackend) KataTargetsAvailable() bool {
	return b.kataTargetsAvailableFn != nil && b.kataTargetsAvailableFn()
}

func (b *fakeBackend) AddWorkspaceTarget(ctx context.Context, id string, in WorkspaceTargetRequest) (WorkspaceTarget, error) {
	if b.addWorkspaceTargetFn != nil {
		return b.addWorkspaceTargetFn(ctx, id, in)
	}
	return WorkspaceTarget{}, nil
}

func (b *fakeBackend) ListWorkspaceTargets(ctx context.Context, id string) (WorkspaceTargets, error) {
	if b.listWorkspaceTargetsFn != nil {
		return b.listWorkspaceTargetsFn(ctx, id)
	}
	return WorkspaceTargets{Targets: []WorkspaceTarget{}}, nil
}

func (b *fakeBackend) RemoveWorkspaceTarget(ctx context.Context, id, kind string, targetID int64) error {
	if b.removeWorkspaceTargetFn != nil {
		return b.removeWorkspaceTargetFn(ctx, id, kind, targetID)
	}
	return nil
}

func (b *fakeBackend) LookupWorkspaces(ctx context.Context, item ItemIdentity) (WorkspaceLookupResult, error) {
	if b.lookupWorkspacesFn != nil {
		return b.lookupWorkspacesFn(ctx, item)
	}
	return WorkspaceLookupResult{Item: item, Matches: []WorkspaceMatch{}}, nil
}

func (b *fakeBackend) ListAllWorkspaceAgentSessions(ctx context.Context) ([]WorkspaceAgentReports, error) {
	if b.allAgentSessionsFn != nil {
		return b.allAgentSessionsFn(ctx)
	}
	return nil, nil
}
