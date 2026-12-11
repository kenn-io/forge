import { createRawSnippet, tick, type ComponentProps } from "svelte";
import { fireEvent, screen, waitFor, within } from "@testing-library/svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { connectAccount, listAccounts } from "../../api/generated/accounts/accounts.js";
import { renderWithAppRuntime } from "../../../test/renderWithAppRuntime.js";
import ProviderReadinessStep from "./ProviderReadinessStep.svelte";

vi.mock("../../api/generated/accounts/accounts.js", () => ({
  listAccounts: vi.fn().mockResolvedValue({ accounts: [], githubSignIn: false }),
  connectAccount: vi.fn(),
}));

const callbacks = {
  busy: false,
  hubResolved: true,
  retrying: false,
  retryError: null,
  onCheckAgain: vi.fn(),
  onContinueGitHub: vi.fn(),
  onChooseRepositories: vi.fn(),
};

const tooling = {
  git: { available: true },
  gh: { available: false, authenticated: false },
  glab: { available: false, authenticated: false },
};

// jsdom has no inert attribute reflection, so read the property Svelte sets.
function insideInert(element: HTMLElement): boolean {
  for (let node: HTMLElement | null = element; node; node = node.parentElement) {
    if ((node as HTMLElement & { inert?: boolean }).inert === true) return true;
  }
  return false;
}

// jsdom has no Clipboard API; copyToClipboard reports failure without one.
function stubClipboard(writeText: (text: string) => Promise<void>): void {
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
}

function renderStep(componentProps: ComponentProps<typeof ProviderReadinessStep>): void {
  renderWithAppRuntime(ProviderReadinessStep, componentProps);
}

function githubRow(): HTMLElement {
  return screen.getByText("GitHub", { selector: "strong" }).closest<HTMLElement>('[role="listitem"]')!;
}

async function openForgejo(): Promise<HTMLElement> {
  const other = screen.getByText("GitLab, Forgejo, or Gitea").closest<HTMLElement>('[role="listitem"]')!;
  await fireEvent.click(within(other).getByRole("button", { name: "GitLab, Forgejo, or Gitea" }));
  const forgejo = screen.getByText("Forgejo", { selector: "strong" }).closest<HTMLElement>('[role="listitem"]')!;
  await fireEvent.click(within(forgejo).getByRole("button", { name: "Connect" }));
  return forgejo;
}

describe("ProviderReadinessStep", () => {
  beforeEach(() => {
    vi.resetAllMocks();
    vi.mocked(listAccounts).mockResolvedValue({ accounts: [], githubSignIn: false });
  });
  afterEach(() => {
    Reflect.deleteProperty(navigator, "clipboard");
  });
  it("does not offer a dead connection action when GitHub CLI is ready", async () => {
    renderStep({
      ...callbacks,
      tooling: { ...tooling, gh: { available: true, authenticated: true, host: "github.com", user: "user" } },
    });
    const row = screen.getByText("GitHub", { selector: "strong" }).closest<HTMLElement>('[role="listitem"]')!;
    expect(within(row).getByRole("button", { name: "Continue with GitHub" })).toBeTruthy();
    expect(within(row).queryByRole("button", { name: /^Connect|Sign in with GitHub/ })).toBeNull();
  });
  it.each([
    { githubSignIn: false, label: "Connect with a token" },
    { githubSignIn: true, label: "Sign in with GitHub" },
  ])("labels GitHub's action $label when browser sign-in is $githubSignIn", async ({ githubSignIn, label }) => {
    vi.mocked(listAccounts).mockResolvedValueOnce({ accounts: [], githubSignIn });
    renderStep({ ...callbacks, tooling });
    const row = screen.getByText("GitHub", { selector: "strong" }).closest<HTMLElement>('[role="listitem"]')!;
    expect(await within(row).findByRole("button", { name: label })).toBeTruthy();
  });
  it.each([true, false])("opens GitHub's token form while the lookup is pending and keeps typed input when sign-in is %s", async (githubSignIn) => {
    const list = Promise.withResolvers<Awaited<ReturnType<typeof listAccounts>>>();
    vi.mocked(listAccounts).mockReturnValueOnce(list.promise);
    renderStep({ ...callbacks, tooling });
    const row = githubRow();
    const connect = within(row).getByRole<HTMLButtonElement>("button", { name: "Connect" });
    expect(connect.disabled).toBe(false);
    await fireEvent.click(connect);
    const token = within(row).getByLabelText<HTMLInputElement>("Token");
    await fireEvent.input(token, { target: { value: "ghp_typed" } });
    list.resolve({ accounts: [], githubSignIn });
    await waitFor(() => expect(listAccounts).toHaveBeenCalledTimes(1));
    await tick();
    expect(within(row).getByLabelText<HTMLInputElement>("Token").value).toBe("ghp_typed");
    expect(within(row).queryByRole("button", { name: "Use a token instead" })).toBeNull();
  });
  it.each([
    { githubSignIn: false, field: "Token" },
    { githubSignIn: true, field: "" },
  ])("opens GitHub's form for sign-in $githubSignIn once the lookup answers", async ({ githubSignIn, field }) => {
    const list = Promise.withResolvers<Awaited<ReturnType<typeof listAccounts>>>();
    vi.mocked(listAccounts).mockReturnValueOnce(list.promise);
    renderStep({ ...callbacks, tooling });
    const row = githubRow();
    list.resolve({ accounts: [], githubSignIn });
    const action = await within(row).findByRole<HTMLButtonElement>("button", {
      name: githubSignIn ? "Sign in with GitHub" : "Connect with a token",
    });
    expect(action.disabled).toBe(false);
    await fireEvent.click(action);
    if (field) {
      expect(within(row).getByLabelText(field)).toBeTruthy();
      expect(within(row).getByRole("link", { name: "Create one on GitHub" })).toBeTruthy();
    } else {
      expect(within(row).getByRole("button", { name: "Use a token instead" })).toBeTruthy();
      expect(within(row).queryByLabelText("Token")).toBeNull();
    }
  });
  it("opens the token form after a failed lookup and keeps it when a later lookup offers browser sign-in", async () => {
    vi.mocked(listAccounts).mockRejectedValueOnce(new Error("offline"));
    renderStep({ ...callbacks, tooling });
    const row = githubRow();
    await fireEvent.click(await within(row).findByRole("button", { name: "Connect with a token" }));
    expect(within(row).getByLabelText("Token")).toBeTruthy();
    vi.mocked(listAccounts).mockResolvedValueOnce({ accounts: [], githubSignIn: true });
    await fireEvent.click(within(row).getByRole("button", { name: "Check again" }));
    await waitFor(() => expect(listAccounts).toHaveBeenCalledTimes(2));
    await tick();
    expect(within(row).getByLabelText("Token")).toBeTruthy();
    expect(within(row).queryByRole("button", { name: "Use a token instead" })).toBeNull();
  });
  it("enables GitHub's action when another host connects while the lookup is pending", async () => {
    const list = Promise.withResolvers<Awaited<ReturnType<typeof listAccounts>>>();
    vi.mocked(listAccounts).mockReturnValueOnce(list.promise);
    vi.mocked(connectAccount).mockResolvedValueOnce({
      kind: "forgejo",
      host: "code.example.org",
      login: "user",
      ready: true,
      restartRequired: false,
    });
    renderStep({ ...callbacks, tooling });
    const forgejo = await openForgejo();
    await fireEvent.input(within(forgejo).getByLabelText("Host"), { target: { value: "code.example.org" } });
    await fireEvent.input(within(forgejo).getByLabelText("Token"), { target: { value: "example-token" } });
    await fireEvent.click(within(forgejo).getByRole("button", { name: "Connect" }));
    await within(forgejo).findByRole("button", { name: "Choose repositories" });
    list.resolve({ accounts: [], githubSignIn: false });
    const action = await within(githubRow()).findByRole<HTMLButtonElement>("button", { name: "Connect with a token" });
    expect(action.disabled).toBe(false);
  });
  it("offers browser sign-in after a failed lookup succeeds on retry and the token form closes", async () => {
    vi.mocked(listAccounts).mockRejectedValueOnce(new Error("offline"));
    renderStep({ ...callbacks, tooling });
    const row = githubRow();
    await fireEvent.click(await within(row).findByRole("button", { name: "Connect with a token" }));
    vi.mocked(listAccounts).mockResolvedValueOnce({ accounts: [], githubSignIn: true });
    await fireEvent.click(within(row).getByRole("button", { name: "Check again" }));
    await waitFor(() => expect(listAccounts).toHaveBeenCalledTimes(2));
    await tick();
    expect(within(row).getByLabelText("Token")).toBeTruthy();
    await fireEvent.click(within(row).getByRole("button", { name: "Cancel" }));
    await fireEvent.click(await within(row).findByRole("button", { name: "Sign in with GitHub" }));
    expect(within(row).getByRole("button", { name: "Use a token instead" })).toBeTruthy();
    expect(within(row).queryByLabelText("Token")).toBeNull();
  });
  it("keeps browser sign-in when a stale lookup fails after one succeeded", async () => {
    const first = Promise.withResolvers<Awaited<ReturnType<typeof listAccounts>>>();
    const second = Promise.withResolvers<Awaited<ReturnType<typeof listAccounts>>>();
    vi.mocked(listAccounts).mockReturnValueOnce(first.promise).mockReturnValueOnce(second.promise);
    renderStep({ ...callbacks, tooling });
    const forgejo = await openForgejo();
    await fireEvent.click(within(forgejo).getByRole("button", { name: "Check again" }));
    second.resolve({ accounts: [], githubSignIn: true });
    const row = githubRow();
    await within(row).findByRole("button", { name: "Sign in with GitHub" });
    first.reject(new Error("offline"));
    await tick();
    await tick();
    expect(within(row).getByRole("button", { name: "Sign in with GitHub" })).toBeTruthy();
  });
  it("links a spoke to its hub instead of offering Connect", async () => {
    vi.mocked(listAccounts).mockResolvedValueOnce({
      accounts: [{ kind: "forgejo", host: "code.example.org", ready: false, credential: false }],
      githubSignIn: false,
    });
    renderStep({ ...callbacks, tooling, hub: { node_id: "hub-node", base_url: "https://hub.example" } });
    expect(screen.queryByText(/GitHub CLI/)).toBeNull();
    await fireEvent.click(
      within(screen.getByText("GitHub", { selector: "strong" }).closest<HTMLElement>('[role="listitem"]')!).getByRole(
        "button",
        { name: "Details" },
      ),
    );
    expect(await screen.findByRole("link", { name: "Connect on hub" })).toBeTruthy();
    await waitFor(() => expect(listAccounts).toHaveBeenCalled());
    expect(
      within(screen.getByText("GitHub", { selector: "strong" }).closest<HTMLElement>('[role="listitem"]')!).queryByRole(
        "button",
        { name: "Details" },
      ),
    ).toBeNull();
  });
  it.each([true, false])("keeps readiness %s and restart guidance across hosts", async (ready) => {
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
    renderStep({ ...callbacks, onCheckAgain, tooling });
    const row = screen.getByText("GitHub", { selector: "strong" }).closest<HTMLElement>('[role="listitem"]')!;
    await fireEvent.click(await within(row).findByRole("button", { name: /Connect with a token|Add host/ }));
    await fireEvent.input(within(row).getByLabelText("Token"), { target: { value: "example-token" } });
    await fireEvent.click(within(row).getByRole("button", { name: "Connect" }));
    expect(await screen.findByText("Restart Forge to use this token.")).toBeTruthy();
    expect(onCheckAgain).not.toHaveBeenCalled();
    expect(within(row).queryByRole("button", { name: "Add host" })).toBeNull();
    const other = screen.getByText("GitLab, Forgejo, or Gitea").closest<HTMLElement>('[role="listitem"]')!;
    await fireEvent.click(within(other).getByRole("button", { name: "GitLab, Forgejo, or Gitea" }));
    const forgejo = screen.getByText("Forgejo", { selector: "strong" }).closest<HTMLElement>('[role="listitem"]')!;
    await fireEvent.click(within(forgejo).getByRole("button", { name: "Connect" }));
    expect(screen.getByText("Restart Forge to use this token.")).toBeTruthy();
    vi.mocked(connectAccount).mockResolvedValueOnce({
      kind: "forgejo",
      host: "code.example.org",
      login: "user",
      ready: true,
      restartRequired: false,
    });
    await fireEvent.input(within(forgejo).getByLabelText("Host"), { target: { value: "code.example.org" } });
    await fireEvent.input(within(forgejo).getByLabelText("Token"), { target: { value: "example-token" } });
    await fireEvent.click(within(forgejo).getByRole("button", { name: "Connect" }));
    await within(forgejo).findByRole("button", { name: "Choose repositories" });
    expect(screen.getByText("Restart Forge to use this token.")).toBeTruthy();
    if (!ready) {
      expect(within(row).queryByRole("button", { name: "Choose repositories" })).toBeNull();
      return;
    }
    await within(row).findByRole("button", { name: "Choose repositories" });
  });

  it("offers one host picker without attention badges", async () => {
    renderStep({ ...callbacks, tooling });
    expect(screen.queryByText("Needs attention")).toBeNull();
    expect(screen.getByText("GitLab, Forgejo, or Gitea")).toBeTruthy();
    const row = screen.getByText("GitLab, Forgejo, or Gitea").closest<HTMLElement>('[role="listitem"]')!;
    await fireEvent.click(within(row).getByRole("button", { name: "GitLab, Forgejo, or Gitea" }));
    expect(screen.getByText("Forgejo", { selector: "strong" })).toBeTruthy();
    expect(callbacks.onChooseRepositories).not.toHaveBeenCalled();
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
    { name: "CLI unavailable", available: false, accounts: [], hint: true },
    {
      name: "host ready",
      available: true,
      accounts: [{ kind: "github", host: "ghe.example.org", ready: true, credential: true }],
      hint: false,
    },
  ])("shows Enterprise sign-in guidance for $name", async ({ available, accounts, hint }) => {
    vi.mocked(listAccounts).mockResolvedValueOnce({ accounts, githubSignIn: false });
    renderStep({
      ...callbacks,
      tooling: { ...tooling, gh: { available, authenticated: false, host: "ghe.example.org" } },
    });
    await waitFor(() => expect(listAccounts).toHaveBeenCalled());
    const row = screen.getByText("GitHub", { selector: "strong" }).closest<HTMLElement>('[role="listitem"]')!;
    await fireEvent.click(await within(row).findByRole("button", { name: /Connect with a token|Add host|Details/ }));
    if (accounts.some((account) => account.ready)) await screen.findByRole("button", { name: "Choose repositories" });
    if (hint) {
      expect(screen.getByText(/For ghe.example.org/).textContent).toContain(
        available ? "run this command" : "install GitHub CLI",
      );
      expect(
        screen.getByRole("button", {
          name: "Copy GitHub CLI sign-in command: gh auth login --hostname ghe.example.org",
        }),
      ).toBeTruthy();
    } else expect(screen.queryByText(/For ghe.example.org/)).toBeNull();
  });

  it("explains how to retry an unverified configured token", async () => {
    renderStep({
      ...callbacks,
      tooling: {
        ...tooling,
        gh: { available: true, authenticated: false, host: "ghe.example.org" },
        github_token: { source: "EXAMPLE_TOKEN", ready: false },
      },
    });
    expect(screen.queryByText(/configured.*token/i)).toBeNull();
    await fireEvent.click(
      within(screen.getByText("GitHub", { selector: "strong" }).closest<HTMLElement>('[role="listitem"]')!).getByRole(
        "button",
        { name: "Details" },
      ),
    );
    expect(screen.getByText(/configured.*token/i).textContent).toMatch(/connectivity/i);
    expect(screen.queryByText(/gh auth login/)).toBeNull();
  });

  it("keeps an unverified configured token from reading as ready when an account is listed", async () => {
    vi.mocked(listAccounts).mockResolvedValueOnce({
      accounts: [{ kind: "github", host: "github.com", ready: true, credential: false }],
      githubSignIn: false,
    });
    renderStep({ ...callbacks, tooling: { ...tooling, github_token: { source: "EXAMPLE_TOKEN", ready: false } } });
    const row = screen.getByText("GitHub", { selector: "strong" }).closest<HTMLElement>('[role="listitem"]')!;
    await within(row).findByRole("button", { name: "Choose repositories" });
    expect(within(row).queryByText("Ready")).toBeNull();
    await fireEvent.click(within(row).getByRole("button", { name: "Connect with a token" }));
    expect(screen.getByText(/configured.*token/i).textContent).toMatch(/connectivity/i);
    expect(screen.queryByText("Signed in")).toBeNull();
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
    renderStep({ ...callbacks, onCheckAgain, tooling });
    await waitFor(() => expect(listAccounts).toHaveBeenCalled());
    await fireEvent.click(
      screen.getByText("GitLab, Forgejo, or Gitea").closest<HTMLElement>('[role="listitem"]')!.querySelector("button")!,
    );
    const row = screen.getByText("Forgejo", { selector: "strong" }).closest<HTMLElement>('[role="listitem"]')!;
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
    renderStep({ ...callbacks, tooling });
    await fireEvent.click(
      screen.getByText("GitLab, Forgejo, or Gitea").closest<HTMLElement>('[role="listitem"]')!.querySelector("button")!,
    );
    const row = screen.getByText("Forgejo", { selector: "strong" }).closest<HTMLElement>('[role="listitem"]')!;
    await fireEvent.click(within(row).getByRole("button", { name: "Connect" }));
    await fireEvent.input(within(row).getByLabelText("Host"), { target: { value: "code.example.org" } });
    await fireEvent.input(within(row).getByLabelText("Token"), { target: { value: "example-token" } });
    await fireEvent.click(within(row).getByRole("button", { name: "Connect" }));
    await within(row).findByRole("button", { name: "Choose repositories" });
    finishList({
      accounts: [{ kind: "forgejo", host: "code.example.org", ready: false, credential: false }],
      githubSignIn: false,
    });
    await tick();
    expect(within(row).getByText(/code.example.org/)).toBeTruthy();
    expect(within(row).getByRole("button", { name: "Choose repositories" })).toBeTruthy();
    vi.mocked(listAccounts).mockResolvedValueOnce({
      accounts: [{ kind: "forgejo", host: "code.example.org", ready: false, credential: true }],
      githubSignIn: false,
    });
    await fireEvent.click(within(row).getByRole("button", { name: "Add host" }));
    await fireEvent.click(within(row).getByRole("button", { name: "Check again" }));
    await waitFor(() => expect(within(row).queryByRole("button", { name: "Choose repositories" })).toBeNull());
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
    renderStep({ ...callbacks, tooling });
    await fireEvent.click(
      screen.getByText("GitLab, Forgejo, or Gitea").closest<HTMLElement>('[role="listitem"]')!.querySelector("button")!,
    );
    const row = screen.getByText("Forgejo", { selector: "strong" }).closest<HTMLElement>('[role="listitem"]')!;
    await fireEvent.click(await within(row).findByRole("button", { name: "Add host" }));
    expect((within(row).getByLabelText("Host") as HTMLInputElement).value).toBe("");
    expect((within(row).getByLabelText("Host") as HTMLInputElement).placeholder).toBe("codeberg.org");
    await fireEvent.input(within(row).getByLabelText("Host"), { target: { value: "two.example.org" } });
    await fireEvent.input(within(row).getByLabelText("Token"), { target: { value: "example-token" } });
    await fireEvent.click(within(row).getByRole("button", { name: "Connect" }));
    expect(await within(row).findByText(/two\.example\.org/)).toBeTruthy();
    expect(within(row).getByText(/one\.example\.org/)).toBeTruthy();
    expect(within(row).getAllByRole("button", { name: "Choose repositories" })).toHaveLength(2);
    expect(connectAccount).toHaveBeenCalledWith(
      { kind: "forgejo", host: "two.example.org", token: "example-token" },
      { signal: expect.any(AbortSignal) as AbortSignal },
    );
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
    renderStep({ ...callbacks, tooling });
    await waitFor(() => expect(listAccounts).toHaveBeenCalled());
    expect(await screen.findAllByRole("button", { name: "Choose repositories" })).toHaveLength(3);
    for (const [provider, host] of [
      ["forgejo", "one.example.org"],
      ["forgejo", "two.example.org"],
      ["github", "ghe.example.org"],
    ] as const) {
      const row = screen.getByText(host).parentElement!;
      await fireEvent.click(within(row).getByRole("button", { name: "Choose repositories" }));
      expect(callbacks.onChooseRepositories).toHaveBeenCalledWith(provider, host);
    }
  });

  it("names an unavailable host and why", async () => {
    vi.mocked(listAccounts).mockResolvedValueOnce({
      accounts: [
        { kind: "forgejo", host: "code.example.org", ready: false, credential: true, reason: "connection refused" },
      ],
      githubSignIn: false,
    });
    renderStep({ ...callbacks, tooling });
    await waitFor(() => expect(listAccounts).toHaveBeenCalled());
    await fireEvent.click(
      screen.getByText("GitLab, Forgejo, or Gitea").closest<HTMLElement>('[role="listitem"]')!.querySelector("button")!,
    );
    const row = screen.getByText("Forgejo", { selector: "strong" }).closest<HTMLElement>('[role="listitem"]')!;
    await fireEvent.click(within(row).getByRole("button", { name: "Connect" }));
    expect(await screen.findByText(/code\.example\.org is unavailable: connection refused/)).toBeTruthy();
  });

  it.each([
    { name: "missing", gh: { available: false, authenticated: false }, status: /not installed/ },
    {
      name: "signed out",
      gh: { available: true, authenticated: false, host: "github.com" },
      status: /not signed in to github\.com/,
    },
  ])("reports a $name GitHub CLI on the GitHub row", ({ gh, status }) => {
    renderStep({ ...callbacks, tooling: { ...tooling, gh } });
    const row = screen.getByText("GitHub", { selector: "strong" }).closest<HTMLElement>('[role="listitem"]')!;
    expect(within(row).getByText(/GitHub CLI/).textContent).toMatch(status);
  });

  it("leaves gh out of GitHub status when a configured token decides readiness", () => {
    renderStep({ ...callbacks, tooling: { ...tooling, github_token: { source: "EXAMPLE_TOKEN", ready: false } } });
    const row = screen.getByText("GitHub", { selector: "strong" }).closest<HTMLElement>('[role="listitem"]')!;
    expect(within(row).queryByText(/GitHub CLI/)).toBeNull();
  });

  it("reports a signed-out GitLab CLI on the GitLab row", async () => {
    renderStep({
      ...callbacks,
      tooling: { ...tooling, glab: { available: true, authenticated: false, host: "gitlab.example.org" } },
    });
    await fireEvent.click(screen.getByRole("button", { name: "GitLab, Forgejo, or Gitea" }));
    const row = screen.getByText("GitLab", { selector: "strong" }).closest<HTMLElement>('[role="listitem"]')!;
    expect(within(row).getByText(/GitLab CLI/).textContent).toMatch(/not signed in to gitlab\.example\.org/);
  });

  it("offers the coding-agent prompt until a code host is ready", async () => {
    vi.mocked(listAccounts)
      .mockResolvedValueOnce({ accounts: [], githubSignIn: false })
      .mockResolvedValueOnce({
        accounts: [{ kind: "forgejo", host: "code.example.org", ready: true, credential: true }],
        githubSignIn: false,
      });
    renderStep({ ...callbacks, tooling });
    await waitFor(() => expect(listAccounts).toHaveBeenCalledTimes(1));
    expect(screen.getByRole("button", { name: "Copy prompt" })).toBeTruthy();
    expect(screen.getByRole("navigation", { name: "Forge documentation" })).toBeTruthy();
    const github = screen.getByText("GitHub", { selector: "strong" }).closest<HTMLElement>('[role="listitem"]')!;
    await fireEvent.click(await within(github).findByRole("button", { name: "Connect with a token" }));
    await fireEvent.click(within(github).getByRole("button", { name: "Check again" }));
    await waitFor(() => expect(screen.queryByRole("button", { name: "Copy prompt" })).toBeNull());
  });

  it("quotes and copies the coding-agent prompt", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    stubClipboard(writeText);
    renderStep({ ...callbacks, tooling });
    const button = await screen.findByRole("button", { name: "Copy prompt" });
    const quote = screen.getByText(/Help me set up Kenn Forge/, { selector: "blockquote" });
    expect(quote.textContent).toContain("to connect my coding agents.");
    expect(within(quote).getByText("kenn-forge agent setup", { selector: "code" })).toBeTruthy();
    expect(quote.compareDocumentPosition(button) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    await fireEvent.click(button);
    expect(await screen.findByRole("button", { name: "Copied" })).toBeTruthy();
    expect(screen.getByRole("status").textContent).toBe("Copied");
    const copied = String(writeText.mock.calls[0]?.[0]);
    expect(copied).toContain("https://forge.kenn.io/llms.txt");
    expect(copied).toContain("`kenn-forge agent setup`");
  });

  it("says when the coding-agent prompt could not be copied", async () => {
    stubClipboard(vi.fn().mockRejectedValue(new Error("denied")));
    renderStep({ ...callbacks, tooling });
    await fireEvent.click(await screen.findByRole("button", { name: "Copy prompt" }));
    expect(await screen.findByRole("button", { name: "Copy failed" })).toBeTruthy();
    expect(screen.getByRole("status").textContent).toBe("Copy failed");
  });

  it("waits for accounts before offering the coding-agent prompt", async () => {
    let resolveAccounts!: (value: Awaited<ReturnType<typeof listAccounts>>) => void;
    vi.mocked(listAccounts).mockReturnValueOnce(
      new Promise((resolve) => {
        resolveAccounts = resolve;
      }),
    );
    renderStep({ ...callbacks, tooling });
    await tick();
    expect(screen.queryByRole("button", { name: "Copy prompt" })).toBeNull();
    resolveAccounts({ accounts: [], githubSignIn: false });
    expect(await screen.findByRole("button", { name: "Copy prompt" })).toBeTruthy();
  });

  it("waits for the fleet role before offering the coding-agent prompt", async () => {
    const { rerender } = renderWithAppRuntime(ProviderReadinessStep, { ...callbacks, tooling, hubResolved: false });
    await waitFor(() => expect(listAccounts).toHaveBeenCalled());
    await tick();
    expect(screen.queryByRole("button", { name: "Copy prompt" })).toBeNull();
    await rerender({ componentProps: { ...callbacks, tooling, hubResolved: true } });
    expect(await screen.findByRole("button", { name: "Copy prompt" })).toBeTruthy();
  });

  it("offers the coding-agent prompt when accounts fail to load", async () => {
    vi.mocked(listAccounts).mockRejectedValueOnce(new Error("offline"));
    renderStep({ ...callbacks, tooling });
    expect(await screen.findByRole("button", { name: "Copy prompt" })).toBeTruthy();
  });

  it("drops CLI status once a provider account is ready", async () => {
    vi.mocked(listAccounts).mockResolvedValueOnce({
      accounts: [{ kind: "github", host: "github.com", ready: true, credential: true }],
      githubSignIn: false,
    });
    renderStep({ ...callbacks, tooling });
    const row = screen.getByText("GitHub", { selector: "strong" }).closest<HTMLElement>('[role="listitem"]')!;
    expect(within(row).getByText(/GitHub CLI/)).toBeTruthy();
    await waitFor(() => expect(within(row).queryByText(/GitHub CLI/)).toBeNull());
  });

  it("keeps the step's own action usable while provider rows are busy", async () => {
    renderStep({
      ...callbacks,
      busy: true,
      tooling,
      children: createRawSnippet(() => ({ render: () => '<button type="button">Continue</button>' })),
    });
    expect(insideInert(screen.getByRole("button", { name: "Continue" }))).toBe(false);
    expect(insideInert(await screen.findByRole("button", { name: "Connect with a token" }))).toBe(true);
  });

  it.each([
    {
      name: "GitHub CLI is signed in",
      gh: { available: true, authenticated: true, host: "github.com" },
      hub: undefined,
    },
    {
      name: "a hub owns provider accounts",
      gh: tooling.gh,
      hub: { node_id: "hub-node", base_url: "https://hub.example" },
    },
  ])("leaves out the coding-agent prompt when $name", async ({ gh, hub }) => {
    renderStep({ ...callbacks, tooling: { ...tooling, gh }, hub });
    await waitFor(() => expect(listAccounts).toHaveBeenCalled());
    expect(screen.queryByRole("button", { name: "Copy prompt" })).toBeNull();
  });
});
