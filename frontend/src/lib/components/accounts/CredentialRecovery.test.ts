import { fireEvent, render, screen } from "@testing-library/svelte";
import { describe, expect, it, vi } from "vite-plus/test";
import type { RepoOperations } from "../../api/types.js";
import CredentialRecovery from "./CredentialRecovery.svelte";

vi.mock("../../api/generated/accounts/accounts.js", () => ({
  connectAccount: vi.fn(),
  getGithubDevice: vi.fn(),
  startGithubDevice: vi.fn(),
}));

describe("CredentialRecovery", () => {
  it("opens the connection for the repository's host", async () => {
    render(CredentialRecovery, {
      props: {
        provider: "forgejo",
        host: "code.example.org",
        operations: { add_comment: { available: false, code: "missingCredential" } } as RepoOperations,
        onConnected: vi.fn(),
      },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Connect Forgejo" }));
    expect((screen.getByLabelText("Host") as HTMLInputElement).value).toBe("code.example.org");
    expect((screen.getByLabelText("Host") as HTMLInputElement).disabled).toBe(true);
    expect(screen.getByLabelText("Token").getAttribute("type")).toBe("password");
  });
});
