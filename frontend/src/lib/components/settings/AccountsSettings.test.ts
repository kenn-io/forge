import { fireEvent, render, screen } from "@testing-library/svelte";
import { describe, expect, it, vi } from "vite-plus/test";
import { listAccounts } from "../../api/generated/accounts/accounts.js";
import AccountsSettings from "./AccountsSettings.svelte";

vi.mock("../../api/generated/accounts/accounts.js", () => ({ listAccounts: vi.fn() }));

describe("AccountsSettings", () => {
  it("lists provider hosts and opens the add account control", async () => {
    vi.mocked(listAccounts).mockResolvedValue({
      accounts: [{ kind: "forgejo", host: "code.example.org", ready: true }],
    });
    render(AccountsSettings);
    expect(await screen.findByText("code.example.org")).toBeTruthy();
    expect(screen.getByText("Ready")).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Add account" }));
    expect(screen.getByRole("button", { name: "Sign in with GitHub" })).toBeTruthy();
  });
});
