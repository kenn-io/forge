import { fireEvent, render, screen } from "@testing-library/svelte";
import { describe, expect, it, vi } from "vite-plus/test";
import { connectAccount, listAccounts, retryAccounts } from "../../api/generated/accounts/accounts.js";
import AccountsSettings from "./AccountsSettingsTestHarness.svelte";

vi.mock("../../api/generated/accounts/accounts.js", () => ({
  listAccounts: vi.fn(),
  retryAccounts: vi.fn(),
  connectAccount: vi.fn(),
  exchangeGithubDevice: vi.fn(),
  startGithubDevice: vi.fn(),
}));

describe("AccountsSettings", () => {
  it("lists provider hosts and opens the add account control", async () => {
    vi.mocked(listAccounts).mockResolvedValue({
      accounts: [{ kind: "forgejo", host: "code.example.org", ready: true }],
      githubSignIn: false,
    });
    render(AccountsSettings);
    expect(await screen.findByText("code.example.org")).toBeTruthy();
    expect(screen.getByText("Ready")).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Add account" }));
    expect(screen.getByLabelText("Token")).toBeTruthy();
  });

  it("keeps Connect hidden for an account awaiting restart after reload", async () => {
    vi.mocked(listAccounts).mockResolvedValue({
      accounts: [
        {
          kind: "github",
          host: "github.com",
          ready: false,
          restartRequired: true,
          reason: "Restart Forge to use the connected token.",
        },
      ],
      githubSignIn: false,
    });
    render(AccountsSettings);
    expect(await screen.findByText("Restart Forge to use the connected token.")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Connect" })).toBeNull();
  });

  it("shows restart guidance and controls only once after saving a token", async () => {
    vi.mocked(listAccounts)
      .mockResolvedValueOnce({
        accounts: [{ kind: "github", host: "github.com", ready: false }],
        githubSignIn: false,
      })
      .mockResolvedValue({
        accounts: [
          {
            kind: "github",
            host: "github.com",
            ready: false,
            restartRequired: true,
            reason: "Restart Forge to use the connected token.",
          },
        ],
        githubSignIn: false,
      });
    vi.mocked(connectAccount).mockResolvedValue({
      kind: "github",
      host: "github.com",
      login: "user-a",
      ready: false,
      restartRequired: true,
      reason: "Restart Forge to use the connected token.",
    });
    render(AccountsSettings);
    await fireEvent.click(await screen.findByRole("button", { name: "Connect" }));
    await fireEvent.input(screen.getByLabelText("Token"), { target: { value: "example-token" } });
    await fireEvent.click(screen.getAllByRole("button", { name: "Connect" }).at(-1)!);
    await screen.findByRole("button", { name: "Add account" });
    expect(screen.getAllByText("Restart Forge to use the connected token.")).toHaveLength(1);
    expect(screen.queryByRole("button", { name: "Connect" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Cancel" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Check host" })).toBeNull();
  });

  it("lets a saved account retry a transient host failure", async () => {
    vi.mocked(listAccounts).mockResolvedValue({
      accounts: [{ kind: "github", host: "github.com", ready: false, reason: "Host unavailable" }],
      githubSignIn: false,
    });
    vi.mocked(connectAccount).mockResolvedValue({
      kind: "github",
      host: "github.com",
      login: "user-a",
      ready: false,
      reason: "Host unavailable",
    });
    vi.mocked(retryAccounts).mockResolvedValue({
      accounts: [{ kind: "github", host: "github.com", ready: true }],
      githubSignIn: false,
    });
    render(AccountsSettings);
    await fireEvent.click(await screen.findByRole("button", { name: "Connect" }));
    await fireEvent.input(screen.getByLabelText("Token"), { target: { value: "example-token" } });
    await fireEvent.click(screen.getAllByRole("button", { name: "Connect" }).at(-1)!);
    await fireEvent.click(await screen.findByRole("button", { name: "Check host" }));
    await screen.findByRole("button", { name: "Add account" });
    expect(retryAccounts).toHaveBeenCalledOnce();
  });
});
