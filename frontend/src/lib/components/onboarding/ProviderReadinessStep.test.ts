import { fireEvent, render, screen } from "@testing-library/svelte";
import { describe, expect, it, vi } from "vite-plus/test";
import { listAccounts } from "../../api/generated/accounts/accounts.js";
import ProviderReadinessStep from "./ProviderReadinessTestHarness.svelte";

vi.mock("../../api/generated/accounts/accounts.js", () => ({
  listAccounts: vi.fn().mockResolvedValue({ accounts: [], githubSignIn: false }),
  connectAccount: vi.fn(),
  exchangeGithubDevice: vi.fn(),
  startGithubDevice: vi.fn(),
}));

const callbacks = {
  retrying: false,
  retryError: null,
  onContinueGitHub: vi.fn(),
  onCheckAgain: vi.fn(),
  onOpenSettings: vi.fn(),
  onGithubConnected: vi.fn(),
  onChooseRepositories: vi.fn(),
};

const tooling = {
  git: { available: true },
  gh: { available: false, authenticated: false },
  glab: { available: false, authenticated: false },
};

describe("ProviderReadinessStep", () => {
  it("offers window sign in and token forms", async () => {
    render(ProviderReadinessStep, { props: { ...callbacks, tooling } });
    expect(screen.queryByText("gh auth login")).toBeNull();
    await fireEvent.click(screen.getAllByRole("button", { name: "Connect" })[0]!);
    expect(screen.getByLabelText("Token").getAttribute("type")).toBe("password");
  });

  it("lets a signed in GitHub user continue", () => {
    render(ProviderReadinessStep, {
      props: {
        ...callbacks,
        tooling: { ...tooling, gh: { available: true, authenticated: true, host: "github.com", user: "user-a" } },
      },
    });
    expect(screen.getByRole("button", { name: "Continue with GitHub" })).toBeTruthy();
  });

  it("offers repository selection for an already connected host", async () => {
    vi.mocked(listAccounts).mockResolvedValueOnce({
      accounts: [{ kind: "forgejo", host: "code.example.org", ready: true }],
      githubSignIn: false,
    });
    render(ProviderReadinessStep, { props: { ...callbacks, tooling } });
    await fireEvent.click(await screen.findByRole("button", { name: "Choose repositories" }));
    expect(callbacks.onChooseRepositories).toHaveBeenCalledWith("forgejo", "code.example.org");
  });

  it("selects repositories separately for each connected host", async () => {
    vi.mocked(listAccounts).mockResolvedValueOnce({
      accounts: [
        { kind: "forgejo", host: "one.example.org", ready: true },
        { kind: "forgejo", host: "two.example.org", ready: true },
      ],
      githubSignIn: false,
    });
    render(ProviderReadinessStep, { props: { ...callbacks, tooling } });
    const buttons = await screen.findAllByRole("button", { name: "Choose repositories" });
    expect(buttons).toHaveLength(2);
    await fireEvent.click(buttons[0]!);
    await fireEvent.click(buttons[1]!);
    expect(callbacks.onChooseRepositories).toHaveBeenCalledWith("forgejo", "one.example.org");
    expect(callbacks.onChooseRepositories).toHaveBeenCalledWith("forgejo", "two.example.org");
  });

  it("does not treat an enterprise GitHub account as github.com sign in", async () => {
    vi.mocked(listAccounts).mockResolvedValueOnce({
      accounts: [{ kind: "github", host: "ghe.example.org", ready: true }],
      githubSignIn: false,
    });
    render(ProviderReadinessStep, { props: { ...callbacks, tooling } });
    await screen.findByText("ghe.example.org");
    await fireEvent.click(screen.getAllByRole("button", { name: "Connect" })[0]!);
    expect(screen.getByLabelText("Token")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Continue with GitHub" })).toBeNull();
  });
});
