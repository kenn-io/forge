import { fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import {
  connectAccount,
  exchangeGithubDevice,
  listAccounts,
  startGithubDevice,
} from "../../api/generated/accounts/accounts.js";
import { navigateToURL } from "../../utils/pageNavigation.js";
import AccountsSettings from "./AccountsSettingsTestHarness.svelte";

vi.mock("../../api/generated/accounts/accounts.js", () => ({
  listAccounts: vi.fn(),
  connectAccount: vi.fn(),
  exchangeGithubDevice: vi.fn(),
  startGithubDevice: vi.fn(),
}));

vi.mock("../../utils/pageNavigation.js", () => ({ navigateToURL: vi.fn() }));

const hub = { node_id: "hub-node", base_url: "https://hub.example" };
const hubAccounts = "https://hub.example/settings?section=settings-accounts";

function stubBrowserLogin(response: () => Response): { path: string; body: unknown }[] {
  const requests: { path: string; body: unknown }[] = [];
  vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
    const request = input instanceof Request ? input : new Request(input, init);
    requests.push({ path: new URL(request.url).pathname, body: await request.json() });
    return response();
  });
  return requests;
}

describe("AccountsSettings", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.mocked(navigateToURL).mockReset();
    vi.mocked(connectAccount).mockReset();
    vi.mocked(listAccounts).mockReset();
    vi.mocked(startGithubDevice).mockReset();
    vi.mocked(exchangeGithubDevice).mockReset();
  });

  it("lists hub accounts on a spoke and signs in to the hub to connect", async () => {
    vi.mocked(listAccounts).mockResolvedValue({
      accounts: [
        { kind: "forgejo", host: "code.example.org", ready: false, credential: false },
        { kind: "gitlab", host: "gitlab.example.org", ready: true, credential: true },
      ],
      githubSignIn: false,
    });
    const requests = stubBrowserLogin(() =>
      Response.json({ url: `${hubAccounts}&login_ticket=ticket-1`, expires_at: "2026-12-02T12:01:00Z" }),
    );
    render(AccountsSettings, { props: { hub } });
    expect(await screen.findByText("code.example.org")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Add account" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Connect" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Replace token" })).toBeNull();
    expect(screen.queryByLabelText("Token")).toBeNull();
    const link = screen.getByRole("link", { name: "Connect on hub" });
    expect(link.getAttribute("href")).toBe(hubAccounts);
    await fireEvent.click(link);
    await waitFor(() => expect(navigateToURL).toHaveBeenCalledWith(`${hubAccounts}&login_ticket=ticket-1`));
    expect(requests).toEqual([
      { path: "/api/v1/fleet/hosts/hub-node/browser-login", body: { path: "/settings?section=settings-accounts" } },
    ]);
    expect(connectAccount).not.toHaveBeenCalled();
  });

  it("offers Connect for App access and shows restart guidance", async () => {
    vi.mocked(listAccounts).mockResolvedValue({
      accounts: [
        { kind: "github", host: "github.com", ready: true, credential: false },
        { kind: "forgejo", host: "code.example.org", ready: true, credential: true },
      ],
      githubSignIn: false,
    });
    vi.mocked(connectAccount)
      .mockResolvedValueOnce({ kind: "github", host: "github.com", login: "user", ready: true, restartRequired: true })
      .mockResolvedValueOnce({
        kind: "forgejo",
        host: "code.example.org",
        login: "user",
        ready: true,
        restartRequired: false,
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
    await fireEvent.click(await screen.findByRole("button", { name: "Replace token" }));
    await fireEvent.input(screen.getByLabelText("Token"), { target: { value: "second-token" } });
    await fireEvent.click(screen.getByRole("button", { name: "Save token" }));
    await waitFor(() => expect(screen.queryByLabelText("Token")).toBeNull());
    expect(screen.getByText("Restart Forge to use this token.")).toBeTruthy();
  });

  it("leaves an occupied default host blank when adding another account", async () => {
    vi.mocked(listAccounts).mockResolvedValue({
      accounts: [
        { kind: "forgejo", host: "codeberg.org", ready: true, credential: true },
        { kind: "gitlab", host: "gitlab.example.org", ready: true, credential: true },
      ],
      githubSignIn: false,
    });
    render(AccountsSettings);
    await fireEvent.click(await screen.findByRole("button", { name: "Add account" }));
    await fireEvent.click(screen.getByRole("combobox"));
    await fireEvent.click(screen.getByRole("option", { name: "Forgejo" }));
    expect((screen.getByLabelText("Host") as HTMLInputElement).value).toBe("");
    expect((screen.getByLabelText("Host") as HTMLInputElement).placeholder).toBe("git.example.com");
    await fireEvent.click(screen.getByRole("combobox"));
    await fireEvent.click(screen.getByRole("option", { name: "GitLab" }));
    expect((screen.getByLabelText("Host") as HTMLInputElement).value).toBe("gitlab.com");
  });

  it.each([
    { kind: "github", host: "github.com", browser: false },
    { kind: "github", host: "github.com", browser: true },
    { kind: "forgejo", host: "code.example.org", browser: false },
  ])(
    "replaces the stored $kind token and refreshes the account (browser=$browser)",
    async ({ kind, host, browser }) => {
      vi.mocked(listAccounts)
        .mockResolvedValueOnce({
          accounts: [{ kind, host, ready: false, credential: true, reason: "token rejected" }],
          githubSignIn: true,
        })
        .mockResolvedValue({
          accounts: [{ kind, host, ready: true, credential: true }],
          githubSignIn: true,
        });
      vi.mocked(connectAccount).mockResolvedValue({ kind, host, login: "user", ready: true, restartRequired: false });
      if (browser) {
        vi.mocked(startGithubDevice).mockResolvedValue({
          device_code: "device-code",
          user_code: "ABCD-1234",
          verification_uri: "https://github.com/login/device",
          interval: 1,
          expires_in: 900,
        });
        vi.mocked(exchangeGithubDevice).mockResolvedValue({
          state: "connected",
          kind,
          host,
          login: "user",
          ready: true,
          restartRequired: false,
        });
      }
      render(AccountsSettings);
      expect(await screen.findByText("token rejected")).toBeTruthy();
      await fireEvent.click(screen.getByRole("button", { name: "Replace token" }));
      if (browser) {
        await fireEvent.click(screen.getByRole("button", { name: "Sign in with GitHub" }));
      } else {
        if (kind === "github") await fireEvent.click(screen.getByRole("button", { name: "Use a token instead" }));
        const hostInput = screen.getByLabelText("Host") as HTMLInputElement;
        expect(hostInput.value).toBe(host);
        expect(hostInput.readOnly).toBe(true);
        expect(hostInput.disabled).toBe(false);
        await fireEvent.input(screen.getByLabelText("Token"), { target: { value: "new-token" } });
        await fireEvent.click(screen.getByRole("button", { name: "Save token" }));
      }
      expect(await screen.findByText("Ready")).toBeTruthy();
      expect(screen.queryByText("token rejected")).toBeNull();
      if (!browser) {
        expect(connectAccount).toHaveBeenCalledWith(
          { kind, host, token: "new-token" },
          expect.objectContaining({ signal: expect.any(AbortSignal) }),
        );
      }
      expect(screen.getByRole("button", { name: "Replace token" })).toBeTruthy();
      expect(screen.queryByLabelText("Token")).toBeNull();
    },
  );
});
