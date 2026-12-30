import { startTestTelemetry } from "../../testing/telemetry.js";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/svelte";
import { Effect } from "effect";
import {
  discardWorkspaceLaunch,
  resetWorkspaceCreatePendingForTest,
} from "../../stores/workspace-create-pending.svelte.js";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { STORES_KEY } from "../../context.js";
import { makeAppRuntime, type OwnedAppRuntime } from "../../app/runtime.js";
import type { LaunchTarget } from "../../api/types.js";
import { itemAt } from "../../testing/arrays.js";
import type { RouteMethod, RouteRequest } from "../../testing/test/route-mock-client.js";

import NewWorkspaceDialog from "./NewWorkspaceDialog.svelte";

const mockGet = vi.fn();
const mockPost = vi.fn<RouteMethod>();
const mockNavigate = vi.fn();
let preferredTarget = "";
const runtimeCapture = vi.hoisted(() => ({ current: undefined as OwnedAppRuntime | undefined }));
const launchTargets = [
  {
    key: "codex",
    label: "Codex",
    kind: "agent" as const,
    source: "builtin" as const,
    command: ["codex"],
    available: true,
    disabled_reason: "",
  },
];
let configuredLaunchTargets: LaunchTarget[] = launchTargets;

vi.mock("../../api/generated/index.js", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../api/generated/index.js")>();
  return {
    ...actual,
    KataService: {
      ...actual.KataService,
      listKataDaemons: async () => (await mockGet("/kata/daemons")).data,
    },
  };
});

vi.mock("../../app/runtime.js", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../app/runtime.js")>();
  const { makeGeneratedClientFromRouteMocks } = await import("../../testing/test/route-mock-client.js");
  const client = {
    GET: (...args: unknown[]) => mockGet(...args),
    POST: (path: string, options?: RouteRequest) => mockPost(path, options),
  };
  return {
    ...actual,
    makeAppRuntime: () => actual.makeAppRuntime(makeGeneratedClientFromRouteMocks(client)),
  };
});

vi.mock("../../app/runtime-context.js", () => ({
  getAppRuntime: () => {
    const runtime = runtimeCapture.current;
    if (runtime === undefined) throw new Error("new workspace dialog test runtime is not initialized");
    return runtime;
  },
}));

vi.mock("../../stores/router.svelte.js", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../stores/router.svelte.js")>()),
  navigate: (path: string) => mockNavigate(path),
  withBasePath: (path: string) => path,
}));

function repoFixture(
  owner: string,
  name: string,
  platformRepoId: number,
  platformHost = "github.com",
  platform = "github",
) {
  return {
    ID: 1,
    Name: name,
    Owner: owner,
    Platform: platform,
    PlatformRepoID: platformRepoId,
    PlatformHost: platformHost,
  };
}

const cloudRepositoryUUID = "0f5d2a4e-3b1c-4d7e-9a8b-1c2d3e4f5a6b";

function cloudRepoFixture(owner: string, name: string) {
  return {
    ...repoFixture(owner, name, 0, "bitbucket.org", "bitbucket"),
    BitbucketRepositoryUUID: `{${cloudRepositoryUUID}}`,
  };
}

async function renderDialog(props: Record<string, unknown> = {}) {
  const view = render(NewWorkspaceDialog, {
    props: { open: true, onClose: vi.fn(), ...props },
    context: new Map([
      [
        STORES_KEY,
        {
          settings: {
            getWorkspaceSettings: () => ({ default_execution_target: preferredTarget }),
            getLaunchTargets: () => configuredLaunchTargets,
          },
        },
      ],
    ]),
  });
  await waitFor(() =>
    expect(mockGet).toHaveBeenCalledWith("/repos", expect.objectContaining({ signal: expect.any(AbortSignal) })),
  );
  return view;
}

function repoPicker(): HTMLElement {
  return screen.getByRole("button", { name: /^Filter repositories: / });
}

// The trigger also holds hidden sizing copies of every option, so read the
// label the user sees.
function pickerLabel(): string {
  return repoPicker().querySelector(".kit-typeahead__value-label")?.textContent ?? "";
}

// The repository picker is kit-ui's Typeahead: the trigger opens the list and
// its option rows commit on mousedown, before focusout can dismiss the panel.
async function pickRepo(label: string): Promise<void> {
  await fireEvent.click(repoPicker());
  await fireEvent.mouseDown(await screen.findByRole("option", { name: new RegExp(label) }));
}

describe("NewWorkspaceDialog", () => {
  beforeEach(() => {
    runtimeCapture.current = makeAppRuntime();
    resetWorkspaceCreatePendingForTest();
    localStorage.clear();
    preferredTarget = "";
    configuredLaunchTargets = launchTargets;
    mockGet.mockReset();
    mockPost.mockReset();
    mockNavigate.mockReset();
    mockGet.mockResolvedValue({
      data: [repoFixture("acme", "widget", 1001), repoFixture("acme", "gadget", 1002)],
    });
    mockPost.mockResolvedValue({ data: { id: "ws-new" } });
  });

  afterEach(async () => {
    resetWorkspaceCreatePendingForTest();
    cleanup();
    if (runtimeCapture.current) await Effect.runPromise(runtimeCapture.current.disposeEffect);
    runtimeCapture.current = undefined;
  });

  it("keeps local projects on this machine and restores the last choice", async () => {
    preferredTarget = "build-node";
    localStorage.setItem("kenn-forge:workspace:new_repo", "project:local-id");
    mockGet.mockImplementation((path: string) => {
      if (path === "/projects")
        return Promise.resolve({
          data: {
            projects: [
              { id: "local-id", display_name: "example", local_path: "/example", created_at: "", updated_at: "" },
            ],
          },
        });
      if (path === "/repos") return Promise.resolve({ data: [repoFixture("acme", "widget", 1001)] });
      if (path === "/snapshot")
        return Promise.resolve({
          data: {
            hosts: [
              {
                configKey: "self",
                federationRole: "hub",
                kind: "self",
                name: "Local",
                operationAvailability: { workspaceWrite: { available: true } },
              },
              {
                configKey: "build-node",
                federationRole: "spoke",
                kind: "remote",
                name: "Build",
                operationAvailability: { workspaceWrite: { available: true } },
              },
            ],
          },
        });
      throw new Error(`unexpected GET ${path}`);
    });
    await renderDialog();
    await waitFor(() => expect(repoPicker().textContent).toContain("example"));
    expect(await screen.findByText("This repository is only on this computer.")).toBeTruthy();
    expect((screen.getByRole("button", { name: "Create workspace" }) as HTMLButtonElement).disabled).toBe(true);
    await fireEvent.click(await screen.findByRole("combobox", { name: /Workspace machine:/ }));
    expect((screen.getByRole("option", { name: /^Build/ }) as HTMLButtonElement).disabled).toBe(true);
    await fireEvent.click(screen.getByRole("option", { name: "Local (this machine)" }));
    expect((screen.getByRole("button", { name: "Create workspace" }) as HTMLButtonElement).disabled).toBe(false);
  });

  it("creates a workspace from a local project", async () => {
    mockGet.mockImplementation((path: string) => {
      if (path === "/projects")
        return Promise.resolve({
          data: {
            projects: [
              { id: "local-id", display_name: "example", local_path: "/example", created_at: "", updated_at: "" },
              {
                id: "stale-id",
                display_name: "gone",
                local_path: "/gone",
                is_stale: true,
                created_at: "",
                updated_at: "",
              },
              {
                id: "linked-id",
                display_name: "linked",
                local_path: "/linked",
                created_at: "",
                updated_at: "",
                platform_identity: { platform: "github", platform_host: "github.com", owner: "acme", name: "widget" },
              },
            ],
          },
        });
      if (path === "/repos") return Promise.resolve({ data: [repoFixture("acme", "widget", 1001)] });
      return Promise.resolve({ data: { hosts: [] } });
    });
    await renderDialog();
    await waitFor(() => expect(repoPicker().textContent).toContain("acme/widget"));
    await fireEvent.click(repoPicker());
    const labels = screen.getAllByRole("option").map((option) => option.textContent ?? "");
    expect(labels.findIndex((label) => label.includes("acme/widget"))).toBeLessThan(
      labels.findIndex((label) => label.includes("example")),
    );
    expect(screen.getByRole("option", { name: /example.*This computer/ })).toBeTruthy();
    expect(screen.getByRole("option", { name: /linked.*This computer/ })).toBeTruthy();
    expect(screen.queryByRole("option", { name: /gone/ })).toBeNull();
    await fireEvent.mouseDown(screen.getByRole("option", { name: /linked/ }));
    expect(repoPicker().textContent).toContain("linked · This computer");
    expect(screen.getByText("Branches from the current checkout in a new worktree.")).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));
    await waitFor(() =>
      expect(mockPost).toHaveBeenCalledWith(
        "/projects/{project_id}/workspaces",
        expect.objectContaining({ params: { path: { project_id: "linked-id" } }, body: {} }),
      ),
    );
  });

  it("distinguishes local repositories with the same name", async () => {
    mockGet.mockImplementation((path: string) =>
      Promise.resolve({
        data:
          path === "/projects"
            ? {
                projects: [
                  { id: "work", display_name: "site", local_path: "/work/site", created_at: "", updated_at: "" },
                  {
                    id: "personal",
                    display_name: "site",
                    local_path: "/personal/site",
                    created_at: "",
                    updated_at: "",
                  },
                ],
              }
            : path === "/repos"
              ? []
              : { hosts: [] },
      }),
    );
    await renderDialog();
    await waitFor(() => expect(repoPicker().textContent).toContain("site"));
    await fireEvent.click(repoPicker());
    expect(screen.getByRole("option", { name: /site.*\/work\/site/ })).toBeTruthy();
    expect(screen.getByRole("option", { name: /site.*\/personal\/site/ })).toBeTruthy();
    await fireEvent.mouseDown(screen.getByRole("option", { name: /site.*\/personal\/site/ }));
    expect(repoPicker().textContent).toContain("/personal/site");
    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));
    await waitFor(() =>
      expect(mockPost).toHaveBeenCalledWith(
        "/projects/{project_id}/workspaces",
        expect.objectContaining({ params: { path: { project_id: "personal" } } }),
      ),
    );
  });

  it("restores a remembered project after loading a cached catalog", async () => {
    mockGet.mockImplementation((path: string) => {
      if (path === "/projects") return Promise.resolve({ data: { projects: [] } });
      if (path === "/repos") return Promise.resolve({ data: [repoFixture("acme", "widget", 1001)] });
      return Promise.resolve({ data: { hosts: [] } });
    });
    const first = await renderDialog();
    await waitFor(() => expect(repoPicker().textContent).toContain("acme/widget"));
    first.unmount();
    localStorage.setItem("kenn-forge:workspace:new_repo", "project:local-id");
    const projects = Promise.withResolvers<unknown>();
    mockGet.mockImplementation((path: string) => {
      if (path === "/projects") return projects.promise;
      if (path === "/repos") return Promise.resolve({ data: [repoFixture("acme", "widget", 1001)] });
      return Promise.resolve({ data: { hosts: [] } });
    });
    await renderDialog();
    projects.resolve({
      data: {
        projects: [
          {
            id: "local-id",
            display_name: "example",
            local_path: "/example",
            is_stale: false,
            created_at: "",
            updated_at: "",
          },
        ],
      },
    });
    await waitFor(() => expect(repoPicker().textContent).toContain("example"));
  });

  it("creates a workspace for the selected repo with no branch when the field is empty", async () => {
    const onClose = vi.fn();
    await renderDialog({ onClose });

    await waitFor(() => expect(repoPicker().textContent).toContain("acme/widget"));
    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));

    await waitFor(() => expect(mockPost).toHaveBeenCalledTimes(1));
    const [path, options] = mockPost.mock.calls[0] as [
      string,
      { params: { path: Record<string, string> }; body: Record<string, string | number> },
    ];
    expect(path).toBe("/repo/{provider}/{owner}/{name}/workspaces");
    expect(options.params.path).toEqual({ provider: "github", owner: "acme", name: "widget" });
    expect(options.body).toEqual({ platform_repo_id: 1001 });
    expect(mockNavigate).toHaveBeenCalledWith("/terminal/ws-new");
    expect(onClose).toHaveBeenCalled();
  });

  it("keeps a native submit control so Enter submits the form", async () => {
    await renderDialog();
    await waitFor(() => expect(repoPicker().textContent).toContain("acme/widget"));

    const primary = screen.getByRole("button", { name: "Create workspace" }) as HTMLButtonElement;
    expect(primary.type).toBe("submit");
    const form = screen.getByLabelText("Branch name").closest("form");
    expect(form).not.toBeNull();

    await fireEvent.submit(form!);

    await waitFor(() => expect(mockPost).toHaveBeenCalledTimes(1));
  });

  it("creates only from the primary action", async () => {
    await renderDialog();
    await waitFor(() => expect(repoPicker().textContent).toContain("acme/widget"));
    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));
    await waitFor(() => expect(mockPost).toHaveBeenCalled());
    expect(discardWorkspaceLaunch("ws-new", undefined)).toBeNull();
  });

  it.each([false, true])(
    "retains the selected ACP launch when opening a created workspace (mobile callback: %s)",
    async (mobile) => {
      configuredLaunchTargets = [{ key: "chat", label: "Chat agent", kind: "acp", source: "config", available: true }];
      mockPost.mockResolvedValue({ data: { id: "ws-new", status: "creating" } });
      const onCreated = mobile ? vi.fn() : undefined;
      await renderDialog({ onCreated });
      await waitFor(() => expect(repoPicker().textContent).toContain("acme/widget"));
      await fireEvent.click(screen.getByRole("button", { name: "Create workspace options" }));
      await fireEvent.click(screen.getByRole("menuitem", { name: "Chat agent" }));
      if (onCreated) {
        await waitFor(() => expect(onCreated).toHaveBeenCalledWith("ws-new", undefined));
        expect(mockNavigate).not.toHaveBeenCalled();
      } else {
        await waitFor(() => expect(mockNavigate).toHaveBeenCalledWith("/terminal/ws-new"));
      }
      expect(discardWorkspaceLaunch("ws-new", undefined)).toBe("chat");
    },
  );

  it.each([false, true])("counts creation failures only when an agent was requested: %s", async (launch) => {
    mockPost.mockResolvedValue({ error: { status: 403, title: "Create denied" } });
    await renderDialog();
    const sent = vi.fn();
    await startTestTelemetry(runtimeCapture.current!, sent).ready;
    if (launch) {
      await fireEvent.click(screen.getByRole("button", { name: "Create workspace options" }));
      await fireEvent.click(screen.getByRole("menuitem", { name: "Codex" }));
    } else await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));
    await screen.findByRole("alert");
    if (launch)
      await waitFor(() =>
        expect(sent).toHaveBeenCalledExactlyOnceWith(
          { event: "error_shown", properties: { surface: "web", kind: "workspace_opened" } },
          {},
        ),
      );
    else expect(sent).not.toHaveBeenCalled();
  });

  it("retains an agent choice through suggested-branch retry", async () => {
    mockPost
      .mockResolvedValueOnce({
        error: {
          code: "branchConflict",
          detail: "branch exists",
          details: {
            branch: "spike/thing",
            suggestedBranch: "spike/thing-2",
          },
        },
      })
      .mockResolvedValueOnce({ data: { id: "ws-second" } });
    await renderDialog();
    await fireEvent.click(
      screen.getByRole("button", {
        name: "Create workspace options",
      }),
    );
    await fireEvent.click(screen.getByRole("menuitem", { name: "Codex" }));
    await fireEvent.click(
      await screen.findByRole("button", {
        name: /Use spike\/thing-2/,
      }),
    );
    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));
    await waitFor(() => expect(mockPost).toHaveBeenCalledTimes(2));
    expect(discardWorkspaceLaunch("ws-second", undefined)).toBe("codex");
  });

  it("sends the typed branch name", async () => {
    await renderDialog();
    await waitFor(() => expect(repoPicker().textContent).toContain("acme/widget"));

    await fireEvent.input(screen.getByLabelText("Branch name"), {
      target: { value: "  spike/rate-limits  " },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));

    await waitFor(() => expect(mockPost).toHaveBeenCalledTimes(1));
    const [, options] = mockPost.mock.calls[0] as [string, { body: Record<string, string | number> }];
    expect(options.body).toEqual({ branch: "spike/rate-limits", platform_repo_id: 1001 });
  });

  it("creates against the repo the user picks from the list", async () => {
    await renderDialog();

    await waitFor(() => expect(repoPicker().textContent).toContain("acme/widget"));
    await pickRepo("acme/gadget");
    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));

    await waitFor(() => expect(mockPost).toHaveBeenCalledTimes(1));
    const [, options] = mockPost.mock.calls[0] as [string, { params: { path: Record<string, string> } }];
    expect(options.params.path.name).toBe("gadget");
  });

  it("defaults to the repo work was last started in", async () => {
    await renderDialog();
    await waitFor(() => expect(repoPicker().textContent).toContain("acme/widget"));
    await pickRepo("acme/gadget");
    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));
    await waitFor(() => expect(mockPost).toHaveBeenCalledTimes(1));
    cleanup();

    await renderDialog();
    await waitFor(() => expect(repoPicker().textContent).toContain("acme/gadget"));
  });

  it("restores the last-used repository after a rename and browser reload", async () => {
    await renderDialog();
    await pickRepo("acme/gadget");
    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));
    await waitFor(() => expect(mockNavigate).toHaveBeenCalledWith("/terminal/ws-new"));
    cleanup();
    await Effect.runPromise(runtimeCapture.current!.disposeEffect);
    runtimeCapture.current = makeAppRuntime();
    mockGet.mockResolvedValue({
      data: [repoFixture("acme", "widget", 1001), repoFixture("acme", "gadget-next", 1002)],
    });

    await renderDialog();
    await waitFor(() => expect(repoPicker().textContent).toContain("acme/gadget-next"));
    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));
    await waitFor(() => expect(mockPost).toHaveBeenCalledTimes(2));
    expect(mockPost).toHaveBeenLastCalledWith(
      "/repo/{provider}/{owner}/{name}/workspaces",
      expect.objectContaining({
        params: { path: { provider: "github", owner: "acme", name: "gadget-next" } },
        body: { platform_repo_id: 1002 },
      }),
    );
  });

  it("requires a new choice when the last-used repository route is reused after a reload", async () => {
    await renderDialog();
    await pickRepo("acme/gadget");
    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));
    await waitFor(() => expect(mockNavigate).toHaveBeenCalledWith("/terminal/ws-new"));
    cleanup();
    await Effect.runPromise(runtimeCapture.current!.disposeEffect);
    runtimeCapture.current = makeAppRuntime();
    mockGet.mockResolvedValue({
      data: [repoFixture("acme", "widget", 1001), repoFixture("acme", "gadget", 1999)],
    });

    await renderDialog();
    await waitFor(() => expect(pickerLabel()).not.toContain("Loading repositories"));
    expect((screen.getByRole("button", { name: "Create workspace" }) as HTMLButtonElement).disabled).toBe(true);
    expect(pickerLabel()).not.toContain("acme/gadget");
    expect(pickerLabel()).not.toContain("acme/widget");
    await fireEvent.submit(screen.getByLabelText("Branch name").closest("form")!);
    expect(mockPost).toHaveBeenCalledTimes(1);

    await pickRepo("acme/gadget");
    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));
    await waitFor(() => expect(mockPost).toHaveBeenCalledTimes(2));
    expect(mockPost).toHaveBeenLastCalledWith(
      "/repo/{provider}/{owner}/{name}/workspaces",
      expect.objectContaining({ body: { platform_repo_id: 1999 } }),
    );
  });

  it("prefers the seeded repo over the last used one", async () => {
    await renderDialog();
    await waitFor(() => expect(repoPicker().textContent).toContain("acme/widget"));
    await pickRepo("acme/gadget");
    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));
    await waitFor(() => expect(mockPost).toHaveBeenCalledTimes(1));
    cleanup();

    await renderDialog({
      seedRepo: {
        provider: "github",
        platformHost: "github.com",
        repositoryKey: { kind: "id", id: 1001 },
        owner: "acme",
        name: "widget",
      },
    });
    await waitFor(() => expect(repoPicker().textContent).toContain("acme/widget"));
  });

  it("restores a last-used repository saved with the integer identity format", async () => {
    localStorage.setItem("kenn-forge:workspace:new_repo", "github|github.com|id|1002");
    await renderDialog();

    await waitFor(() => expect(repoPicker().textContent).toContain("acme/gadget"));
  });

  it("creates a Bitbucket Cloud workspace by repository UUID", async () => {
    mockGet.mockResolvedValue({
      data: [repoFixture("acme", "widget", 1001), cloudRepoFixture("team", "cloud-app")],
    });
    await renderDialog();
    await pickRepo("team/cloud-app");
    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));

    await waitFor(() => expect(mockPost).toHaveBeenCalledTimes(1));
    expect(mockPost).toHaveBeenCalledWith(
      "/repo/{provider}/{owner}/{name}/workspaces",
      expect.objectContaining({
        params: { path: { provider: "bitbucket", owner: "team", name: "cloud-app" } },
        body: { bitbucket_repository_uuid: cloudRepositoryUUID },
      }),
    );
  });

  it("restores and seeds a Bitbucket Cloud repository by UUID", async () => {
    mockGet.mockResolvedValue({
      data: [repoFixture("acme", "widget", 1001), cloudRepoFixture("team", "cloud-app")],
    });
    await renderDialog();
    await pickRepo("team/cloud-app");
    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));
    await waitFor(() => expect(mockNavigate).toHaveBeenCalledWith("/terminal/ws-new"));
    cleanup();
    await Effect.runPromise(runtimeCapture.current!.disposeEffect);
    runtimeCapture.current = makeAppRuntime();
    mockGet.mockResolvedValue({
      data: [repoFixture("acme", "widget", 1001), cloudRepoFixture("team", "cloud-app-next")],
    });

    await renderDialog();
    await waitFor(() => expect(repoPicker().textContent).toContain("team/cloud-app-next"));
    cleanup();

    localStorage.clear();
    await renderDialog({
      seedRepo: {
        provider: "bitbucket",
        platformHost: "bitbucket.org",
        repositoryKey: { kind: "uuid", uuid: cloudRepositoryUUID },
        owner: "team",
        name: "cloud-app",
      },
    });
    await waitFor(() => expect(repoPicker().textContent).toContain("team/cloud-app-next"));
    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));
    await waitFor(() => expect(mockPost).toHaveBeenCalledTimes(2));
    expect(mockPost).toHaveBeenLastCalledWith(
      "/repo/{provider}/{owner}/{name}/workspaces",
      expect.objectContaining({ body: { bitbucket_repository_uuid: cloudRepositoryUUID } }),
    );
  });

  it("requires a new choice for a saved preference without a stable repository ID", async () => {
    localStorage.setItem("kenn-forge:workspace:new_repo", "github/github.com/acme/widget");
    await renderDialog();

    await waitFor(() => expect(pickerLabel()).not.toContain("Loading repositories"));
    expect((screen.getByRole("button", { name: "Create workspace" }) as HTMLButtonElement).disabled).toBe(true);
    expect(pickerLabel()).not.toContain("acme/widget");
    await pickRepo("acme/widget");
    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));
    await waitFor(() => expect(mockPost).toHaveBeenCalledTimes(1));
  });

  it("preselects the seeded repo", async () => {
    await renderDialog({
      seedRepo: {
        provider: "github",
        platformHost: "github.com",
        repositoryKey: { kind: "id", id: 1002 },
        owner: "acme",
        name: "gadget",
      },
    });

    await waitFor(() => expect(repoPicker().textContent).toContain("acme/gadget"));
  });

  it("preselects a renamed seeded repo and creates using its current route", async () => {
    mockGet.mockResolvedValue({
      data: [repoFixture("acme", "gadget", 1999), repoFixture("team", "gadget-next", 1002)],
    });
    await renderDialog({
      seedRepo: {
        provider: "gh",
        platformHost: "github.com",
        repositoryKey: { kind: "id", id: 1002 },
        owner: "acme",
        name: "gadget",
      },
    });

    await waitFor(() => expect(repoPicker().textContent).toContain("team/gadget-next"));
    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));
    await waitFor(() =>
      expect(mockPost).toHaveBeenCalledWith(
        "/repo/{provider}/{owner}/{name}/workspaces",
        expect.objectContaining({
          params: { path: { provider: "github", owner: "team", name: "gadget-next" } },
          body: { platform_repo_id: 1002 },
        }),
      ),
    );
  });

  it("requires an explicit choice when the seeded repo is not offered", async () => {
    // A seed that no longer resolves (for example a repository hidden from
    // the UI) must not silently divert the workspace to another repository,
    // even when a last-used repo is remembered.
    localStorage.setItem("kenn-forge:workspace:new_repo", "github|github.com|id|1002");
    await renderDialog({
      seedRepo: {
        provider: "github",
        platformHost: "github.com",
        repositoryKey: { kind: "id", id: 1005 },
        owner: "acme",
        name: "concealed",
      },
    });

    await waitFor(() =>
      expect((screen.getByRole("button", { name: "Create workspace" }) as HTMLButtonElement).disabled).toBe(true),
    );
    expect(pickerLabel()).not.toContain("acme/widget");
    expect(pickerLabel()).not.toContain("acme/gadget");
  });

  it("does not preselect a replacement for the repository of the current workspace", async () => {
    await renderDialog({
      seedRepo: {
        provider: "github",
        platformHost: "github.com",
        repositoryKey: { kind: "id", id: 1006 },
        owner: "acme",
        name: "widget",
      },
    });
    await waitFor(() => expect(pickerLabel()).not.toContain("Loading repositories"));
    expect((screen.getByRole("button", { name: "Create workspace" }) as HTMLButtonElement).disabled).toBe(true);
    expect(pickerLabel()).not.toContain("acme/widget");
  });

  it.each(["", "github|github.com|id|1002"])(
    "requires a choice for an inactive workspace seed without a repository ID (saved: %s)",
    async (lastUsed) => {
      if (lastUsed) localStorage.setItem("kenn-forge:workspace:new_repo", lastUsed);
      mockGet.mockResolvedValue({
        data: [repoFixture("acme", "widget", 1999), repoFixture("acme", "gadget", 1002)],
      });
      // An inactive repository's workspace keeps its route in the sidebar,
      // but its snapshot no longer includes the repository's stable ID.
      await renderDialog({
        seedRepo: { provider: "github", platformHost: "github.com", owner: "acme", name: "widget" },
      });

      await waitFor(() => expect(pickerLabel()).not.toContain("Loading repositories"));
      expect((screen.getByRole("button", { name: "Create workspace" }) as HTMLButtonElement).disabled).toBe(true);
      expect(repoPicker().textContent).toContain("Select a repository");
      expect(pickerLabel()).not.toContain("acme/widget");
      expect(pickerLabel()).not.toContain("acme/gadget");
      await fireEvent.submit(screen.getByLabelText("Branch name").closest("form")!);
      expect(mockPost).not.toHaveBeenCalled();

      await pickRepo("acme/widget");
      await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));
      await waitFor(() => expect(mockPost).toHaveBeenCalledTimes(1));
      expect(mockPost).toHaveBeenCalledWith(
        "/repo/{provider}/{owner}/{name}/workspaces",
        expect.objectContaining({
          params: { path: { provider: "github", owner: "acme", name: "widget" } },
          body: { platform_repo_id: 1999 },
        }),
      );
    },
  );

  it("keeps requiring a choice for an unavailable seed after switching sources", async () => {
    // The seed promise holds across source switches: leaving for Kata and
    // returning to the repository source must not divert to the last-used
    // or first repository when the seed is still unavailable.
    localStorage.setItem("kenn-forge:workspace:new_repo", "github|github.com|id|1002");
    await renderDialog({
      seedRepo: {
        provider: "github",
        platformHost: "github.com",
        repositoryKey: { kind: "id", id: 1005 },
        owner: "acme",
        name: "concealed",
      },
    });
    await waitFor(() =>
      expect((screen.getByRole("button", { name: "Create workspace" }) as HTMLButtonElement).disabled).toBe(true),
    );

    await fireEvent.click(screen.getByRole("button", { name: "Kata issue" }));
    await fireEvent.click(screen.getByRole("button", { name: "Repository" }));
    await waitFor(() => expect(mockGet.mock.calls.filter((c) => c[0] === "/repos")).toHaveLength(2));

    // Once the reload settles, a wrong automatic selection would surface in
    // the picker trigger and enable submission. The trigger renders as a
    // button while closed and a combobox while open, so accept either.
    await waitFor(() => {
      const trigger =
        screen.queryByRole("button", { name: /^Filter repositories: / }) ??
        screen.getByRole("combobox", { name: "Filter repositories" });
      const label = trigger.querySelector(".kit-typeahead__value-label")?.textContent ?? "";
      expect(label).not.toContain("Loading repositories");
      expect(label).not.toContain("acme/gadget");
      expect((screen.getByRole("button", { name: "Create workspace" }) as HTMLButtonElement).disabled).toBe(true);
    });
  });

  it("accepts the current Kata API schema", async () => {
    mockGet.mockImplementation((path: string) => {
      if (path === "/repos") return Promise.resolve({ data: [repoFixture("acme", "widget", 1001)] });
      if (path === "/kata/daemons") {
        return Promise.resolve({
          data: {
            daemons: [
              {
                id: "current",
                url: "http://current",
                health: "connected",
                auth: "none",
                default: true,
                api_schema_version: "0.13.0",
              },
            ],
          },
        });
      }
      throw new Error(`unexpected GET ${path}`);
    });
    await renderDialog();

    await fireEvent.click(screen.getByRole("button", { name: "Kata issue" }));
    const search = (await screen.findByRole("searchbox", { name: "Search Kata issues" })) as HTMLInputElement;
    await waitFor(() => expect(search.disabled).toBe(false));
  });

  const connectedDaemon = {
    id: "local",
    url: "http://local",
    auth: "none",
    default: true,
    api_schema_version: "0.13.0",
    health: "connected",
  };
  it.each([
    {
      name: "rechecks a stopped Kata daemon from its hint",
      firstRead: () => ({
        data: {
          daemons: [
            { ...connectedDaemon, health: "unreachable", hint: "local daemon not running; run `kata daemon start`" },
          ],
        },
      }),
      findAlert: () => screen.findByText(/local daemon not running/),
    },
    {
      name: "names the Kata daemon recheck Check again when the daemon list fails",
      firstRead: () => {
        throw new Error("kata unavailable");
      },
      findAlert: async () => {
        const alert = await screen.findByRole("alert");
        expect(alert.textContent).toContain("kata unavailable");
        return alert;
      },
    },
  ])("$name", async ({ firstRead, findAlert }) => {
    let daemonReads = 0;
    mockGet.mockImplementation((path: string) => {
      if (path === "/repos") return Promise.resolve({ data: [repoFixture("acme", "widget", 1001)] });
      if (path === "/kata/daemons") {
        daemonReads += 1;
        if (daemonReads > 1) return Promise.resolve({ data: { daemons: [connectedDaemon] } });
        try {
          return Promise.resolve(firstRead());
        } catch (err) {
          return Promise.reject(err);
        }
      }
      throw new Error(`unexpected GET ${path}`);
    });
    await renderDialog();

    await fireEvent.click(screen.getByRole("button", { name: "Kata issue" }));
    const alert = await findAlert();
    await fireEvent.click(within(alert).getByRole("button", { name: "Check again" }));

    const search = (await screen.findByRole("searchbox", { name: "Search Kata issues" })) as HTMLInputElement;
    await waitFor(() => expect(search.disabled).toBe(false));
    expect(daemonReads).toBe(2);
  });

  it("routes non-default hosts through the host-scoped path", async () => {
    mockGet.mockResolvedValue({ data: [repoFixture("acme", "widget", 1001, "git.example.test", "forgejo")] });
    await renderDialog();

    await waitFor(() => expect(repoPicker().textContent).toContain("acme/widget"));
    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));

    await waitFor(() => expect(mockPost).toHaveBeenCalledTimes(1));
    const [path, options] = mockPost.mock.calls[0] as [string, { params: { path: Record<string, string> } }];
    expect(path).toBe("/host/{platform_host}/repo/{provider}/{owner}/{name}/workspaces");
    expect(options.params.path.platform_host).toBe("git.example.test");
  });

  it("creates and opens repository workspaces on the selected spoke", async () => {
    mockGet.mockImplementation((path: string) => {
      if (path === "/repos") return Promise.resolve({ data: [repoFixture("acme", "widget", 1001)] });
      if (path === "/snapshot") {
        return Promise.resolve({
          data: {
            hosts: [
              {
                configKey: "hub-node",
                federationRole: "hub",
                kind: "self",
                name: "Studio hub",
                operationAvailability: { workspaceWrite: { available: true } },
              },
              {
                configKey: "build-node",
                federationRole: "spoke",
                kind: "remote",
                name: "Build spoke",
                operationAvailability: { workspaceWrite: { available: true } },
              },
            ],
          },
        });
      }
      throw new Error(`unexpected GET ${path}`);
    });
    await renderDialog();

    const machine = await screen.findByRole("combobox", {
      name: "Workspace machine: Studio hub (this machine)",
    });
    await fireEvent.click(machine);
    await fireEvent.click(screen.getByRole("option", { name: "Build spoke" }));
    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));

    await waitFor(() => expect(mockPost).toHaveBeenCalledTimes(1));
    const [path, options] = mockPost.mock.calls[0] as [
      string,
      { params: { path: Record<string, string> }; body: Record<string, string | number> },
    ];
    expect(path).toBe("/fleet/hosts/{host_key}/repo/{provider}/{owner}/{name}/workspaces");
    expect(options.params.path).toEqual({
      host_key: "build-node",
      provider: "github",
      owner: "acme",
      name: "widget",
    });
    expect(options.body).toEqual({ platform_repo_id: 1001 });
    expect(mockNavigate).toHaveBeenCalledWith("/terminal/fleet/build-node/ws-new");
  });

  it("offers T3 Code only for a workspace on this machine", async () => {
    configuredLaunchTargets = [
      ...launchTargets,
      { key: "t3code", label: "T3 Code", kind: "t3code", source: "builtin", available: true },
    ];
    mockGet.mockImplementation((path: string) => {
      if (path === "/repos") return Promise.resolve({ data: [repoFixture("acme", "widget", 1001)] });
      if (path === "/snapshot") {
        return Promise.resolve({
          data: {
            hosts: [
              {
                configKey: "hub-node",
                federationRole: "hub",
                kind: "self",
                name: "Studio hub",
                operationAvailability: { workspaceWrite: { available: true } },
              },
              {
                configKey: "build-node",
                federationRole: "spoke",
                kind: "remote",
                name: "Build spoke",
                operationAvailability: { workspaceWrite: { available: true } },
              },
            ],
          },
        });
      }
      throw new Error(`unexpected GET ${path}`);
    });
    await renderDialog();
    const agentChoices = async () => {
      await fireEvent.click(screen.getByRole("button", { name: "Create workspace options" }));
      const names = screen.getAllByRole("menuitem").map((item) => item.textContent?.trim());
      await fireEvent.keyDown(document.activeElement ?? document.body, { key: "Escape" });
      await waitFor(() => expect(screen.queryByRole("menuitem")).toBeNull());
      return names;
    };

    const machine = await screen.findByRole("combobox", { name: "Workspace machine: Studio hub (this machine)" });
    expect(await agentChoices()).toEqual(["Codex", "T3 Code"]);

    await fireEvent.click(machine);
    await fireEvent.click(screen.getByRole("option", { name: "Build spoke" }));
    expect(await agentChoices()).toEqual(["Codex"]);
  });

  it("defaults a spoke to the fleet member its setting names by origin", async () => {
    preferredTarget = "https://build-b.example.test";
    mockGet.mockImplementation((path: string) => {
      if (path === "/repos") return Promise.resolve({ data: [repoFixture("acme", "widget", 1001)] });
      if (path === "/snapshot") {
        return Promise.resolve({
          data: {
            hosts: [
              {
                configKey: "build-a-node",
                federationRole: "spoke",
                kind: "self",
                name: "build-a",
                baseURL: "https://build-a.example.test",
                operationAvailability: { workspaceWrite: { available: true } },
              },
              {
                configKey: "hub-node",
                federationRole: "hub",
                kind: "remote",
                name: "forge-hub",
                baseURL: "https://forge-hub.example.test",
                operationAvailability: { workspaceWrite: { available: true } },
              },
              {
                configKey: "build-b-node",
                federationRole: "spoke",
                kind: "remote",
                name: "build-b",
                baseURL: "https://build-b.example.test",
                operationAvailability: { workspaceWrite: { available: true } },
              },
            ],
          },
        });
      }
      throw new Error(`unexpected GET ${path}`);
    });
    await renderDialog();

    const machine = await screen.findByRole("combobox", { name: "Workspace machine: build-b" });
    await fireEvent.click(machine);
    expect(screen.getAllByRole("option").map((option) => option.textContent?.trim())).toEqual([
      "build-a (this machine)",
      "forge-hub",
      "build-b",
    ]);
    await fireEvent.click(screen.getByRole("option", { name: "build-b" }));
    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));

    await waitFor(() => expect(mockPost).toHaveBeenCalledTimes(1));
    expect(itemAt(mockPost.mock.calls, 0)[0]).toBe("/fleet/hosts/{host_key}/repo/{provider}/{owner}/{name}/workspaces");
    expect(itemAt(mockPost.mock.calls, 0)[1]).toMatchObject({ params: { path: { host_key: "build-b-node" } } });
    expect(mockNavigate).toHaveBeenCalledWith("/terminal/fleet/build-b-node/ws-new");
  });

  it("states an unresolved origin default in the machine picker while the fleet loads, and offers Check again when it fails", async () => {
    preferredTarget = "https://build-b.example.test";
    const snapshot = Promise.withResolvers<unknown>();
    mockGet.mockImplementation((path: string) =>
      path === "/snapshot" ? snapshot.promise : Promise.resolve({ data: [repoFixture("acme", "widget", 1001)] }),
    );
    await renderDialog();
    await screen.findByRole("combobox", { name: /Workspace machine:.*checking/i });
    expect(screen.queryByRole("alert")).toBeNull();
    expect((screen.getByRole("button", { name: "Create workspace" }) as HTMLButtonElement).disabled).toBe(true);
    snapshot.reject(new Error("snapshot unavailable"));
    await screen.findByRole("combobox", { name: /Workspace machine:.*status unavailable/i });
    const alert = await screen.findByRole("alert");
    // The picker already says the status is unavailable; the alert says what failed.
    expect(alert.textContent).toContain("Couldn't read your default machine's status.");
    expect(alert.textContent).not.toContain("status unavailable");
    expect(within(alert).getByRole("button", { name: "Check again" })).toBeTruthy();
    expect((screen.getByRole("button", { name: "Create workspace" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("explains an origin default the loaded fleet does not contain", async () => {
    preferredTarget = "https://gone.example.test";
    mockGet.mockImplementation((path: string) =>
      Promise.resolve({
        data: path === "/snapshot" ? { hosts: [] } : [repoFixture("acme", "widget", 1001)],
      }),
    );
    await renderDialog();
    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toContain(
      "Your default machine, https://gone.example.test, is not in this fleet. Choose another machine.",
    );
  });

  it("keeps the not-in-this-fleet block and its Check again when the recheck fails", async () => {
    preferredTarget = "https://gone.example.test";
    mockGet.mockImplementation((path: string) =>
      Promise.resolve({
        data: path === "/snapshot" ? { hosts: [] } : [repoFixture("acme", "widget", 1001)],
      }),
    );
    await renderDialog();
    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toContain("is not in this fleet");
    const snapshotReads = () => mockGet.mock.calls.filter(([path]) => path === "/snapshot").length;
    const before = snapshotReads();
    mockGet.mockImplementation((path: string) =>
      path === "/snapshot"
        ? Promise.reject(new Error("snapshot unavailable"))
        : Promise.resolve({ data: [repoFixture("acme", "widget", 1001)] }),
    );
    await fireEvent.click(within(alert).getByRole("button", { name: "Check again" }));
    await waitFor(() => expect(snapshotReads()).toBeGreaterThan(before));

    await waitFor(() => expect(screen.getByRole("alert").textContent).toContain("Couldn't check again."));
    const after = screen.getByRole("alert");
    expect(after.textContent).toContain("is not in this fleet");
    expect(within(after).getByRole("button", { name: "Check again" })).toBeTruthy();
    expect((screen.getByRole("button", { name: "Create workspace" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("uses the preferred devbox and keeps its target separate from fleet peers", async () => {
    preferredTarget = "devbox:compute-a";
    mockGet.mockImplementation((path: string) =>
      Promise.resolve({
        data:
          path === "/snapshot"
            ? {
                hosts: [
                  {
                    configKey: "hub",
                    federationRole: "hub",
                    kind: "self",
                    name: "Hub",
                    operationAvailability: { workspaceWrite: { available: true } },
                  },
                  {
                    configKey: "devbox:compute-a",
                    federationRole: "devbox",
                    kind: "devbox",
                    name: "Compute A",
                    operationAvailability: { workspaceWrite: { available: true } },
                  },
                ],
              }
            : [repoFixture("acme", "widget", 1001)],
      }),
    );
    await renderDialog();
    await screen.findByRole("combobox", { name: /Workspace machine: Compute A \(devbox\)/ });
    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));
    await waitFor(() => expect(mockPost).toHaveBeenCalledTimes(1));
    expect(itemAt(mockPost.mock.calls, 0)[0]).toBe("/devboxes/{connection_id}/workspaces");
    expect(itemAt(mockPost.mock.calls, 0)[1]).toMatchObject({
      params: { path: { connection_id: "compute-a" } },
      body: { provider: "github", owner: "acme", name: "widget", platform_repo_id: 1001 },
    });
    expect(mockNavigate).toHaveBeenCalledWith("/terminal/fleet/devbox%3Acompute-a/ws-new");
  });

  it("submits the preferred devbox before fleet discovery and retains its submitted destination", async () => {
    preferredTarget = "devbox:compute-a";
    const snapshot = Promise.withResolvers<unknown>();
    const created = Promise.withResolvers<unknown>();
    mockGet.mockImplementation((path: string) =>
      path === "/snapshot" ? snapshot.promise : Promise.resolve({ data: [repoFixture("acme", "widget", 1001)] }),
    );
    mockPost.mockReturnValue(created.promise);
    const onCreated = vi.fn();
    const view = await renderDialog({ onCreated });
    await waitFor(() => expect(repoPicker().textContent).toContain("acme/widget"));
    expect(screen.getByRole("combobox", { name: /Workspace machine:.*checking/i })).toBeTruthy();
    expect((screen.getByRole("button", { name: "Create workspace" }) as HTMLButtonElement).disabled).toBe(false);
    await fireEvent.click(screen.getByRole("button", { name: "Create workspace options" }));
    await fireEvent.click(screen.getByRole("menuitem", { name: "Codex" }));
    await waitFor(() =>
      expect(mockPost).toHaveBeenCalledWith(
        "/devboxes/{connection_id}/workspaces",
        expect.objectContaining({
          params: { path: { connection_id: "compute-a" } },
          body: {
            provider: "github",
            platform_host: "github.com",
            owner: "acme",
            name: "widget",
            platform_repo_id: 1001,
          },
        }),
      ),
    );
    await view.rerender({ open: false });
    preferredTarget = "";
    await view.rerender({ open: true });
    created.resolve({ data: { id: "ws-devbox" } });
    await waitFor(() => expect(discardWorkspaceLaunch("ws-devbox", "devbox:compute-a")).toBe("codex"));
    expect(onCreated).not.toHaveBeenCalled();
    snapshot.resolve({ data: { hosts: [] } });
  });

  it("keeps an explicit local choice when the delayed preferred-machine lookup completes", async () => {
    preferredTarget = "devbox:compute-a";
    const snapshot = Promise.withResolvers<unknown>();
    mockGet.mockImplementation((path: string) =>
      path === "/snapshot" ? snapshot.promise : Promise.resolve({ data: [repoFixture("acme", "widget", 1001)] }),
    );
    await renderDialog();
    await waitFor(() => expect(repoPicker().textContent).toContain("acme/widget"));
    await fireEvent.click(screen.getByRole("combobox", { name: /Workspace machine:/ }));
    await fireEvent.click(screen.getByRole("option", { name: "This Forge machine" }));
    expect((screen.getByRole("button", { name: "Create workspace" }) as HTMLButtonElement).disabled).toBe(false);
    snapshot.resolve({
      data: {
        hosts: [
          {
            configKey: "hub",
            kind: "self",
            federationRole: "hub",
            name: "Studio",
            operationAvailability: { workspaceWrite: { available: true } },
          },
          {
            configKey: "devbox:compute-a",
            kind: "devbox",
            name: "Compute A",
            operationAvailability: { workspaceWrite: { available: true } },
          },
        ],
      },
    });
    await screen.findByRole("combobox", { name: "Workspace machine: Studio (this machine)" });
    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));
    await waitFor(() =>
      expect(mockPost).toHaveBeenCalledWith(
        "/repo/{provider}/{owner}/{name}/workspaces",
        expect.objectContaining({ params: { path: { provider: "github", owner: "acme", name: "widget" } } }),
      ),
    );
  });

  it("restores cached unavailable machines while refreshing and blocks a freshly removed choice", async () => {
    const snapshot = Promise.withResolvers<unknown>();
    let refreshing = false;
    mockGet.mockImplementation((path: string) =>
      path === "/snapshot"
        ? refreshing
          ? snapshot.promise
          : Promise.resolve({
              data: {
                hosts: [
                  {
                    configKey: "hub",
                    kind: "self",
                    federationRole: "hub",
                    name: "Studio",
                    operationAvailability: { workspaceWrite: { available: true } },
                  },
                  {
                    configKey: "devbox:compute-a",
                    kind: "devbox",
                    name: "Compute A",
                    operationAvailability: {
                      workspaceWrite: { available: false, unavailableReason: "Devbox is in maintenance" },
                    },
                  },
                ],
              },
            })
        : Promise.resolve({ data: [repoFixture("acme", "widget", 1001)] }),
    );
    const view = await renderDialog();
    await screen.findByRole("combobox", { name: "Workspace machine: Studio (this machine)" });
    view.unmount();
    refreshing = true;
    await renderDialog();
    await fireEvent.click(await screen.findByRole("combobox", { name: "Workspace machine: Studio (this machine)" }));
    await fireEvent.click(screen.getByRole("option", { name: "Compute A (devbox)" }));
    await screen.findByRole("combobox", { name: "Workspace machine: Compute A (devbox)" });
    expect((screen.getByRole("button", { name: "Create workspace" }) as HTMLButtonElement).disabled).toBe(false);
    snapshot.resolve({
      data: {
        hosts: [
          {
            configKey: "hub",
            kind: "self",
            federationRole: "hub",
            name: "Studio",
            operationAvailability: { workspaceWrite: { available: true } },
          },
        ],
      },
    });
    await waitFor(() =>
      expect((screen.getByRole("button", { name: "Create workspace" }) as HTMLButtonElement).disabled).toBe(true),
    );
    await fireEvent.submit(screen.getByLabelText("Branch name").closest("form")!);
    expect(mockPost).not.toHaveBeenCalled();
  });

  it("blocks an unsupported repository on the preferred devbox before discovery completes", async () => {
    preferredTarget = "devbox:compute-a";
    const snapshot = Promise.withResolvers<unknown>();
    mockGet.mockImplementation((path: string) =>
      path === "/snapshot"
        ? snapshot.promise
        : Promise.resolve({ data: [repoFixture("acme", "widget", 1001, "gitlab.com", "gitlab")] }),
    );
    await renderDialog();
    await screen.findByText(/Devboxes currently support only github.com/);
    expect((screen.getByRole("button", { name: "Create workspace" }) as HTMLButtonElement).disabled).toBe(true);
    await fireEvent.submit(screen.getByLabelText("Branch name").closest("form")!);
    expect(mockPost).not.toHaveBeenCalled();
    snapshot.resolve({ data: { hosts: [] } });
  });

  it("uses a newly saved devbox absent from cached hosts while refresh is pending or fails", async () => {
    const snapshot = Promise.withResolvers<unknown>();
    let refreshing = false;
    mockGet.mockImplementation((path: string) =>
      path === "/snapshot"
        ? refreshing
          ? snapshot.promise
          : Promise.resolve({ data: { hosts: [] } })
        : Promise.resolve({ data: [repoFixture("acme", "widget", 1001)] }),
    );
    const view = await renderDialog();
    await waitFor(() => expect(repoPicker().textContent).toContain("acme/widget"));
    view.unmount();
    preferredTarget = "devbox:added";
    refreshing = true;
    await renderDialog();
    await screen.findByRole("combobox", { name: /Workspace machine:.*checking/i });
    expect((screen.getByRole("button", { name: "Create workspace" }) as HTMLButtonElement).disabled).toBe(false);
    snapshot.reject(new Error("snapshot unavailable"));
    await screen.findByRole("combobox", { name: /Workspace machine:.*status unavailable/i });
    expect((screen.getByRole("button", { name: "Create workspace" }) as HTMLButtonElement).disabled).toBe(false);
    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));
    await waitFor(() =>
      expect(mockPost).toHaveBeenCalledWith(
        "/devboxes/{connection_id}/workspaces",
        expect.objectContaining({ params: { path: { connection_id: "added" } } }),
      ),
    );
  });

  it.each([
    ["with no cached machine list", false],
    ["with a cached machine list on reopen", true],
  ])("offers Check again after fleet status fails %s, then creates on the saved node ID", async (_name, cached) => {
    const nodeID = "0123456789abcdef0123456789abcdef";
    preferredTarget = nodeID;
    let fleetUp = cached;
    mockGet.mockImplementation((path: string) => {
      if (path === "/repos") {
        return Promise.resolve({ data: [repoFixture("acme", "widget", 1001), repoFixture("acme", "gadget", 1002)] });
      }
      if (path !== "/snapshot") throw new Error(`unexpected GET ${path}`);
      if (!fleetUp) return Promise.reject(new Error("snapshot unavailable"));
      return Promise.resolve({
        data: {
          hosts: [
            {
              configKey: "hub-node",
              federationRole: "hub",
              kind: "self",
              name: "Studio hub",
              operationAvailability: { workspaceWrite: { available: true } },
            },
            {
              configKey: nodeID,
              federationRole: "spoke",
              kind: "remote",
              name: "Build spoke",
              operationAvailability: { workspaceWrite: { available: true } },
            },
          ],
        },
      });
    });
    const view = await renderDialog();
    if (cached) {
      await screen.findByRole("combobox", { name: "Workspace machine: Build spoke" });
      view.unmount();
      fleetUp = false;
      await renderDialog();
    }
    const status = await screen.findByRole("status");
    expect(status.textContent).toContain("Couldn't read its status");
    // The failed refresh leaves the cached host in place on reopen; without a cache the label says status unavailable.
    if (cached) screen.getByRole("combobox", { name: "Workspace machine: Build spoke" });
    else await screen.findByRole("combobox", { name: /Workspace machine:.*status unavailable/i });
    expect((screen.getByRole("button", { name: "Create workspace" }) as HTMLButtonElement).disabled).toBe(false);

    fleetUp = true;
    await fireEvent.click(within(status).getByRole("button", { name: "Check again" }));
    await screen.findByRole("combobox", { name: "Workspace machine: Build spoke" });
    expect(screen.queryByText(/Couldn't read its status/)).toBeNull();
    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));

    await waitFor(() => expect(mockPost).toHaveBeenCalledTimes(1));
    expect(itemAt(mockPost.mock.calls, 0)[0]).toBe("/fleet/hosts/{host_key}/repo/{provider}/{owner}/{name}/workspaces");
    expect(itemAt(mockPost.mock.calls, 0)[1]).toMatchObject({ params: { path: { host_key: nodeID } } });
  });

  it.each([
    ["github", "github.com", false, "Devbox is in maintenance"],
    ["github", "github.example.com", true, "Devboxes currently support only github.com"],
    ["gitlab", "gitlab.com", true, "Devboxes currently support only github.com"],
    ["forgejo", "code.example.com", true, "Devboxes currently support only github.com"],
    ["gitea", "git.example.com", true, "Devboxes currently support only github.com"],
  ])("blocks an unavailable devbox for %s at %s (workspaceWrite=%s)", async (provider, host, available, reason) => {
    preferredTarget = "devbox:compute-a";
    mockGet.mockImplementation((path: string) =>
      Promise.resolve({
        data:
          path === "/snapshot"
            ? {
                hosts: [
                  {
                    configKey: "local",
                    federationRole: "hub",
                    kind: "self",
                    name: "Laptop",
                    operationAvailability: { workspaceWrite: { available: true } },
                  },
                  {
                    configKey: preferredTarget,
                    federationRole: "devbox",
                    kind: "devbox",
                    name: "Compute A",
                    operationAvailability: { workspaceWrite: { available, unavailableReason: reason } },
                  },
                ],
              }
            : [repoFixture("acme", "widget", 1001, host, provider)],
      }),
    );
    await renderDialog();
    await screen.findByRole("combobox", { name: /Workspace machine: Compute A \(devbox\)/ });
    await waitFor(() =>
      expect((screen.getByRole("button", { name: "Create workspace" }) as HTMLButtonElement).disabled).toBe(true),
    );
    expect(screen.getByText(new RegExp(reason))).toBeTruthy();
    // Enter/form submission must respect the same gate as the split button.
    await fireEvent.submit(screen.getByLabelText("Branch name").closest("form")!);
    expect(mockPost).not.toHaveBeenCalled();
  });

  it("does not create locally when the preferred devbox is unavailable", async () => {
    preferredTarget = "devbox:missing";
    await renderDialog();
    await waitFor(() => expect(repoPicker().textContent).toContain("acme/widget"));
    expect((screen.getByRole("button", { name: "Create workspace" }) as HTMLButtonElement).disabled).toBe(true);
    expect(screen.getByText(/Your selected machine is unavailable/)).toBeTruthy();
    expect(mockPost).not.toHaveBeenCalled();
  });

  it("offers the suggested branch when the requested one already exists", async () => {
    mockPost.mockResolvedValue({
      error: {
        code: "branchConflict",
        detail: "A local branch with the requested name already exists.",
        details: { branch: "spike/thing", suggestedBranch: "spike/thing-2" },
      },
    });
    await renderDialog();
    await waitFor(() => expect(repoPicker().textContent).toContain("acme/widget"));

    await fireEvent.input(screen.getByLabelText("Branch name"), {
      target: { value: "spike/thing" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));

    const suggestion = await screen.findByRole("button", { name: /Use spike\/thing-2/ });
    expect(mockNavigate).not.toHaveBeenCalled();

    mockPost.mockResolvedValue({ data: { id: "ws-second" } });
    await fireEvent.click(suggestion);
    expect((screen.getByLabelText("Branch name") as HTMLInputElement).value).toBe("spike/thing-2");

    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));
    await waitFor(() => expect(mockPost).toHaveBeenCalledTimes(2));
    const [, options] = mockPost.mock.calls[1] as [string, { body: Record<string, string | number> }];
    expect(options.body).toEqual({ branch: "spike/thing-2", platform_repo_id: 1001 });
  });

  it("creates on the pushed branch with the chosen agent", async () => {
    const conflict = (remote: boolean) => ({
      error: {
        code: "branchConflict",
        detail: `A ${remote ? "pushed" : "local"} branch with the requested name already exists.`,
        details: { remote, branch: "spike/thing", suggestedBranch: "spike/thing-2" },
      },
    });
    mockPost
      .mockResolvedValueOnce(conflict(true))
      .mockResolvedValueOnce(conflict(false))
      .mockResolvedValueOnce(conflict(true))
      .mockResolvedValueOnce({ data: { id: "ws-pushed" } });
    await renderDialog();
    await waitFor(() => expect(repoPicker().textContent).toContain("acme/widget"));
    await fireEvent.input(screen.getByLabelText("Branch name"), { target: { value: "spike/thing" } });
    await fireEvent.click(screen.getByRole("button", { name: "Create workspace options" }));
    await fireEvent.click(screen.getByRole("menuitem", { name: "Codex" }));

    expect(await screen.findByText("A pushed branch with the requested name already exists.")).toBeTruthy();
    expect(
      screen.getByText("Local commits are kept. If pushed changes have diverged, merge or rebase them before pushing."),
    ).toBeTruthy();
    expect(screen.getByRole("button", { name: /Use spike\/thing-2/ })).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Use pushed branch" }));

    expect(
      await screen.findByText("This branch is checked out in another worktree or clashes with a local branch name."),
    ).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Use pushed branch" })).toBeNull();
    expect(screen.getByRole("button", { name: /Use spike\/thing-2/ })).toBeTruthy();

    // Once the branch is free, asking again offers it and creates on it.
    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));
    await fireEvent.click(await screen.findByRole("button", { name: "Use pushed branch" }));

    await waitFor(() => expect(mockPost).toHaveBeenCalledTimes(4));
    const [, options] = mockPost.mock.calls[3] as [string, { body: Record<string, unknown> }];
    expect(options.body).toEqual({ branch: "spike/thing", reuse_existing_branch: true, platform_repo_id: 1001 });
    await waitFor(() => expect(discardWorkspaceLaunch("ws-pushed", undefined)).toBe("codex"));
  });

  it("withdraws the pushed-branch offer when the branch name, repository, or machine changes", async () => {
    mockGet.mockImplementation((path: string) => {
      if (path === "/repos")
        return Promise.resolve({ data: [repoFixture("acme", "widget", 1001), repoFixture("acme", "gadget", 1002)] });
      if (path === "/snapshot") {
        return Promise.resolve({
          data: {
            hosts: [
              {
                configKey: "hub-node",
                federationRole: "hub",
                kind: "self",
                name: "Studio hub",
                operationAvailability: { workspaceWrite: { available: true } },
              },
              {
                configKey: "build-node",
                federationRole: "spoke",
                kind: "remote",
                name: "Build spoke",
                operationAvailability: { workspaceWrite: { available: true } },
              },
            ],
          },
        });
      }
      throw new Error(`unexpected GET ${path}`);
    });
    mockPost.mockResolvedValue({
      error: {
        code: "branchConflict",
        detail: "A pushed branch with the requested name already exists.",
        details: { remote: true, branch: "spike/thing", suggestedBranch: "spike/thing-2" },
      },
    });
    await renderDialog();
    const machine = await screen.findByRole("combobox", {
      name: "Workspace machine: Studio hub (this machine)",
    });
    await fireEvent.input(screen.getByLabelText("Branch name"), { target: { value: "spike/thing" } });
    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));
    await screen.findByRole("button", { name: "Use pushed branch" });

    await fireEvent.input(screen.getByLabelText("Branch name"), { target: { value: "spike/other" } });
    expect(screen.queryByRole("button", { name: "Use pushed branch" })).toBeNull();

    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));
    await screen.findByRole("button", { name: "Use pushed branch" });
    await pickRepo("acme/gadget");
    expect(screen.queryByRole("alert")).toBeNull();

    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));
    await screen.findByRole("button", { name: "Use pushed branch" });
    await fireEvent.click(machine);
    await fireEvent.click(screen.getByRole("option", { name: "Build spoke" }));
    expect(screen.queryByRole("button", { name: "Use pushed branch" })).toBeNull();
  });

  it("keeps the dialog open and reports the failure when the create fails", async () => {
    const onClose = vi.fn();
    mockPost.mockResolvedValue({ error: { detail: "repository not tracked" } });
    await renderDialog({ onClose });
    await waitFor(() => expect(repoPicker().textContent).toContain("acme/widget"));

    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));

    expect((await screen.findByRole("alert")).textContent).toContain("repository not tracked");
    expect(onClose).not.toHaveBeenCalled();
    expect(mockNavigate).not.toHaveBeenCalled();
  });

  it("ignores Escape while Cancel is disabled mid-create", async () => {
    const held = Promise.withResolvers<unknown>();
    mockPost.mockReturnValue(held.promise);
    const onClose = vi.fn();
    await renderDialog({ onClose });
    await waitFor(() => expect(repoPicker().textContent).toContain("acme/widget"));
    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));
    const cancel = screen.getByRole<HTMLButtonElement>("button", { name: "Cancel" });
    await waitFor(() => expect(cancel.disabled).toBe(true));

    await fireEvent.keyDown(document.body, { key: "Escape" });
    expect(onClose).not.toHaveBeenCalled();

    held.resolve({ error: { title: "Failed", status: 500 } });
    await waitFor(() => expect(cancel.disabled).toBe(false));
    await fireEvent.keyDown(document.body, { key: "Escape" });
    expect(onClose).toHaveBeenCalledOnce();
  });

  it("abandons the navigation when the dialog is dismissed mid-create", async () => {
    let resolvePost: (value: unknown) => void = () => {};
    mockPost.mockImplementation(
      () =>
        new Promise((resolve) => {
          resolvePost = resolve;
        }),
    );
    const { rerender } = await renderDialog();
    await waitFor(() => expect(repoPicker().textContent).toContain("acme/widget"));
    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));
    await waitFor(() => expect(mockPost).toHaveBeenCalledTimes(1));

    // The owner can close the dialog while a create is in flight, so the
    // created workspace must not yank the user away.
    await rerender({ open: false });
    resolvePost({ data: { id: "ws-new" } });
    // The abandoned create still remembers the repo just before it skips navigation.
    await waitFor(() => expect(localStorage.getItem("kenn-forge:workspace:new_repo")).not.toBeNull());

    expect(mockNavigate).not.toHaveBeenCalled();
  });

  it("publishes an agent choice from a stale dialog session without affecting the fresh session", async () => {
    let resolveStale: (value: unknown) => void = () => {};
    mockPost.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolveStale = resolve;
        }),
    );
    const onCreated = vi.fn();
    const { rerender } = await renderDialog({ onCreated });
    await waitFor(() => expect(repoPicker().textContent).toContain("acme/widget"));
    await fireEvent.click(screen.getByRole("button", { name: "Create workspace options" }));
    await fireEvent.click(screen.getByRole("menuitem", { name: "Codex" }));
    await waitFor(() => expect(mockPost).toHaveBeenCalledTimes(1));

    await rerender({ open: false, onCreated });
    await rerender({ open: true, onCreated });
    await waitFor(() => expect(repoPicker().textContent).toContain("acme/widget"));

    resolveStale({ data: { id: "ws-stale" } });

    await waitFor(() => expect(discardWorkspaceLaunch("ws-stale", undefined)).toBe("codex"));
    expect(mockNavigate).not.toHaveBeenCalled();
    expect(onCreated).not.toHaveBeenCalled();

    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));
    await waitFor(() => expect(onCreated).toHaveBeenCalledWith("ws-new", undefined));
    expect(discardWorkspaceLaunch("ws-new", undefined)).toBeNull();
  });

  it("keeps the form locked when a stale create resolves under a newer one", async () => {
    const resolvers: ((value: unknown) => void)[] = [];
    mockPost.mockImplementation(
      () =>
        new Promise((resolve) => {
          resolvers.push(resolve);
        }),
    );
    const { rerender } = await renderDialog();
    await waitFor(() => expect(repoPicker().textContent).toContain("acme/widget"));
    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));
    await waitFor(() => expect(mockPost).toHaveBeenCalledTimes(1));

    // Dismiss mid-create, reopen, and start a second create; the first request
    // is still outstanding.
    await rerender({ open: false });
    await rerender({ open: true });
    await waitFor(() => expect(repoPicker().textContent).toContain("acme/widget"));
    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));
    await waitFor(() => expect(mockPost).toHaveBeenCalledTimes(2));

    resolvers[0]?.({ data: { id: "ws-stale" } });
    await waitFor(() => expect(localStorage.getItem("kenn-forge:workspace:new_repo")).not.toBeNull());

    // The second create still owns the dialog, so the form stays locked (the
    // submit button still reads "Creating…") and no third request can fire.
    const submit = screen.getByRole("button", { name: "Creating…" }) as HTMLButtonElement;
    expect(submit.disabled).toBe(true);
    await fireEvent.click(submit);
    expect(mockPost).toHaveBeenCalledTimes(2);
    expect(mockNavigate).not.toHaveBeenCalled();
  });

  it("restores repository choices on reopen and preserves a new selection during refresh", async () => {
    const { rerender } = await renderDialog();
    await waitFor(() => expect(repoPicker().textContent).toContain("acme/widget"));
    await rerender({ open: false });

    const response = Promise.withResolvers<unknown>();
    mockGet.mockImplementation((path: string) =>
      path === "/repos" ? response.promise : Promise.resolve({ data: { hosts: [] } }),
    );
    await rerender({ open: true });

    await waitFor(() => expect(repoPicker().textContent).toContain("acme/widget"));
    await pickRepo("acme/gadget");

    response.resolve({ data: [repoFixture("acme", "new-repo", 1003), repoFixture("acme", "gadget", 1002)] });
    await fireEvent.click(repoPicker());
    await screen.findByRole("option", { name: /acme\/new-repo/ });
    await fireEvent.keyDown(screen.getByRole("combobox", { name: "Filter repositories" }), { key: "Escape" });
    expect(repoPicker().textContent).toContain("acme/gadget");
    expect(mockPost).not.toHaveBeenCalled();
  });

  it("preserves a cached repository choice through a rename during refresh", async () => {
    const { rerender } = await renderDialog();
    await waitFor(() => expect(repoPicker().textContent).toContain("acme/widget"));
    await rerender({ open: false });
    const response = Promise.withResolvers<unknown>();
    mockGet.mockImplementation((path: string) =>
      path === "/repos" ? response.promise : Promise.resolve({ data: { hosts: [] } }),
    );
    await rerender({ open: true });
    await waitFor(() => expect(repoPicker().textContent).toContain("acme/widget"));
    await pickRepo("acme/gadget");

    response.resolve({
      data: [
        repoFixture("acme", "widget", 1001),
        repoFixture("acme", "gadget", 1999),
        repoFixture("moved", "gadget-next", 1002),
      ],
    });
    await waitFor(() => expect(repoPicker().textContent).toContain("moved/gadget-next"));
    expect((screen.getByRole("button", { name: "Create workspace" }) as HTMLButtonElement).disabled).toBe(false);
    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));
    await waitFor(() => expect(mockPost).toHaveBeenCalledTimes(1));
    expect(mockPost).toHaveBeenCalledWith(
      "/repo/{provider}/{owner}/{name}/workspaces",
      expect.objectContaining({
        params: { path: { provider: "github", owner: "moved", name: "gadget-next" } },
        body: { platform_repo_id: 1002 },
      }),
    );
  });

  it("clears a cached selection when the same route belongs to a different repository", async () => {
    const { rerender } = await renderDialog();
    await waitFor(() => expect(repoPicker().textContent).toContain("acme/widget"));
    await rerender({ open: false });
    const response = Promise.withResolvers<unknown>();
    mockGet.mockImplementation((path: string) =>
      path === "/repos" ? response.promise : Promise.resolve({ data: { hosts: [] } }),
    );
    await rerender({ open: true });
    await waitFor(() => expect(repoPicker().textContent).toContain("acme/widget"));

    response.resolve({ data: [repoFixture("acme", "widget", 1999)] });
    await waitFor(() =>
      expect((screen.getByRole("button", { name: "Create workspace" }) as HTMLButtonElement).disabled).toBe(true),
    );
    expect(pickerLabel()).not.toContain("acme/widget");
    expect(mockPost).not.toHaveBeenCalled();

    await pickRepo("acme/widget");
    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));
    await waitFor(() =>
      expect(mockPost).toHaveBeenCalledWith(
        "/repo/{provider}/{owner}/{name}/workspaces",
        expect.objectContaining({ body: { platform_repo_id: 1999 } }),
      ),
    );
  });

  it("submits the cached repository ID while catalog refresh is pending", async () => {
    const { rerender } = await renderDialog();
    await waitFor(() => expect(repoPicker().textContent).toContain("acme/widget"));
    await rerender({ open: false });
    mockGet.mockImplementation((path: string) =>
      path === "/repos" ? new Promise(() => {}) : Promise.resolve({ data: { hosts: [] } }),
    );
    await rerender({ open: true });
    await waitFor(() => expect(repoPicker().textContent).toContain("acme/widget"));
    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));
    await waitFor(() =>
      expect(mockPost).toHaveBeenCalledWith(
        "/repo/{provider}/{owner}/{name}/workspaces",
        expect.objectContaining({ body: { platform_repo_id: 1001 } }),
      ),
    );
  });

  it("interrupts the repository load when the dialog closes", async () => {
    let repositoryLoadInterrupted = false;
    mockGet.mockImplementation(
      (_path: string, options?: { signal?: AbortSignal }) =>
        new Promise(() => {
          options?.signal?.addEventListener("abort", () => {
            repositoryLoadInterrupted = true;
          });
        }),
    );

    const { rerender } = await renderDialog();
    await rerender({ open: false });

    expect(repositoryLoadInterrupted).toBe(true);
  });

  it("keeps cached repositories selectable when a background refresh fails", async () => {
    const { rerender } = await renderDialog();
    await waitFor(() => expect(repoPicker().textContent).toContain("acme/widget"));
    await rerender({ open: false });
    mockGet.mockRejectedValue(new Error("network down"));
    await rerender({ open: true });

    await fireEvent.click(repoPicker());
    await screen.findByRole("alert", {}, { timeout: 5000 });
    expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy();
    await fireEvent.mouseDown(screen.getByRole("option", { name: /acme\/gadget/ }));
    expect(repoPicker().textContent).toContain("acme/gadget");
    expect((screen.getByRole("button", { name: "Create workspace" }) as HTMLButtonElement).disabled).toBe(false);
  });

  it("reports a rejected create instead of failing silently", async () => {
    mockPost.mockRejectedValue(new Error("network down"));
    await renderDialog();
    await waitFor(() => expect(repoPicker().textContent).toContain("acme/widget"));

    await fireEvent.click(screen.getByRole("button", { name: "Create workspace" }));

    expect((await screen.findByRole("alert")).textContent).toContain("Could not create workspace");
    expect(mockNavigate).not.toHaveBeenCalled();
  });

  it("opens Settings when no repository is tracked", async () => {
    mockGet.mockResolvedValue({ data: [] });
    const onClose = vi.fn();
    const { rerender } = await renderDialog({ onClose });

    await waitFor(() => expect(repoPicker().textContent).toContain("No tracked repositories yet"));
    expect((screen.getByRole("button", { name: "Create workspace" }) as HTMLButtonElement).disabled).toBe(true);
    await fireEvent.click(await screen.findByRole("button", { name: "Open Settings" }));
    expect(onClose).toHaveBeenCalledOnce();
    expect(mockNavigate).toHaveBeenCalledWith("/settings?section=settings-repositories");
    await rerender({ open: false });
    mockGet.mockImplementation((path: string) =>
      path === "/repos" ? new Promise(() => {}) : Promise.resolve({ data: { hosts: [] } }),
    );
    await rerender({ open: true });
    await waitFor(() => expect(repoPicker().textContent).toContain("Loading repositories"));
    expect(screen.queryByRole("button", { name: "Open Settings" })).toBeNull();
  });

  it("closes and opens Add project from the empty repository picker", async () => {
    mockGet.mockResolvedValue({ data: [] });
    const onClose = vi.fn();
    await renderDialog({ onClose });

    await fireEvent.click(await screen.findByRole("link", { name: "Add a local repository" }));

    expect(onClose).toHaveBeenCalledOnce();
    expect(mockNavigate).toHaveBeenCalledWith("/project-intake");
  });

  it.each(["problem", "rejection"])(
    "retries a failed repository read without clearing the branch: %s",
    async (failure) => {
      if (failure === "problem")
        mockGet.mockResolvedValue({
          error: { code: "validationError", status: 422, detail: "repositories unavailable" },
          response: new Response(null, { status: 422 }),
        });
      else mockGet.mockRejectedValue(new Error("network down"));
      await renderDialog();
      const retry = await screen.findByRole("button", { name: "Retry" }, { timeout: 5000 });
      expect(repoPicker().textContent).toContain("Could not load repositories");
      expect(mockGet.mock.calls.filter(([path]) => path === "/repos")).toHaveLength(failure === "problem" ? 1 : 3);
      if (failure === "problem") {
        await fireEvent.click(repoPicker());
        expect((await screen.findByRole("alert")).textContent).toContain("repositories unavailable");
        await fireEvent.keyDown(screen.getByRole("combobox", { name: "Filter repositories" }), { key: "Escape" });
      }
      expect((screen.getByRole("button", { name: "Create workspace" }) as HTMLButtonElement).disabled).toBe(true);
      expect(screen.queryByRole("button", { name: "Open Settings" })).toBeNull();
      await fireEvent.input(screen.getByRole("textbox", { name: "Branch name" }), { target: { value: "my-branch" } });
      mockGet.mockResolvedValue({ data: [repoFixture("acme", "widget", 1001)] });
      await fireEvent.click(retry);
      await waitFor(() => expect(repoPicker().textContent).toContain("acme/widget"));
      expect((screen.getByRole("textbox", { name: "Branch name" }) as HTMLInputElement).value).toBe("my-branch");
    },
  );

  it("recovers a repository read after a transient transport failure", async () => {
    mockGet.mockImplementation((path: string) => {
      if (path !== "/repos") return Promise.resolve({ data: [] });
      const calls = mockGet.mock.calls.filter(([requested]) => requested === "/repos").length;
      return calls === 1
        ? Promise.reject(new Error("offline"))
        : Promise.resolve({ data: [repoFixture("acme", "widget", 1001)] });
    });
    await renderDialog();
    await waitFor(() => expect(repoPicker().textContent).toContain("acme/widget"), { timeout: 5000 });
    expect(mockGet.mock.calls.filter(([path]) => path === "/repos")).toHaveLength(2);
  });
});
