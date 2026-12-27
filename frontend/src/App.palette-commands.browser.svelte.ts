// Browser-tier analog of App.palette-commands.test.ts. Palette open/close wiring
// and command dispatch run through the real app shell's global keydown handler,
// with the API mocked at the fetch boundary. A real Chromium page provides
// matchMedia/ResizeObserver/IntersectionObserver/canvas natively, so the jsdom
// installAppDomGlobals() shim is gone; the browser harness stubs only
// EventSource.
//
// The palette renders behind {#if isPaletteOpen()}, so opening/closing genuinely
// adds/removes the role="dialog" element. Visibility is driven through the page
// locator; the "open AND input focused" gate and the focus/defaultPrevented
// facts stay as document.activeElement / event inspection against the real DOM,
// where the page locator API (getByText/getByRole/getByTitle/getByTestId) cannot
// reach.
//
// PR-list gate: the jsdom source waited on
// document.querySelector("[data-test='pr-list']") / ".pr-list-row". The browser
// build strips authoring-only data-test attributes, so the list-body element is
// matched here by its real class (.list-body) and the rows by .pr-list-row
// (real class on PullItem.svelte). The intent -- "wait until the PR list has
// populated" -- is identical.

import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";

import {
  mountBrowserApp,
  pressKey,
  resetKeyboardModuleState,
  type MountedBrowserApp,
} from "./test/browserAppHarness.js";
import { jsonResponse, type MockRouteOverride } from "./test/mockApiFetch.js";

function paletteDialogEl(): HTMLElement | null {
  return document.querySelector<HTMLElement>("[role='dialog'][aria-label='Command palette']");
}

function paletteInput(): HTMLInputElement {
  const input = document.querySelector<HTMLInputElement>(".palette-input input");
  expect(input).not.toBeNull();
  return input!;
}

async function waitForPaletteOpenAndFocused(): Promise<void> {
  // The dialog mounts and its input takes focus on open. Poll the real DOM for
  // both facts the way the jsdom waitForPaletteOpenAndFocused() did.
  await vi.waitFor(() => {
    expect(paletteDialogEl()).not.toBeNull();
    expect(document.activeElement).toBe(paletteInput());
  });
}

function workspaceRoutes(repo: {
  provider: string;
  platform_host: string;
  owner: string;
  name: string;
  repo_path: string;
}): MockRouteOverride {
  const workspace = {
    id: "ws-9",
    platform_host: repo.platform_host,
    repo_owner: repo.owner,
    repo_name: repo.name,
    repo,
    item_type: "adhoc",
    item_number: 0,
    source_item_visible: false,
    git_head_ref: "feature/auth",
    worktree_path: "/tmp/worktrees/ws-9",
    tmux_session: "forge-ws-9",
    status: "ready",
    enrichment_status: "fresh",
    created_at: "2026-04-10T12:00:00Z",
  };
  return (req) => {
    if (req.method !== "GET") return null;
    if (req.url.pathname === "/api/v1/workspaces") return jsonResponse({ workspaces: [workspace] });
    if (req.url.pathname === "/api/v1/workspaces/ws-9") return jsonResponse(workspace);
    if (req.url.pathname === "/api/v1/workspaces/ws-9/runtime")
      return jsonResponse({ launch_targets: [], sessions: [] });
    return null;
  };
}

// A workspace without sessions opens its launcher, which holds the keyboard.
async function closeEmptyWorkspaceLauncher(): Promise<void> {
  const launcher = page.getByRole("dialog", { name: "Launch a session" });
  await expect.element(launcher, { timeout: 10_000 }).toBeVisible();
  await launcher.getByRole("button", { name: /^Close/ }).click();
  await expect.element(launcher).not.toBeInTheDocument();
}

describe("palette command dispatch", () => {
  vi.setConfig({ testTimeout: 20_000 });

  let mounted: MountedBrowserApp | null = null;

  beforeEach(async () => {
    // The container store classifies layout by #app's clientWidth; a narrow
    // viewport renders the mobile branch (no AppHeader, no palette trigger). The
    // jsdom harness forced a 1280px desktop width via viewportWidth; the browser
    // analog is sizing the real Chromium viewport so the desktop shell renders.
    await page.viewport(1280, 900);
  });

  afterEach(async () => {
    mounted?.unmount();
    mounted = null;
    localStorage.clear();
    await resetKeyboardModuleState();
  });

  it("header trigger and Cmd+Shift+P open the palette", async () => {
    mounted = await mountBrowserApp("/pulls");
    const trigger = page.getByRole("button", { name: "Open command palette" });
    await expect.element(trigger).toBeVisible();
    await trigger.click();
    await waitForPaletteOpenAndFocused();

    pressKey("Escape");
    await vi.waitFor(() => expect(paletteDialogEl()).toBeNull());

    pressKey("P", { meta: true, shift: true });
    await waitForPaletteOpenAndFocused();

    pressKey("P", { meta: true, shift: true });
    await vi.waitFor(() => expect(paletteDialogEl()).toBeNull());
  });

  it("fits a meaning search on a phone", async () => {
    await page.viewport(390, 800);
    const noMeaning: MockRouteOverride = (req) =>
      req.url.searchParams.has("semantic")
        ? jsonResponse(
            {
              code: "serviceUnavailable",
              detail: "Search by meaning needs Ollama running with the nomic-embed-text model.",
              details: { reason: "semanticSearchUnavailable" },
            },
            503,
          )
        : null;
    mounted = await mountBrowserApp("/pulls", { overrides: [noMeaning] });
    pressKey("k", { meta: true });
    await waitForPaletteOpenAndFocused();
    await page.getByRole("radio", { name: "Meaning" }).click();
    await page.getByRole("textbox", { name: "Search command palette" }).fill("browser regression");
    const results = page.getByRole("listbox", { name: "Search results" });
    await expect.element(results.getByText(/needs Ollama running/)).toBeVisible();

    const palette = document.querySelector<HTMLElement>(".palette")!;
    expect(palette.scrollWidth).toBeLessThanOrEqual(palette.clientWidth);
  });

  it("'>' filters to commands; running Open settings navigates", async () => {
    mounted = await mountBrowserApp("/pulls");
    // Wait until the PR list has populated from the mock fixtures.
    await expect.element(page.getByText("Add browser regression coverage")).toBeVisible();
    await vi.waitFor(() => expect(document.querySelector(".list-body")).not.toBeNull());

    pressKey("k", { meta: true });
    await waitForPaletteOpenAndFocused();

    const input = paletteInput();
    input.value = ">settings";
    input.dispatchEvent(new Event("input", { bubbles: true }));
    pressKey("Enter", {}, input);

    await vi.waitFor(() => expect(window.location.pathname).toBe("/settings"));
  });

  it("opens the source of the open workspace's repository", async () => {
    const repo = {
      provider: "gitlab",
      platform_host: "gitlab.example.com",
      owner: "group/sub",
      name: "widgets",
      repo_path: "group/sub/widgets",
    };
    mounted = await mountBrowserApp("/terminal/ws-9", { overrides: [workspaceRoutes(repo)] });
    await closeEmptyWorkspaceLauncher();
    pressKey("k", { meta: true });
    await waitForPaletteOpenAndFocused();
    await page.getByRole("textbox", { name: "Search command palette" }).fill(">repository source");
    const command = page.getByRole("option", { name: /View repository source/ });
    await expect.element(command).toBeVisible();
    await command.click();

    await vi.waitFor(() => expect(window.location.pathname).toBe("/repo/browser"));
    const params = new URLSearchParams(window.location.search);
    expect(params.get("provider")).toBe("gitlab");
    expect(params.get("platform_host")).toBe("gitlab.example.com");
    expect(params.get("repo_path")).toBe("group/sub/widgets");
  });

  it("offers no repository source for a workspace of a local project", async () => {
    const repo = { provider: "", platform_host: "", owner: "", name: "notes", repo_path: "notes" };
    mounted = await mountBrowserApp("/terminal/ws-9", { overrides: [workspaceRoutes(repo)] });
    await closeEmptyWorkspaceLauncher();
    pressKey("k", { meta: true });
    await waitForPaletteOpenAndFocused();
    await page.getByRole("textbox", { name: "Search command palette" }).fill(">show keyboard");
    await expect.element(page.getByRole("option", { name: /Show keyboard shortcuts/ })).toBeVisible();
    await page.getByRole("textbox", { name: "Search command palette" }).fill(">repository source");
    await expect.element(page.getByRole("option", { name: /Show keyboard shortcuts/ })).not.toBeInTheDocument();
    expect(page.getByRole("option", { name: /View repository source/ }).elements()).toHaveLength(0);
  });

  it("typing a single character in the search input does not fire global j", async () => {
    mounted = await mountBrowserApp("/pulls");
    // Wait for PR rows to render so .pr-list-row.selected has a chance to appear
    // if the j shortcut leaks through.
    await vi.waitFor(() => expect(document.querySelector(".pr-list-row")).not.toBeNull());

    pressKey("k", { meta: true });
    await waitForPaletteOpenAndFocused();

    const before = document.querySelectorAll(".pr-list-row.selected").length;
    const input = paletteInput();
    pressKey("j", {}, input);
    input.value = "j";
    input.dispatchEvent(new Event("input", { bubbles: true }));
    const after = document.querySelectorAll(".pr-list-row.selected").length;
    expect(after).toBe(before);
  });

  it("Cmd+P inside the palette closes it instead of opening browser print", async () => {
    mounted = await mountBrowserApp("/pulls");

    pressKey("k", { meta: true });
    await waitForPaletteOpenAndFocused();

    const event = pressKey("p", { meta: true }, paletteInput());
    await vi.waitFor(() => expect(paletteDialogEl()).toBeNull());
    // The shortcut must be consumed so the browser print dialog never opens.
    expect(event.defaultPrevented).toBe(true);
  });
});
