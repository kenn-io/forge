import { tick } from "svelte";
import { fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import ProviderConnect from "./ProviderConnectTestHarness.svelte";
import {
  connectAccount,
  exchangeGithubDevice,
  retryAccounts,
  startGithubDevice,
} from "../../api/generated/accounts/accounts.js";

vi.mock("../../api/generated/accounts/accounts.js", () => ({
  connectAccount: vi.fn(),
  exchangeGithubDevice: vi.fn(),
  listAccounts: vi.fn(),
  retryAccounts: vi.fn(),
  startGithubDevice: vi.fn(),
}));

describe("ProviderConnect", () => {
  beforeEach(() => vi.resetAllMocks());
  afterEach(() => vi.useRealTimers());

  it("connects a provider with a token", async () => {
    vi.mocked(connectAccount).mockResolvedValue({
      kind: "forgejo",
      host: "code.example.org",
      login: "user",
      ready: true,
    });
    const onConnected = vi.fn();
    render(ProviderConnect, { props: { provider: "forgejo", onConnected, onCancel: vi.fn() } });
    expect(screen.queryByRole("button", { name: "Sign in with GitHub" })).toBeNull();
    await fireEvent.input(screen.getByLabelText("Host"), { target: { value: "code.example.org" } });
    const token = screen.getByLabelText("Token") as HTMLInputElement;
    expect(token.type).toBe("password");
    await fireEvent.input(token, { target: { value: "example-token" } });
    await fireEvent.click(screen.getByRole("button", { name: "Connect" }));
    await waitFor(() => expect(onConnected).toHaveBeenCalledWith("code.example.org", "user"));
    expect(connectAccount).toHaveBeenCalledWith(
      { kind: "forgejo", host: "code.example.org", token: "example-token" },
      expect.objectContaining({ signal: expect.any(AbortSignal) }),
    );
    expect(token.value).toBe("");
  });

  it("checks a saved account after a transient startup failure", async () => {
    vi.mocked(connectAccount).mockResolvedValue({
      kind: "forgejo",
      host: "code.example.org",
      login: "user",
      ready: false,
    });
    vi.mocked(retryAccounts)
      .mockRejectedValueOnce(new Error("Could not check host"))
      .mockResolvedValue({
        accounts: [{ kind: "forgejo", host: "code.example.org", ready: true }],
        githubSignIn: false,
      });
    const onConnected = vi.fn();
    render(ProviderConnect, {
      props: { provider: "forgejo", initialHost: "code.example.org", onConnected, onCancel: vi.fn() },
    });
    await fireEvent.input(screen.getByLabelText("Token"), { target: { value: "example-token" } });
    await fireEvent.click(screen.getByRole("button", { name: "Connect" }));
    expect((await screen.findByRole("status")).textContent).toContain("Token saved, but the host isn’t ready yet.");
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.queryByLabelText("Token")).toBeNull();
    expect(screen.queryByRole("button", { name: "Connect" })).toBeNull();
    expect(screen.getByRole("button", { name: "Cancel" })).toBeTruthy();
    await fireEvent.click(await screen.findByRole("button", { name: "Check host" }));
    expect((await screen.findByRole("alert")).textContent).toContain("Could not check host");
    await fireEvent.click(screen.getByRole("button", { name: "Check host" }));
    await waitFor(() => expect(onConnected).toHaveBeenCalledWith("code.example.org", "user"));
  });

  it("shows the restart needed for a saved token", async () => {
    vi.mocked(connectAccount).mockResolvedValue({
      kind: "github",
      host: "github.com",
      login: "user",
      ready: false,
      reason: "Restart Forge to use the connected token.",
    });
    render(ProviderConnect, { props: { provider: "github", onConnected: vi.fn() } });
    await fireEvent.input(screen.getByLabelText("Token"), { target: { value: "example-token" } });
    await fireEvent.click(screen.getByRole("button", { name: "Connect" }));
    expect((await screen.findByRole("status")).textContent).toContain("Restart Forge");
  });

  it("exchanges the device code and saves the approved token", async () => {
    vi.useFakeTimers();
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
    await tick();
    expect(screen.getByText("ABCD-1234")).toBeTruthy();
    await vi.advanceTimersByTimeAsync(1000);
    await tick();
    expect(onConnected).toHaveBeenCalledWith("github.com", "user");
    expect(exchangeGithubDevice).toHaveBeenCalledWith(
      { device_code: "device" },
      expect.objectContaining({ signal: expect.any(AbortSignal) }),
    );
    expect(connectAccount).toHaveBeenCalledWith(
      { kind: "github", host: "github.com", token: "example-token" },
      expect.objectContaining({ signal: expect.any(AbortSignal) }),
    );
  });

  it.each(["cancel", "unmount", "cancel before code"])("stops a pending grant on %s", async (action) => {
    vi.useFakeTimers();
    const response = {
      user_code: "ABCD",
      verification_uri: "https://github.com/login/device",
      device_code: "device",
      interval: 1,
      expires_in: 900,
    };
    let finish: (value: typeof response) => void = () => {};
    if (action === "cancel before code") {
      vi.mocked(startGithubDevice).mockReturnValue(
        new Promise((resolve) => {
          finish = resolve;
        }),
      );
    } else {
      vi.mocked(startGithubDevice).mockResolvedValue(response);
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
      finish(response);
      await tick();
      expect(screen.queryByText("ABCD")).toBeNull();
    }
    await vi.advanceTimersByTimeAsync(2000);
    expect(exchangeGithubDevice).not.toHaveBeenCalled();
  });

  it.each(["denied", "expired"])("reports a %s device grant", async (state) => {
    vi.useFakeTimers();
    vi.mocked(startGithubDevice).mockResolvedValue({
      user_code: "ABCD",
      verification_uri: "https://github.com/login/device",
      device_code: "device",
      interval: 1,
      expires_in: 900,
    });
    vi.mocked(exchangeGithubDevice).mockResolvedValue({ state });
    render(ProviderConnect, { props: { provider: "github", githubSignIn: true, onConnected: vi.fn() } });
    await fireEvent.click(screen.getByRole("button", { name: "Sign in with GitHub" }));
    await tick();
    await vi.advanceTimersByTimeAsync(1000);
    await tick();
    expect(screen.getByRole("alert").textContent).toContain(state);
    expect(screen.getByRole("button", { name: "Try again" })).toBeTruthy();
    expect(connectAccount).not.toHaveBeenCalled();
  });

  it("uses the longer interval returned by GitHub", async () => {
    vi.useFakeTimers();
    vi.mocked(startGithubDevice).mockResolvedValue({
      user_code: "ABCD",
      verification_uri: "https://github.com/login/device",
      device_code: "device",
      interval: 1,
      expires_in: 900,
    });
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
