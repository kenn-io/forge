import { fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import ProviderConnect from "./ProviderConnect.svelte";
import {
  cancelGithubDevice,
  connectAccount,
  getGithubDevice,
  startGithubDevice,
} from "../../api/generated/accounts/accounts.js";

vi.mock("../../api/generated/accounts/accounts.js", () => ({
  cancelGithubDevice: vi.fn(),
  connectAccount: vi.fn(),
  getGithubDevice: vi.fn(),
  startGithubDevice: vi.fn(),
}));

describe("ProviderConnect", () => {
  beforeEach(() => vi.resetAllMocks());
  afterEach(() => vi.useRealTimers());

  async function startPendingSignIn(props: Record<string, unknown> = {}) {
    vi.mocked(startGithubDevice).mockResolvedValue({
      user_code: "ABCD-1234",
      verification_uri: "https://github.com/login/device",
      expiry: "2030-01-01T00:00:00Z",
    });
    vi.mocked(getGithubDevice).mockResolvedValue({ state: "pending" });
    vi.mocked(cancelGithubDevice).mockResolvedValue({ state: "cancelled" });
    const onConnected = vi.fn();
    const view = render(ProviderConnect, { props: { provider: "github", onConnected, ...props } });
    await fireEvent.click(screen.getByRole("button", { name: "Sign in with GitHub" }));
    await screen.findByText("ABCD-1234");
    return { ...view, onConnected };
  }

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

  it("cancels a pending sign in and stops checking its status", async () => {
    await startPendingSignIn();
    vi.useFakeTimers();
    await fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    await vi.advanceTimersByTimeAsync(0);
    expect(cancelGithubDevice).toHaveBeenCalledTimes(1);
    expect(screen.getByRole("button", { name: "Sign in with GitHub" })).toBeTruthy();
    expect(screen.queryByText("ABCD-1234")).toBeNull();
    expect(screen.queryByRole("button", { name: "Cancel" })).toBeNull();
    await vi.advanceTimersByTimeAsync(5000);
    expect(getGithubDevice).not.toHaveBeenCalled();
  });

  it("cancels the pending sign in and closes a fixed-host connection", async () => {
    const onCancel = vi.fn();
    await startPendingSignIn({ initialHost: "github.com", fixedHost: true, onCancel });
    await fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(onCancel).toHaveBeenCalledTimes(1));
    expect(cancelGithubDevice).toHaveBeenCalledTimes(1);
  });

  it("closes after cancelling a pending sign in", async () => {
    const onCancel = vi.fn();
    await startPendingSignIn({ onCancel });
    await fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(onCancel).toHaveBeenCalledTimes(1));
    expect(cancelGithubDevice).toHaveBeenCalledTimes(1);
    expect(screen.queryByText("ABCD-1234")).toBeNull();
  });

  it("keeps the pending sign in when the cancel fails", async () => {
    const onCancel = vi.fn();
    await startPendingSignIn({ onCancel });
    vi.useFakeTimers();
    let rejectCancel: (err: Error) => void = () => {};
    vi.mocked(cancelGithubDevice).mockReturnValue(
      new Promise((_, reject) => {
        rejectCancel = reject;
      }),
    );
    const cancelButton = screen.getByRole("button", { name: "Cancel" });
    await fireEvent.click(cancelButton);
    await fireEvent.click(cancelButton);
    expect(cancelGithubDevice).toHaveBeenCalledTimes(1);
    expect(screen.getByText("ABCD-1234")).toBeTruthy();

    rejectCancel(new Error("Network error"));
    await vi.advanceTimersByTimeAsync(0);
    expect(screen.getByText("ABCD-1234")).toBeTruthy();
    expect(screen.getByRole("alert").textContent).toContain("Couldn't cancel GitHub sign-in. Try again.");
    expect(onCancel).not.toHaveBeenCalled();
    expect((screen.getByRole("button", { name: "Cancel" }) as HTMLButtonElement).disabled).toBe(false);

    await vi.advanceTimersByTimeAsync(2000);
    expect(getGithubDevice).toHaveBeenCalledTimes(1);
  });

  it("reports a connection that finished before the cancel arrived", async () => {
    const { onConnected } = await startPendingSignIn();
    vi.mocked(cancelGithubDevice).mockResolvedValue({ state: "connected", login: "user-a" });
    await fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(onConnected).toHaveBeenCalledWith("github.com", "user-a"));
  });

  it("cancels a pending sign in when the connection closes", async () => {
    const { unmount } = await startPendingSignIn();
    unmount();
    expect(cancelGithubDevice).toHaveBeenCalledTimes(1);
  });
});
