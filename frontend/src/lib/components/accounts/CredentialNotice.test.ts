import { cleanup, fireEvent, screen, waitFor } from "@testing-library/svelte";
import { Effect, Layer } from "effect";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { connectAccount, listAccounts } from "../../api/generated/accounts/accounts.js";
import type { SettingsSnapshot } from "../../stores/settings-workflow.js";
import { makeStartupSnapshot } from "../../../test/startupSnapshot.js";

const { readLocal, restart } = vi.hoisted(() => ({
  readLocal: vi.fn<() => Promise<SettingsSnapshot>>(),
  restart: vi.fn<() => Promise<SettingsSnapshot>>(),
}));

vi.mock("../../api/generated/accounts/accounts.js", () => ({
  listAccounts: vi.fn(),
  connectAccount: vi.fn(),
  exchangeGithubDevice: vi.fn(),
  startGithubDevice: vi.fn(),
}));

vi.mock("../../stores/settings-workflow.js", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../stores/settings-workflow.js")>();
  const { ApiProblemError } = await import("../../api/effect-errors.js");
  const failure = (operation: string, cause: unknown) =>
    new ApiProblemError({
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
      readLocal: Effect.tryPromise({ try: () => readLocal(), catch: (cause) => failure("read settings", cause) }),
      restart: Effect.tryPromise({ try: () => restart(), catch: (cause) => failure("restart", cause) }),
    }),
  };
});

import { renderWithAppRuntime } from "../../../test/renderWithAppRuntime.js";
import CredentialNotice from "./CredentialNotice.svelte";

const message = "Merging needs your GitHub account.";
const spoke = {
  ...makeStartupSnapshot(),
  fleet: {
    ...makeStartupSnapshot().fleet,
    role: "spoke",
    hub: { node_id: "hub-node", base_url: "https://hub.example" },
  },
} as SettingsSnapshot;

function renderNotice() {
  const onReady = vi.fn();
  renderWithAppRuntime(CredentialNotice, { host: "github.com", message, onReady });
  return { onReady };
}

async function signInWithToken(restartRequired: boolean): Promise<void> {
  vi.mocked(connectAccount).mockResolvedValue({
    kind: "github",
    host: "github.com",
    login: "user",
    ready: true,
    restartRequired,
  });
  await fireEvent.click(await screen.findByRole("button", { name: "Sign in with GitHub" }));
  await fireEvent.click(screen.getByRole("button", { name: "Use a token instead" }));
  await fireEvent.input(screen.getByLabelText("Token"), { target: { value: "example-token" } });
  await fireEvent.click(screen.getByRole("button", { name: "Connect" }));
}

describe("CredentialNotice", () => {
  beforeEach(() => {
    vi.mocked(listAccounts).mockResolvedValue({ accounts: [], githubSignIn: true });
    readLocal.mockResolvedValue(makeStartupSnapshot());
  });

  afterEach(() => {
    cleanup();
    vi.resetAllMocks();
  });

  it("runs onReady at once when the sign-in needs no restart", async () => {
    const { onReady } = renderNotice();
    expect(screen.getByText(message)).toBeTruthy();

    await signInWithToken(false);

    await waitFor(() => expect(onReady).toHaveBeenCalledOnce());
    expect(screen.queryByRole("button", { name: "Restart now" })).toBeNull();
  });

  it("shows the restart bar first when the sign-in needs a restart, then runs onReady", async () => {
    restart.mockResolvedValue(makeStartupSnapshot());
    const { onReady } = renderNotice();

    await signInWithToken(true);

    expect(await screen.findByText("Restart Forge to use this token.")).toBeTruthy();
    expect(onReady).not.toHaveBeenCalled();
    await fireEvent.click(screen.getByRole("button", { name: "Restart now" }));
    await waitFor(() => expect(onReady).toHaveBeenCalledOnce());
  });

  it("links a spoke to its hub's accounts page and offers no local sign-in", async () => {
    readLocal.mockResolvedValue(spoke);
    renderNotice();

    const link = await screen.findByRole("link", { name: "Connect on hub" });
    expect(link.getAttribute("href")).toBe("https://hub.example/settings?section=settings-accounts");
    expect(screen.queryByRole("button", { name: "Sign in with GitHub" })).toBeNull();
  });

  it("offers Check again instead of a sign-in when settings fail to load, then recovers", async () => {
    readLocal.mockRejectedValueOnce(new Error("Could not reach Kenn Forge"));
    renderNotice();

    expect(await screen.findByText(/Couldn't load settings/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Sign in with GitHub" })).toBeNull();
    await fireEvent.click(screen.getByRole("button", { name: "Check again" }));

    expect(await screen.findByRole("button", { name: "Sign in with GitHub" })).toBeTruthy();
  });

  it("offers a token instead of a browser sign-in when browser sign-in is unavailable", async () => {
    vi.mocked(listAccounts).mockResolvedValue({ accounts: [], githubSignIn: false });
    renderNotice();

    await fireEvent.click(await screen.findByRole("button", { name: "Add a GitHub token" }));

    expect(screen.getByLabelText("Token")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Sign in with GitHub" })).toBeNull();
  });

  it("offers Check again instead of a sign-in when the account list fails to load", async () => {
    vi.mocked(listAccounts).mockRejectedValueOnce(new Error("Could not reach Kenn Forge"));
    renderNotice();

    expect(await screen.findByRole("button", { name: "Check again" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Sign in with GitHub" })).toBeNull();
  });
});
