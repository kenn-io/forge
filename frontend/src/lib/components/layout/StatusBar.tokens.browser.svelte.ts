import { afterEach, expect, it } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { mountBrowserApp, resetKeyboardModuleState, type MountedBrowserApp } from "../../../test/browserAppHarness.js";
import { jsonResponse } from "../../../test/mockApiFetch.js";

let mounted: MountedBrowserApp | undefined;

afterEach(async () => {
  mounted?.unmount();
  mounted = undefined;
  localStorage.clear();
  await resetKeyboardModuleState();
});

const allRepoErrors = ["alpha-platform-engineering", "beta-data-infrastructure", "gamma"].map((owner) => ({
  repository: `${owner}/api`,
  host: "github.com",
  error: "403 Forbidden",
  since: "2026-10-28T12:00:00Z",
  token_owner: owner,
}));

// On a narrow screen the token link shrinks, keeping its full text in the
// title, but stays wide enough to read and tap; the rate meters stay whole.
function expectOnScreen(selector: string, width: number, minWidth = 0): void {
  const element = document.querySelector<HTMLElement>(selector);
  expect(element).not.toBeNull();
  const rect = element!.getBoundingClientRect();
  expect(rect.left).toBeGreaterThanOrEqual(0);
  expect(rect.right).toBeLessThanOrEqual(width);
  expect(rect.width).toBeGreaterThanOrEqual(minWidth);
}

// A failure no organization token can fix, such as a deleted repository.
const otherRepoError = {
  repository: "delta/gone",
  host: "github.com",
  error: "404 Not Found",
  since: "2026-10-28T12:00:00Z",
};

function failingButton(count: number) {
  return page.getByRole("button", { name: `${count} repos failing` });
}

function expectBarOnScreen(width: number, failing: number): void {
  expectOnScreen(".budget-bars", width);
  // A label shorter than 100px, such as the phone menu's, only needs to fit whole.
  const tokenLink = document.querySelector<HTMLElement>(".status-token")!;
  expectOnScreen(".status-token", width, Math.min(100, tokenLink.scrollWidth));
  // The failing count stays reachable beside the token link, and lists every
  // failing repository, including ones a token cannot fix.
  const failingLink = failingButton(failing).element() as HTMLElement;
  const failingRect = failingLink.getBoundingClientRect();
  expect(failingRect.left).toBeGreaterThanOrEqual(0);
  expect(failingRect.width).toBeGreaterThan(0);
  const token = document.querySelector<HTMLElement>(".status-token")!.getBoundingClientRect();
  expect(failingRect.right).toBeLessThanOrEqual(token.left);
  const synced = page.getByText(/synced (just now|\d+[mh] ago)/).element() as HTMLElement;
  if (width < 640) {
    // A phone gives the sync time's room to the failing count and token link.
    expect(synced.getClientRects()).toHaveLength(0);
    return;
  }
  // The link ends before the sync time starts instead of running over it.
  expect(token.right).toBeLessThanOrEqual(synced.getBoundingClientRect().left);
}

// Phone list routes swap in their own layout; Settings keeps the status bar.
for (const [name, width, height, path] of [
  ["desktop", 1280, 900, "/pulls"],
  ["phone", 390, 844, "/settings"],
] as const) {
  for (const count of [1, 3]) {
    const repoErrors = [...allRepoErrors.slice(0, count), otherRepoError];
    it(`links ${count === 1 ? "an organization" : "every organization"} that needs a token on ${name}`, async () => {
      await page.viewport(width, height);
      mounted = await mountBrowserApp(path, {
        overrides: [
          (req) =>
            req.url.pathname === "/api/v1/sync/status"
              ? // A sync that just finished, as the real app shows after startup.
                jsonResponse({
                  running: false,
                  last_run_at: new Date().toISOString(),
                  last_error: "",
                  repo_errors: repoErrors,
                })
              : null,
          (req) => (req.url.pathname === "/api/v1/version" ? jsonResponse({ version: "v1.23.4-dev" }) : null),
        ],
      });
      await expect.element(page.getByText(/synced (just now|\d+[mh] ago)/)).toBeInTheDocument();
      expectBarOnScreen(width, repoErrors.length);

      if (count === 1) {
        const link = page.getByRole("button", { name: "add token for alpha-platform-engineering" });
        await expect.element(link).toHaveAttribute("title", "add token for alpha-platform-engineering");
        return;
      }

      const trigger = page.getByRole("button", { name: "add tokens for 3 organizations" });
      await expect.element(trigger).toHaveAttribute("title", "add tokens for 3 organizations");
      // The visible label fits whole, with no ellipsis.
      const label = trigger.element() as HTMLElement;
      expect(label.innerText).toBe("add 3 org tokens");
      expect(label.scrollWidth).toBeLessThanOrEqual(label.clientWidth);

      await trigger.click();
      const entries = page.getByRole("menuitem");
      await expect.element(entries.nth(2)).toBeVisible();
      for (const entry of entries.elements()) {
        const rect = entry.getBoundingClientRect();
        expect(rect.left).toBeGreaterThanOrEqual(0);
        expect(rect.right).toBeLessThanOrEqual(width);
      }
    });
  }
}
