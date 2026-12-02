import { fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { connectAccount, listAccounts } from "../../api/generated/accounts/accounts.js";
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
  });

  it("lists hub accounts on a spoke and signs in to the hub to connect", async () => {
    vi.mocked(listAccounts).mockResolvedValue({
      accounts: [{ kind: "forgejo", host: "code.example.org", ready: false, credential: false }],
      githubSignIn: false,
    });
    const requests = stubBrowserLogin(() =>
      Response.json({ url: `${hubAccounts}&login_ticket=ticket-1`, expires_at: "2026-12-02T12:01:00Z" }),
    );
    render(AccountsSettings, { props: { hub } });
    expect(await screen.findByText("code.example.org")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Add account" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Connect" })).toBeNull();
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

  it("opens the hub Accounts page directly when the hub cannot issue a sign-in", async () => {
    vi.mocked(listAccounts).mockResolvedValue({ accounts: [], githubSignIn: false });
    stubBrowserLogin(() =>
      Response.json(
        { code: "conflict", status: 409, title: "Conflict", detail: "no credential", type: "about:blank" },
        { status: 409 },
      ),
    );
    render(AccountsSettings, { props: { hub } });
    await fireEvent.click(await screen.findByRole("link", { name: "Connect on hub" }));
    await waitFor(() => expect(navigateToURL).toHaveBeenCalledWith(hubAccounts));
  });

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
