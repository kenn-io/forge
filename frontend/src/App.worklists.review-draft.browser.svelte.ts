import { afterEach, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import {
  emitBrowserEventSource,
  mountBrowserApp,
  resetKeyboardModuleState,
  type MountedBrowserApp,
} from "./test/browserAppHarness.js";
import { jsonResponse, mockPullFixture, type MockRouteOverride } from "./test/mockApiFetch.js";
import { providerCapabilities, repoOperations } from "./lib/testing/api-fixtures.js";
import { worklistResponse, worklistRoutes, type WorklistServer } from "./test/worklistFixtures.js";

// The first wait after mountBrowserApp covers the whole App startup.
const WAIT = 10_000;
const draft = "Please revise.";

let mounted: MountedBrowserApp | undefined;

afterEach(async () => {
  mounted?.unmount();
  mounted = undefined;
  localStorage.clear();
  sessionStorage.clear();
  await resetKeyboardModuleState();
});

// Each event reloads the open worklist, which rebuilds the selected item's
// route object without changing the pull request it names.
it.each(["worklists_changed", "data_changed"])(
  "keeps an open Request changes draft on a worklist item when %s reloads the list",
  async (event) => {
    await page.viewport(1400, 900);
    const pull = { ...mockPullFixture(42), CIStatus: "pending" };
    const server: WorklistServer = { lists: [worklistResponse(5, "Review queue")], requests: [] };
    const detailRoute: MockRouteOverride = (request) =>
      /^\/api\/v1\/pulls\/github\/acme\/widgets\/42(\/sync(\/async)?)?$/.test(request.url.pathname)
        ? jsonResponse({
            merge_request: { ...pull },
            repo: {
              ...pull.repo,
              platform_repo_id: 1001,
              capabilities: providerCapabilities({
                review_mutation: true,
                supported_review_actions: ["request_changes"],
              }),
              operations: repoOperations(),
            },
            repo_owner: "acme",
            repo_name: "widgets",
            platform_host: "github.com",
            platform_head_sha: pull.platform_head_sha ?? "",
            reviewed_head_sha: pull.platform_head_sha ?? "",
            detail_loaded: true,
            detail_fetched_at: "2026-10-19T12:00:00Z",
            events: [],
            worktree_links: [],
          })
        : null;
    mounted = await mountBrowserApp("/worklists/5", { overrides: [detailRoute, worklistRoutes(server)] });
    await vi.waitFor(() => expect(window.location.search).toContain("selected=pr%3A42"), WAIT);

    const trigger = page.getByRole("button", { name: "Review options" });
    await expect.element(trigger, { timeout: WAIT }).toBeVisible();
    await trigger.click();
    await page.getByRole("menuitem", { name: "Request changes" }).click();
    const field = page.getByRole("textbox", { name: "Requested changes" });
    await field.fill(draft);
    const textarea = field.element();

    const listReads = () => server.requests.filter((request) => request === "GET /api/v1/worklists/5").length;
    const readsBefore = listReads();
    pull.CIStatus = "success";
    emitBrowserEventSource(event, event === "worklists_changed" ? { worklist_id: 5 } : {});
    await vi.waitFor(() => expect(listReads()).toBeGreaterThan(readsBefore));
    // Let the reloaded list propagate through the view before reading the form.
    await new Promise((resolve) => setTimeout(resolve, 300));

    expect(textarea.isConnected).toBe(true);
    await expect.element(field).toHaveValue(draft);
  },
);
