import type { WorkspaceResponse } from "../api/generated/models/index.js";
import type { PREvent, ProviderCapabilities, Repo, RepoOperations } from "../api/types.js";

/** Provider capabilities with every capability off unless overridden. */
export function providerCapabilities(overrides: Partial<ProviderCapabilities> = {}): ProviderCapabilities {
  return {
    assignee_mutation: false,
    comment_mutation: false,
    comment_reaction: false,
    draft_mutation: false,
    issue_mutation: false,
    label_mutation: false,
    merge_credential_rules: false,
    merge_mutation: false,
    merge_queue_mutation: false,
    mutation_head_binding: false,
    native_multiline_ranges: false,
    read_authenticated_user: false,
    read_ci: false,
    read_comments: false,
    read_issue_pr_references: false,
    read_issues: false,
    read_labels: false,
    read_markdown_images: false,
    read_markdown_media: false,
    read_merge_requests: false,
    read_releases: false,
    read_repositories: false,
    read_review_threads: false,
    read_workflow_runs: false,
    read_workflows: false,
    ready_for_review: false,
    review_draft_mutation: false,
    review_mutation: false,
    review_suggestion_application: false,
    review_thread_resolution: false,
    reviewer_mutation: false,
    state_mutation: false,
    supported_review_actions: [],
    thread_reply: false,
    thread_resolve: false,
    update_branch: false,
    workflow_approval: false,
    workflow_dispatch: false,
    ...overrides,
  };
}

/**
 * Repository operations with every operation available unless overridden.
 * Available matches how the UI gates an operation the server did not report.
 */
export function repoOperations(overrides: Partial<RepoOperations> = {}): RepoOperations {
  const available = { available: true };
  return {
    add_comment: available,
    add_label: available,
    apply_review_suggestion: available,
    approve_workflow: available,
    close_issue: available,
    close_pr: available,
    create_issue: available,
    delete_comment: available,
    dispatch_workflow: available,
    edit_comment: available,
    mark_draft: available,
    mark_ready_for_review: available,
    merge_pr: available,
    react_comment: available,
    remove_label: available,
    reopen_issue: available,
    reopen_pr: available,
    reply_review_thread: available,
    resolve_review_thread: available,
    review_draft: available,
    set_assignees: available,
    set_reviewers: available,
    submit_review: available,
    update_branch: available,
    update_content: available,
    ...overrides,
  };
}

/** A pull request timeline event outside any review thread. */
export function prEvent(
  fields: Omit<PREvent, "DirectURL" | "Resolvable" | "Resolved" | "ThreadID"> & Partial<PREvent>,
): PREvent {
  return { DirectURL: "", Resolvable: false, Resolved: false, ThreadID: null, ...fields };
}

export function reviewComment(ID: number, fields: Partial<PREvent> = {}): PREvent {
  return prEvent({
    ID,
    EventType: "review_comment",
    MergeRequestID: 42,
    PlatformID: null,
    PlatformExternalID: `note-${ID}`,
    DedupeKey: `note-${ID}`,
    Author: "colleague",
    Body: "",
    Summary: "",
    MetadataJSON: "",
    CreatedAt: "2026-03-30T14:02:00Z",
    ...fields,
  });
}

/** A tracked repository that has never synced, with no provider capabilities. */
export function repoResponse(
  fields: Pick<Repo, "ID" | "Owner" | "Name" | "Platform" | "PlatformHost" | "PlatformRepoID"> & Partial<Repo>,
): Repo {
  return {
    AllowMergeCommit: false,
    AllowRebaseMerge: false,
    AllowSquashMerge: false,
    CreatedAt: "2026-01-01T00:00:00Z",
    LastSyncCompletedAt: null,
    LastSyncError: "",
    LastSyncStartedAt: null,
    ViewerCanMerge: false,
    capabilities: providerCapabilities(),
    operations: repoOperations(),
    ...fields,
  };
}

/** A copy of a list item with no linked workspace. */
export function withoutWorkspace<T extends { workspace?: unknown }>(item: T): T {
  const copy = { ...item };
  delete copy.workspace;
  return copy;
}

/** A ready workspace with empty item and repository fields unless overridden. */
export function workspaceResponse(
  fields: Pick<WorkspaceResponse, "id"> & Partial<WorkspaceResponse>,
): WorkspaceResponse {
  return {
    status: "ready",
    created_at: "2026-01-01T00:00:00Z",
    enrichment_status: "fresh",
    git_head_ref: "",
    item_key: "",
    item_number: 0,
    item_type: "",
    platform_host: "",
    repo: { provider: "", platform_host: "", owner: "", name: "", repo_path: "", capabilities: providerCapabilities() },
    repo_name: "",
    repo_owner: "",
    tmux_activity_source: "unknown",
    tmux_last_output_at: null,
    tmux_session: "",
    tmux_working: false,
    worktree_path: "",
    ...fields,
  };
}
