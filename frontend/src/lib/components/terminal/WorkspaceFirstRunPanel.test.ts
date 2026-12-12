import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { Effect } from "effect";
import type { ComponentProps } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import { resetToolingStatusForTest } from "../../stores/tooling-status.svelte.js";

import WorkspaceFirstRunPanel from "./WorkspaceFirstRunPanelRuntimeHarness.svelte";

const mocks = vi.hoisted(() => ({
  cloneProject: vi.fn(),
  listUserRepositories: vi.fn(),
  loadSnapshotHosts: vi.fn(),
  navigate: vi.fn(),
  registerExistingProject: vi.fn(),
  showFlash: vi.fn(),
}));

vi.mock("../../api/fleet-snapshot.ts", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../api/fleet-snapshot.ts")>()),
  loadSnapshotHosts: mocks.loadSnapshotHosts,
}));

vi.mock("../../api/project-intake.ts", () => ({
  cloneProject: mocks.cloneProject,
  listUserRepositories: mocks.listUserRepositories,
  projectIntakeFailureMessage: (failure: unknown) => (failure instanceof Error ? failure.message : String(failure)),
  registerExistingProject: mocks.registerExistingProject,
}));

vi.mock("../../stores/router.svelte.ts", () => ({
  navigate: mocks.navigate,
}));

vi.mock("../../stores/flash.svelte.js", () => ({
  showFlash: mocks.showFlash,
}));

function project(id = "prj_1") {
  return {
    id,
    display_name: "Repo",
    local_path: "/tmp/repo",
    created_at: "2026-06-22T00:00:00Z",
    updated_at: "2026-06-22T00:00:00Z",
  };
}

interface SetupArgs {
  ghAuthed: boolean;
  ghAvailable?: boolean;
}

function setupTooling({ ghAuthed, ghAvailable = true }: SetupArgs): void {
  vi.stubGlobal(
    "fetch",
    vi.fn(
      async () =>
        new Response(
          JSON.stringify({
            git: { available: true, version: "2.45.0" },
            gh: { available: ghAvailable, authenticated: ghAuthed },
            glab: { available: true, authenticated: true, user: "octocat", host: "gitlab.com" },
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        ),
    ),
  );
}

const requestedRefresh = (input: RequestInfo | URL): boolean =>
  new URL(input instanceof Request ? input.url : String(input), "http://localhost").searchParams.get("refresh") ===
  "true";

async function renderPanel(props: ComponentProps<typeof WorkspaceFirstRunPanel> = {}) {
  const view = render(WorkspaceFirstRunPanel, { props });
  if (!props.hostKey) await screen.findByLabelText("git available");
  return view;
}

describe("WorkspaceFirstRunPanel", () => {
  beforeEach(() => {
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: { writeText: vi.fn().mockResolvedValue(undefined) },
    });
    mocks.cloneProject.mockReset();
    mocks.listUserRepositories.mockReset();
    mocks.loadSnapshotHosts.mockReset();
    mocks.loadSnapshotHosts.mockReturnValue(Effect.succeed([]));
    mocks.navigate.mockReset();
    mocks.registerExistingProject.mockReset();
    mocks.showFlash.mockReset();
  });

  afterEach(() => {
    cleanup();
    resetToolingStatusForTest();
    vi.unstubAllGlobals();
  });

  it("interrupts the pending host snapshot load when the panel unmounts", async () => {
    let interrupted = false;
    mocks.loadSnapshotHosts.mockReturnValue(
      Effect.never.pipe(
        Effect.onInterrupt(() =>
          Effect.sync(() => {
            interrupted = true;
          }),
        ),
      ),
    );
    setupTooling({ ghAuthed: true });
    const view = await renderPanel();
    await waitFor(() => {
      expect(mocks.loadSnapshotHosts).toHaveBeenCalledOnce();
    });

    view.unmount();

    await waitFor(() => {
      expect(interrupted).toBe(true);
    });
  });

  it("disables the GitHub action with a recovery hint when gh is not authenticated", async () => {
    setupTooling({ ghAuthed: false, ghAvailable: true });
    await renderPanel();

    const button = screen.getByRole("button", {
      name: /Connect a GitHub repository/i,
    });
    expect((button as HTMLButtonElement).disabled).toBe(true);
    expect(screen.getByText("Run gh auth login to use this option.")).toBeTruthy();
  });

  it("enables the GitHub action after Check again finds gh signed in", async () => {
    const statuses = (authenticated: boolean) =>
      new Response(
        JSON.stringify({
          git: { available: true, version: "2.45.0" },
          gh: { available: true, authenticated },
          glab: { available: true, authenticated: true, user: "octocat", host: "gitlab.com" },
        }),
        { status: 200, headers: { "Content-Type": "application/json" } },
      );
    const fetchStatus = vi.fn(async (input: RequestInfo | URL) => statuses(requestedRefresh(input)));
    vi.stubGlobal("fetch", fetchStatus);
    await renderPanel();
    const option = () => screen.getByRole("button", { name: /Connect a GitHub repository/i }) as HTMLButtonElement;
    expect(option().disabled).toBe(true);

    await fireEvent.click(screen.getByRole("button", { name: "Check again" }));

    await waitFor(() => expect(option().disabled).toBe(false));
    expect(screen.queryByRole("button", { name: "Check again" })).toBeNull();
  });

  it("tells the user when Check again fails and keeps the button", async () => {
    const fetchStatus = vi.fn(async (input: RequestInfo | URL) =>
      requestedRefresh(input)
        ? new Response("{}", { status: 500, headers: { "Content-Type": "application/problem+json" } })
        : new Response(
            JSON.stringify({
              git: { available: true, version: "2.45.0" },
              gh: { available: true, authenticated: false },
              glab: { available: true, authenticated: true, user: "octocat", host: "gitlab.com" },
            }),
            { status: 200, headers: { "Content-Type": "application/json" } },
          ),
    );
    vi.stubGlobal("fetch", fetchStatus);
    await renderPanel();

    await fireEvent.click(screen.getByRole("button", { name: "Check again" }));

    await waitFor(() =>
      expect(mocks.showFlash).toHaveBeenCalledWith("Couldn't check GitHub status. Try again.", { tone: "danger" }),
    );
    expect(screen.getByRole("button", { name: "Check again" })).toBeTruthy();
  });

  it("uses an install-gh recovery hint when gh is unavailable", async () => {
    setupTooling({ ghAuthed: false, ghAvailable: false });
    await renderPanel();

    expect(screen.getByText("Install gh to use this option.")).toBeTruthy();
  });

  it("registers an existing repository and opens Activity", async () => {
    mocks.registerExistingProject.mockReturnValue(Effect.succeed(project("prj_existing")));
    setupTooling({ ghAuthed: true });
    await renderPanel();
    expect(screen.getByRole("region", { name: "Tooling status" })).toBeTruthy();

    await fireEvent.click(
      screen.getByRole("button", {
        name: /Add an existing local repository/i,
      }),
    );
    await fireEvent.input(screen.getByLabelText("Repository path"), {
      target: { value: "/tmp/repo" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Add repository" }));

    await waitFor(() => {
      expect(mocks.registerExistingProject).toHaveBeenCalledWith("/tmp/repo", undefined);
    });
    expect(mocks.navigate).toHaveBeenCalledWith("/");
  });

  it("adds a project on a scoped host", async () => {
    mocks.registerExistingProject.mockReturnValue(Effect.succeed(project("prj_remote")));
    mocks.loadSnapshotHosts.mockReturnValue(
      Effect.succeed([
        {
          configKey: "local",
          diagnostics: [],
          id: "local",
          kind: "self",
          name: "Local",
          operationAvailability: {},
          platform: "github",
          preferredTransport: "local",
          reachable: true,
          tmuxSessions: [],
        },
        {
          configKey: "epyc",
          diagnostics: [],
          id: "epyc",
          kind: "remote",
          name: "EPYC",
          operationAvailability: {},
          platform: "github",
          preferredTransport: "http",
          reachable: true,
          tmuxSessions: [],
        },
      ]),
    );
    setupTooling({ ghAuthed: true });
    await renderPanel({ firstRun: false, hostKey: "epyc" });

    expect(screen.getByText("Add a project.")).toBeTruthy();
    expect(await screen.findByText("Host: EPYC")).toBeTruthy();
    expect(screen.queryByRole("region", { name: "Tooling status" })).toBeNull();

    await fireEvent.click(
      screen.getByRole("button", {
        name: /Add an existing repository/i,
      }),
    );
    await fireEvent.input(screen.getByLabelText("Repository path"), {
      target: { value: "/srv/repo" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Add repository" }));

    await waitFor(() => {
      expect(mocks.registerExistingProject).toHaveBeenCalledWith("/srv/repo", { hostKey: "epyc" });
    });
    expect(mocks.navigate).toHaveBeenCalledWith("/");
  });

  it.each([false, true])(
    "keeps an accepted registration scoped to its form after host replacement (return: %s)",
    async (returnToOriginalHost) => {
      let completeRegistration: ((value: ReturnType<typeof project>) => void) | undefined;
      const pendingRegistration = new Promise<ReturnType<typeof project>>((resolve) => {
        completeRegistration = resolve;
      });
      const registrationCompleted = vi.fn();
      mocks.registerExistingProject.mockReturnValue(
        Effect.promise(() => pendingRegistration).pipe(Effect.tap(() => Effect.sync(registrationCompleted))),
      );
      setupTooling({ ghAuthed: true });
      const view = await renderPanel({ firstRun: false });
      await fireEvent.click(
        screen.getByRole("button", {
          name: /Add an existing local repository/i,
        }),
      );
      await fireEvent.input(screen.getByLabelText("Repository path"), {
        target: { value: "/tmp/repo" },
      });
      await fireEvent.click(screen.getByRole("button", { name: "Add repository" }));
      await waitFor(() => {
        expect(mocks.registerExistingProject).toHaveBeenCalledOnce();
      });

      await view.rerender({ firstRun: false, hostKey: "other-host" });
      if (returnToOriginalHost) {
        await view.rerender({ firstRun: false, hostKey: null });
      }
      if (!completeRegistration) throw new Error("project registration did not start");
      completeRegistration(project("prj_old_host"));

      await waitFor(() => expect(registrationCompleted).toHaveBeenCalledOnce());
      expect(mocks.navigate).not.toHaveBeenCalled();
      if (returnToOriginalHost) {
        await fireEvent.click(screen.getByRole("button", { name: /Add an existing local repository/i }));
        await fireEvent.input(screen.getByLabelText("Repository path"), { target: { value: "/tmp/repo" } });
        await fireEvent.click(screen.getByRole("button", { name: "Add repository" }));
        await waitFor(() => expect(mocks.navigate).toHaveBeenCalledWith("/"));
        expect(mocks.registerExistingProject).toHaveBeenCalledOnce();
      }
    },
  );

  it("disables GitHub repository picking on scoped hosts", async () => {
    setupTooling({ ghAuthed: true });
    await renderPanel({ firstRun: false, hostKey: "epyc" });

    const button = screen.getByRole("button", {
      name: /Connect a GitHub repository/i,
    }) as HTMLButtonElement;
    expect(button.disabled).toBe(true);
    expect(
      screen.getByText("Pick from GitHub is only available for the local host. Use Clone a repository for this host."),
    ).toBeTruthy();
    expect(mocks.listUserRepositories).not.toHaveBeenCalled();
  });

  it("clears the local GitHub picker when the panel moves to a scoped host", async () => {
    mocks.listUserRepositories.mockReturnValue(
      Effect.succeed([
        {
          name_with_owner: "octo/one",
          ssh_url: "git@github.com:octo/one.git",
          default_branch: "main",
        },
      ]),
    );
    setupTooling({ ghAuthed: true });
    const view = await renderPanel({ firstRun: false });
    await fireEvent.click(screen.getByRole("button", { name: /Connect a GitHub repository/i }));
    await screen.findByRole("combobox", { name: /GitHub repository/ });

    await view.rerender({ firstRun: false, hostKey: "epyc" });

    expect(screen.queryByRole("combobox", { name: /GitHub repository/ })).toBeNull();
    expect((screen.getByRole("button", { name: /Connect a GitHub repository/i }) as HTMLButtonElement).disabled).toBe(
      true,
    );
  });

  it("clones a Git URL and opens Activity", async () => {
    mocks.cloneProject.mockReturnValue(Effect.succeed(project("prj_clone")));
    setupTooling({ ghAuthed: true });
    await renderPanel();

    await fireEvent.click(screen.getByRole("button", { name: /Clone a repository/i }));
    await fireEvent.input(screen.getByLabelText("Repository URL"), {
      target: { value: "git@github.com:octo/repo.git" },
    });
    await fireEvent.input(screen.getByLabelText("Destination path"), {
      target: { value: "/tmp/repo" },
    });
    await fireEvent.input(screen.getByLabelText("Branch"), {
      target: { value: "main" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Clone repository" }));

    await waitFor(() => {
      expect(mocks.cloneProject).toHaveBeenCalledWith("git@github.com:octo/repo.git", "/tmp/repo", "main", undefined);
      expect(mocks.navigate).toHaveBeenCalledWith("/");
    });
  });

  it("loads GitHub repositories and clones the selected repository", async () => {
    mocks.listUserRepositories.mockReturnValue(
      Effect.succeed([
        {
          name_with_owner: "octo/one",
          ssh_url: "git@github.com:octo/one.git",
          default_branch: "main",
        },
        {
          name_with_owner: "octo/two",
          ssh_url: "git@github.com:octo/two.git",
          default_branch: "trunk",
        },
      ]),
    );
    mocks.cloneProject.mockReturnValue(Effect.succeed(project("prj_gh")));
    setupTooling({ ghAuthed: true });
    await renderPanel();

    await fireEvent.click(
      screen.getByRole("button", {
        name: /Connect a GitHub repository/i,
      }),
    );
    await fireEvent.click(await screen.findByRole("combobox", { name: /GitHub repository/ }));
    await fireEvent.click(screen.getByRole("option", { name: "octo/two" }));
    await fireEvent.input(screen.getByLabelText("Destination path"), {
      target: { value: "/tmp/two" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Clone repository" }));

    await waitFor(() => {
      expect(mocks.cloneProject).toHaveBeenCalledWith("git@github.com:octo/two.git", "/tmp/two", "", undefined);
    });
  });

  it("clones the repository shown after a filter hides the default selection", async () => {
    mocks.listUserRepositories.mockReturnValue(
      Effect.succeed([
        {
          name_with_owner: "octo/one",
          ssh_url: "git@github.com:octo/one.git",
          default_branch: "main",
        },
        {
          name_with_owner: "octo/two",
          ssh_url: "git@github.com:octo/two.git",
          default_branch: "trunk",
        },
      ]),
    );
    mocks.cloneProject.mockReturnValue(Effect.succeed(project("prj_filtered")));
    setupTooling({ ghAuthed: true });
    await renderPanel();

    await fireEvent.click(
      screen.getByRole("button", {
        name: /Connect a GitHub repository/i,
      }),
    );
    // The first repo (octo/one) is selected by default. Filtering to the other
    // repo hides that selection; without an explicit pick, submit must clone
    // the repo now shown (octo/two), not the stale default.
    await fireEvent.input(await screen.findByLabelText("Filter repositories"), {
      target: { value: "two" },
    });
    await fireEvent.input(screen.getByLabelText("Destination path"), {
      target: { value: "/tmp/two" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Clone repository" }));

    await waitFor(() => {
      expect(mocks.cloneProject).toHaveBeenCalledWith("git@github.com:octo/two.git", "/tmp/two", "", undefined);
    });
  });

  it("shows GitLab CLI status for a selected GitLab workspace host", async () => {
    setupTooling({ ghAuthed: true });
    mocks.loadSnapshotHosts.mockReturnValue(
      Effect.succeed([
        {
          configKey: "local",
          diagnostics: [],
          id: "local",
          kind: "self",
          name: "Local",
          operationAvailability: {},
          platform: "gitlab",
          preferredTransport: "local",
          reachable: true,
          tmuxSessions: [],
        },
      ]),
    );

    await renderPanel();

    expect(screen.getByText("glab")).toBeTruthy();
    expect(screen.queryByText("gh")).toBeNull();
  });
});
