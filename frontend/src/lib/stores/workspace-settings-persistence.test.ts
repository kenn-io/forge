import { Effect } from "effect";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import type { Settings } from "../api/types.js";
import { makeAppRuntime, type OwnedAppRuntime } from "../app/runtime.js";
import { makeStartupSnapshot } from "../../test/startupSnapshot.js";
import { createSettingsStore } from "./settings.svelte.js";
import {
  beginWorkspaceSettingsHydration,
  hydrateWorkspaceSettings,
  saveWorkspaceSettings,
} from "./workspace-settings-persistence.js";

type WorkspaceSettings = Settings["workspaces"];

const initial: WorkspaceSettings = {
  idle_runtime_stop_hours: 0,
  adopt_external_agents: false,
  issue_branch_style: "slug",
  show_agent_status_in_lists: false,
  default_execution_target: "",
  auto_assign_on_create: false,
  default_sidebar_view: "diff",
  detail_session_placement: "bottom",
};

function settingsResponse(workspaces: WorkspaceSettings) {
  return makeStartupSnapshot({ workspaces });
}

function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((resolvePromise) => {
    resolve = resolvePromise;
  });
  return { promise, resolve };
}

describe("workspace settings persistence", () => {
  let runtime: OwnedAppRuntime;
  let persisted: WorkspaceSettings;
  let requests: Partial<WorkspaceSettings>[];
  let holdFirstSave: ReturnType<typeof deferred<void>> | null;

  beforeEach(() => {
    runtime = makeAppRuntime();
    persisted = { ...initial };
    requests = [];
    holdFirstSave = null;
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      const request = input instanceof Request ? input : new Request(input, init);
      if (request.method === "GET") return Response.json(settingsResponse(persisted));
      const body = (await request.clone().json()) as { workspaces: Partial<WorkspaceSettings> };
      requests.push(body.workspaces);
      if (requests.length === 1 && holdFirstSave) await holdFirstSave.promise;
      persisted = { ...persisted, ...body.workspaces };
      return Response.json(settingsResponse(persisted));
    });
  });

  afterEach(async () => {
    await Effect.runPromise(runtime.disposeEffect);
    vi.unstubAllGlobals();
  });

  function runSave(
    store: ReturnType<typeof createSettingsStore>,
    changes: Partial<WorkspaceSettings>,
    baseline = store.getWorkspaceSettings(),
  ) {
    const execution = runtime.runCommand(saveWorkspaceSettings({ store, changes, baseline }), {
      operation: "test workspace settings persistence",
      safeContext: {},
      onFailure: () => undefined,
    });
    return Effect.runPromise(execution.await.pipe(Effect.flatMap((exit) => exit)));
  }

  it("saves the workspace defaults through the queue", async () => {
    const store = createSettingsStore();
    await runSave(store, { idle_runtime_stop_hours: 2 });
    await runSave(store, { adopt_external_agents: true });
    await runSave(store, { issue_branch_style: "bare" });
    expect(requests).toEqual([
      { idle_runtime_stop_hours: 2 },
      { adopt_external_agents: true },
      { issue_branch_style: "bare" },
    ]);
    expect(store.getWorkspaceSettings()).toMatchObject({
      idle_runtime_stop_hours: 2,
      adopt_external_agents: true,
      issue_branch_style: "bare",
    });
  });

  it("keeps a confirmed save when an older hydration finishes later", async () => {
    const store = createSettingsStore();
    const hydration = beginWorkspaceSettingsHydration(store);

    await runSave(store, { default_sidebar_view: "item" });
    hydrateWorkspaceSettings(hydration, initial);

    expect(store.getWorkspaceSettings()).toEqual({ ...initial, default_sidebar_view: "item" });
  });

  it("rebases queued field changes onto the latest confirmed workspace settings", async () => {
    const store = createSettingsStore();
    holdFirstSave = deferred<void>();

    const sidebarSave = runSave(store, { default_sidebar_view: "item" });
    await vi.waitFor(() => expect(requests).toHaveLength(1));
    const assignmentSave = runSave(store, { auto_assign_on_create: true });
    holdFirstSave.resolve();
    await Promise.all([sidebarSave, assignmentSave]);

    expect(requests).toEqual([{ default_sidebar_view: "item" }, { auto_assign_on_create: true }]);
    expect(store.getWorkspaceSettings()).toEqual({
      ...initial,
      show_agent_status_in_lists: false,
      default_execution_target: "",
      auto_assign_on_create: true,
      default_sidebar_view: "item",
      detail_session_placement: "bottom",
    });
  });

  it("keeps a hydrated sibling field when an older save response finishes later", async () => {
    const store = createSettingsStore();
    holdFirstSave = deferred<void>();

    const sidebarSave = runSave(store, { default_sidebar_view: "item" });
    await vi.waitFor(() => expect(requests).toHaveLength(1));

    persisted = {
      show_agent_status_in_lists: false,
      default_execution_target: "",
      auto_assign_on_create: true,
      default_sidebar_view: "diff",
      detail_session_placement: "bottom",
    };
    const hydration = beginWorkspaceSettingsHydration(store);
    hydrateWorkspaceSettings(hydration, persisted);

    holdFirstSave.resolve();
    await sidebarSave;

    expect(store.getWorkspaceSettings()).toEqual({
      ...initial,
      show_agent_status_in_lists: false,
      default_execution_target: "",
      auto_assign_on_create: true,
      default_sidebar_view: "item",
      detail_session_placement: "bottom",
    });
    expect(persisted).toEqual({
      show_agent_status_in_lists: false,
      default_execution_target: "",
      auto_assign_on_create: true,
      default_sidebar_view: "item",
      detail_session_placement: "bottom",
    });
    expect(requests).toEqual([{ default_sidebar_view: "item" }]);
  });
});
