import { describe, expect, it } from "vitest";

import { ApiProblemError, TransientTransportError } from "../../api/effect-errors.js";
import type {
  WorkflowActionsError,
  WorkflowActionsSnapshot,
  WorkflowDispatchState,
} from "../../stores/workflow-actions.svelte.js";
import { workflowActionsErrorMessage, workflowDispatchPresentation } from "./workflow-dispatch-presentation.js";

const ref = {
  provider: "github",
  platformHost: "github.com",
  repositoryKey: { kind: "id", id: 1014 },
  owner: "acme",
  name: "app",
  repoPath: "acme/app",
} as const;

const run = {
  actor: "maintainer",
  conclusion: "success",
  event: "workflow_dispatch",
  head_sha: "head-a",
  id: "run-1",
  name: "Deploy",
  ref: "main",
  run_number: 1,
  status: "completed",
  workflow_id: "deploy.yml",
} as const;

const rejected: WorkflowActionsError = new ApiProblemError({
  operation: "POST workflow dispatch",
  problem: {
    code: "validationError",
    detail: "The ref is invalid.",
    status: 400,
    title: "Bad Request",
    type: "about:blank",
  },
});

const conflict: WorkflowActionsError = new ApiProblemError({
  operation: "POST workflow dispatch",
  problem: {
    code: "conflict",
    detail: "Definition changed.",
    details: { reason: "workflow_definition_changed" },
    status: 409,
    title: "Conflict",
    type: "about:blank",
  },
});

const reloadFailure: WorkflowActionsError = TransientTransportError.make({
  operation: "GET workflow catalog",
  cause: new Error("Catalog transport failed."),
});

function snapshot(dispatch?: WorkflowDispatchState): WorkflowActionsSnapshot {
  return {
    ref,
    catalog: null,
    selectedWorkflow: null,
    runs: [],
    runsPage: { nextCursor: null, exhausted: true, loadingMore: false, problem: null },
    jobs: {},
    jobErrors: {},
    loading: { catalog: false, runs: false, jobs: [] },
    dispatches: dispatch ? { "deploy.yml": dispatch } : {},
    catalogRefreshErrors: {},
    error: null,
  };
}

describe("workflow dispatch presentation", () => {
  it("projects idle, pending, locating, and succeeded states", () => {
    expect(workflowDispatchPresentation(null, "deploy.yml")).toEqual({ kind: "idle" });
    expect(workflowDispatchPresentation(snapshot({ kind: "pending" }), "other.yml")).toEqual({ kind: "idle" });
    expect(workflowDispatchPresentation(snapshot({ kind: "pending" }), "deploy.yml")).toEqual({ kind: "pending" });
    expect(workflowDispatchPresentation(snapshot({ kind: "locating", dispatchId: "d1" }), "deploy.yml")).toEqual({
      kind: "locating",
    });
    expect(workflowDispatchPresentation(snapshot({ kind: "succeeded", dispatchId: "d1" }), "deploy.yml")).toEqual({
      kind: "succeeded",
    });
    expect(workflowDispatchPresentation(snapshot({ kind: "succeeded", dispatchId: "d1", run }), "deploy.yml")).toEqual({
      kind: "succeeded",
      run,
    });
  });

  it("distinguishes a tracking timeout from a failed workflow", () => {
    expect(workflowDispatchPresentation(snapshot({ kind: "timed_out", dispatchId: "d1", run }), "deploy.yml")).toEqual({
      kind: "timed_out",
      run,
      message:
        "Forge stopped tracking this run after 30 minutes. Its latest status could not be confirmed. Check the run on GitHub.",
    });
  });

  it("projects failed, unresolved, and uncertain recovery branches", () => {
    expect(workflowDispatchPresentation(snapshot({ kind: "failed", error: rejected }), "deploy.yml")).toEqual({
      kind: "failed",
      message: "The ref is invalid.",
    });
    expect(workflowDispatchPresentation(snapshot({ kind: "unresolved", dispatchId: "d1" }), "deploy.yml")).toEqual({
      kind: "succeeded",
      message: "The provider accepted the workflow, but its run was not observed.",
    });
    expect(workflowDispatchPresentation(snapshot({ kind: "uncertain", error: rejected }), "deploy.yml")).toEqual({
      kind: "uncertain",
      message: "The ref is invalid.",
    });
  });

  it("carries a failed catalog reload on the idle state", () => {
    const failed: WorkflowActionsSnapshot = { ...snapshot(), catalogRefreshErrors: { "deploy.yml": reloadFailure } };
    expect(workflowDispatchPresentation(failed, "deploy.yml")).toEqual({
      kind: "idle",
      reloadError: "Catalog transport failed.",
    });
    expect(workflowDispatchPresentation(failed, "other.yml")).toEqual({ kind: "idle" });
  });

  it("uses the shared reload fallback and cycle-specific conflict error", () => {
    expect(workflowDispatchPresentation(snapshot({ kind: "failed", error: conflict }), "deploy.yml")).toEqual({
      kind: "conflict",
    });
    const current: WorkflowActionsSnapshot = {
      ...snapshot({ kind: "failed", error: conflict }),
      catalogRefreshErrors: { "deploy.yml": reloadFailure },
    };
    expect(workflowDispatchPresentation(current, "deploy.yml")).toEqual({
      kind: "conflict",
      reloadError: "Catalog transport failed.",
    });
    expect(workflowActionsErrorMessage(reloadFailure, "Could not reload workflows.")).toBe("Catalog transport failed.");
  });
});
