import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/svelte";
import { tick } from "svelte";
import { Effect } from "effect";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import WorkspaceListSidebar from "./WorkspaceListSidebarTestHarness.svelte";
import { createDetailStore } from "../../stores/detail.svelte.js";
import { makeTestAppRuntime } from "../../testing/effect-layers.js";
import type { GeneratedClient } from "../../api/generated-api.js";
import {
  getNewWorkspaceSeedRepo,
  isNewWorkspaceDialogOpen,
  resetNewWorkspaceDialogState,
} from "../../stores/new-workspace.svelte.js";
import {
  getWorkspaceRepoCatalog,
  isWorkspaceRepoCatalogReady,
  setWorkspaceRepoCatalog,
} from "../../stores/workspace-repo-catalog.svelte.js";
import { repositoryKeyToWire, type RepositoryKey } from "../../api/repository-key.js";
import { getFlashes } from "../../stores/flash.svelte.js";
import { workspaceListSortOptions } from "./workspaceListSort.js";

const mockGet = vi.fn();
const mockPost = vi.fn();
const mockDelete = vi.fn();
const mockNavigate = vi.fn();
const subscribeWorkspaceEvents = vi.fn();
let workspaceEventsSubscriber: ((event: unknown) => void) | undefined;
let detailStore: Pick<ReturnType<typeof createDetailStore>, "isPullMerging">;
let quickActions: { label: string; agent: string; prompt: string }[] = [];
const helperTargets = [{ key: "helper", label: "Helper", kind: "agent", source: "config", available: true }];
let launchTargets: ((typeof helperTargets)[number] & { disabled_reason?: string })[] = helperTargets;

vi.mock("../../context.js", () => ({
  getStores: () => ({
    events: { subscribeWorkspaceEvents },
    detail: detailStore,
    settings: { getQuickActions: () => quickActions, getLaunchTargets: () => launchTargets },
  }),
}));

vi.mock("../../app/runtime.js", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../app/runtime.js")>();
  const { makeGeneratedClientFromRouteMocks } = await import("../../testing/test/route-mock-client.js");
  const client = {
    DELETE: (...args: unknown[]) => mockDelete(...args),
    GET: (...args: unknown[]) => mockGet(...args),
    POST: (...args: unknown[]) => mockPost(...args),
  };
  return {
    ...actual,
    makeAppRuntime: () => actual.makeAppRuntime(makeGeneratedClientFromRouteMocks(client)),
  };
});

vi.mock("../../stores/router.svelte.ts", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../stores/router.svelte.ts")>()),
  navigate: (path: string) => mockNavigate(path),
}));

function emitWorkspaceStatus(): void {
  workspaceEventsSubscriber?.({ type: "workspace_status", payload: {} });
}

interface WorkspaceFixtureOptions {
  id: string;
  provider: string;
  platformHost: string;
  repositoryKey?: RepositoryKey | undefined;
  owner: string;
  name: string;
  number: number;
  title?: string;
  branch?: string;
  itemType?: "pull_request" | "issue" | "kata_task" | "adhoc";
  itemKey?: string;
  isDraft?: boolean;
  kata?: {
    daemon_id: string;
    project_uid: string;
    project_name?: string;
    issue_uid: string;
    short_id?: string;
    qualified_id?: string;
    title?: string;
  };
  createdAt?: string;
  tmuxLastOutputAt?: string | null;
  itemLastActivityAt?: string | null;
  additions?: number | null;
  deletions?: number | null;
  commitsAhead?: number | null;
  commitsBehind?: number | null;
  tmuxWorking?: boolean;
  tmuxPaneTitle?: string | null;
  tmuxActivitySource?: string;
  agentState?: "idle" | "working" | "waiting" | "input" | "approval" | "done" | null;
  agentStateUpdatedAt?: string | null;
  status?: string;
  errorMessage?: string | null;
  associatedPRNumber?: number | null;
  sourceItemVisible?: boolean;
  worktreeDirty?: boolean;
}

function workspaceFixture({
  id,
  provider,
  platformHost,
  repositoryKey,
  owner,
  name,
  number,
  title = `PR ${number}`,
  branch = `feature-${number}`,
  itemType = "pull_request",
  itemKey,
  isDraft = false,
  kata,
  createdAt = "2026-05-12T12:00:00Z",
  tmuxLastOutputAt = null,
  itemLastActivityAt = null,
  additions = null,
  deletions = null,
  commitsAhead = null,
  commitsBehind = null,
  tmuxWorking = false,
  tmuxPaneTitle = null,
  tmuxActivitySource = "unknown",
  agentState = null,
  agentStateUpdatedAt = null,
  status = "ready",
  errorMessage = null,
  associatedPRNumber = null,
  sourceItemVisible = true,
  worktreeDirty,
}: WorkspaceFixtureOptions) {
  // Kata and ad-hoc workspaces carry no joined provider item metadata.
  const noProviderItem = itemType === "kata_task" || itemType === "adhoc";
  return {
    id,
    repo: {
      provider,
      platform_host: platformHost,
      ...repositoryKeyToWire(repositoryKey),
      owner,
      name,
      repo_path: `${owner}/${name}`,
    },
    platform_host: platformHost,
    repo_owner: owner,
    repo_name: name,
    item_type: itemType,
    item_number: number,
    ...(itemKey === undefined ? {} : { item_key: itemKey }),
    ...(kata === undefined ? {} : { kata }),
    git_head_ref: branch,
    worktree_path: `/tmp/${id}`,
    tmux_session: id,
    tmux_working: tmuxWorking,
    tmux_pane_title: tmuxPaneTitle,
    tmux_activity_source: tmuxActivitySource,
    agent_state: agentState,
    agent_state_updated_at: agentStateUpdatedAt,
    status,
    error_message: errorMessage,
    created_at: createdAt,
    tmux_last_output_at: tmuxLastOutputAt,
    item_last_activity_at: itemLastActivityAt,
    mr_title: noProviderItem ? null : title,
    mr_state: noProviderItem ? null : "open",
    mr_is_draft: noProviderItem ? null : isDraft,
    mr_additions: additions,
    mr_deletions: deletions,
    commits_ahead: commitsAhead,
    commits_behind: commitsBehind,
    associated_pr_number: associatedPRNumber,
    source_item_visible: sourceItemVisible,
    ...(worktreeDirty === undefined ? {} : { worktree_dirty: worktreeDirty }),
  };
}

// Three workspaces across two repos with distinct creation and
// activity timestamps, listed in API order (created_at DESC).
function sortFixtures() {
  return [
    workspaceFixture({
      id: "ws-new",
      provider: "github",
      platformHost: "github.com",
      owner: "kenn-io",
      name: "kenn-forge",
      number: 3,
      title: "Newest created",
      createdAt: "2026-05-12T12:00:00Z",
      tmuxLastOutputAt: "2026-05-12T13:00:00Z",
    }),
    workspaceFixture({
      id: "ws-mid",
      provider: "github",
      platformHost: "github.com",
      owner: "kenn-io",
      name: "agentsview",
      number: 2,
      title: "Most recently active",
      createdAt: "2026-05-11T12:00:00Z",
      tmuxLastOutputAt: "2026-05-14T09:00:00Z",
    }),
    workspaceFixture({
      id: "ws-old",
      provider: "github",
      platformHost: "github.com",
      owner: "kenn-io",
      name: "kenn-forge",
      number: 1,
      title: "Oldest without activity",
      createdAt: "2026-05-10T12:00:00Z",
    }),
  ];
}

// Focuses a row after a keyboard event. jsdom 31 matches :focus-visible for
// every focused element; pointer modality is supplied explicitly where tested.
async function keyboardFocus(row: HTMLElement): Promise<void> {
  await fireEvent.keyDown(document.body, { key: "Tab" });
  row.focus();
  await tick();
}

function rowTitles(container: HTMLElement): string[] {
  return Array.from(container.querySelectorAll(".ws-name")).map((el) => el.textContent?.trim() ?? "");
}

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, reject, resolve };
}

describe("WorkspaceListSidebar", () => {
  beforeEach(() => {
    detailStore = { isPullMerging: () => false };
    quickActions = [];
    launchTargets = helperTargets;
    mockGet.mockReset();
    mockPost.mockReset();
    mockDelete.mockReset();
    mockNavigate.mockReset();
    workspaceEventsSubscriber = undefined;
    subscribeWorkspaceEvents.mockReset();
    subscribeWorkspaceEvents.mockImplementation((subscriber: (event: unknown) => void) => {
      workspaceEventsSubscriber = subscriber;
      return () => {
        if (workspaceEventsSubscriber === subscriber) workspaceEventsSubscriber = undefined;
      };
    });
    resetNewWorkspaceDialogState();
    setWorkspaceRepoCatalog(undefined, false);
    localStorage.clear();
    sessionStorage.clear();
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: { writeText: vi.fn().mockResolvedValue(undefined) },
    });
  });

  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
    vi.useRealTimers();
  });

  it("loads without secure-context crypto APIs", async () => {
    vi.stubGlobal("crypto", {});
    mockGet.mockResolvedValue({ data: { workspaces: [] } });

    render(WorkspaceListSidebar, { props: { selectedId: "" } });

    await waitFor(() => expect(mockGet).toHaveBeenCalledWith("/snapshot", expect.anything()));
    expect(screen.getByText("Workspaces")).toBeTruthy();
  });

  it("shows merging for linked PR workspaces until the merge settles", async () => {
    const ref = {
      provider: "github",
      platformHost: "github.com",
      repositoryKey: { kind: "id" as const, id: 7001 },
      owner: "acme",
      name: "api",
      repoPath: "acme/api",
    };
    const merge = Promise.withResolvers<{ data: { merged: boolean } }>();
    const runtime = makeTestAppRuntime({
      GET: vi.fn(async () => ({
        data: {
          repo_owner: "acme",
          repo_name: "api",
          repo: {
            provider: "github",
            platform_host: "github.com",
            platform_repo_id: 7001,
            owner: "acme",
            name: "api",
            repo_path: "acme/api",
          },
          merge_request: { Number: 1 },
          events: [],
        },
      })),
      POST: vi.fn(() => merge.promise),
      PUT: vi.fn(),
      DELETE: vi.fn(),
    } as unknown as GeneratedClient);
    const store = createDetailStore({ runtime });
    detailStore = store;
    const workspaces = [
      workspaceFixture({ ...ref, id: "pr-workspace", name: "renamed-api", number: 1, title: "Linked pull request" }),
      workspaceFixture({
        ...ref,
        id: "replacement-repo",
        repositoryKey: { kind: "id", id: 7999 },
        number: 1,
        title: "Replacement repository",
      }),
      workspaceFixture({
        ...ref,
        id: "unverified-repo",
        repositoryKey: undefined,
        number: 1,
        title: "Unverified repository",
      }),
      workspaceFixture({ ...ref, id: "adhoc-workspace", number: 0, itemType: "adhoc", associatedPRNumber: 1 }),
      workspaceFixture({ ...ref, id: "other-host", number: 1, platformHost: "git.example.com" }),
      workspaceFixture({ ...ref, id: "issue-workspace", number: 1, itemType: "issue" }),
      workspaceFixture({ ...ref, id: "linked-issue", number: 2, itemType: "issue", associatedPRNumber: 1 }),
      workspaceFixture({ ...ref, id: "linked-kata", number: 0, itemType: "kata_task", associatedPRNumber: 1 }),
    ];
    mockGet.mockResolvedValue({ data: { workspaces } });
    try {
      store.loadDetail("acme", "api", 1, { ...ref, sync: false });
      await waitFor(() => expect(store.isDetailLoading()).toBe(false));
      render(WorkspaceListSidebar, { props: { selectedId: "pr-workspace" } });
      await screen.findByText("Linked pull request");

      store.mergePull(ref, 1, { method: "squash", commit_title: "Merge", commit_message: "" }, false);
      await waitFor(() => expect(screen.getAllByText("Merging")).toHaveLength(4));
      expect(within(screen.getByText("Linked pull request").closest(".ws-row")!).getByText("Merging")).toBeTruthy();
      expect(within(screen.getByText("Replacement repository").closest(".ws-row")!).queryByText("Merging")).toBeNull();
      expect(within(screen.getByText("Unverified repository").closest(".ws-row")!).queryByText("Merging")).toBeNull();

      merge.resolve({ data: { merged: true } });
      await waitFor(() => expect(screen.queryByText("Merging")).toBeNull());
      expect(screen.getByText("Linked pull request")).toBeTruthy();
    } finally {
      cleanup();
      await Effect.runPromise(runtime.disposeEffect);
    }
  });

  it.each([false, true])("restores a cached list before a remount refresh completes (empty: %s)", async (empty) => {
    const initial = empty ? [] : sortFixtures();
    mockGet.mockResolvedValue({ data: { workspaces: initial } });
    const onWorkspaceListStateChange = vi.fn();
    const view = render(WorkspaceListSidebar, {
      props: { selectedId: "", onWorkspaceListStateChange },
    });
    await waitFor(() =>
      expect(onWorkspaceListStateChange).toHaveBeenLastCalledWith({
        status: "loaded",
        total: initial.length,
      }),
    );
    await view.rerender({ showSidebar: false });

    const refresh = deferred<{ data: { workspaces: ReturnType<typeof sortFixtures> } }>();
    mockGet.mockReturnValue(refresh.promise);
    mockGet.mockClear();
    onWorkspaceListStateChange.mockClear();
    await view.rerender({ showSidebar: true });
    await waitFor(() => expect(mockGet).toHaveBeenCalledWith("/snapshot", expect.anything()));
    await waitFor(() =>
      expect(onWorkspaceListStateChange).toHaveBeenLastCalledWith({
        status: "loaded",
        total: initial.length,
      }),
    );
    expect(rowTitles(view.container)).toHaveLength(initial.length);

    refresh.resolve({ data: { workspaces: [sortFixtures()[0]!] } });
    await waitFor(() => expect(rowTitles(view.container)).toEqual(["Newest created"]));
  });

  it.each(["remote", "devbox"])("labels %s workspace rows with their execution machine on the hub", async (kind) => {
    const hostKey = kind === "devbox" ? "devbox:compute-a" : "peer-a";
    mockGet.mockImplementation((path: string) => {
      if (path === "/snapshot") {
        return Promise.resolve({
          data: {
            hosts: [
              {
                configKey: "hub",
                diagnostics: [],
                id: "hub",
                kind: "self",
                name: "Studio hub",
                federationRole: "hub",
                operationAvailability: {},
                platform: "darwin",
                preferredTransport: "local",
                reachable: true,
                tmuxSessions: [],
              },
              {
                configKey: hostKey,
                diagnostics: [],
                id: hostKey,
                kind,
                name: "Build machine",
                federationRole: kind === "devbox" ? "devbox" : "spoke",
                operationAvailability: {},
                platform: "linux",
                preferredTransport: "http",
                reachable: true,
                tmuxSessions: [],
              },
            ],
            workspaces: [
              workspaceFixture({
                id: "local-ws",
                provider: "github",
                platformHost: "github.com",
                owner: "acme",
                name: "service",
                number: 11,
                title: "Local workspace",
              }),
              {
                ...workspaceFixture({
                  id: "remote-ws",
                  provider: "github",
                  platformHost: "github.com",
                  owner: "acme",
                  name: "service",
                  number: 12,
                  title: "Remote workspace",
                }),
                fleet_host_key: hostKey,
              },
            ],
          },
        });
      }
      return Promise.resolve({ data: { workspaces: [] } });
    });

    render(WorkspaceListSidebar, {
      props: { selectedId: "" },
    });

    await screen.findByText("Remote workspace");
    expect(screen.getByTitle("Runs on Studio hub")).toBeTruthy();
    expect(screen.getByText(kind === "devbox" ? "Build machine · Devbox" : "Build machine")).toBeTruthy();
    expect(screen.getByTitle("Runs on Build machine")).toBeTruthy();
    expect(screen.queryByLabelText("Fleet hosts")).toBeNull();
    expect(screen.queryByText(hostKey)).toBeNull();
  });

  it("coalesces workspace completion bursts into one list refresh", async () => {
    mockGet.mockResolvedValue({ data: { workspaces: [] } });

    render(WorkspaceListSidebar, { props: { selectedId: "" } });
    await waitFor(() => expect(mockGet).toHaveBeenCalledWith("/snapshot", expect.anything()));
    await waitFor(() => expect(workspaceEventsSubscriber).toBeTypeOf("function"));
    mockGet.mockClear();

    emitWorkspaceStatus();
    emitWorkspaceStatus();
    emitWorkspaceStatus();
    const workspaceRequestCount = () => mockGet.mock.calls.filter(([path]) => path === "/snapshot").length;

    await new Promise((resolve) => setTimeout(resolve, 15));
    expect(workspaceRequestCount()).toBe(0);
    await waitFor(() => expect(workspaceRequestCount()).toBe(1));
    await new Promise((resolve) => setTimeout(resolve, 75));
    expect(workspaceRequestCount()).toBe(1);
  });

  it("hides the fleet status block when only the local host is present", async () => {
    mockGet.mockImplementation((path: string) => {
      if (path === "/snapshot") {
        return Promise.resolve({
          data: {
            hosts: [
              {
                configKey: "member",
                diagnostics: [],
                id: "member",
                kind: "self",
                name: "member",
                operationAvailability: {},
                platform: "linux",
                preferredTransport: "local",
                reachable: true,
                tmuxSessions: [],
              },
            ],
            workspaces: [],
          },
        });
      }
      return Promise.resolve({ data: { workspaces: [] } });
    });

    render(WorkspaceListSidebar, {
      props: { selectedId: "" },
    });

    await waitFor(() => {
      expect(mockGet).toHaveBeenCalledWith(
        "/snapshot",
        expect.objectContaining({
          params: { query: { include_peers: true } },
        }),
      );
    });
    expect(screen.queryByText("Fleet")).toBeNull();
    expect(screen.queryByText("1/1")).toBeNull();
    expect(screen.queryByText("member")).toBeNull();
    expect(screen.queryByText("self")).toBeNull();
    expect(screen.queryByText("local")).toBeNull();
  });

  it("reports when no workspaces exist", async () => {
    const onWorkspaceListStateChange = vi.fn();
    mockGet.mockImplementation((path: string) => {
      if (path === "/snapshot") {
        return Promise.resolve({
          data: {
            hosts: [
              {
                configKey: "member",
                diagnostics: [],
                id: "member",
                kind: "self",
                name: "member",
                operationAvailability: {},
                platform: "linux",
                preferredTransport: "local",
                reachable: true,
                tmuxSessions: [],
              },
            ],
            workspaces: [],
          },
        });
      }
      return Promise.resolve({ data: { workspaces: [] } });
    });

    render(WorkspaceListSidebar, {
      props: { selectedId: "", onWorkspaceListStateChange },
    });

    expect(await screen.findByText("No workspaces yet.")).toBeTruthy();
    await waitFor(() => {
      expect(onWorkspaceListStateChange).toHaveBeenLastCalledWith({
        status: "loaded",
        total: 0,
      });
    });
  });

  it("applies repository scope before the workspace text filter", async () => {
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          workspaceFixture({
            id: "api-workspace",
            provider: "github",
            platformHost: "github.com",
            owner: "acme",
            name: "api",
            number: 1,
            title: "API cleanup",
          }),
          workspaceFixture({
            id: "web-workspace",
            provider: "github",
            platformHost: "github.com",
            owner: "acme",
            name: "web",
            number: 2,
            title: "Web cleanup",
          }),
        ],
      },
    });

    render(WorkspaceListSidebar, {
      props: {
        selectedId: "",
        selectedRepos: "github|github.com/acme/api",
      },
    });

    expect(await screen.findByText("API cleanup")).toBeTruthy();
    expect(screen.queryByText("Web cleanup")).toBeNull();
    await fireEvent.input(screen.getByRole("searchbox", { name: "Filter workspaces" }), {
      target: { value: "web" },
    });
    expect(screen.queryByText("API cleanup")).toBeNull();
    expect(screen.queryByText("Web cleanup")).toBeNull();
  });

  it("applies repository scope to local and fleet workspace rows", async () => {
    mockGet.mockImplementation((path: string) => {
      if (path === "/snapshot") {
        return Promise.resolve({
          data: {
            hosts: [
              {
                configKey: "hub",
                diagnostics: [],
                id: "hub",
                kind: "self",
                name: "hub",
                operationAvailability: {},
                platform: "darwin",
                preferredTransport: "local",
                reachable: true,
                tmuxSessions: [],
              },
              {
                configKey: "member",
                diagnostics: [],
                id: "member",
                kind: "remote",
                name: "member",
                operationAvailability: {},
                platform: "linux",
                preferredTransport: "http",
                reachable: true,
                tmuxSessions: [],
              },
            ],
            workspaces: [
              workspaceFixture({
                id: "local-api",
                provider: "github",
                platformHost: "github.com",
                owner: "acme",
                name: "api",
                number: 1,
                title: "Local API",
              }),
              workspaceFixture({
                id: "local-web",
                provider: "github",
                platformHost: "github.com",
                owner: "acme",
                name: "web",
                number: 2,
                title: "Local Web",
              }),
              {
                ...workspaceFixture({
                  id: "remote-api",
                  provider: "gitlab",
                  platformHost: "gitlab.example.com",
                  owner: "platform",
                  name: "api",
                  number: 3,
                  title: "Remote API",
                }),
                fleet_host_key: "member",
                fleet_host_name: "member",
              },
              {
                ...workspaceFixture({
                  id: "remote-web",
                  provider: "gitlab",
                  platformHost: "gitlab.example.com",
                  owner: "platform",
                  name: "web",
                  number: 4,
                  title: "Remote Web",
                }),
                fleet_host_key: "member",
                fleet_host_name: "member",
              },
            ],
          },
        });
      }
      return Promise.resolve({ data: {} });
    });

    render(WorkspaceListSidebar, {
      props: {
        selectedId: "",
        selectedRepos: "github|github.com/acme/api,gitlab|gitlab.example.com/platform/api",
      },
    });

    expect(await screen.findByText("Local API")).toBeTruthy();
    expect(await screen.findByText("Remote API")).toBeTruthy();
    expect(screen.queryByText("Local Web")).toBeNull();
    expect(screen.queryByText("Remote Web")).toBeNull();
    expect(mockGet).not.toHaveBeenCalledWith("/fleet/hosts/{host_key}/workspaces", expect.anything());
  });

  it("keeps the repository catalog incomplete until the projected snapshot loads", async () => {
    const snapshot = deferred<{
      data: { hosts: Array<Record<string, unknown>>; workspaces: unknown[] };
    }>();
    mockGet.mockImplementation((path: string) => {
      if (path === "/snapshot") return snapshot.promise;
      return Promise.resolve({ data: {} });
    });

    render(WorkspaceListSidebar, { props: { selectedId: "" } });
    expect(isWorkspaceRepoCatalogReady()).toBe(false);

    snapshot.resolve({
      data: {
        hosts: [],
        workspaces: [
          workspaceFixture({
            id: "local-ws",
            provider: "github",
            platformHost: "github.com",
            owner: "local",
            name: "service",
            number: 1,
          }),
          {
            ...workspaceFixture({
              id: "remote-ws",
              provider: "github",
              platformHost: "github.com",
              owner: "remote",
              name: "service",
              number: 2,
            }),
            fleet_host_key: "member",
            fleet_host_name: "member",
          },
        ],
      },
    });

    await waitFor(() => expect(isWorkspaceRepoCatalogReady()).toBe(true));
    expect(getWorkspaceRepoCatalog().map((repo) => repo.repo_path)).toEqual(["local/service", "remote/service"]);
  });

  it("loads projected workspaces from reachable federation members without fan-out", async () => {
    mockGet.mockImplementation((path: string) => {
      if (path === "/snapshot") {
        return Promise.resolve({
          data: {
            hosts: [
              {
                configKey: "hub",
                diagnostics: [],
                id: "hub",
                kind: "self",
                name: "hub",
                operationAvailability: {},
                platform: "darwin",
                preferredTransport: "local",
                reachable: true,
                tmuxSessions: [],
              },
              {
                configKey: "epyc",
                diagnostics: [],
                id: "epyc",
                kind: "remote",
                name: "epyc",
                operationAvailability: {},
                platform: "linux",
                preferredTransport: "http",
                reachable: true,
                tmuxSessions: [],
              },
            ],
            workspaces: [
              {
                ...workspaceFixture({
                  id: "remote-ws",
                  provider: "github",
                  platformHost: "github.com",
                  owner: "remote",
                  name: "service",
                  number: 12,
                  title: "Remote workspace",
                }),
                fleet_host_key: "epyc",
                fleet_host_name: "epyc",
              },
            ],
          },
        });
      }
      return Promise.resolve({ data: {} });
    });

    render(WorkspaceListSidebar, {
      props: { selectedId: "" },
    });

    expect(await screen.findByText("Remote workspace")).toBeTruthy();
    expect(mockGet).not.toHaveBeenCalledWith("/fleet/hosts/{host_key}/workspaces", expect.anything());
  });

  it.each([
    { type: "workspace_status", payload: {} },
    { type: "open" },
    { type: "reconnect.stale", payload: {} },
    { type: "workspace_pr_associated", payload: {} },
  ])("refreshes inline workspace summaries after $type", async (event) => {
    let snapshotLoads = 0;
    mockGet.mockImplementation((path: string) => {
      if (path === "/snapshot") {
        snapshotLoads += 1;
        return Promise.resolve({
          data: {
            hosts: [
              {
                configKey: "hub",
                diagnostics: [],
                id: "hub",
                kind: "self",
                name: "hub",
                operationAvailability: {},
                platform: "darwin",
                preferredTransport: "local",
                reachable: true,
                tmuxSessions: [],
              },
            ],
            workspaces: [
              workspaceFixture({
                id: "local-ws",
                provider: "github",
                platformHost: "github.com",
                owner: "local",
                name: "service",
                number: 1,
                title: snapshotLoads === 1 ? "Initial local workspace" : "Updated local workspace",
              }),
            ],
          },
        });
      }
      return Promise.resolve({ data: {} });
    });

    render(WorkspaceListSidebar, { props: { selectedId: "" } });
    expect(await screen.findByText("Initial local workspace")).toBeTruthy();
    await waitFor(() => expect(workspaceEventsSubscriber).toBeTypeOf("function"));

    workspaceEventsSubscriber?.(event);

    expect(await screen.findByText("Updated local workspace")).toBeTruthy();
    expect(snapshotLoads).toBe(2);
  });

  it("keeps the last projected rows after an invalid snapshot refresh", async () => {
    let snapshotLoads = 0;
    mockGet.mockImplementation((path: string) => {
      if (path === "/snapshot") {
        snapshotLoads += 1;
        return Promise.resolve({
          data: {
            hosts: [
              {
                configKey: "hub",
                diagnostics: [],
                id: "hub",
                kind: "self",
                name: "hub",
                operationAvailability: {},
                platform: "darwin",
                preferredTransport: "local",
                reachable: true,
                tmuxSessions: [],
              },
              {
                configKey: "member",
                diagnostics: [],
                id: "member",
                kind: "remote",
                name: "member",
                operationAvailability: {},
                platform: "linux",
                preferredTransport: "http",
                reachable: true,
                tmuxSessions: [],
              },
            ],
            workspaces:
              snapshotLoads === 1
                ? [
                    {
                      ...workspaceFixture({
                        id: "remote-ws",
                        provider: "github",
                        platformHost: "github.com",
                        owner: "remote",
                        name: "service",
                        number: 12,
                        title: "Last known remote workspace",
                      }),
                      fleet_host_key: "member",
                      fleet_host_name: "member",
                    },
                  ]
                : [{ id: "malformed" }],
          },
        });
      }
      return Promise.resolve({ data: {} });
    });

    render(WorkspaceListSidebar, { props: { selectedId: "" } });
    expect(await screen.findByText("Last known remote workspace")).toBeTruthy();
    await waitFor(() => expect(workspaceEventsSubscriber).toBeTypeOf("function"));

    emitWorkspaceStatus();

    await waitFor(() => expect(snapshotLoads).toBe(2));
    expect(screen.getByText("Last known remote workspace")).toBeTruthy();
    expect(isWorkspaceRepoCatalogReady()).toBe(false);
  });

  it("keeps member workspaces when a spoke loses its hub aggregate", async () => {
    let snapshotLoads = 0;
    mockGet.mockImplementation((path: string) => {
      if (path === "/snapshot") {
        snapshotLoads += 1;
        return Promise.resolve({
          data: {
            hosts: [
              {
                configKey: "spoke-a",
                diagnostics: [],
                id: "spoke-a",
                kind: "self",
                name: "spoke-a",
                operationAvailability: {},
                platform: "darwin",
                preferredTransport: "local",
                reachable: true,
                tmuxSessions: [],
              },
              {
                configKey: "hub",
                diagnostics: [],
                error: snapshotLoads === 1 ? undefined : "Hub aggregate unavailable",
                id: "hub",
                kind: "remote",
                name: "hub",
                operationAvailability: {},
                platform: "linux",
                preferredTransport: "http",
                reachable: snapshotLoads === 1,
                tmuxSessions: [],
              },
              ...(snapshotLoads === 1
                ? [
                    {
                      configKey: "member",
                      diagnostics: [],
                      id: "member",
                      kind: "remote",
                      name: "member",
                      operationAvailability: {},
                      platform: "linux",
                      preferredTransport: "http",
                      reachable: true,
                      tmuxSessions: [],
                    },
                  ]
                : []),
            ],
            aggregateIncomplete: snapshotLoads !== 1,
            workspaces:
              snapshotLoads === 1
                ? [
                    {
                      ...workspaceFixture({
                        id: "remote-ws",
                        provider: "github",
                        platformHost: "github.com",
                        owner: "remote",
                        name: "service",
                        number: 12,
                        title: "Degraded remote workspace",
                      }),
                      fleet_host_key: "member",
                      fleet_host_name: "member",
                    },
                  ]
                : [],
          },
        });
      }
      return Promise.resolve({ data: {} });
    });

    render(WorkspaceListSidebar, { props: { selectedId: "" } });
    expect(await screen.findByText("Degraded remote workspace")).toBeTruthy();
    expect(isWorkspaceRepoCatalogReady()).toBe(true);
    await waitFor(() => expect(workspaceEventsSubscriber).toBeTypeOf("function"));

    emitWorkspaceStatus();

    await waitFor(() => expect(snapshotLoads).toBe(2));
    expect(screen.getByText("Degraded remote workspace")).toBeTruthy();
    expect(screen.getByText(/Hub aggregate unavailable/)).toBeTruthy();
    expect(isWorkspaceRepoCatalogReady()).toBe(false);
  });

  it("removes a revoked member while an enrolled member is degraded", async () => {
    let snapshotLoads = 0;
    mockGet.mockImplementation((path: string) => {
      if (path !== "/snapshot") return Promise.resolve({ data: {} });
      snapshotLoads += 1;
      return Promise.resolve({
        data: {
          aggregateIncomplete: false,
          hosts: [
            {
              configKey: "hub",
              diagnostics: [],
              id: "hub",
              kind: "self",
              name: "hub",
              operationAvailability: {},
              platform: "linux",
              preferredTransport: "local",
              reachable: true,
              tmuxSessions: [],
            },
            ...(snapshotLoads === 1
              ? [
                  {
                    configKey: "revoked",
                    diagnostics: [],
                    id: "revoked",
                    kind: "remote",
                    name: "revoked",
                    operationAvailability: {},
                    platform: "linux",
                    preferredTransport: "http",
                    reachable: true,
                    tmuxSessions: [],
                  },
                ]
              : [
                  {
                    configKey: "offline",
                    diagnostics: [],
                    error: "timeout",
                    id: "offline",
                    kind: "remote",
                    name: "offline",
                    operationAvailability: {},
                    platform: "linux",
                    preferredTransport: "http",
                    reachable: false,
                    tmuxSessions: [],
                  },
                ]),
          ],
          workspaces:
            snapshotLoads === 1
              ? [
                  {
                    ...workspaceFixture({
                      id: "revoked-ws",
                      provider: "github",
                      platformHost: "github.com",
                      owner: "old",
                      name: "service",
                      number: 12,
                      title: "Revoked workspace",
                    }),
                    fleet_host_key: "revoked",
                    fleet_host_name: "revoked",
                  },
                ]
              : [],
        },
      });
    });

    render(WorkspaceListSidebar, { props: { selectedId: "" } });
    expect(await screen.findByText("Revoked workspace")).toBeTruthy();
    await waitFor(() => expect(workspaceEventsSubscriber).toBeTypeOf("function"));

    emitWorkspaceStatus();

    await waitFor(() => expect(snapshotLoads).toBe(2));
    expect(screen.queryByText("Revoked workspace")).toBeNull();
  });

  it("removes remote workspaces when the fleet snapshot becomes local-only", async () => {
    let snapshotCalls = 0;

    mockGet.mockImplementation((path: string) => {
      if (path === "/snapshot") {
        snapshotCalls += 1;
        return Promise.resolve({
          data: {
            hosts:
              snapshotCalls === 1
                ? [
                    {
                      configKey: "hub",
                      diagnostics: [],
                      id: "hub",
                      kind: "self",
                      name: "hub",
                      operationAvailability: {},
                      platform: "darwin",
                      preferredTransport: "local",
                      reachable: true,
                      tmuxSessions: [],
                    },
                    {
                      configKey: "epyc",
                      diagnostics: [],
                      id: "epyc",
                      kind: "remote",
                      name: "epyc",
                      operationAvailability: {},
                      platform: "linux",
                      preferredTransport: "http",
                      reachable: true,
                      tmuxSessions: [],
                    },
                  ]
                : [
                    {
                      configKey: "hub",
                      diagnostics: [],
                      id: "hub",
                      kind: "self",
                      name: "hub",
                      operationAvailability: {},
                      platform: "darwin",
                      preferredTransport: "local",
                      reachable: true,
                      tmuxSessions: [],
                    },
                  ],
            workspaces: [
              workspaceFixture({
                id: "local-ws",
                provider: "github",
                platformHost: "github.com",
                owner: "local",
                name: "service",
                number: 1,
                title: "Local workspace",
              }),
              ...(snapshotCalls === 1
                ? [
                    {
                      ...workspaceFixture({
                        id: "remote-ws",
                        provider: "github",
                        platformHost: "github.com",
                        owner: "remote",
                        name: "service",
                        number: 12,
                        title: "Remote workspace",
                      }),
                      fleet_host_key: "epyc",
                      fleet_host_name: "epyc",
                    },
                  ]
                : []),
            ],
          },
        });
      }
      return Promise.resolve({ data: {} });
    });

    render(WorkspaceListSidebar, {
      props: { selectedId: "" },
    });

    expect(await screen.findByText("Remote workspace")).toBeTruthy();
    await waitFor(() => expect(workspaceEventsSubscriber).toBeTypeOf("function"));

    emitWorkspaceStatus();

    await waitFor(() => expect(screen.queryByText("Remote workspace")).toBeNull());
    expect(screen.getByText("Local workspace")).toBeTruthy();
  });

  it("shows provider icons in repo groups when multiple providers are present", async () => {
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          workspaceFixture({
            id: "ws-github",
            provider: "github",
            platformHost: "github.com",
            owner: "acme",
            name: "widgets",
            number: 42,
          }),
          workspaceFixture({
            id: "ws-gitlab",
            provider: "gitlab",
            platformHost: "gitlab.com",
            owner: "platform",
            name: "api",
            number: 7,
          }),
        ],
      },
    });

    render(WorkspaceListSidebar, {
      props: { selectedId: "ws-github" },
    });

    await screen.findByText("acme/widgets");
    expect(screen.getByRole("img", { name: "GitHub" })).toBeTruthy();
    expect(screen.getByRole("img", { name: "GitLab" })).toBeTruthy();
  });

  it("shows a retrying state when the initial workspace list hangs", async () => {
    vi.useFakeTimers();
    let aborted = false;
    mockGet.mockImplementation(
      (_path: string, opts?: { signal?: AbortSignal }) =>
        new Promise((_resolve, reject) => {
          opts?.signal?.addEventListener("abort", () => {
            aborted = true;
            reject(new DOMException("Aborted", "AbortError"));
          });
        }),
    );

    render(WorkspaceListSidebar, {
      props: { selectedId: "" },
    });

    expect(screen.getByText("Loading workspaces...")).toBeTruthy();
    await vi.advanceTimersByTimeAsync(10_000);
    await tick();

    expect(aborted).toBe(true);
    expect(screen.getByText("Still loading workspaces. Retrying...")).toBeTruthy();
  });

  it("hides provider icons in repo groups when one provider is present", async () => {
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          workspaceFixture({
            id: "ws-github",
            provider: "github",
            platformHost: "github.com",
            owner: "acme",
            name: "widgets",
            number: 42,
          }),
          workspaceFixture({
            id: "ws-ghe",
            provider: "github",
            platformHost: "ghe.example.com",
            owner: "enterprise",
            name: "service",
            number: 9,
          }),
        ],
      },
    });

    render(WorkspaceListSidebar, {
      props: { selectedId: "ws-github" },
    });

    await screen.findByText("acme/widgets");
    expect(screen.queryByRole("img", { name: "GitHub" })).toBeNull();
  });

  it("keeps same-host repos from different providers in separate groups", async () => {
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          workspaceFixture({
            id: "ws-gitea",
            provider: "gitea",
            platformHost: "code.example.com",
            owner: "acme",
            name: "widgets",
            number: 1,
            title: "Gitea widgets",
          }),
          workspaceFixture({
            id: "ws-forgejo",
            provider: "forgejo",
            platformHost: "code.example.com",
            owner: "acme",
            name: "widgets",
            number: 2,
            title: "Forgejo widgets",
          }),
        ],
      },
    });

    const { container } = render(WorkspaceListSidebar, {
      props: { selectedId: "ws-gitea" },
    });
    await screen.findByText("Gitea widgets");

    // Identical host and repo path, different providers: the rows must
    // not collapse into a single group whose label and icon come from
    // only the first item. Each provider keeps its own group + icon.
    expect(container.querySelectorAll(".sidebar-group-header")).toHaveLength(2);
    expect(screen.getByRole("img", { name: "Gitea" })).toBeTruthy();
    expect(screen.getByRole("img", { name: "Forgejo" })).toBeTruthy();
  });

  it("filters workspaces by title, repo, and item number", async () => {
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          workspaceFixture({
            id: "ws-title",
            provider: "github",
            platformHost: "github.com",
            owner: "kenn-io",
            name: "taskboard",
            number: 9,
            title: "Migrate native HTTP surface to Huma v2",
            branch: "feat/huma-adoption",
          }),
          workspaceFixture({
            id: "ws-repo",
            provider: "github",
            platformHost: "github.com",
            owner: "kenn-io",
            name: "project-platform",
            number: 2,
            title: "Hosted code fetch and caching strategy",
          }),
          workspaceFixture({
            id: "ws-number",
            provider: "github",
            platformHost: "github.com",
            owner: "kenn-io",
            name: "kenn-forge",
            number: 224,
            title: "Add notification inbox triage",
            itemType: "issue",
          }),
        ],
      },
    });

    const { container } = render(WorkspaceListSidebar, {
      props: { selectedId: "ws-title" },
    });
    const filter = await screen.findByLabelText("Filter workspaces");
    await screen.findByText("Migrate native HTTP surface to Huma v2");

    await fireEvent.input(filter, {
      target: { value: "huma" },
    });
    expect(container.querySelectorAll(".ws-row")).toHaveLength(1);
    expect(screen.getByText("Migrate native HTTP surface to Huma v2")).toBeTruthy();

    await fireEvent.input(filter, {
      target: { value: "project-platform" },
    });
    expect(container.querySelectorAll(".ws-row")).toHaveLength(1);
    expect(screen.getByText("Hosted code fetch and caching strategy")).toBeTruthy();

    await fireEvent.input(filter, {
      target: { value: "#224" },
    });
    expect(container.querySelectorAll(".ws-row")).toHaveLength(1);
    expect(screen.getByText("Add notification inbox triage")).toBeTruthy();

    await fireEvent.input(filter, {
      target: { value: "kenn-io NOT huma !#224" },
    });
    expect(container.querySelectorAll(".ws-row")).toHaveLength(1);
    expect(screen.getByText("Hosted code fetch and caching strategy")).toBeTruthy();
  });

  it("shows matching workspaces in collapsed groups while filtering", async () => {
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          workspaceFixture({
            id: "ws-hidden",
            provider: "github",
            platformHost: "github.com",
            owner: "kenn-io",
            name: "kenn-forge",
            number: 224,
            title: "Add notification inbox triage",
            itemType: "issue",
          }),
        ],
      },
    });

    const { container } = render(WorkspaceListSidebar, {
      props: { selectedId: "ws-hidden" },
    });
    const groupHeader = await screen.findByRole("button", {
      name: /kenn-io\/kenn-forge/,
    });
    const filter = screen.getByLabelText("Filter workspaces");

    expect(container.querySelectorAll(".ws-row")).toHaveLength(1);
    await fireEvent.click(groupHeader);
    expect(container.querySelectorAll(".ws-row")).toHaveLength(0);

    await fireEvent.input(filter, {
      target: { value: "#224" },
    });
    expect(container.querySelectorAll(".ws-row")).toHaveLength(1);
    expect(screen.getByText("Add notification inbox triage")).toBeTruthy();

    await fireEvent.input(filter, {
      target: { value: "" },
    });
    expect(container.querySelectorAll(".ws-row")).toHaveLength(0);
  });

  it("opens the detail card beside the row on keyboard focus and closes it on a press", async () => {
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          workspaceFixture({
            id: "ws-popover",
            provider: "github",
            platformHost: "github.com",
            owner: "kenn-io",
            name: "kenn-forge",
            number: 41,
            title: "A workspace title too long for the sidebar rail",
            branch: "feature/full-sidebar-popover-details",
          }),
        ],
      },
    });

    const { container } = render(WorkspaceListSidebar, {
      props: { selectedId: "" },
    });
    await waitFor(() => expect(container.querySelectorAll(".ws-row")).toHaveLength(1));
    const row = container.querySelector<HTMLElement>(".ws-row")!;

    // jsdom reports zero layout widths, so the name is not truncated; the
    // card opens for its details alone.
    await keyboardFocus(row);
    const tooltip = screen.getByRole("tooltip");
    expect(Array.from(tooltip.children, (line) => line.textContent).slice(0, 3)).toEqual([
      "A workspace title too long for the sidebar rail",
      "kenn-io/kenn-forge",
      "feature/full-sidebar-popover-details",
    ]);
    expect(Array.from(tooltip.querySelectorAll("dt"), (term) => term.textContent)).toEqual(["Pull request", "Created"]);
    expect(tooltip.querySelector("dd")?.textContent?.trim()).toBe("#41 Open");
    expect(tooltip.dataset.side).toBe("right");
    expect(row.contains(tooltip)).toBe(false);

    await fireEvent.mouseDown(row);
    expect(screen.queryByRole("tooltip")).toBeNull();

    // Focus that follows a press is the click's own, so the card stays closed.
    row.blur();
    // jsdom 31 does not model input modality for :focus-visible. Supply the
    // browser's pointer-focus result while still exercising the focus handler.
    const matches = row.matches.bind(row);
    const pointerFocus = vi
      .spyOn(row, "matches")
      .mockImplementation((selector) => (selector === ":focus-visible" ? false : matches(selector)));
    row.focus();
    await tick();
    expect(screen.queryByRole("tooltip")).toBeNull();
    pointerFocus.mockRestore();

    row.blur();
    await keyboardFocus(row);
    expect(screen.getByRole("tooltip")).toBeTruthy();
    row.blur();
    await tick();
    expect(screen.queryByRole("tooltip")).toBeNull();
  });

  it("filters by item author alongside search and resets the filter", async () => {
    const base = workspaceFixture({
      id: "ws-alice",
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "widgets",
      number: 1,
      title: "First change",
    });
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          { ...base, item_author: "alice" },
          {
            ...base,
            id: "ws-alice-issue",
            item_number: 4,
            item_type: "issue",
            item_author: "ALICE",
            mr_title: "Follow up",
          },
          { ...base, id: "ws-bob", item_number: 2, item_author: "bob", mr_title: "Second change" },
          { ...base, id: "ws-unlinked", item_number: 0, item_type: "adhoc", mr_title: null },
        ],
      },
    });
    const { container, rerender } = render(WorkspaceListSidebar, { props: { selectedId: "ws-alice" } });
    await screen.findByText("First change");
    await fireEvent.click(screen.getByRole("button", { name: "Filter" }));
    await fireEvent.click(screen.getByRole("button", { name: /^Author/ }));
    await fireEvent.click(
      within(screen.getByRole("dialog", { name: "Author" })).getByRole("button", { name: "alice" }),
    );
    expect(rowTitles(container)).toEqual(["First change", "Follow up"]);
    expect(container.querySelector(".kit-filter-dropdown__badge")?.textContent).toBe("1");

    await rerender({ selectedRepos: "github|github.com/acme/other" });
    expect(screen.getByText("No workspaces match.")).toBeTruthy();
    // The chosen author stays listed while no workspace in the scope has it, so it can be cleared.
    const author = within(screen.getByRole("dialog", { name: "Author" }));
    expect(author.getByRole("button", { name: "alice" }).getAttribute("aria-pressed")).toBe("true");
    await rerender({ selectedRepos: undefined });

    await fireEvent.input(screen.getByRole("searchbox", { name: "Filter workspaces" }), {
      target: { value: "Second" },
    });
    expect(screen.getByText("No workspaces match.")).toBeTruthy();
    await fireEvent.click(within(screen.getByRole("dialog", { name: "Author" })).getByRole("button", { name: "bob" }));
    expect(rowTitles(container)).toEqual(["Second change"]);
    await fireEvent.click(screen.getByRole("button", { name: "Reset filters" }));
    expect(container.querySelectorAll(".ws-row")).toHaveLength(4);
    expect((screen.getByRole("searchbox", { name: "Filter workspaces" }) as HTMLInputElement).value).toBe("");
  });

  it("shows only workspaces whose pull request was merged or closed", async () => {
    const base = workspaceFixture({
      id: "ws-open",
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "widgets",
      number: 1,
      title: "Open change",
    });
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          base,
          { ...base, id: "ws-merged", item_number: 2, mr_title: "Merged change", mr_state: "merged" },
          { ...base, id: "ws-closed", item_number: 3, mr_title: "Closed change", mr_state: "closed" },
          {
            ...base,
            id: "ws-closed-issue",
            item_number: 4,
            item_type: "issue",
            mr_title: "Closed issue",
            mr_state: "closed",
          },
          {
            ...base,
            id: "ws-adhoc-merged",
            item_number: 0,
            item_type: "adhoc",
            associated_pr_number: 5,
            mr_title: "Ad hoc merged change",
            mr_state: "merged",
          },
          { ...base, id: "ws-unlinked", item_number: 0, item_type: "adhoc", mr_title: null, mr_state: null },
        ],
      },
    });
    const { container } = render(WorkspaceListSidebar, { props: { selectedId: "ws-open" } });
    await screen.findByText("Open change");

    await fireEvent.click(screen.getByRole("button", { name: "Filter" }));
    await fireEvent.click(screen.getByRole("button", { name: "Merged or closed PRs" }));
    expect(rowTitles(container)).toEqual(["Merged change", "Closed change", "Ad hoc merged change"]);
    expect(container.querySelector(".sidebar-header-count")?.textContent).toBe("3/6");
    expect(container.querySelector(".kit-filter-dropdown__badge")?.textContent).toBe("1");

    await fireEvent.click(screen.getByRole("button", { name: "Reset filters" }));
    expect(container.querySelectorAll(".ws-row")).toHaveLength(6);
  });

  it("filters workspaces by whether an issue or a pull request started them", async () => {
    const base = workspaceFixture({
      id: "ws-pr",
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "widgets",
      number: 1,
      title: "From pull request",
    });
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          base,
          { ...base, id: "ws-issue", item_number: 2, item_type: "issue", mr_title: "From issue" },
          {
            ...base,
            id: "ws-kata",
            item_number: 0,
            item_type: "kata_task",
            mr_title: null,
            item_key: "kata:ZGVza3RvcA:cHJvamVjdC1rYXRh:aXNzdWUta2F0YS0x",
            kata: {
              daemon_id: "desktop",
              project_uid: "project-kata",
              issue_uid: "issue-kata-1",
              short_id: "task-1",
              title: "From Kata task",
            },
          },
          {
            ...base,
            id: "ws-adhoc",
            item_number: 0,
            item_type: "adhoc",
            associated_pr_number: 5,
            mr_title: "Ad hoc change",
          },
        ],
      },
    });
    const { container } = render(WorkspaceListSidebar, { props: { selectedId: "ws-pr" } });
    await screen.findByText("From pull request");

    await fireEvent.click(screen.getByRole("button", { name: "Filter" }));
    const originRow = () => screen.getByRole("button", { name: /^Created from issue/ });
    await fireEvent.click(originRow());
    expect(rowTitles(container)).toEqual(["From issue", "From Kata task"]);
    expect(container.querySelector(".sidebar-header-count")?.textContent).toBe("2/4");
    expect(container.querySelector(".kit-filter-dropdown__badge")?.textContent).toBe("1");

    await fireEvent.click(originRow());
    expect(rowTitles(container)).toEqual(["From pull request"]);

    await fireEvent.click(originRow());
    expect(container.querySelectorAll(".ws-row")).toHaveLength(4);

    await fireEvent.click(originRow());
    await fireEvent.click(screen.getByRole("button", { name: "Reset filters" }));
    expect(container.querySelectorAll(".ws-row")).toHaveLength(4);
  });

  it("sorts flat by creation time and drops group headers", async () => {
    mockGet.mockResolvedValue({
      data: { workspaces: sortFixtures() },
    });

    const { container } = render(WorkspaceListSidebar, {
      props: { selectedId: "ws-new" },
    });
    await screen.findByText("Newest created");

    // Default org/repo mode groups rows under repo headers.
    expect(screen.getByText("kenn-io/kenn-forge")).toBeTruthy();
    expect(container.querySelectorAll(".repo-context")).toHaveLength(0);

    await fireEvent.click(screen.getByTitle("Filter workspaces"));
    await fireEvent.click(screen.getByRole("button", { name: "Created" }));

    expect(rowTitles(container)).toEqual(["Newest created", "Most recently active", "Oldest without activity"]);
    expect(container.querySelectorAll(".sidebar-group-header")).toHaveLength(0);
    // Flat rows carry their own repo context instead of a header.
    expect(container.querySelectorAll(".repo-context")).toHaveLength(3);
  });

  it.each(["repo", "created", "activity", "item-activity", "agent-status"])(
    "pins workspaces across projects above the %s list and restores them on remount",
    async (sort) => {
      localStorage.setItem("kenn-forge:workspaceListSort", sort);
      const workspaces = [
        workspaceFixture({
          id: "api-new",
          provider: "github",
          platformHost: "github.com",
          owner: "acme",
          name: "api",
          number: 1,
          title: "API cleanup",
          createdAt: "2026-05-14T12:00:00Z",
        }),
        workspaceFixture({
          id: "api-old",
          provider: "github",
          platformHost: "github.com",
          owner: "acme",
          name: "api",
          number: 2,
          title: "API feature",
        }),
        workspaceFixture({
          id: "web-old",
          provider: "gitlab",
          platformHost: "gitlab.example.com",
          owner: "acme",
          name: "web",
          number: 3,
          title: "Web feature",
        }),
      ];
      mockGet.mockResolvedValue({ data: { workspaces } });
      const view = render(WorkspaceListSidebar, { props: { selectedId: "api-new" } });
      await screen.findByText("Web feature");

      await fireEvent.contextMenu(screen.getByText("Web feature").closest(".ws-row")!);
      await fireEvent.click(screen.getByRole("menuitem", { name: "Pin workspace" }));
      await fireEvent.contextMenu(screen.getByText("API feature").closest(".ws-row")!);
      await fireEvent.click(screen.getByRole("menuitem", { name: "Pin workspace" }));

      expect(rowTitles(view.container)).toEqual(["Web feature", "API feature", "API cleanup"]);
      const pinned = screen.getByRole("button", { name: "Pinned 2" }).closest("section")!;
      expect(rowTitles(pinned)).toEqual(["Web feature", "API feature"]);
      expect(within(pinned).getByText("acme/web")).toBeTruthy();
      expect(within(pinned).getByText("acme/api")).toBeTruthy();
      expect(mockNavigate).not.toHaveBeenCalled();

      await view.rerender({ showSidebar: false });
      await view.rerender({ showSidebar: true, selectedRepos: "github|github.com/acme/api" });
      await waitFor(() => expect(rowTitles(view.container)).toEqual(["API feature", "API cleanup"]));

      await fireEvent.input(screen.getByRole("searchbox", { name: "Filter workspaces" }), {
        target: { value: "Web feature" },
      });
      expect(rowTitles(view.container)).toEqual([]);
      await fireEvent.input(screen.getByRole("searchbox", { name: "Filter workspaces" }), { target: { value: "" } });
      await view.rerender({ selectedRepos: undefined });
      expect(rowTitles(view.container)).toEqual(["Web feature", "API feature", "API cleanup"]);

      await fireEvent.contextMenu(screen.getByText("Web feature").closest(".ws-row")!);
      await fireEvent.click(screen.getByRole("menuitem", { name: "Unpin workspace" }));
      await view.rerender({ selectedRepos: "github|github.com/acme/api" });
      expect(rowTitles(view.container)).toEqual(["API feature", "API cleanup"]);
      await fireEvent.contextMenu(screen.getByText("API feature").closest(".ws-row")!);
      await fireEvent.click(screen.getByRole("menuitem", { name: "Unpin workspace" }));
      expect(screen.queryByRole("button", { name: /^Pinned/ })).toBeNull();
      expect(rowTitles(view.container)).toEqual(["API cleanup", "API feature"]);
      await view.rerender({ showSidebar: false });
      await view.rerender({ showSidebar: true });
      await waitFor(() => expect(rowTitles(view.container)).toEqual(["API cleanup", "API feature"]));
    },
  );

  it("keeps focus on the workspace row after pinning and unpinning it", async () => {
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          workspaceFixture({
            id: "ws-focus",
            provider: "github",
            platformHost: "github.com",
            owner: "acme",
            name: "api",
            number: 1,
            title: "Focus workspace",
          }),
        ],
      },
    });
    render(WorkspaceListSidebar, { props: { selectedId: "" } });
    await screen.findByText("Focus workspace", { selector: ".ws-name" });
    const focusRow = () =>
      screen.getByText("Focus workspace", { selector: ".ws-name" }).closest(".ws-row") as HTMLElement;

    const unpinnedRow = focusRow();
    unpinnedRow.focus();
    await fireEvent.contextMenu(unpinnedRow);
    await fireEvent.click(screen.getByRole("menuitem", { name: "Pin workspace" }));
    await waitFor(() => expect(document.activeElement).toBe(focusRow()));
    expect(focusRow()).not.toBe(unpinnedRow);

    const pinnedRow = focusRow();
    await fireEvent.contextMenu(pinnedRow);
    await fireEvent.click(screen.getByRole("menuitem", { name: "Unpin workspace" }));
    await waitFor(() => expect(document.activeElement).toBe(focusRow()));
    expect(focusRow()).not.toBe(pinnedRow);
  });

  it("marks a private repository's group and rows, and nothing for other repositories", async () => {
    const workspace = (name: string, number: number, reported: boolean | undefined) => {
      const fixture = workspaceFixture({
        id: `ws-${name}`,
        provider: "github",
        platformHost: "github.com",
        owner: "acme",
        name,
        number,
        title: `Work in ${name}`,
      });
      return { ...fixture, repo: { ...fixture.repo, ...(reported === undefined ? {} : { private: reported }) } };
    };
    mockGet.mockResolvedValue({
      data: {
        workspaces: [workspace("secret", 1, true), workspace("open", 2, false), workspace("unknown", 3, undefined)],
      },
    });
    render(WorkspaceListSidebar, { props: { selectedId: "" } });
    await screen.findByText("Work in secret");

    const lock = { name: "Private repository" };
    const header = (name: RegExp) => screen.getByRole("button", { name, expanded: true });
    expect(within(header(/acme\/secret/)).getByRole("img", lock)).toBeTruthy();
    expect(within(header(/acme\/open/)).queryByRole("img", lock)).toBeNull();
    expect(within(header(/acme\/unknown/)).queryByRole("img", lock)).toBeNull();
  });

  it("opens a collapsed repo group to keep focus on an unpinned workspace", async () => {
    const repoWorkspace = (id: string, number: number, title: string) =>
      workspaceFixture({
        id,
        provider: "github",
        platformHost: "github.com",
        owner: "acme",
        name: "api",
        number,
        title,
      });
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          repoWorkspace("ws-moving", 1, "Moving workspace"),
          repoWorkspace("ws-staying", 2, "Staying workspace"),
        ],
      },
    });
    render(WorkspaceListSidebar, { props: { selectedId: "" } });
    await screen.findByText("Moving workspace", { selector: ".ws-name" });
    const movingRow = () =>
      screen.queryByText("Moving workspace", { selector: ".ws-name" })?.closest(".ws-row") as HTMLElement | null;

    await fireEvent.contextMenu(movingRow()!);
    await fireEvent.click(screen.getByRole("menuitem", { name: "Pin workspace" }));
    const groupHeader = screen.getByRole("button", { name: /api/, expanded: true });
    await fireEvent.click(groupHeader);
    expect(groupHeader.getAttribute("aria-expanded")).toBe("false");
    expect(screen.queryByText("Staying workspace")).toBeNull();

    await fireEvent.contextMenu(movingRow()!);
    await fireEvent.click(screen.getByRole("menuitem", { name: "Unpin workspace" }));
    await waitFor(() => expect(document.activeElement).toBe(movingRow()));
    expect(groupHeader.getAttribute("aria-expanded")).toBe("true");
  });

  it("pins only the chosen host when workspace IDs match", async () => {
    const local = workspaceFixture({
      id: "shared-id",
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "api",
      number: 1,
      title: "Local workspace",
    });
    const remote = { ...local, mr_title: "Remote workspace", fleet_host_key: "peer-a" };
    mockGet.mockResolvedValue({ data: { workspaces: [local, remote] } });
    const view = render(WorkspaceListSidebar, { props: { selectedId: "" } });
    await screen.findByText("Remote workspace");
    await fireEvent.contextMenu(screen.getByText("Remote workspace").closest(".ws-row")!);
    await fireEvent.click(screen.getByRole("menuitem", { name: "Pin workspace" }));
    expect(rowTitles(view.container)).toEqual(["Remote workspace", "Local workspace"]);
    expect(rowTitles(screen.getByRole("button", { name: "Pinned 1" }).closest("section")!)).toEqual([
      "Remote workspace",
    ]);

    await fireEvent.contextMenu(screen.getByText("Local workspace").closest(".ws-row")!);
    expect(screen.getByRole("menuitem", { name: "Pin workspace" })).toBeTruthy();
    await fireEvent.keyDown(document, { key: "Escape" });
    await view.rerender({ showSidebar: false });
    await view.rerender({ showSidebar: true });
    await waitFor(() => expect(rowTitles(view.container)).toEqual(["Remote workspace", "Local workspace"]));
  });

  it("keeps provider and host identity visible in flat rows", async () => {
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          workspaceFixture({
            id: "ws-github",
            provider: "github",
            platformHost: "github.com",
            owner: "acme",
            name: "widgets",
            number: 1,
            title: "GitHub workspace",
            createdAt: "2026-05-12T12:00:00Z",
          }),
          workspaceFixture({
            id: "ws-gitlab",
            provider: "gitlab",
            platformHost: "gitlab.example.com",
            owner: "acme",
            name: "widgets",
            number: 2,
            title: "GitLab workspace",
            createdAt: "2026-05-11T12:00:00Z",
          }),
          workspaceFixture({
            id: "ws-other",
            provider: "gitlab",
            platformHost: "gitlab.example.com",
            owner: "platform",
            name: "api",
            number: 3,
            title: "Unambiguous workspace",
            createdAt: "2026-05-10T12:00:00Z",
          }),
        ],
      },
    });

    const { container } = render(WorkspaceListSidebar, {
      props: { selectedId: "ws-github" },
    });
    await screen.findByText("GitHub workspace");

    await fireEvent.click(screen.getByTitle("Filter workspaces"));
    await fireEvent.click(screen.getByRole("button", { name: "Created" }));

    // Provider icons survive the loss of group headers.
    expect(container.querySelectorAll(".repo-context")).toHaveLength(3);
    expect(screen.getByRole("img", { name: "GitHub" })).toBeTruthy();
    expect(screen.getAllByRole("img", { name: "GitLab" })).toHaveLength(2);

    // acme/widgets exists on two hosts, so its rows carry the host;
    // platform/api is unique and stays short.
    const contextNames = container.querySelectorAll(".repo-context-name");
    expect(contextNames[0]?.textContent?.trim()).toBe("github.com/acme/widgets");
    expect(contextNames[1]?.textContent?.trim()).toBe("gitlab.example.com/acme/widgets");
    expect(contextNames[2]?.textContent?.trim()).toBe("platform/api");
  });

  it("sorts flat by last activity with creation time as fallback", async () => {
    mockGet.mockResolvedValue({
      data: { workspaces: sortFixtures() },
    });

    const { container } = render(WorkspaceListSidebar, {
      props: { selectedId: "ws-new" },
    });
    await screen.findByText("Newest created");

    await fireEvent.click(screen.getByTitle("Filter workspaces"));
    await fireEvent.click(screen.getByRole("button", { name: "Activity" }));

    // ws-old has no tmux output, so it sorts by its creation time.
    expect(rowTitles(container)).toEqual(["Most recently active", "Newest created", "Oldest without activity"]);
  });

  it("sorts flat by item activity with creation time as fallback", async () => {
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          workspaceFixture({
            id: "ws-created-newest",
            provider: "github",
            platformHost: "github.com",
            owner: "kenn-io",
            name: "kenn-forge",
            number: 1,
            title: "Newest created fallback",
            createdAt: "2026-05-15T12:00:00Z",
          }),
          workspaceFixture({
            id: "ws-pr-active",
            provider: "github",
            platformHost: "github.com",
            owner: "kenn-io",
            name: "kenn-forge",
            number: 2,
            title: "PR recently changed",
            createdAt: "2026-05-10T12:00:00Z",
            itemLastActivityAt: "2026-05-16T12:00:00Z",
          }),
          workspaceFixture({
            id: "ws-issue-active",
            provider: "github",
            platformHost: "github.com",
            owner: "kenn-io",
            name: "agentsview",
            number: 3,
            title: "Issue recently changed",
            itemType: "issue",
            createdAt: "2026-05-09T12:00:00Z",
            itemLastActivityAt: "2026-05-17T12:00:00Z",
          }),
        ],
      },
    });

    const { container } = render(WorkspaceListSidebar, {
      props: { selectedId: "ws-created-newest" },
    });
    await screen.findByText("Newest created fallback");

    await fireEvent.click(screen.getByTitle("Filter workspaces"));
    const itemActivitySort = screen.getByRole("button", { name: "Item activity" });
    expect(itemActivitySort.getAttribute("title")).toBe(
      "Sort by latest linked PR or issue activity, falling back to workspace creation.",
    );
    await fireEvent.click(itemActivitySort);

    expect(rowTitles(container)).toEqual(["Issue recently changed", "PR recently changed", "Newest created fallback"]);
    expect(container.querySelectorAll(".sidebar-group-header")).toHaveLength(0);
  });

  it("sorts flat by hook-reported agent status", async () => {
    const states: Exclude<WorkspaceFixtureOptions["agentState"], undefined>[] = [
      "idle",
      "done",
      "waiting",
      "working",
      "input",
      "approval",
      null,
    ];
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          ...states.map((agentState, index) =>
            workspaceFixture({
              id: agentState ?? "unreported",
              provider: "github",
              platformHost: "github.com",
              owner: "kenn-io",
              name: "kenn-forge",
              number: index + 1,
              title: agentState ?? "unreported",
              agentState,
              agentStateUpdatedAt: agentState === "done" ? "2026-05-12T12:00:00Z" : null,
            }),
          ),
          workspaceFixture({
            id: "done-newer-hook",
            provider: "github",
            platformHost: "github.com",
            owner: "kenn-io",
            name: "kenn-forge",
            number: 99,
            title: "done-newer-hook",
            agentState: "done",
            createdAt: "2026-05-01T12:00:00Z",
            agentStateUpdatedAt: "2026-05-13T12:00:00Z",
          }),
        ],
      },
    });

    const { container } = render(WorkspaceListSidebar, {
      props: { selectedId: "approval" },
    });
    await screen.findByText("approval");

    await fireEvent.click(screen.getByTitle("Filter workspaces"));
    const agentStatusSort = screen.getByRole("button", { name: "Agent status" });
    expect(agentStatusSort.getAttribute("title")).toBe(
      "Group by agent status, with workspaces needing attention first.",
    );
    await fireEvent.click(agentStatusSort);

    expect(rowTitles(container)).toEqual([
      "approval",
      "input",
      "done-newer-hook",
      "done",
      "working",
      "waiting",
      "idle",
      "unreported",
    ]);
    expect(container.querySelectorAll(".sidebar-group-header")).toHaveLength(0);
    expect(container.textContent).toContain("Idle");
    expect(Array.from(container.querySelectorAll(".agent-state"), (state) => state.textContent)).not.toContain(
      "Unreported",
    );
    const unreportedRow = screen.getByText("unreported").closest<HTMLElement>(".ws-row");
    expect(unreportedRow?.querySelector(".workspace-sort-time")?.getAttribute("datetime")).toBe("2026-05-12T12:00:00Z");

    const doneRow = screen.getByText("done-newer-hook").closest<HTMLElement>(".ws-row");
    expect(doneRow).toBeTruthy();
    expect(doneRow?.querySelector(".workspace-sort-time")?.getAttribute("datetime")).toBe("2026-05-13T12:00:00Z");
    await fireEvent.click(doneRow!);

    expect(mockNavigate).toHaveBeenCalledWith("/terminal/done-newer-hook");
    expect(doneRow?.querySelector(".agent-state")).toBeNull();
    expect(doneRow?.querySelector(".workspace-sort-time")?.getAttribute("datetime")).toBe("2026-05-13T12:00:00Z");
    expect(rowTitles(container)).toEqual([
      "approval",
      "input",
      "done-newer-hook",
      "done",
      "working",
      "waiting",
      "idle",
      "unreported",
    ]);

    await fireEvent.click(screen.getByTitle("Filter workspaces"));
    await fireEvent.click(screen.getByRole("button", { name: "Created" }));
    expect(doneRow?.querySelector(".agent-state")).toBeNull();
  });

  it("uses item activity as the agent-status fallback timestamp", async () => {
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          workspaceFixture({
            id: "newer-created",
            provider: "github",
            platformHost: "github.com",
            owner: "kenn-io",
            name: "kenn-forge",
            number: 1,
            title: "Newer creation",
            createdAt: "2026-05-12T12:00:00Z",
            itemLastActivityAt: "2026-05-13T12:00:00Z",
          }),
          workspaceFixture({
            id: "newer-item-activity",
            provider: "github",
            platformHost: "github.com",
            owner: "kenn-io",
            name: "kenn-forge",
            number: 2,
            title: "Newer item activity",
            createdAt: "2026-05-11T12:00:00Z",
            itemLastActivityAt: "2026-05-14T12:00:00Z",
          }),
        ],
      },
    });

    const { container } = render(WorkspaceListSidebar, {
      props: { selectedId: "newer-created" },
    });
    await screen.findByText("Newer creation");

    await fireEvent.click(screen.getByTitle("Filter workspaces"));
    await fireEvent.click(screen.getByRole("button", { name: "Agent status" }));

    expect(rowTitles(container)).toEqual(["Newer item activity", "Newer creation"]);
    expect(
      screen
        .getByText("Newer item activity")
        .closest<HTMLElement>(".ws-row")
        ?.querySelector(".workspace-sort-time")
        ?.getAttribute("datetime"),
    ).toBe("2026-05-14T12:00:00Z");
  });

  it("shows the timestamp used by each flat sort below the linked item", async () => {
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          workspaceFixture({
            id: "ws-times",
            provider: "github",
            platformHost: "github.com",
            owner: "kenn-io",
            name: "kenn-forge",
            number: 7,
            title: "Timestamped workspace",
            createdAt: "2026-05-10T12:00:00Z",
            tmuxLastOutputAt: "2026-05-11T12:00:00Z",
            itemLastActivityAt: "2026-05-12T12:00:00Z",
            agentState: "working",
            agentStateUpdatedAt: "2026-05-13T12:00:00Z",
          }),
        ],
      },
    });

    const { container } = render(WorkspaceListSidebar, {
      props: { selectedId: "ws-times" },
    });
    await screen.findByText("Timestamped workspace");
    expect(container.querySelector(".workspace-sort-time")).toBeNull();

    for (const [sort, timestamp] of [
      ["Created", "2026-05-10T12:00:00Z"],
      ["Activity", "2026-05-11T12:00:00Z"],
      ["Item activity", "2026-05-12T12:00:00Z"],
      ["Agent status", "2026-05-13T12:00:00Z"],
    ] as const) {
      await fireEvent.click(screen.getByTitle("Filter workspaces"));
      await fireEvent.click(screen.getByRole("button", { name: sort }));
      expect(
        container.querySelector(".ws-row-aside > .item-bubble + .workspace-sort-time")?.getAttribute("datetime"),
      ).toBe(timestamp);
    }
  });

  it("persists the selected sort across mounts", async () => {
    mockGet.mockResolvedValue({
      data: { workspaces: sortFixtures() },
    });

    const first = render(WorkspaceListSidebar, {
      props: { selectedId: "ws-new" },
    });
    await screen.findByText("Newest created");

    await fireEvent.click(screen.getByTitle("Filter workspaces"));
    await fireEvent.click(screen.getByRole("button", { name: "Activity" }));
    first.unmount();

    const { container } = render(WorkspaceListSidebar, {
      props: { selectedId: "ws-new" },
    });
    await screen.findByText("Newest created");

    expect(rowTitles(container)).toEqual(["Most recently active", "Newest created", "Oldest without activity"]);
    expect(container.querySelectorAll(".sidebar-group-header")).toHaveLength(0);
  });

  it("shares author, sort, and display choices in the workspace filters", async () => {
    mockGet.mockResolvedValue({
      data: { workspaces: sortFixtures() },
    });

    render(WorkspaceListSidebar, {
      props: { selectedId: "ws-new" },
    });
    await screen.findByText("Newest created");

    await fireEvent.click(screen.getByRole("button", { name: "Filter" }));

    expect(screen.getByText("Sorting")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Org / repo" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Created" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Activity" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Agent status" })).toBeTruthy();
    expect(screen.getByText("Visibility")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Hide org name" }).classList.contains("active")).toBe(false);
    expect(screen.getByRole("button", { name: "Show PR diff stats" })).toBeTruthy();
  });

  it("can hide org names in grouped and flat workspace labels", async () => {
    mockGet.mockResolvedValue({
      data: { workspaces: sortFixtures() },
    });

    const { container } = render(WorkspaceListSidebar, {
      props: { selectedId: "ws-new" },
    });
    await screen.findByText("kenn-io/kenn-forge");

    await fireEvent.click(screen.getByRole("button", { name: "Filter" }));
    const hideOrgName = screen.getByRole("button", { name: "Hide org name" });
    await fireEvent.click(hideOrgName);
    expect(hideOrgName.classList.contains("active")).toBe(true);

    expect(screen.queryByText("kenn-io/kenn-forge")).toBeNull();
    expect(screen.getByText("kenn-forge")).toBeTruthy();

    await fireEvent.click(screen.getByRole("button", { name: "Created" }));

    expect(container.querySelectorAll(".repo-context-name")[0]?.textContent?.trim()).toBe("kenn-forge");
    expect(container.querySelectorAll(".repo-context-name")[1]?.textContent?.trim()).toBe("agentsview");
  });

  it("keeps hidden-org workspace repo labels distinguishable", async () => {
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          workspaceFixture({
            id: "ws-github-acme",
            provider: "github",
            platformHost: "github.com",
            owner: "acme",
            name: "widgets",
            number: 1,
            title: "GitHub acme widgets",
            createdAt: "2026-05-12T12:00:00Z",
          }),
          workspaceFixture({
            id: "ws-ghe-acme",
            provider: "github",
            platformHost: "ghe.example.com",
            owner: "acme",
            name: "widgets",
            number: 2,
            title: "GHE acme widgets",
            createdAt: "2026-05-11T12:00:00Z",
          }),
          workspaceFixture({
            id: "ws-platform",
            provider: "gitlab",
            platformHost: "gitlab.example.com",
            owner: "platform",
            name: "widgets",
            number: 3,
            title: "Platform widgets",
            createdAt: "2026-05-10T12:00:00Z",
          }),
        ],
      },
    });

    const { container } = render(WorkspaceListSidebar, {
      props: { selectedId: "ws-github-acme" },
    });
    await screen.findByText("GitHub acme widgets");

    await fireEvent.click(screen.getByRole("button", { name: "Filter" }));
    await fireEvent.click(screen.getByRole("button", { name: "Hide org name" }));

    expect(
      Array.from(container.querySelectorAll(".sidebar-group-header__name")).map((el) => el.textContent?.trim()),
    ).toEqual(["github.com/acme/widgets", "ghe.example.com/acme/widgets", "platform/widgets"]);

    await fireEvent.click(screen.getByRole("button", { name: "Created" }));

    expect(Array.from(container.querySelectorAll(".repo-context-name")).map((el) => el.textContent?.trim())).toEqual([
      "github.com/acme/widgets",
      "ghe.example.com/acme/widgets",
      "platform/widgets",
    ]);
  });

  it("keeps same-host different-provider repo groups separate", async () => {
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          workspaceFixture({
            id: "ws-github-acme",
            provider: "github",
            platformHost: "github.com",
            owner: "acme",
            name: "widgets",
            number: 1,
            title: "GitHub acme widgets",
          }),
          workspaceFixture({
            id: "ws-gitea-acme",
            provider: "gitea",
            platformHost: "github.com",
            owner: "acme",
            name: "widgets",
            number: 2,
            title: "Gitea acme widgets",
          }),
        ],
      },
    });

    const { container } = render(WorkspaceListSidebar, {
      props: { selectedId: "ws-github-acme" },
    });
    await screen.findByText("GitHub acme widgets");

    expect(
      Array.from(container.querySelectorAll(".sidebar-group-header__name")).map((el) => el.textContent?.trim()),
    ).toEqual(["github/github.com/acme/widgets", "gitea/github.com/acme/widgets"]);
    expect(
      Array.from(container.querySelectorAll(".sidebar-group-header__count")).map((el) => el.textContent?.trim()),
    ).toEqual(["1", "1"]);
  });

  it("shows the linked pull request's status on the row and names it on hover", async () => {
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          {
            ...workspaceFixture({
              id: "ws-status",
              provider: "github",
              platformHost: "github.com",
              owner: "kenn-io",
              name: "kenn-forge",
              number: 61,
              title: "Waiting on CI",
              additions: 42,
              deletions: 7,
              commitsAhead: 2,
            }),
            mr_review_decision: "approved",
            mr_deferred_merge_pending: true,
            mr_merge_queued: true,
            mr_mergeable_state: "dirty",
            mr_comment_count: 3,
            mr_checks: [
              { name: "lint", status: "completed", conclusion: "failure" },
              { name: "build", status: "in_progress" },
              { name: "unit", status: "completed", conclusion: "success" },
            ],
          },
          workspaceFixture({
            id: "ws-plain",
            provider: "github",
            platformHost: "github.com",
            owner: "kenn-io",
            name: "kenn-forge",
            number: 62,
            title: "Nothing to report",
          }),
        ],
      },
    });

    const { container } = render(WorkspaceListSidebar, { props: { selectedId: "" } });
    await waitFor(() => expect(container.querySelectorAll(".ws-row")).toHaveLength(2));
    const [row, plain] = Array.from(container.querySelectorAll<HTMLElement>(".ws-row"));
    const meta = within(row!.querySelector<HTMLElement>(".ws-row-meta")!);

    expect(meta.getByLabelText("PR approved")).toBeTruthy();
    expect(meta.getByLabelText("Merges after CI")).toBeTruthy();
    expect(meta.getByLabelText("In merge queue")).toBeTruthy();
    expect(meta.getByTitle("Has merge conflicts")).toBeTruthy();
    expect(meta.getByLabelText("3 comments")).toBeTruthy();
    expect(meta.getByText("CI: 1 failed check, 1 pending check, 1 passed check")).toBeTruthy();
    expect(plain!.querySelector(".ws-row-meta [aria-label], .ws-row-meta .ci")).toBeNull();

    await keyboardFocus(row!);
    const tooltip = screen.getByRole("tooltip");
    const terms = Array.from(tooltip.querySelectorAll("dt"), (term) => term.textContent);
    const values = Array.from(tooltip.querySelectorAll("dd"), (value) =>
      Array.from(value.children, (part) => part.textContent?.replace(/\s+/g, " ").trim()).join(" | "),
    );
    expect(terms).toEqual(["Pull request", "Review", "CI", "Merge", "Changes", "Comments", "Worktree", "Created"]);
    expect(values.slice(0, 7)).toEqual([
      "#61 Open",
      "Approved",
      "1 failed, 1 running, 1 passed | lint",
      "Conflicts, In merge queue, After CI",
      "+42 −7",
      "3",
      "2 ahead, 0 behind upstream",
    ]);
  });

  it("can hide PR diff stats while keeping branch metadata visible", async () => {
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          workspaceFixture({
            id: "ws-diff",
            provider: "github",
            platformHost: "github.com",
            owner: "kenn-io",
            name: "kenn-forge",
            number: 9,
            title: "Diff-heavy workspace",
            additions: 42,
            deletions: 7,
          }),
        ],
      },
    });

    const { container } = render(WorkspaceListSidebar, {
      props: { selectedId: "ws-diff" },
    });
    await screen.findByText("Diff-heavy workspace");

    expect(container.querySelector(".workspace-diff-stats")).toBeTruthy();

    await fireEvent.click(screen.getByRole("button", { name: "Filter" }));
    await fireEvent.click(screen.getByRole("button", { name: "Show PR diff stats" }));

    expect(container.querySelector(".workspace-diff-stats")).toBeNull();
    expect(container.querySelector(".branch-chip")).toBeTruthy();
  });

  it("marks dirty worktrees without marking clean rows", async () => {
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          workspaceFixture({
            id: "ws-dirty",
            provider: "github",
            platformHost: "github.com",
            owner: "kenn-io",
            name: "kenn-forge",
            number: 9,
            title: "Dirty workspace",
            worktreeDirty: true,
          }),
          workspaceFixture({
            id: "ws-clean",
            provider: "github",
            platformHost: "github.com",
            owner: "kenn-io",
            name: "kenn-forge",
            number: 10,
            title: "Clean workspace",
            worktreeDirty: false,
          }),
        ],
      },
    });

    const { container } = render(WorkspaceListSidebar, {
      props: { selectedId: "ws-dirty" },
    });
    await screen.findByText("Dirty workspace");

    expect(screen.queryByText("Dirty")).toBeNull();
    expect(screen.getByLabelText("Dirty worktree")).toBeTruthy();
    expect(container.querySelector('[title="Dirty worktree"]')).toBeTruthy();
    expect(container.querySelectorAll(".worktree-dirty")).toHaveLength(1);
    expect(container.querySelector(".worktree-dirty svg.lucide-pencil")).toBeTruthy();
    expect(container.querySelector(".ws-row-meta > .branch-chip + .worktree-dirty")).toBeTruthy();
    expect(container.querySelectorAll(".worktree-dirty-slot")).toHaveLength(0);

    // With a sort timestamp visible the pencil stays on the meta line. In
    // the aside column it would stack as a third line under the bubble and
    // time and make the dirty row taller than its clean neighbours.
    await fireEvent.click(screen.getByTitle("Filter workspaces"));
    await fireEvent.click(screen.getByRole("button", { name: "Created" }));
    const dirtyRow = screen.getByText("Dirty workspace").closest<HTMLElement>(".ws-row");
    const firstClass = (el: Element) => el.className.split(" ")[0];
    expect(Array.from(dirtyRow?.querySelector(".ws-row-aside")?.children ?? [], firstClass)).toEqual([
      "item-bubble",
      "workspace-sort-time",
    ]);
    // Element-scoped sibling selectors are unreliable in jsdom, so read the
    // meta line's children directly.
    const meta = Array.from(dirtyRow?.querySelector(".ws-row-meta")?.children ?? [], firstClass);
    expect(meta.indexOf("worktree-dirty")).toBe(meta.indexOf("branch-chip") + 1);
  });

  it("opens a host-aware context menu for local macOS workspaces", async () => {
    mockGet.mockImplementation((path: string) => {
      if (path === "/snapshot") {
        return Promise.resolve({
          data: {
            hosts: [
              {
                configKey: "hub",
                diagnostics: [],
                id: "hub",
                kind: "self",
                name: "hub",
                operationAvailability: {},
                platform: "darwin",
                preferredTransport: "local",
                reachable: true,
                tmuxSessions: [],
              },
            ],
            workspaces: [
              workspaceFixture({
                id: "ws-local",
                provider: "github",
                platformHost: "github.com",
                owner: "kenn-io",
                name: "kenn-forge",
                number: 555,
                title: "Local mac workspace",
              }),
            ],
          },
        });
      }
      return Promise.resolve({ data: {} });
    });

    const { container } = render(WorkspaceListSidebar, {
      props: { selectedId: "ws-local" },
    });
    await screen.findByText("Local mac workspace");

    await fireEvent.contextMenu(container.querySelector(".ws-row")!);

    expect(screen.getByRole("menu", { name: "Workspace actions" })).toBeTruthy();
    expect(screen.queryByText("Copy")).toBeNull();
    expect(screen.queryByText("Provider")).toBeNull();
    expect(screen.getByRole("menuitem", { name: "Copy worktree path" })).toBeTruthy();
    expect(screen.getByRole("menuitem", { name: "Reveal in Finder" })).toBeTruthy();
    expect(screen.getByRole("menuitem", { name: "Refresh git status" })).toBeTruthy();
  });

  function kataWorkspaceFixture(overrides: Partial<WorkspaceFixtureOptions> = {}) {
    return workspaceFixture({
      id: "ws-kata",
      provider: "github",
      platformHost: "github.com",
      owner: "kenn-io",
      name: "kenn-forge",
      number: 0,
      branch: "kenn-forge/kata/task-123-abcd1234",
      itemType: "kata_task",
      itemKey: "kata:ZGVza3RvcA:cHJvamVjdC1rYXRh:aXNzdWUta2F0YS0x",
      kata: {
        daemon_id: "desktop",
        project_uid: "project-kata",
        project_name: "Kenn Forge",
        issue_uid: "issue-kata-1",
        short_id: "task-123",
        qualified_id: "Kata#task-123",
        title: "Wire kata workspace sidebar",
      },
      ...overrides,
    });
  }

  it("renders Kata task identity and opens the Kata links sidebar tab", async () => {
    mockGet.mockResolvedValue({
      data: { workspaces: [kataWorkspaceFixture()] },
    });
    const onOpenItemSidebar = vi.fn();

    const { container } = render(WorkspaceListSidebar, {
      props: { selectedId: "ws-kata", onOpenItemSidebar },
    });
    await screen.findByText("Wire kata workspace sidebar");

    const bubble = container.querySelector(".item-bubble");
    expect(bubble).not.toBeNull();
    expect(bubble!.classList.contains("kata")).toBe(true);
    expect(bubble!.textContent?.trim()).toBe("task-123");
    // A Kata task has no provider item number, so the row must not show #0.
    expect(container.textContent).not.toContain("#0");

    await fireEvent.click(bubble!);
    expect(onOpenItemSidebar).toHaveBeenCalledWith("ws-kata", "kata", undefined);
  });

  it("gives a draft pull request bubble the draft state class, not open", async () => {
    // A draft PR must read as draft in the sidebar bubble (amber draft
    // styling) instead of falling through to the open/green treatment, so
    // the chip reflects the same draft status shown in the PR detail view.
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          workspaceFixture({
            id: "ws-draft",
            provider: "github",
            platformHost: "github.com",
            owner: "kenn-io",
            name: "kenn-forge",
            number: 241,
            title: "Plan ACP agent chat integration",
            isDraft: true,
          }),
          workspaceFixture({
            id: "ws-open",
            provider: "github",
            platformHost: "github.com",
            owner: "kenn-io",
            name: "kenn-forge",
            number: 242,
            title: "Ready for review PR",
          }),
        ],
      },
    });

    const { container } = render(WorkspaceListSidebar, {
      props: { selectedId: "ws-draft" },
    });
    await screen.findByText("Plan ACP agent chat integration");

    const bubbles = Array.from(container.querySelectorAll(".item-bubble"));
    const draftBubble = bubbles.find((b) => b.textContent?.trim() === "#241");
    const openBubble = bubbles.find((b) => b.textContent?.trim() === "#242");

    expect(draftBubble?.classList.contains("draft")).toBe(true);
    expect(draftBubble?.classList.contains("open")).toBe(false);
    expect(openBubble?.classList.contains("open")).toBe(true);
    expect(openBubble?.classList.contains("draft")).toBe(false);
  });

  it("colors pull request bubbles with the same lifecycle accent as the phone badges", async () => {
    const base = { provider: "github", platformHost: "github.com", owner: "acme", name: "widgets" };
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          workspaceFixture({ ...base, id: "ws-open", number: 1, title: "Open PR" }),
          { ...workspaceFixture({ ...base, id: "ws-merged", number: 2, title: "Merged PR" }), mr_state: "merged" },
          { ...workspaceFixture({ ...base, id: "ws-closed", number: 3, title: "Closed PR" }), mr_state: "closed" },
          workspaceFixture({ ...base, id: "ws-draft", number: 4, title: "Draft PR", isDraft: true }),
          {
            ...workspaceFixture({ ...base, id: "ws-closed-draft", number: 5, title: "Closed draft PR", isDraft: true }),
            mr_state: "closed",
          },
        ],
      },
    });

    const { container } = render(WorkspaceListSidebar, { props: { selectedId: "ws-open" } });
    await screen.findByText("Closed draft PR");

    const accents = Object.fromEntries(
      Array.from(container.querySelectorAll<HTMLElement>(".item-bubble")).map((bubble) => [
        bubble.textContent?.trim(),
        bubble.style.getPropertyValue("--item-accent"),
      ]),
    );
    expect(accents).toEqual({
      "#1": "var(--accent-green)",
      "#2": "var(--accent-purple)",
      "#3": "var(--accent-red)",
      "#4": "var(--accent-amber)",
      // Matches the PR list and detail: a closed draft reads as closed.
      "#5": "var(--accent-red)",
    });
  });

  it("gives an issue-backed workspace bubble the issue state class, not open", async () => {
    // An open issue-backed workspace must not reuse the open/green PR
    // treatment; the blue issue styling tells it apart from PR-backed
    // rows at a glance.
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          workspaceFixture({
            id: "ws-issue",
            provider: "github",
            platformHost: "github.com",
            owner: "kenn-io",
            name: "kenn-forge",
            number: 968,
            title: "Keep local base branches in sync",
            itemType: "issue",
          }),
          workspaceFixture({
            id: "ws-pr",
            provider: "github",
            platformHost: "github.com",
            owner: "kenn-io",
            name: "kenn-forge",
            number: 242,
            title: "Ready for review PR",
          }),
        ],
      },
    });

    const { container } = render(WorkspaceListSidebar, {
      props: { selectedId: "ws-issue" },
    });
    await screen.findByText("Keep local base branches in sync");

    const bubbles = Array.from(container.querySelectorAll(".item-bubble"));
    const issueBubble = bubbles.find((b) => b.textContent?.trim() === "#968");
    const prBubble = bubbles.find((b) => b.textContent?.trim() === "#242");

    expect(issueBubble?.classList.contains("issue")).toBe(true);
    expect(issueBubble?.classList.contains("open")).toBe(false);
    expect(prBubble?.classList.contains("open")).toBe(true);
    expect(prBubble?.classList.contains("issue")).toBe(false);
  });

  it("omits provider item actions in the Kata workspace context menu", async () => {
    mockGet.mockResolvedValue({
      data: { workspaces: [kataWorkspaceFixture()] },
    });

    const { container } = render(WorkspaceListSidebar, {
      props: { selectedId: "ws-kata" },
    });
    await screen.findByText("Wire kata workspace sidebar");

    await fireEvent.contextMenu(container.querySelector(".ws-row")!);

    expect(screen.getByRole("menu", { name: "Workspace actions" })).toBeTruthy();
    expect(screen.queryByRole("menuitem", { name: /Open item on/ })).toBeNull();
    expect(screen.queryByRole("menuitem", { name: "Copy item URL" })).toBeNull();
  });

  it("filters a Kata workspace by its task identity", async () => {
    mockGet.mockResolvedValue({
      data: { workspaces: [kataWorkspaceFixture()] },
    });

    const { container } = render(WorkspaceListSidebar, {
      props: { selectedId: "ws-kata" },
    });
    const filter = await screen.findByLabelText("Filter workspaces");
    await screen.findByText("Wire kata workspace sidebar");

    await fireEvent.input(filter, { target: { value: "task-123" } });
    expect(container.querySelectorAll(".ws-row")).toHaveLength(1);

    await fireEvent.input(filter, { target: { value: "no-such-task" } });
    expect(container.querySelectorAll(".ws-row")).toHaveLength(0);
  });

  it("finds a Kata workspace by its task UID when it has no short ID", async () => {
    // A Kata task without a short/qualified ID renders the generic "Kata"
    // bubble, so it must stay findable by its durable identifiers.
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          kataWorkspaceFixture({
            kata: {
              daemon_id: "desktop",
              project_uid: "project-kata",
              project_name: "Kenn Forge",
              issue_uid: "issue-kata-1",
            },
          }),
        ],
      },
    });

    const { container } = render(WorkspaceListSidebar, {
      props: { selectedId: "ws-kata" },
    });
    const filter = await screen.findByLabelText("Filter workspaces");
    await waitFor(() => expect(container.querySelector(".item-bubble")).not.toBeNull());

    const bubble = container.querySelector(".item-bubble");
    expect(bubble!.textContent?.trim()).toBe("Kata");

    await fireEvent.input(filter, { target: { value: "issue-kata-1" } });
    expect(container.querySelectorAll(".ws-row")).toHaveLength(1);

    await fireEvent.input(filter, { target: { value: "project-kata" } });
    expect(container.querySelectorAll(".ws-row")).toHaveLength(1);
  });

  it.each([
    ["ready", "Workspace ready", "kit-status-dot--idle"],
    ["creating", "Creating workspace", "kit-status-dot--working"],
    ["error", "Workspace error", "kit-status-dot--unclean"],
    ["deleting", "Deleting workspace", "kit-status-dot--working"],
    ["deletion_failed", "Deletion failed", "kit-status-dot--unclean"],
    ["pending", "Workspace pending", "kit-status-dot--stale"],
  ] as const)("maps %s workspace state to the animated semantic status", async (status, label, className) => {
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          workspaceFixture({
            id: `ws-${status}`,
            provider: "github",
            platformHost: "github.com",
            owner: "kenn-io",
            name: "kenn-forge",
            number: 9,
            status,
          }),
        ],
      },
    });

    render(WorkspaceListSidebar, {
      props: { selectedId: `ws-${status}` },
    });

    const statusDot = await screen.findByLabelText(label);
    expect(statusDot.classList.contains(className)).toBe(true);
    expect(statusDot.classList.contains("kit-status-dot--animated")).toBe(true);
  });

  it("opens a failed issue workspace for retry and confirmed force-delete recovery", async () => {
    const list = {
      data: {
        workspaces: [
          workspaceFixture({
            id: "ws-delete-failed",
            provider: "github",
            platformHost: "github.com",
            owner: "kenn-io",
            name: "kenn-forge",
            number: 9,
            itemType: "issue",
            status: "deletion_failed",
            errorMessage: "workspace has uncommitted changes: notes.txt",
          }),
        ],
      },
    };
    mockGet.mockImplementation((path: string) =>
      Promise.resolve(path === "/workspaces/local-only-commits" ? { data: { count: 0 } } : list),
    );
    mockDelete.mockResolvedValue({
      data: undefined,
      error: undefined,
      response: { ok: true, status: 204 },
    });

    const { container } = render(WorkspaceListSidebar, {
      props: { selectedId: "ws-delete-failed" },
    });

    expect((await screen.findByText("Deletion failed")).getAttribute("title")).toBe(
      "workspace has uncommitted changes: notes.txt",
    );
    await fireEvent.click(container.querySelector(".ws-row")!);
    expect(mockNavigate).toHaveBeenCalledWith("/terminal/ws-delete-failed");

    await fireEvent.contextMenu(container.querySelector(".ws-row")!);
    expect(screen.getByRole("menuitem", { name: "Retry deletion..." }).getAttribute("aria-disabled")).toBeNull();
    await fireEvent.click(screen.getByRole("menuitem", { name: "Force delete workspace..." }));

    const dialog = await screen.findByRole("dialog", { name: "Force delete workspace?" });
    await waitFor(() => expect(dialog.textContent).toContain("This discards uncommitted changes"));
    expect(dialog.textContent).toContain("workspace has uncommitted changes: notes.txt");
    await fireEvent.click(within(dialog).getByRole("button", { name: "Force delete workspace" }));

    await waitFor(() => {
      expect(mockDelete).toHaveBeenCalledWith("/workspaces/{id}", {
        params: { path: { id: "ws-delete-failed" }, query: { force: true } },
        signal: expect.any(AbortSignal),
      });
    });
  });

  it("does not describe an externally disabled workspace as active work", async () => {
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          workspaceFixture({
            id: "ws-disabled",
            provider: "github",
            platformHost: "github.com",
            owner: "kenn-io",
            name: "kenn-forge",
            number: 9,
          }),
        ],
      },
    });

    render(WorkspaceListSidebar, {
      props: {
        selectedId: "ws-disabled",
        isWorkspaceActionDisabled: () => true,
      },
    });

    await screen.findByText("PR 9");
    expect(screen.queryByLabelText("Deleting workspace")).toBeNull();
  });

  it("labels active terminal work with its pane title", async () => {
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          workspaceFixture({
            id: "ws-working",
            provider: "github",
            platformHost: "github.com",
            owner: "kenn-io",
            name: "kenn-forge",
            number: 9,
            title: "Working workspace",
            tmuxWorking: true,
            tmuxPaneTitle: "Running focused tests",
            tmuxActivitySource: "title",
          }),
        ],
      },
    });

    render(WorkspaceListSidebar, {
      props: { selectedId: "ws-working" },
    });

    expect(await screen.findByLabelText("Working (title): Running focused tests")).toBeTruthy();
  });

  it.each([
    ["working", "Working", "Agent working"],
    ["approval", "Approval", "Agent approval"],
    ["input", "Input", "Agent input"],
  ] as const)("shows hook-reported agent %s state", async (agentState, label, ariaLabel) => {
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          workspaceFixture({
            id: `ws-${agentState}`,
            provider: "github",
            platformHost: "github.com",
            owner: "acme",
            name: "widget",
            number: 9,
            agentState,
          }),
        ],
      },
    });

    render(WorkspaceListSidebar, { props: { selectedId: `ws-${agentState}` } });

    expect(await screen.findByText(label)).toBeTruthy();
    expect(screen.getByLabelText(ariaLabel)).toBeTruthy();
  });

  it("keeps a completed agent visible until its workspace row is opened", async () => {
    let agentStateUpdatedAt = "2026-07-28T12:00:00.000000001Z";
    mockGet.mockImplementation(() =>
      Promise.resolve({
        data: {
          workspaces: [
            workspaceFixture({
              id: "ws-done",
              provider: "github",
              platformHost: "github.com",
              owner: "acme",
              name: "widget",
              number: 9,
              agentState: "done",
              agentStateUpdatedAt,
            }),
          ],
        },
      }),
    );

    const first = render(WorkspaceListSidebar, {
      props: { selectedId: "" },
    });

    expect(await screen.findByText("Done")).toBeTruthy();
    expect(screen.getByLabelText("Agent done")).toBeTruthy();

    const row = first.container.querySelector<HTMLElement>(".ws-row");
    expect(row).toBeTruthy();
    await fireEvent.click(row!);

    expect(screen.queryByText("Done")).toBeNull();
    expect(mockNavigate).toHaveBeenCalledWith("/terminal/ws-done");

    first.unmount();
    const remounted = render(WorkspaceListSidebar, { props: { selectedId: "" } });
    await screen.findByText("PR 9");
    expect(screen.queryByText("Done")).toBeNull();

    remounted.unmount();
    agentStateUpdatedAt = "2026-07-28T12:00:00.000000002Z";
    render(WorkspaceListSidebar, { props: { selectedId: "" } });
    expect(await screen.findByText("Done")).toBeTruthy();
  });

  // Every sort clears Done on open; none, including Agent status, may opt out.
  it.each(workspaceListSortOptions.map((option) => option.value))(
    "clears Done when its workspace is opened in the %s sort until the agent finishes again",
    async (sort) => {
      localStorage.setItem("kenn-forge:workspaceListSort", sort);
      let agentStateUpdatedAt = "2026-07-28T12:00:00Z";
      mockGet.mockImplementation(() =>
        Promise.resolve({
          data: {
            workspaces: [
              workspaceFixture({
                id: "ws-done",
                provider: "github",
                platformHost: "github.com",
                owner: "acme",
                name: "widget",
                number: 9,
                title: "done",
                agentState: "done",
                agentStateUpdatedAt,
              }),
              workspaceFixture({
                id: "ws-working",
                provider: "github",
                platformHost: "github.com",
                owner: "acme",
                name: "widget",
                number: 8,
                title: "working",
                agentState: "working",
              }),
            ],
          },
        }),
      );

      const first = render(WorkspaceListSidebar, { props: { selectedId: "" } });
      expect(await screen.findByLabelText("Agent done")).toBeTruthy();
      const orderBefore = rowTitles(first.container);

      await fireEvent.click(screen.getByText("done").closest<HTMLElement>(".ws-row")!);

      expect(mockNavigate).toHaveBeenCalledWith("/terminal/ws-done");
      expect(screen.queryByLabelText("Agent done")).toBeNull();
      expect(rowTitles(first.container)).toEqual(orderBefore);

      first.unmount();
      agentStateUpdatedAt = "2026-07-28T12:05:00Z";
      render(WorkspaceListSidebar, { props: { selectedId: "" } });
      expect(await screen.findByLabelText("Agent done")).toBeTruthy();
    },
  );

  it("does not dismiss an unversioned completed agent state", async () => {
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          workspaceFixture({
            id: "ws-unversioned-done",
            provider: "github",
            platformHost: "github.com",
            owner: "acme",
            name: "widget",
            number: 10,
            agentState: "done",
          }),
        ],
      },
    });

    const { container } = render(WorkspaceListSidebar, { props: { selectedId: "" } });
    expect(await screen.findByText("Done")).toBeTruthy();

    const row = container.querySelector<HTMLElement>(".ws-row");
    expect(row).toBeTruthy();
    await fireEvent.click(row!);

    expect(screen.getByText("Done")).toBeTruthy();
    expect(mockNavigate).toHaveBeenCalledWith("/terminal/ws-unversioned-done");
  });

  it("lets hook-reported idle override recent tmux output", async () => {
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          workspaceFixture({
            id: "ws-idle-agent",
            provider: "github",
            platformHost: "github.com",
            owner: "acme",
            name: "widget",
            number: 9,
            agentState: "idle",
            tmuxWorking: true,
            tmuxPaneTitle: "stale output",
            tmuxActivitySource: "output",
          }),
        ],
      },
    });

    render(WorkspaceListSidebar, { props: { selectedId: "ws-idle-agent" } });

    await screen.findByText("PR 9");
    expect(screen.queryByLabelText("Working (output): stale output")).toBeNull();
  });

  it("pushes an ahead workspace branch and shows a busy state while pending", async () => {
    const push = deferred<{
      data?: unknown;
      error?: unknown;
      response: { ok: boolean; status: number };
    }>();
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          workspaceFixture({
            id: "ws-ahead",
            provider: "github",
            platformHost: "github.com",
            owner: "kenn-io",
            name: "kenn-forge",
            number: 9,
            title: "Ahead workspace",
            commitsAhead: 2,
          }),
        ],
      },
    });
    mockPost.mockImplementation((path: string) => {
      if (path === "/workspaces/{id}/push") return push.promise;
      return Promise.resolve({ data: {}, response: { ok: true, status: 200 } });
    });

    const { container } = render(WorkspaceListSidebar, {
      props: { selectedId: "ws-ahead" },
    });
    await screen.findByText("Ahead workspace");

    const row = container.querySelector(".ws-row")!;
    await fireEvent.contextMenu(row);

    await fireEvent.click(screen.getByRole("menuitem", { name: /Push branch/ }));

    expect(mockPost).toHaveBeenCalledWith("/workspaces/{id}/push", {
      params: { path: { id: "ws-ahead" } },
      signal: expect.any(AbortSignal),
    });
    expect(screen.queryByRole("menu", { name: "Workspace actions" })).toBeNull();
    expect(screen.getByLabelText("Pushing branch")).toBeTruthy();

    // Reopening the menu while the push runs shows it and blocks a second one.
    await fireEvent.contextMenu(row);
    expect(screen.getByRole("menuitem", { name: /Pushing\.\.\./ }).getAttribute("aria-disabled")).toBe("true");
    expect(screen.getByRole("menuitem", { name: "Copy worktree path" }).getAttribute("aria-disabled")).toBe("true");

    push.resolve({ data: undefined, response: { ok: true, status: 200 } });
    await waitFor(() => {
      expect(screen.queryByRole("menuitem", { name: /Pushing\.\.\./ })).toBeNull();
      expect(screen.queryByLabelText("Pushing branch")).toBeNull();
    });
  });

  it("groups workspaces from same-named local repositories separately", async () => {
    const local = workspaceFixture({
      id: "one",
      provider: "",
      platformHost: "",
      owner: "",
      name: "site",
      number: 0,
      itemType: "adhoc",
      branch: "feature",
    });
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          { ...local, project_id: "work", project_path: "/work/site" },
          { ...local, id: "two", project_id: "personal", project_path: "/personal/site" },
        ],
      },
    });
    const { container } = render(WorkspaceListSidebar, { props: { selectedId: "one" } });
    await screen.findByText("site · /work/site");
    expect(screen.getByText("site · /personal/site")).toBeTruthy();
    expect(container.querySelectorAll(".ws-row")).toHaveLength(2);
    expect(screen.getAllByText("feature")).toHaveLength(2);
    await fireEvent.click(screen.getByTitle("Filter workspaces"));
    await fireEvent.click(screen.getByRole("button", { name: "Created" }));
    expect(screen.getByText("site · /work/site")).toBeTruthy();
    expect(screen.getByText("site · /personal/site")).toBeTruthy();

    // Search reaches the path, the only part that tells the two apart.
    const search = screen.getByRole("searchbox", { name: "Filter workspaces" });
    await fireEvent.input(search, { target: { value: "personal" } });
    await waitFor(() => expect(screen.queryByText("site · /work/site")).toBeNull());
    expect(screen.getByText("site · /personal/site")).toBeTruthy();
    await fireEvent.input(search, { target: { value: "!personal" } });
    await waitFor(() => expect(screen.queryByText("site · /personal/site")).toBeNull());
    expect(screen.getByText("site · /work/site")).toBeTruthy();
  });

  it("shows the registered path for a single project", async () => {
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          {
            ...workspaceFixture({
              id: "one",
              provider: "",
              platformHost: "",
              owner: "",
              name: "site",
              number: 0,
              itemType: "adhoc",
              branch: "feature",
            }),
            project_id: "project",
            project_path: "/work/site",
          },
        ],
      },
    });
    render(WorkspaceListSidebar, { props: { selectedId: "one" } });
    expect(await screen.findByText("site · /work/site")).toBeTruthy();
  });

  it("identifies a local workspace by path and branch in action confirmations", async () => {
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          {
            ...workspaceFixture({
              id: "local",
              provider: "",
              platformHost: "",
              owner: "",
              name: "site",
              number: 0,
              itemType: "adhoc",
              branch: "feature",
            }),
            project_id: "project",
            project_path: "/work/site",
          },
        ],
      },
    });
    const { container } = render(WorkspaceListSidebar, { props: { selectedId: "local" } });
    await screen.findByText("feature");
    await fireEvent.contextMenu(container.querySelector(".ws-row")!);
    await fireEvent.click(screen.getByRole("menuitem", { name: "Delete workspace..." }));
    const dialog = await screen.findByRole("dialog", { name: "Delete workspace?" });
    expect(dialog.textContent).toContain("site · /work/site · feature");
    await fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await fireEvent.contextMenu(container.querySelector(".ws-row")!);
    await fireEvent.click(screen.getByRole("menuitem", { name: "Stop all sessions..." }));
    const stop = await screen.findByRole("dialog", { name: "Stop all sessions?" });
    expect(stop.textContent).toContain("site · /work/site · feature");
    await fireEvent.click(within(stop).getByRole("button", { name: "Cancel" }));
    mockDelete
      .mockResolvedValueOnce({
        error: {
          type: "about:blank",
          title: "Conflict",
          status: 409,
          code: "worktreeDirty",
          detail: "uncommitted changes",
        },
        response: new Response(null, { status: 409 }),
      })
      .mockResolvedValueOnce({
        error: { type: "about:blank", title: "Conflict", status: 409, code: "conflict", detail: "delete failed" },
        response: new Response(null, { status: 409 }),
      });
    await fireEvent.contextMenu(container.querySelector(".ws-row")!);
    await fireEvent.click(screen.getByRole("menuitem", { name: "Delete workspace..." }));
    await fireEvent.click(
      within(await screen.findByRole("dialog", { name: "Delete workspace?" })).getByRole("button", {
        name: "Delete workspace",
      }),
    );
    const force = await screen.findByRole("dialog", { name: "Force delete workspace?" });
    expect(force.textContent).toContain("site · /work/site · feature");
    const forceDelete = within(force).getByRole<HTMLButtonElement>("button", { name: "Force delete workspace" });
    await waitFor(() => expect(forceDelete.disabled).toBe(false));
    await fireEvent.click(forceDelete);
    await waitFor(() =>
      expect(getFlashes().map((flash) => flash.message)).toContain("site · /work/site · feature: delete failed"),
    );
  });

  it("shows local workspace names without offering push", async () => {
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          {
            ...workspaceFixture({
              id: "local",
              provider: "",
              platformHost: "",
              owner: "",
              name: "example",
              number: 0,
              itemType: "adhoc",
              branch: "kenn-forge/work-1234",
              title: "Local workspace",
            }),
          },
        ],
      },
    });
    const { container } = render(WorkspaceListSidebar, { props: { selectedId: "local" } });
    await screen.findByText("kenn-forge/work-1234");
    expect(screen.getAllByText("example")).toHaveLength(1);
    expect(screen.getAllByText("kenn-forge/work-1234")).toHaveLength(1);
    expect(container.querySelector(".push-state")).toBeNull();
    await fireEvent.click(screen.getByTitle("Filter workspaces"));
    await fireEvent.click(screen.getByRole("button", { name: "Created" }));
    expect(screen.getAllByText("example")).toHaveLength(1);
    expect(screen.getAllByText("kenn-forge/work-1234")).toHaveLength(1);
    await fireEvent.contextMenu(container.querySelector(".ws-row")!);
    expect(screen.queryByRole("menuitem", { name: /Push branch/ })).toBeNull();
    expect(screen.queryByRole("menuitem", { name: /Pull remote changes/ })).toBeNull();
  });

  it.each([
    { status: { commits_ahead: 2, commits_behind: 0 }, label: "Push branch", count: "2 ahead" },
    { status: { commits_ahead: 0, commits_behind: 3 }, label: "Pull remote changes", count: "3 behind" },
    { status: { branch_upstream_missing: true }, label: "Push branch", count: null },
  ])("offers $label for a local workspace with an upstream", async ({ status, label, count }) => {
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          {
            ...workspaceFixture({
              id: "local-sync",
              provider: "",
              platformHost: "",
              owner: "",
              name: "example",
              number: 0,
              itemType: "adhoc",
              branch: "feature",
            }),
            project_id: "project",
            ...status,
          },
        ],
      },
    });
    mockPost.mockResolvedValue({ data: {}, response: { ok: true, status: 200 } });
    const { container } = render(WorkspaceListSidebar, { props: { selectedId: "local-sync" } });
    await screen.findByText("feature");
    if (count) expect(container.querySelector(".push-state")?.getAttribute("title")).toContain(count);
    await fireEvent.contextMenu(container.querySelector(".ws-row")!);
    await fireEvent.click(screen.getByRole("menuitem", { name: new RegExp(label) }));
    const action = label === "Push branch" ? "push" : "pull";
    await waitFor(() =>
      expect(mockPost).toHaveBeenCalledWith(
        `/workspaces/{id}/${action}`,
        expect.objectContaining({ params: { path: { id: "local-sync" } } }),
      ),
    );
  });

  it.each([
    { project: true, status: { commits_ahead: 2, commits_behind: 0 }, action: null },
    { project: true, status: { branch_upstream_missing: true }, action: null },
    { project: true, status: { commits_ahead: 0, commits_behind: 3 }, action: "Pull remote changes" },
    { project: false, status: { commits_ahead: 2, commits_behind: 0 }, action: "Push branch" },
  ])("shows the supported devbox branch action for $status", async ({ project, status, action }) => {
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          {
            ...workspaceFixture({
              id: "worker-sync",
              provider: project ? "" : "github",
              platformHost: project ? "" : "github.com",
              owner: project ? "" : "acme",
              name: "example",
              number: 0,
              itemType: "adhoc",
              branch: "feature",
            }),
            ...(project ? { project_id: "project" } : {}),
            fleet_host_key: "devbox:worker",
            ...status,
          },
        ],
        hosts: [
          {
            configKey: "devbox:worker",
            kind: "devbox",
            name: "Worker",
            operationAvailability: { workspaceWrite: { available: true } },
          },
        ],
      },
    });
    const { container } = render(WorkspaceListSidebar, { props: { selectedId: "worker-sync" } });
    await waitFor(() => expect(container.querySelector(".ws-row")).toBeTruthy());
    await fireEvent.contextMenu(container.querySelector(".ws-row")!);
    if (action) expect(screen.getByRole("menuitem", { name: new RegExp(action) })).toBeTruthy();
    else expect(screen.queryByRole("menuitem", { name: /Push branch|Pull remote changes/ })).toBeNull();
  });

  it("hides PR-head comparison counts and branch sync for local workspaces", async () => {
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          {
            ...workspaceFixture({
              id: "local-pr-head",
              provider: "",
              platformHost: "",
              owner: "",
              name: "example",
              number: 0,
              itemType: "adhoc",
              branch: "feature",
              commitsAhead: 2,
            }),
            project_id: "project",
            commits_vs_pr_head: true,
          },
        ],
      },
    });
    const { container } = render(WorkspaceListSidebar, { props: { selectedId: "local-pr-head" } });
    await screen.findByText("feature");
    expect(container.querySelector(".push-state")).toBeNull();
    await fireEvent.contextMenu(container.querySelector(".ws-row")!);
    expect(screen.queryByRole("menuitem", { name: /Push branch|Pull remote changes/ })).toBeNull();
  });

  it("offers the first push when the configured upstream branch is missing", async () => {
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          {
            ...workspaceFixture({
              id: "ws-first-push",
              provider: "github",
              platformHost: "github.com",
              owner: "acme",
              name: "widgets",
              number: 9,
              title: "First push workspace",
            }),
            branch_upstream_missing: true,
          },
        ],
      },
    });

    const { container } = render(WorkspaceListSidebar, { props: { selectedId: "ws-first-push" } });
    await screen.findByText("First push workspace");
    await fireEvent.contextMenu(container.querySelector(".ws-row")!);

    expect(screen.getByRole("menuitem", { name: "Push branch" })).toBeTruthy();
  });

  it.each([
    ["ahead", { commitsAhead: 3 }, "3 ahead, 0 behind PR head"],
    ["behind", { commitsBehind: 12 }, "0 ahead, 12 behind PR head"],
  ] as const)(
    "shows fork PR drift %s of the PR head without offering branch sync",
    async (_direction, counts, title) => {
      mockGet.mockResolvedValue({
        data: {
          workspaces: [
            {
              ...workspaceFixture({
                id: "ws-fork",
                provider: "github",
                platformHost: "github.com",
                owner: "acme",
                name: "widgets",
                number: 9,
                title: "Fork workspace",
                ...counts,
              }),
              commits_vs_pr_head: true,
            },
          ],
        },
      });

      const { container } = render(WorkspaceListSidebar, { props: { selectedId: "ws-fork" } });
      await screen.findByText("Fork workspace");

      expect(container.querySelector(".push-state")?.getAttribute("title")).toBe(title);
      await fireEvent.contextMenu(container.querySelector(".ws-row")!);
      expect(screen.queryByRole("menuitem", { name: /Pull branch/ })).toBeNull();
      expect(screen.queryByRole("menuitem", { name: /Push branch/ })).toBeNull();
    },
  );

  it("pulls a behind workspace branch and shows a busy state while pending", async () => {
    const pull = deferred<{
      data?: unknown;
      error?: unknown;
      response: { ok: boolean; status: number };
    }>();
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          workspaceFixture({
            id: "ws-behind",
            provider: "github",
            platformHost: "github.com",
            owner: "kenn-io",
            name: "kenn-forge",
            number: 9,
            title: "Behind workspace",
            commitsBehind: 1,
          }),
        ],
      },
    });
    mockPost.mockImplementation((path: string) => {
      if (path === "/workspaces/{id}/pull") return pull.promise;
      return Promise.resolve({ data: {}, response: { ok: true, status: 200 } });
    });

    const { container } = render(WorkspaceListSidebar, {
      props: { selectedId: "ws-behind" },
    });
    await screen.findByText("Behind workspace");

    const row = container.querySelector(".ws-row")!;
    await fireEvent.contextMenu(row);
    await fireEvent.click(screen.getByRole("menuitem", { name: /Pull remote changes/ }));

    expect(mockPost).toHaveBeenCalledWith("/workspaces/{id}/pull", {
      params: { path: { id: "ws-behind" } },
      signal: expect.any(AbortSignal),
    });
    await fireEvent.contextMenu(row);
    expect(screen.getByRole("menuitem", { name: /Pulling\.\.\./ }).getAttribute("aria-disabled")).toBe("true");

    pull.resolve({ data: undefined, response: { ok: true, status: 200 } });
    await waitFor(() => {
      expect(screen.queryByRole("menuitem", { name: /Pulling\.\.\./ })).toBeNull();
    });
  });

  it("opens a local workspace path from the context menu", async () => {
    mockGet.mockImplementation((path: string) => {
      if (path === "/snapshot") {
        return Promise.resolve({
          data: {
            hosts: [
              {
                configKey: "hub",
                diagnostics: [],
                id: "hub",
                kind: "self",
                name: "hub",
                operationAvailability: {},
                platform: "darwin",
                preferredTransport: "local",
                reachable: true,
                tmuxSessions: [],
              },
            ],
            workspaces: [
              workspaceFixture({
                id: "ws-reveal",
                provider: "github",
                platformHost: "github.com",
                owner: "kenn-io",
                name: "kenn-forge",
                number: 12,
                title: "Reveal me",
              }),
            ],
          },
        });
      }
      return Promise.resolve({ data: {} });
    });
    mockPost.mockResolvedValue({
      data: undefined,
      error: undefined,
      response: { ok: true, status: 204 },
    });

    const { container } = render(WorkspaceListSidebar, {
      props: { selectedId: "ws-reveal" },
    });
    await screen.findByText("Reveal me");

    await fireEvent.contextMenu(container.querySelector(".ws-row")!);
    await fireEvent.click(screen.getByRole("menuitem", { name: "Reveal in Finder" }));

    await waitFor(() => {
      expect(mockPost).toHaveBeenCalledWith("/workspaces/{id}/reveal", {
        params: { path: { id: "ws-reveal" } },
        signal: expect.any(AbortSignal),
      });
    });
  });

  it("deletes a workspace from the context menu after in-app confirmation", async () => {
    vi.stubGlobal(
      "confirm",
      vi.fn(() => {
        throw new Error("native confirm should not be used");
      }),
    );
    mockGet.mockImplementation((path: string) => {
      if (path === "/snapshot") {
        return Promise.resolve({
          data: {
            hosts: [
              {
                configKey: "hub",
                diagnostics: [],
                id: "hub",
                kind: "self",
                name: "hub",
                operationAvailability: {},
                platform: "darwin",
                preferredTransport: "local",
                reachable: true,
                tmuxSessions: [],
              },
            ],
            workspaces: [
              workspaceFixture({
                id: "ws-delete",
                provider: "github",
                platformHost: "github.com",
                owner: "kenn-io",
                name: "kenn-forge",
                number: 10,
                title: "Delete me",
              }),
            ],
          },
        });
      }
      return Promise.resolve(path === "/workspaces/local-only-commits" ? { data: { count: 0 } } : { data: {} });
    });
    mockDelete.mockResolvedValue({
      data: undefined,
      error: undefined,
      response: { ok: true, status: 204 },
    });

    const { container } = render(WorkspaceListSidebar, {
      props: { selectedId: "ws-delete" },
    });
    await screen.findByText("Delete me");

    await fireEvent.contextMenu(container.querySelector(".ws-row")!);
    await fireEvent.click(screen.getByRole("menuitem", { name: "Delete workspace..." }));

    const dialog = await screen.findByRole("dialog", { name: "Delete workspace?" });
    expect(dialog.textContent).toContain('Delete workspace "kenn-io/kenn-forge #10 Delete me"?');
    await waitFor(() =>
      expect(dialog.textContent).toContain("This removes its managed worktree and runtime sessions."),
    );
    expect(window.confirm).not.toHaveBeenCalled();
    await fireEvent.click(within(dialog).getByRole("button", { name: "Delete workspace" }));

    await waitFor(() => {
      expect(mockDelete).toHaveBeenCalledWith("/workspaces/{id}", {
        params: { path: { id: "ws-delete" } },
        signal: expect.any(AbortSignal),
      });
    });
    await waitFor(() => expect(mockNavigate).toHaveBeenCalledWith("/workspaces"));
  });

  it("keeps a confirmed deletion out of the remounted list while preserving the same ID on another host", async () => {
    const local = workspaceFixture({
      id: "ws-shared-id",
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "widgets",
      number: 42,
      title: "Local workspace",
    });
    const remote = { ...local, mr_title: "Remote workspace", fleet_host_key: "peer-a" };
    mockGet.mockResolvedValue({ data: { workspaces: [local, remote] } });
    mockDelete.mockResolvedValue({ response: { ok: true, status: 204 } });
    const view = render(WorkspaceListSidebar, { props: { selectedId: "" } });
    await screen.findByText("Local workspace");
    mockGet.mockImplementation((path: string) =>
      path === "/workspaces/local-only-commits" ? Promise.resolve({ data: { count: 0 } }) : new Promise(() => {}),
    );

    await fireEvent.contextMenu(screen.getByText("Local workspace").closest(".ws-row")!);
    await fireEvent.click(screen.getByRole("menuitem", { name: "Delete workspace..." }));
    const confirmation = await screen.findByRole("dialog", { name: "Delete workspace?" });
    await fireEvent.click(within(confirmation).getByRole("button", { name: "Delete workspace" }));
    await waitFor(() => expect(screen.queryByText("Local workspace")).toBeNull());
    expect(screen.getByText("Remote workspace")).toBeTruthy();

    await view.rerender({ showSidebar: false });
    mockGet.mockClear();
    await view.rerender({ showSidebar: true });
    await waitFor(() => expect(mockGet).toHaveBeenCalledWith("/snapshot", expect.anything()));
    expect(await screen.findByText("Remote workspace")).toBeTruthy();
    expect(screen.queryByText("Local workspace")).toBeNull();
  });

  it("keeps a deleted workspace out of a list the server built before the delete finished", async () => {
    const doomed = workspaceFixture({
      id: "ws-doomed",
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "widgets",
      number: 42,
      title: "Doomed workspace",
    });
    const kept = { ...doomed, id: "ws-kept", mr_title: "Kept workspace" };
    const staleList = deferred<{ data: { workspaces: (typeof doomed)[] } }>();
    const deletion = deferred<{ response: { ok: boolean; status: number } }>();
    mockGet.mockResolvedValue({ data: { workspaces: [doomed, kept] } });
    mockDelete.mockReturnValue(deletion.promise);
    render(WorkspaceListSidebar, { props: { selectedId: "" } });
    await screen.findByText("Doomed workspace");

    mockGet.mockClear();
    mockGet.mockImplementation((path: string) => {
      if (path === "/workspaces/local-only-commits") return Promise.resolve({ data: { count: 0 } });
      return path === "/snapshot" ? staleList.promise : new Promise(() => {});
    });
    await fireEvent.contextMenu(screen.getByText("Doomed workspace").closest(".ws-row")!);
    await fireEvent.click(screen.getByRole("menuitem", { name: "Delete workspace..." }));
    const confirmation = await screen.findByRole("dialog", { name: "Delete workspace?" });
    await fireEvent.click(within(confirmation).getByRole("button", { name: "Delete workspace" }));
    emitWorkspaceStatus();
    await waitFor(() => expect(mockGet).toHaveBeenCalledWith("/snapshot", expect.anything()));
    deletion.resolve({ response: { ok: true, status: 204 } });
    await waitFor(() => expect(screen.queryByText("Doomed workspace")).toBeNull());

    staleList.resolve({
      data: {
        workspaces: [
          { ...doomed, status: "deleting" },
          { ...kept, mr_title: "Kept workspace, refreshed" },
        ],
      },
    });

    expect(await screen.findByText("Kept workspace, refreshed")).toBeTruthy();
    expect(screen.queryByText("Doomed workspace")).toBeNull();
  });

  it("keeps a workspace when context menu deletion is cancelled in-app", async () => {
    vi.stubGlobal(
      "confirm",
      vi.fn(() => {
        throw new Error("native confirm should not be used");
      }),
    );
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          workspaceFixture({
            id: "ws-keep",
            provider: "github",
            platformHost: "github.com",
            owner: "kenn-io",
            name: "kenn-forge",
            number: 11,
            title: "Keep me",
          }),
        ],
      },
    });

    const { container } = render(WorkspaceListSidebar, {
      props: { selectedId: "ws-keep" },
    });
    await screen.findByText("Keep me");

    await fireEvent.contextMenu(container.querySelector(".ws-row")!);
    await fireEvent.click(screen.getByRole("menuitem", { name: "Delete workspace..." }));
    const dialog = await screen.findByRole("dialog", { name: "Delete workspace?" });
    await fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));

    expect(screen.queryByRole("dialog", { name: "Delete workspace?" })).toBeNull();
    expect(window.confirm).not.toHaveBeenCalled();
    expect(mockDelete).not.toHaveBeenCalled();
    expect(mockNavigate).not.toHaveBeenCalled();
  });

  it("bulk-deletes a shift-click range and keeps workspaces with uncommitted changes", async () => {
    mockGet.mockResolvedValue({ data: { workspaces: sortFixtures() } });
    // Like the server, the fake refuses the dirty workspace only when the
    // request does not force deletion.
    mockDelete.mockImplementation(
      (_path: string, options: { params: { path: { id: string }; query?: { force?: boolean } } }) =>
        Promise.resolve(
          options.params.path.id === "ws-old" && options.params.query?.force !== true
            ? { error: { detail: "workspace has uncommitted changes" }, response: new Response(null, { status: 409 }) }
            : { response: { ok: true, status: 204 } },
        ),
    );
    const { container } = render(WorkspaceListSidebar, { props: { selectedId: "ws-new" } });
    const row = async (title: string) =>
      (await screen.findByText(title, { selector: ".ws-name" })).closest<HTMLElement>(".ws-row")!;
    const selectedTitles = () =>
      Array.from(container.querySelectorAll(".ws-row.multi-selected .ws-name")).map((el) => el.textContent?.trim());

    // Grouped order is kenn-forge (Newest, Oldest) then agentsview, so the
    // range from the opened row stops before the other repository's row.
    await fireEvent.click(await row("Oldest without activity"), { shiftKey: true });
    expect(selectedTitles()).toEqual(["Newest created", "Oldest without activity"]);
    expect(mockNavigate).not.toHaveBeenCalled();

    await fireEvent.contextMenu(await row("Oldest without activity"));
    await fireEvent.click(screen.getByRole("menuitem", { name: "Delete 2 workspaces..." }));
    const dialog = await screen.findByRole("dialog", { name: "Delete 2 workspaces?" });
    expect(dialog.textContent).toContain(
      'Delete "kenn-io/kenn-forge #3 Newest created", "kenn-io/kenn-forge #1 Oldest without activity"?',
    );
    await fireEvent.click(within(dialog).getByRole("button", { name: "Delete 2 workspaces" }));

    await waitFor(() => expect(screen.queryByText("Newest created", { selector: ".ws-name" })).toBeNull());
    expect(mockDelete.mock.calls.map(([, options]) => options.params.path.id).sort()).toEqual(["ws-new", "ws-old"]);
    // Bulk deletion never forces, so uncommitted changes are never discarded.
    expect(mockDelete.mock.calls.filter(([, options]) => options.params.query?.force === true)).toEqual([]);
    expect(screen.getByText("Oldest without activity", { selector: ".ws-name" })).toBeTruthy();
    expect(screen.getByText("Most recently active", { selector: ".ws-name" })).toBeTruthy();
    expect(mockNavigate).toHaveBeenCalledWith("/workspaces");
    await waitFor(() => {
      expect(getFlashes().map((flash) => flash.message)).toContainEqual(
        expect.stringContaining("Could not delete 1 of 2 workspaces. kenn-io/kenn-forge #1 Oldest without activity:"),
      );
    });
    expect(screen.queryByRole("dialog", { name: "Delete 2 workspaces?" })).toBeNull();
    expect(selectedTitles()).toEqual([]);
  });

  it("names the repository and pull request when a bulk delete fails for equal titles", async () => {
    const update = (id: string, name: string, number: number) =>
      workspaceFixture({
        id,
        provider: "github",
        platformHost: "github.com",
        owner: "demo",
        name,
        number,
        title: "Update dependencies",
      });
    mockGet.mockResolvedValue({ data: { workspaces: [update("ws-api", "api", 31), update("ws-web", "web", 12)] } });
    mockDelete.mockImplementation((_path: string, options: { params: { path: { id: string } } }) =>
      Promise.resolve({
        error: { detail: options.params.path.id === "ws-api" ? "unsaved changes" : "workspace is busy" },
        response: new Response(null, { status: 409 }),
      }),
    );
    const { container } = render(WorkspaceListSidebar, { props: { selectedId: "ws-api" } });
    await waitFor(() => expect(container.querySelectorAll(".ws-row")).toHaveLength(2));
    const other = container.querySelectorAll(".ws-row")[1]!;
    await fireEvent.click(other, { ctrlKey: true });
    await fireEvent.contextMenu(other);
    await fireEvent.click(screen.getByRole("menuitem", { name: "Delete 2 workspaces..." }));

    const dialog = await screen.findByRole("dialog", { name: "Delete 2 workspaces?" });
    expect(dialog.textContent).toContain(
      'Delete "demo/api #31 Update dependencies", "demo/web #12 Update dependencies"?',
    );
    await fireEvent.click(within(dialog).getByRole("button", { name: "Delete 2 workspaces" }));
    await waitFor(() => {
      expect(getFlashes().map((flash) => flash.message)).toContainEqual(
        "Could not delete 2 of 2 workspaces. demo/api #31 Update dependencies: unsaved changes " +
          "demo/web #12 Update dependencies: workspace is busy",
      );
    });
  });

  it("counts commits across a bulk delete, leaving out workspaces with uncommitted changes", async () => {
    mockGet.mockImplementation((path: string) =>
      Promise.resolve(
        path === "/workspaces/local-only-commits" ? { data: { count: 0 } } : { data: { workspaces: sortFixtures() } },
      ),
    );
    render(WorkspaceListSidebar, { props: { selectedId: "ws-new" } });
    const row = async (title: string) =>
      (await screen.findByText(title, { selector: ".ws-name" })).closest<HTMLElement>(".ws-row")!;

    await fireEvent.click(await row("Oldest without activity"), { shiftKey: true });
    await fireEvent.contextMenu(await row("Oldest without activity"));
    await fireEvent.click(screen.getByRole("menuitem", { name: "Delete 2 workspaces..." }));
    await waitFor(() =>
      expect(mockGet).toHaveBeenCalledWith("/workspaces/local-only-commits", {
        params: { query: { id: ["ws-new", "ws-old"], skip_dirty: true } },
        signal: expect.any(AbortSignal),
      }),
    );
  });

  it("sends discard_commits only to workspaces included in checked_ids during bulk delete", async () => {
    mockGet.mockImplementation((path: string) =>
      Promise.resolve(
        path === "/workspaces/local-only-commits"
          ? { data: { count: 1, checked_ids: ["ws-new"] } }
          : { data: { workspaces: sortFixtures() } },
      ),
    );
    mockDelete.mockResolvedValue({ response: { ok: true, status: 204 } });
    render(WorkspaceListSidebar, { props: { selectedId: "ws-new" } });
    const row = async (title: string) =>
      (await screen.findByText(title, { selector: ".ws-name" })).closest<HTMLElement>(".ws-row")!;

    await fireEvent.click(await row("Oldest without activity"), { shiftKey: true });
    await fireEvent.contextMenu(await row("Oldest without activity"));
    await fireEvent.click(screen.getByRole("menuitem", { name: "Delete 2 workspaces..." }));
    const dialog = await screen.findByRole("dialog", { name: "Delete 2 workspaces?" });
    await waitFor(() => expect(dialog.textContent).toContain("1 commit exists only in these workspaces."));
    await fireEvent.click(within(dialog).getByRole("button", { name: "Delete 2 workspaces" }));
    const secondDialog = await screen.findByRole("dialog", { name: "Delete 1 commit?" });
    await fireEvent.click(within(secondDialog).getByRole("button", { name: "Delete workspaces and commits" }));

    await waitFor(() => expect(mockDelete).toHaveBeenCalledTimes(2));
    expect(mockDelete).toHaveBeenCalledWith(
      "/workspaces/{id}",
      expect.objectContaining({
        params: { path: { id: "ws-new" }, query: { discard_commits: true } },
      }),
    );
    expect(mockDelete).toHaveBeenCalledWith(
      "/workspaces/{id}",
      expect.objectContaining({
        params: { path: { id: "ws-old" } },
      }),
    );
  });

  it("forwards discard_token and re-prompts when a scoped delete conflicts with new local commits", async () => {
    mockGet.mockImplementation((path: string) =>
      Promise.resolve(
        path === "/workspaces/local-only-commits"
          ? { data: { count: 1, checked_ids: ["ws-new"], discard_token: "tok-first" } }
          : { data: { workspaces: sortFixtures() } },
      ),
    );
    mockDelete
      .mockResolvedValueOnce({
        error: {
          code: "workspaceHasLocalCommits",
          detail: "workspace has 2 commits that exist nowhere else",
          status: 409,
          details: { commitCount: 2, discardToken: "tok-second" },
        },
        response: { ok: false, status: 409 },
      })
      .mockResolvedValueOnce({ response: { ok: true, status: 204 } });
    render(WorkspaceListSidebar, { props: { selectedId: "ws-new" } });
    const row = (await screen.findByText("Newest created", { selector: ".ws-name" })).closest<HTMLElement>(".ws-row")!;

    await fireEvent.contextMenu(row);
    await fireEvent.click(screen.getByRole("menuitem", { name: "Delete workspace..." }));
    const firstDialog = await screen.findByRole("dialog", { name: "Delete workspace?" });
    await waitFor(() => expect(firstDialog.textContent).toContain("1 commit exists only in this workspace."));
    await fireEvent.click(within(firstDialog).getByRole("button", { name: "Delete workspace" }));
    const secondDialog = await screen.findByRole("dialog", { name: "Delete 1 commit?" });
    await fireEvent.click(within(secondDialog).getByRole("button", { name: "Delete workspace and commits" }));

    const retryDialog = await screen.findByRole("dialog", { name: "Delete 2 commits?" });
    await fireEvent.click(within(retryDialog).getByRole("button", { name: "Delete workspace and commits" }));

    await waitFor(() => expect(mockDelete).toHaveBeenCalledTimes(2));
    expect(mockDelete).toHaveBeenNthCalledWith(
      1,
      "/workspaces/{id}",
      expect.objectContaining({
        params: { path: { id: "ws-new" }, query: { discard_commits: true, discard_token: "tok-first" } },
      }),
    );
    expect(mockDelete).toHaveBeenNthCalledWith(
      2,
      "/workspaces/{id}",
      expect.objectContaining({
        params: { path: { id: "ws-new" }, query: { discard_commits: true, discard_token: "tok-second" } },
      }),
    );
  });

  it("says remote workspaces were not checked when bulk-deleting them with local ones", async () => {
    const local = workspaceFixture({
      id: "ws-local",
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "widgets",
      number: 42,
      title: "Local workspace",
    });
    const remote = { ...local, id: "ws-remote", mr_title: "Remote workspace", fleet_host_key: "peer-a" };
    mockGet.mockImplementation((path: string) =>
      Promise.resolve(
        path === "/workspaces/local-only-commits"
          ? { data: { count: 1 } }
          : {
              data: {
                workspaces: [local, remote],
                hosts: [
                  {
                    configKey: "peer-a",
                    kind: "remote",
                    name: "peer-a",
                    operationAvailability: { workspaceWrite: { available: true } },
                  },
                ],
              },
            },
      ),
    );
    render(WorkspaceListSidebar, { props: { selectedId: "" } });
    const row = async (title: string) => (await screen.findByText(title)).closest<HTMLElement>(".ws-row")!;

    await fireEvent.click(await row("Local workspace"), { ctrlKey: true });
    await fireEvent.click(await row("Remote workspace"), { ctrlKey: true });
    await fireEvent.contextMenu(await row("Remote workspace"));
    await fireEvent.click(screen.getByRole("menuitem", { name: "Delete 2 workspaces..." }));
    const dialog = await screen.findByRole("dialog", { name: "Delete 2 workspaces?" });

    await waitFor(() => expect(dialog.textContent).toContain("remote workspaces were not checked"));
    await fireEvent.click(within(dialog).getByRole("button", { name: "Delete 2 workspaces" }));
    const secondDialog = await screen.findByRole("dialog", { name: "Delete 1 commit?" });
    mockDelete.mockResolvedValue({ response: { ok: true, status: 204 } });
    await fireEvent.click(within(secondDialog).getByRole("button", { name: "Delete workspaces and commits" }));

    await waitFor(() => expect(mockDelete).toHaveBeenCalledTimes(2));
    expect(mockDelete).toHaveBeenCalledWith(
      "/workspaces/{id}",
      expect.objectContaining({
        params: { path: { id: "ws-local" }, query: { discard_commits: true } },
      }),
    );
    expect(mockDelete).toHaveBeenCalledWith(
      "/fleet/hosts/{host_key}/workspaces/{id}",
      expect.objectContaining({
        params: { path: { host_key: "peer-a", id: "ws-remote" } },
      }),
    );
  });

  it("closes the bulk delete dialog while rows keep deleting in the background", async () => {
    mockGet.mockResolvedValue({ data: { workspaces: sortFixtures() } });
    const pending = new Map<string, () => void>();
    mockDelete.mockImplementation(
      (_path: string, options: { params: { path: { id: string } } }) =>
        new Promise((resolve) => {
          pending.set(options.params.path.id, () => resolve({ response: { ok: true, status: 204 } }));
        }),
    );
    render(WorkspaceListSidebar, { props: { selectedId: "ws-new" } });
    const row = async (title: string) =>
      (await screen.findByText(title, { selector: ".ws-name" })).closest<HTMLElement>(".ws-row")!;

    await fireEvent.click(await row("Oldest without activity"), { shiftKey: true });
    await fireEvent.contextMenu(await row("Oldest without activity"));
    await fireEvent.click(screen.getByRole("menuitem", { name: "Delete 2 workspaces..." }));
    const dialog = await screen.findByRole("dialog", { name: "Delete 2 workspaces?" });
    await fireEvent.click(within(dialog).getByRole("button", { name: "Delete 2 workspaces" }));

    await waitFor(() => expect(pending.size).toBe(2));
    expect(screen.queryByRole("dialog", { name: "Delete 2 workspaces?" })).toBeNull();
    expect(screen.getByText("Newest created", { selector: ".ws-name" })).toBeTruthy();
    expect(screen.getByText("Oldest without activity", { selector: ".ws-name" })).toBeTruthy();

    pending.get("ws-old")!();
    await waitFor(() => expect(screen.queryByText("Oldest without activity", { selector: ".ws-name" })).toBeNull());
    expect(screen.getByText("Newest created", { selector: ".ws-name" })).toBeTruthy();

    pending.get("ws-new")!();
    await waitFor(() => expect(screen.queryByText("Newest created", { selector: ".ws-name" })).toBeNull());
    expect(mockNavigate).toHaveBeenCalledWith("/workspaces");
  });

  it("starts more deletes while earlier ones run and keeps each row's own busy state and error", async () => {
    mockGet.mockResolvedValue({ data: { workspaces: sortFixtures() } });
    const pending = new Map<string, (status: number) => void>();
    mockDelete.mockImplementation(
      (_path: string, options: { params: { path: { id: string } } }) =>
        new Promise((resolve) => {
          pending.set(options.params.path.id, (status) =>
            resolve(
              status === 409
                ? { error: { detail: "workspace has uncommitted changes" }, response: new Response(null, { status }) }
                : { response: { ok: true, status } },
            ),
          );
        }),
    );
    render(WorkspaceListSidebar, { props: { selectedId: "ws-new" } });
    const row = async (title: string) =>
      (await screen.findByText(title, { selector: ".ws-name" })).closest<HTMLElement>(".ws-row")!;
    const deleteOne = async (title: string) => {
      await fireEvent.contextMenu(await row(title));
      await fireEvent.click(screen.getByRole("menuitem", { name: "Delete workspace..." }));
      const dialog = await screen.findByRole("dialog", { name: "Delete workspace?" });
      await fireEvent.click(within(dialog).getByRole("button", { name: "Delete workspace" }));
    };

    // The confirmation closes as soon as the delete starts, so the list stays usable.
    await deleteOne("Most recently active");
    await waitFor(() => expect([...pending.keys()]).toEqual(["ws-mid"]));
    expect(screen.queryByRole("dialog", { name: "Delete workspace?" })).toBeNull();

    await deleteOne("Oldest without activity");
    await waitFor(() => expect([...pending.keys()]).toEqual(["ws-mid", "ws-old"]));

    // A bulk delete skips the selected row that is already deleting.
    await fireEvent.click(await row("Oldest without activity"), { shiftKey: true });
    await fireEvent.contextMenu(await row("Oldest without activity"));
    await fireEvent.click(screen.getByRole("menuitem", { name: "Delete 1 of 2 workspaces..." }));
    const bulk = await screen.findByRole("dialog", { name: "Delete 1 workspaces?" });
    await fireEvent.click(within(bulk).getByRole("button", { name: "Delete 1 workspaces" }));
    await waitFor(() => expect([...pending.keys()]).toEqual(["ws-mid", "ws-old", "ws-new"]));
    expect(mockDelete).toHaveBeenCalledTimes(3);

    // A row being deleted still refuses a second action on itself.
    await fireEvent.contextMenu(await row("Most recently active"));
    expect(screen.getByRole("menuitem", { name: "Deleting..." }).getAttribute("aria-disabled")).toBe("true");
    expect(screen.getByRole("menuitem", { name: "Copy branch name" }).getAttribute("aria-disabled")).toBe("true");
    await fireEvent.keyDown(document.activeElement ?? document.body, { key: "Escape" });

    // Finishing the bulk delete leaves the single deletes busy.
    pending.get("ws-new")!(204);
    await waitFor(() => expect(screen.queryByText("Newest created", { selector: ".ws-name" })).toBeNull());
    expect(within(await row("Most recently active")).getByLabelText("Deleting workspace")).toBeTruthy();
    expect(within(await row("Oldest without activity")).getByLabelText("Deleting workspace")).toBeTruthy();

    pending.get("ws-old")!(409);
    await waitFor(() => {
      expect(getFlashes().map((flash) => flash.message)).toContainEqual(
        expect.stringContaining("Oldest without activity:"),
      );
    });
    expect(within(await row("Oldest without activity")).queryByLabelText("Deleting workspace")).toBeNull();
    expect(within(await row("Most recently active")).getByLabelText("Deleting workspace")).toBeTruthy();

    pending.get("ws-mid")!(204);
    await waitFor(() => expect(screen.queryByText("Most recently active", { selector: ".ws-name" })).toBeNull());
    expect(screen.getByText("Oldest without activity", { selector: ".ws-name" })).toBeTruthy();
  });

  it("offers force delete when a delete is refused for uncommitted changes", async () => {
    mockGet.mockResolvedValue({ data: { workspaces: sortFixtures() } });
    const pending = new Map<string, (status: number) => void>();
    mockDelete.mockImplementation(
      (_path: string, options: { params: { path: { id: string }; query?: { force?: boolean } } }) =>
        new Promise((resolve) => {
          const key = `${options.params.path.id}${options.params.query?.force === true ? ":force" : ""}`;
          pending.set(key, (status) =>
            resolve(
              status === 409
                ? {
                    error: {
                      type: "about:blank",
                      title: "Conflict",
                      status,
                      code: "worktreeDirty",
                      detail: "worktree has uncommitted changes: a.txt",
                    },
                    response: new Response(null, { status }),
                  }
                : { response: { ok: true, status } },
            ),
          );
        }),
    );
    render(WorkspaceListSidebar, { props: { selectedId: "ws-new" } });
    const row = async (title: string) => (await screen.findByText(title)).closest<HTMLElement>(".ws-row")!;
    const openDelete = async (title: string) => {
      await fireEvent.contextMenu(await row(title));
      await fireEvent.click(screen.getByRole("menuitem", { name: "Delete workspace..." }));
      return screen.findByRole("dialog", { name: "Delete workspace?" });
    };

    // A refusal that lands while another confirmation is open reports the error
    // and leaves that confirmation alone.
    const oldDialog = await openDelete("Oldest without activity");
    await fireEvent.click(within(oldDialog).getByRole("button", { name: "Delete workspace" }));
    await waitFor(() => expect([...pending.keys()]).toEqual(["ws-old"]));
    const newDialog = await openDelete("Newest created");
    pending.get("ws-old")!(409);
    await waitFor(() => {
      expect(getFlashes().map((flash) => flash.message)).toContainEqual(
        "kenn-io/kenn-forge #1 Oldest without activity: worktree has uncommitted changes: a.txt",
      );
    });
    expect(screen.queryByRole("dialog", { name: "Force delete workspace?" })).toBeNull();
    await fireEvent.click(within(newDialog).getByRole("button", { name: "Cancel" }));

    const midDialog = await openDelete("Most recently active");
    await fireEvent.click(within(midDialog).getByRole("button", { name: "Delete workspace" }));
    await waitFor(() => expect(pending.has("ws-mid")).toBe(true));
    pending.get("ws-mid")!(409);

    const forceDialog = await screen.findByRole("dialog", { name: "Force delete workspace?" });
    expect(forceDialog.textContent).toContain('Delete workspace "kenn-io/agentsview #2 Most recently active"?');
    expect(forceDialog.textContent).toContain("worktree has uncommitted changes: a.txt");
    const forceDelete = within(forceDialog).getByRole<HTMLButtonElement>("button", { name: "Force delete workspace" });
    await waitFor(() => expect(forceDelete.disabled).toBe(false));
    await fireEvent.click(forceDelete);
    await waitFor(() => expect(pending.has("ws-mid:force")).toBe(true));
    pending.get("ws-mid:force")!(204);
    await waitFor(() => expect(screen.queryByText("Most recently active")).toBeNull());
  });

  it("runs a quick action at once in one workspace and after confirmation in several", async () => {
    quickActions = [{ label: "Review", agent: "helper", prompt: "Review this change" }];
    mockGet.mockResolvedValue({ data: { workspaces: sortFixtures() } });
    mockPost.mockResolvedValue({
      data: {
        session: { key: "runtime-1", target_key: "helper" },
        initial_message: { state: "delivered", target_key: "helper", message_bytes: 18 },
      },
    });
    render(WorkspaceListSidebar, { props: { selectedId: "ws-new" } });
    const row = async (title: string) => (await screen.findByText(title)).closest<HTMLElement>(".ws-row")!;
    const handoffs = () =>
      mockPost.mock.calls
        .filter(([path]) => path === "/workspaces/{id}/runtime/agent-handoffs")
        .map(([, options]) => [options.params.path.id, options.body]);

    await fireEvent.contextMenu(await row("Most recently active"));
    await fireEvent.click(screen.getByRole("menuitem", { name: /^Review/ }));
    await waitFor(() =>
      expect(handoffs()).toEqual([["ws-mid", { target_key: "helper", message: "Review this change" }]]),
    );
    expect(screen.queryByRole("dialog")).toBeNull();

    mockPost.mockClear();
    await fireEvent.click(await row("Oldest without activity"), { shiftKey: true });
    await fireEvent.contextMenu(await row("Oldest without activity"));
    await fireEvent.click(screen.getByRole("menuitem", { name: /Review in 2 workspaces\.\.\./ }));
    const dialog = await screen.findByRole("dialog", { name: 'Run "Review" in 2 workspaces?' });
    expect(handoffs()).toEqual([]);
    await fireEvent.click(within(dialog).getByRole("button", { name: "Run in 2 workspaces" }));

    await waitFor(() =>
      expect(
        handoffs()
          .map(([id]) => id)
          .sort(),
      ).toEqual(["ws-new", "ws-old"]),
    );
    await waitFor(() =>
      expect(getFlashes().map((flash) => flash.message)).toContainEqual('Started "Review" in 2 workspaces.'),
    );
  });

  it("lists same-label quick actions by agent and runs the selected one", async () => {
    quickActions = [
      { label: "triage-pr", agent: "helper", prompt: "/triage-pr helper" },
      { label: "triage-pr", agent: "other", prompt: "/triage-pr other" },
      { label: "triage-pr", agent: "paused", prompt: "/triage-pr paused" },
    ];
    launchTargets = [
      ...helperTargets,
      { ...helperTargets[0]!, key: "paused", label: "Paused", available: false, disabled_reason: "disabled by config" },
    ];
    mockGet.mockResolvedValue({ data: { workspaces: sortFixtures() } });
    mockPost.mockResolvedValue({
      data: {
        session: { key: "runtime-1", target_key: "helper" },
        initial_message: { state: "delivered", target_key: "helper", message_bytes: 17 },
      },
    });
    render(WorkspaceListSidebar, { props: { selectedId: "ws-new" } });
    const row = (await screen.findByText("Most recently active")).closest<HTMLElement>(".ws-row")!;

    await fireEvent.contextMenu(row);
    const items = screen.getAllByRole("menuitem", { name: /^triage-pr/ });
    expect(items.map((item) => item.textContent?.replace(/\s+/g, " ").trim())).toEqual([
      "triage-pr Helper",
      'triage-pr Agent "other" is not configured',
      "triage-pr Paused · disabled by config",
    ]);
    expect(items[1]?.getAttribute("aria-disabled")).toBe("true");
    await fireEvent.click(items[0]!);
    await waitFor(() =>
      expect(mockPost).toHaveBeenCalledWith(
        "/workspaces/{id}/runtime/agent-handoffs",
        expect.objectContaining({
          params: { path: { id: "ws-mid" } },
          body: { target_key: "helper", message: "/triage-pr helper" },
        }),
      ),
    );
  });

  it("runs a quick action on another fleet member whose agent this machine lacks", async () => {
    quickActions = [{ label: "Triage", agent: "remote-only", prompt: "Triage this change" }];
    const [local] = sortFixtures();
    const remote = { ...local!, id: "ws-remote", mr_title: "Remote workspace", fleet_host_key: "peer-a" };
    mockGet.mockResolvedValue({
      data: {
        workspaces: [local, remote],
        hosts: [
          {
            configKey: "peer-a",
            kind: "remote",
            name: "peer-a",
            operationAvailability: { workspaceWrite: { available: true } },
          },
        ],
      },
    });
    mockPost.mockResolvedValue({
      data: {
        session: { key: "runtime-1", target_key: "remote-only" },
        initial_message: { state: "delivered", target_key: "remote-only", message_bytes: 18 },
      },
    });
    render(WorkspaceListSidebar, { props: { selectedId: "" } });

    await fireEvent.contextMenu((await screen.findByText("Newest created")).closest<HTMLElement>(".ws-row")!);
    expect(screen.getByRole("menuitem", { name: /^Triage/ }).getAttribute("aria-disabled")).toBe("true");
    await fireEvent.keyDown(document, { key: "Escape" });

    await fireEvent.contextMenu(screen.getByText("Remote workspace").closest<HTMLElement>(".ws-row")!);
    await fireEvent.click(screen.getByRole("menuitem", { name: /^Triage/ }));
    await waitFor(() =>
      expect(mockPost).toHaveBeenCalledWith(
        "/fleet/hosts/{host_key}/workspaces/{id}/runtime/agent-handoffs",
        expect.objectContaining({
          params: { path: { host_key: "peer-a", id: "ws-remote" } },
          body: { target_key: "remote-only", message: "Triage this change" },
        }),
      ),
    );
  });

  it("runs a remote-only quick action on the fleet rows of a mixed selection", async () => {
    quickActions = [{ label: "Triage", agent: "remote-only", prompt: "Triage this change" }];
    const [local] = sortFixtures();
    const remote = { ...local!, id: "ws-remote", mr_title: "Remote workspace", fleet_host_key: "peer-a" };
    mockGet.mockResolvedValue({
      data: {
        workspaces: [local, remote],
        hosts: [
          {
            configKey: "peer-a",
            kind: "remote",
            name: "peer-a",
            operationAvailability: { workspaceWrite: { available: true } },
          },
        ],
      },
    });
    mockPost.mockResolvedValue({
      data: {
        session: { key: "runtime-1", target_key: "remote-only" },
        initial_message: { state: "delivered", target_key: "remote-only", message_bytes: 18 },
      },
    });
    render(WorkspaceListSidebar, { props: { selectedId: "" } });

    await fireEvent.click((await screen.findByText("Newest created")).closest<HTMLElement>(".ws-row")!, {
      shiftKey: true,
    });
    await fireEvent.click(screen.getByText("Remote workspace").closest<HTMLElement>(".ws-row")!, { shiftKey: true });
    await fireEvent.contextMenu(screen.getByText("Remote workspace").closest<HTMLElement>(".ws-row")!);
    await fireEvent.click(screen.getByRole("menuitem", { name: /Triage in 1 of 2 workspaces\.\.\./ }));
    await waitFor(() =>
      expect(mockPost.mock.calls.filter(([path]) => String(path).endsWith("/runtime/agent-handoffs"))).toEqual([
        [
          "/fleet/hosts/{host_key}/workspaces/{id}/runtime/agent-handoffs",
          expect.objectContaining({ params: { path: { host_key: "peer-a", id: "ws-remote" } } }),
        ],
      ]),
    );
  });

  describe("with a T3 Code quick action", () => {
    function renderLocalAndRemote(t3code: { available: boolean; disabled_reason?: string } = { available: true }) {
      launchTargets = [
        ...helperTargets,
        { key: "t3code", label: "T3 Code", kind: "t3code", source: "builtin", ...t3code },
      ];
      quickActions = [{ label: "Chat", agent: "t3code", prompt: "Summarize this change" }];
      const [local] = sortFixtures();
      const remote = { ...local!, id: "ws-remote", mr_title: "Remote workspace", fleet_host_key: "peer-a" };
      mockGet.mockResolvedValue({
        data: {
          workspaces: [local, remote],
          hosts: [
            {
              configKey: "peer-a",
              kind: "remote",
              name: "peer-a",
              operationAvailability: { workspaceWrite: { available: true } },
            },
          ],
        },
      });
      mockPost.mockResolvedValue({
        data: {
          session: { key: "runtime-1", target_key: "t3code" },
          initial_message: { state: "delivered", target_key: "t3code", message_bytes: 21 },
        },
      });
      render(WorkspaceListSidebar, { props: { selectedId: "" } });
      return local!;
    }

    it("leaves a workspace on another fleet member to that member", async () => {
      // This machine's T3 Code is down, but the other member checks its own
      // agents and refuses T3 Code itself.
      renderLocalAndRemote({ available: false, disabled_reason: "T3 Code server is not running" });
      await fireEvent.contextMenu((await screen.findByText("Remote workspace")).closest<HTMLElement>(".ws-row")!);
      const chat = screen.getByRole("menuitem", { name: /^Chat/ });
      expect(chat.getAttribute("aria-disabled")).not.toBe("true");
      expect(chat.textContent).not.toContain("server is not running");
    });
  });

  it("pulls every selected workspace and reports up-to-date and skipped ones", async () => {
    mockGet.mockResolvedValue({ data: { workspaces: sortFixtures() } });
    const conflict = (problem: Record<string, unknown>) => ({
      error: { type: "about:blank", title: "Conflict", status: 409, ...problem },
      response: new Response(null, { status: 409 }),
    });
    mockPost.mockImplementation((path: string, options: { params: { path: { id: string } } }) => {
      if (path !== "/workspaces/{id}/pull") return Promise.resolve({ data: {}, response: { ok: true, status: 200 } });
      switch (options.params.path.id) {
        case "ws-old":
          return Promise.resolve(
            conflict({
              code: "conflict",
              detail: "worktree branch is already in sync",
              details: { reason: "in_sync" },
            }),
          );
        case "ws-mid":
          return Promise.resolve(
            conflict({ code: "worktreeDirty", detail: "worktree has uncommitted changes: a.txt" }),
          );
        default:
          return Promise.resolve({ data: {}, response: { ok: true, status: 200 } });
      }
    });
    const { container } = render(WorkspaceListSidebar, { props: { selectedId: "ws-new" } });
    const row = async (title: string) => (await screen.findByText(title)).closest<HTMLElement>(".ws-row")!;

    await fireEvent.click(await row("Most recently active"), { shiftKey: true });
    await fireEvent.contextMenu(await row("Most recently active"));
    await fireEvent.click(screen.getByRole("menuitem", { name: "Pull remote changes in 3 workspaces" }));

    await waitFor(() =>
      expect(getFlashes().map((flash) => flash.message)).toContainEqual(
        "Pulled 1 of 3 workspaces; 1 already up to date. 1 skipped: kenn-io/agentsview #2 Most recently active: has uncommitted changes.",
      ),
    );
    expect(
      mockPost.mock.calls
        .filter(([path]) => path === "/workspaces/{id}/pull")
        .map(([, options]) => options.params.path.id)
        .sort(),
    ).toEqual(["ws-mid", "ws-new", "ws-old"]);
    expect(container.querySelectorAll(".ws-row.multi-selected")).toHaveLength(0);
  });

  it("stops every session in the selected workspaces without deleting them", async () => {
    const runtimeSessions: Record<string, string[]> = { "ws-new": ["agent-1", "chat-1"], "ws-old": ["shell-1"] };
    mockGet.mockImplementation((path: string, options?: { params?: { path?: { id?: string } } }) => {
      if (path === "/workspaces/{id}/runtime") {
        const keys = runtimeSessions[options?.params?.path?.id ?? ""] ?? [];
        return Promise.resolve({
          data: {
            launch_targets: [],
            sessions: keys.map((key) => ({
              key,
              kind: "agent",
              label: key,
              target_key: "helper",
              workspace_id: options?.params?.path?.id,
              status: "running",
              display_region: "workflow",
              created_at: "2026-05-12T12:00:00Z",
            })),
          },
        });
      }
      return Promise.resolve({ data: { workspaces: sortFixtures() } });
    });
    mockDelete.mockResolvedValue({ response: { ok: true, status: 204 } });
    render(WorkspaceListSidebar, { props: { selectedId: "ws-new" } });
    const row = async (title: string) =>
      (await screen.findByText(title, { selector: ".ws-name" })).closest<HTMLElement>(".ws-row")!;

    await fireEvent.click(await row("Oldest without activity"), { shiftKey: true });
    await fireEvent.contextMenu(await row("Oldest without activity"));
    await fireEvent.click(screen.getByRole("menuitem", { name: "Stop sessions in 2 workspaces..." }));
    const dialog = await screen.findByRole("dialog", { name: "Stop sessions in 2 workspaces?" });
    expect(dialog.textContent).toContain(
      'Stop every session in "kenn-io/kenn-forge #3 Newest created", "kenn-io/kenn-forge #1 Oldest without activity"?',
    );
    expect(mockDelete).not.toHaveBeenCalled();
    await fireEvent.click(within(dialog).getByRole("button", { name: "Stop sessions in 2 workspaces" }));

    await waitFor(() =>
      expect(getFlashes().map((flash) => flash.message)).toContainEqual("Stopped 3 sessions in 2 workspaces."),
    );
    expect(
      mockDelete.mock.calls
        .map(([path, options]) => [path, options.params.path.id, options.params.path.session_key])
        .sort(),
    ).toEqual([
      ["/workspaces/{id}/runtime/sessions/{session_key}", "ws-new", "agent-1"],
      ["/workspaces/{id}/runtime/sessions/{session_key}", "ws-new", "chat-1"],
      ["/workspaces/{id}/runtime/sessions/{session_key}", "ws-old", "shell-1"],
    ]);
    expect(screen.getByText("Newest created", { selector: ".ws-name" })).toBeTruthy();
    expect(screen.getByText("Oldest without activity", { selector: ".ws-name" })).toBeTruthy();
    expect(mockNavigate).not.toHaveBeenCalled();
  });

  it("toggles rows with Cmd/Ctrl-click without opening them", async () => {
    mockGet.mockResolvedValue({ data: { workspaces: sortFixtures() } });
    const { container } = render(WorkspaceListSidebar, { props: { selectedId: "" } });
    const row = async (title: string) => (await screen.findByText(title)).closest<HTMLElement>(".ws-row")!;
    const selectedTitles = () =>
      Array.from(container.querySelectorAll(".ws-row.multi-selected .ws-name")).map((el) => el.textContent?.trim());

    await fireEvent.click(await row("Newest created"), { ctrlKey: true });
    await fireEvent.click(await row("Most recently active"), { metaKey: true });
    expect(selectedTitles()).toEqual(["Newest created", "Most recently active"]);
    await fireEvent.click(await row("Newest created"), { ctrlKey: true });
    expect(selectedTitles()).toEqual(["Most recently active"]);
    expect(mockNavigate).not.toHaveBeenCalled();

    await fireEvent.keyDown(await row("Most recently active"), { key: "Escape" });
    expect(selectedTitles()).toEqual([]);

    await fireEvent.click(await row("Newest created"), { ctrlKey: true });
    await fireEvent.click(await row("Oldest without activity"), { ctrlKey: true });
    await fireEvent.click(await row("Most recently active"));
    expect(selectedTitles()).toEqual([]);
    expect(mockNavigate).toHaveBeenCalledWith("/terminal/ws-mid");
  });

  it("selects every on-screen row with Cmd/Ctrl+A outside the search field", async () => {
    mockGet.mockResolvedValue({ data: { workspaces: sortFixtures() } });
    const { container } = render(WorkspaceListSidebar, { props: { selectedId: "" } });
    const row = async (title: string) => (await screen.findByText(title)).closest<HTMLElement>(".ws-row")!;
    const selectedTitles = () =>
      Array.from(container.querySelectorAll(".ws-row.multi-selected .ws-name")).map((el) => el.textContent?.trim());
    await row("Newest created");

    const search = container.querySelector<HTMLInputElement>(".workspace-list-sidebar input")!;
    expect(await fireEvent.keyDown(search, { key: "a", metaKey: true })).toBe(true);
    expect(selectedTitles()).toEqual([]);

    expect(await fireEvent.keyDown(await row("Most recently active"), { key: "a", ctrlKey: true })).toBe(false);
    expect(selectedTitles()).toEqual(
      Array.from(container.querySelectorAll(".ws-row .ws-name")).map((el) => el.textContent?.trim()),
    );
    expect(selectedTitles()).toHaveLength(3);
    expect(mockNavigate).not.toHaveBeenCalled();

    await fireEvent.contextMenu(await row("Most recently active"));
    expect(screen.getByRole("menuitem", { name: "Delete 3 workspaces..." })).toBeTruthy();
  });

  it("acts on a single row when right-clicking outside the selection", async () => {
    mockGet.mockResolvedValue({ data: { workspaces: sortFixtures() } });
    const { container } = render(WorkspaceListSidebar, { props: { selectedId: "" } });
    const row = async (title: string) => (await screen.findByText(title)).closest<HTMLElement>(".ws-row")!;

    await fireEvent.click(await row("Newest created"), { ctrlKey: true });
    await fireEvent.click(await row("Oldest without activity"), { ctrlKey: true });
    await fireEvent.contextMenu(await row("Most recently active"));

    expect(screen.getByRole("menuitem", { name: "Delete workspace..." })).toBeTruthy();
    expect(screen.queryByRole("menuitem", { name: /Delete \d+ workspaces/ })).toBeNull();
    expect(container.querySelectorAll(".ws-row.multi-selected")).toHaveLength(0);
  });

  it("omits local filesystem actions and offers force-delete recovery for remote workspaces", async () => {
    mockGet.mockImplementation((path: string) => {
      if (path === "/snapshot") {
        return Promise.resolve({
          data: {
            hosts: [
              {
                configKey: "hub",
                diagnostics: [],
                id: "hub",
                kind: "self",
                name: "hub",
                operationAvailability: {},
                platform: "darwin",
                preferredTransport: "local",
                reachable: true,
                tmuxSessions: [],
              },
              {
                configKey: "epyc",
                diagnostics: [],
                id: "epyc",
                kind: "remote",
                name: "epyc",
                operationAvailability: {
                  workspaceRead: { available: true },
                  workspaceWrite: { available: true },
                  terminalAttach: { available: true },
                },
                platform: "linux",
                preferredTransport: "http",
                reachable: true,
                tmuxSessions: [],
              },
            ],
            workspaces: [
              {
                ...workspaceFixture({
                  id: "ws-remote",
                  provider: "github",
                  platformHost: "github.com",
                  owner: "remote",
                  name: "service",
                  number: 12,
                  title: "Remote workspace",
                  status: "deletion_failed",
                  errorMessage: "workspace has uncommitted changes: notes.txt",
                }),
                fleet_host_key: "epyc",
                fleet_host_name: "epyc",
              },
            ],
          },
        });
      }
      return Promise.resolve({ data: {} });
    });
    mockDelete.mockResolvedValue({
      data: undefined,
      error: undefined,
      response: { ok: true, status: 204 },
    });

    const { container } = render(WorkspaceListSidebar, {
      props: { selectedId: "ws-remote", selectedHostKey: "epyc" },
    });
    await screen.findByText("Remote workspace");

    await fireEvent.contextMenu(container.querySelector(".ws-row")!);

    expect(screen.getByRole("menu", { name: "Workspace actions" })).toBeTruthy();
    expect(screen.queryByRole("menuitem", { name: "Copy worktree path" })).toBeNull();
    expect(screen.queryByRole("menuitem", { name: "Reveal in Finder" })).toBeNull();
    expect(screen.getByRole("menuitem", { name: "Refresh git status" })).toBeTruthy();
    await fireEvent.click(screen.getByRole("menuitem", { name: "Force delete workspace..." }));

    const dialog = await screen.findByRole("dialog", { name: "Force delete workspace?" });
    await fireEvent.click(within(dialog).getByRole("button", { name: "Force delete workspace" }));

    await waitFor(() => {
      expect(mockDelete).toHaveBeenCalledWith("/fleet/hosts/{host_key}/workspaces/{id}", {
        params: {
          path: { host_key: "epyc", id: "ws-remote" },
          query: { force: true },
        },
        signal: expect.any(AbortSignal),
      });
    });
  });

  it("does not show push or pull commands for diverged workspace branches", async () => {
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          workspaceFixture({
            id: "ws-diverged",
            provider: "github",
            platformHost: "github.com",
            owner: "kenn-io",
            name: "kenn-forge",
            number: 9,
            title: "Diverged workspace",
            commitsAhead: 1,
            commitsBehind: 2,
          }),
        ],
      },
    });

    const { container } = render(WorkspaceListSidebar, {
      props: { selectedId: "ws-diverged" },
    });
    await screen.findByText("Diverged workspace");

    await fireEvent.contextMenu(container.querySelector(".ws-row")!);

    expect(screen.queryByRole("menuitem", { name: "Push branch" })).toBeNull();
    expect(screen.queryByRole("menuitem", { name: "Pull remote changes" })).toBeNull();
    expect(screen.getByRole("menuitem", { name: "Refresh git status" })).toBeTruthy();
  });

  function adHocWorkspaceFixture(overrides: Partial<WorkspaceFixtureOptions> = {}) {
    return workspaceFixture({
      id: "ws-adhoc",
      provider: "github",
      platformHost: "github.com",
      owner: "kenn-io",
      name: "kenn-forge",
      number: 0,
      branch: "spike/rate-limits",
      itemType: "adhoc",
      itemKey: "adhoc:spike/rate-limits",
      ...overrides,
    });
  }

  it("labels an ad-hoc workspace by branch and shows no item bubble", async () => {
    mockGet.mockResolvedValue({
      data: { workspaces: [adHocWorkspaceFixture({ worktreeDirty: true })] },
    });

    const { container } = render(WorkspaceListSidebar, {
      props: { selectedId: "ws-adhoc" },
    });
    await waitFor(() => expect(rowTitles(container)).toEqual(["spike/rate-limits"]));

    // No provider item and no Kata task: there is nothing for a bubble to
    // open, and the row must never advertise #0.
    expect(container.querySelector(".item-bubble")).toBeNull();
    expect(container.querySelector(".ws-row-aside > .item-bubble-slot")).toBeTruthy();
    expect(container.querySelector(".ws-row-aside > .item-bubble-slot")?.nextElementSibling).toBeNull();
    expect(container.querySelector(".ws-row-meta > .branch-chip + .worktree-dirty")).toBeTruthy();
    expect(container.textContent).not.toContain("#0");
  });

  it("shows the pull request detected for an ad-hoc workspace", async () => {
    // A workspace created directly gains a PR once its branch is pushed and
    // the backend links it. The detail pane already resolves that PR, so the
    // row must advertise it instead of staying permanently bubble-less.
    mockGet.mockResolvedValue({
      data: {
        workspaces: [adHocWorkspaceFixture({ associatedPRNumber: 840 })],
      },
    });
    const onOpenItemSidebar = vi.fn();

    const { container } = render(WorkspaceListSidebar, {
      props: { selectedId: "ws-adhoc", onOpenItemSidebar },
    });
    await waitFor(() => expect(rowTitles(container)).toEqual(["spike/rate-limits"]));

    const bubble = container.querySelector(".item-bubble");
    expect(bubble).not.toBeNull();
    expect(bubble!.textContent?.trim()).toBe("#840");
    expect(bubble!.getAttribute("title")).toBe("Open PR #840");

    await fireEvent.click(bubble!);
    expect(onOpenItemSidebar).toHaveBeenCalledWith("ws-adhoc", "pr", undefined);
  });

  it("hides actions for a removed workspace source item", async () => {
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          workspaceFixture({
            id: "ws-removed",
            provider: "github",
            platformHost: "github.com",
            owner: "acme",
            name: "widgets",
            number: 840,
            sourceItemVisible: false,
          }),
        ],
      },
    });

    const { container } = render(WorkspaceListSidebar, {
      props: { selectedId: "ws-removed" },
    });
    await waitFor(() => expect(rowTitles(container)).toEqual(["PR 840"]));

    expect(container.querySelector(".item-bubble")).toBeNull();
    await fireEvent.contextMenu(container.querySelector(".ws-row")!);
    expect(screen.queryByRole("menuitem", { name: "Open item on GitHub" })).toBeNull();
    expect(screen.queryByRole("menuitem", { name: "Copy item URL" })).toBeNull();
  });

  it("offers provider item actions for an ad-hoc workspace with a detected PR", async () => {
    mockGet.mockResolvedValue({
      data: {
        workspaces: [adHocWorkspaceFixture({ associatedPRNumber: 840 })],
      },
    });

    const { container } = render(WorkspaceListSidebar, {
      props: { selectedId: "ws-adhoc" },
    });
    await waitFor(() => expect(rowTitles(container)).toEqual(["spike/rate-limits"]));

    await fireEvent.contextMenu(container.querySelector(".ws-row")!);
    await fireEvent.click(screen.getByRole("menuitem", { name: "Copy item URL" }));

    expect(navigator.clipboard.writeText).toHaveBeenCalledWith("https://github.com/kenn-io/kenn-forge/pull/840");
  });

  it("finds an ad-hoc workspace by its detected PR number", async () => {
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          adHocWorkspaceFixture({ associatedPRNumber: 840 }),
          workspaceFixture({
            id: "ws-pr",
            provider: "github",
            platformHost: "github.com",
            owner: "kenn-io",
            name: "kenn-forge",
            number: 4,
            title: "Some pull request",
          }),
        ],
      },
    });

    const { container } = render(WorkspaceListSidebar, {
      props: { selectedId: "ws-adhoc" },
    });
    await screen.findByText("Some pull request");

    await fireEvent.input(screen.getByLabelText("Filter workspaces"), {
      target: { value: "#840" },
    });

    await waitFor(() => expect(rowTitles(container)).toEqual(["spike/rate-limits"]));
  });

  it("finds an ad-hoc workspace by branch", async () => {
    mockGet.mockResolvedValue({
      data: {
        workspaces: [
          adHocWorkspaceFixture(),
          workspaceFixture({
            id: "ws-pr",
            provider: "github",
            platformHost: "github.com",
            owner: "kenn-io",
            name: "kenn-forge",
            number: 4,
            title: "Some pull request",
          }),
        ],
      },
    });

    const { container } = render(WorkspaceListSidebar, {
      props: { selectedId: "ws-adhoc" },
    });
    await screen.findByText("Some pull request");

    await fireEvent.input(screen.getByLabelText("Filter workspaces"), {
      target: { value: "rate-limits" },
    });

    await waitFor(() => expect(rowTitles(container)).toEqual(["spike/rate-limits"]));

    cleanup();
    const reloaded = render(WorkspaceListSidebar, { props: { selectedId: "ws-adhoc" } });
    await waitFor(() => expect(rowTitles(reloaded.container)).toEqual(["spike/rate-limits"]));
    expect((screen.getByLabelText("Filter workspaces") as HTMLInputElement).value).toBe("rate-limits");

    await fireEvent.click(screen.getByRole("button", { name: "Clear search" }));
    await waitFor(() => expect(rowTitles(reloaded.container)).toEqual(["spike/rate-limits", "Some pull request"]));
  });

  it("opens the new-workspace dialog seeded with the selected workspace repo", async () => {
    mockGet.mockResolvedValue({
      data: { workspaces: [adHocWorkspaceFixture()] },
    });

    const { container } = render(WorkspaceListSidebar, { props: { selectedId: "ws-adhoc" } });
    await waitFor(() => expect(rowTitles(container)).toEqual(["spike/rate-limits"]));
    expect(isNewWorkspaceDialogOpen()).toBe(false);

    await fireEvent.click(screen.getByRole("button", { name: "New workspace" }));

    expect(isNewWorkspaceDialogOpen()).toBe(true);
    expect(getNewWorkspaceSeedRepo()).toEqual({
      provider: "github",
      platformHost: "github.com",
      owner: "kenn-io",
      name: "kenn-forge",
    });
  });
});
