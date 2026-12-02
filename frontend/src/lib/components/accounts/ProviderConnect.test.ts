import { tick } from "svelte";
import { fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import ProviderConnect from "./ProviderConnectTestHarness.svelte";
import { connectAccount, exchangeGithubDevice, startGithubDevice } from "../../api/generated/accounts/accounts.js";

vi.mock("../../api/generated/accounts/accounts.js", () => ({
  connectAccount: vi.fn(),
  exchangeGithubDevice: vi.fn(),
  listAccounts: vi.fn(),
  startGithubDevice: vi.fn(),
}));

const deviceResponse = {
  user_code: "ABCD",
  verification_uri: "https://github.com/login/device",
  device_code: "device",
  interval: 1,
  expires_in: 900,
};

describe("ProviderConnect", () => {
  beforeEach(() => vi.resetAllMocks());
  afterEach(() => vi.useRealTimers());

  it("connects a provider with a token", async () => {
    vi.mocked(connectAccount).mockResolvedValue({
      kind: "forgejo",
      host: "code.example.org",
      login: "user",
      ready: true,
      restartRequired: false,
    });
    const onConnected = vi.fn();
    render(ProviderConnect, { props: { provider: "forgejo", onConnected, onCancel: vi.fn() } });
    expect(screen.queryByRole("button", { name: "Sign in with GitHub" })).toBeNull();
    await fireEvent.input(screen.getByLabelText("Host"), { target: { value: "code.example.org" } });
    const token = screen.getByLabelText("Token") as HTMLInputElement;
    expect(token.type).toBe("password");
    await fireEvent.input(token, { target: { value: "example-token" } });
    await fireEvent.click(screen.getByRole("button", { name: "Connect" }));
    await waitFor(() => expect(onConnected).toHaveBeenCalledWith("code.example.org", "user", false));
    expect(connectAccount).toHaveBeenCalledWith(
      { kind: "forgejo", host: "code.example.org", token: "example-token" },
      expect.objectContaining({ signal: expect.any(AbortSignal) }),
    );
    expect(token.value).toBe("");
  });

  it.each(["connected", "denied", "expired"])("handles a %s device grant", async (state) => {
    vi.useFakeTimers();
    vi.mocked(startGithubDevice).mockResolvedValue(deviceResponse);
    vi.mocked(exchangeGithubDevice).mockResolvedValue({
      state,
      access_token: state === "connected" ? "example-token" : undefined,
    });
    vi.mocked(connectAccount).mockResolvedValue({
      kind: "github",
      host: "github.com",
      login: "user",
      ready: true,
      restartRequired: false,
    });
    const onConnected = vi.fn();
    render(ProviderConnect, { props: { provider: "github", githubSignIn: true, onConnected } });
    await fireEvent.click(screen.getByRole("button", { name: "Sign in with GitHub" }));
    await tick();
    expect(screen.getByText("ABCD")).toBeTruthy();
    await vi.advanceTimersByTimeAsync(1000);
    await tick();
    expect(exchangeGithubDevice).toHaveBeenCalledWith(
      { device_code: "device" },
      expect.objectContaining({ signal: expect.any(AbortSignal) }),
    );
    if (state === "connected") {
      expect(onConnected).toHaveBeenCalledWith("github.com", "user", false);
      expect(connectAccount).toHaveBeenCalledWith(
        { kind: "github", host: "github.com", token: "example-token" },
        expect.objectContaining({ signal: expect.any(AbortSignal) }),
      );
    } else {
      expect(screen.getByRole("alert").textContent).toContain(state);
      expect(screen.getByRole("button", { name: "Try again" })).toBeTruthy();
      expect(connectAccount).not.toHaveBeenCalled();
    }
  });

  it.each(["cancel", "unmount", "cancel before code"])("stops a pending grant on %s", async (action) => {
    vi.useFakeTimers();
    let finish: (value: typeof deviceResponse) => void = () => {};
    if (action === "cancel before code") {
      vi.mocked(startGithubDevice).mockReturnValue(
        new Promise((resolve) => {
          finish = resolve;
        }),
      );
    } else {
      vi.mocked(startGithubDevice).mockResolvedValue(deviceResponse);
    }
    vi.mocked(exchangeGithubDevice).mockResolvedValue({ state: "pending" });
    const onCancel = vi.fn();
    const view = render(ProviderConnect, {
      props: { provider: "github", githubSignIn: true, onConnected: vi.fn(), onCancel },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Sign in with GitHub" }));
    await tick();
    if (action !== "cancel before code") expect(screen.getByText("ABCD")).toBeTruthy();
    if (action === "unmount") await view.rerender({ show: false });
    else {
      await fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
      expect(onCancel).toHaveBeenCalled();
    }
    if (action === "cancel before code") {
      finish(deviceResponse);
      await tick();
      expect(screen.queryByText("ABCD")).toBeNull();
    }
    await vi.advanceTimersByTimeAsync(2000);
    expect(exchangeGithubDevice).not.toHaveBeenCalled();
  });

  it("uses the longer interval returned by GitHub", async () => {
    vi.useFakeTimers();
    vi.mocked(startGithubDevice).mockResolvedValue(deviceResponse);
    vi.mocked(exchangeGithubDevice)
      .mockResolvedValueOnce({ state: "slowDown", interval: 3 })
      .mockResolvedValue({ state: "pending" });
    const view = render(ProviderConnect, { props: { provider: "github", githubSignIn: true, onConnected: vi.fn() } });
    await fireEvent.click(screen.getByRole("button", { name: "Sign in with GitHub" }));
    await tick();
    await vi.advanceTimersByTimeAsync(1000);
    expect(exchangeGithubDevice).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(2999);
    expect(exchangeGithubDevice).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(1);
    expect(exchangeGithubDevice).toHaveBeenCalledTimes(2);
    view.unmount();
  });
});
