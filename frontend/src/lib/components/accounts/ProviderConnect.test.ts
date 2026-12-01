import { fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import ProviderConnect from "./ProviderConnectTestHarness.svelte";
import { connectAccount, exchangeGithubDevice, startGithubDevice } from "../../api/generated/accounts/accounts.js";

vi.mock("../../api/generated/accounts/accounts.js", () => ({
  connectAccount: vi.fn(),
  exchangeGithubDevice: vi.fn(),
  startGithubDevice: vi.fn(),
}));

describe("ProviderConnect", () => {
  beforeEach(() => vi.resetAllMocks());
  afterEach(() => vi.useRealTimers());

  it("connects GitHub with a token when browser sign in is unavailable", async () => {
    vi.mocked(connectAccount).mockResolvedValue({ kind: "github", host: "github.com", login: "user", ready: true });
    const onConnected = vi.fn();
    render(ProviderConnect, { props: { provider: "github", onConnected, onCancel: vi.fn() } });
    expect(screen.queryByRole("button", { name: "Sign in with GitHub" })).toBeNull();
    const token = screen.getByLabelText("Token") as HTMLInputElement;
    expect(token.type).toBe("password");
    await fireEvent.input(token, { target: { value: "example-token" } });
    await fireEvent.click(screen.getByRole("button", { name: "Connect" }));
    await waitFor(() => expect(onConnected).toHaveBeenCalledWith("github.com", "user"));
    expect(token.value).toBe("");
  });

  it("can cancel before a device code arrives", async () => {
    let finish: (value: Awaited<ReturnType<typeof startGithubDevice>>) => void = () => {};
    vi.mocked(startGithubDevice).mockReturnValue(
      new Promise((resolve) => {
        finish = resolve;
      }),
    );
    const onCancel = vi.fn();
    render(ProviderConnect, { props: { provider: "github", githubSignIn: true, onConnected: vi.fn(), onCancel } });
    await fireEvent.click(screen.getByRole("button", { name: "Sign in with GitHub" }));
    await fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    finish({
      user_code: "ABCD-1234",
      verification_uri: "https://github.com/login/device",
      device_code: "device",
      interval: 1,
      expires_in: 900,
    });
    await Promise.resolve();
    expect(onCancel).toHaveBeenCalled();
    expect(screen.queryByText("ABCD-1234")).toBeNull();
    expect(exchangeGithubDevice).not.toHaveBeenCalled();
  });

  it("exchanges the device code and saves the approved token", async () => {
    vi.mocked(startGithubDevice).mockResolvedValue({
      user_code: "ABCD-1234",
      verification_uri: "https://github.com/login/device",
      device_code: "device",
      interval: 1,
      expires_in: 900,
    });
    vi.mocked(exchangeGithubDevice).mockResolvedValue({ state: "connected", access_token: "example-token" });
    vi.mocked(connectAccount).mockResolvedValue({ kind: "github", host: "github.com", login: "user", ready: true });
    const onConnected = vi.fn();
    render(ProviderConnect, { props: { provider: "github", githubSignIn: true, onConnected } });
    await fireEvent.click(screen.getByRole("button", { name: "Sign in with GitHub" }));
    await screen.findByText("ABCD-1234");
    await waitFor(() => expect(onConnected).toHaveBeenCalledWith("github.com", "user"), { timeout: 4000 });
    expect(exchangeGithubDevice).toHaveBeenCalledWith(
      { device_code: "device" },
      expect.objectContaining({ signal: expect.any(AbortSignal) }),
    );
    expect(connectAccount).toHaveBeenCalledWith(
      { kind: "github", host: "github.com", token: "example-token" },
      expect.objectContaining({ signal: expect.any(AbortSignal) }),
    );
  });

  it("stops polling when pending sign in is cancelled", async () => {
    vi.mocked(startGithubDevice).mockResolvedValue({
      user_code: "ABCD-1234",
      verification_uri: "https://github.com/login/device",
      device_code: "device",
      interval: 1,
      expires_in: 900,
    });
    vi.mocked(exchangeGithubDevice).mockResolvedValue({ state: "pending" });
    const onCancel = vi.fn();
    render(ProviderConnect, { props: { provider: "github", githubSignIn: true, onConnected: vi.fn(), onCancel } });
    await fireEvent.click(screen.getByRole("button", { name: "Sign in with GitHub" }));
    await screen.findByText("ABCD-1234");
    await fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(onCancel).toHaveBeenCalled();
    await new Promise((resolve) => setTimeout(resolve, 1200));
    expect(exchangeGithubDevice).not.toHaveBeenCalled();
  });

  it.each(["denied", "expired"])("reports a %s device grant", async (state) => {
    vi.mocked(startGithubDevice).mockResolvedValue({
      user_code: "ABCD",
      verification_uri: "https://github.com/login/device",
      device_code: "device",
      interval: 0.05,
      expires_in: 900,
    });
    vi.mocked(exchangeGithubDevice).mockResolvedValue({ state });
    render(ProviderConnect, { props: { provider: "github", githubSignIn: true, onConnected: vi.fn() } });
    await fireEvent.click(screen.getByRole("button", { name: "Sign in with GitHub" }));
    expect((await screen.findByRole("alert")).textContent).toContain(state);
    expect(screen.getByRole("button", { name: "Try again" })).toBeTruthy();
    expect(connectAccount).not.toHaveBeenCalled();
  });

  it("interrupts a pending grant when unmounted", async () => {
    vi.mocked(startGithubDevice).mockResolvedValue({
      user_code: "ABCD",
      verification_uri: "https://github.com/login/device",
      device_code: "device",
      interval: 0.1,
      expires_in: 900,
    });
    const view = render(ProviderConnect, { props: { provider: "github", githubSignIn: true, onConnected: vi.fn() } });
    await fireEvent.click(screen.getByRole("button", { name: "Sign in with GitHub" }));
    await screen.findByText("ABCD");
    view.unmount();
    await new Promise((resolve) => setTimeout(resolve, 150));
    expect(exchangeGithubDevice).not.toHaveBeenCalled();
  });

  it("uses the longer interval returned by GitHub", async () => {
    vi.mocked(startGithubDevice).mockResolvedValue({
      user_code: "ABCD",
      verification_uri: "https://github.com/login/device",
      device_code: "device",
      interval: 0.05,
      expires_in: 900,
    });
    vi.mocked(exchangeGithubDevice)
      .mockResolvedValueOnce({ state: "slowDown", interval: 0.3 })
      .mockResolvedValue({ state: "pending" });
    const view = render(ProviderConnect, { props: { provider: "github", githubSignIn: true, onConnected: vi.fn() } });
    await fireEvent.click(screen.getByRole("button", { name: "Sign in with GitHub" }));
    await waitFor(() => expect(exchangeGithubDevice).toHaveBeenCalledTimes(1));
    await new Promise((resolve) => setTimeout(resolve, 100));
    expect(exchangeGithubDevice).toHaveBeenCalledTimes(1);
    await waitFor(() => expect(exchangeGithubDevice).toHaveBeenCalledTimes(2));
    view.unmount();
  });
});
