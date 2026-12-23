import { describe, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";

import { mountBrowserApp } from "./test/browserAppHarness.js";
import { desktopSurface, phoneSurface, type ExerciseOptions, type Surface } from "./test/filterSurfaces.js";
import {
  activityItems,
  answerActivity,
  answerList,
  installParityHarness,
  issueFixtures,
  listRows,
  PHONE_FILTERS,
  pullFixtures,
  run,
  savedSettings,
  WAIT,
} from "./test/listFilterParity.js";
import { jsonResponse, type MockRouteOverride } from "./test/mockApiFetch.js";

describe("Activity filters across desktop, phone, and the item lists", () => {
  const harness = installParityHarness();

  it("offers the same Activity filters on the phone and applies each one the same way", async () => {
    const options: ExerciseOptions = {
      pathname: "/api/v1/activity",
      visibleRows: activityItems,
      bases: () => [null],
      // The phone inbox always shows one card per PR or issue with its newest
      // events, so View, Group, and commit roll-up are desktop feed layouts.
      // Desktop shows the item types (Items) as toolbar toggles, not in its menu.
      skipSections: ["Layout", "Group", "Commits", "Items"],
      // Reset clears filters but keeps the time range.
      keptByReset: ["Time range"],
    };
    const onDesktop = await run(
      harness,
      "/",
      [answerActivity()],
      desktopSurface(".activity-feed", ".filters-wrap .kit-filter-dropdown__btn"),
      false,
      options,
    );
    const onPhone = await run(
      harness,
      "/m",
      [answerActivity()],
      phoneSurface(".mobile-activity-inbox", PHONE_FILTERS),
      true,
      options,
    );

    expect(onPhone.menu).toEqual(onDesktop.menu);
    expect(onPhone.submenus).toEqual(onDesktop.submenus);
    expect(onPhone.outcomes).toEqual(onDesktop.outcomes);
  });

  it("gives Activity every PR list and issue list filter", async () => {
    await page.viewport(1280, 900);
    const labelsOf = async (path: string, overrides: MockRouteOverride[], surface: Surface) => {
      harness.mounted = await mountBrowserApp(path, { overrides: [...overrides, savedSettings()] });
      await vi.waitFor(() => expect(surface.list()).not.toBeNull(), WAIT);
      const labels = (await surface.menu()).flatMap((section) => section.items);
      harness.mounted.unmount();
      harness.mounted = null;
      return labels;
    };
    const activity = await labelsOf(
      "/",
      [answerActivity()],
      desktopSurface(".activity-feed", ".filters-wrap .kit-filter-dropdown__btn"),
    );
    const pulls = await labelsOf(
      "/pulls",
      [answerList("/api/v1/pulls", pullFixtures)],
      desktopSurface(".pull-list", ".compact-filter-menu button"),
    );
    const issues = await labelsOf(
      "/issues",
      [answerList("/api/v1/issues", issueFixtures)],
      desktopSurface(".issue-list", ".compact-filter-menu button"),
    );

    // Stack tree arranges PR list rows; Activity rows are events, so it has no stack layout.
    const listOnly = ["Stack tree"];
    const missing = [...new Set([...pulls, ...issues])].filter(
      (label) => !listOnly.includes(label) && !activity.includes(label),
    );
    expect(missing, "PR or issue list filters Activity lacks").toEqual([]);
  });

  it("keeps every phone filter reachable and touch-sized in a short landscape viewport", async () => {
    window.__KENN_FORGE_FORCE_MOBILE_ROUTES__ = true;
    await page.viewport(740, 360);
    harness.mounted = await mountBrowserApp("/m/pulls", {
      overrides: [
        (req) => (req.method === "GET" && req.url.pathname === "/api/v1/pulls" ? jsonResponse(pullFixtures()) : null),
      ],
    });
    const surface = phoneSurface(".mobile-main .focus-list", PHONE_FILTERS);
    await vi.waitFor(() => expect(listRows(surface.list()).length).toBeGreaterThan(0), WAIT);
    await surface.open();
    await surface.submenu("Labels");

    const reset = surface.list().querySelector<HTMLElement>(".filter-sections-panel__reset")!;
    reset.scrollIntoView({ block: "end" });
    const resetRect = reset.getBoundingClientRect();
    expect(resetRect.bottom).toBeLessThanOrEqual(window.innerHeight);
    expect(resetRect.top).toBeGreaterThanOrEqual(0);

    const targets = surface
      .list()
      .querySelectorAll(".label-filter__row, .sidebar-group-header, .filter-sections-panel__item");
    expect(targets.length).toBeGreaterThan(0);
    for (const target of targets) {
      expect(target.getBoundingClientRect().height, target.textContent!.trim()).toBeGreaterThanOrEqual(40);
    }
  });
});
