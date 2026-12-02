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
  it("links a spoke to its hub instead of offering Connect", async () => {
    vi.mocked(listAccounts).mockResolvedValueOnce({
      accounts: [{ kind: "forgejo", host: "code.example.org", ready: false, credential: false }],
      githubSignIn: false,
    });
    render(ProviderReadinessStep, {
      props: { ...callbacks, tooling, hub: { node_id: "hub-node", base_url: "https://hub.example" } },
    });
    const link = await screen.findByRole("link", { name: "Connect on hub" });
    expect(link.getAttribute("href")).toBe("https://hub.example/settings?section=settings-accounts");
    await waitFor(() => expect(listAccounts).toHaveBeenCalled());
    expect(screen.queryByRole("button", { name: "Connect" })).toBeNull();
    expect(screen.queryByLabelText("Token")).toBeNull();
  });
  it.each([false, true])("offers App access with credential=%s", async (credential) => {
    vi.mocked(listAccounts).mockResolvedValueOnce({
      accounts: [{ kind: "github", host: "github.com", ready: true, credential }],
      githubSignIn: false,
    });
    render(ProviderReadinessStep, { props: { ...callbacks, tooling } });
    const row = screen.getByText("GitHub", { selector: "strong" }).closest('[role="listitem"]')!;
    await within(row).findByRole("button", { name: "Choose repositories" });
    expect(Boolean(within(row).queryByRole("button", { name: "Connect" }))).toBe(!credential);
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

  it("connects a second Forgejo host", async () => {
    vi.mocked(listAccounts).mockResolvedValueOnce({
      accounts: [{ kind: "forgejo", host: "one.example.org", ready: true, credential: true }],
      githubSignIn: false,
    });
    vi.mocked(connectAccount).mockResolvedValueOnce({
      kind: "forgejo",
      host: "two.example.org",
      login: "user",
      ready: true,
      restartRequired: false,
    });
    render(ProviderReadinessStep, { props: { ...callbacks, tooling } });
    const row = screen.getByText("Forgejo", { selector: "strong" }).closest<HTMLElement>('[role="listitem"]')!;
    await fireEvent.click(await within(row).findByRole("button", { name: "Add host" }));
    expect((within(row).getByLabelText("Host") as HTMLInputElement).value).toBe("");
    await fireEvent.input(within(row).getByLabelText("Host"), { target: { value: "two.example.org" } });
    await fireEvent.input(within(row).getByLabelText("Token"), { target: { value: "example-token" } });
    await fireEvent.click(within(row).getByRole("button", { name: "Connect" }));
    expect(await within(row).findByText(/two\.example\.org/)).toBeTruthy();
    expect(within(row).getByText(/one\.example\.org/)).toBeTruthy();
    expect(within(row).getAllByRole("button", { name: "Choose repositories" })).toHaveLength(2);
    expect(connectAccount).toHaveBeenCalledWith(
      { kind: "forgejo", host: "two.example.org", token: "example-token" },
      expect.objectContaining({ signal: expect.any(AbortSignal) }),
    );
  });

  it("keeps restart guidance after another provider connects", async () => {
    vi.mocked(connectAccount)
      .mockResolvedValueOnce({ kind: "gitlab", host: "gitlab.com", login: "user", ready: false, restartRequired: true })
      .mockResolvedValueOnce({
        kind: "forgejo",
        host: "codeberg.org",
        login: "user",
        ready: true,
        restartRequired: false,
      });
    render(ProviderReadinessStep, { props: { ...callbacks, tooling } });
    await waitFor(() => expect(listAccounts).toHaveBeenCalled());
    const gitlab = screen.getByText("GitLab", { selector: "strong" }).closest<HTMLElement>('[role="listitem"]')!;
    await fireEvent.click(within(gitlab).getByRole("button", { name: "Connect" }));
    expect((within(gitlab).getByLabelText("Host") as HTMLInputElement).value).toBe("gitlab.com");
    await fireEvent.input(within(gitlab).getByLabelText("Token"), { target: { value: "example-token" } });
    await fireEvent.click(within(gitlab).getByRole("button", { name: "Connect" }));
    await screen.findByText("Restart Forge to use this token.");
    const forgejo = screen.getByText("Forgejo", { selector: "strong" }).closest<HTMLElement>('[role="listitem"]')!;
    await fireEvent.click(within(forgejo).getByRole("button", { name: "Connect" }));
    await fireEvent.input(within(forgejo).getByLabelText("Token"), { target: { value: "example-token" } });
    await fireEvent.click(within(forgejo).getByRole("button", { name: "Connect" }));
    await within(forgejo).findByRole("button", { name: "Choose repositories" });
    expect(screen.getByText("Restart Forge to use this token.")).toBeTruthy();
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

  it.each([
    { name: "unready host", available: true, accounts: [], hint: true },
    {
      name: "another host ready",
      available: true,
      accounts: [
        { kind: "github", host: "github.com", ready: true, credential: true },
        { kind: "github", host: "ghe.example.org", ready: false, credential: false },
      ],
      hint: true,
    },
    { name: "CLI unavailable", available: false, accounts: [], hint: false },
    {
      name: "host ready",
      available: true,
      accounts: [{ kind: "github", host: "ghe.example.org", ready: true, credential: true }],
      hint: false,
    },
  ])("shows Enterprise sign-in guidance for $name", async ({ available, accounts, hint }) => {
    vi.mocked(listAccounts).mockResolvedValueOnce({ accounts, githubSignIn: false });
    render(ProviderReadinessStep, {
      props: {
        ...callbacks,
        tooling: { ...tooling, gh: { available, authenticated: false, host: "ghe.example.org" } },
      },
    });
    await waitFor(() => expect(listAccounts).toHaveBeenCalled());
    if (accounts.some((account) => account.ready)) await screen.findByRole("button", { name: "Choose repositories" });
    if (hint)
      expect(screen.getByText(/For ghe.example.org/).textContent).toContain("gh auth login --hostname ghe.example.org");
    else expect(screen.queryByText(/For ghe.example.org/)).toBeNull();
  });

  it("explains how to recover a rejected configured token", () => {
    render(ProviderReadinessStep, {
      props: {
        ...callbacks,
        tooling: {
          ...tooling,
          gh: { available: true, authenticated: false, host: "ghe.example.org" },
          github_token: { source: "EXAMPLE_TOKEN", ready: false },
        },
      },
    });
    expect(screen.getByText(/configured.*token/i).textContent).toMatch(/restart/i);
    expect(screen.queryByText(/gh auth login/)).toBeNull();
  });
});
