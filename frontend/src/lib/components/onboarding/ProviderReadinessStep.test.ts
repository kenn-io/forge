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
  onChooseRepositories: vi.fn(),
};

const tooling = {
  git: { available: true },
  gh: { available: false, authenticated: false },
  glab: { available: false, authenticated: false },
};

describe("ProviderReadinessStep", () => {
  it("lets a signed in GitHub user continue", () => {
    render(ProviderReadinessStep, {
      props: {
        ...callbacks,
        tooling: { ...tooling, gh: { available: true, authenticated: true, host: "github.com", user: "user-a" } },
      },
    });
    expect(screen.getByRole("button", { name: "Continue with GitHub" })).toBeTruthy();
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

  it("offers host-specific sign-in for an unauthenticated GitHub Enterprise host", async () => {
    const onCheckAgain = vi.fn();
    render(ProviderReadinessStep, {
      props: {
        ...callbacks,
        onCheckAgain,
        tooling: { ...tooling, gh: { available: true, authenticated: false, host: "ghe.example.org" } },
      },
    });
    expect(screen.getByText(/For ghe.example.org/).textContent).toContain("gh auth login --hostname ghe.example.org");
    await fireEvent.click(screen.getByRole("button", { name: "Connect github.com" }));
    expect((screen.getByLabelText("Host") as HTMLInputElement).value).toBe("github.com");
    await fireEvent.click(screen.getByRole("button", { name: "Check again" }));
    expect(onCheckAgain).toHaveBeenCalledOnce();
  });

  it("explains how to recover a rejected configured token", () => {
    render(ProviderReadinessStep, {
      props: {
        ...callbacks,
        tooling: {
          ...tooling,
          gh: { available: true, authenticated: false, host: "ghe.example.org" },
          github_token: { source: "config", ready: false },
        },
      },
    });
    expect(screen.getByText(/configured.*token/i).textContent).toMatch(/restart/i);
    expect(screen.queryByText(/gh auth login/)).toBeNull();
  });

  it("does not suggest an unavailable GitHub CLI", () => {
    render(ProviderReadinessStep, {
      props: {
        ...callbacks,
        tooling: { ...tooling, gh: { available: false, authenticated: false, host: "ghe.example.org" } },
      },
    });
    expect(screen.queryByText(/For ghe.example.org/)).toBeNull();
  });

  it("does not suggest signing in to an already ready Enterprise host", async () => {
    vi.mocked(listAccounts).mockResolvedValueOnce({
      accounts: [{ kind: "github", host: "ghe.example.org", ready: true }],
      githubSignIn: false,
    });
    render(ProviderReadinessStep, {
      props: {
        ...callbacks,
        tooling: { ...tooling, gh: { available: true, authenticated: false, host: "ghe.example.org" } },
      },
    });
    await screen.findByText("ghe.example.org");
    expect(screen.queryByText(/For ghe.example.org/)).toBeNull();
  });
});
