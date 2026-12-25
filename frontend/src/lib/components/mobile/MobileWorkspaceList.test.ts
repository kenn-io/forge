import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { Effect } from "effect";
import type { WorkspaceEventsNotification } from "../../stores/events.svelte.js";
import { createDetailStore } from "../../stores/detail.svelte.js";
import { clearGitHubTeamMembersCache } from "../../stores/github-team-members.svelte.js";
import { createPinnedQueryFiltersStore } from "../../stores/pinned-query-filters.svelte.js";
import { readSearchFilter } from "../../stores/search-filter.js";
import { createSettingsStore } from "../../stores/settings.svelte.js";
import { makeTestAppRuntime } from "../../testing/effect-layers.js";
import { getTopFrame, resetModalStack } from "../../stores/keyboard/modal-stack.svelte.js";
import { isNewWorkspaceDialogOpen, resetNewWorkspaceDialogState } from "../../stores/new-workspace.svelte.js";
import * as workspaceHost from "../../stores/workspace-host.svelte.js";
import { getFlashes } from "../../stores/flash.svelte.js";
import MobileWorkspaceList from "./MobileWorkspaceListTestHarness.svelte";

const mockGet = vi.fn();
const mockPost = vi.fn();
const mockPut = vi.fn();
const mockDelete = vi.fn();
let workspaceEventListener: ((event: WorkspaceEventsNotification) => void) | null = null;
const events = {
  subscribeWorkspaceEvents(listener: (event: WorkspaceEventsNotification) => void) {
    workspaceEventListener = listener;
    return () => {
      workspaceEventListener = null;
    };
  },
};
let detailStore: Pick<ReturnType<typeof createDetailStore>, "isPullMerging">;
let settingsStore: ReturnType<typeof createSettingsStore>;
let pinnedFiltersStore: ReturnType<typeof createPinnedQueryFiltersStore>;

vi.mock("../../context.js", () => ({
  getStores: () => ({ events, detail: detailStore, settings: settingsStore, pinnedFilters: pinnedFiltersStore }),
}));

vi.mock("../../app/runtime.js", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../app/runtime.js")>();
  const { makeGeneratedClientFromRouteMocks } = await import("../../testing/test/route-mock-client.js");
  const client = {
    DELETE: (...args: unknown[]) => mockDelete(...args),
    GET: (...args: unknown[]) => mockGet(...args),
    POST: (...args: unknown[]) => mockPost(...args),
    PUT: (...args: unknown[]) => mockPut(...args),
  };
  return { ...actual, makeAppRuntime: () => actual.makeAppRuntime(makeGeneratedClientFromRouteMocks(client)) };
});

const fixture = {
  id: "ws-1",
  created_at: "2026-08-11T12:00:00Z",
  git_head_ref: "feature/mobile-workspaces",
  item_number: 42,
  item_type: "pull_request",
  source_item_visible: true,
  platform_host: "github.com",
  repo_name: "widgets",
  repo_owner: "acme",
  status: "ready",
  tmux_activity_source: "unknown",
  tmux_last_output_at: null,
  tmux_working: false,
  worktree_path: "/tmp/ws-1",
  mr_title: "Build mobile workspaces",
  mr_state: "open",
  mr_additions: 120,
  mr_deletions: 12,
  repo: {
    provider: "github",
    platform_host: "github.com",
    owner: "acme",
    name: "widgets",
    repo_path: "acme/widgets",
  },
};

describe("MobileWorkspaceList", () => {
  beforeEach(() => {
    mockGet.mockReset();
    mockPost.mockReset();
    mockPut.mockReset();
    mockDelete.mockReset();
    workspaceEventListener = null;
    detailStore = { isPullMerging: () => false };
    settingsStore = createSettingsStore();
    pinnedFiltersStore = createPinnedQueryFiltersStore();
    localStorage.clear();
    clearGitHubTeamMembersCache();
    resetModalStack();
    resetNewWorkspaceDialogState();
    mockGet.mockImplementation((path: string) => {
      if (path === "/snapshot") {
        return Promise.resolve({ data: { hosts: [], workspaces: [fixture] } });
      }
      return Promise.resolve({ data: {} });
    });
  });

  afterEach(() => {
    cleanup();
    clearGitHubTeamMembersCache();
    resetModalStack();
  });

  it.each([
    ["private", true, 1],
    ["public", false, 0],
    ["unknown", undefined, 0],
  ])("marks a %s repository only when the provider reported it private", async (_label, reported, locks) => {
    mockGet.mockImplementation((path: string) => {
      if (path === "/snapshot") {
        const workspace = {
          ...fixture,
          repo: { ...fixture.repo, ...(reported === undefined ? {} : { private: reported }) },
        };
        return Promise.resolve({ data: { hosts: [], workspaces: [workspace] } });
      }
      return Promise.resolve({ data: {} });
    });
    render(MobileWorkspaceList, { props: { onOpen: vi.fn(), onOpenItem: vi.fn() } });
    await screen.findByText("Build mobile workspaces");

    expect(screen.queryAllByRole("img", { name: "Private repository" })).toHaveLength(locks);
  });

  it("filters rows, persists the search across remounts, and opens the selected workspace", async () => {
    const onOpen = vi.fn();
    render(MobileWorkspaceList, { props: { onOpen, onOpenItem: vi.fn() } });
    await screen.findByText("Build mobile workspaces");

    await fireEvent.input(screen.getByRole("searchbox", { name: "Filter workspaces" }), {
      target: { value: "unrelated" },
    });
    expect(screen.queryByText("Build mobile workspaces")).toBeNull();

    cleanup();
    render(MobileWorkspaceList, { props: { onOpen, onOpenItem: vi.fn() } });
    await waitFor(() => expect(screen.queryByText("Loading workspaces…")).toBeNull());
    expect((screen.getByRole("searchbox", { name: "Filter workspaces" }) as HTMLInputElement).value).toBe("unrelated");
    expect(screen.queryByText("Build mobile workspaces")).toBeNull();

    await fireEvent.input(screen.getByRole("searchbox", { name: "Filter workspaces" }), {
      target: { value: "mobile" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Open workspace Build mobile workspaces" }));
    expect(onOpen).toHaveBeenCalledWith("ws-1", undefined);
  });

  it("tells same-named local repositories apart by path, also while a search leaves one", async () => {
    const local = {
      ...fixture,
      item_type: "adhoc",
      item_number: 0,
      mr_title: undefined,
      git_head_ref: "redesign",
      platform_host: "",
      repo_owner: "",
      repo_name: "site",
      repo: undefined,
    };
    const workspaces = [
      { ...local, id: "ws-business", project_id: "business", project_path: "/business/site" },
      { ...local, id: "ws-personal", project_id: "personal", project_path: "/personal/site" },
      { ...local, id: "ws-notes", project_id: "notes", project_path: "/personal/notes", repo_name: "notes" },
    ];
    mockGet.mockResolvedValue({ data: { hosts: [], workspaces } });
    render(MobileWorkspaceList, { props: { onOpen: vi.fn(), onOpenItem: vi.fn() } });

    const heading = (name: string) => screen.findByRole("heading", { name: new RegExp(`^${name}\\s*1$`) });
    expect(await heading("site · /business/site")).toBeTruthy();
    expect(await heading("site · /personal/site")).toBeTruthy();
    expect(await heading("notes")).toBeTruthy();

    // The path also names the repository in lists without headings.
    await fireEvent.click(screen.getByRole("button", { name: "Workspace filters" }));
    await fireEvent.click(screen.getByRole("radio", { name: /Created/ }));
    await fireEvent.click(screen.getByRole("button", { name: "Close filters" }));
    expect(screen.queryByRole("heading", { name: /site/ })).toBeNull();
    expect(screen.getByText("site · /business/site")).toBeTruthy();
    expect(screen.getByText("notes")).toBeTruthy();
    expect(screen.getByRole("button", { name: /^Open workspace .*, site · \/personal\/site$/ })).toBeTruthy();

    await fireEvent.input(screen.getByRole("searchbox", { name: "Filter workspaces" }), {
      target: { value: "/personal/site" },
    });
    expect(screen.getByText("site · /personal/site")).toBeTruthy();
    expect(screen.queryByText("site · /business/site")).toBeNull();
  });

  it("adds the machine when two of them hold the same local path", async () => {
    const local = {
      ...fixture,
      item_type: "adhoc",
      item_number: 0,
      platform_host: "",
      repo_owner: "",
      repo_name: "site",
      repo: undefined,
      project_path: "/work/site",
    };
    const workspaces = [
      { ...local, id: "ws-self", project_id: "p1" },
      { ...local, id: "ws-builder", project_id: "p2", fleet_host_key: "builder", fleet_host_name: "Builder" },
      { ...local, id: "ws-spare", project_id: "p3", fleet_host_key: "spare" },
      { ...local, id: "ws-other", project_id: "p4", project_path: "/other/site" },
    ];
    mockGet.mockResolvedValue({ data: { hosts: [], workspaces } });
    render(MobileWorkspaceList, { props: { onOpen: vi.fn(), onOpenItem: vi.fn() } });

    for (const name of [
      "site · /work/site · This machine",
      "site · /work/site · Builder",
      "site · /work/site · spare",
      "site · /other/site",
    ]) {
      expect(await screen.findByRole("heading", { name: new RegExp(`^${name}\\s*1$`) })).toBeTruthy();
    }
  });

  it("filters workspace rows by author and clears the selection", async () => {
    mockGet.mockResolvedValue({
      data: {
        hosts: [],
        workspaces: [
          { ...fixture, item_author: "alice" },
          { ...fixture, id: "ws-2", item_number: 43, item_author: "bob", mr_title: "Repair widget" },
        ],
      },
    });
    render(MobileWorkspaceList, { props: { onOpen: vi.fn(), onOpenItem: vi.fn() } });
    await screen.findByText("Repair widget");
    await fireEvent.click(screen.getByRole("button", { name: "Workspace filters" }));
    await fireEvent.click(screen.getByRole("button", { name: "Filter authors: Anyone" }));
    await fireEvent.mouseDown(screen.getByRole("option", { name: "alice" }));
    expect(screen.queryByText("Repair widget")).toBeNull();
    expect(screen.getByText("Build mobile workspaces")).toBeTruthy();
    mockGet.mockResolvedValue({
      data: {
        hosts: [],
        workspaces: [{ ...fixture, id: "ws-2", item_number: 43, item_author: "bob", mr_title: "Repair widget" }],
      },
    });
    await waitFor(() => expect(workspaceEventListener).not.toBeNull());
    workspaceEventListener?.({ type: "workspace_status", payload: { id: fixture.id, status: "ready" } });
    await screen.findByText("No matching workspaces");
    await fireEvent.click(screen.getByRole("button", { name: "Filter authors: alice" }));
    await fireEvent.mouseDown(screen.getByRole("option", { name: "Anyone" }));
    expect(screen.getByText("Repair widget")).toBeTruthy();
  });

  it("shows a pending merge only on workspaces linked to the verified repository", async () => {
    const merge = Promise.withResolvers<{ data: { merged: boolean } }>();
    const ref = {
      provider: "github",
      platformHost: "github.com",
      repositoryKey: { kind: "id" as const, id: 7101 },
      owner: "acme",
      name: "renamed-widgets",
      repoPath: "acme/renamed-widgets",
    };
    const runtime = makeTestAppRuntime({
      GET: vi.fn(async () => ({
        data: {
          repo_owner: "acme",
          repo_name: "renamed-widgets",
          repo: {
            ...fixture.repo,
            name: "renamed-widgets",
            repo_path: "acme/renamed-widgets",
            platform_repo_id: 7101,
          },
          merge_request: { Number: 42 },
          events: [],
        },
      })),
      POST: vi.fn(() => merge.promise),
    });
    const store = createDetailStore({ runtime });
    detailStore = store;
    const linked = { ...fixture, repo: { ...fixture.repo, platform_repo_id: 7101 } };
    mockGet.mockResolvedValue({
      data: {
        hosts: [],
        workspaces: [
          linked,
          {
            ...linked,
            id: "ws-associated",
            item_type: "adhoc",
            item_number: 0,
            associated_pr_number: 42,
            mr_title: "Associated pull request",
          },
          {
            ...linked,
            id: "ws-replacement",
            mr_title: "Replacement repository",
            repo: { ...linked.repo, platform_repo_id: 7999 },
          },
          { ...fixture, id: "ws-unverified", mr_title: "Unverified repository" },
        ],
      },
    });
    const onOpen = vi.fn();
    try {
      store.loadDetail("acme", "renamed-widgets", 42, { ...ref, sync: false });
      await waitFor(() => expect(store.isDetailLoading()).toBe(false));
      render(MobileWorkspaceList, { props: { onOpen, onOpenItem: vi.fn() } });
      await screen.findByText("Build mobile workspaces");
      store.mergePull(ref, 42, { method: "squash", commit_title: "Merge", commit_message: "" }, false);

      const row = await screen.findByRole("button", { name: "Open workspace Build mobile workspaces, merging" });
      expect(within(row).getByText("Merging")).toBeTruthy();
      expect(
        within(screen.getByRole("button", { name: /Open workspace Associated pull request, merging/ })).getByText(
          "Merging",
        ),
      ).toBeTruthy();
      expect(
        within(screen.getByRole("button", { name: "Open workspace Replacement repository" })).queryByText("Merging"),
      ).toBeNull();
      expect(
        within(screen.getByRole("button", { name: "Open workspace Unverified repository" })).queryByText("Merging"),
      ).toBeNull();
      await fireEvent.click(row);
      expect(onOpen).toHaveBeenCalledWith("ws-1", undefined);

      merge.resolve({ data: { merged: true } });
      await waitFor(() => expect(screen.queryByText("Merging")).toBeNull());
      expect(screen.getByRole("button", { name: "Open workspace Build mobile workspaces" })).toBeTruthy();
    } finally {
      cleanup();
      await Effect.runPromise(runtime.disposeEffect);
    }
  });

  it.each([undefined, "peer-a", "devbox:compute-a"])("offers Reveal only for supported hosts (%s)", async (hostKey) => {
    mockGet.mockImplementation((path: string) =>
      Promise.resolve({
        data: path === "/snapshot" ? { hosts: [], workspaces: [{ ...fixture, fleet_host_key: hostKey }] } : {},
      }),
    );
    render(MobileWorkspaceList, { props: { onOpen: vi.fn(), onOpenItem: vi.fn() } });
    await screen.findByText("Build mobile workspaces");
    await fireEvent.click(screen.getByRole("button", { name: "Workspace actions for Build mobile workspaces" }));
    const actions = within(await screen.findByRole("dialog", { name: "Workspace actions" }));
    expect(Boolean(actions.queryByRole("button", { name: "Reveal worktree" }))).toBe(!hostKey?.startsWith("devbox:"));
    expect(actions.getByRole("button", { name: "Copy worktree path" })).toBeTruthy();
  });

  it("offers the first push when the configured upstream branch is missing", async () => {
    mockGet.mockImplementation((path: string) => {
      if (path === "/snapshot") {
        return Promise.resolve({ data: { hosts: [], workspaces: [{ ...fixture, branch_upstream_missing: true }] } });
      }
      return Promise.resolve({ data: {} });
    });

    render(MobileWorkspaceList, { props: { onOpen: vi.fn(), onOpenItem: vi.fn() } });
    await screen.findByText("Build mobile workspaces");
    await fireEvent.click(screen.getByRole("button", { name: "Workspace actions for Build mobile workspaces" }));

    const actions = await screen.findByRole("dialog", { name: "Workspace actions" });
    expect(within(actions).getByRole("button", { name: "Push branch" })).toBeTruthy();
  });

  it.each([
    ["ahead", { commits_ahead: 2, commits_behind: 0 }],
    ["behind", { commits_ahead: 0, commits_behind: 3 }],
  ] as const)("offers no branch sync for a fork PR workspace that is %s of the PR head", async (_direction, counts) => {
    mockGet.mockImplementation((path: string) => {
      if (path === "/snapshot") {
        return Promise.resolve({
          data: { hosts: [], workspaces: [{ ...fixture, ...counts, commits_vs_pr_head: true }] },
        });
      }
      return Promise.resolve({ data: {} });
    });

    render(MobileWorkspaceList, { props: { onOpen: vi.fn(), onOpenItem: vi.fn() } });
    await screen.findByText("Build mobile workspaces");
    await fireEvent.click(screen.getByRole("button", { name: "Workspace actions for Build mobile workspaces" }));

    const actions = await screen.findByRole("dialog", { name: "Workspace actions" });
    expect(within(actions).queryByRole("button", { name: /Push branch/ })).toBeNull();
    expect(within(actions).queryByRole("button", { name: /Pull remote changes/ })).toBeNull();
  });

  it.each([
    ["working", "Working", "working"],
    ["approval", "Approval", "waiting for approval"],
    ["input", "Input", "waiting for input"],
    ["done", "Done", "done"],
  ] as const)("shows the hook-reported %s agent state", async (agentState, label, announcement) => {
    mockGet.mockImplementation((path: string) => {
      if (path === "/snapshot") {
        return Promise.resolve({
          data: { hosts: [], workspaces: [{ ...fixture, agent_state: agentState }] },
        });
      }
      return Promise.resolve({ data: {} });
    });

    render(MobileWorkspaceList, { props: { onOpen: vi.fn(), onOpenItem: vi.fn() } });

    expect(await screen.findByText(label)).toBeTruthy();
    expect(
      screen.getByRole("button", { name: `Open workspace Build mobile workspaces, agent ${announcement}` }),
    ).toBeTruthy();
  });

  it("leaves the agent state empty when no hook has reported", async () => {
    localStorage.setItem("kenn-forge:workspaceListSort", "agent-status");

    render(MobileWorkspaceList, { props: { onOpen: vi.fn(), onOpenItem: vi.fn() } });

    await screen.findByText("Build mobile workspaces");
    expect(screen.queryByText("Unreported")).toBeNull();
    expect(document.querySelector(".mobile-workspace-row__sort-time")?.getAttribute("datetime")).toBe(
      fixture.created_at,
    );
    expect(screen.getByRole("button", { name: "Open workspace Build mobile workspaces" })).toBeTruthy();
  });

  it("shows sort timestamps without exposing a dead linked-item action for Kata workspaces", async () => {
    localStorage.setItem("kenn-forge:workspaceListSort", "created");
    mockGet.mockImplementation((path: string) => {
      if (path === "/snapshot") {
        return Promise.resolve({
          data: {
            hosts: [],
            workspaces: [
              {
                ...fixture,
                item_type: "kata_task",
                item_number: 0,
                kata: {
                  daemon_id: "desktop",
                  project_uid: "project-7",
                  project_name: "Example project",
                  issue_uid: "issue-7",
                  short_id: "task-7",
                  title: "Build mobile workspaces",
                },
              },
            ],
          },
        });
      }
      return Promise.resolve({ data: {} });
    });

    render(MobileWorkspaceList, { props: { onOpen: vi.fn(), onOpenItem: vi.fn() } });

    await screen.findByText("Build mobile workspaces");
    expect(screen.queryByRole("button", { name: /Open linked item/ })).toBeNull();
    expect(document.querySelector(".mobile-workspace-row__sort-time")?.getAttribute("datetime")).toBe(
      fixture.created_at,
    );
  });

  it("hides actions for a removed workspace source item", async () => {
    mockGet.mockImplementation((path: string) => {
      if (path === "/snapshot") {
        return Promise.resolve({
          data: { hosts: [], workspaces: [{ ...fixture, source_item_visible: false }] },
        });
      }
      return Promise.resolve({ data: {} });
    });

    render(MobileWorkspaceList, { props: { onOpen: vi.fn(), onOpenItem: vi.fn() } });

    await screen.findByText("Build mobile workspaces");
    expect(screen.queryByRole("button", { name: /Open linked item/ })).toBeNull();
    await fireEvent.click(screen.getByRole("button", { name: "Workspace actions for Build mobile workspaces" }));
    const actions = await screen.findByRole("dialog", { name: "Workspace actions" });
    expect(within(actions).queryByRole("button", { name: "Open item on provider" })).toBeNull();
    expect(within(actions).queryByRole("button", { name: "Copy item URL" })).toBeNull();
  });

  it("keeps Fleet linked items as passive metadata", async () => {
    const fleetWorkspace = {
      ...fixture,
      id: "fleet-ws-1",
      mr_title: "Fleet workspace",
      fleet_host_key: "peer-a",
      fleet_host_name: "Peer A",
    };
    mockGet.mockImplementation((path: string) => {
      if (path === "/snapshot") {
        return Promise.resolve({
          data: {
            hosts: [
              {
                configKey: "peer-a",
                diagnostics: [],
                id: "peer-a",
                kind: "remote",
                name: "Peer A",
                operationAvailability: {},
                platform: "linux",
                preferredTransport: "http",
                reachable: true,
                tmuxSessions: [],
              },
            ],
            workspaces: [fleetWorkspace],
          },
        });
      }
      return Promise.resolve({ data: {} });
    });

    render(MobileWorkspaceList, { props: { onOpen: vi.fn(), onOpenItem: vi.fn() } });

    await screen.findByText("Fleet workspace");
    expect(screen.getByText("#42")).toBeTruthy();
    const fleetItem = screen.getByRole("button", { name: "Open linked item #42" }) as HTMLButtonElement;
    expect(fleetItem.disabled).toBe(true);
    expect(mockGet).not.toHaveBeenCalledWith("/fleet/hosts/{host_key}/workspaces", expect.anything());
  });

  it("exposes the View sheet and persists display choices", async () => {
    render(MobileWorkspaceList, { props: { onOpen: vi.fn(), onOpenItem: vi.fn() } });
    await screen.findByText("Build mobile workspaces");

    await fireEvent.click(screen.getByRole("button", { name: "Workspace filters" }));
    expect(screen.getByRole("dialog", { name: "Workspace filters" })).toBeTruthy();
    expect(getTopFrame()?.frameId).toBe("mobile-workspace-view-options");
    expect(screen.getByRole("radio", { name: /^Terminal activity/ })).toBeTruthy();

    await fireEvent.click(screen.getByRole("radio", { name: /^Created/ }));
    expect(document.querySelector(".mobile-workspace-row__sort-time")?.getAttribute("datetime")).toBe(
      fixture.created_at,
    );

    await fireEvent.click(screen.getByRole("switch", { name: "Show organization names" }));
    await waitFor(() => {
      expect(localStorage.getItem("kenn-forge:workspaceListDisplayOptions")).toContain('"showOrgNames":false');
    });
  });

  it("opens New Workspace from the list header", async () => {
    render(MobileWorkspaceList, { props: { onOpen: vi.fn(), onOpenItem: vi.fn() } });
    await screen.findByText("Build mobile workspaces");
    await fireEvent.click(screen.getByRole("button", { name: "New workspace" }));
    expect(isNewWorkspaceDialogOpen()).toBe(true);
  });

  it("invalidates shared terminal and route state after deletion", async () => {
    const notifyWorkspaceDeleted = vi.spyOn(workspaceHost, "notifyWorkspaceDeleted");
    mockDelete.mockResolvedValue({
      data: undefined,
      error: undefined,
      response: { ok: true, status: 204 },
    });
    render(MobileWorkspaceList, { props: { onOpen: vi.fn(), onOpenItem: vi.fn() } });
    await screen.findByText("Build mobile workspaces");

    await fireEvent.click(screen.getByRole("button", { name: "Workspace actions for Build mobile workspaces" }));
    const actions = await screen.findByRole("dialog", { name: "Workspace actions" });
    expect(getTopFrame()?.frameId).toBe("mobile-workspace-actions");
    await fireEvent.click(within(actions).getByRole("button", { name: "Delete workspace…" }));
    const confirmation = await screen.findByRole("dialog", { name: "Delete workspace?" });
    await fireEvent.click(within(confirmation).getByRole("button", { name: "Delete workspace" }));

    await waitFor(() => {
      expect(notifyWorkspaceDeleted).toHaveBeenCalledWith("ws-1", undefined, {
        provider: "github",
        platformHost: "github.com",
        owner: "acme",
        name: "widgets",
        repoPath: "acme/widgets",
        number: 42,
        itemType: "pull_request",
      });
    });
    notifyWorkspaceDeleted.mockRestore();
  });

  it("keeps a confirmed deletion out of the remounted list while preserving the same ID on another host", async () => {
    const remote = { ...fixture, mr_title: "Remote workspace", fleet_host_key: "peer-a" };
    mockGet.mockResolvedValue({
      data: {
        hosts: [
          {
            configKey: "peer-a",
            diagnostics: [],
            id: "peer-a",
            kind: "remote",
            name: "Peer A",
            operationAvailability: { workspaceWrite: { available: true } },
            platform: "linux",
            preferredTransport: "http",
            reachable: true,
            tmuxSessions: [],
          },
        ],
        workspaces: [fixture, remote],
      },
    });
    mockDelete.mockResolvedValue({ response: { ok: true, status: 204 } });
    const view = render(MobileWorkspaceList, { props: { onOpen: vi.fn(), onOpenItem: vi.fn() } });
    await screen.findByText("Remote workspace");
    mockGet.mockReturnValue(new Promise(() => {}));

    await fireEvent.click(screen.getByRole("button", { name: "Workspace actions for Remote workspace" }));
    const actions = await screen.findByRole("dialog", { name: "Workspace actions" });
    await fireEvent.click(within(actions).getByRole("button", { name: "Delete workspace…" }));
    const confirmation = await screen.findByRole("dialog", { name: "Delete workspace?" });
    await fireEvent.click(within(confirmation).getByRole("button", { name: "Delete workspace" }));
    await waitFor(() => expect(screen.queryByText("Remote workspace")).toBeNull());
    expect(screen.getByText("Build mobile workspaces")).toBeTruthy();

    await view.rerender({ showList: false });
    mockGet.mockClear();
    await view.rerender({ showList: true });
    await waitFor(() => expect(mockGet).toHaveBeenCalledWith("/snapshot", expect.anything()));
    expect(await screen.findByText("Build mobile workspaces")).toBeTruthy();
    expect(screen.queryByText("Remote workspace")).toBeNull();
  });

  it("requires separate confirmation before forcing a dirty workspace deletion", async () => {
    mockGet.mockImplementation((path: string) => {
      if (path === "/snapshot") {
        return Promise.resolve({ data: { hosts: [], workspaces: [fixture] } });
      }
      return Promise.resolve(path === "/workspaces/local-only-commits" ? { data: { count: 0 } } : { data: {} });
    });
    mockDelete
      .mockResolvedValueOnce({
        error: {
          type: "about:blank",
          title: "Conflict",
          status: 409,
          detail:
            "workspace has uncommitted changes: (HEAD moved to 1a2b3c4 while sessions were stopping; deleting may lose new commits)",
          code: "worktreeDirty",
        },
        response: new Response(null, { status: 409 }),
      })
      .mockResolvedValueOnce({
        data: undefined,
        error: undefined,
        response: new Response(null, { status: 204 }),
      });
    render(MobileWorkspaceList, { props: { onOpen: vi.fn(), onOpenItem: vi.fn() } });
    await screen.findByText("Build mobile workspaces");

    await fireEvent.click(screen.getByRole("button", { name: "Workspace actions for Build mobile workspaces" }));
    await fireEvent.click(
      within(await screen.findByRole("dialog", { name: "Workspace actions" })).getByRole("button", {
        name: "Delete workspace…",
      }),
    );
    await fireEvent.click(
      within(await screen.findByRole("dialog", { name: "Delete workspace?" })).getByRole("button", {
        name: "Delete workspace",
      }),
    );

    const forceConfirmation = await screen.findByRole("dialog", { name: "Force delete workspace?" });
    await waitFor(() => expect(forceConfirmation.textContent).toContain("discards uncommitted changes"));
    expect(forceConfirmation.textContent).toContain("HEAD moved to 1a2b3c4 while sessions were stopping");
    expect(mockDelete).toHaveBeenNthCalledWith(1, "/workspaces/{id}", {
      params: { path: { id: "ws-1" } },
      signal: expect.any(AbortSignal),
    });

    await fireEvent.click(within(forceConfirmation).getByRole("button", { name: "Force delete workspace" }));
    await waitFor(() => {
      expect(mockDelete).toHaveBeenNthCalledWith(2, "/workspaces/{id}", {
        params: { path: { id: "ws-1" }, query: { force: true } },
        signal: expect.any(AbortSignal),
      });
    });
  });

  it("names commits that exist only in the workspace before deleting it", async () => {
    mockGet.mockImplementation((path: string) => {
      if (path === "/snapshot") {
        return Promise.resolve({ data: { hosts: [], workspaces: [fixture] } });
      }
      return Promise.resolve(path === "/workspaces/local-only-commits" ? { data: { count: 3 } } : { data: {} });
    });
    render(MobileWorkspaceList, { props: { onOpen: vi.fn(), onOpenItem: vi.fn() } });
    await screen.findByText("Build mobile workspaces");

    await fireEvent.click(screen.getByRole("button", { name: "Workspace actions for Build mobile workspaces" }));
    await fireEvent.click(
      within(await screen.findByRole("dialog", { name: "Workspace actions" })).getByRole("button", {
        name: "Delete workspace…",
      }),
    );
    const dialog = await screen.findByRole("dialog", { name: "Delete workspace?" });
    await waitFor(() => expect(dialog.textContent).toContain("3 commits on this branch exist only in this workspace."));
    expect(mockGet).toHaveBeenCalledWith("/workspaces/local-only-commits", {
      params: { query: { id: ["ws-1"] } },
      signal: expect.any(AbortSignal),
    });
  });

  it("starts another delete while one runs and keeps the running row busy", async () => {
    const second = {
      ...fixture,
      id: "ws-2",
      mr_title: "Second workspace",
      item_number: 43,
      worktree_path: "/tmp/ws-2",
    };
    mockGet.mockResolvedValue({ data: { hosts: [], workspaces: [fixture, second] } });
    const pending = new Map<string, (result: unknown) => void>();
    mockDelete.mockImplementation(
      (_path: string, options: { params: { path: { id: string } } }) =>
        new Promise((resolve) => pending.set(options.params.path.id, resolve)),
    );
    render(MobileWorkspaceList, { props: { onOpen: vi.fn(), onOpenItem: vi.fn() } });
    await screen.findByText("Second workspace");
    const openActions = async (title: string) => {
      await fireEvent.click(screen.getByRole("button", { name: `Workspace actions for ${title}` }));
      return screen.findByRole("dialog", { name: "Workspace actions" });
    };
    const rowOf = (title: string) => screen.getByText(title).closest<HTMLElement>(".mobile-workspace-row")!;

    await fireEvent.click(
      within(await openActions("Build mobile workspaces")).getByRole("button", { name: "Delete workspace…" }),
    );
    await fireEvent.click(
      within(await screen.findByRole("dialog", { name: "Delete workspace?" })).getByRole("button", {
        name: "Delete workspace",
      }),
    );
    await waitFor(() => expect([...pending.keys()]).toEqual(["ws-1"]));
    expect(screen.queryByRole("dialog", { name: "Delete workspace?" })).toBeNull();
    expect(within(rowOf("Build mobile workspaces")).getByLabelText("Deleting workspace")).toBeTruthy();

    // The deleting row refuses a second action on itself.
    const busyActions = await openActions("Build mobile workspaces");
    expect(within(busyActions).getByRole("button", { name: "Delete workspace…" }).hasAttribute("disabled")).toBe(true);
    expect(within(busyActions).getByRole("button", { name: "Refresh workspace" }).hasAttribute("disabled")).toBe(true);
    await fireEvent.click(within(busyActions).getByRole("button", { name: "Close workspace actions" }));

    await fireEvent.click(
      within(await openActions("Second workspace")).getByRole("button", { name: "Delete workspace…" }),
    );
    const secondConfirmation = await screen.findByRole("dialog", { name: "Delete workspace?" });
    expect(secondConfirmation.textContent).toContain('Delete workspace "Second workspace"?');

    // A dirty refusal for the first row must not replace the open confirmation for the second.
    pending.get("ws-1")!({
      error: {
        type: "about:blank",
        title: "Conflict",
        status: 409,
        detail: "worktree has uncommitted changes",
        code: "worktreeDirty",
      },
      response: new Response(null, { status: 409 }),
    });
    await waitFor(() => {
      expect(getFlashes().map((flash) => flash.message)).toContainEqual(
        expect.stringContaining("Build mobile workspaces:"),
      );
    });
    expect(screen.queryByRole("dialog", { name: "Force delete workspace?" })).toBeNull();
    expect(within(rowOf("Build mobile workspaces")).queryByLabelText("Deleting workspace")).toBeNull();

    await fireEvent.click(within(secondConfirmation).getByRole("button", { name: "Delete workspace" }));
    await waitFor(() => expect([...pending.keys()]).toEqual(["ws-1", "ws-2"]));
    pending.get("ws-2")!({ response: new Response(null, { status: 204 }) });
    await waitFor(() => expect(screen.queryByText("Second workspace")).toBeNull());
    expect(screen.getByText("Build mobile workspaces")).toBeTruthy();
  });

  it("offers explicit force-delete recovery for a failed Fleet deletion", async () => {
    const fleetWorkspace = {
      ...fixture,
      id: "fleet-ws-failed",
      mr_title: "Failed Fleet deletion",
      status: "deletion_failed",
      error_message: "workspace has uncommitted changes: notes.txt",
      fleet_host_key: "peer-a",
      fleet_host_name: "Peer A",
    };
    mockGet.mockImplementation((path: string) => {
      if (path === "/snapshot") {
        return Promise.resolve({
          data: {
            hosts: [
              {
                configKey: "peer-a",
                diagnostics: [],
                id: "peer-a",
                kind: "remote",
                name: "Peer A",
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
            workspaces: [fleetWorkspace],
          },
        });
      }
      return Promise.resolve({ data: {} });
    });
    mockDelete.mockResolvedValue({
      data: undefined,
      error: undefined,
      response: new Response(null, { status: 204 }),
    });
    render(MobileWorkspaceList, { props: { onOpen: vi.fn(), onOpenItem: vi.fn() } });
    await screen.findByText("Failed Fleet deletion");

    await fireEvent.click(screen.getByRole("button", { name: "Workspace actions for Failed Fleet deletion" }));
    const actions = await screen.findByRole("dialog", { name: "Workspace actions" });
    await fireEvent.click(within(actions).getByRole("button", { name: "Force delete workspace…" }));
    const confirmation = await screen.findByRole("dialog", { name: "Force delete workspace?" });
    expect(confirmation.textContent).toContain("workspace has uncommitted changes: notes.txt");
    await fireEvent.click(within(confirmation).getByRole("button", { name: "Force delete workspace" }));

    await waitFor(() => {
      expect(mockDelete).toHaveBeenCalledWith("/fleet/hosts/{host_key}/workspaces/{id}", {
        params: {
          path: { host_key: "peer-a", id: "fleet-ws-failed" },
          query: { force: true },
        },
        signal: expect.any(AbortSignal),
      });
    });
  });

  it.each([
    ["deleting", "Delete workspace…", true],
    ["deletion_failed", "Retry deletion…", false],
  ] as const)("disables ordinary actions while workspace status is %s", async (status, deleteLabel, deleteDisabled) => {
    mockGet.mockImplementation((path: string) => {
      if (path === "/snapshot") {
        return Promise.resolve({
          data: {
            hosts: [],
            workspaces: [{ ...fixture, status, commits_ahead: 1 }],
          },
        });
      }
      return Promise.resolve({ data: {} });
    });

    render(MobileWorkspaceList, { props: { onOpen: vi.fn(), onOpenItem: vi.fn() } });
    await screen.findByText("Build mobile workspaces");
    await fireEvent.click(screen.getByRole("button", { name: "Workspace actions for Build mobile workspaces" }));

    const actions = await screen.findByRole("dialog", { name: "Workspace actions" });
    for (const label of ["Push branch", "Refresh workspace", "Reveal worktree"]) {
      expect((within(actions).getByRole("button", { name: label }) as HTMLButtonElement).disabled).toBe(true);
    }
    expect((within(actions).getByRole("button", { name: deleteLabel }) as HTMLButtonElement).disabled).toBe(
      deleteDisabled,
    );
    if (status === "deletion_failed") {
      expect(
        (within(actions).getByRole("button", { name: "Force delete workspace…" }) as HTMLButtonElement).disabled,
      ).toBe(false);
    }
  });

  it("renders and refreshes Fleet workspaces without workspace-list fan-out", async () => {
    const fleetWorkspace = {
      ...fixture,
      id: "fleet-ws-1",
      mr_title: "Fleet workspace",
      fleet_host_key: "peer-a",
      fleet_host_name: "Peer A",
    };
    let snapshotReads = 0;
    mockGet.mockImplementation((path: string) => {
      if (path === "/snapshot") {
        snapshotReads += 1;
        return Promise.resolve({
          data: {
            hosts: [
              {
                configKey: "self",
                diagnostics: [],
                id: "self",
                kind: "self",
                name: "This device",
                operationAvailability: {
                  workspaceRead: { available: true },
                  workspaceWrite: { available: true },
                  terminalAttach: { available: true },
                },
                platform: "darwin",
                preferredTransport: "local",
                reachable: true,
                tmuxSessions: [],
              },
              {
                configKey: "peer-a",
                diagnostics: [],
                id: "peer-a",
                kind: "remote",
                name: "Peer A",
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
            workspaces: snapshotReads === 1 ? [fleetWorkspace] : [],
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
    render(MobileWorkspaceList, { props: { onOpen: vi.fn(), onOpenItem: vi.fn() } });

    await screen.findByText("Fleet workspace");
    await fireEvent.click(screen.getByRole("button", { name: "Workspace actions for Fleet workspace" }));
    await fireEvent.click(
      within(await screen.findByRole("dialog", { name: "Workspace actions" })).getByRole("button", {
        name: "Delete workspace…",
      }),
    );
    await fireEvent.click(
      within(await screen.findByRole("dialog", { name: "Delete workspace?" })).getByRole("button", {
        name: "Delete workspace",
      }),
    );

    await waitFor(() => expect(snapshotReads).toBeGreaterThan(1));
    expect(screen.queryByText("Fleet workspace")).toBeNull();
    expect(mockGet).not.toHaveBeenCalledWith("/fleet/hosts/{host_key}/workspaces", expect.anything());
  });

  it("keeps member workspaces when a spoke loses its hub aggregate", async () => {
    const onOpen = vi.fn();
    const fleetWorkspace = {
      ...fixture,
      id: "fleet-ws-degraded",
      mr_title: "Degraded Fleet workspace",
      fleet_host_key: "peer-a",
      fleet_host_name: "Peer A",
    };
    let snapshotReads = 0;
    mockGet.mockImplementation((path: string) => {
      if (path === "/snapshot") {
        snapshotReads += 1;
        return Promise.resolve({
          data: {
            aggregateIncomplete: snapshotReads !== 1,
            hosts: [
              {
                configKey: "spoke-a",
                diagnostics: [],
                id: "spoke-a",
                kind: "self",
                name: "Spoke A",
                operationAvailability: {},
                platform: "linux",
                preferredTransport: "local",
                reachable: true,
                tmuxSessions: [],
              },
              {
                configKey: "hub",
                diagnostics: [],
                error: snapshotReads === 1 ? undefined : "Hub aggregate unavailable",
                id: "hub",
                kind: "remote",
                name: "Hub",
                operationAvailability: {},
                platform: "linux",
                preferredTransport: "http",
                reachable: snapshotReads === 1,
                tmuxSessions: [],
              },
              ...(snapshotReads === 1
                ? [
                    {
                      configKey: "peer-a",
                      diagnostics: [],
                      id: "peer-a",
                      kind: "remote",
                      name: "Peer A",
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
                  ]
                : []),
            ],
            workspaces: snapshotReads === 1 ? [fleetWorkspace] : [],
          },
        });
      }
      return Promise.resolve({ data: {} });
    });
    render(MobileWorkspaceList, { props: { onOpen, onOpenItem: vi.fn() } });

    await screen.findByText("Degraded Fleet workspace");
    await waitFor(() => expect(workspaceEventListener).not.toBeNull());
    workspaceEventListener?.({ type: "workspace_status", payload: { id: fixture.id, status: "ready" } });

    await waitFor(() => expect(snapshotReads).toBeGreaterThan(1));
    expect(screen.getByText("Degraded Fleet workspace")).toBeTruthy();
    expect(screen.getByText("Degraded")).toBeTruthy();
    const open = screen.getByRole("button", { name: "Open workspace Degraded Fleet workspace" });
    expect((open as HTMLButtonElement).disabled).toBe(true);
    await fireEvent.click(open);
    expect(onOpen).not.toHaveBeenCalled();
  });

  it("applies active and excluded pinned workspace filters with typed search on phone", async () => {
    settingsStore.setPinnedFilters([{ query: "alpha" }], true);
    mockGet.mockImplementation((path: string) => {
      if (path === "/snapshot") {
        return Promise.resolve({
          data: {
            hosts: [],
            workspaces: [
              { ...fixture, id: "ws-alpha", mr_title: "Alpha feature", git_head_ref: "feature/alpha" },
              { ...fixture, id: "ws-beta", mr_title: "Beta cleanup", git_head_ref: "feature/beta" },
            ],
          },
        });
      }
      return Promise.resolve({ data: {} });
    });
    render(MobileWorkspaceList, { props: { onOpen: vi.fn(), onOpenItem: vi.fn() } });
    await screen.findByText("Alpha feature");
    expect(screen.getByText("Beta cleanup")).toBeTruthy();

    await fireEvent.click(screen.getByRole("button", { name: "alpha: inactive" }));
    expect(screen.getByText("Alpha feature")).toBeTruthy();
    expect(screen.queryByText("Beta cleanup")).toBeNull();

    await fireEvent.click(screen.getByRole("button", { name: "alpha: active" }));
    expect(screen.queryByText("Alpha feature")).toBeNull();
    expect(screen.getByText("Beta cleanup")).toBeTruthy();
  });

  it("looks up GitHub team members and filters phone workspaces for an active team pin", async () => {
    settingsStore.setPinnedFilters([{ query: "@acme/core", label: "Core" }], true);
    mockGet.mockImplementation((path: string) => {
      if (path === "/snapshot") {
        return Promise.resolve({
          data: {
            hosts: [],
            workspaces: [
              { ...fixture, id: "ws-core", item_author: "alice", mr_title: "Core PR", git_head_ref: "feature/core" },
              { ...fixture, id: "ws-other", item_author: "bob", mr_title: "Other PR", git_head_ref: "feature/other" },
            ],
          },
        });
      }
      if (path === "/repos/github-teams/{slug}/members") {
        return Promise.resolve({
          data: { members: [{ platform_host: "github.com", login: "alice" }] },
        });
      }
      return Promise.resolve({ data: {} });
    });
    render(MobileWorkspaceList, { props: { onOpen: vi.fn(), onOpenItem: vi.fn() } });
    await screen.findByText("Core PR");
    expect(screen.getByText("Other PR")).toBeTruthy();

    await fireEvent.click(screen.getByRole("button", { name: "Core: inactive" }));
    await waitFor(() =>
      expect(mockGet).toHaveBeenCalledWith(
        "/repos/github-teams/{slug}/members",
        expect.objectContaining({
          params: expect.objectContaining({ path: { slug: "core" }, query: { org: "acme" } }),
        }),
      ),
    );
    await screen.findByText("Core PR");
    expect(screen.queryByText("Other PR")).toBeNull();

    await fireEvent.click(screen.getByRole("button", { name: "Core: active" }));
    await screen.findByText("Other PR");
    expect(screen.queryByText("Core PR")).toBeNull();
  });

  it("clears persisted phone workspace search after pinning the typed query so remount stays empty", async () => {
    settingsStore.setPinnedFilters([], true);
    mockGet.mockImplementation((path: string) => {
      if (path === "/snapshot") {
        return Promise.resolve({
          data: {
            hosts: [],
            workspaces: [
              { ...fixture, id: "ws-alpha", mr_title: "Alpha feature", git_head_ref: "feature/alpha" },
              { ...fixture, id: "ws-beta", mr_title: "Beta cleanup", git_head_ref: "feature/beta" },
            ],
          },
        });
      }
      return Promise.resolve({ data: {} });
    });
    mockPut.mockImplementation((path: string, options?: { body?: { pinned_filters?: unknown[] } }) => {
      if (path === "/settings") {
        return Promise.resolve({
          data: {
            pinned_filters: options?.body?.pinned_filters ?? [],
            provider_settings_loaded: true,
          },
        });
      }
      return Promise.resolve({ data: {} });
    });

    render(MobileWorkspaceList, { props: { onOpen: vi.fn(), onOpenItem: vi.fn() } });
    await screen.findByText("Alpha feature");

    const search = screen.getByRole<HTMLInputElement>("searchbox", { name: "Filter workspaces" });
    await fireEvent.input(search, { target: { value: "alpha" } });
    expect(readSearchFilter("workspaces")).toBe("alpha");

    await fireEvent.click(screen.getByRole("button", { name: "Pin filter" }));
    await fireEvent.click(screen.getByRole("button", { name: "Pin" }));

    await waitFor(() => expect(search.value).toBe(""));
    expect(readSearchFilter("workspaces")).toBeUndefined();

    cleanup();
    render(MobileWorkspaceList, { props: { onOpen: vi.fn(), onOpenItem: vi.fn() } });
    await screen.findByText("Alpha feature");
    expect(screen.getByRole<HTMLInputElement>("searchbox", { name: "Filter workspaces" }).value).toBe("");
    expect(screen.queryByText("Beta cleanup")).toBeNull();
    expect(readSearchFilter("workspaces")).toBeUndefined();
  });
});
