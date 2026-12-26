package workspaceapi

import (
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/devbox"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/workspace"
	"go.kenn.io/forge/internal/workspace/localruntime"
)

type (
	diffResponse  = httpapi.DiffResponse
	filesResponse = httpapi.FilesResponse
)

type workspaceDiffWatchResponse struct {
	Changed bool   `json:"changed" doc:"True when the caller must reload the watched default-HEAD snapshot."`
	Version string `json:"version" doc:"Opaque version of the current default-HEAD snapshot; never a version from another diff scope."`
}

type (
	filePreviewResponse = httpapi.FilePreviewResponse
	commitResponse      = httpapi.CommitResponse
	commitsResponse     = httpapi.CommitsResponse
)

// WorkspaceRef is the lightweight link from item detail APIs back to an
// existing kenn-forge workspace.
type WorkspaceRef struct {
	ID         string  `json:"id"`
	Status     string  `json:"status"`
	AgentState *string `json:"agent_state,omitempty" enum:"idle,working,waiting,input,approval,done" doc:"Hook- or ACP-reported state of live agent sessions in the linked workspace."`
}

type workspaceResponse struct {
	Changes *workspace.ChangeObservation `json:"changes,omitempty" doc:"Live Git observation, only when requested on workspace detail."`

	PushState             *devbox.PushState         `json:"push_state,omitempty"`
	CommitAttribution     *devbox.Attribution       `json:"commit_attribution,omitempty"`
	ID                    string                    `json:"id"`
	ProjectID             string                    `json:"project_id,omitempty"`
	ProjectPath           string                    `json:"project_path,omitempty"`
	Repo                  httpapi.RepoRefResponse   `json:"repo"`
	PlatformHost          string                    `json:"platform_host"`
	RepoOwner             string                    `json:"repo_owner"`
	RepoName              string                    `json:"repo_name"`
	ItemType              string                    `json:"item_type"`
	ItemNumber            int                       `json:"item_number"`
	ItemKey               string                    `json:"item_key"`
	GitHeadRef            string                    `json:"git_head_ref"`
	WorkspaceBranch       string                    `json:"workspace_branch,omitempty" doc:"Branch Forge checked out when it created the workspace, when recorded."`
	WorktreePath          string                    `json:"worktree_path"`
	TmuxSession           string                    `json:"tmux_session"`
	TerminalBackend       string                    `json:"terminal_backend,omitempty"`
	RexSessionID          string                    `json:"rex_session_id,omitempty"`
	RexSessionLabel       string                    `json:"rex_session_label,omitempty"`
	TmuxPaneTitle         *string                   `json:"tmux_pane_title,omitempty"`
	TmuxWorking           bool                      `json:"tmux_working"`
	TmuxActivitySource    string                    `json:"tmux_activity_source"`
	TmuxLastOutputAt      *string                   `json:"tmux_last_output_at"`
	AgentState            *string                   `json:"agent_state,omitempty" enum:"idle,working,waiting,input,approval,done" doc:"Hook- or ACP-reported aggregate state for live agent sessions. Omitted when no live session has reported lifecycle state."`
	AgentStateUpdatedAt   *string                   `json:"agent_state_updated_at,omitempty" format:"date-time" doc:"UTC timestamp of the activity report that produced agent_state."`
	Status                string                    `json:"status"`
	ErrorMessage          *string                   `json:"error_message,omitempty"`
	CreatedAt             string                    `json:"created_at"`
	ItemAuthor            *string                   `json:"item_author,omitempty" doc:"Author of the linked PR or issue."`
	ItemLastActivityAt    *string                   `json:"item_last_activity_at,omitempty"`
	MRTitle               *string                   `json:"mr_title,omitempty"`
	MRState               *string                   `json:"mr_state,omitempty"`
	MRIsDraft             *bool                     `json:"mr_is_draft,omitempty"`
	MRCIStatus            *string                   `json:"mr_ci_status,omitempty"`
	MRReviewDecision      *string                   `json:"mr_review_decision,omitempty"`
	MRAdditions           *int                      `json:"mr_additions,omitempty"`
	MRDeletions           *int                      `json:"mr_deletions,omitempty"`
	CommitsAhead          *int                      `json:"commits_ahead,omitempty"`
	CommitsBehind         *int                      `json:"commits_behind,omitempty"`
	CommitsNotInPRHead    *int                      `json:"commits_not_in_pr_head,omitempty" doc:"Commits on the worktree's HEAD or on a branch deleting the workspace removes that the requested pr_head lacks. Omitted unless pr_head was requested and git could count them."`
	CommitsVsPRHead       *bool                     `json:"commits_vs_pr_head,omitempty" doc:"True when the current branch has no upstream and commits_ahead/commits_behind instead compare against the provider's locally fetched pull-request head ref, as for fork pull requests. The counts name no push or pull target, so clients must not offer branch sync for them."`
	BranchUpstreamMissing *bool                     `json:"branch_upstream_missing,omitempty" doc:"True when the current branch has an origin upstream configured but its local remote-tracking ref is absent; clients may offer Push so branch sync can verify or create the remote branch."`
	WorktreeDirty         *bool                     `json:"worktree_dirty,omitempty" doc:"True when the worktree has staged, unstaged, or untracked changes; false when clean; omitted until git-state enrichment completes."`
	EnrichmentStatus      string                    `json:"enrichment_status" enum:"not_applicable,pending,fresh,stale,failed" doc:"Aggregate git-state and tmux-activity reconciliation status. Failed responses retain last-known-good component fields when available."`
	EnrichmentRefreshedAt *string                   `json:"enrichment_refreshed_at,omitempty" doc:"Oldest successful refresh time across the populated enrichment components."`
	EnrichmentError       *string                   `json:"enrichment_error,omitempty" doc:"Combined error from the most recent reconciliation attempt; populated component fields may still contain last-known-good values."`
	AssociatedPRNumber    *int                      `json:"associated_pr_number,omitempty"`
	Kata                  *db.WorkspaceKataMetadata `json:"kata,omitempty"`
	MRHeadRepoKind        string                    `json:"mr_head_repo_kind,omitempty" enum:"same_repo,fork,unknown" doc:"Set only for pull_request workspaces: same_repo when the PR head is confirmed to be in the base repo, fork when it is a confirmed fork clone, unknown when repository identity could not be resolved."`
	Created               bool                      `json:"created,omitempty,omitzero" doc:"True when this response represents a workspace newly created by this request; absent when an existing workspace was returned or on reads."`
}

// WorkspaceResponse is the stable workspace DTO shared with dependent server
// domains. Routes continue to use the original unexported name so OpenAPI
// schema identities remain unchanged.
type WorkspaceResponse = workspaceResponse

type workspaceRuntimeResponse struct {
	LaunchTargets []localruntime.LaunchTarget `json:"launch_targets"`
	Sessions      []localruntime.SessionInfo  `json:"sessions"`
}

type runtimeAttachSpecResponse struct {
	Version           int      `json:"version"`
	Kind              string   `json:"kind"`
	SessionKey        string   `json:"session_key"`
	TargetKey         string   `json:"target_key"`
	TmuxSession       string   `json:"tmux_session,omitempty"`
	RexEndpoint       string   `json:"rex_endpoint,omitempty"`
	RexSessionID      string   `json:"rex_session_id,omitempty"`
	RexBlockID        string   `json:"rex_block_id,omitempty"`
	Command           []string `json:"command"`
	RequiresLocalHost bool     `json:"requires_local_host"`
}

// RuntimeAttachSpecResponse is shared with Fleet's runtime proxy.
type RuntimeAttachSpecResponse = runtimeAttachSpecResponse
