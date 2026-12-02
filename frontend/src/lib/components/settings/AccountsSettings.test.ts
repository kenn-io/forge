import { fireEvent, render, screen } from "@testing-library/svelte";
import { describe, expect, it, vi } from "vite-plus/test";
import { connectAccount, listAccounts } from "../../api/generated/accounts/accounts.js";
import AccountsSettings from "./AccountsSettingsTestHarness.svelte";

vi.mock("../../api/generated/accounts/accounts.js", () => ({
  listAccounts: vi.fn(),
  connectAccount: vi.fn(),
  exchangeGithubDevice: vi.fn(),
  startGithubDevice: vi.fn(),
}));

describe("AccountsSettings", () => {
  it("offers Connect for App access and shows restart guidance", async () => {
    vi.mocked(listAccounts).mockResolvedValue({
      accounts: [
        { kind: "github", host: "github.com", ready: true, credential: false },
        { kind: "forgejo", host: "code.example.org", ready: true, credential: true },
      ],
      githubSignIn: false,
    });
    vi.mocked(connectAccount).mockResolvedValue({
      kind: "github",
      host: "github.com",
      login: "user",
      ready: true,
      restartRequired: true,
    });
    render(AccountsSettings);
    expect(await screen.findByText("code.example.org")).toBeTruthy();
    expect(screen.getAllByText("Ready").length).toBeGreaterThan(0);
    await fireEvent.click(screen.getByRole("button", { name: "Add account" }));
    expect(screen.getByLabelText("Token")).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    await fireEvent.click(await screen.findByRole("button", { name: "Connect" }));
    await fireEvent.input(screen.getByLabelText("Token"), { target: { value: "example-token" } });
    await fireEvent.click(screen.getByRole("button", { name: "Connect" }));
    expect(await screen.findByText("Restart Forge to use this token.")).toBeTruthy();
  });
});
