import type { ComponentProps } from "svelte";
import { fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { tick } from "svelte";
import { makeStartupSnapshot } from "../../../test/startupSnapshot.js";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { connectAccount, listAccounts } from "../../api/generated/accounts/accounts.js";
import { navigateToURL } from "../../utils/pageNavigation.js";
import type AccountsSettingsType from "./AccountsSettings.svelte";

let AccountsSettings: typeof AccountsSettingsType;
import type { renderWithAppRuntime as RenderWithAppRuntime } from "../../../test/renderWithAppRuntime.js";

let renderWithAppRuntime: typeof RenderWithAppRuntime;
let cleanup: typeof import("@testing-library/svelte").cleanup;
let navigate: typeof import("../../stores/router.svelte.js").navigate;

vi.mock("../../api/generated/accounts/accounts.js", () => ({
  listAccounts: vi.fn(),
  connectAccount: vi.fn(),
}));

vi.mock("../../utils/pageNavigation.js", () => ({ navigateToURL: vi.fn() }));

const restartedSettings = makeStartupSnapshot();
vi.mock("../../stores/settings-workflow.js", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../stores/settings-workflow.js")>();
  const { Effect, Layer } = await import("effect");
  return {
    ...actual,
    SettingsWorkflowLive: Layer.mock(actual.SettingsWorkflow)({ restart: Effect.sync(() => restartedSettings) }),
  };
});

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

function renderAccounts(componentProps: ComponentProps<typeof AccountsSettings> = {}): void {
  renderWithAppRuntime(AccountsSettings, componentProps);
}

describe("AccountsSettings", () => {
  beforeEach(async () => {
    vi.resetModules();
    AccountsSettings = (await import("./AccountsSettings.svelte")).default;
    renderWithAppRuntime = (await import("../../../test/renderWithAppRuntime.js")).renderWithAppRuntime;
    cleanup = (await import("@testing-library/svelte")).cleanup;
    navigate = (await import("../../stores/router.svelte.js")).navigate;
  });

  afterEach(() => {
    cleanup();
    window.history.replaceState(null, "", "/");
    vi.unstubAllGlobals();
    vi.mocked(navigateToURL).mockReset();
    vi.mocked(connectAccount).mockReset();
    vi.mocked(listAccounts).mockReset();
  });

  it("retries a failed account list", async () => {
    vi.mocked(listAccounts)
      .mockRejectedValueOnce(new Error("Could not reach Kenn Forge"))
      .mockResolvedValueOnce({
        accounts: [{ kind: "gitlab", host: "gitlab.example.org", ready: true, credential: true }],
      });
    renderAccounts();

    expect((await screen.findByRole("alert")).textContent).toContain("Could not reach Kenn Forge");
    await fireEvent.click(screen.getByRole("button", { name: "Retry" }));

    expect(await screen.findByText("gitlab.example.org")).toBeTruthy();
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("lists hub accounts on a spoke and signs in to the hub to connect", async () => {
    vi.mocked(listAccounts).mockResolvedValue({
      accounts: [
        { kind: "forgejo", host: "code.example.org", ready: false, credential: false },
        { kind: "gitlab", host: "gitlab.example.org", ready: true, credential: true },
      ],
    });
    const requests = stubBrowserLogin(() =>
      Response.json({ url: `${hubAccounts}&login_ticket=ticket-1`, expires_at: "2026-12-02T12:01:00Z" }),
    );
    renderAccounts({ hub });
    expect(await screen.findByText("code.example.org")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Add account" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Connect" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Replace token" })).toBeNull();
    const link = screen.getByRole("link", { name: "Connect on hub" });
    expect(link.getAttribute("href")).toBe(hubAccounts);
    await fireEvent.click(link);
    await waitFor(() => expect(navigateToURL).toHaveBeenCalledWith(`${hubAccounts}&login_ticket=ticket-1`));
    expect(requests).toEqual([
      { path: "/api/v1/fleet/hosts/hub-node/browser-login", body: { path: "/settings?section=settings-accounts" } },
    ]);
  });

  it("offers Connect for App access and shows restart guidance", async () => {
    vi.mocked(listAccounts).mockResolvedValue({
      accounts: [
        { kind: "github", host: "github.com", ready: true, credential: false },
        { kind: "forgejo", host: "code.example.org", ready: true, credential: true },
      ],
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
    renderAccounts();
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
    const readsBeforeRestart = vi.mocked(listAccounts).mock.calls.length;
    await fireEvent.click(screen.getByRole("button", { name: "Restart now" }));
    await waitFor(() => expect(screen.queryByText("Restart Forge to use this token.")).toBeNull());
    expect(vi.mocked(listAccounts).mock.calls.length).toBeGreaterThan(readsBeforeRestart);
  });

  it("leaves an occupied default host blank when adding another account", async () => {
    vi.mocked(listAccounts).mockResolvedValue({
      accounts: [
        { kind: "forgejo", host: "codeberg.org", ready: true, credential: true },
        { kind: "gitlab", host: "gitlab.example.org", ready: true, credential: true },
      ],
    });
    renderAccounts();
    await fireEvent.click(await screen.findByRole("button", { name: "Add account" }));
    await fireEvent.click(screen.getByRole("combobox"));
    await fireEvent.click(screen.getByRole("option", { name: "Forgejo" }));
    expect((screen.getByLabelText("Host") as HTMLInputElement).value).toBe("");
    expect((screen.getByLabelText("Host") as HTMLInputElement).placeholder).toBe("git.example.com");
    await fireEvent.click(screen.getByRole("combobox"));
    await fireEvent.click(screen.getByRole("option", { name: "GitLab" }));
    expect((screen.getByLabelText("Host") as HTMLInputElement).value).toBe("gitlab.com");
  });

  it("connects GitHub and refreshes the account", async () => {
    const kind = "github",
      host = "github.com";
    vi.mocked(listAccounts)
      .mockResolvedValueOnce({
        accounts: [{ kind, host, ready: false, credential: false, reason: "the provider returned a server error" }],
      })
      .mockResolvedValue({
        accounts: [{ kind, host, ready: true, credential: true }],
      });
    vi.mocked(connectAccount).mockResolvedValue({ kind, host, login: "user", ready: true, restartRequired: false });
    renderAccounts();
    expect(await screen.findByText("the provider returned a server error")).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Connect" }));
    expect(screen.queryByRole("textbox", { name: "Host" })).toBeNull();
    expect(screen.getByRole("group", { name: "Host" }).textContent).toContain(host);
    await fireEvent.input(screen.getByLabelText("Token"), { target: { value: "new-token" } });
    await fireEvent.click(screen.getByRole("button", { name: "Connect" }));
    expect(await screen.findByText("Ready")).toBeTruthy();
    expect(screen.queryByText("the provider returned a server error")).toBeNull();
    expect(connectAccount).toHaveBeenCalledWith(
      { kind, host, token: "new-token" },
      { signal: expect.any(AbortSignal) as AbortSignal },
    );
    expect(screen.getByRole("button", { name: "Replace token" })).toBeTruthy();
    expect(screen.queryByLabelText("Token")).toBeNull();
  });

  it("keeps the refreshed account when an older list arrives late", async () => {
    let finishList: (value: Awaited<ReturnType<typeof listAccounts>>) => void = () => {};
    vi.mocked(listAccounts)
      .mockReturnValueOnce(
        new Promise((resolve) => {
          finishList = resolve;
        }),
      )
      .mockResolvedValueOnce({
        accounts: [{ kind: "github", host: "github.com", ready: true, credential: true }],
      });
    vi.mocked(connectAccount).mockResolvedValueOnce({
      kind: "github",
      host: "github.com",
      login: "user",
      ready: true,
      restartRequired: false,
    });
    renderAccounts();
    await fireEvent.click(screen.getByRole("button", { name: "Add account" }));
    await fireEvent.input(screen.getByLabelText("Token"), { target: { value: "example-token" } });
    await fireEvent.click(screen.getByRole("button", { name: "Connect" }));
    await screen.findByRole("button", { name: "Replace token" });
    finishList({
      accounts: [{ kind: "github", host: "github.com", ready: false, credential: false }],
    });
    await tick();
    expect(screen.getByRole("button", { name: "Replace token" })).toBeTruthy();
    expect(screen.getByText("Ready")).toBeTruthy();
  });

  async function openOrganizationForm(): Promise<void> {
    vi.mocked(listAccounts).mockResolvedValue({ accounts: [] });
    renderAccounts();
    await fireEvent.click(await screen.findByRole("button", { name: "Add organization token" }));
  }

  it("requires a nonblank organization and token", async () => {
    await openOrganizationForm();
    expect(
      screen.getByText("Add a token for one organization. Saving replaces any token it already has."),
    ).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Sign in with GitHub" })).toBeNull();
    expect(screen.getByRole("group", { name: "Host" }).textContent).toContain("github.com");
    await fireEvent.input(screen.getByLabelText("Token"), { target: { value: "org-token" } });
    const save = screen.getByRole("button", { name: "Save token" }) as HTMLButtonElement;
    expect(save.disabled).toBe(true);
    await fireEvent.input(screen.getByLabelText("Organization"), { target: { value: "   " } });
    expect(save.disabled).toBe(true);
    await fireEvent.input(screen.getByLabelText("Organization"), { target: { value: " org-a " } });
    expect(save.disabled).toBe(false);
  });

  it("saves an organization token", async () => {
    vi.mocked(connectAccount).mockResolvedValue({
      kind: "github",
      host: "github.com",
      login: "other-user",
      ready: true,
      restartRequired: false,
    });
    await openOrganizationForm();
    await fireEvent.input(screen.getByLabelText("Token"), { target: { value: "org-token" } });
    await fireEvent.input(screen.getByLabelText("Organization"), { target: { value: " org-a " } });
    await fireEvent.click(screen.getByRole("button", { name: "Save token" }));
    await waitFor(() => expect(screen.queryByLabelText("Organization")).toBeNull());
    expect(connectAccount).toHaveBeenCalledWith(
      { kind: "github", host: "github.com", owner: "org-a", token: "org-token" },
      { signal: expect.any(AbortSignal) as AbortSignal },
    );
  });

  it("keeps the restart line across visits until restarting", async () => {
    vi.mocked(listAccounts).mockResolvedValue({ accounts: [] });
    vi.mocked(connectAccount).mockResolvedValue({
      kind: "github",
      host: "github.com",
      login: "other-user",
      ready: true,
      restartRequired: true,
    });
    const first = renderWithAppRuntime(AccountsSettings, {});
    await fireEvent.click(await screen.findByRole("button", { name: "Add organization token" }));
    expect(screen.queryByText("Restart Forge to use this token.")).toBeNull();
    await fireEvent.input(screen.getByLabelText("Token"), { target: { value: "org-token" } });
    await fireEvent.input(screen.getByLabelText("Organization"), { target: { value: "org-a" } });
    await fireEvent.click(screen.getByRole("button", { name: "Save token" }));
    expect(await screen.findByText("Restart Forge to use this token.")).toBeTruthy();
    first.unmount();
    const onRestarted = vi.fn();
    renderWithAppRuntime(AccountsSettings, { onRestarted });
    expect(await screen.findByText("Restart Forge to use this token.")).toBeTruthy();
    vi.mocked(listAccounts).mockClear();
    await fireEvent.click(screen.getByRole("button", { name: "Restart now" }));
    await waitFor(() => expect(onRestarted).toHaveBeenCalledWith(restartedSettings));
    expect(screen.queryByText("Restart Forge to use this token.")).toBeNull();
    expect(listAccounts).toHaveBeenCalled();
  });

  it("opens the organization form from a link, and again for the next link", async () => {
    window.history.replaceState(null, "", "/settings?section=settings-accounts&organization=org-a");
    vi.mocked(listAccounts).mockResolvedValue({
      accounts: [{ kind: "github", host: "github.com", ready: true, credential: true }],
    });
    renderAccounts();
    expect((await screen.findByLabelText<HTMLInputElement>("Organization")).value).toBe("org-a");
    expect(screen.queryByRole("button", { name: "Sign in with GitHub" })).toBeNull();
    // A reload after saving shows Accounts, not the form again.
    expect(window.location.search).toBe("?section=settings-accounts");

    navigate("/settings?section=settings-accounts&organization=org-b");
    await waitFor(() => expect(screen.getByLabelText<HTMLInputElement>("Organization").value).toBe("org-b"));
  });
});
