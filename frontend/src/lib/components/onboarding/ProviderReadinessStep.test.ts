import { fireEvent, render, screen, waitFor, within } from "@testing-library/svelte";
import { tick } from "svelte";
import { beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { connectAccount, listAccounts } from "../../api/generated/accounts/accounts.js";
import ProviderReadinessStep from "./ProviderReadinessTestHarness.svelte";

vi.mock("../../api/generated/accounts/accounts.js", () => ({
  listAccounts: vi.fn().mockResolvedValue({ accounts: [], githubSignIn: false }),
  connectAccount: vi.fn(),
}));

const callbacks = {
  retrying: false,
  retryError: null,
  onContinueGitHub: vi.fn(),
  onCheckAgain: vi.fn(),
  onChooseRepositories: vi.fn(),
};

const tooling = {
  git: { available: true },
  gh: { available: false, authenticated: false },
  glab: { available: false, authenticated: false },
};

describe("ProviderReadinessStep", () => {
  beforeEach(() => {
    vi.resetAllMocks();
    vi.mocked(listAccounts).mockResolvedValue({ accounts: [], githubSignIn: false });
  });
  it("offers App access and personal connection together", async () => {
    vi.mocked(listAccounts).mockResolvedValueOnce({
      accounts: [{ kind: "github", host: "github.com", ready: true, credential: false }],
      githubSignIn: false,
    });
    render(ProviderReadinessStep, { props: { ...callbacks, tooling } });
    const row = screen.getByText("GitHub", { selector: "strong" }).closest('[role="listitem"]')!;
    await within(row).findByRole("button", { name: "Choose repositories" });
    expect(within(row).getByRole("button", { name: "Connect" })).toBeTruthy();
  });
  it("keeps readiness and restart guidance until restart for App-backed and unavailable hosts", async () => {
    for (const ready of [true, false]) {
      vi.mocked(listAccounts).mockResolvedValueOnce({
        accounts: [{ kind: "github", host: "github.com", ready, credential: false }],
        githubSignIn: false,
      });
      vi.mocked(connectAccount).mockResolvedValueOnce({
        kind: "github",
        host: "github.com",
        login: "user",
        ready,
        restartRequired: true,
      });
      const onCheckAgain = vi.fn();
      const view = render(ProviderReadinessStep, { props: { ...callbacks, onCheckAgain, tooling } });
      const row = screen.getByText("GitHub", { selector: "strong" }).closest('[role="listitem"]')!;
      await fireEvent.click(await within(row).findByRole("button", { name: "Connect" }));
      await fireEvent.input(within(row).getByLabelText("Token"), { target: { value: "example-token" } });
      await fireEvent.click(within(row).getByRole("button", { name: "Connect" }));
      expect(await screen.findByText("Restart Forge to use this token.")).toBeTruthy();
      if (ready) {
        await within(row).findByRole("button", { name: "Choose repositories" });
      } else {
        expect(within(row).queryByRole("button", { name: "Choose repositories" })).toBeNull();
      }
      expect(onCheckAgain).not.toHaveBeenCalled();
      view.unmount();
    }
  });
  it("hides Connect for a working token", async () => {
    vi.mocked(listAccounts).mockResolvedValueOnce({
      accounts: [{ kind: "github", host: "github.com", ready: true, credential: true }],
      githubSignIn: false,
    });
    render(ProviderReadinessStep, { props: { ...callbacks, tooling } });
    const row = screen.getByText("GitHub", { selector: "strong" }).closest('[role="listitem"]')!;
    await within(row).findByRole("button", { name: "Choose repositories" });
    expect(within(row).queryByRole("button", { name: "Connect" })).toBeNull();
  });
  it("refreshes a saved account after its host starts", async () => {
    vi.mocked(listAccounts)
      .mockResolvedValueOnce({ accounts: [], githubSignIn: false })
      .mockResolvedValueOnce({
        accounts: [{ kind: "forgejo", host: "code.example.org", ready: true, credential: true }],
        githubSignIn: false,
      });
    vi.mocked(connectAccount).mockResolvedValueOnce({
      kind: "forgejo",
      host: "code.example.org",
      login: "user",
      ready: false,
      restartRequired: false,
    });
    const onCheckAgain = vi.fn();
    render(ProviderReadinessStep, { props: { ...callbacks, onCheckAgain, tooling } });
    await waitFor(() => expect(listAccounts).toHaveBeenCalled());
    const row = screen.getByText("Forgejo", { selector: "strong" }).closest('[role="listitem"]')!;
    await fireEvent.click(within(row).getByRole("button", { name: "Connect" }));
    await fireEvent.input(within(row).getByLabelText("Host"), { target: { value: "code.example.org" } });
    await fireEvent.input(within(row).getByLabelText("Token"), { target: { value: "example-token" } });
    await fireEvent.click(within(row).getByRole("button", { name: "Connect" }));
    await within(row).findByRole("alert");
    await fireEvent.click(screen.getByRole("button", { name: "Check again" }));
    expect(onCheckAgain).toHaveBeenCalledOnce();
    await within(row).findByRole("button", { name: "Choose repositories" });
    expect(connectAccount).toHaveBeenCalledTimes(1);
  });

  it("keeps a newly connected account when the initial account list arrives late", async () => {
    let finishList: (value: Awaited<ReturnType<typeof listAccounts>>) => void = () => {};
    vi.mocked(listAccounts).mockReturnValueOnce(
      new Promise((resolve) => {
        finishList = resolve;
      }),
    );
    vi.mocked(connectAccount).mockResolvedValueOnce({
      kind: "forgejo",
      host: "code.example.org",
      login: "user",
      ready: true,
      restartRequired: false,
    });
    render(ProviderReadinessStep, { props: { ...callbacks, tooling } });
    const row = screen.getByText("Forgejo", { selector: "strong" }).closest('[role="listitem"]')!;
    await fireEvent.click(within(row).getByRole("button", { name: "Connect" }));
    await fireEvent.input(within(row).getByLabelText("Host"), { target: { value: "code.example.org" } });
    await fireEvent.input(within(row).getByLabelText("Token"), { target: { value: "example-token" } });
    await fireEvent.click(within(row).getByRole("button", { name: "Connect" }));
    await within(row).findByRole("button", { name: "Choose repositories" });
    finishList({ accounts: [], githubSignIn: false });
    await tick();
    expect(within(row).getByText(/code.example.org/)).toBeTruthy();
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

  it("selects repositories separately for each connected host", async () => {
    vi.mocked(listAccounts).mockResolvedValueOnce({
      accounts: [
        { kind: "forgejo", host: "one.example.org", ready: true, credential: true },
        { kind: "forgejo", host: "two.example.org", ready: true, credential: true },
        { kind: "github", host: "ghe.example.org", ready: true, credential: true },
      ],
      githubSignIn: false,
    });
    render(ProviderReadinessStep, { props: { ...callbacks, tooling } });
    expect(await screen.findAllByRole("button", { name: "Choose repositories" })).toHaveLength(3);
    for (const [provider, host] of [
      ["forgejo", "one.example.org"],
      ["forgejo", "two.example.org"],
      ["github", "ghe.example.org"],
    ]) {
      const row = screen.getByText(host).parentElement!;
      await fireEvent.click(within(row).getByRole("button", { name: "Choose repositories" }));
      expect(callbacks.onChooseRepositories).toHaveBeenCalledWith(provider, host);
    }
  });

  it("offers host-specific sign-in for an unauthenticated GitHub Enterprise host", async () => {
    render(ProviderReadinessStep, {
      props: {
        ...callbacks,
        tooling: { ...tooling, gh: { available: true, authenticated: false, host: "ghe.example.org" } },
      },
    });
    expect(screen.getByText(/For ghe.example.org/).textContent).toContain("gh auth login --hostname ghe.example.org");
  });

  it("keeps Enterprise sign-in guidance when a GitHub.com token is ready", async () => {
    vi.mocked(listAccounts).mockResolvedValueOnce({
      accounts: [
        { kind: "github", host: "github.com", ready: true, credential: true },
        { kind: "github", host: "ghe.example.org", ready: false, credential: false },
      ],
      githubSignIn: false,
    });
    render(ProviderReadinessStep, {
      props: {
        ...callbacks,
        tooling: {
          ...tooling,
          gh: { available: true, authenticated: false, host: "ghe.example.org" },
          github_token: { source: "config", ready: true },
        },
      },
    });
    await screen.findByRole("button", { name: "Choose repositories" });
    expect(screen.getByText(/For ghe.example.org/).textContent).toContain("gh auth login --hostname ghe.example.org");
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
      accounts: [{ kind: "github", host: "ghe.example.org", ready: true, credential: true }],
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
