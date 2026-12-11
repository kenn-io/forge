import { fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { beforeEach, describe, expect, it, vi } from "vite-plus/test";
import ProviderConnect from "./ProviderConnect.svelte";
import { connectAccount, exchangeGithubDevice, startGithubDevice } from "../../api/generated/accounts/accounts.js";

vi.mock("../../api/generated/accounts/accounts.js", () => ({
  connectAccount: vi.fn(),
  exchangeGithubDevice: vi.fn(),
  listAccounts: vi.fn(),
  startGithubDevice: vi.fn(),
}));

const device = {
  device_code: "device-code",
  user_code: "ABCD-1234",
  verification_uri: "https://github.com/login/device",
  interval: 5,
  expires_in: 900,
};
const unconnected = { kind: "", host: "", login: "", ready: false, restartRequired: false };

describe("ProviderConnect", () => {
  beforeEach(() => vi.resetAllMocks());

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
    await fireEvent.input(screen.getByLabelText("Host"), { target: { value: "code.example.org" } });
    const token = screen.getByLabelText("Token") as HTMLInputElement;
    expect(token.type).toBe("password");
    await fireEvent.input(token, { target: { value: "example-token" } });
    await fireEvent.click(screen.getByRole("button", { name: "Connect" }));
    await waitFor(() => expect(onConnected).toHaveBeenCalledWith("code.example.org", "user", false));
    expect(connectAccount).toHaveBeenCalledWith(
      { kind: "forgejo", host: "code.example.org", token: "example-token" },
      { signal: expect.any(AbortSignal) as AbortSignal },
    );
    expect(token.value).toBe("");
    expect(screen.queryByRole("link", { name: "Create one on GitHub" })).toBeNull();
  });

  it("says which scopes a GitHub token needs and links to GitHub's token page", () => {
    render(ProviderConnect, { props: { provider: "github", onConnected: vi.fn() } });
    const hint = screen.getByText(/Use a classic token/);
    expect(screen.getByLabelText("Token").closest("label")?.nextElementSibling).toBe(hint);
    expect(hint.textContent).toContain("repo");
    expect(hint.textContent).toContain("read:org");
    expect(screen.getByRole("link", { name: "Create one on GitHub" }).getAttribute("href")).toBe(
      "https://github.com/settings/tokens/new?scopes=repo,read:org",
    );
  });

  it("connects GitHub after browser approval", async () => {
    const exchange = Promise.withResolvers<Awaited<ReturnType<typeof exchangeGithubDevice>>>();
    vi.mocked(startGithubDevice).mockResolvedValue(device);
    vi.mocked(exchangeGithubDevice).mockReturnValue(exchange.promise);
    const onConnected = vi.fn();
    render(ProviderConnect, { props: { provider: "github", githubSignIn: true, onConnected } });
    await fireEvent.click(screen.getByRole("button", { name: "Sign in with GitHub" }));
    expect(await screen.findByText("ABCD-1234")).toBeTruthy();
    expect(screen.getByRole("link", { name: "Open GitHub" }).getAttribute("href")).toBe(
      "https://github.com/login/device",
    );
    expect(onConnected).not.toHaveBeenCalled();
    exchange.resolve({
      state: "connected",
      kind: "github",
      host: "github.com",
      login: "user",
      ready: false,
      restartRequired: true,
    });
    await waitFor(() => expect(onConnected).toHaveBeenCalledExactlyOnceWith("github.com", "user", true));
    expect(exchangeGithubDevice).toHaveBeenCalledExactlyOnceWith(
      { device_code: "device-code", interval: 5, expires_in: 900 },
      { signal: expect.any(AbortSignal) as AbortSignal },
    );
    expect(connectAccount).not.toHaveBeenCalled();
  });

  it("keeps a GitHub token form open when browser sign-in support arrives after it", async () => {
    const { rerender } = render(ProviderConnect, {
      props: { provider: "github", githubSignIn: false, onConnected: vi.fn() },
    });
    expect(screen.getByLabelText("Token")).toBeTruthy();
    await rerender({ provider: "github", githubSignIn: true, onConnected: vi.fn() });
    expect(screen.getByLabelText("Token")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Sign in with GitHub" })).toBeNull();
  });

  it.each([
    { state: "denied", message: "GitHub sign-in was denied" },
    { state: "expired", message: "GitHub sign-in expired" },
  ])("offers another try when sign-in is $state", async ({ state, message }) => {
    vi.mocked(startGithubDevice).mockResolvedValue(device);
    vi.mocked(exchangeGithubDevice).mockResolvedValue({ ...unconnected, state });
    const onConnected = vi.fn();
    render(ProviderConnect, { props: { provider: "github", githubSignIn: true, onConnected } });
    await fireEvent.click(screen.getByRole("button", { name: "Sign in with GitHub" }));
    expect((await screen.findByRole("alert")).textContent).toBe(message);
    expect((screen.getByRole("button", { name: "Try again" }) as HTMLButtonElement).disabled).toBe(false);
    expect(screen.queryByText("ABCD-1234")).toBeNull();
    expect(onConnected).not.toHaveBeenCalled();
  });

  it.each([
    { name: "Cancel", cancelCalls: 1, tokenVisible: false },
    { name: "Use a token instead", cancelCalls: 0, tokenVisible: true },
  ])("aborts the pending sign-in on $name", async ({ name, cancelCalls, tokenVisible }) => {
    let signal: AbortSignal | null | undefined;
    vi.mocked(startGithubDevice).mockResolvedValue(device);
    vi.mocked(exchangeGithubDevice).mockImplementation((_body, options) => {
      signal = options?.signal;
      return new Promise((_resolve, reject) => {
        signal?.addEventListener("abort", () => reject(new DOMException("Aborted", "AbortError")));
      });
    });
    const onConnected = vi.fn();
    const onCancel = vi.fn();
    render(ProviderConnect, { props: { provider: "github", githubSignIn: true, onConnected, onCancel } });
    await fireEvent.click(screen.getByRole("button", { name: "Sign in with GitHub" }));
    await screen.findByText("ABCD-1234");
    expect(screen.queryByRole("link", { name: "Create one on GitHub" })).toBeNull();
    expect(signal?.aborted).toBe(false);
    await fireEvent.click(screen.getByRole("button", { name }));
    expect(signal?.aborted).toBe(true);
    await waitFor(() => expect(screen.queryByText("ABCD-1234")).toBeNull());
    expect(screen.queryByRole("alert")).toBeNull();
    expect(onCancel).toHaveBeenCalledTimes(cancelCalls);
    expect(screen.queryByLabelText("Token") !== null).toBe(tokenVisible);
    expect(screen.queryByRole("link", { name: "Create one on GitHub" }) !== null).toBe(tokenVisible);
    expect(onConnected).not.toHaveBeenCalled();
  });
});
