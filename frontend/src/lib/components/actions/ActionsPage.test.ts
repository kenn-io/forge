import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/svelte";
import { Effect } from "effect";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import type { WorkflowRunResponse } from "../../api/generated/models/workflowRunResponse.js";
import type { WorkflowDefinitionResponse } from "../../api/generated/models/workflowDefinitionResponse.js";
import { makeAppRuntime, type OwnedAppRuntime } from "../../app/runtime.js";
import { STORES_KEY } from "../../context.js";
import { createWorkflowActionsStore, type WorkflowRepositoryRef } from "../../stores/workflow-actions.svelte.js";
import type { WorkspaceEventsNotification } from "../../stores/events.svelte.js";
import { setGlobalRepo } from "../../stores/filter.svelte.js";
import {
  createMockApiFetch,
  jsonResponse,
  type MockApiHandle,
  type MockRouteOverride,
} from "../../../test/mockApiFetch.js";

const runtimeHolder = vi.hoisted(() => ({ value: undefined as OwnedAppRuntime | undefined }));
vi.mock("../../app/runtime-context.js", () => ({
  getAppRuntime: () => runtimeHolder.value,
}));

import ActionsPage from "./ActionsPage.svelte";

const capabilities = {
  read_repositories: true,
  read_merge_requests: true,
  read_issues: true,
  read_issue_pr_references: true,
  read_comments: true,
  read_releases: true,
  read_ci: true,
  read_workflows: true,
  read_workflow_runs: true,
  workflow_dispatch: true,
  read_labels: true,
  read_markdown_images: true,
  read_markdown_media: true,
  read_authenticated_user: true,
  comment_mutation: true,
  state_mutation: true,
  merge_mutation: true,
  label_mutation: true,
  assignee_mutation: true,
  reviewer_mutation: true,
  review_mutation: true,
  workflow_approval: true,
  ready_for_review: true,
  draft_mutation: true,
  issue_mutation: true,
  review_draft_mutation: false,
  review_thread_resolution: false,
  review_suggestion_application: false,
  read_review_threads: false,
  native_multiline_ranges: false,
  mutation_head_binding: false,
  thread_reply: false,
  thread_resolve: false,
  supported_review_actions: [],
};

const available = { available: true };

const repoIds: Record<string, number> = { alpha: 1003, beta: 1004, legacy: 1020, "filtered-out": 1021 };

function repoSummary(name: string, supported = true) {
  return {
    owner: "acme",
    name,
    platform_host: "github.com",
    default_platform_host: "github.com",
    repo: {
      provider: "github",
      platform_host: "github.com",
      owner: "acme",
      name,
      repo_path: `acme/${name}`,
      platform_repo_id: repoIds[name] ?? 0,
      capabilities: supported
        ? capabilities
        : {
            ...capabilities,
            read_workflows: false,
            read_workflow_runs: false,
            workflow_dispatch: false,
          },
      operations: { dispatch_workflow: available },
    },
    operations: { dispatch_workflow: available },
    cached_pr_count: 0,
    open_pr_count: 0,
    draft_pr_count: 0,
    cached_issue_count: 0,
    open_issue_count: 0,
    active_authors: [],
    recent_issues: [],
    commit_timeline: [],
    releases: [],
  };
}

function workflow(name: string, action = "deploy"): WorkflowDefinitionResponse {
  return {
    id: `${name}-${action}.yml`,
    name: `${name} ${action}`,
    path: `.github/workflows/${name}-${action}.yml`,
    state: "active",
    available: true,
    definition_sha: `${name}-${action}-definition`,
    inputs: [],
    web_url: `https://github.com/acme/${name}/actions/workflows/${name}-${action}.yml`,
  };
}

function workflowRun(name: string, overrides: Partial<WorkflowRunResponse> = {}): WorkflowRunResponse {
  return {
    actor: "octocat",
    conclusion: "success",
    created_at: "2026-08-27T12:30:00Z",
    event: "workflow_dispatch",
    head_sha: "0123456789abcdef",
    id: `${name}-run-1`,
    name: `${name} deploy`,
    ref: "feature/recent-run",
    run_number: 7,
    status: "completed",
    workflow_id: `${name}-deploy.yml`,
    ...overrides,
  };
}

function workflowFixtures(): MockRouteOverride {
  const summaries = [
    repoSummary("alpha"),
    repoSummary("beta"),
    repoSummary("legacy", false),
    repoSummary("filtered-out"),
  ];
  return (request) => {
    if (request.method === "GET" && request.url.pathname === "/api/v1/repos/summary") {
      return jsonResponse(summaries);
    }
    const catalog = request.url.pathname.match(/^\/api\/v1\/actions\/github\/acme\/([^/]+)\/workflows$/);
    if (request.method === "GET" && catalog) {
      const name = catalog[1]!;
      return jsonResponse({
        repo: { ...repoSummary(name).repo, default_branch: "trunk" },
        environments: [{ name: "production" }],
        workflows: [workflow(name)],
      });
    }
    const runs = request.url.pathname.match(/^\/api\/v1\/actions\/github\/acme\/([^/]+)\/runs$/);
    if (request.method === "GET" && runs) {
      const name = runs[1]!;
      if (request.url.searchParams.get("cursor") === "older-page") {
        return jsonResponse({
          repo: { ...repoSummary(name).repo, default_branch: "trunk" },
          exhausted: true,
          items: [
            workflowRun(name, {
              created_at: "2026-08-26T12:30:00Z",
              head_sha: "olderabcdef",
              id: `${name}-run-older`,
              ref: "release/v1",
              run_number: 5,
            }),
          ],
        });
      }
      return jsonResponse({
        repo: { ...repoSummary(name).repo, default_branch: "trunk" },
        exhausted: false,
        next_cursor: "older-page",
        items: [
          workflowRun(name),
          workflowRun(name, {
            actor: "hubot",
            created_at: "2026-08-27T11:30:00Z",
            head_sha: "fedcba9876543210",
            id: `${name}-run-2`,
            ref: "tag/v2",
            run_number: 6,
          }),
        ],
      });
    }
    const jobs = request.url.pathname.match(/^\/api\/v1\/actions\/github\/acme\/([^/]+)\/runs\/([^/]+)\/jobs$/);
    if (request.method === "GET" && jobs) {
      const runId = jobs[2]!;
      return jsonResponse({
        repo: repoSummary(jobs[1]!).repo,
        items: [
          {
            id: `${runId}-job`,
            name: runId.endsWith("run-2") ? "Verify" : "Publish",
            status: "completed",
            conclusion: "success",
            steps: [],
          },
        ],
      });
    }
    return null;
  };
}

describe("ActionsPage", () => {
  let runtime: OwnedAppRuntime;
  let api: MockApiHandle;
  let originalFetch: typeof globalThis.fetch;
  const listeners = new Set<(event: WorkspaceEventsNotification) => void>();
  const events = {
    subscribeWorkspaceEvents(listener: (event: WorkspaceEventsNotification) => void) {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
  };

  function renderPage(workflowActions = createWorkflowActionsStore({ runtime })) {
    render(ActionsPage, {
      context: new Map([
        [
          STORES_KEY,
          {
            workflowActions,
            events,
          },
        ],
      ]),
    });
    return workflowActions;
  }

  let observeEnd: IntersectionObserverCallback | undefined;
  beforeEach(() => {
    observeEnd = undefined;
    vi.stubGlobal(
      "IntersectionObserver",
      class {
        constructor(callback: IntersectionObserverCallback) {
          observeEnd = callback;
        }
        observe() {}
        disconnect() {}
      },
    );
    listeners.clear();
    originalFetch = globalThis.fetch;
    api = createMockApiFetch([workflowFixtures()]);
    globalThis.fetch = api.fetch;
    runtime = makeAppRuntime();
    runtimeHolder.value = runtime;
    setGlobalRepo("github|github.com/acme/alpha,github|github.com/acme/beta,github|github.com/acme/legacy");
  });

  afterEach(async () => {
    cleanup();
    vi.useRealTimers();
    localStorage.clear();
    vi.unstubAllGlobals();
    setGlobalRepo(undefined);
    globalThis.fetch = originalFetch;
    runtimeHolder.value = undefined;
    await Effect.runPromise(runtime.disposeEffect);
  });

  it("returns runs to the top when sorting or selecting a workflow", async () => {
    api = createMockApiFetch([
      (request) =>
        request.url.pathname === "/api/v1/actions/github/acme/alpha/workflows"
          ? jsonResponse({
              repo: repoSummary("alpha").repo,
              environments: [],
              workflows: [workflow("alpha"), workflow("alpha", "test")],
            })
          : null,
      workflowFixtures(),
    ]);
    globalThis.fetch = api.fetch;
    renderPage();
    await fireEvent.click(await screen.findByRole("button", { name: /alpha deploy/ }));
    await screen.findByRole("button", { name: /Run 7 alpha deploy/ });
    const viewport = screen.getByLabelText("Recent workflow runs");
    viewport.style.overflowY = "auto";
    Object.defineProperty(viewport, "scrollHeight", { value: 500 });
    Object.defineProperty(viewport, "clientHeight", { value: 100 });
    viewport.scrollTop = 250;
    await fireEvent.click(screen.getByRole("button", { name: "Status" }));
    expect(viewport.scrollTop).toBe(0);
    viewport.scrollTop = 250;
    await fireEvent.click(screen.getByRole("button", { name: /alpha test/ }));
    await waitFor(() => expect(screen.getByLabelText("Recent workflow runs").scrollTop).toBe(0));
    const nextViewport = screen.getByLabelText("Recent workflow runs");
    nextViewport.scrollTop = 250;
    await fireEvent.click(
      within(screen.getByRole("navigation", { name: "Actions repositories" })).getByRole("button", { name: /beta/ }),
    );
    await fireEvent.click(await screen.findByRole("button", { name: /beta deploy/ }));
    expect(screen.getByLabelText("Recent workflow runs").scrollTop).toBe(0);
  });

  it("refreshes only the visible repository's runs from workflow activity and preserves the form", async () => {
    let reads = 0;
    api = createMockApiFetch([
      (request) => {
        if (request.url.pathname !== "/api/v1/actions/github/acme/alpha/runs") return null;
        reads++;
        return jsonResponse({
          repo: repoSummary("alpha").repo,
          items: [
            workflowRun("alpha", {
              status: reads === 1 ? "in_progress" : "completed",
              conclusion: reads === 1 ? "" : "success",
            }),
          ],
          exhausted: true,
        });
      },
      workflowFixtures(),
    ]);
    globalThis.fetch = api.fetch;
    const store = renderPage();
    await fireEvent.click(await screen.findByRole("button", { name: /alpha deploy/ }));
    await screen.findByRole("button", { name: /Run 7 alpha deploy/ });
    const viewport = screen.getByLabelText("Recent workflow runs");
    viewport.style.overflowY = "auto";
    Object.defineProperty(viewport, "scrollHeight", { value: 500 });
    Object.defineProperty(viewport, "clientHeight", { value: 100 });
    viewport.scrollTop = 250;
    const refInput = screen.getByRole("textbox", { name: "Git ref" }) as HTMLInputElement;
    await fireEvent.input(refInput, { target: { value: "feature/draft" } });
    const payload = { provider: "github", platform_host: "github.com", platform_repo_id: 1003 };
    for (const identity of [
      { ...payload, platform_repo_id: 1004 },
      { ...payload, platform_host: "github.example.com" },
      payload,
    ]) {
      for (const listener of listeners) listener({ type: "workflow_runs_changed", payload: identity });
    }
    const ref: WorkflowRepositoryRef = {
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "alpha",
      repoPath: "acme/alpha",
      repositoryKey: { kind: "id", id: 1003 },
    };
    await waitFor(() => expect(store.getRuns(ref)[0]?.status).toBe("completed"));
    expect(reads).toBe(2);
    expect(viewport.scrollTop).toBe(250);
    expect(refInput.value).toBe("feature/draft");
    cleanup();
    expect(listeners.size).toBe(0);
  });

  it("polls runs every 30 seconds only while one is unfinished", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    let reads = 0;
    let finished = false;
    const runs: MockRouteOverride = (request) => {
      if (request.url.pathname !== "/api/v1/actions/github/acme/alpha/runs") return null;
      reads++;
      const item = workflowRun("alpha", {
        status: finished ? "completed" : "in_progress",
        conclusion: finished ? "failure" : "",
      });
      return jsonResponse({ repo: repoSummary("alpha").repo, items: [item], exhausted: true });
    };
    api = createMockApiFetch([runs, workflowFixtures()]);
    globalThis.fetch = api.fetch;
    renderPage();
    await fireEvent.click(await screen.findByRole("button", { name: /alpha deploy/ }));
    await screen.findByRole("button", { name: /Run 7 alpha deploy/ });

    finished = true;
    await vi.advanceTimersByTimeAsync(30_000);
    await waitFor(() => expect(screen.getByRole("table").textContent).toContain("failure"));
    expect(reads).toBe(2);

    await vi.advanceTimersByTimeAsync(90_000);
    expect(reads).toBe(2);
  });

  it("stops polling after a failed read until Retry succeeds", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    let reads = 0;
    const runs: MockRouteOverride = (request) => {
      if (request.url.pathname !== "/api/v1/actions/github/acme/alpha/runs") return null;
      if (++reads === 2) return jsonResponse({ code: "rateLimited", detail: "Rate limited" }, 429);
      const item = workflowRun("alpha", { status: "in_progress", conclusion: "" });
      return jsonResponse({ repo: repoSummary("alpha").repo, items: [item], exhausted: true });
    };
    api = createMockApiFetch([runs, workflowFixtures()]);
    globalThis.fetch = api.fetch;
    renderPage();
    await fireEvent.click(await screen.findByRole("button", { name: /alpha deploy/ }));
    await screen.findByRole("button", { name: /Run 7 alpha deploy/ });

    await vi.advanceTimersByTimeAsync(30_000);
    const retry = await screen.findByRole("button", { name: "Retry" });
    await vi.advanceTimersByTimeAsync(90_000);
    expect(reads).toBe(2);

    await fireEvent.click(retry);
    await waitFor(() => expect(screen.queryByText("Workflow data may be stale.")).toBeNull());
    await vi.advanceTimersByTimeAsync(30_000);
    expect(reads).toBe(4);
  });

  it("keeps polling after a failed older-page read and keeps its Retry until it succeeds", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    let reads = 0;
    let olderFails = true;
    let finished = false;
    const runs: MockRouteOverride = (request) => {
      if (request.url.pathname !== "/api/v1/actions/github/acme/alpha/runs") return null;
      reads++;
      const repo = repoSummary("alpha").repo;
      if (request.url.searchParams.get("cursor") === "older-page") {
        if (olderFails) return jsonResponse({ code: "upstreamError", detail: "Unavailable" }, 502);
        const older = workflowRun("alpha", { id: "older", run_number: 5 });
        return jsonResponse({ repo, items: [older], exhausted: true });
      }
      const item = workflowRun("alpha", {
        status: finished ? "completed" : "in_progress",
        conclusion: finished ? "failure" : "",
      });
      return jsonResponse({ repo, items: [item], next_cursor: "older-page", exhausted: false });
    };
    api = createMockApiFetch([runs, workflowFixtures()]);
    globalThis.fetch = api.fetch;
    renderPage();
    await fireEvent.click(await screen.findByRole("button", { name: /alpha deploy/ }));
    await waitFor(() => expect(observeEnd).toBeDefined());
    observeEnd!([{ isIntersecting: true } as IntersectionObserverEntry], {} as IntersectionObserver);
    await screen.findByRole("button", { name: "Retry" });

    finished = true;
    await vi.advanceTimersByTimeAsync(30_000);
    await waitFor(() => expect(screen.getByRole("table").textContent).toContain("failure"));
    expect(reads).toBe(3);
    await vi.advanceTimersByTimeAsync(90_000);
    expect(reads).toBe(3);

    olderFails = false;
    await fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect(await screen.findByRole("button", { name: /Run 5 alpha deploy/ })).toBeTruthy();
    expect(reads).toBe(4);
  });

  it("shows the outcome of a watched run that a new arrival pushes onto the second page", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    let arrived = false;
    const runs: MockRouteOverride = (request) => {
      if (request.url.pathname !== "/api/v1/actions/github/acme/alpha/runs") return null;
      const repo = repoSummary("alpha").repo;
      const finished = Array.from({ length: 49 }, (_, i) =>
        workflowRun("alpha", { id: `run-${50 - i}`, run_number: 50 - i }),
      );
      const watched = workflowRun("alpha", {
        id: "watched",
        run_number: 1,
        status: arrived ? "completed" : "in_progress",
        conclusion: arrived ? "failure" : "",
      });
      if (request.url.searchParams.get("cursor") === "page-2") {
        return jsonResponse({ repo, items: [watched], exhausted: true });
      }
      if (!arrived) return jsonResponse({ repo, items: [...finished, watched], exhausted: true });
      const arrival = workflowRun("alpha", { id: "run-51", run_number: 51 });
      return jsonResponse({ repo, items: [arrival, ...finished], next_cursor: "page-2", exhausted: false });
    };
    api = createMockApiFetch([runs, workflowFixtures()]);
    globalThis.fetch = api.fetch;
    renderPage();
    await fireEvent.click(await screen.findByRole("button", { name: /alpha deploy/ }));
    await screen.findByRole("button", { name: /Run 1 alpha deploy/ });

    arrived = true;
    await vi.advanceTimersByTimeAsync(30_000);
    await screen.findByRole("button", { name: /Run 51 alpha deploy/ });
    await waitFor(() => expect(screen.getByRole("table").textContent).toContain("failure"));
  });

  it("keeps the 30 second poll while run jobs are opened", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    let reads = 0;
    const runs: MockRouteOverride = (request) => {
      if (request.url.pathname !== "/api/v1/actions/github/acme/alpha/runs") return null;
      reads++;
      const item = workflowRun("alpha", { status: "in_progress", conclusion: "" });
      return jsonResponse({ repo: repoSummary("alpha").repo, items: [item], exhausted: true });
    };
    api = createMockApiFetch([runs, workflowFixtures()]);
    globalThis.fetch = api.fetch;
    renderPage();
    await fireEvent.click(await screen.findByRole("button", { name: /alpha deploy/ }));
    const run = await screen.findByRole("button", { name: /Run 7 alpha deploy/ });

    for (let i = 0; i < 6; i++) {
      await fireEvent.click(run);
      await fireEvent.click(run);
      await vi.advanceTimersByTimeAsync(20_000);
    }
    expect(reads).toBeGreaterThanOrEqual(4);
  });

  it("re-reads the stored runs when the page is opened again", async () => {
    let reads = 0;
    const runs: MockRouteOverride = (request) => {
      if (request.url.pathname !== "/api/v1/actions/github/acme/alpha/runs") return null;
      reads++;
      return jsonResponse({ repo: repoSummary("alpha").repo, items: [workflowRun("alpha")], exhausted: true });
    };
    api = createMockApiFetch([runs, workflowFixtures()]);
    globalThis.fetch = api.fetch;
    const store = renderPage();
    await fireEvent.click(await screen.findByRole("button", { name: /alpha deploy/ }));
    await screen.findByRole("button", { name: /Run 7 alpha deploy/ });
    expect(reads).toBe(1);

    cleanup();
    renderPage(store);
    await waitFor(() => expect(reads).toBe(2));
  });

  it("filters repository summaries, distinguishes unsupported repos, and demands only the selected capable repo", async () => {
    renderPage();

    const rail = await screen.findByRole("navigation", { name: "Actions repositories" });
    expect(within(rail).getByRole("button", { name: /alpha/ }).getAttribute("aria-current")).toBe("true");
    expect(within(rail).getByRole("button", { name: /beta/ })).toBeTruthy();
    expect(within(rail).getByLabelText("acme/legacy does not support workflow Actions")).toBeTruthy();
    expect(screen.queryByText("filtered-out")).toBeNull();

    await waitFor(() => {
      const paths = api.requests.map((request) => request.url.pathname);
      expect(paths).toContain("/api/v1/actions/github/acme/alpha/workflows");
      expect(paths.some((path) => path.includes("/legacy/"))).toBe(false);
    });

    const searchbox = () => screen.getByRole<HTMLInputElement>("searchbox", { name: "Search Actions repositories" });
    await fireEvent.input(searchbox(), { target: { value: "beta" } });
    expect(within(rail).queryByText("alpha")).toBeNull();
    expect(within(rail).getByText("beta")).toBeTruthy();

    cleanup();
    renderPage();
    const reloadedRail = await screen.findByRole("navigation", { name: "Actions repositories" });
    await within(reloadedRail).findByText("beta");
    expect(searchbox().value).toBe("beta");
    expect(within(reloadedRail).queryByText("alpha")).toBeNull();
  });

  it("does not demand workflows without a verified repository ID", async () => {
    const summary = repoSummary("alpha");
    api = createMockApiFetch([
      (request) =>
        request.url.pathname === "/api/v1/repos/summary"
          ? jsonResponse([{ ...summary, repo: { ...summary.repo, platform_repo_id: undefined } }])
          : null,
      workflowFixtures(),
    ]);
    globalThis.fetch = api.fetch;
    renderPage();

    expect(await screen.findByText("Workflow Actions unavailable")).toBeTruthy();
    expect(api.requests.some((request) => request.url.pathname.includes("/actions/"))).toBe(false);
  });

  it("does not reuse a draft across repositories with the same workflow ID and definition", async () => {
    api = createMockApiFetch([
      (request) => {
        const match = request.url.pathname.match(/^\/api\/v1\/actions\/github\/acme\/(alpha|beta)\/workflows$/);
        return match
          ? jsonResponse({
              repo: { ...repoSummary(match[1]!).repo, default_branch: "trunk" },
              environments: [],
              workflows: [workflow("shared")],
            })
          : null;
      },
      workflowFixtures(),
    ]);
    globalThis.fetch = api.fetch;
    const store = renderPage();
    await fireEvent.click(await screen.findByRole("button", { name: /shared deploy/ }));
    await fireEvent.input(screen.getByRole("textbox", { name: "Git ref" }), { target: { value: "alpha-only-draft" } });

    const betaRef: WorkflowRepositoryRef = {
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "beta",
      repoPath: "acme/beta",
      repositoryKey: { kind: "id", id: 1004 },
    };
    store.loadCatalog(betaRef);
    await waitFor(() => expect(store.getCatalog(betaRef)).not.toBeNull());
    store.selectWorkflow(betaRef, "shared-deploy.yml");
    await fireEvent.click(
      within(screen.getByRole("navigation", { name: "Actions repositories" })).getByRole("button", { name: /beta/ }),
    );

    expect(document.querySelector<HTMLInputElement>('input[aria-label="Git ref"]')?.value).toBe("trunk");
    expect(store.getSnapshot(betaRef)?.ref.repositoryKey).toEqual({ kind: "id", id: 1004 });
  });

  it("retries an initial catalog failure in place", async () => {
    let catalogReads = 0;
    api = createMockApiFetch([
      (request) =>
        request.url.pathname === "/api/v1/actions/github/acme/alpha/workflows" && ++catalogReads === 1
          ? jsonResponse({ code: "upstreamError", detail: "Unavailable" }, 502)
          : undefined,
      workflowFixtures(),
    ]);
    globalThis.fetch = api.fetch;
    renderPage();

    await fireEvent.click(await screen.findByRole("button", { name: "Retry workflows" }));

    expect(await screen.findByRole("button", { name: /alpha deploy/ })).toBeTruthy();
    expect(screen.queryByText("Could not load workflows.")).toBeNull();
    expect(catalogReads).toBe(2);
  });

  it("reads jobs once per expanded run and keeps other expanded runs open on collapse", async () => {
    const workflowActions = createWorkflowActionsStore({ runtime });
    const loadJobs = vi.spyOn(workflowActions, "loadJobs");
    render(ActionsPage, {
      context: new Map([[STORES_KEY, { workflowActions, events }]]),
    });

    await fireEvent.click(await screen.findByRole("button", { name: /alpha deploy/ }));
    const newest = await screen.findByRole("button", { name: /Run 7 alpha deploy/ });
    const older = await screen.findByRole("button", { name: /Run 6 alpha deploy/ });
    await fireEvent.click(newest);
    await fireEvent.click(older);
    await screen.findByRole("button", { name: /Verify/ });
    expect(loadJobs.mock.calls.map(([, runId]) => runId)).toEqual(["alpha-run-1", "alpha-run-2"]);
    expect(api.requests.map((request) => request.url.pathname)).toContain(
      "/api/v1/actions/github/acme/alpha/runs/alpha-run-1/jobs",
    );

    await fireEvent.click(newest);
    expect(loadJobs).toHaveBeenCalledTimes(2);
    expect(older.getAttribute("aria-expanded")).toBe("true");
    expect(screen.getByRole("button", { name: /Verify/ })).toBeTruthy();
  });

  it.each(["workflow_runs_changed", "reconnect.stale"] as const)("refreshes jobs on %s", async (type) => {
    let finished = false;
    const jobs: MockRouteOverride = (request) => {
      const { pathname } = request.url;
      if (pathname === "/api/v1/actions/github/acme/alpha/runs") {
        const item = workflowRun("alpha", {
          status: finished ? "completed" : "in_progress",
          conclusion: finished ? "failure" : "",
        });
        return jsonResponse({ repo: repoSummary("alpha").repo, items: [item], exhausted: true });
      }
      if (!pathname.endsWith("/alpha-run-1/jobs")) return null;
      const job = {
        id: "job-1",
        name: "Verify",
        status: finished ? "completed" : "in_progress",
        conclusion: finished ? "failure" : "",
        steps: [],
      };
      return jsonResponse({ repo: repoSummary("alpha").repo, items: [job] });
    };
    api = createMockApiFetch([jobs, workflowFixtures()]);
    globalThis.fetch = api.fetch;
    renderPage();

    await fireEvent.click(await screen.findByRole("button", { name: /alpha deploy/ }));
    await fireEvent.click(await screen.findByRole("button", { name: /Run 7 alpha deploy/ }));
    await screen.findByRole("button", { name: /Verify.*in progress/ });
    finished = true;
    const payload = { provider: "github", platform_host: "github.com", platform_repo_id: 1003 };
    for (const listener of listeners) listener(type === "reconnect.stale" ? { type, payload: {} } : { type, payload });

    expect(await screen.findByRole("button", { name: /Verify.*failure/ })).toBeTruthy();
  });

  it("changes visible runs when switching workflows without refetching cached jobs", async () => {
    const twoWorkflows: MockRouteOverride = (request) => {
      if (request.method !== "GET" || request.url.pathname !== "/api/v1/actions/github/acme/alpha/workflows")
        return null;
      return jsonResponse({
        repo: { ...repoSummary("alpha").repo, default_branch: "trunk" },
        environments: [],
        workflows: [workflow("alpha"), workflow("alpha", "verify")],
      });
    };
    api = createMockApiFetch([twoWorkflows, workflowFixtures()]);
    globalThis.fetch = api.fetch;
    renderPage();

    await fireEvent.click(await screen.findByRole("button", { name: /alpha deploy/ }));
    await fireEvent.click(await screen.findByRole("button", { name: /Run 7 alpha deploy/ }));
    await screen.findByRole("button", { name: /Publish/ });
    const jobReads = api.requests.filter((request) => request.url.pathname.endsWith("/jobs")).length;

    await fireEvent.click(screen.getByRole("button", { name: /alpha verify/ }));
    await waitFor(() => {
      const runReads = api.requests.filter((request) => request.url.pathname.endsWith("/runs"));
      expect(runReads.at(-1)?.url.searchParams.get("workflow_id")).toBe("alpha-verify.yml");
    });
    expect(screen.queryByRole("button", { name: /Publish/ })).toBeNull();
    expect(api.requests.filter((request) => request.url.pathname.endsWith("/jobs"))).toHaveLength(jobReads);
  });

  it("loads an older run page without changing the repository default ref seed", async () => {
    renderPage();

    await fireEvent.click(await screen.findByRole("button", { name: /alpha deploy/ }));
    expect((screen.getByRole("textbox", { name: "Git ref" }) as HTMLInputElement).value).toBe("trunk");
    await waitFor(() => expect(observeEnd).toBeDefined());
    observeEnd!([{ isIntersecting: true } as IntersectionObserverEntry], {} as IntersectionObserver);
    expect(await screen.findByRole("button", { name: /Run 5 alpha deploy/ })).toBeTruthy();
    expect((screen.getByRole("textbox", { name: "Git ref" }) as HTMLInputElement).value).toBe("trunk");
    const olderRequest = api.requests.find(
      (request) =>
        request.url.pathname.endsWith("/actions/github/acme/alpha/runs") &&
        request.url.searchParams.get("cursor") === "older-page",
    );
    expect(olderRequest).toBeTruthy();
  });

  it("renders an empty runs read failure as an error instead of a successful empty state", async () => {
    const runsFailure: MockRouteOverride = (request) => {
      if (request.method !== "GET" || request.url.pathname !== "/api/v1/actions/github/acme/alpha/runs") return null;
      return jsonResponse(
        {
          code: "internalError",
          detail: "Recent workflow runs could not be loaded.",
          status: 500,
        },
        500,
      );
    };
    api = createMockApiFetch([runsFailure, workflowFixtures()]);
    globalThis.fetch = api.fetch;
    renderPage();
    await fireEvent.click(await screen.findByRole("button", { name: /alpha deploy/ }));

    expect((await screen.findByRole("alert")).textContent).toContain("Recent workflow runs could not be loaded.");
    expect(screen.queryByText("No recent workflow runs.")).toBeNull();
  });

  it("retries a failed first runs read in place, even after a dispatch adds a run", async () => {
    let runReads = 0;
    let answerRetry = () => {};
    const retryHeld = new Promise<void>((resolve) => (answerRetry = resolve));
    api = createMockApiFetch([
      (request) => {
        if (request.method === "POST" && request.url.pathname.endsWith("/workflows/alpha-deploy.yml/dispatch")) {
          return jsonResponse(
            {
              accepted: true,
              dispatch_id: "dispatch-1",
              actor: "maintainer",
              run: workflowRun("alpha", { id: "dispatched-run", run_number: 11 }),
            },
            202,
          );
        }
        if (request.url.pathname !== "/api/v1/actions/github/acme/alpha/runs") return undefined;
        if (++runReads === 1) return jsonResponse({ code: "upstreamError", detail: "Unavailable" }, 502);
        return retryHeld.then(() => undefined);
      },
      workflowFixtures(),
    ]);
    globalThis.fetch = api.fetch;
    renderPage();
    await fireEvent.click(await screen.findByRole("button", { name: /alpha deploy/ }));
    await screen.findByRole("button", { name: "Retry" });

    await fireEvent.click(screen.getByRole("button", { name: "Run workflow" }));
    expect(await screen.findByRole("button", { name: /Run 11 alpha deploy/ })).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Retry" }));

    await waitFor(() => expect(runReads).toBe(2));
    expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
    answerRetry();

    expect(await screen.findByRole("button", { name: /Run 7 alpha deploy/ })).toBeTruthy();
    expect(screen.queryByText("Workflow data may be stale.")).toBeNull();
    expect(runReads).toBe(2);
  });

  it("shows job failures inside their expanded run and retries them in place", async () => {
    let failJobs = true;
    const jobsFailure: MockRouteOverride = (request) => {
      if (
        !failJobs ||
        request.method !== "GET" ||
        request.url.pathname !== "/api/v1/actions/github/acme/alpha/runs/alpha-run-1/jobs"
      )
        return null;
      return jsonResponse(
        {
          code: "internalError",
          detail: "Workflow jobs could not be loaded.",
          status: 500,
        },
        500,
      );
    };
    api = createMockApiFetch([jobsFailure, workflowFixtures()]);
    globalThis.fetch = api.fetch;
    renderPage();
    await fireEvent.click(await screen.findByRole("button", { name: /alpha deploy/ }));

    const run = await screen.findByRole("button", { name: /Run 7 alpha deploy/ });
    await fireEvent.click(run);

    expect((await screen.findByRole("alert")).textContent).toContain("Workflow jobs could not be loaded.");
    expect(screen.getByRole("button", { name: /Run 7 alpha deploy/ })).toBe(run);
    expect(run.getAttribute("aria-expanded")).toBe("true");
    expect(screen.queryByText("No jobs available.")).toBeNull();
    await fireEvent.click(run);
    expect(screen.queryByRole("alert")).toBeNull();
    await fireEvent.click(run);
    await screen.findByRole("alert");

    failJobs = false;
    await fireEvent.click(screen.getByRole("button", { name: "Retry jobs" }));
    await screen.findByRole("button", { name: /Publish/ });
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("reloads a changed workflow definition once after conflict without replaying dispatch", async () => {
    let catalogReads = 0;
    const conflictRecovery: MockRouteOverride = (request) => {
      if (request.method === "GET" && request.url.pathname === "/api/v1/actions/github/acme/alpha/workflows") {
        catalogReads += 1;
        return jsonResponse({
          repo: { ...repoSummary("alpha").repo, default_branch: "trunk" },
          environments: [],
          workflows: [
            {
              ...workflow("alpha"),
              definition_sha: catalogReads === 1 ? "alpha-definition" : "alpha-definition-2",
              inputs:
                catalogReads === 1
                  ? []
                  : [
                      {
                        name: "channel",
                        type: "choice",
                        required: true,
                        has_default: true,
                        default: "stable",
                        options: ["stable", "beta"],
                      },
                    ],
            },
          ],
        });
      }
      if (
        request.method === "POST" &&
        request.url.pathname.endsWith("/actions/github/acme/alpha/workflows/alpha-deploy.yml/dispatch")
      ) {
        return jsonResponse(
          {
            code: "conflict",
            detail: "Workflow definition changed.",
            details: { reason: "workflow_definition_changed" },
            status: 409,
            title: "Conflict",
            type: "about:blank",
          },
          409,
        );
      }
      return null;
    };
    api = createMockApiFetch([conflictRecovery, workflowFixtures()]);
    globalThis.fetch = api.fetch;
    renderPage();

    await fireEvent.click(await screen.findByRole("button", { name: /alpha deploy/ }));
    await fireEvent.click(screen.getByRole("button", { name: "Run workflow" }));
    await fireEvent.click(await screen.findByRole("button", { name: "Reload workflows" }));
    expect(await screen.findByRole("combobox", { name: "channel" })).toBeTruthy();
    expect(catalogReads).toBe(2);
    expect(api.requests.filter((request) => request.method === "POST")).toHaveLength(1);
  });

  it("clears the dispatch form and visible runs while retaining jobs when a refreshed catalog removes the selection", async () => {
    let removed = false;
    api = createMockApiFetch([
      (request) =>
        removed && request.url.pathname === "/api/v1/actions/github/acme/alpha/workflows"
          ? jsonResponse({ repo: repoSummary("alpha").repo, environments: [], workflows: [] })
          : null,
      workflowFixtures(),
    ]);
    globalThis.fetch = api.fetch;
    const store = renderPage();
    const ref: WorkflowRepositoryRef = {
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "alpha",
      repoPath: "acme/alpha",
      repositoryKey: { kind: "id", id: 1003 },
    };
    await fireEvent.click(await screen.findByRole("button", { name: /alpha deploy/ }));
    await fireEvent.click(await screen.findByRole("button", { name: /Run 7 alpha deploy/ }));
    await waitFor(() => expect(store.getJobs(ref, "alpha-run-1")).toHaveLength(1));
    expect(screen.getByRole("button", { name: "Run workflow" })).toBeTruthy();

    removed = true;
    store.refreshCatalog(ref, "alpha-deploy.yml");
    await waitFor(() => expect(screen.queryByRole("button", { name: "Run workflow" })).toBeNull());
    expect(store.getSnapshot(ref)).toMatchObject({
      selectedWorkflow: null,
      runs: [],
      runsPage: { nextCursor: null, exhausted: false, loadingMore: false },
      loading: { catalog: false, runs: false, jobs: [] },
    });
    expect(store.getJobs(ref, "alpha-run-1")).toHaveLength(1);
    expect(screen.queryByRole("button", { name: /Run 7 alpha deploy/ })).toBeNull();
  });

  it("shows a rejected dispatch and requires confirmation before retrying", async () => {
    const rejection: MockRouteOverride = (request) => {
      if (
        request.method !== "POST" ||
        !request.url.pathname.endsWith("/actions/github/acme/alpha/workflows/alpha-deploy.yml/dispatch")
      ) {
        return null;
      }
      return jsonResponse(
        {
          code: "forbidden",
          detail: "Workflow dispatch is forbidden.",
          status: 403,
          title: "Rejected",
          type: "about:blank",
        },
        403,
      );
    };
    api = createMockApiFetch([rejection, workflowFixtures()]);
    globalThis.fetch = api.fetch;
    renderPage();

    await fireEvent.click(await screen.findByRole("button", { name: /alpha deploy/ }));
    await fireEvent.click(screen.getByRole("button", { name: "Run workflow" }));
    expect((await screen.findByRole("alert")).textContent).toContain("Workflow dispatch is forbidden.");
    expect(api.requests.filter((request) => request.method === "POST")).toHaveLength(1);
    await fireEvent.click(screen.getByRole("button", { name: "Run again" }));
    expect(await screen.findByRole("button", { name: "Run workflow" })).toBeTruthy();
    expect(api.requests.filter((request) => request.method === "POST")).toHaveLength(1);
  });

  it("dispatches the same workflow twice only after two deliberate confirmations", async () => {
    let dispatches = 0;
    const accepted: MockRouteOverride = (request) => {
      if (
        request.method !== "POST" ||
        !request.url.pathname.endsWith("/actions/github/acme/alpha/workflows/alpha-deploy.yml/dispatch")
      ) {
        return null;
      }
      dispatches += 1;
      return jsonResponse(
        {
          accepted: true,
          dispatch_id: `dispatch-${dispatches}`,
          actor: "maintainer",
          run: workflowRun("alpha", {
            actor: "maintainer",
            head_sha: `head-${dispatches}`,
            id: `repeat-run-${dispatches}`,
            ref: "trunk",
            run_number: 10 + dispatches,
            web_url: `https://github.com/acme/alpha/actions/runs/${dispatches}`,
          }),
        },
        202,
      );
    };
    api = createMockApiFetch([accepted, workflowFixtures()]);
    globalThis.fetch = api.fetch;
    renderPage();

    await fireEvent.click(await screen.findByRole("button", { name: /alpha deploy/ }));
    await fireEvent.click(screen.getByRole("button", { name: "Run workflow" }));
    expect(await screen.findByText("repeat-run-1")).toBeTruthy();
    expect(dispatches).toBe(1);

    await fireEvent.click(screen.getByRole("button", { name: "Run again" }));
    expect(await screen.findByRole("button", { name: "Run workflow" })).toBeTruthy();
    expect(dispatches).toBe(1);
    await fireEvent.click(screen.getByRole("button", { name: "Run workflow" }));
    expect(await screen.findByText("repeat-run-2")).toBeTruthy();
    expect(dispatches).toBe(2);
  });
});
