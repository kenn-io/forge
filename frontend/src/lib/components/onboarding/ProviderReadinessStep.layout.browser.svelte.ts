import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { cleanup, render } from "vitest-browser-svelte";

import "../../../app.css";
import ProviderConnect from "../accounts/ProviderConnect.svelte";
import ProviderReadinessStep from "./ProviderReadinessStep.svelte";

vi.mock("../../api/generated/accounts/accounts.js", () => ({
  listAccounts: vi.fn().mockResolvedValue({ accounts: [] }),
  connectAccount: vi.fn(),
}));

afterEach(() => cleanup());

// Resolves a spacing token to pixels, so bounds follow the design tokens.
function space(token: string): number {
  const probe = document.createElement("div");
  probe.style.height = `var(${token})`;
  document.body.append(probe);
  const px = probe.getBoundingClientRect().height;
  probe.remove();
  return px;
}

const tooling = {
  git: { available: true },
  gh: { available: false, authenticated: false },
  glab: { available: false, authenticated: false },
};

function renderStep(retryError: string | null) {
  return render(ProviderReadinessStep, {
    props: {
      tooling,
      retrying: false,
      retryError,
      onCheckAgain: () => {},
      onContinueGitHub: () => {},
      onChooseRepositories: () => {},
      busy: false,
      hubResolved: true,
    },
  });
}

describe("ProviderReadinessStep layout", () => {
  it("preserves lines in the GitHub CLI retry error", async () => {
    await page.viewport(390, 844);
    const step = await renderStep("Signed out.\nRun gh auth login.");
    await step.getByRole("button", { name: "Connect with a token" }).click();
    const alert = step.getByRole("alert").element() as HTMLElement;
    const range = document.createRange();
    range.setStart(alert.firstChild!, 0);
    range.setEnd(alert.firstChild!, 10);
    const firstLine = range.getBoundingClientRect();
    range.setStart(alert.firstChild!, 12);
    range.setEnd(alert.firstChild!, 16);
    expect(range.getBoundingClientRect().top).toBeGreaterThan(firstLine.top);
  });

  it("spaces GitHub's retry error below its token hint, and Forgejo's Check again snug under its form", async () => {
    await page.viewport(1280, 900);

    // GitHub: the hint sits in the form, so the retry error needs a full step of room.
    const github = await renderStep("gh is not authenticated");
    await github.getByRole("button", { name: "Connect with a token" }).click();
    const hint = document.querySelector<HTMLElement>(".hint")!;
    const alert = github.getByRole("alert").element();
    const hintGap = alert.getBoundingClientRect().top - hint.getBoundingClientRect().bottom;
    expect(hintGap).toBeGreaterThanOrEqual(space("--space-4"));
    cleanup();

    // Forgejo: no hint, so Check again sits close under the fields.
    const forgejo = await renderStep(null);
    await forgejo.getByRole("button", { name: /GitLab, Forgejo, or Gitea/ }).click();
    const row = [...document.querySelectorAll<HTMLElement>('[role="listitem"]')].find(
      (r) => r.querySelector("strong")?.textContent === "Forgejo",
    )!;
    [...row.querySelectorAll("button")].find((b) => b.textContent!.trim() === "Connect")!.click();
    await vi.waitFor(() => expect(row.querySelector(".connect")).toBeTruthy());
    const again = [...row.querySelectorAll("button")].find((b) => b.textContent!.trim() === "Check again")!;
    const againGap = again.getBoundingClientRect().top - row.querySelector(".fields")!.getBoundingClientRect().bottom;
    expect(againGap).toBeLessThan(space("--space-4"));
  });

  it("keeps Replace token's fixed Host column narrower than the Token column", async () => {
    await page.viewport(1280, 900);
    await render(ProviderConnect, {
      props: {
        provider: "forgejo",
        initialHost: "codeberg.org",
        fixedHost: true,
        onConnected: () => {},
        onCancel: () => {},
      },
    });
    const host = document.querySelector(".field")!.getBoundingClientRect();
    const token = document.querySelector(".fields label")!.getBoundingClientRect();
    expect(Math.abs(host.top - token.top)).toBeLessThan(1);
    expect(host.width).toBeLessThan(token.width);
  });

  it("keeps the GitHub host and token hint within a narrow dialog", async () => {
    await page.viewport(1280, 900);
    await render(ProviderConnect, {
      props: {
        provider: "github",
        initialHost: "github.com",
        fixedHost: true,
        onConnected: () => {},
        onCancel: () => {},
      },
      target: Object.assign(document.body.appendChild(document.createElement("div")), {
        style: "width: 400px",
      }),
    });
    const host = document.querySelector<HTMLElement>(".host")!;
    host.style.lineHeight = "24px";
    const lineHeight = parseFloat(getComputedStyle(host).lineHeight);
    expect(host.getBoundingClientRect().height).toBeLessThan(lineHeight * 2);
    const connect = document.querySelector<HTMLElement>(".connect")!;
    expect(connect.scrollWidth).toBeLessThanOrEqual(connect.clientWidth);
    const hintElement = document.querySelector<HTMLElement>(".hint")!;
    hintElement.style.lineHeight = "20px";
    const hint = hintElement.getBoundingClientRect();
    const buttons = [...document.querySelectorAll<HTMLElement>(".fields button")];
    const cancel = buttons[buttons.length - 1]!.getBoundingClientRect();
    expect(Math.abs(hint.right - cancel.right)).toBeLessThan(1);
    const hintLineHeight = parseFloat(getComputedStyle(hintElement).lineHeight);
    expect(hint.height).toBeLessThan(hintLineHeight * 3);
  });

  it("keeps the organization token form on one row with its hint under Token", async () => {
    await page.viewport(1280, 900);
    await render(ProviderConnect, {
      props: {
        provider: "github",
        initialHost: "github.com",
        fixedHost: true,
        organization: "org-a",
        submitLabel: "Save token",
        onConnected: () => {},
        onCancel: () => {},
      },
    });
    const labels = [...document.querySelectorAll<HTMLElement>(".fields label")].map((l) => l.getBoundingClientRect());
    const buttons = [...document.querySelectorAll<HTMLElement>(".fields button")].map((b) => b.getBoundingClientRect());
    const [organization, token] = labels;
    const hint = document.querySelector<HTMLElement>(".hint")!.getBoundingClientRect();
    expect(Math.abs(organization!.top - token!.top)).toBeLessThan(1);
    for (const button of buttons) expect(button.bottom).toBeLessThanOrEqual(token!.bottom + 1);
    expect(Math.abs(hint.left - token!.left)).toBeLessThan(1);
  });

  it("fills the phone width with the organization token form", async () => {
    await page.viewport(390, 800);
    await render(ProviderConnect, {
      props: {
        provider: "github",
        initialHost: "github.com",
        fixedHost: true,
        organization: "org-a",
        submitLabel: "Save token",
        onConnected: () => {},
        onCancel: () => {},
      },
    });
    const connect = document.querySelector<HTMLElement>(".connect")!.getBoundingClientRect();
    const fields = document.querySelector<HTMLElement>(".fields")!.getBoundingClientRect();
    expect(Math.abs(fields.width - connect.width)).toBeLessThan(1);
    for (const control of document.querySelectorAll<HTMLElement>(".fields label, .fields button")) {
      expect(Math.abs(control.getBoundingClientRect().width - fields.width)).toBeLessThan(1);
    }
  });
});
