import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import type { Repo, RepoPreset } from "../api/types.js";
import { createSettingsStore } from "../stores/settings.svelte.js";
import { repoResponse } from "../testing/api-fixtures.js";
import { getGlobalRepo, setGlobalRepoPresetSelection } from "../stores/filter.svelte.js";
import { dismissFlash, getFlash, getFlashes } from "../stores/flash.svelte.js";
import { setWorkspaceRepoCatalog } from "../stores/workspace-repo-catalog.svelte.js";
import RepoTypeahead from "./RepoTypeaheadRuntimeHarness.svelte";

let settingsStore: ReturnType<typeof createSettingsStore>;
type MockApiResult = {
  data?: unknown;
  error?:
    | { type?: string; status?: number; code?: string; detail?: string | undefined; title?: string | undefined }
    | undefined;
  response?: Response | undefined;
};
type MockApiOptions = { signal?: AbortSignal | undefined; [option: string]: unknown };
type MockApiMethod = (path: string, options?: MockApiOptions) => Promise<MockApiResult>;
const apiMocks = vi.hoisted(() => ({
  client: {
    GET: vi.fn<MockApiMethod>(() => Promise.resolve({ data: [], error: undefined })),
    POST: vi.fn<MockApiMethod>(),
    PUT: vi.fn<MockApiMethod>(),
    DELETE: vi.fn<MockApiMethod>(),
  },
}));

vi.mock("../context.js", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../context.js")>();
  return {
    ...actual,
    getStores: () => ({
      settings: settingsStore,
    }),
  };
});

vi.mock("../api/runtime.js", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../api/runtime.js")>()),
  client: apiMocks.client,
}));

vi.mock("../api/generated/index.js", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api/generated/index.js")>();
  return {
    ...actual,
    RepositoriesService: {
      ...actual.RepositoriesService,
      listRepos: async (options?: { signal?: AbortSignal }) =>
        unwrapMockResult(await apiMocks.client.GET("/repos", options)),
      listGithubTeams: async (query: unknown, options?: { signal?: AbortSignal }) =>
        unwrapMockResult(await apiMocks.client.GET("/repos/github-teams", { query, ...options })),
      listGithubTeamRepositories: async (path: unknown, query: unknown, options?: { signal?: AbortSignal }) =>
        unwrapMockResult(
          await apiMocks.client.GET("/repos/github-teams/{slug}/repositories", { path, query, ...options }),
        ),
    },
    SettingsService: {
      ...actual.SettingsService,
      createRepoPreset: async (body: unknown, options?: { signal?: AbortSignal }) =>
        unwrapMockResult(await apiMocks.client.POST("/settings/repo-presets", { body, ...options })),
      deleteRepoPreset: async (params: { name: string }, options?: { signal?: AbortSignal }) =>
        unwrapMockResult(
          await apiMocks.client.DELETE("/settings/repo-presets/{name}", {
            params: { path: params },
            ...options,
          }),
        ),
    },
  };
});

async function unwrapMockResult(response: MockApiResult): Promise<unknown> {
  if (response.error !== undefined) {
    const { GeneratedProblemResponse } = await import("../api/runtime.js");
    const status = response.response?.status ?? 500;
    throw new GeneratedProblemResponse(
      {
        type: "about:blank",
        title: response.error.title ?? "Request failed",
        status,
        ...(response.error.detail === undefined ? {} : { detail: response.error.detail }),
        code: "internalError",
      },
      response.response ?? new Response(null, { status }),
    );
  }
  return response.data;
}

const getRepos = apiMocks.client.GET;
const putSettings = apiMocks.client.PUT;
const postSettings = apiMocks.client.POST;
const deleteSettings = apiMocks.client.DELETE;

function presetRepo(repoPath: string, platformRepoId: number) {
  return {
    provider: "github",
    platform_host: "github.com",
    platform_repo_id: platformRepoId,
    repo_path: repoPath,
  };
}

describe("RepoTypeahead", () => {
  beforeEach(() => {
    // The expansion store persists collapsed nodes to localStorage, so clear
    // it between tests to keep each case from inheriting another's tree state.
    localStorage.clear();
    for (const flash of getFlashes()) dismissFlash(flash.id);
    settingsStore = createSettingsStore();
    settingsStore.setConfiguredRepos([]);
    settingsStore.setRepoPresets([]);
    setWorkspaceRepoCatalog(undefined, false);
    setGlobalRepoPresetSelection(undefined, undefined);
    getRepos.mockReset();
    getRepos.mockResolvedValue({ data: [], error: undefined });
    putSettings.mockReset();
    postSettings.mockReset();
    deleteSettings.mockReset();
  });

  afterEach(() => {
    cleanup();
  });

  it("stays open on the Enter and Escape that end input method composition", async () => {
    const onchange = vi.fn();
    render(RepoTypeahead, { props: { selected: undefined, onchange } });
    await fireEvent.click(screen.getByRole("button", { name: /global/i }));
    const input = screen.getByRole("textbox", { name: "Filter repos" });

    for (const key of ["Enter", "Escape"]) await fireEvent.keyDown(input, { key, keyCode: 229 });

    expect(onchange).not.toHaveBeenCalled();
    expect(screen.getByRole("textbox", { name: "Filter repos" })).toBe(input);
  });

  it("renders the mobile picker as one menu row with selection context", () => {
    render(RepoTypeahead, {
      props: {
        selected: undefined,
        onchange: vi.fn(),
        mobile: true,
      },
    });

    const trigger = screen.getByRole("button", { name: "Select repository: Global" });
    expect(trigger.textContent).toContain("Global");
    expect(trigger.textContent).toContain("All repositories");
    expect(trigger.querySelector(".typeahead-mobile-icon")).toBeTruthy();
  });

  it("renders a selected repository as owner/name with its full identity available", () => {
    settingsStore.setConfiguredRepos([
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "example-labs",
        name: "atlas",
        repo_path: "example-labs/atlas",
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
    ]);

    const { container } = render(RepoTypeahead, {
      props: {
        selected: "github|github.com/example-labs/atlas",
        onchange: vi.fn(),
      },
    });

    const trigger = screen.getByRole("button", {
      name: "Select repository: github/github.com/example-labs/atlas",
    });
    expect(trigger.textContent?.trim()).toBe("example-labs/atlas");
    expect(container.querySelector(".typeahead-value")?.getAttribute("title")).toBe(
      "github/github.com/example-labs/atlas",
    );
    expect(container.querySelector(".typeahead-repo-owner")?.textContent).toBe("example-labs/");
    expect(container.querySelector(".typeahead-repo-name")?.textContent).toBe("atlas");
  });

  it("updates dropdown options when configured repos change", async () => {
    render(RepoTypeahead, {
      props: {
        selected: undefined,
        onchange: vi.fn(),
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: /global/i }));
    expect(screen.queryByRole("option", { name: /import-lab\/api/i })).toBeNull();

    settingsStore.setConfiguredRepos([
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "import-lab",
        name: "api",
        repo_path: "import-lab/api",
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
    ]);

    await waitFor(() => {
      expect(screen.getByRole("option", { name: /import-lab\/api/i })).toBeTruthy();
    });
  });

  it("marks private repositories, taking the report from any catalog source", async () => {
    const configured = (name: string, reported: boolean | undefined) => ({
      provider: "github",
      platform_host: "github.com",
      platform_repo_id: name.length,
      owner: "import-lab",
      name,
      repo_path: `import-lab/${name}`,
      is_glob: false,
      matched_repo_count: 1,
      hidden_from_ui: false,
      issue_pr_references: false,
      ...(reported === undefined ? {} : { private: reported }),
    });
    settingsStore.setConfiguredRepos([
      configured("alpha", true),
      configured("bravo-public", false),
      configured("charlie-unknown", undefined),
      configured("delta-from-catalog", undefined),
    ]);
    getRepos.mockResolvedValue({
      data: [
        {
          ID: 1,
          Platform: "github",
          PlatformHost: "github.com",
          PlatformRepoID: "delta-from-catalog".length,
          Owner: "import-lab",
          Name: "delta-from-catalog",
          Private: true,
        } as Repo,
      ],
      error: undefined,
    });

    render(RepoTypeahead, { props: { selected: undefined, onchange: vi.fn() } });
    await fireEvent.click(screen.getByRole("button", { name: /global/i }));

    const lockIn = (name: RegExp) =>
      within(screen.getByRole("option", { name })).queryByRole("img", { name: "Private repository" });
    await waitFor(() => {
      expect(lockIn(/delta-from-catalog/)).not.toBeNull();
    });
    expect(lockIn(/alpha/)).not.toBeNull();
    expect(lockIn(/bravo-public/)).toBeNull();
    expect(lockIn(/charlie-unknown/)).toBeNull();
  });

  it("shows each repository's open pull request count beside it", async () => {
    settingsStore.setConfiguredRepos([
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        platform_repo_id: 1,
        owner: "import-lab",
        name: "busy",
        repo_path: "import-lab/busy",
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
    ]);
    const catalogRepo = (id: number, name: string, openPRCount: number) => ({
      ...repoResponse({
        ID: id,
        Platform: "github",
        PlatformHost: "github.com",
        PlatformRepoID: id,
        Owner: "import-lab",
        Name: name,
      }),
      OpenPRCount: openPRCount,
    });
    getRepos.mockResolvedValue({
      data: [catalogRepo(1, "busy", 3), catalogRepo(2, "quiet", 0)],
      error: undefined,
    });

    render(RepoTypeahead, { props: { selected: undefined, onchange: vi.fn() } });
    await fireEvent.click(screen.getByRole("button", { name: /global/i }));

    const busy = () => screen.getByRole("option", { name: /import-lab\/busy/ });
    const quiet = () => screen.getByRole("option", { name: /import-lab\/quiet/ });
    // jsdom lacks accessible-description computation, so resolve aria-describedby.
    const description = (option: HTMLElement) =>
      (option.getAttribute("aria-describedby") ?? "")
        .split(" ")
        .filter(Boolean)
        .map((id) => document.getElementById(id)?.textContent ?? "")
        .join(" ");
    await waitFor(() => {
      expect(description(busy())).toBe("3 open pull requests");
    });
    expect(busy().textContent).toContain("3");
    expect(description(quiet())).toBe("");

    // The selector stays mounted while closed; reopening shows current counts.
    getRepos.mockResolvedValue({
      data: [catalogRepo(1, "busy", 1), catalogRepo(2, "quiet", 2)],
      error: undefined,
    });
    await fireEvent.keyDown(screen.getByRole("textbox", { name: "Filter repos" }), { key: "Escape" });
    await fireEvent.click(screen.getByRole("button", { name: /global/i }));
    await waitFor(() => {
      expect(description(busy())).toBe("1 open pull request");
    });
    expect(description(quiet())).toBe("2 open pull requests");
  });

  it("omits configured repos the server marked hidden from the UI", async () => {
    render(RepoTypeahead, {
      props: {
        selected: undefined,
        onchange: vi.fn(),
      },
    });

    settingsStore.setConfiguredRepos([
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "api",
        repo_path: "acme/api",
        platform_repo_id: 1101,
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "archive",
        repo_path: "acme/archive",
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: true,
      },
    ]);

    await fireEvent.click(screen.getByRole("button", { name: /global/i }));
    await waitFor(() => {
      expect(screen.getByRole("option", { name: /acme\/api/i })).toBeTruthy();
    });
    expect(screen.queryByRole("option", { name: /acme\/archive/i })).toBeNull();
  });

  it("omits hidden repositories returned by every catalog source", async () => {
    settingsStore.setConfiguredRepos([
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "archive",
        repo_path: "acme/archive",
        platform_repo_id: 1105,
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: true,
      },
    ]);
    getRepos.mockResolvedValue({
      data: [
        {
          Platform: "github",
          PlatformHost: "github.com",
          PlatformRepoID: 1105,
          Owner: "acme",
          Name: "archive",
        },
      ] as Repo[],
      error: undefined,
    });
    setWorkspaceRepoCatalog(
      [
        {
          source_item_visible: true,
          id: "archive-workspace",
          created_at: "2026-08-13T00:00:00Z",
          git_head_ref: "main",
          item_number: 1,
          item_type: "pull",
          platform_host: "github.com",
          repo_name: "archive",
          repo_owner: "acme",
          status: "active",
          tmux_activity_source: "none",
          tmux_last_output_at: null,
          tmux_working: false,
          worktree_path: "/tmp/archive",
          repo: {
            provider: "github",
            platform_host: "github.com",
            platform_repo_id: 1105,
            owner: "acme",
            name: "archive",
            repo_path: "acme/archive",
          },
        },
      ],
      true,
    );

    render(RepoTypeahead, { props: { selected: undefined, onchange: vi.fn() } });
    await fireEvent.click(screen.getByRole("button", { name: /global/i }));
    await waitFor(() => expect(getRepos).toHaveBeenCalled());

    expect(screen.queryByRole("option", { name: /acme\/archive/i })).toBeNull();
  });

  it("aborts the repository request when the component unmounts", async () => {
    let signal: AbortSignal | undefined;
    getRepos.mockImplementation((_path, options) => {
      signal = options?.signal;
      return new Promise(() => undefined);
    });
    const view = render(RepoTypeahead, {
      props: { selected: undefined, onchange: vi.fn() },
    });
    await waitFor(() => expect(getRepos).toHaveBeenCalled());

    view.unmount();

    expect(signal?.aborted).toBe(true);
  });

  it("replaces a repository request when configured identity changes at the same count", async () => {
    let resolveFirst!: (value: { data: Repo[]; error: undefined }) => void;
    const first = new Promise<{ data: Repo[]; error: undefined }>((resolve) => {
      resolveFirst = resolve;
    });
    const replacement = [
      { Platform: "github", PlatformHost: "github.com", Owner: "acme", Name: "two" },
    ] as unknown as Repo[];
    getRepos.mockImplementationOnce(() => first).mockResolvedValueOnce({ data: replacement, error: undefined });
    settingsStore.setConfiguredRepos([
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "one",
        repo_path: "acme/one",
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
    ]);
    render(RepoTypeahead, { props: { selected: undefined, onchange: vi.fn() } });
    await waitFor(() => expect(getRepos).toHaveBeenCalledTimes(1));

    settingsStore.setConfiguredRepos([
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "two",
        repo_path: "acme/two",
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
    ]);

    await waitFor(() => expect(getRepos).toHaveBeenCalledTimes(2));
    resolveFirst({
      data: [{ Platform: "github", PlatformHost: "github.com", Owner: "acme", Name: "one" }] as unknown as Repo[],
      error: undefined,
    });
    await fireEvent.click(screen.getByRole("button", { name: /global/i }));
    await waitFor(() => expect(screen.getByRole("option", { name: /acme\/two/i })).toBeTruthy());
    expect(screen.queryByRole("option", { name: /acme\/one/i })).toBeNull();
  });

  it("keeps fetched repos for glob-backed settings entries", async () => {
    const fetchedRepos = [
      {
        Platform: "github",
        PlatformHost: "github.com",
        Owner: "roborev-dev",
        Name: "kenn-forge",
      },
      {
        Platform: "github",
        PlatformHost: "github.com",
        Owner: "roborev-dev",
        Name: "worker",
      },
    ] as unknown as Repo[];

    getRepos.mockResolvedValue({
      data: fetchedRepos,
      error: undefined,
    });

    settingsStore.setConfiguredRepos([
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "roborev-dev",
        name: "*",
        repo_path: "roborev-dev/*",
        is_glob: true,
        matched_repo_count: 2,
        hidden_from_ui: false,
      },
    ]);

    render(RepoTypeahead, {
      props: {
        selected: undefined,
        onchange: vi.fn(),
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: /global/i }));

    await waitFor(() => {
      expect(screen.getByRole("option", { name: /roborev-dev\/kenn-forge/i })).toBeTruthy();
      expect(screen.getByRole("option", { name: /roborev-dev\/worker/i })).toBeTruthy();
    });
  });

  it("allows selecting multiple repositories with checkboxes", async () => {
    const onchange = vi.fn();
    settingsStore.setConfiguredRepos([
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "import-lab",
        name: "api",
        repo_path: "import-lab/api",
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "import-lab",
        name: "web",
        repo_path: "import-lab/web",
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
    ]);

    const view = render(RepoTypeahead, {
      props: {
        selected: undefined,
        onchange,
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: /global/i }));
    await fireEvent.mouseDown(
      screen.getByRole("option", {
        name: /github.com\/import-lab\/api/i,
      }),
    );
    expect(onchange).toHaveBeenLastCalledWith("github|github.com/import-lab/api");

    await view.rerender({
      selected: "github|github.com/import-lab/api",
      onchange,
    });
    await fireEvent.mouseDown(
      screen.getByRole("option", {
        name: /github.com\/import-lab\/web/i,
      }),
    );
    expect(onchange).toHaveBeenLastCalledWith("github|github.com/import-lab/api,github|github.com/import-lab/web");
  });

  it("selecting an owner row selects all repos beneath it", async () => {
    const onchange = vi.fn();
    settingsStore.setConfiguredRepos([
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "import-lab",
        name: "api",
        repo_path: "import-lab/api",
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "import-lab",
        name: "web",
        repo_path: "import-lab/web",
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
    ]);

    render(RepoTypeahead, { props: { selected: undefined, onchange } });

    await fireEvent.click(screen.getByRole("button", { name: /global/i }));
    const ownerCheckbox = screen
      .getByRole("option", { name: "github.com/import-lab" })
      .querySelector("input[type='checkbox']") as HTMLInputElement;
    await fireEvent.mouseDown(ownerCheckbox);

    expect(onchange).toHaveBeenLastCalledWith("github|github.com/import-lab/api,github|github.com/import-lab/web");
  });

  it("filters to matching leaves while keeping their owner visible", async () => {
    settingsStore.setConfiguredRepos([
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "import-lab",
        name: "api",
        repo_path: "import-lab/api",
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "import-lab",
        name: "web",
        repo_path: "import-lab/web",
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
    ]);

    render(RepoTypeahead, {
      props: { selected: undefined, onchange: vi.fn() },
    });

    await fireEvent.click(screen.getByRole("button", { name: /global/i }));
    await fireEvent.input(screen.getByPlaceholderText("Filter repos..."), {
      target: { value: "web" },
    });

    await waitFor(() => {
      expect(
        screen.getByRole("option", {
          name: "github/github.com/import-lab/web",
        }),
      ).toBeTruthy();
      expect(
        screen.queryByRole("option", {
          name: "github/github.com/import-lab/api",
        }),
      ).toBeNull();
    });
  });

  it("marks the letters that matched when the typed spelling differs", async () => {
    settingsStore.setConfiguredRepos([
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "import-lab",
        name: "Straße",
        repo_path: "import-lab/Straße",
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
    ]);

    render(RepoTypeahead, {
      props: { selected: undefined, onchange: vi.fn() },
    });

    await fireEvent.click(screen.getByRole("button", { name: /global/i }));
    await fireEvent.input(screen.getByPlaceholderText("Filter repos..."), {
      target: { value: "strasse " },
    });

    await waitFor(() => {
      const option = screen.getByRole("option", { name: "github/github.com/import-lab/Straße" });
      expect(option.querySelector("mark")?.textContent).toBe("Straße");
    });
  });

  it("clicking an owner row body expands/collapses without selecting", async () => {
    const onchange = vi.fn();
    // Two repos under import-lab so it renders a collapsible owner row; a
    // single-repo owner auto-flattens to one leaf and has no caret to toggle.
    settingsStore.setConfiguredRepos([
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "import-lab",
        name: "api",
        repo_path: "import-lab/api",
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "import-lab",
        name: "web",
        repo_path: "import-lab/web",
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
    ]);
    render(RepoTypeahead, { props: { selected: undefined, onchange } });
    await fireEvent.click(screen.getByRole("button", { name: /global/i }));

    // leaves visible initially
    expect(screen.getByRole("option", { name: "github/github.com/import-lab/api" })).toBeTruthy();
    // click the owner row body (its caret button has aria-label "Toggle import-lab";
    // click the row <li> itself, not the caret) -> collapses, hides leaves, selects nothing
    await fireEvent.mouseDown(screen.getByRole("option", { name: "github.com/import-lab" }));
    // NOTE: owner row body mousedown should toggle EXPAND, not select. After collapse the leaves are gone.
    await waitFor(() => {
      expect(
        screen.queryByRole("option", {
          name: "github/github.com/import-lab/api",
        }),
      ).toBeNull();
    });
    expect(onchange).not.toHaveBeenCalled();
  });

  it("clicking a leaf checkbox selects only that leaf", async () => {
    const onchange = vi.fn();
    settingsStore.setConfiguredRepos([
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "import-lab",
        name: "api",
        repo_path: "import-lab/api",
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "import-lab",
        name: "web",
        repo_path: "import-lab/web",
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
    ]);
    render(RepoTypeahead, { props: { selected: undefined, onchange } });
    await fireEvent.click(screen.getByRole("button", { name: /global/i }));
    const leaf = screen.getByRole("option", {
      name: "github/github.com/import-lab/api",
    });
    const checkbox = leaf.querySelector("input[type='checkbox']") as HTMLInputElement;
    await fireEvent.mouseDown(checkbox);
    expect(onchange).toHaveBeenLastCalledWith("github|github.com/import-lab/api");
  });

  it("drops removed repos after settings remove matching entries", async () => {
    const fetchedRepos = [
      {
        Platform: "github",
        PlatformHost: "github.com",
        Owner: "roborev-dev",
        Name: "kenn-forge",
      },
    ] as unknown as Repo[];
    const onchange = vi.fn();

    getRepos
      .mockResolvedValueOnce({
        data: fetchedRepos,
        error: undefined,
      })
      .mockResolvedValueOnce({
        data: [],
        error: undefined,
      });

    settingsStore.setConfiguredRepos([
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "roborev-dev",
        name: "*",
        repo_path: "roborev-dev/*",
        is_glob: true,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
    ]);

    render(RepoTypeahead, {
      props: {
        selected: "github.com/roborev-dev/kenn-forge",
        onchange,
      },
    });

    await fireEvent.click(
      screen.getByRole("button", {
        name: /github.com\/roborev-dev\/kenn-forge/i,
      }),
    );

    await waitFor(() => {
      expect(screen.getByRole("option", { name: /roborev-dev\/kenn-forge/i })).toBeTruthy();
    });

    settingsStore.setConfiguredRepos([]);

    await waitFor(() => {
      expect(
        screen.queryByRole("option", {
          name: /roborev-dev\/kenn-forge/i,
        }),
      ).toBeNull();
      expect(onchange).toHaveBeenCalledWith(undefined);
    });
  });

  it("collapses and expands the focused owner with arrow keys", async () => {
    // Two repos under import-lab so it renders a collapsible owner row; a
    // single-repo owner auto-flattens to one leaf and has no caret to toggle.
    settingsStore.setConfiguredRepos([
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "import-lab",
        name: "api",
        repo_path: "import-lab/api",
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "import-lab",
        name: "web",
        repo_path: "import-lab/web",
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
    ]);

    render(RepoTypeahead, {
      props: { selected: undefined, onchange: vi.fn() },
    });

    await fireEvent.click(screen.getByRole("button", { name: /global/i }));
    const input = screen.getByPlaceholderText("Filter repos...");

    // leaves visible by default
    expect(screen.getByRole("option", { name: "github/github.com/import-lab/api" })).toBeTruthy();

    // move highlight onto the owner row (index 1) and collapse it
    await fireEvent.keyDown(input, { key: "ArrowDown" });
    await fireEvent.keyDown(input, { key: "ArrowLeft" });

    await waitFor(() => {
      expect(
        screen.queryByRole("option", {
          name: "github/github.com/import-lab/api",
        }),
      ).toBeNull();
    });

    await fireEvent.keyDown(input, { key: "ArrowRight" });
    await waitFor(() => {
      expect(
        screen.getByRole("option", {
          name: "github/github.com/import-lab/api",
        }),
      ).toBeTruthy();
    });
  });

  it("moves focus from a leaf to its parent owner on ArrowLeft", async () => {
    // Single host auto-flattens, so rows are: [Global], import-lab (owner,
    // depth 0), api (leaf, depth 1), web (leaf, depth 1). ArrowLeft on a leaf
    // should jump focus up to the owner row, per the keyboard contract.
    settingsStore.setConfiguredRepos([
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "import-lab",
        name: "api",
        repo_path: "import-lab/api",
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "import-lab",
        name: "web",
        repo_path: "import-lab/web",
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
    ]);

    render(RepoTypeahead, {
      props: { selected: undefined, onchange: vi.fn() },
    });

    await fireEvent.click(screen.getByRole("button", { name: /global/i }));
    const input = screen.getByPlaceholderText("Filter repos...");

    // ArrowDown onto the owner row, then onto the first leaf (api).
    await fireEvent.keyDown(input, { key: "ArrowDown" });
    await fireEvent.keyDown(input, { key: "ArrowDown" });
    const leaf = screen.getByRole("option", {
      name: "github/github.com/import-lab/api",
    });
    await waitFor(() => expect(leaf.classList.contains("highlighted")).toBe(true));

    // ArrowLeft on the leaf moves focus to its parent owner.
    await fireEvent.keyDown(input, { key: "ArrowLeft" });
    await waitFor(() => {
      const owner = screen.getByRole("option", {
        name: "github.com/import-lab",
      });
      expect(owner.classList.contains("highlighted")).toBe(true);
      expect(
        screen.getByRole("option", { name: "github/github.com/import-lab/api" }).classList.contains("highlighted"),
      ).toBe(false);
    });
  });

  it("toggles selection of the focused row with space", async () => {
    const onchange = vi.fn();
    settingsStore.setConfiguredRepos([
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "import-lab",
        name: "api",
        repo_path: "import-lab/api",
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "import-lab",
        name: "web",
        repo_path: "import-lab/web",
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
    ]);

    render(RepoTypeahead, { props: { selected: undefined, onchange } });

    await fireEvent.click(screen.getByRole("button", { name: /global/i }));
    const input = screen.getByPlaceholderText("Filter repos...");

    // highlight the owner row and select its subtree
    await fireEvent.keyDown(input, { key: "ArrowDown" });
    await fireEvent.keyDown(input, { key: " " });

    expect(onchange).toHaveBeenLastCalledWith("github|github.com/import-lab/api,github|github.com/import-lab/web");
  });

  it("uses provider-qualified values when configured repos collide by host and path", async () => {
    const onchange = vi.fn();
    settingsStore.setConfiguredRepos([
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "widgets",
        repo_path: "acme/widgets",
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
      {
        issue_pr_references: false,
        provider: "gitea",
        platform_host: "github.com",
        owner: "acme",
        name: "widgets",
        repo_path: "acme/widgets",
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
    ]);

    render(RepoTypeahead, { props: { selected: undefined, onchange } });

    await fireEvent.click(screen.getByRole("button", { name: /global/i }));
    await fireEvent.input(screen.getByPlaceholderText("Filter repos..."), {
      target: { value: "gitea/widgets" },
    });
    const giteaRow = screen.getByRole("option", {
      name: "gitea/github.com/acme/widgets",
    });
    expect(giteaRow.querySelector(".repo-tree-label")?.textContent).toBe("gitea/widgets");
    expect(screen.queryByRole("option", { name: "github/github.com/acme/widgets" })).toBeNull();
    await fireEvent.mouseDown(
      screen.getByRole("option", {
        name: "gitea/github.com/acme/widgets",
      }),
    );

    expect(onchange).toHaveBeenLastCalledWith("gitea|github.com/acme/widgets");
  });

  it("keeps provider-qualified selected values valid in desktop validation", async () => {
    const onchange = vi.fn();
    settingsStore.setConfiguredRepos([
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "widgets",
        repo_path: "acme/widgets",
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
      {
        issue_pr_references: false,
        provider: "gitea",
        platform_host: "github.com",
        owner: "acme",
        name: "widgets",
        repo_path: "acme/widgets",
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
    ]);

    render(RepoTypeahead, {
      props: {
        selected: "gitea|github.com/acme/widgets",
        onchange,
      },
    });

    await waitFor(() => {
      expect(screen.getByRole("button", { name: "Select repository: gitea/github.com/acme/widgets" })).toBeTruthy();
    });
    expect(onchange).not.toHaveBeenCalled();
  });

  it("drops stale provider slash values before desktop validation removes missing repos", async () => {
    const onchange = vi.fn();
    settingsStore.setConfiguredRepos([
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "widgets",
        repo_path: "acme/widgets",
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
    ]);

    render(RepoTypeahead, {
      props: {
        selected: "github/github.com/acme/widgets,github|github.com/acme/missing",
        onchange,
      },
    });

    await waitFor(() => {
      expect(onchange).toHaveBeenCalledWith("github|github.com/acme/missing");
    });
  });

  it("shows Global and saved presets above the scrollable repository tree", async () => {
    const selected = "github|github.com/acme/api";
    settingsStore.setConfiguredRepos([
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "api",
        repo_path: "acme/api",
        platform_repo_id: 1101,
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
    ]);
    settingsStore.setRepoPresets([{ name: "Backend", repos: [presetRepo("acme/api", 1101)] }] as RepoPreset[]);

    const view = render(RepoTypeahead, {
      props: { selected, onchange: vi.fn() },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Select repository: Backend" }));

    expect(screen.getByRole("option", { name: "Global" })).toBeTruthy();
    expect(screen.getByRole("option", { name: "Backend" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Delete preset Backend" })).toBeTruthy();
    expect(view.container.querySelector(".typeahead-repo-list")).toBeTruthy();
    expect(view.container.querySelector(".typeahead-footer")).toBeTruthy();
    expect(view.container.querySelector(".typeahead-footer")?.parentElement).toBe(
      view.container.querySelector(".typeahead-repo-list")?.parentElement,
    );
  });

  it("applies a saved preset and records it as the browser-local source", async () => {
    const onchange = vi.fn();
    const selected = "github|github.com/acme/api";
    settingsStore.setConfiguredRepos([
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "api",
        repo_path: "acme/api",
        platform_repo_id: 1101,
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
    ]);
    settingsStore.setRepoPresets([{ name: "Backend", repos: [presetRepo("acme/api", 1101)] }]);
    render(RepoTypeahead, { props: { selected: undefined, onchange } });

    await fireEvent.click(screen.getByRole("button", { name: /global/i }));
    await fireEvent.mouseDown(screen.getByRole("option", { name: "Backend" }));

    expect(onchange).toHaveBeenLastCalledWith(selected);
    expect(localStorage.getItem("kenn-forge-filter-repo-preset")).toBe("Backend");
  });

  it("can apply saved presets without exposing preset management", async () => {
    const onchange = vi.fn();
    settingsStore.setConfiguredRepos([
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "api",
        repo_path: "acme/api",
        platform_repo_id: 1101,
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
    ]);
    settingsStore.setRepoPresets([{ name: "Backend", repos: [presetRepo("acme/api", 1101)] }]);
    render(RepoTypeahead, {
      props: { selected: undefined, onchange, allowPresetManagement: false },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Select repository: Global" }));
    await fireEvent.mouseDown(screen.getByRole("option", { name: "Backend" }));

    expect(onchange).toHaveBeenLastCalledWith("github|github.com/acme/api");
    expect(screen.queryByRole("button", { name: "Save preset" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Delete preset Backend" })).toBeNull();
  });

  it("resolves a renamed configured repository without selecting a replacement at its old route", async () => {
    const onchange = vi.fn();
    settingsStore.setConfiguredRepos([
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "api",
        repo_path: "acme/api",
        tracked_repo_path: "acme/backend",
        platform_repo_id: 1104,
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
    ]);
    settingsStore.setRepoPresets([{ name: "Backend", repos: [presetRepo("acme/api", 1104)] }]);
    getRepos.mockResolvedValue({
      data: [
        {
          Platform: "github",
          PlatformHost: "github.com",
          PlatformRepoID: 1103,
          Owner: "acme",
          Name: "api",
        },
      ] as Repo[],
      error: undefined,
    });

    render(RepoTypeahead, { props: { selected: undefined, onchange } });
    await fireEvent.click(screen.getByRole("button", { name: /global/i }));
    await waitFor(() => {
      expect(screen.getByRole("option", { name: "github/github.com/acme/backend" })).toBeTruthy();
      expect(screen.getByRole("option", { name: "github/github.com/acme/api" })).toBeTruthy();
    });
    await fireEvent.mouseDown(screen.getByRole("option", { name: "Backend" }));

    expect(onchange).toHaveBeenLastCalledWith("github|github.com/acme/backend");
  });

  it("does not activate an unavailable preset from the keyboard", async () => {
    const onchange = vi.fn();
    settingsStore.setConfiguredRepos([
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "api",
        repo_path: "acme/api",
        platform_repo_id: 1101,
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
    ]);
    settingsStore.setRepoPresets([{ name: "Missing", repos: [presetRepo("acme/missing", 1999)] }]);
    render(RepoTypeahead, { props: { selected: "github|github.com/acme/api", onchange } });

    await fireEvent.click(screen.getByRole("button", { name: /acme\/api/i }));
    const input = screen.getByRole("textbox", { name: "Filter repos" });
    await fireEvent.keyDown(input, { key: "ArrowDown" });
    await fireEvent.keyDown(input, { key: "Enter" });

    expect(screen.getByRole("option", { name: "Missing" }).getAttribute("aria-disabled")).toBe("true");
    expect(onchange).not.toHaveBeenCalled();
  });

  it("defaults an edited preset to overwriting its prior name", async () => {
    const api = "github|github.com/acme/api";
    const web = "github|github.com/acme/web";
    settingsStore.setConfiguredRepos([
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "api",
        repo_path: "acme/api",
        platform_repo_id: 1101,
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "web",
        repo_path: "acme/web",
        platform_repo_id: 1106,
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
    ]);
    settingsStore.setRepoPresets([{ name: "Backend", repos: [presetRepo("acme/api", 1101)] }]);
    setGlobalRepoPresetSelection("Backend", `${api},${web}`);
    render(RepoTypeahead, {
      props: { selected: `${api},${web}`, onchange: vi.fn() },
    });

    await fireEvent.click(screen.getByRole("button", { name: /2 repos/i }));
    await fireEvent.click(screen.getByRole("button", { name: "Save preset" }));

    expect((screen.getByRole("radio", { name: "Overwrite preset" }) as HTMLInputElement).checked).toBe(true);
    expect(screen.getByRole("combobox", { name: "Preset to overwrite: Backend" })).toBeTruthy();
  });

  it("saves a newly named preset through settings", async () => {
    const selected = "github|github.com/acme/api";
    settingsStore.setConfiguredRepos([
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "api",
        repo_path: "acme/api",
        platform_repo_id: 1101,
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
    ]);
    const repos = [presetRepo("acme/api", 1101)];
    postSettings.mockResolvedValue({
      data: { repo_presets: [{ name: "Review", repos }], repos: [] },
      response: new Response(),
    });
    render(RepoTypeahead, { props: { selected, onchange: vi.fn() } });

    await fireEvent.click(screen.getByRole("button", { name: /acme\/api/i }));
    await fireEvent.click(screen.getByRole("button", { name: "Save preset" }));
    await fireEvent.input(screen.getByRole("textbox", { name: "Preset name" }), {
      target: { value: "Review" },
    });
    await fireEvent.keyDown(screen.getByRole("textbox", { name: "Preset name" }), { key: "Enter", keyCode: 229 });
    expect(postSettings).not.toHaveBeenCalled();
    await fireEvent.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => {
      expect(postSettings).toHaveBeenCalledWith(
        "/settings/repo-presets",
        expect.objectContaining({
          body: { name: "Review", repos },
        }),
      );
      expect(settingsStore.getRepoPresets()).toEqual([{ name: "Review", repos }]);
    });
  });

  it("keeps the save dialog open and reports settings failures", async () => {
    const selected = "github|github.com/acme/api";
    settingsStore.setConfiguredRepos([
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "api",
        repo_path: "acme/api",
        platform_repo_id: 1101,
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
    ]);
    postSettings.mockResolvedValue({
      error: {
        type: "about:blank",
        title: "Save failed",
        status: 500,
        detail: "Preset save failed",
        code: "internalError",
      },
      response: new Response(undefined, { status: 500 }),
    });
    render(RepoTypeahead, { props: { selected, onchange: vi.fn() } });

    await fireEvent.click(screen.getByRole("button", { name: /acme\/api/i }));
    await fireEvent.click(screen.getByRole("button", { name: "Save preset" }));
    await fireEvent.input(screen.getByRole("textbox", { name: "Preset name" }), {
      target: { value: "Review" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Save" }));

    expect(await screen.findByText("Preset save failed")).toBeTruthy();
    expect(screen.getByRole("dialog", { name: "Save repository preset" })).toBeTruthy();
    expect(settingsStore.getRepoPresets()).toEqual([]);
  });

  it("confirms preset deletion while retaining the active repository selection", async () => {
    const selected = "github|github.com/acme/api";
    const onchange = vi.fn();
    settingsStore.setConfiguredRepos([
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "api",
        repo_path: "acme/api",
        platform_repo_id: 1101,
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
    ]);
    settingsStore.setRepoPresets([{ name: "Backend", repos: [presetRepo("acme/api", 1101)] }]);
    setGlobalRepoPresetSelection("Backend", selected);
    deleteSettings.mockResolvedValue({
      data: { repo_presets: [], repos: [] },
      response: new Response(),
    });
    render(RepoTypeahead, { props: { selected, onchange } });

    await fireEvent.click(screen.getByRole("button", { name: "Select repository: Backend" }));
    await fireEvent.click(screen.getByRole("button", { name: "Delete preset Backend" }));
    expect(screen.getByText("Delete the preset ‘Backend’?")).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Delete preset" }));

    await waitFor(() => expect(settingsStore.getRepoPresets()).toEqual([]));
    expect(getGlobalRepo()).toBe(selected);
    expect(localStorage.getItem("kenn-forge-filter-repo-preset")).toBeNull();
    expect(onchange).not.toHaveBeenCalled();
  });

  it("keeps the delete dialog open and flashes settings failures", async () => {
    const selected = "github|github.com/acme/api";
    settingsStore.setConfiguredRepos([
      {
        issue_pr_references: false,
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "api",
        repo_path: "acme/api",
        platform_repo_id: 1101,
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
    ]);
    settingsStore.setRepoPresets([{ name: "Backend", repos: [presetRepo("acme/api", 1101)] }]);
    deleteSettings.mockResolvedValue({
      error: {
        type: "about:blank",
        title: "Delete failed",
        status: 500,
        detail: "Preset deletion failed",
        code: "internalError",
      },
      response: new Response(undefined, { status: 500 }),
    });
    render(RepoTypeahead, { props: { selected, onchange: vi.fn() } });

    await fireEvent.click(screen.getByRole("button", { name: "Select repository: Backend" }));
    await fireEvent.click(screen.getByRole("button", { name: "Delete preset Backend" }));
    await fireEvent.click(screen.getByRole("button", { name: "Delete preset" }));

    await waitFor(() => {
      expect(getFlash()).toMatchObject({ message: "Preset deletion failed", tone: "danger" });
    });
    expect(screen.getByRole("dialog", { name: "Delete repository preset?" })).toBeTruthy();
    expect(settingsStore.getRepoPresets()).toHaveLength(1);
  });

  it("disables team selection when no GitHub repository is configured", async () => {
    settingsStore.setConfiguredRepos([
      {
        provider: "gitlab",
        platform_host: "gitlab.com",
        owner: "group",
        name: "project",
        repo_path: "group/project",
        platform_repo_id: 42,
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
        issue_pr_references: false,
      },
    ]);
    render(RepoTypeahead, { props: { selected: undefined, onchange: vi.fn() } });

    await fireEvent.click(screen.getByRole("button", { name: /Select repository/i }));
    const button = screen.getByRole("button", { name: "Select from GitHub team…" }) as HTMLButtonElement;
    expect(button.disabled).toBe(true);
    expect(button.title).toBe("GitHub only");
  });

  it("waits for the catalog and retries a failed refresh before offering a team selection", async () => {
    settingsStore.setConfiguredRepos([
      {
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "api",
        repo_path: "acme/api",
        platform_repo_id: 1101,
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
        issue_pr_references: false,
      },
      {
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "*",
        repo_path: "acme/*",
        is_glob: true,
        matched_repo_count: 2,
        hidden_from_ui: false,
        issue_pr_references: false,
      },
    ]);
    let resolveCatalog!: (value: unknown) => void;
    let catalogPending = true;
    getRepos.mockImplementation(async (path: string) => {
      if (path === "/repos/github-teams") {
        return { data: [{ slug: "payments", name: "Payments" }], error: undefined } as never;
      }
      if (path === "/repos/github-teams/{slug}/repositories") {
        return {
          data: [
            { platform_repo_id: 1101, repo_path: "acme/api" },
            { platform_repo_id: 1106, repo_path: "acme/web" },
          ],
          error: undefined,
        } as never;
      }
      if (catalogPending) {
        catalogPending = false;
        return new Promise((resolve) => (resolveCatalog = resolve)) as never;
      }
      return {
        data: [
          { Platform: "github", PlatformHost: "github.com", Owner: "acme", Name: "api", PlatformRepoID: 1101 },
          { Platform: "github", PlatformHost: "github.com", Owner: "acme", Name: "web", PlatformRepoID: 1106 },
        ],
        error: undefined,
      } as never;
    });
    const onchange = vi.fn();
    render(RepoTypeahead, { props: { selected: undefined, onchange } });

    await fireEvent.click(screen.getByRole("button", { name: /Select repository/i }));
    await fireEvent.click(screen.getByRole("button", { name: "Select from GitHub team…" }));
    const teamTrigger = await screen.findByRole("button", { name: /^Filter teams:/ });
    await waitFor(() => expect((teamTrigger as HTMLButtonElement).disabled).toBe(false));
    await fireEvent.click(teamTrigger);
    await fireEvent.mouseDown(await screen.findByRole("option", { name: "Payments" }));

    // The team reply is in, but the glob's repositories are not: no partial offer.
    await waitFor(() => expect(screen.getByRole("status").textContent).toContain("Loading configured repositories…"));
    const use = screen.getByRole("button", { name: "Use selection" }) as HTMLButtonElement;
    expect(use.disabled).toBe(true);

    resolveCatalog({ data: undefined, error: { title: "catalog unavailable", status: 503 } });
    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toContain("couldn't load all of Payments's configured repositories");
    expect(use.disabled).toBe(true);

    await fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(screen.getByRole("status").textContent).toContain("2 configured repositories"));
    expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
  });

  it("offers a complete team selection on workspaces while the workspace catalog is still pending", async () => {
    settingsStore.setConfiguredRepos([
      {
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "*",
        repo_path: "acme/*",
        is_glob: true,
        matched_repo_count: 2,
        hidden_from_ui: false,
        issue_pr_references: false,
      },
    ]);
    getRepos.mockImplementation(async (path: string) => {
      if (path === "/repos/github-teams") {
        return { data: [{ slug: "payments", name: "Payments" }], error: undefined } as never;
      }
      if (path === "/repos/github-teams/{slug}/repositories") {
        return {
          data: [
            { platform_repo_id: 1101, repo_path: "acme/api" },
            { platform_repo_id: 1106, repo_path: "acme/web" },
          ],
          error: undefined,
        } as never;
      }
      return {
        data: [
          { Platform: "github", PlatformHost: "github.com", Owner: "acme", Name: "api", PlatformRepoID: 1101 },
          { Platform: "github", PlatformHost: "github.com", Owner: "acme", Name: "web", PlatformRepoID: 1106 },
        ],
        error: undefined,
      } as never;
    });
    const previousPath = window.location.pathname;
    window.history.replaceState(null, "", "/workspaces");
    try {
      // The workspace list never settles: its catalog stays not ready.
      setWorkspaceRepoCatalog(undefined, false);
      const onchange = vi.fn();
      render(RepoTypeahead, { props: { selected: "github.com/acme/legacy", onchange } });

      await fireEvent.click(screen.getByRole("button", { name: /Select repository/i }));
      await fireEvent.click(screen.getByRole("button", { name: "Select from GitHub team…" }));
      const teamTrigger = await screen.findByRole("button", { name: /^Filter teams:/ });
      await waitFor(() => expect((teamTrigger as HTMLButtonElement).disabled).toBe(false));
      await fireEvent.click(teamTrigger);
      await fireEvent.mouseDown(await screen.findByRole("option", { name: "Payments" }));

      await waitFor(() => expect(screen.getByRole("status").textContent).toContain("2 configured repositories"));
      // Pruning still waits for the workspace catalog.
      expect(onchange).not.toHaveBeenCalled();
    } finally {
      window.history.replaceState(null, "", previousPath);
    }
  });

  it("applies a team's repositories as an unsaved selection that saves as a new preset", async () => {
    const api = "github|github.com/acme/api";
    const web = "github|github.com/acme/web";
    settingsStore.setConfiguredRepos([
      {
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "api",
        repo_path: "acme/api",
        platform_repo_id: 1101,
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
        issue_pr_references: false,
      },
      {
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "web",
        repo_path: "acme/web",
        platform_repo_id: 1106,
        is_glob: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
        issue_pr_references: false,
      },
    ]);
    settingsStore.setRepoPresets([{ name: "Backend", repos: [presetRepo("acme/api", 1101)] }]);
    setGlobalRepoPresetSelection("Backend", api);
    getRepos.mockImplementation(async (path: string) => {
      if (path === "/repos/github-teams") {
        return { data: [{ slug: "payments", name: "Payments" }], error: undefined } as never;
      }
      if (path === "/repos/github-teams/{slug}/repositories") {
        return {
          data: [
            { platform_repo_id: 1101, repo_path: "acme/api" },
            { platform_repo_id: 1106, repo_path: "acme/web" },
          ],
          error: undefined,
        } as never;
      }
      return { data: [], error: undefined };
    });
    const onchange = vi.fn();
    const view = render(RepoTypeahead, { props: { selected: api, onchange } });

    await fireEvent.click(screen.getByRole("button", { name: /Select repository/i }));
    await fireEvent.click(screen.getByRole("button", { name: "Select from GitHub team…" }));
    const teamTrigger = await screen.findByRole("button", { name: /^Filter teams:/ });
    await waitFor(() => expect((teamTrigger as HTMLButtonElement).disabled).toBe(false));
    await fireEvent.click(teamTrigger);
    await fireEvent.mouseDown(await screen.findByRole("option", { name: "Payments" }));
    await fireEvent.click(await screen.findByRole("button", { name: "Use selection" }));

    expect(onchange).toHaveBeenLastCalledWith(`${api},${web}`);
    expect(screen.queryByRole("dialog", { name: "Select repositories from a GitHub team" })).toBeNull();
    await view.rerender({ selected: `${api},${web}`, onchange });
    await fireEvent.click(screen.getByRole("button", { name: "Save preset" }));
    expect((screen.getByRole("radio", { name: "Create new preset" }) as HTMLInputElement).checked).toBe(true);
  });
});
