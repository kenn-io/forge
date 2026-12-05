import type { ComponentProps } from "svelte";
import { fireEvent, screen, waitFor, within } from "@testing-library/svelte";
import { beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { connectAccount, listAccounts } from "../../api/generated/accounts/accounts.js";
import { renderWithAppRuntime } from "../../../test/renderWithAppRuntime.js";
import ProviderReadinessStep from "./ProviderReadinessStep.svelte";

vi.mock("../../api/generated/accounts/accounts.js", () => ({
  listAccounts: vi.fn().mockResolvedValue({ accounts: [], githubSignIn: false }),
  connectAccount: vi.fn(),
}));

const callbacks = {
  busy: false,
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

function renderStep(componentProps: ComponentProps<typeof ProviderReadinessStep>): void {
  renderWithAppRuntime(ProviderReadinessStep, componentProps);
}

describe("ProviderReadinessStep", () => {
  beforeEach(() => {
    vi.resetAllMocks();
    vi.mocked(listAccounts).mockResolvedValue({ accounts: [], githubSignIn: false });
  });
  it("does not offer a dead connection action when GitHub CLI is ready", async () => {
    renderStep({
      ...callbacks,
      tooling: { ...tooling, gh: { available: true, authenticated: true, host: "github.com", user: "user" } },
    });
    const row = screen.getByText("GitHub", { selector: "strong" }).closest<HTMLElement>('[role="listitem"]')!;
    expect(within(row).getByRole("button", { name: "Continue with GitHub" })).toBeTruthy();
    expect(within(row).queryByRole("button", { name: /^(Connect|Add host)$/ })).toBeNull();
  });
  it("links a spoke to its hub instead of offering Connect", async () => {
    vi.mocked(listAccounts).mockResolvedValueOnce({
      accounts: [{ kind: "forgejo", host: "code.example.org", ready: false, credential: false }],
      githubSignIn: false,
    });
    renderStep({ ...callbacks, tooling, hub: { node_id: "hub-node", base_url: "https://hub.example" } });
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
    await fireEvent.click(await within(row).findByRole("button", { name: /Connect|Add host/ }));
    await fireEvent.input(within(row).getByLabelText("Token"), { target: { value: "example-token" } });
    await fireEvent.click(within(row).getByRole("button", { name: "Connect" }));
    expect(await screen.findByText("Restart Forge to use this token.")).toBeTruthy();
    expect(onCheckAgain).not.toHaveBeenCalled();
    expect(within(row).queryByRole("button", { name: "Add host" })).toBeNull();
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
    await fireEvent.click(within(row).getByRole("button", { name: "Connect" }));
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
    await fireEvent.click(within(row).getByRole("button", { name: /Connect|Add host|Details/ }));
    if (accounts.some((account) => account.ready)) await screen.findByRole("button", { name: "Choose repositories" });
    if (hint)
      expect(screen.getByText(/For ghe.example.org/).textContent).toContain("gh auth login --hostname ghe.example.org");
    else expect(screen.queryByText(/For ghe.example.org/)).toBeNull();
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
    await waitFor(() => expect(listAccounts).toHaveBeenCalled());
    await fireEvent.click(
      within(screen.getByText("GitHub", { selector: "strong" }).closest<HTMLElement>('[role="listitem"]')!).getByRole(
        "button",
        { name: "Connect" },
      ),
    );
    expect(screen.getByText(/configured.*token/i).textContent).toMatch(/connectivity/i);
    expect(screen.queryByText("Signed in")).toBeNull();
  });
});
