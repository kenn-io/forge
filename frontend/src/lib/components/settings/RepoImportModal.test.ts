import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { Effect, Layer } from "effect";
import type { ComponentProps } from "svelte";
import { afterAll, afterEach, beforeAll, describe, expect, it, vi } from "vite-plus/test";
import { GeneratedProblemResponse } from "../../api/runtime.js";
import { connectAccount } from "../../api/generated/accounts/accounts.js";
import { navigateToURL } from "../../utils/pageNavigation.js";
import { DEFAULT_TERMINAL_SETTINGS } from "../../api/types.js";
import type { RepoPreviewResponse } from "../../stores/settings-workflow.js";
import RepoImportModalRuntimeHarness from "./RepoImportModalRuntimeHarness.svelte";
import { makeStartupSnapshot } from "../../../test/startupSnapshot.js";
import { installOffsetParentStub, removeOffsetParentStub } from "../../../test/stubOffsetParent.js";

beforeAll(installOffsetParentStub);
afterAll(removeOffsetParentStub);

vi.mock("../../api/generated/accounts/accounts.js", () => ({
  listAccounts: vi.fn().mockResolvedValue({ accounts: [], githubSignIn: false }),
  connectAccount: vi.fn(),
  exchangeGithubDevice: vi.fn(),
  startGithubDevice: vi.fn(),
}));

const { preview, bulk } = vi.hoisted(() => ({
  preview: vi.fn(),
  bulk: vi.fn(),
}));

vi.mock("../../stores/settings-workflow.js", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../stores/settings-workflow.js")>();
  const { ApiProblemError } = await import("../../api/effect-errors.js");
  const { GeneratedProblemResponse } = await import("../../api/runtime.js");
  const settingsFailure = (operation: string, cause: unknown) =>
    new ApiProblemError({
      operation,
      problem:
        cause instanceof GeneratedProblemResponse
          ? cause.problem
          : {
              code: "upstreamError",
              detail: cause instanceof Error ? cause.message : String(cause),
              type: "about:blank",
            },
    });
  return {
    ...actual,
    SettingsWorkflowLive: Layer.mock(actual.SettingsWorkflow)({
      previewRepos: (owner, pattern, options) =>
        Effect.tryPromise({
          try: () => preview(owner, pattern, options),
          catch: (cause) => settingsFailure("preview repositories", cause),
        }),
      bulkAddRepos: (repos) =>
        Effect.tryPromise({
          try: () => bulk(repos),
          catch: (cause) => settingsFailure("add repositories", cause),
        }),
    }),
  };
});

vi.mock("../../utils/pageNavigation.js", () => ({ navigateToURL: vi.fn() }));

function renderRepoImportModal(props: ComponentProps<typeof RepoImportModalRuntimeHarness>): void {
  render(RepoImportModalRuntimeHarness, { props });
}

function settingsResponse() {
  return makeStartupSnapshot({
    issues: { hide_bots: false },
    notifications: { mode: "off", restart_required: false },
    terminal: { ...DEFAULT_TERMINAL_SETTINGS, font_size: 14 },
  });
}

const rows = [
  {
    provider: "github",
    platform_host: "github.com",
    owner: "acme",
    name: "worker",
    repo_path: "acme/worker",
    description: "Background jobs",
    private: false,
    fork: false,
    pushed_at: "2026-04-20T00:00:00Z",
    already_configured: false,
  },
  {
    provider: "github",
    platform_host: "github.com",
    owner: "acme",
    name: "api",
    repo_path: "acme/api",
    description: "HTTP API",
    private: true,
    fork: false,
    pushed_at: "2026-04-22T00:00:00Z",
    already_configured: false,
  },
  {
    provider: "github",
    platform_host: "github.com",
    owner: "acme",
    name: "widget",
    repo_path: "acme/widget",
    description: "Configured",
    private: false,
    fork: true,
    pushed_at: "2026-04-21T00:00:00Z",
    already_configured: true,
  },
  {
    provider: "github",
    platform_host: "github.com",
    owner: "acme",
    name: "empty",
    repo_path: "acme/empty",
    description: null,
    private: false,
    fork: false,
    pushed_at: null,
    already_configured: false,
  },
];

describe("RepoImportModal", () => {
  afterEach(() => {
    cleanup();
    preview.mockReset();
    bulk.mockReset();
  });

  it.each([true, false])("handles a connected account with restartRequired=%s", async (restartRequired) => {
    const problem = {
      code: "missingCredential",
      detail: "No credential",
      details: { provider: "forgejo", platformHost: "code.example.org" },
    };
    preview.mockRejectedValueOnce(new GeneratedProblemResponse(problem, Response.json(problem, { status: 400 })));
    preview.mockResolvedValueOnce({ repos: [] });
    vi.mocked(connectAccount).mockResolvedValueOnce({
      kind: "forgejo",
      host: "code.example.org",
      login: "user",
      ready: !restartRequired,
      restartRequired,
    });
    renderRepoImportModal({ open: true, onClose: vi.fn(), onImported: vi.fn() });
    await fireEvent.click(screen.getByRole("combobox", { name: /Provider/ }));
    await fireEvent.click(screen.getByRole("option", { name: "Forgejo" }));
    await fireEvent.input(screen.getByLabelText("Host"), { target: { value: "code.example.org" } });
    await fireEvent.input(screen.getByLabelText("Repository pattern"), { target: { value: "example/*" } });
    await fireEvent.click(screen.getByRole("button", { name: "Preview" }));
    expect(preview).toHaveBeenNthCalledWith(1, "example", "*", { provider: "forgejo", host: "code.example.org" });
    const connect = await screen.findByRole("button", { name: "Connect Forgejo" });
    expect(screen.getByRole("alert").contains(connect)).toBe(true);
    await fireEvent.click(connect);
    const host = screen.getAllByLabelText("Host")[1] as HTMLInputElement;
    expect(host.value).toBe("code.example.org");
    expect(host.disabled).toBe(true);
    await fireEvent.input(screen.getByLabelText("Token"), { target: { value: "example-token" } });
    await fireEvent.click(screen.getByRole("button", { name: "Connect" }));
    await waitFor(() =>
      expect(connectAccount).toHaveBeenCalledWith(
        { kind: "forgejo", host: "code.example.org", token: "example-token" },
        expect.objectContaining({ signal: expect.any(AbortSignal) }),
      ),
    );
    if (restartRequired) {
      expect(await screen.findByText("Token saved. Restart Forge to use it.")).toBeTruthy();
      expect(preview).toHaveBeenCalledTimes(1);
    } else {
      await waitFor(() => expect(preview).toHaveBeenCalledTimes(2));
      expect(preview).toHaveBeenNthCalledWith(2, "example", "*", { provider: "forgejo", host: "code.example.org" });
    }
  });

  it("sends a spoke to the hub for a missing credential and retries the same preview", async () => {
    const problem = {
      code: "missingCredential",
      detail: "No credential",
      details: { provider: "forgejo", platformHost: "code.example.org" },
    };
    preview.mockRejectedValueOnce(new GeneratedProblemResponse(problem, Response.json(problem, { status: 400 })));
    preview.mockResolvedValueOnce({ repos: [] });
    vi.stubGlobal("fetch", async () =>
      Response.json({
        url: "https://hub.example/settings?section=settings-accounts&login_ticket=t",
        expires_at: "2026-12-02T12:01:00Z",
      }),
    );
    renderRepoImportModal({
      open: true,
      onClose: vi.fn(),
      onImported: vi.fn(),
      hub: { node_id: "hub-node", base_url: "https://hub.example" },
    });
    await fireEvent.click(screen.getByRole("combobox", { name: /Provider/ }));
    await fireEvent.click(screen.getByRole("option", { name: "Forgejo" }));
    await fireEvent.input(screen.getByLabelText("Host"), { target: { value: "code.example.org" } });
    await fireEvent.input(screen.getByLabelText("Repository pattern"), { target: { value: "example/*" } });
    await fireEvent.click(screen.getByRole("button", { name: "Preview" }));
    const link = await screen.findByRole("link", { name: "Connect on hub" });
    expect(screen.getByRole("alert").contains(link)).toBe(true);
    expect(screen.queryByRole("button", { name: "Connect Forgejo" })).toBeNull();
    expect(screen.queryByLabelText("Token")).toBeNull();
    await fireEvent.click(link);
    await waitFor(() =>
      expect(navigateToURL).toHaveBeenCalledWith(
        "https://hub.example/settings?section=settings-accounts&login_ticket=t",
      ),
    );
    expect(connectAccount).not.toHaveBeenCalled();
    await fireEvent.click(screen.getByRole("button", { name: "Preview" }));
    await waitFor(() => expect(preview).toHaveBeenCalledTimes(2));
    expect(preview).toHaveBeenNthCalledWith(2, "example", "*", { provider: "forgejo", host: "code.example.org" });
    vi.unstubAllGlobals();
  });

  it("previews rows and defaults selectable rows to selected", async () => {
    preview.mockResolvedValue({
      provider: "github",
      platform_host: "github.com",
      owner: "acme",
      pattern: "*",
      repos: rows,
    });
    renderRepoImportModal({ open: true, onClose: vi.fn(), onImported: vi.fn() });

    await fireEvent.input(screen.getByLabelText("Repository pattern"), {
      target: { value: "acme/*" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Preview" }));

    await screen.findByText("acme/api");
    expect(screen.getByText("Selected 3 of 3")).toBeTruthy();
    expect(
      (
        screen.getByRole("checkbox", {
          name: "Select acme/widget",
        }) as HTMLInputElement
      ).disabled,
    ).toBe(true);
    expect(screen.getByText("Never pushed")).toBeTruthy();
  });

  it("filters, deselects visible rows, and submits remaining selected rows", async () => {
    const onImported = vi.fn();
    preview.mockResolvedValue({
      provider: "github",
      platform_host: "github.com",
      owner: "acme",
      pattern: "*",
      repos: rows,
    });
    bulk.mockResolvedValue(settingsResponse());
    renderRepoImportModal({ open: true, onClose: vi.fn(), onImported });

    await fireEvent.input(screen.getByLabelText("Repository pattern"), {
      target: { value: "acme/*" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Preview" }));
    await screen.findByText("acme/api");

    await fireEvent.input(screen.getByLabelText("Filter repositories"), {
      target: { value: "worker" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "None" }));
    await fireEvent.input(screen.getByLabelText("Filter repositories"), {
      target: { value: "" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Add selected repositories" }));

    await waitFor(() =>
      expect(bulk).toHaveBeenCalledWith([
        {
          provider: "github",
          host: "github.com",
          owner: "acme",
          name: "api",
          repo_path: "acme/api",
        },
        {
          provider: "github",
          host: "github.com",
          owner: "acme",
          name: "empty",
          repo_path: "acme/empty",
        },
      ]),
    );
    expect(onImported).toHaveBeenCalled();
  });

  it("hides private repositories and forks from preview selection", async () => {
    preview.mockResolvedValue({
      provider: "github",
      platform_host: "github.com",
      owner: "acme",
      pattern: "*",
      repos: rows,
    });
    bulk.mockResolvedValue(settingsResponse());
    renderRepoImportModal({ open: true, onClose: vi.fn(), onImported: vi.fn() });

    await fireEvent.input(screen.getByLabelText("Repository pattern"), {
      target: { value: "acme/*" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Preview" }));
    await screen.findByText("acme/api");

    await fireEvent.click(screen.getByLabelText("Hide private"));
    await fireEvent.click(screen.getByLabelText("Hide forks"));
    expect(screen.queryByText("acme/api")).toBeNull();
    expect(screen.queryByText("acme/widget")).toBeNull();
    expect(screen.getByText("Selected 2 of 2")).toBeTruthy();

    await fireEvent.click(screen.getByRole("button", { name: "Add selected repositories" }));

    await waitFor(() =>
      expect(bulk).toHaveBeenCalledWith([
        {
          provider: "github",
          host: "github.com",
          owner: "acme",
          name: "worker",
          repo_path: "acme/worker",
        },
        {
          provider: "github",
          host: "github.com",
          owner: "acme",
          name: "empty",
          repo_path: "acme/empty",
        },
      ]),
    );
  });

  it("does not start duplicate previews while loading", async () => {
    preview.mockReturnValue(new Promise(() => {}));
    renderRepoImportModal({ open: true, onClose: vi.fn(), onImported: vi.fn() });

    const input = screen.getByLabelText("Repository pattern");
    await fireEvent.input(input, { target: { value: "acme/*" } });
    await fireEvent.click(screen.getByRole("button", { name: "Preview" }));
    await fireEvent.keyDown(input, { key: "Enter" });

    expect(preview).toHaveBeenCalledTimes(1);
  });

  it("sets Forgejo and Gitea default hosts and keeps owner patterns non-nested", async () => {
    renderRepoImportModal({ open: true, onClose: vi.fn(), onImported: vi.fn() });

    const host = screen.getByLabelText("Host") as HTMLInputElement;
    const pattern = screen.getByLabelText("Repository pattern");

    await fireEvent.click(screen.getByRole("combobox", { name: /Provider/ }));
    await fireEvent.click(screen.getByRole("option", { name: "Forgejo" }));
    expect(host.value).toBe("codeberg.org");
    await fireEvent.input(pattern, {
      target: { value: "team/subgroup/project-*" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Preview" }));
    expect((await screen.findByRole("alert")).textContent).toContain("Format: owner/pattern");
    expect(preview).not.toHaveBeenCalled();

    await fireEvent.click(screen.getByRole("combobox", { name: /Provider/ }));
    await fireEvent.click(screen.getByRole("option", { name: "Gitea" }));
    expect(host.value).toBe("gitea.com");
    await fireEvent.input(pattern, {
      target: { value: "team/service-*" },
    });
    preview.mockResolvedValueOnce({
      provider: "gitea",
      platform_host: "gitea.com",
      owner: "team",
      pattern: "service-*",
      repos: [],
    });
    await fireEvent.click(screen.getByRole("button", { name: "Preview" }));

    await waitFor(() =>
      expect(preview).toHaveBeenCalledWith("team", "service-*", {
        provider: "gitea",
        host: "gitea.com",
      }),
    );
  });

  it("ignores stale preview responses after input changes", async () => {
    let resolveFirst: (value: RepoPreviewResponse) => void = () => {};
    preview.mockReturnValueOnce(
      new Promise((resolve) => {
        resolveFirst = resolve;
      }),
    );
    renderRepoImportModal({ open: true, onClose: vi.fn(), onImported: vi.fn() });

    await fireEvent.input(screen.getByLabelText("Repository pattern"), {
      target: { value: "acme/*" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Preview" }));
    await fireEvent.input(screen.getByLabelText("Repository pattern"), {
      target: { value: "acme/api-*" },
    });
    resolveFirst({
      provider: "github",
      platform_host: "github.com",
      owner: "acme",
      pattern: "*",
      repos: rows,
    });

    await waitFor(() => expect(screen.queryByText("acme/api")).toBeNull());
    expect(screen.getByText("Selected 0 of 0")).toBeTruthy();
  });

  it("clears stale rows on failed preview", async () => {
    preview.mockResolvedValueOnce({
      provider: "github",
      platform_host: "github.com",
      owner: "acme",
      pattern: "*",
      repos: rows,
    });
    preview.mockRejectedValueOnce(new Error("GitHub API error: boom"));
    renderRepoImportModal({ open: true, onClose: vi.fn(), onImported: vi.fn() });

    await fireEvent.input(screen.getByLabelText("Repository pattern"), {
      target: { value: "acme/*" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Preview" }));
    await screen.findByText("acme/api");
    await fireEvent.input(screen.getByLabelText("Repository pattern"), {
      target: { value: "acme/worker*" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Preview" }));

    expect((await screen.findByRole("alert")).textContent).toContain("GitHub API error: boom");
    expect(screen.queryByText("acme/api")).toBeNull();
  });
});
