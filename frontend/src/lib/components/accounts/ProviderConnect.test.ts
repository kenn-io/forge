import { fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { beforeEach, describe, expect, it, vi } from "vite-plus/test";
import ProviderConnect from "./ProviderConnect.svelte";
import { connectAccount } from "../../api/generated/accounts/accounts.js";

vi.mock("../../api/generated/accounts/accounts.js", () => ({
  connectAccount: vi.fn(),
  listAccounts: vi.fn(),
}));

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
  });

  it("validates and saves an organization token", async () => {
    vi.mocked(connectAccount).mockResolvedValue({
      kind: "github",
      host: "github.com",
      login: "other-user",
      ready: true,
      restartRequired: false,
    });
    const onConnected = vi.fn();
    render(ProviderConnect, {
      props: {
        provider: "github",
        initialHost: "github.com",
        fixedHost: true,
        organization: "",
        submitLabel: "Save token",
        onConnected,
      },
    });
    expect(
      screen.getByText("Add a token for one organization. Saving replaces any token it already has."),
    ).toBeTruthy();
    expect(screen.getByRole("group", { name: "Host" }).textContent).toContain("github.com");
    const save = screen.getByRole("button", { name: "Save token" }) as HTMLButtonElement;
    expect(save.disabled).toBe(true);
    await fireEvent.input(screen.getByLabelText("Token"), { target: { value: "org-token" } });
    expect(save.disabled).toBe(true);
    await fireEvent.input(screen.getByLabelText("Organization"), { target: { value: "   " } });
    expect(save.disabled).toBe(true);
    await fireEvent.input(screen.getByLabelText("Organization"), { target: { value: " org-a " } });
    expect(save.disabled).toBe(false);
    await fireEvent.click(save);
    await waitFor(() => expect(onConnected).toHaveBeenCalledWith("github.com", "other-user", false));
    expect(connectAccount).toHaveBeenCalledWith(
      { kind: "github", host: "github.com", owner: "org-a", token: "org-token" },
      { signal: expect.any(AbortSignal) as AbortSignal },
    );
  });

  it("says which scopes a GitHub token needs and links to GitHub's token page", () => {
    const forgejo = render(ProviderConnect, { props: { provider: "forgejo", onConnected: vi.fn() } });
    expect(screen.queryByRole("link", { name: "Create one on GitHub" })).toBeNull();
    forgejo.unmount();
    render(ProviderConnect, { props: { provider: "github", onConnected: vi.fn() } });
    const hint = screen.getByText(/Use a classic token/);
    expect(hint.textContent).toContain("repo");
    expect(hint.textContent).toContain("read:org");
    expect(screen.getByRole("link", { name: "Create one on GitHub" }).getAttribute("href")).toBe(
      "https://github.com/settings/tokens/new?scopes=repo,read:org",
    );
  });
});
