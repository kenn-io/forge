import { fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { beforeEach, describe, expect, it, vi } from "vite-plus/test";
import ProviderConnect from "./ProviderConnect.svelte";
import { connectAccount, getGithubDevice, startGithubDevice } from "../../api/generated/accounts/accounts.js";

vi.mock("../../api/generated/accounts/accounts.js", () => ({
  connectAccount: vi.fn(),
  getGithubDevice: vi.fn(),
  startGithubDevice: vi.fn(),
}));

describe("ProviderConnect", () => {
  beforeEach(() => vi.resetAllMocks());

  it("submits a password field and clears the token after connection", async () => {
    vi.mocked(connectAccount).mockResolvedValue({ kind: "forgejo", host: "code.example.org", login: "user-a" });
    const onConnected = vi.fn();
    render(ProviderConnect, { props: { provider: "forgejo", onConnected } });
    const token = screen.getByLabelText("Token") as HTMLInputElement;
    expect(token.type).toBe("password");
    await fireEvent.input(screen.getByLabelText("Host"), { target: { value: "code.example.org" } });
    await fireEvent.input(token, { target: { value: "example-token" } });
    await fireEvent.click(screen.getByRole("button", { name: "Connect" }));
    await waitFor(() => expect(onConnected).toHaveBeenCalledWith("code.example.org", "user-a"));
    expect(token.value).toBe("");
    expect(connectAccount).toHaveBeenCalledWith({ kind: "forgejo", host: "code.example.org", token: "example-token" });
  });

  it("shows the device code and reports a denied sign in", async () => {
    vi.mocked(startGithubDevice).mockResolvedValue({
      user_code: "ABCD-1234",
      verification_uri: "https://github.com/login/device",
      expiry: "2030-01-01T00:00:00Z",
    });
    vi.mocked(getGithubDevice).mockResolvedValue({ state: "denied" });
    render(ProviderConnect, { props: { provider: "github", onConnected: vi.fn() } });
    await fireEvent.click(screen.getByRole("button", { name: "Sign in with GitHub" }));
    expect(await screen.findByText("ABCD-1234")).toBeTruthy();
    expect((await screen.findByRole("alert", {}, { timeout: 4000 })).textContent).toContain(
      "GitHub sign in was denied",
    );
  });
});
