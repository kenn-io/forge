import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";

import { mountBrowserApp, resetKeyboardModuleState, type MountedBrowserApp } from "./test/browserAppHarness.js";
import { jsonResponse, mockPullFixture, type MockRouteOverride } from "./test/mockApiFetch.js";

const WAIT = 8_000;

const review = {
  ID: 1,
  MergeRequestID: mockPullFixture(42).ID,
  PlatformID: 101,
  EventType: "review",
  Author: "reviewer-a",
  Body: "",
  Summary: "APPROVED",
  MetadataJSON: "",
  DedupeKey: "review-1",
  CreatedAt: "2026-01-01T12:00:00Z",
};

const routes: MockRouteOverride = ({ method, url }) => {
  if (method === "GET" && url.pathname === "/api/v1/activity") {
    return jsonResponse({ capped: false, items: [] });
  }
  if (/\/pulls\/.*\/(diff|files)$/.test(url.pathname)) {
    return jsonResponse({ stale: false, whitespace_only_count: 0, files: [] });
  }
  if (!/\/pulls\/github\/acme\/widgets\/42(\/sync(\/async)?)?$/.test(url.pathname)) return null;
  // A draft has enough actions to collapse into the Actions menu.
  const pull = { ...mockPullFixture(42), IsDraft: true };
  return jsonResponse({
    merge_request: pull,
    repo: pull.repo,
    repo_owner: "acme",
    repo_name: "widgets",
    platform_host: "github.com",
    platform_head_sha: pull.platform_head_sha,
    reviewed_head_sha: pull.platform_head_sha,
    events: [review],
    detail_loaded: true,
    detail_fetched_at: "2026-01-01T13:00:00Z",
    worktree_links: [],
  });
};

const popovers = [
  { name: "PR action menu", tab: "conversation", trigger: /^Actions$/ },
  { name: "approving reviewers", tab: "conversation", trigger: /^Approved$/ },
  { name: "commit range picker", tab: "files", trigger: /^Select commit range/ },
  { name: "diff filter menu", tab: "files", trigger: /^More diff filters$/ },
] as const;

const surfaces = {
  Pulls: {
    width: 700,
    path: (tab: string) => `/pulls/github/acme/widgets/42${tab === "files" ? "/files" : ""}`,
    detailOpen: () => window.location.pathname.startsWith("/pulls/github/acme/widgets/42"),
  },
  Activity: {
    width: 800,
    path: (tab: string) =>
      `/?selected=pr:42&provider=github&platform_host=github.com&repo_path=acme%2Fwidgets${tab === "files" ? "&selected_tab=files" : ""}`,
    detailOpen: () => new URLSearchParams(window.location.search).get("selected") !== null,
  },
};

describe("Escape in pull request popovers", () => {
  vi.setConfig({ testTimeout: 15_000 });

  let mounted: MountedBrowserApp | null = null;

  afterEach(async () => {
    mounted?.unmount();
    mounted = null;
    localStorage.clear();
    await resetKeyboardModuleState();
  });

  async function openPopover(surface: keyof typeof surfaces, { tab, trigger }: (typeof popovers)[number]) {
    await page.viewport(surfaces[surface].width, 900);
    // A wide list keeps the Activity detail at its narrowest.
    localStorage.setItem("kenn-forge-activity-pane-width", "440");
    mounted = await mountBrowserApp(surfaces[surface].path(tab), { overrides: [routes] });
    const button = page.getByRole("button", { name: trigger });
    await expect.element(button, { timeout: WAIT }).toBeVisible();
    await button.click();
    await expect.element(button).toHaveAttribute("aria-expanded", "true");
    return button;
  }

  const cases = (Object.keys(surfaces) as (keyof typeof surfaces)[]).flatMap((surface) =>
    popovers.map((popover) => ({ surface, popover, name: popover.name })),
  );

  it.each(cases)("closes only the $name in $surface, then the detail", async ({ surface, popover }) => {
    const button = await openPopover(surface, popover);

    await userEvent.keyboard("{Escape}");
    await expect.element(button).toHaveAttribute("aria-expanded", "false");
    expect(surfaces[surface].detailOpen()).toBe(true);
    expect(document.activeElement).toBe(button.element());

    await userEvent.keyboard("{Escape}");
    await vi.waitFor(() => expect(surfaces[surface].detailOpen()).toBe(false));
  });

  it.each(popovers.filter(({ tab }) => tab === "conversation"))(
    "does not spend Escape on the $name once the Files tab hides it",
    async (popover) => {
      await openPopover("Pulls", popover);
      await userEvent.keyboard("f");
      await vi.waitFor(() => expect(window.location.pathname).toContain("/42/files"));

      await userEvent.keyboard("{Escape}");
      await vi.waitFor(() => expect(window.location.pathname).toBe("/pulls"));
    },
  );
});
