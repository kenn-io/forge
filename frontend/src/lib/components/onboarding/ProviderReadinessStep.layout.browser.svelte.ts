import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { cleanup, render } from "vitest-browser-svelte";

import "../../../app.css";
import ProviderReadinessStep from "./ProviderReadinessStep.svelte";

vi.mock("../../api/generated/accounts/accounts.js", () => ({
  listAccounts: vi.fn().mockResolvedValue({ accounts: [], githubSignIn: false }),
  connectAccount: vi.fn(),
}));

afterEach(() => cleanup());

describe("ProviderReadinessStep layout", () => {
  it("separates the retry error from GitHub's token hint on desktop", async () => {
    await page.viewport(1280, 900);
    const screen = await render(ProviderReadinessStep, {
      props: {
        tooling: {
          git: { available: true },
          gh: { available: false, authenticated: false },
          glab: { available: false, authenticated: false },
        },
        retrying: false,
        retryError: "gh is not authenticated",
        onCheckAgain: () => {},
        onContinueGitHub: () => {},
        onChooseRepositories: () => {},
        busy: false,
        hubResolved: true,
      },
    });
    await screen.getByRole("button", { name: "Connect with a token" }).click();
    const hint = document.querySelector<HTMLElement>(".hint")!;
    const alert = screen.getByRole("alert").element();
    const gap = alert.getBoundingClientRect().top - hint.getBoundingClientRect().bottom;
    expect(gap).toBeGreaterThanOrEqual(12);
  });
});
