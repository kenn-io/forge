import { expect, test, type Page } from "@playwright/test";

import { mockPullFixture } from "../../src/test/mockApiFetch";
import { mockApi, mockSettings as defaultSettings } from "./support/mockApi";

const REPO = {
  provider: "github",
  platform_host: "github.com",
  owner: "acme",
  name: "widgets",
  repo_path: "acme/widgets",
  capabilities: {},
};

function itemEvent(args: {
  id: string;
  number: number;
  type: "comment" | "review" | "new_pr";
  author: string;
  authorName: string;
  createdAt: string;
  title: string;
  itemAuthor?: string;
}) {
  return {
    id: args.id,
    cursor: args.id,
    activity_type: args.type,
    author: args.author,
    author_name: args.authorName,
    // The backend carries the parent PR/issue author on every row.
    item_author: args.itemAuthor ?? args.author,
    body_preview: "",
    created_at: args.createdAt,
    item_number: args.number,
    item_state: "open",
    item_title: args.title,
    item_type: "pr",
    item_url: `https://github.com/acme/widgets/pull/${args.number}`,
    platform_host: "github.com",
    repo_owner: "acme",
    repo_name: "widgets",
    repo: REPO,
  };
}

function branchCommit(args: {
  id: string;
  author: string;
  authorName: string;
  createdAt: string;
  bodyPreview: string;
  sha: string;
  branchName?: string;
}) {
  return {
    id: args.id,
    cursor: args.id,
    activity_type: "default_branch_commit",
    author: args.author,
    author_name: args.authorName,
    body_preview: args.bodyPreview,
    created_at: args.createdAt,
    committed_at: args.createdAt,
    item_number: 0,
    item_state: "",
    item_title: "",
    item_type: "",
    item_url: "",
    activity_url: `https://github.com/acme/widgets/commit/${args.sha}`,
    platform_host: "github.com",
    repo_owner: "acme",
    repo_name: "widgets",
    repo: REPO,
    branch_name: args.branchName ?? "main",
    commit_sha: args.sha,
  };
}

async function mockSettings(page: Page): Promise<void> {
  await mockApi(page);
  await page.route("**/api/v1/settings", async (route) => {
    await route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({
        ...defaultSettings,
        repos: [
          {
            provider: "github",
            platform_host: "github.com",
            owner: "acme",
            name: "widgets",
            repo_path: "acme/widgets",
            is_glob: false,
            matched_repo_count: 1,
          },
        ],
        activity: {
          ...defaultSettings.activity,
          view_mode: "threaded",
          collapse_threads: true,
        },
        terminal: {
          ...defaultSettings.terminal,
          font_size: 14,
        },
      }),
    });
  });
}

async function mockActivity(page: Page, items: unknown[]): Promise<void> {
  await page.route("**/api/v1/activity**", async (route) => {
    await route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({ capped: false, items }),
    });
  });
}

test.describe("threaded activity columns", () => {
  test("item row author column shows the PR author, not the latest actor", async ({ page }) => {
    await mockSettings(page);
    // Two events on the same PR opened by "alice": her opening event and a
    // newer review by "bob". The threaded row attributes the item to its
    // author (alice), not the most recent actor (bob).
    await mockActivity(page, [
      itemEvent({
        id: "evt-new",
        number: 42,
        type: "review",
        author: "bob",
        authorName: "Bob Reviewer",
        itemAuthor: "alice",
        createdAt: "2026-04-27T13:00:00Z",
        title: "Add browser regression coverage",
      }),
      itemEvent({
        id: "evt-old",
        number: 42,
        type: "new_pr",
        author: "alice",
        authorName: "Alice Author",
        itemAuthor: "alice",
        createdAt: "2026-04-27T12:00:00Z",
        title: "Add browser regression coverage",
      }),
    ]);
    await page.goto("/?view=threaded");

    const row = page.locator(".item-row:not(.branch-activity-row)").first();
    await expect(row).toBeVisible();
    const authorCell = row.locator(".cell--author");
    await expect(authorCell).toHaveText("alice");
  });

  test("branch commit row shows the commit author in the author column", async ({ page }) => {
    await mockSettings(page);
    await mockActivity(page, [
      branchCommit({
        id: "cmt-1",
        author: "carol",
        authorName: "Carol Committer",
        createdAt: "2026-04-27T12:00:00Z",
        bodyPreview: "Refresh cache warmer",
        sha: "abcdef0123456789abcdef0123456789abcdef01",
      }),
    ]);
    await page.goto("/?view=threaded");

    const row = page.locator(".branch-activity-row").first();
    await expect(row).toBeVisible();
    await expect(row.locator(".cell--author")).toHaveText("Carol Committer");
    await expect(row.locator(".cell--type")).toHaveText("Commit");
  });

  test("hide-org toggle swaps the repo chip between owner/name and bare name", async ({ page }) => {
    await mockSettings(page);
    await mockActivity(page, [
      itemEvent({
        id: "evt-only",
        number: 7,
        type: "comment",
        author: "alice",
        authorName: "Alice",
        createdAt: "2026-04-27T12:00:00Z",
        title: "Comment-only PR",
      }),
    ]);
    // Start in ungrouped mode so the repo chip is rendered next to each row.
    await page.addInitScript(() => {
      localStorage.setItem("kenn-forge:groupingMode", "flat");
      localStorage.removeItem("kenn-forge:hideOrgName");
    });
    await page.goto("/?view=threaded");

    const repoLabel = page.locator(".item-row .repo-chip__label").first();
    await expect(repoLabel).toHaveText("acme/widgets");

    // Toggle "Hide org name" via Filters.
    await page.getByRole("button", { name: "Filter", exact: true }).click();
    await page.locator(".kit-filter-dropdown__item", { hasText: "Hide org name" }).click();
    await page.keyboard.press("Escape");

    await expect(repoLabel).toHaveText("widgets");
  });

  test("the rail beside an open item keeps each row on one line under column headers", async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 900 });
    await mockSettings(page);
    const title = "Improve cache refresh across repositories and background tasks";
    await mockActivity(page, [
      itemEvent({
        id: "evt-long",
        number: 1200,
        type: "new_pr",
        author: "user-a",
        authorName: "User A",
        createdAt: "2026-04-27T12:00:00Z",
        title,
      }),
    ]);
    await page.addInitScript(() => {
      localStorage.setItem("kenn-forge:groupingMode", "flat");
      localStorage.setItem("kenn-forge-activity-pane-width", "615");
    });
    await page.goto("/?view=threaded");

    // Opening an item turns the list into a rail beside it.
    const row = page.locator(".item-row").filter({ hasText: title });
    await row.click();
    const view = page.locator(".threaded-view");
    await expect.poll(async () => Math.round((await view.boundingBox())!.width)).toBe(615);
    await page.evaluate(() => document.fonts.ready);

    await expect(page.locator(".item-table-headers")).toBeVisible();
    const titleBox = (await row.locator(".cell--title").boundingBox())!;
    const titleMid = titleBox.y + titleBox.height / 2;
    for (const cell of [".cell--type", ".cell--repo", ".cell--author", ".cell--time", ".cell--link"]) {
      const box = (await row.locator(cell).boundingBox())!;
      expect(box.y, cell).toBeLessThan(titleMid);
      expect(box.y + box.height, cell).toBeGreaterThan(titleMid);
    }
    // Repo and Author keep their full text; the title is the cell that gives way.
    await expect(row.locator(".repo-chip__label")).toHaveText("acme/widgets");
    expect(await row.locator(".repo-chip__label").evaluate((el) => el.scrollWidth > el.clientWidth)).toBe(false);
    expect(await row.locator(".cell--author").evaluate((el) => el.scrollWidth > el.clientWidth)).toBe(false);
  });

  for (const [width, grouping] of [
    [280, "flat"],
    [360, "flat"],
    [360, "byRepo"],
  ] as const) {
    test(`a narrow threaded rail at ${width}px (${grouping}) stacks each row into two readable lines`, async ({
      page,
    }) => {
      await page.setViewportSize({ width: 1440, height: 900 });
      await mockSettings(page);
      const longRepo = {
        ...REPO,
        name: "a-very-long-repository-name",
        repo_path: "acme/a-very-long-repository-name",
        private: true,
      };
      const title = "Improve cache refresh across repositories and background tasks";
      await mockActivity(page, [
        {
          ...itemEvent({
            id: "evt-narrow",
            number: 1200,
            type: "comment",
            author: "author-with-a-very-long-username",
            authorName: "Author Long",
            itemAuthor: "author-with-a-very-long-username",
            createdAt: "2026-04-27T12:00:00Z",
            title,
          }),
          repo_name: longRepo.name,
          repo: longRepo,
        },
        branchCommit({
          id: "cmt-narrow",
          author: "carol",
          authorName: "Carol Committer",
          createdAt: "2026-04-27T11:00:00Z",
          bodyPreview: "Refresh cache warmer",
          sha: "abcdef0123456789abcdef0123456789abcdef01",
        }),
      ]);
      await page.addInitScript(
        ({ w, g }) => {
          localStorage.setItem("kenn-forge:groupingMode", g);
          localStorage.setItem("kenn-forge-activity-pane-width", String(w));
        },
        { w: width, g: grouping },
      );
      await page.goto("/?view=threaded");

      const row = page.locator(".item-row:not(.branch-activity-row)").first();
      await row.click();
      const view = page.locator(".threaded-view");
      await expect.poll(async () => Math.round((await view.boundingBox())!.width)).toBe(width);
      await page.evaluate(() => document.fonts.ready);

      await expect(page.locator(".item-table-headers")).toBeHidden();
      expect(await view.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);

      const titleBox = (await row.locator(".cell--title").boundingBox())!;
      const itemTitleBox = (await row.locator(".item-title").boundingBox())!;
      const caretBox = (await row.locator(".cell--caret").boundingBox())!;
      const timeBox = (await row.locator(".cell--time").boundingBox())!;
      const typeBox = (await row.locator(".cell--type").boundingBox())!;
      const authorBox = (await row.locator(".cell--author").boundingBox())!;
      const linkBox = (await row.locator(".cell--link").boundingBox())!;

      // Line 1: caret, title, and time sit on one horizontal line with a readable title.
      expect(itemTitleBox.width).toBeGreaterThanOrEqual(100);
      expect(titleBox.height).toBeLessThanOrEqual(24);
      const line1Mid = titleBox.y + titleBox.height / 2;
      expect(caretBox.y).toBeLessThan(line1Mid);
      expect(caretBox.y + caretBox.height).toBeGreaterThan(line1Mid);
      expect(timeBox.y).toBeLessThan(line1Mid);
      expect(timeBox.y + timeBox.height).toBeGreaterThan(line1Mid);
      expect(titleBox.x).toBeGreaterThanOrEqual(caretBox.x + caretBox.width + 4);
      expect(timeBox.x).toBeGreaterThanOrEqual(titleBox.x + titleBox.width + 4);
      expect(timeBox.x + timeBox.width).toBeLessThanOrEqual(width);

      // Line 2: type, optional repo, author, and link sit below line 1 without colliding.
      expect(typeBox.y).toBeGreaterThanOrEqual(titleBox.y + titleBox.height);
      const line2Mid = typeBox.y + typeBox.height / 2;
      for (const [name, box] of [
        ["author", authorBox],
        ["link", linkBox],
      ] as const) {
        expect(box.width, name).toBeGreaterThan(0);
        expect(box.y, name).toBeLessThan(line2Mid);
        expect(box.y + box.height, name).toBeGreaterThan(line2Mid);
        expect(box.x + box.width, name).toBeLessThanOrEqual(width);
      }
      if (grouping === "flat") {
        const repoBox = (await row.locator(".cell--repo").boundingBox())!;
        expect(repoBox.width).toBeGreaterThan(40);
        expect(repoBox.x).toBeGreaterThanOrEqual(typeBox.x + typeBox.width + 4);
        expect(authorBox.x).toBeGreaterThanOrEqual(repoBox.x + repoBox.width + 4);
      } else {
        expect(authorBox.x).toBeGreaterThanOrEqual(typeBox.x + typeBox.width + 4);
      }
      expect(linkBox.x).toBeGreaterThanOrEqual(authorBox.x + authorBox.width + 4);

      // Expanding a thread keeps its event row inside the narrow rail too.
      await row.locator(".thread-caret").click();
      const eventRow = page.locator(".event-row").first();
      await expect(eventRow).toBeVisible();
      const eventTimeBox = (await eventRow.locator(".event-time").boundingBox())!;
      expect(eventTimeBox.x + eventTimeBox.width).toBeLessThanOrEqual(width);
    });
  }

  test("at 480px the threaded rail returns to one-line columns and keeps the title visible", async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 900 });
    await mockSettings(page);
    const longRepo = {
      ...REPO,
      name: "a-very-long-repository-name",
      repo_path: "acme/a-very-long-repository-name",
      private: true,
    };
    const title = "Improve cache refresh across repositories and background tasks";
    await mockActivity(page, [
      {
        ...itemEvent({
          id: "evt-480",
          number: 1200,
          type: "new_pr",
          author: "author-with-a-very-long-username",
          authorName: "Author Long",
          itemAuthor: "author-with-a-very-long-username",
          createdAt: "2026-04-27T12:00:00Z",
          title,
        }),
        repo_name: longRepo.name,
        repo: longRepo,
      },
    ]);
    await page.addInitScript(() => {
      localStorage.setItem("kenn-forge:groupingMode", "flat");
      localStorage.setItem("kenn-forge-activity-pane-width", "480");
    });
    await page.goto("/?view=threaded");

    const row = page.locator(".item-row").filter({ hasText: title });
    await row.click();
    const view = page.locator(".threaded-view");
    await expect.poll(async () => Math.round((await view.boundingBox())!.width)).toBe(480);
    await page.evaluate(() => document.fonts.ready);

    await expect(page.locator(".item-table-headers")).toBeVisible();
    expect(await view.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);

    const titleBox = (await row.locator(".cell--title").boundingBox())!;
    const itemTitleBox = (await row.locator(".item-title").boundingBox())!;
    expect(titleBox.width).toBeGreaterThanOrEqual(140);
    expect(titleBox.height).toBeLessThanOrEqual(24);
    expect(itemTitleBox.width).toBeGreaterThanOrEqual(80);
    const titleMid = titleBox.y + titleBox.height / 2;
    for (const cell of [".cell--type", ".cell--repo", ".cell--author", ".cell--time", ".cell--link"]) {
      const box = (await row.locator(cell).boundingBox())!;
      expect(box.y, cell).toBeLessThan(titleMid);
      expect(box.y + box.height, cell).toBeGreaterThan(titleMid);
      expect(box.x + box.width, cell).toBeLessThanOrEqual(480);
    }
  });

  test("long default-branch names truncate so commit titles, grouped counts, and PR numbers stay readable", async ({
    page,
  }) => {
    await page.setViewportSize({ width: 1024, height: 900 });
    await mockSettings(page);
    const longBranch = "release/2026-q4-platform-extended-support-and-backport-integration-branch-name";
    const commitTitle = "Refresh cache warmer before nightly backfill";
    await mockActivity(page, [
      itemEvent({
        id: "evt-pr-12345",
        number: 12345,
        type: "new_pr",
        author: "user-a",
        authorName: "User A",
        createdAt: "2026-04-27T12:10:00Z",
        title: "Keep narrow pull request rows on one line",
      }),
      branchCommit({
        id: "cmt-single",
        author: "user-a",
        authorName: "User A",
        createdAt: "2026-04-27T12:05:00Z",
        bodyPreview: commitTitle,
        sha: "abcdef0123456789abcdef0123456789abcdef01",
        branchName: longBranch,
      }),
      branchCommit({
        id: "cmt-grp-1",
        author: "user-b",
        authorName: "User B",
        createdAt: "2026-04-27T12:03:00Z",
        bodyPreview: "Third grouped commit",
        sha: "1111111111111111111111111111111111111111",
        branchName: longBranch,
      }),
      branchCommit({
        id: "cmt-grp-2",
        author: "user-b",
        authorName: "User B",
        createdAt: "2026-04-27T12:02:00Z",
        bodyPreview: "Second grouped commit",
        sha: "2222222222222222222222222222222222222222",
        branchName: longBranch,
      }),
      branchCommit({
        id: "cmt-grp-3",
        author: "user-b",
        authorName: "User B",
        createdAt: "2026-04-27T12:01:00Z",
        bodyPreview: "First grouped commit",
        sha: "3333333333333333333333333333333333333333",
        branchName: longBranch,
      }),
    ]);

    // 1. Narrow 280px threaded rail.
    await page.addInitScript(() => {
      localStorage.setItem("kenn-forge:groupingMode", "flat");
      localStorage.setItem("kenn-forge-activity-pane-width", "280");
    });
    await page.goto("/?view=threaded&rollup_commits=1");

    const prRow = page.locator(".item-row:not(.branch-activity-row)").first();
    await prRow.click();
    const view = page.locator(".threaded-view");
    await expect.poll(async () => Math.round((await view.boundingBox())!.width)).toBe(280);
    await page.evaluate(() => document.fonts.ready);

    // PR number stays untruncated and its title cell stays one line.
    const prTitleCell = (await prRow.locator(".cell--title").boundingBox())!;
    expect(prTitleCell.height).toBeLessThanOrEqual(24);
    expect(await prRow.locator(".item-ref").evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
    expect((await prRow.locator(".item-title").boundingBox())!.width).toBeGreaterThanOrEqual(80);

    // Single commit row and grouped "3 commits" row both truncate the long branch and leave room for the summary.
    const singleBranchRow = page.locator(".branch-activity-row", { hasText: commitTitle });
    const groupedBranchRow = page.locator(".branch-activity-row", { hasText: "3 commits" });
    for (const [label, branchRow, minTitleWidth, requireUntruncatedTitle] of [
      ["threaded single commit", singleBranchRow, 70, false],
      ["threaded grouped commits", groupedBranchRow, 50, true],
    ] as const) {
      await expect(branchRow, label).toBeVisible();
      const cellBox = (await branchRow.locator(".cell--title").boundingBox())!;
      const refBox = (await branchRow.locator(".item-ref").boundingBox())!;
      const titleBox = (await branchRow.locator(".item-title").boundingBox())!;
      expect(cellBox.height, label).toBeLessThanOrEqual(24);
      expect(refBox.width, label).toBeGreaterThan(0);
      expect(await branchRow.locator(".item-ref").evaluate((el) => el.scrollWidth > el.clientWidth), label).toBe(true);
      expect(titleBox.width, label).toBeGreaterThanOrEqual(minTitleWidth);
      expect(titleBox.x, label).toBeGreaterThanOrEqual(refBox.x + refBox.width + 4);
      expect(titleBox.x + titleBox.width, label).toBeLessThanOrEqual(cellBox.x + cellBox.width + 1);
      if (requireUntruncatedTitle) {
        expect(await branchRow.locator(".item-title").evaluate((el) => el.scrollWidth <= el.clientWidth), label).toBe(
          true,
        );
      }
    }

    // 2. Flat Activity table view with the same long branch name exceeding its title cell.
    await page.goto("/?view=flat&rollup_commits=1");
    await page.evaluate(() => document.fonts.ready);

    const flatSingleRow = page.locator(".activity-row", { hasText: commitTitle });
    const flatGroupedRow = page.locator(".activity-row.collapsed-row", { hasText: "3 commits" });
    for (const [label, flatRow, minTitleWidth] of [
      ["flat single commit", flatSingleRow, 80],
      ["flat grouped commits", flatGroupedRow, 50],
    ] as const) {
      await expect(flatRow, label).toBeVisible();
      const cellBox = (await flatRow.locator(".cell--title").boundingBox())!;
      const refBox = (await flatRow.locator(".item-ref").boundingBox())!;
      const titleBox = (await flatRow.locator(".item-title").boundingBox())!;
      expect(cellBox.height, label).toBeLessThanOrEqual(24);
      expect(await flatRow.locator(".item-ref").evaluate((el) => el.scrollWidth > el.clientWidth), label).toBe(true);
      expect(titleBox.width, label).toBeGreaterThanOrEqual(minTitleWidth);
      expect(titleBox.x + titleBox.width, label).toBeLessThanOrEqual(cellBox.x + cellBox.width + 1);
    }
  });

  test("dragging the rail restyles the rail, not every row in it", async ({ page, browser, browserName }) => {
    // Chromium's trace counts the elements each style pass touches.
    test.skip(browserName !== "chromium", "style recalculation counts come from Chromium tracing");
    await page.setViewportSize({ width: 1440, height: 900 });
    await mockSettings(page);
    const rows = 40;
    await mockActivity(
      page,
      Array.from({ length: rows }, (_, index) =>
        itemEvent({
          id: `evt-${index}`,
          number: 1000 + index,
          type: "new_pr",
          author: "user-a",
          authorName: "User A",
          createdAt: `2026-04-27T12:${String(index).padStart(2, "0")}:00Z`,
          title: `Pull request number ${index}`,
        }),
      ),
    );
    await page.addInitScript(() => localStorage.setItem("kenn-forge:groupingMode", "flat"));
    await page.goto("/?view=threaded");
    await page.locator(".item-row").first().click();
    const handle = page.getByRole("separator", { name: "Resize Activity rail" });
    await expect(handle).toBeVisible();
    await expect(page.locator(".item-row")).toHaveCount(rows);

    const box = (await handle.boundingBox())!;
    const x = box.x + box.width / 2;
    const y = box.y + 100;
    await page.mouse.move(x, y);
    await page.mouse.down();
    await browser.startTracing(page, { categories: ["devtools.timeline"] });
    for (let step = 1; step <= 5; step++) {
      await page.mouse.move(x + step * 10, y);
      await page.evaluate(() => new Promise(requestAnimationFrame));
    }
    const trace = JSON.parse((await browser.stopTracing()).toString()) as {
      traceEvents: { name: string; args?: { elementCount?: number } }[];
    };
    await page.mouse.up();

    const restyled = trace.traceEvents
      .filter((event) => event.name === "UpdateLayoutTree")
      .map((event) => event.args?.elementCount ?? 0);
    expect(restyled.length).toBeGreaterThan(0);
    // Each row is several elements, so restyling every row would touch hundreds.
    expect(Math.max(...restyled)).toBeLessThan(rows);
  });

  test("uses the same repo chip color across the PRs table and Activity threaded/flat views", async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 900 });
    await mockSettings(page);
    const repoWithId = { ...REPO, platform_repo_id: 42 };
    const pull = {
      ...mockPullFixture(42),
      Title: "Align repo chip colors",
      repo: { ...mockPullFixture(42).repo, platform_repo_id: 42 },
    };
    await page.route("**/api/v1/pulls**", async (route) => {
      if (new URL(route.request().url()).pathname !== "/api/v1/pulls") return route.fallback();
      await route.fulfill({ json: [pull] });
    });
    await mockActivity(page, [
      {
        ...itemEvent({
          id: "evt-color-pr",
          number: 42,
          type: "comment",
          author: "alice",
          authorName: "Alice",
          createdAt: "2026-04-27T12:00:00Z",
          title: pull.Title,
        }),
        repo: repoWithId,
      },
      {
        ...branchCommit({
          id: "evt-color-branch",
          author: "alice",
          authorName: "Alice",
          createdAt: "2026-04-27T11:55:00Z",
          bodyPreview: "Direct main commit",
          sha: "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678",
        }),
        repo: repoWithId,
      },
    ]);
    await page.addInitScript(() => {
      localStorage.setItem("kenn-forge:pullListLayout", "table");
      localStorage.setItem("kenn-forge:groupingMode", "flat");
      localStorage.setItem("kenn-forge-sidebar-width", "900");
    });

    const readChipColors = async (selector: string) =>
      page
        .locator(selector)
        .first()
        .evaluate((el) => {
          const style = getComputedStyle(el);
          return { color: style.color, backgroundColor: style.backgroundColor };
        });

    await page.goto("/pulls");
    await expect(page.locator(".pull-item--table .repo-chip").first()).toBeVisible();
    const prChip = await readChipColors(".pull-item--table .repo-chip");

    await page.goto("/?view=threaded");
    await expect(page.locator(".item-row:not(.branch-activity-row) .repo-chip").first()).toBeVisible();
    const threadedItemChip = await readChipColors(".item-row:not(.branch-activity-row) .repo-chip");
    const threadedBranchChip = await readChipColors(".branch-activity-row .repo-chip");

    await page.goto("/?view=flat");
    await expect(page.locator(".activity-row .repo-chip").first()).toBeVisible();
    const flatChip = await readChipColors(".activity-row .repo-chip");

    expect(threadedItemChip).toEqual(prChip);
    expect(threadedBranchChip).toEqual(prChip);
    expect(flatChip).toEqual(prChip);
  });

  for (const width of [320, 360]) {
    test(`flat Activity at ${width}px keeps the time and link inside the window`, async ({ page }) => {
      await page.setViewportSize({ width, height: 800 });
      await mockApi(page);
      await mockActivity(page, []);
      await page.addInitScript(() => localStorage.setItem("kenn-forge:groupingMode", "flat"));
      await page.goto("/?desktop=1&view=flat");
      const table = page.locator(".activity-table");
      await expect(table.locator(".cell--time").first()).toBeVisible();
      for (const cell of [".cell--time", ".cell--link"]) {
        const box = (await table.locator(cell).first().boundingBox())!;
        expect(box.x + box.width, cell).toBeLessThanOrEqual(width);
      }
      expect(await table.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
    });
  }
});
