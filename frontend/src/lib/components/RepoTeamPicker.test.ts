import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { Effect, Layer } from "effect";
import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import type { RepoPresetCatalogEntry } from "../stores/repo-presets.js";
import type { GitHubTeam, GitHubTeamRepository } from "../stores/settings-workflow.js";
import RepoTeamPicker from "./RepoTeamPickerRuntimeHarness.svelte";
import { accountsPath } from "./accounts/organizationToken.js";
import { installOffsetParentStub, removeOffsetParentStub } from "../../test/stubOffsetParent.js";
import { ApiProblemError } from "../api/effect-errors.js";

beforeAll(installOffsetParentStub);
afterAll(removeOffsetParentStub);

const { listTeams, listTeamRepos } = vi.hoisted(() => ({
  listTeams: vi.fn<(host: string, org: string) => Promise<GitHubTeam[]>>(),
  listTeamRepos: vi.fn<(host: string, org: string, slug: string) => Promise<GitHubTeamRepository[]>>(),
}));

vi.mock("./accounts/CredentialNotice.svelte", async () => ({
  default: (await import("./RepoTeamPickerCredentialNoticeTestDouble.svelte")).default,
}));

vi.mock("../stores/router.svelte.js", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../stores/router.svelte.js")>()),
  navigate: vi.fn(),
}));

vi.mock("../stores/settings-workflow.js", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../stores/settings-workflow.js")>();
  const { ApiProblemError } = await import("../api/effect-errors.js");
  const failure = (operation: string, cause: unknown) =>
    cause instanceof ApiProblemError
      ? cause
      : new ApiProblemError({
          operation,
          problem: {
            code: "upstreamError",
            detail: cause instanceof Error ? cause.message : String(cause),
            type: "about:blank",
          },
        });
  return {
    ...actual,
    SettingsWorkflowLive: Layer.mock(actual.SettingsWorkflow)({
      listGitHubTeams: (host, org) =>
        Effect.tryPromise({ try: () => listTeams(host, org), catch: (cause) => failure("list teams", cause) }),
      listGitHubTeamRepositories: (host, org, slug) =>
        Effect.tryPromise({
          try: () => listTeamRepos(host, org, slug),
          catch: (cause) => failure("list team repositories", cause),
        }),
    }),
  };
});

const catalog: RepoPresetCatalogEntry[] = [
  {
    value: "github|github.com/acme/widgets",
    provider: "github",
    platform_host: "github.com",
    repositoryKey: { kind: "id", id: 1102 },
    repo_path: "acme/widgets",
  },
  {
    value: "github|github.com/acme/tools",
    provider: "github",
    platform_host: "github.com",
    repositoryKey: { kind: "id", id: 1103 },
    repo_path: "acme/tools",
  },
];

const acme = { platform_host: "github.com", owner: "acme" };

function renderPicker(orgs = [acme], catalogReady = true) {
  const onApply = vi.fn();
  const onClose = vi.fn();
  render(RepoTeamPicker, { props: { orgs, catalog, catalogReady, onApply, onClose } });
  return { onApply, onClose };
}

async function openTeamPicker(): Promise<void> {
  const trigger = await screen.findByRole("button", { name: /^Filter teams:/ });
  await waitFor(() => expect((trigger as HTMLButtonElement).disabled).toBe(false));
  await fireEvent.click(trigger);
}

async function chooseTeam(name: string) {
  await openTeamPicker();
  await fireEvent.mouseDown(await screen.findByRole("option", { name }));
}

describe("RepoTeamPicker", () => {
  beforeEach(() => {
    listTeams.mockReset();
    listTeamRepos.mockReset();
  });

  afterEach(() => {
    cleanup();
  });

  it("selects every configured repository the team lists and hands the selection back", async () => {
    listTeams.mockResolvedValue([{ slug: "payments", name: "Payments" }]);
    listTeamRepos.mockResolvedValue([
      { platform_repo_id: 1102, repo_path: "acme/widgets" },
      { platform_repo_id: 1103, repo_path: "acme/tools" },
      { platform_repo_id: 1103, repo_path: "acme/tools" },
    ]);
    const { onApply } = renderPicker();

    await waitFor(() => expect(listTeams).toHaveBeenCalledWith("github.com", "acme"));
    await chooseTeam("Payments");

    expect(listTeamRepos).toHaveBeenCalledWith("github.com", "acme", "payments");
    expect((await screen.findByRole("status")).textContent?.replace(/\s+/g, " ")).toContain(
      "2 configured repositories from Payments will replace the current selection.",
    );
    await fireEvent.click(screen.getByRole("button", { name: "Use selection" }));
    expect(onApply).toHaveBeenCalledWith("github|github.com/acme/widgets,github|github.com/acme/tools");
  });

  it("waits for the catalog before offering a team selection", async () => {
    listTeams.mockResolvedValue([{ slug: "payments", name: "Payments" }]);
    listTeamRepos.mockResolvedValue([{ platform_repo_id: 1102, repo_path: "acme/widgets" }]);
    renderPicker([acme], false);

    await chooseTeam("Payments");
    expect((await screen.findByRole("status")).textContent).toContain("Loading configured repositories…");
    expect((screen.getByRole("button", { name: "Use selection" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("withholds a partial team selection when the catalog is incomplete", async () => {
    listTeams.mockResolvedValue([{ slug: "payments", name: "Payments" }]);
    listTeamRepos.mockResolvedValue([
      { platform_repo_id: 1102, repo_path: "acme/widgets" },
      { platform_repo_id: 1106, repo_path: "acme/web" },
    ]);
    const { onApply } = renderPicker();

    await chooseTeam("Payments");
    expect((await screen.findByRole("alert")).textContent).toContain(
      "couldn't load all of Payments's configured repositories",
    );
    expect((screen.getByRole("button", { name: "Use selection" }) as HTMLButtonElement).disabled).toBe(true);
    expect(onApply).not.toHaveBeenCalled();
  });

  it("keeps Use selection disabled when none of the team's repositories are configured", async () => {
    listTeams.mockResolvedValue([{ slug: "payments", name: "Payments" }]);
    listTeamRepos.mockResolvedValue([]);
    renderPicker();

    await chooseTeam("Payments");

    expect((await screen.findByRole("status")).textContent).toContain("in Payments are configured in Forge");
    expect((screen.getByRole("button", { name: "Use selection" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("shows the server's credential failure instead of an empty team list", async () => {
    listTeams.mockRejectedValue(
      new Error(
        "Forge uses your GitHub user credential to look up teams. Configure a personal token or run gh auth login, then restart Forge and reopen this picker.",
      ),
    );
    renderPicker();

    expect((await screen.findByRole("alert")).textContent).toContain("then restart Forge and reopen this picker");
    expect(screen.queryByText(/No teams in acme/)).toBeNull();
    expect((screen.getByRole("button", { name: "Use selection" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("shows the sign-in notice for the credential host instead of the error and re-runs the lookup once ready", async () => {
    listTeams
      .mockRejectedValueOnce(
        new ApiProblemError({
          operation: "list teams",
          problem: {
            code: "missingCredential",
            detail: "No GitHub user credential for github.com",
            type: "about:blank",
            details: { provider: "github", platformHost: "github.com" },
          },
        }),
      )
      .mockResolvedValueOnce([{ slug: "platform", name: "Platform" }]);
    renderPicker();

    expect(await screen.findByText("Team lookup needs your GitHub account.")).toBeTruthy();
    expect((await screen.findByTestId("credential-host")).textContent).toBe("github.com");
    expect(screen.queryByRole("alert")).toBeNull();

    await fireEvent.click(screen.getByRole("button", { name: "Signed in" }));

    await waitFor(() => expect(listTeams).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(screen.queryByText("Team lookup needs your GitHub account.")).toBeNull());
  });

  it("retries a failed team list", async () => {
    listTeams
      .mockRejectedValueOnce(new Error("GitHub is unreachable"))
      .mockResolvedValueOnce([{ slug: "platform", name: "Platform" }]);
    renderPicker();

    expect((await screen.findByRole("alert")).textContent).toContain("GitHub is unreachable");
    await fireEvent.click(screen.getByRole("button", { name: "Retry" }));

    await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
    expect(listTeams).toHaveBeenCalledTimes(2);
    expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
  });

  it.each([
    ["the team lookup fails", () => listTeams.mockRejectedValue(new Error("GitHub denied access to acme.")), false],
    ["the organization has no visible teams", () => listTeams.mockResolvedValue([]), false],
    [
      "a team's repository lookup fails",
      () => {
        listTeams.mockResolvedValue([{ slug: "payments", name: "Payments" }]);
        listTeamRepos.mockRejectedValue(new Error("GitHub denied access to acme's payments team."));
      },
      true,
    ],
  ])("links to the organization token form when %s", async (_name, arrange, choosesTeam) => {
    const { navigate } = await import("../stores/router.svelte.js");
    vi.mocked(navigate).mockClear();
    arrange();
    const { onClose } = renderPicker();

    if (choosesTeam) await chooseTeam("Payments");
    await fireEvent.click(await screen.findByRole("button", { name: "Add a token for acme" }));
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(navigate).toHaveBeenCalledTimes(1);
    expect(navigate).toHaveBeenCalledWith(accountsPath("acme"));
  });

  it("keeps GitHub Enterprise organizations on config.toml", async () => {
    listTeams.mockRejectedValue(new Error("GitHub denied access to acme."));
    renderPicker([{ platform_host: "ghe.example.com", owner: "acme" }]);

    expect(await screen.findByRole("alert")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Add a token for acme" })).toBeNull();
  });

  it("says so when the organization returns no visible teams", async () => {
    listTeams.mockResolvedValue([]);
    renderPicker();

    expect((await screen.findByRole("status")).textContent).toContain(
      "No teams in acme are visible to this credential.",
    );
  });

  it("waits for an organization choice when several are configured and drops a replaced team reply", async () => {
    const enterprise = { platform_host: "ghe.example.com", owner: "acme" };
    let resolveFirst!: (teams: GitHubTeam[]) => void;
    listTeams
      .mockImplementationOnce(() => new Promise((resolve) => (resolveFirst = resolve)))
      .mockResolvedValueOnce([{ slug: "platform", name: "Platform" }]);
    renderPicker([acme, enterprise]);
    expect(listTeams).not.toHaveBeenCalled();

    const org = screen.getByRole("combobox", { name: /^Organization/ });
    await fireEvent.click(org);
    await fireEvent.click(screen.getByRole("option", { name: "acme (github.com)" }));
    await fireEvent.click(org);
    await fireEvent.click(screen.getByRole("option", { name: "acme (ghe.example.com)" }));
    resolveFirst([{ slug: "payments", name: "Payments" }]);

    await openTeamPicker();
    expect(await screen.findByRole("option", { name: "Platform" })).toBeTruthy();
    expect(screen.queryByRole("option", { name: "Payments" })).toBeNull();
  });

  it("filters teams by display name or slug and selects the top match with Enter", async () => {
    listTeams.mockResolvedValue([
      { slug: "core-infra", name: "Core Infrastructure" },
      { slug: "payments", name: "Payments" },
    ]);
    listTeamRepos.mockResolvedValue([{ platform_repo_id: 1102, repo_path: "acme/widgets" }]);
    renderPicker();

    await openTeamPicker();
    const input = await screen.findByRole("combobox", { name: "Filter teams" });
    await fireEvent.input(input, { target: { value: "infra" } });
    expect(screen.queryByRole("option", { name: "Payments" })).toBeNull();
    expect(screen.getByRole("option", { name: /Core Infrastructure/ })).toBeTruthy();

    await fireEvent.keyDown(input, { key: "Enter" });
    await waitFor(() => expect(listTeamRepos).toHaveBeenCalledWith("github.com", "acme", "core-infra"));
  });
});
