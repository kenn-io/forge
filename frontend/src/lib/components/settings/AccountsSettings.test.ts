import { fireEvent, render, screen } from "@testing-library/svelte";
import { describe, expect, it, vi } from "vite-plus/test";
import { listAccounts } from "../../api/generated/accounts/accounts.js";
import AccountsSettings from "./AccountsSettingsTestHarness.svelte";

vi.mock("../../api/generated/accounts/accounts.js", () => ({
  listAccounts: vi.fn(),
  connectAccount: vi.fn(),
  exchangeGithubDevice: vi.fn(),
  startGithubDevice: vi.fn(),
}));

describe("AccountsSettings", () => {
  it("lists provider hosts and opens the add account control", async () => {
    vi.mocked(listAccounts).mockResolvedValue({
      accounts: [{ kind: "forgejo", host: "code.example.org", ready: true, source: "Environment variable" }],
      githubSignIn: false,
    });
    render(AccountsSettings);
    expect(await screen.findByText("code.example.org")).toBeTruthy();
    expect(screen.getByText("Ready")).toBeTruthy();
    expect(screen.getByText("Environment variable")).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Add account" }));
    expect(screen.getByLabelText("Token")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Update connection" })).toBeNull();
  });
});
