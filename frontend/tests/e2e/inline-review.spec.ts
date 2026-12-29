import { expect, test, type Page, type Route } from "@playwright/test";

import { mockApi } from "./support/mockApi";
import { splitFocusedPane } from "./support/paneCommands";

async function fulfillJson(route: Route, body: unknown, status = 200): Promise<void> {
  await route.fulfill({
    status,
    contentType: "application/json",
    body: JSON.stringify(body),
  });
}

const baseCapabilities = {
  read_repositories: true,
  read_merge_requests: true,
  read_issues: true,
  read_comments: true,
  read_releases: true,
  read_ci: true,
  comment_mutation: true,
  state_mutation: true,
  merge_mutation: true,
  review_mutation: true,
  workflow_approval: true,
  ready_for_review: true,
  draft_mutation: true,
  issue_mutation: true,
  review_draft_mutation: true,
  review_thread_resolution: true,
  read_review_threads: true,
  native_multiline_ranges: true,
  mutation_head_binding: false,
  supported_review_actions: ["comment", "approve", "request_changes"],
};

function pullDetail(
  reviewThreadResolved = false,
  capabilities = baseCapabilities,
  provider = "github",
  platformHost = "github.com",
  operations?: Record<string, unknown>,
  events?: Array<Record<string, unknown>>,
) {
  return {
    merge_request: {
      ID: 1,
      RepoID: 1,
      GitHubID: 101,
      Number: 42,
      URL: "https://github.com/acme/widgets/pull/42",
      Title: "Add browser regression coverage",
      Author: "marius",
      State: "open",
      IsDraft: false,
      Body: "Adds Playwright smoke tests.",
      HeadBranch: "feature/playwright",
      BaseBranch: "main",
      Additions: 2,
      Deletions: 0,
      CommentCount: 1,
      ReviewDecision: "",
      CIStatus: "success",
      CIChecksJSON: "[]",
      CreatedAt: "2026-03-29T14:00:00Z",
      UpdatedAt: "2026-03-30T14:00:00Z",
      LastActivityAt: "2026-03-30T14:00:00Z",
      MergedAt: null,
      ClosedAt: null,
      Starred: false,
      DetailFetchedAt: "2026-03-30T14:00:00Z",
    },
    events: events ?? [
      {
        ID: 51,
        MergeRequestID: 1,
        PlatformID: null,
        PlatformExternalID: "thread-1",
        EventType: "review_comment",
        Author: "ada",
        Summary: "",
        Body: "Existing inline comment",
        MetadataJSON: "",
        CreatedAt: "2026-03-30T14:00:00Z",
        DedupeKey: "review-thread-1",
        ThreadID: null,
        Resolvable: false,
        Resolved: reviewThreadResolved,
        diff_thread: {
          id: "1",
          provider_comment_id: "thread-1",
          path: "src/main.ts",
          side: "right",
          line: 2,
          new_line: 2,
          line_type: "add",
          diff_head_sha: "diff-head",
          body: "Existing inline comment",
          author_login: "ada",
          resolved: reviewThreadResolved,
          can_resolve: true,
          created_at: "2026-03-30T14:00:00Z",
          updated_at: "2026-03-30T14:00:00Z",
        },
      },
    ],
    repo: {
      provider,
      platform_host: platformHost,
      repo_path: "acme/widgets",
      owner: "acme",
      name: "widgets",
      capabilities,
      ...(operations !== undefined && { operations }),
    },
    repo_owner: "acme",
    repo_name: "widgets",
    platform_host: platformHost,
    platform_head_sha: "diff-head",
    reviewed_head_sha: "diff-head",
    platform_base_sha: "base",
    diff_head_sha: "diff-head",
    merge_base_sha: "merge-base",
    workflow_approval: { checked: true, required: false, count: 0 },
    warnings: [],
    detail_loaded: true,
    detail_fetched_at: "2026-03-30T14:00:00Z",
    worktree_links: [],
  };
}

function pullListItem(capabilities = baseCapabilities, provider = "github", platformHost = "github.com") {
  return {
    ID: 1,
    RepoID: 1,
    GitHubID: 101,
    Number: 42,
    URL: "https://github.com/acme/widgets/pull/42",
    Title: "Add browser regression coverage",
    Author: "marius",
    State: "open",
    IsDraft: false,
    Body: "Adds Playwright smoke tests.",
    HeadBranch: "feature/playwright",
    BaseBranch: "main",
    Additions: 2,
    Deletions: 0,
    CommentCount: 1,
    ReviewDecision: "",
    CIStatus: "success",
    CIChecksJSON: "[]",
    CreatedAt: "2026-03-29T14:00:00Z",
    UpdatedAt: "2026-03-30T14:00:00Z",
    LastActivityAt: "2026-03-30T14:00:00Z",
    MergedAt: null,
    ClosedAt: null,
    Starred: false,
    repo_owner: "acme",
    repo_name: "widgets",
    platform_host: platformHost,
    worktree_links: [],
    detail_loaded: true,
    repo: {
      provider,
      platform_host: platformHost,
      repo_path: "acme/widgets",
      owner: "acme",
      name: "widgets",
      capabilities,
    },
  };
}

const diffResponse = {
  stale: false,
  whitespace_only_count: 0,
  files: [
    {
      path: "src/main.ts",
      old_path: "src/main.ts",
      status: "modified",
      additions: 2,
      deletions: 0,
      is_binary: false,
      hunks: [
        {
          old_start: 1,
          old_count: 1,
          new_start: 1,
          new_count: 2,
          section: "",
          lines: [
            {
              type: "context",
              old_num: 1,
              new_num: 1,
              content: "const a = 1;",
            },
            {
              type: "add",
              old_num: null,
              new_num: 2,
              content: "const b = 2;",
            },
          ],
        },
      ],
    },
  ],
};

const splitComposerDiffResponse = {
  stale: false,
  whitespace_only_count: 0,
  files: [
    {
      path: "src/main.ts",
      old_path: "src/main.ts",
      status: "modified",
      additions: 2,
      deletions: 0,
      is_binary: false,
      hunks: [
        {
          old_start: 1,
          old_count: 1,
          new_start: 1,
          new_count: 3,
          section: "",
          lines: [
            {
              type: "context",
              old_num: 1,
              new_num: 1,
              content: "const a = 1;",
            },
            {
              type: "add",
              old_num: null,
              new_num: 2,
              content: "const b = 2;",
            },
            {
              type: "add",
              old_num: null,
              new_num: 3,
              content: "const c = 3;",
            },
          ],
        },
      ],
    },
  ],
};

const trailingAddedFileDiffResponse = {
  stale: false,
  whitespace_only_count: 0,
  files: [
    {
      path: ".github/ISSUE_TEMPLATE/config.yml",
      old_path: ".github/ISSUE_TEMPLATE/config.yml",
      status: "added",
      additions: 4,
      deletions: 0,
      is_binary: false,
      hunks: [
        {
          old_start: 0,
          old_count: 0,
          new_start: 1,
          new_count: 4,
          section: "",
          lines: [
            {
              type: "add",
              old_num: null,
              new_num: 1,
              content: "# Route every new issue through one of the templates above.",
            },
            {
              type: "add",
              old_num: null,
              new_num: 2,
              content: "# Discussions is enabled for this repo, add a contact_links entry pointing",
            },
            {
              type: "add",
              old_num: null,
              new_num: 3,
              content: '# usage/"how do I" questions there instead of the issue tracker.',
            },
            {
              type: "add",
              old_num: null,
              new_num: 4,
              content: "blank_issues_enabled: false",
            },
          ],
        },
      ],
    },
    {
      path: ".github/ISSUE_TEMPLATE/feature_request.yml",
      old_path: ".github/ISSUE_TEMPLATE/feature_request.yml",
      status: "added",
      additions: 2,
      deletions: 0,
      is_binary: false,
      hunks: [
        {
          old_start: 0,
          old_count: 0,
          new_start: 1,
          new_count: 2,
          section: "",
          lines: [
            {
              type: "add",
              old_num: null,
              new_num: 1,
              content: "name: Feature request",
            },
            {
              type: "add",
              old_num: null,
              new_num: 2,
              content: "description: Suggest a new feature or improvement",
            },
          ],
        },
      ],
    },
  ],
};

const multiHunkDiffResponse = {
  stale: false,
  whitespace_only_count: 0,
  files: [
    {
      path: "src/main.ts",
      old_path: "src/main.ts",
      status: "modified",
      additions: 2,
      deletions: 0,
      is_binary: false,
      hunks: [
        {
          old_start: 1,
          old_count: 1,
          new_start: 1,
          new_count: 1,
          section: "",
          lines: [
            {
              type: "add",
              old_num: null,
              new_num: 1,
              content: "const first = 1;",
            },
          ],
        },
        {
          old_start: 20,
          old_count: 1,
          new_start: 20,
          new_count: 1,
          section: "",
          lines: [
            {
              type: "add",
              old_num: null,
              new_num: 20,
              content: "const second = 2;",
            },
          ],
        },
      ],
    },
  ],
};

const longLineDiffResponse = {
  stale: false,
  whitespace_only_count: 0,
  files: [
    {
      path: "internal/github/client.go",
      old_path: "internal/github/client.go",
      status: "modified",
      additions: 1,
      deletions: 0,
      is_binary: false,
      hunks: [
        {
          old_start: 1140,
          old_count: 1,
          new_start: 1140,
          new_count: 2,
          section: "",
          lines: [
            {
              type: "context",
              old_num: 1140,
              new_num: 1140,
              content:
                "func (c *liveClient) CreateReviewWithComments(ctx context.Context, owner, repo string, number int, event string, body string) (*gh.PullRequestReview, error) {",
            },
            {
              type: "add",
              old_num: null,
              new_num: 1141,
              content:
                "\treturn c.CreateReviewWithComments(ctx, owner, repo, number, event, body, comments, pullRequestReviewOptions, requestOptions, validationOptions)",
            },
          ],
        },
      ],
    },
  ],
};

function scrollingDiffResponse() {
  return {
    stale: false,
    whitespace_only_count: 0,
    files: Array.from({ length: 16 }, (_, fileIndex) => ({
      path: `src/file-${fileIndex}.ts`,
      old_path: `src/file-${fileIndex}.ts`,
      status: "modified",
      additions: 40,
      deletions: 0,
      is_binary: false,
      hunks: [
        {
          old_start: 1,
          old_count: 1,
          new_start: 1,
          new_count: 41,
          section: "",
          lines: [
            {
              type: "context",
              old_num: 1,
              new_num: 1,
              content: `const file${fileIndex} = true;`,
            },
            ...Array.from({ length: 40 }, (_, lineIndex) => ({
              type: "add",
              old_num: null,
              new_num: lineIndex + 2,
              content: `const value${fileIndex}_${lineIndex} = ${lineIndex};`,
            })),
          ],
        },
      ],
    })),
  };
}

type MockInlineReviewOptions = {
  detailEvents?: Array<Record<string, unknown>>;
  publishStatus?: "published" | "partially_published";
  detailBody?: string;
  detailFetchedAtSequence?: string[];
  initialDraftComments?: Array<Record<string, unknown>>;
  remainingDraftComments?: Array<Record<string, unknown>>;
  operations?: Record<string, unknown>;
};

function diffLine(page: Page, line: number) {
  return page.locator(`.diff-area [data-diff-path="src/main.ts"][data-diff-new-line="${line}"][data-line]`);
}

async function mockInlineReviewAPI(
  page: Page,
  capabilities = baseCapabilities,
  provider = "github",
  platformHost = "github.com",
  filesResponse: typeof diffResponse = diffResponse,
  onCreateDraft?: (body: { body: string; range: Record<string, unknown> }) => void,
  options: MockInlineReviewOptions = {},
): Promise<void> {
  let draftComments: Array<Record<string, unknown>> = [...(options.initialDraftComments ?? [])];
  let detailRequestCount = 0;
  let reviewThreadResolved = false;
  const path = `/api/v1/pulls/${provider}/acme/widgets/42`;

  await page.route("**/api/v1/pulls", async (route) => {
    await fulfillJson(route, [pullListItem(capabilities, provider, platformHost)]);
  });
  await page.route(`**${path}`, async (route) => {
    if (route.request().method() !== "GET") {
      await route.fallback();
      return;
    }
    const detail = pullDetail(
      reviewThreadResolved,
      capabilities,
      provider,
      platformHost,
      options.operations,
      options.detailEvents,
    );
    if (options.detailBody !== undefined) {
      detail.merge_request.Body = options.detailBody;
    }
    const fetchedAt =
      options.detailFetchedAtSequence?.[Math.min(detailRequestCount, options.detailFetchedAtSequence.length - 1)];
    detailRequestCount += 1;
    if (fetchedAt !== undefined) {
      detail.detail_fetched_at = fetchedAt;
      detail.merge_request.DetailFetchedAt = fetchedAt;
    }
    await fulfillJson(route, detail);
  });
  await page.route(`**${path}/files`, async (route) => {
    await fulfillJson(route, filesResponse);
  });
  await page.route(`**${path}/diff`, async (route) => {
    await fulfillJson(route, filesResponse);
  });
  await page.route(`**${path}/review-draft`, async (route) => {
    if (route.request().method() === "DELETE") {
      draftComments = [];
      await fulfillJson(route, { status: "ok" });
      return;
    }
    await fulfillJson(route, {
      draft_id: draftComments.length > 0 ? "1" : undefined,
      comments: draftComments,
      supported_actions: capabilities.supported_review_actions,
      native_multiline_ranges: capabilities.native_multiline_ranges,
    });
  });
  await page.route(`**${path}/review-draft/comments`, async (route) => {
    const body = JSON.parse(route.request().postData() ?? "{}") as {
      body: string;
      range: Record<string, unknown>;
    };
    onCreateDraft?.(body);
    draftComments = [
      {
        id: "1",
        body: body.body,
        path: body.range.path,
        side: body.range.side,
        line: body.range.line,
        new_line: body.range.new_line,
        old_line: body.range.old_line,
        start_line: body.range.start_line,
        start_side: body.range.start_side,
        line_type: body.range.line_type,
        diff_head_sha: body.range.diff_head_sha,
        created_at: "2026-03-30T14:01:00Z",
        updated_at: "2026-03-30T14:01:00Z",
      },
    ];
    await fulfillJson(route, draftComments[0], 201);
  });
  await page.route(`**${path}/review-draft/comments/*`, async (route) => {
    const request = route.request();
    const commentID = new URL(request.url()).pathname.split("/").pop();
    if (request.method() === "PATCH") {
      const body = JSON.parse(request.postData() ?? "{}") as {
        body: string;
        range: Record<string, unknown>;
      };
      const updated = {
        id: commentID,
        body: body.body,
        path: body.range.path,
        side: body.range.side,
        line: body.range.line,
        new_line: body.range.new_line,
        old_line: body.range.old_line,
        start_line: body.range.start_line,
        start_side: body.range.start_side,
        line_type: body.range.line_type,
        diff_head_sha: body.range.diff_head_sha,
        created_at: "2026-03-30T14:01:00Z",
        updated_at: "2026-03-30T14:03:00Z",
      };
      draftComments = draftComments.map((comment) => (comment.id === commentID ? updated : comment));
      await fulfillJson(route, updated);
      return;
    }
    if (request.method() === "DELETE") {
      draftComments = draftComments.filter((comment) => comment.id !== commentID);
      await fulfillJson(route, { status: "ok" });
      return;
    }
    await route.fallback();
  });
  await page.route(`**${path}/review-draft/publish`, async (route) => {
    draftComments = options.remainingDraftComments ?? [];
    await fulfillJson(route, {
      status: options.publishStatus ?? "published",
    });
  });
  await page.route(`**${path}/review-threads/1/resolve`, async (route) => {
    reviewThreadResolved = true;
    await fulfillJson(route, { status: "ok" });
  });
}

async function firstDiffGutterRight(page: Page): Promise<number> {
  return page
    .locator(".diff-area .kit-pierre-diff__container")
    .first()
    .evaluate((host) => {
      const gutter = host.shadowRoot?.querySelector("[data-gutter]");
      if (!(gutter instanceof HTMLElement)) {
        throw new Error("diff gutter not found");
      }
      return gutter.getBoundingClientRect().right;
    });
}

function reviewLineControl(page: Page, line: number, side: "new" | "old" = "new") {
  return page.locator(".diff-area").getByRole("button", {
    name: `Select ${side} line ${line} for review`,
  });
}

async function selectReviewLine(page: Page, line: number, side: "new" | "old" = "new", extend = false): Promise<void> {
  const control = reviewLineControl(page, line, side);
  await expect(control).toBeVisible();
  // A re-render can replace the focused line before Enter reaches it.
  await expect
    .poll(async () => {
      await control.press(extend ? "Shift+Enter" : "Enter");
      return control.evaluate((target) =>
        target.closest("[data-column-number]")?.hasAttribute("data-kit-diff-active-range-line"),
      );
    })
    .toBe(true);
}

async function openSelectedReviewRange(page: Page): Promise<void> {
  const utility = page.locator(".diff-area").getByRole("button", {
    name: "Add comment to selected lines",
  });
  await expect(utility).toBeVisible();
  await utility.click();
}

async function openReviewComposer(page: Page, line: number, side: "new" | "old" = "new"): Promise<void> {
  await selectReviewLine(page, line, side);
  await openSelectedReviewRange(page);
}

async function fillReviewComposer(page: Page, body: string): Promise<void> {
  const composer = page.getByPlaceholder("Leave a comment");
  // Click waits for stable layout while Pierre finishes slotting the composer.
  await composer.click();
  await composer.fill(body);
  await expect(composer).toHaveValue(body);
}

test.beforeEach(async ({ page }) => {
  await mockApi(page);
});

test("unavailable operations disable inline review authoring and thread replies", async ({ page }) => {
  // A GitHub App split host with no user write credential reports
  // review_draft and reply_review_thread unavailable; the Files tab
  // must not offer inline review authoring or thread replies that
  // would fail at publish/reply time.
  const unavailableOp = {
    available: false,
    code: "missing_write_credential",
    unavailable_reason: "No user credential for writes on github.com",
  };
  const replyCalls: string[] = [];
  page.on("request", (request) => {
    if (request.method() === "GET") return;
    const path = new URL(request.url()).pathname;
    if (/\/reply$/.test(path) || path.includes("/discussions/")) {
      replyCalls.push(`${request.method()} ${path}`);
    }
  });
  await mockInlineReviewAPI(page, baseCapabilities, "github", "github.com", diffResponse, undefined, {
    operations: { review_draft: unavailableOp, reply_review_thread: unavailableOp },
  });

  await page.goto("/pulls/github/acme/widgets/42/files");
  await expect(page.locator(".file-content").first()).toBeVisible();
  await expect(page.getByRole("button", { name: /Select new line .* for review/ })).toHaveCount(0);
  await expect(page.getByPlaceholder("Leave a comment")).toHaveCount(0);
  // The existing review thread renders read-only: no reply composer
  // or reply affordance, and no reply request can fire.
  await expect(page.locator(".inline-review-thread").first()).toBeVisible();
  await expect(page.getByPlaceholder("Reply to thread")).toHaveCount(0);
  await expect(page.getByRole("button", { name: /^Reply/ })).toHaveCount(0);
  expect(replyCalls).toEqual([]);
});

test("a loaded draft becomes unpublishable when review_draft flips unavailable", async ({ page }) => {
  // The riskiest Files-tab path: a draft that is already loaded and
  // publishable must lose its publish affordance when review_draft
  // becomes unavailable while the diff stays mounted. Splitting the
  // conversation pane out keeps it (it polls the detail payload) and
  // the files pane mounted together, so the flip arrives through the
  // real in-app poll without any navigation or reload. The local
  // draft view clearing while gated is the store's designed behavior;
  // the draft itself persists server-side, so flipping back must
  // restore it.
  const rateLimitedReason = "github.com rate-limited";
  const publishCalls: string[] = [];
  page.on("request", (request) => {
    if (request.method() === "GET") return;
    const path = new URL(request.url()).pathname;
    if (path.endsWith("/review-draft/publish")) {
      publishCalls.push(`${request.method()} ${path}`);
    }
  });
  await mockInlineReviewAPI(page, baseCapabilities, "github", "github.com", diffResponse, undefined, {
    initialDraftComments: [
      {
        id: "draft-1",
        body: "needs a test",
        path: "internal/server/server.go",
        side: "right",
        line: 1,
        new_line: 1,
        line_type: "add",
        diff_head_sha: "diff-head",
        created_at: "2026-03-30T14:01:00Z",
        updated_at: "2026-03-30T14:01:00Z",
      },
    ],
  });
  // Override the detail route (last registered wins) so the test can
  // flip review_draft availability between detail polls.
  let reviewDraftOp: Record<string, unknown> | undefined;
  let detailGets = 0;
  await page.route("**/api/v1/pulls/github/acme/widgets/42", async (route) => {
    if (route.request().method() !== "GET") {
      await route.fallback();
      return;
    }
    detailGets += 1;
    const operations = reviewDraftOp !== undefined ? { review_draft: reviewDraftOp } : undefined;
    await fulfillJson(route, pullDetail(false, baseCapabilities, "github", "github.com", operations));
  });

  await page.clock.install();
  await page.setViewportSize({ width: 2200, height: 1000 });
  await page.goto("/pulls/github/acme/widgets/42");
  await splitFocusedPane(page, "right");
  await expect(page.getByText("1 draft comment")).toBeVisible();
  await expect(page.getByRole("button", { name: "Publish review" })).toBeVisible();

  // Flip off: the next detail poll delivers the exhausted budget and
  // the mounted diff swaps the publishable tray for the reason.
  reviewDraftOp = {
    available: false,
    code: "rate_limited",
    unavailable_reason: rateLimitedReason,
    retry_at: "2026-03-30T14:35:00Z",
  };
  let getsBefore = detailGets;
  await page.clock.fastForward(61_000);
  await expect.poll(() => detailGets).toBeGreaterThan(getsBefore);
  await expect(page.getByRole("button", { name: "Publish review" })).toHaveCount(0);
  await expect(page.locator(".review-warning")).toContainText(/github\.com rate-limited; retry at \d{2}:\d{2}/);

  // Flip back: the server-side draft survived the gated window and
  // the view restores it, publishable again.
  reviewDraftOp = undefined;
  getsBefore = detailGets;
  await page.clock.fastForward(61_000);
  await expect.poll(() => detailGets).toBeGreaterThan(getsBefore);
  await expect(page.getByText("1 draft comment")).toBeVisible();
  await expect(page.getByRole("button", { name: "Publish review" })).toBeVisible();
  expect(publishCalls).toEqual([]);
});

test("adds and publishes an inline draft review comment", async ({ page }) => {
  await mockInlineReviewAPI(page);

  await page.goto("/pulls/github/acme/widgets/42");
  await page.getByRole("tab", { name: "Files changed" }).click();
  await openReviewComposer(page, 2);
  const composer = page.getByPlaceholder("Leave a comment");
  await fillReviewComposer(page, "Please cover this line.");
  await expect(composer).toHaveValue("Please cover this line.");
  const addCommentButton = page.getByRole("button", { name: "Add comment", exact: true });
  await expect(addCommentButton).toBeEnabled();
  await addCommentButton.click();

  await expect(page.getByText("1 draft comment")).toBeVisible();
  await expect(page.locator(".inline-draft-comment")).toContainText("Please cover this line.");
  await expect(page.getByRole("button", { name: "Show full comment" })).toHaveCount(0);
  await page.getByRole("button", { name: "Publish review" }).click();
  await expect(page.getByText("1 draft comment")).toBeHidden();
});

test("edits an existing inline draft review comment before publishing", async ({ page }) => {
  await mockInlineReviewAPI(page, baseCapabilities, "github", "github.com", diffResponse, undefined, {
    initialDraftComments: [
      {
        id: "draft-1",
        body: "Please cover this line.",
        path: "src/main.ts",
        side: "right",
        line: 2,
        new_line: 2,
        line_type: "add",
        diff_head_sha: "diff-head",
        created_at: "2026-03-30T14:01:00Z",
        updated_at: "2026-03-30T14:01:00Z",
      },
    ],
  });

  await page.goto("/pulls/github/acme/widgets/42/files");
  const inlineDraft = page.locator(".inline-draft-comment");
  await expect(inlineDraft).toContainText("Please cover this line.");

  await page.getByRole("button", { name: "Edit draft comment" }).first().click();
  const editor = page.getByLabel("Draft comment body").first();
  await expect(editor).toHaveValue("Please cover this line.");
  await editor.fill("Please cover this line and the nearby branch.");

  const patchRequest = page.waitForRequest((request) => {
    const path = new URL(request.url()).pathname;
    return request.method() === "PATCH" && path.endsWith("/review-draft/comments/draft-1");
  });
  await page.getByRole("button", { name: "Save draft comment" }).first().click();
  expect((await patchRequest).postDataJSON()).toMatchObject({
    body: "Please cover this line and the nearby branch.",
    range: {
      path: "src/main.ts",
      side: "right",
      line: 2,
      line_type: "add",
      diff_head_sha: "diff-head",
    },
  });

  await expect(inlineDraft).toContainText("Please cover this line and the nearby branch.");
});

test("keeps split-mode inline composers on trailing right-side hunk lines", async ({ page }) => {
  await page.addInitScript(() => {
    localStorage.setItem("diff-view-mode", "split");
  });
  await mockInlineReviewAPI(page, baseCapabilities, "github", "github.com", splitComposerDiffResponse, undefined, {
    detailEvents: [],
  });

  await page.goto("/pulls/github/acme/widgets/42/files");
  async function assertRightSideComposer(line: number): Promise<void> {
    const control = reviewLineControl(page, line);
    await expect(control).toBeVisible();
    await expect(
      page
        .locator(".kit-pierre-diff__container")
        .first()
        .evaluate((host, lineNumber) => {
          const root = host.shadowRoot;
          const control = Array.from(root?.querySelectorAll<HTMLElement>("[data-kit-diff-line-number]") ?? []).find(
            (candidate) => candidate.getAttribute("aria-label") === `Select new line ${lineNumber} for review`,
          );
          return control ? pierreCodeSide(root, control) : null;

          function pierreCodeSide(
            root: ShadowRoot | null | undefined,
            element: Element,
          ): "deletions" | "additions" | null {
            const code = Array.from(root?.querySelectorAll<HTMLElement>("code") ?? []).find((candidate) =>
              candidate.contains(element),
            );
            const pre = code?.parentElement;
            if (!code || !pre) return null;
            if (code.hasAttribute("data-additions")) return "additions";
            if (code.hasAttribute("data-deletions")) return "deletions";
            const index = Array.from(pre.children)
              .filter((child) => child.tagName.toLowerCase() === "code")
              .indexOf(code);
            if (index === 0) return "deletions";
            if (index === 1) return "additions";
            return null;
          }
        }, line),
    ).resolves.toBe("additions");

    await openReviewComposer(page, line);
    await expect(page.getByPlaceholder("Leave a comment")).toBeVisible();
    const diff = page.locator(".kit-pierre-diff__container").first();
    const composerSide = () =>
      diff.evaluate((host, lineNumber) => {
        const root = host.shadowRoot;
        const slot = root?.querySelector(`slot[name="annotation-additions-${lineNumber}"]`);
        return slot ? pierreCodeSide(root, slot) : null;

        function pierreCodeSide(
          root: ShadowRoot | null | undefined,
          element: Element,
        ): "deletions" | "additions" | null {
          const code = Array.from(root?.querySelectorAll<HTMLElement>("code") ?? []).find((candidate) =>
            candidate.contains(element),
          );
          const pre = code?.parentElement;
          if (!code || !pre) return null;
          if (code.hasAttribute("data-additions")) return "additions";
          if (code.hasAttribute("data-deletions")) return "deletions";
          const index = Array.from(pre.children)
            .filter((child) => child.tagName.toLowerCase() === "code")
            .indexOf(code);
          if (index === 0) return "deletions";
          if (index === 1) return "additions";
          return null;
        }
      }, line);
    await expect.poll(composerSide).toBe("additions");
    await page.getByRole("button", { name: "Cancel" }).click();
    await expect(page.getByPlaceholder("Leave a comment")).toHaveCount(0);
  }

  await assertRightSideComposer(2);
  await assertRightSideComposer(3);
});

test("keeps final added-file line visible when opening an inline composer", async ({ page }) => {
  await mockInlineReviewAPI(page, baseCapabilities, "github", "github.com", trailingAddedFileDiffResponse, undefined, {
    detailEvents: [],
  });

  await page.goto("/pulls/github/acme/widgets/42/files");
  await expect(page.getByText("blank_issues_enabled: false")).toBeVisible();

  async function assertComposerLayout(lineNumber: number, lineText: string, followingText?: string): Promise<void> {
    await openReviewComposer(page, lineNumber);
    await expect(page.getByPlaceholder("Leave a comment")).toBeVisible();
    await expect(page.getByText(lineText)).toBeVisible();

    const diff = page.locator(".kit-pierre-diff__container").first();
    const readLayout = () =>
      diff.evaluate(
        (host, { lineNumber, lineText, followingText }) => {
          const root = host.shadowRoot;
          const line = Array.from(
            root?.querySelectorAll<HTMLElement>(`[data-diff-new-line="${lineNumber}"]`) ?? [],
          ).find((node) => node.textContent?.includes(lineText));
          const following = followingText
            ? Array.from(root?.querySelectorAll<HTMLElement>("[data-diff-new-line]") ?? []).find((node) =>
                node.textContent?.includes(followingText),
              )
            : host.closest(".diff-file")?.nextElementSibling?.querySelector(".file-header");
          const slot = root?.querySelector<HTMLSlotElement>(`slot[name="annotation-additions-${lineNumber}"]`);
          const composer = host.querySelector<HTMLElement>(".inline-composer");
          if (!line || !slot || !composer || !(following instanceof HTMLElement)) return null;
          const lineRect = line.getBoundingClientRect();
          const composerRect = composer.getBoundingClientRect();
          const followingRect = following.getBoundingClientRect();
          return {
            assignedCount: slot.assignedElements({ flatten: true }).length,
            composerBottom: Math.round(composerRect.bottom),
            composerTop: Math.round(composerRect.top),
            followingTop: Math.round(followingRect.top),
            lineBottom: Math.round(lineRect.bottom),
            slotInsideLine: slot.closest(`[data-diff-new-line="${lineNumber}"]`) !== null,
          };
        },
        { lineNumber, lineText, followingText },
      );
    await expect
      .poll(async () => {
        const layout = await readLayout();
        if (layout === null) return null;
        return {
          assigned: layout.assignedCount > 0,
          composerAfterLine: layout.composerTop >= layout.lineBottom,
          followingAfterComposer: layout.followingTop >= layout.composerBottom,
          slotInsideLine: layout.slotInsideLine,
        };
      })
      .toEqual({
        assigned: true,
        composerAfterLine: true,
        followingAfterComposer: true,
        slotInsideLine: false,
      });
    await page.getByRole("button", { name: "Cancel" }).click();
    await expect(page.getByPlaceholder("Leave a comment")).toHaveCount(0);
  }

  await assertComposerLayout(
    3,
    '# usage/"how do I" questions there instead of the issue tracker.',
    "blank_issues_enabled: false",
  );
  await assertComposerLayout(4, "blank_issues_enabled: false");
});

test("shows a visible composer focus indicator without focus flicker", async ({ page }) => {
  await mockInlineReviewAPI(page);

  await page.goto("/pulls/github/acme/widgets/42");
  await page.getByRole("tab", { name: "Files changed" }).click();

  // Regression guard for issues #445/#446: the composer textarea must never
  // visibly blur while open (focusout count stays zero) and must end up
  // focused without any extra interaction. Firefox silently annuls focus
  // (no focusout) whenever the diff re-render momentarily unslots the
  // composer, and PierreFileDiff restores it on the following slotchange, so
  // the focusin count is browser-dependent; a runaway retry loop would still
  // blow past the small bound asserted below. Count transitions from before
  // the composer exists.
  await page.evaluate(() => {
    const counts = { focusin: 0, focusout: 0 };
    const win = window as typeof window & { __composerFocusCounts?: typeof counts };
    win.__composerFocusCounts = counts;
    const isComposerTextarea = (target: EventTarget | null): boolean =>
      target instanceof HTMLTextAreaElement && target.closest(".inline-composer") !== null;
    document.addEventListener(
      "focusin",
      (event) => {
        if (isComposerTextarea(event.target)) counts.focusin += 1;
      },
      true,
    );
    document.addEventListener(
      "focusout",
      (event) => {
        if (isComposerTextarea(event.target)) counts.focusout += 1;
      },
      true,
    );
  });

  await openReviewComposer(page, 2);
  const composer = page.getByPlaceholder("Leave a comment");
  await expect(composer).toBeVisible();

  // The composer must be focused without clicking it — this is the actual
  // issue #446 outcome and what the Firefox focus-annulment regression broke.
  await expect(composer).toBeFocused();

  // Let the windows previous retrying implementations used (animation frames
  // plus a 50ms timer) elapse before reading the transition counts.
  await page.waitForTimeout(250);
  const counts = await page.evaluate(
    () =>
      (window as typeof window & { __composerFocusCounts?: { focusin: number; focusout: number } })
        .__composerFocusCounts,
  );
  expect(counts?.focusout).toBe(0);
  expect(counts?.focusin).toBeGreaterThanOrEqual(1);
  expect(counts?.focusin).toBeLessThanOrEqual(3);

  // The textarea must still be focused after the re-render windows above and
  // must show a visible focus ring.
  await expect(composer).toBeFocused();
  const focusedShadow = await composer.evaluate((element) => getComputedStyle(element).boxShadow);
  expect(focusedShadow).not.toBe("none");

  // The ring is focus-driven, not always-on chrome.
  await composer.evaluate((element) => (element as HTMLTextAreaElement).blur());
  const blurredShadow = await composer.evaluate((element) => getComputedStyle(element).boxShadow);
  expect(blurredShadow).toBe("none");
});

test("keeps the draft review footer readable for long comments", async ({ page }) => {
  await page.setViewportSize({ width: 1000, height: 720 });
  const longDraftBody = [
    "so i'd recommend we use huma for this similar to what we do in kenn-forge,",
    "that generally means we can generate a nice typed client which makes more of the frontend safer",
  ].join(" ");
  await mockInlineReviewAPI(page, baseCapabilities, "github", "github.com", diffResponse, undefined, {
    initialDraftComments: [
      {
        id: "draft-1",
        body: longDraftBody,
        path: "internal/server/server.go",
        side: "right",
        line: 1,
        new_line: 1,
        line_type: "add",
        diff_head_sha: "diff-head",
        created_at: "2026-03-30T14:01:00Z",
        updated_at: "2026-03-30T14:01:00Z",
      },
    ],
  });

  await page.goto("/pulls/github/acme/widgets/42/files");
  await expect(page.getByText("1 draft comment")).toBeVisible();

  const draftList = page.locator(".draft-list");
  const draftBody = page.locator(".draft-body").first();
  await expect(draftBody).toContainText("so i'd recommend");
  await expect(page.getByRole("button", { name: "Show full comment" })).toBeVisible();

  await expect
    .poll(async () => draftList.evaluate((element) => element.scrollWidth <= element.clientWidth + 1))
    .toBe(true);
  await expect
    .poll(async () => draftBody.evaluate((element) => getComputedStyle(element).whiteSpace))
    .not.toBe("nowrap");
  const bodyBox = await draftBody.boundingBox();
  expect(bodyBox).not.toBeNull();
  expect(bodyBox!.height).toBeGreaterThan(24);

  await page.getByRole("button", { name: "Show full comment" }).click();
  await expect(page.getByRole("button", { name: "Show less" })).toBeVisible();
  const expandedBodyBox = await draftBody.boundingBox();
  expect(expandedBodyBox).not.toBeNull();
  expect(expandedBodyBox!.height).toBeGreaterThan(bodyBox!.height);
});

test("keeps inline composer inside the visible diff pane on long lines", async ({ page }) => {
  await page.setViewportSize({ width: 900, height: 720 });
  await page.addInitScript(() => {
    localStorage.setItem("diff-word-wrap", "true");
  });
  await mockInlineReviewAPI(page, baseCapabilities, "github", "github.com", longLineDiffResponse);

  await page.goto("/pulls/github/acme/widgets/42/files");
  await openReviewComposer(page, 1141);

  const scrollPane = page.locator(".diff-area .file-content").first();
  const composer = page.locator(".inline-composer");
  await expect(composer).toBeVisible();

  await expect(async () => {
    const scrollBox = await scrollPane.boundingBox();
    const composerBox = await composer.boundingBox();
    expect(scrollBox).not.toBeNull();
    expect(composerBox).not.toBeNull();
    const gutterRight = await firstDiffGutterRight(page);
    const contentWidth = scrollBox!.x + scrollBox!.width - gutterRight;
    expect(composerBox!.x).toBeGreaterThanOrEqual(gutterRight - 1);
    expect(composerBox!.x + composerBox!.width).toBeLessThanOrEqual(scrollBox!.x + scrollBox!.width + 1);
    expect(composerBox!.width).toBeGreaterThan(contentWidth * 0.85);
    const leftEdgeHitsTextarea = await composer.locator("textarea").evaluate((textarea) => {
      const rect = textarea.getBoundingClientRect();
      const target = document.elementFromPoint(rect.left + 8, rect.top + 16);
      return target === textarea || textarea.contains(target);
    });
    expect(leftEdgeHitsTextarea).toBe(true);
  }).toPass({ timeout: 5_000 });
  const textarea = composer.locator("textarea");
  const initialTextareaHeight = await textarea.evaluate((element) => element.clientHeight);
  await fillReviewComposer(
    page,
    [
      "This comment has enough lines to grow.",
      "It should expand the editor instead of adding an internal scrollbar.",
      "That keeps the review text readable while the diff pane scrolls.",
      "One more line makes the regression obvious.",
      "And another line verifies the textarea keeps up.",
    ].join("\n"),
  );
  const textareaMetrics = await textarea.evaluate((element) => ({
    clientHeight: element.clientHeight,
    scrollHeight: element.scrollHeight,
  }));
  expect(textareaMetrics.clientHeight).toBeGreaterThan(initialTextareaHeight);
  expect(textareaMetrics.scrollHeight).toBeLessThanOrEqual(textareaMetrics.clientHeight + 1);
});

test("shows saved draft comments inline and jumps from the tray", async ({ page }) => {
  await page.addInitScript(() => {
    localStorage.setItem("diff-word-wrap", "true");
  });
  await mockInlineReviewAPI(page);

  await page.goto("/pulls/github/acme/widgets/42/files");
  await selectReviewLine(page, 1);
  await selectReviewLine(page, 2, "new", true);
  await openSelectedReviewRange(page);
  await fillReviewComposer(page, "Please cover both lines.");
  await page.getByRole("button", { name: "Add comment", exact: true }).click();

  const inlineDraft = page.locator(".inline-draft-comment");
  const scrollPane = page.locator(".diff-area .file-content").first();
  await expect(inlineDraft).toBeVisible();
  await expect(inlineDraft).toContainText("Please cover both lines.");
  // Scoped to the diff: the conversation pane stays mounted behind the files
  // pane and its review snippet carries the same gutter markup.
  await expect(page.locator(".diff-area .gutter-new.gutter--selected")).toHaveCount(2);

  const scrollBox = await scrollPane.boundingBox();
  const inlineBox = await inlineDraft.boundingBox();
  expect(scrollBox).not.toBeNull();
  expect(inlineBox).not.toBeNull();
  const gutterRight = await firstDiffGutterRight(page);
  const contentWidth = scrollBox!.x + scrollBox!.width - gutterRight;
  expect(inlineBox!.x).toBeGreaterThanOrEqual(gutterRight - 1);
  expect(inlineBox!.x + inlineBox!.width).toBeLessThanOrEqual(scrollBox!.x + scrollBox!.width + 1);
  expect(inlineBox!.width).toBeGreaterThan(contentWidth * 0.85);

  await page.getByRole("button", { name: "src/main.ts:1-2" }).click();
  await expect(inlineDraft).toBeFocused();
});

test("drags across line numbers to create a multiline draft", async ({ page }) => {
  let resolveCreatedRange!: (range: Record<string, unknown>) => void;
  const createdRangePromise = new Promise<Record<string, unknown>>((resolve) => {
    resolveCreatedRange = resolve;
  });
  await mockInlineReviewAPI(page, baseCapabilities, "github", "github.com", diffResponse, (body) => {
    resolveCreatedRange(body.range);
  });

  await page.goto("/pulls/github/acme/widgets/42/files");
  const firstLine = reviewLineControl(page, 1);
  const secondLine = reviewLineControl(page, 2);
  // The virtualized diff can replace line controls after visibility checks.
  // Let Playwright resolve stable pointer targets as part of the drag.
  // Use the left edge so the hover-only Add comment button cannot cover it.
  await firstLine.dragTo(secondLine, {
    sourcePosition: { x: 1, y: 1 },
    targetPosition: { x: 1, y: 1 },
  });

  await openSelectedReviewRange(page);
  const composer = page.getByPlaceholder("Leave a comment");
  await expect(composer).toBeVisible();
  await fillReviewComposer(page, "Please cover both lines.");
  await page.getByRole("button", { name: "Add comment", exact: true }).click();

  await expect(createdRangePromise).resolves.toMatchObject({
    path: "src/main.ts",
    start_side: "right",
    start_line: 1,
    side: "right",
    line: 2,
    new_line: 2,
  });
});

test("restores an unsent review summary after reload", async ({ page }) => {
  await mockInlineReviewAPI(page, baseCapabilities, "gitlab", "gitlab.com", diffResponse, undefined, {
    initialDraftComments: [
      {
        id: "1",
        body: "Draft comment",
        path: "src/main.ts",
        side: "right",
        line: 2,
        new_line: 2,
        line_type: "add",
        diff_head_sha: "diff-head",
        created_at: "2026-03-30T14:01:00Z",
        updated_at: "2026-03-30T14:01:00Z",
      },
    ],
  });
  await page.route("**/api/v1/pulls/gitlab/acme/widgets/42", async (route) => {
    const detail = pullDetail(false, baseCapabilities, "gitlab", "gitlab.com");
    await fulfillJson(route, { ...detail, repo: { ...detail.repo, platform_repo_id: 1001 } });
  });
  await page.goto("/pulls/gitlab/acme/widgets/42/files");
  const summary = page.getByPlaceholder("Review summary");
  await summary.fill("Unsent review summary");
  await page.reload();
  await expect(summary).toHaveValue("Unsent review summary");
});

test("keeps an unsent reply and pending comment edit across tabs and a collapsed file", async ({ page }) => {
  const capabilities = { ...baseCapabilities, thread_reply: true };
  await mockInlineReviewAPI(page, capabilities, "gitlab", "gitlab.com", diffResponse, undefined, {
    initialDraftComments: [
      {
        id: "1",
        body: "Old wording",
        path: "src/main.ts",
        side: "right",
        line: 2,
        new_line: 2,
        line_type: "add",
        diff_head_sha: "diff-head",
        created_at: "2026-03-30T14:01:00Z",
        updated_at: "2026-03-30T14:01:00Z",
      },
    ],
  });
  await page.route("**/api/v1/pulls/gitlab/acme/widgets/42", async (route) => {
    const detail = pullDetail(false, capabilities, "gitlab", "gitlab.com");
    await fulfillJson(route, { ...detail, repo: { ...detail.repo, platform_repo_id: 1001 } });
  });
  const conversation = page.getByRole("tab", { name: "Conversation" });
  const files = page.getByRole("tab", { name: "Files changed" });
  const timelineReply = page.locator(".thread-reply-panel .comment-editor-input");
  const fileReply = page.getByPlaceholder("Reply to thread");
  const inlineEdit = page.locator(".inline-draft-comment").getByLabel("Draft comment body");

  await page.goto("/pulls/gitlab/acme/widgets/42");
  await page.locator(".thread-reply-action--inline").click();
  await timelineReply.fill("Half a reply");
  await files.click();
  await expect(fileReply).toHaveValue("Half a reply");
  await fileReply.fill("Half a longer reply");
  await page.locator(".inline-draft-comment").getByRole("button", { name: "Edit draft comment" }).click();
  await inlineEdit.fill("New wording");

  await page.getByRole("button", { name: "Collapse file", exact: true }).click();
  await expect(fileReply).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Publish review" })).toBeDisabled();
  await page.getByRole("button", { name: "Expand file", exact: true }).click();
  await expect(fileReply).toHaveValue("Half a longer reply");
  await expect(inlineEdit).toHaveValue("New wording");

  await conversation.click();
  await expect(timelineReply).toHaveText("Half a longer reply");
  await files.click();
  await expect(inlineEdit).toHaveValue("New wording");
  await page.locator(".inline-draft-comment").getByRole("button", { name: "Save draft comment" }).click();
  await expect(page.locator(".inline-draft-comment")).toContainText("New wording");
  await expect(page.getByLabel("Draft comment body")).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Publish review" })).toBeEnabled();
});

async function installDetailRefreshEvents(page: Page): Promise<void> {
  await page.addInitScript(() => {
    type Listener = (event: MessageEvent) => void;
    class FakeEventSource {
      static instances: FakeEventSource[] = [];
      listeners = new Map<string, Listener[]>();
      url: string;

      constructor(url: string | URL) {
        this.url = String(url);
        FakeEventSource.instances.push(this);
      }

      addEventListener(type: string, listener: Listener): void {
        this.listeners.set(type, [...(this.listeners.get(type) ?? []), listener]);
      }

      removeEventListener(type: string, listener: Listener): void {
        this.listeners.set(
          type,
          (this.listeners.get(type) ?? []).filter((candidate) => candidate !== listener),
        );
      }

      close(): void {}

      emit(type: string, payload: unknown): void {
        const event = new MessageEvent(type, {
          data: JSON.stringify(payload),
        });
        for (const listener of this.listeners.get(type) ?? []) {
          listener(event);
        }
      }
    }

    (
      window as typeof window & {
        EventSource: typeof EventSource;
        __emitPRDetailRefresh: () => void;
      }
    ).EventSource = FakeEventSource as unknown as typeof EventSource;
    (
      window as typeof window & {
        __emitPRDetailRefresh: () => void;
      }
    ).__emitPRDetailRefresh = () => {
      for (const source of FakeEventSource.instances) {
        source.emit("pr_detail_refreshed", {
          provider: "github",
          platform_host: "github.com",
          repo_path: "acme/widgets",
          owner: "acme",
          name: "widgets",
          number: 42,
          head_sha: "diff-head",
          synced_at: "2026-03-30T14:05:00Z",
          warnings: [],
        });
      }
    };
  });
}

async function emitDetailRefresh(page: Page): Promise<void> {
  await page.evaluate(() => {
    (
      window as typeof window & {
        __emitPRDetailRefresh: () => void;
      }
    ).__emitPRDetailRefresh();
  });
}

// Serves a pull request whose head the test can move, and counts diff loads.
async function mockMovingHead(page: Page, state = "open") {
  const heads = { platform: "diff-head", diff: "diff-head", state };
  const loads = { detail: 0, diff: 0 };
  const lines = Array.from({ length: 120 }, (_, index) => ({
    type: "add",
    old_num: null,
    new_num: index + 1,
    content: `const value${index} = ${index};`,
  }));
  const [template] = diffResponse.files;
  const file = {
    ...template!,
    hunks: [{ old_start: 1, old_count: 0, new_start: 1, new_count: lines.length, section: "", lines }],
  };
  await installDetailRefreshEvents(page);
  await mockInlineReviewAPI(page, baseCapabilities, "github", "github.com", diffResponse, undefined, {
    initialDraftComments: [
      {
        id: "1",
        body: "Saved comment",
        path: file.path,
        side: "right",
        line: 5,
        new_line: 5,
        line_type: "add",
        diff_head_sha: "diff-head",
        created_at: "2026-03-30T14:01:00Z",
        updated_at: "2026-03-30T14:01:00Z",
      },
    ],
  });
  const path = "**/api/v1/pulls/github/acme/widgets/42";
  const detail = () => {
    const current = pullDetail(false);
    const fetchedAt = `2026-03-30T14:${String(loads.detail).padStart(2, "0")}:00Z`;
    return {
      ...current,
      merge_request: { ...current.merge_request, State: heads.state },
      repo: { ...current.repo, platform_repo_id: 1001, capabilities: { ...baseCapabilities, thread_reply: true } },
      platform_head_sha: heads.platform,
      reviewed_head_sha: heads.diff,
      diff_head_sha: heads.diff,
      detail_fetched_at: fetchedAt,
    };
  };
  await page.route(path, async (route) => {
    loads.detail += 1;
    await fulfillJson(route, detail());
  });
  await page.route(`${path}/sync`, (route) => fulfillJson(route, detail()));
  await page.route(`${path}/diff`, async (route) => {
    loads.diff += 1;
    await fulfillJson(route, {
      ...diffResponse,
      stale: heads.platform !== heads.diff,
      diff_head_sha: heads.diff,
      files: [{ ...file, path: heads.diff === "diff-head" ? file.path : "src/pushed.ts" }],
    });
  });
  return { heads, loads, path };
}

for (const moved of ["the provider head", "both heads"]) {
  test(`keeps unsent review text when a push moves ${moved}`, async ({ page }) => {
    const { heads, loads } = await mockMovingHead(page);
    await page.goto("/pulls/github/acme/widgets/42/files");
    const tray = page.locator(".draft-tray");
    const publish = tray.getByRole("button", { name: "Publish review" });
    await tray.getByRole("button", { name: "Edit draft comment" }).click();
    const edit = tray.getByLabel("Draft comment body");
    await edit.fill("Unsaved edit");
    await openReviewComposer(page, 8);
    await fillReviewComposer(page, "Unsent comment");
    const diffArea = page.getByRole("region", { name: "Changed file diffs" });
    await diffArea.evaluate((element) => {
      element.scrollTop = 150;
    });
    const diffLoads = loads.diff;

    heads.platform = "pushed-head";
    if (moved === "both heads") heads.diff = "pushed-head";
    await emitDetailRefresh(page);

    const reload = page.getByRole("button", { name: "Reload", exact: true });
    await expect(page.getByText(/^Diff may be outdated/)).toBeVisible();
    await expect(page.getByPlaceholder("Leave a comment")).toHaveValue("Unsent comment");
    await expect(edit).toHaveValue("Unsaved edit");
    expect(await diffArea.evaluate((element) => element.scrollTop)).toBe(150);
    expect(loads.diff).toBe(diffLoads);
    await expect(publish).toBeDisabled();
    await expect(reload).toBeDisabled();

    await tray.getByRole("button", { name: "Cancel editing draft comment" }).click();
    await expect(reload).toHaveAttribute("title", "Submit or cancel unsent comments before reloading");
    await page.locator(".inline-composer").getByRole("button", { name: "Cancel" }).click();
    await expect(reload).toBeEnabled();
    await expect(publish).toBeDisabled();
    if (moved === "both heads") {
      await reload.click();
      await expect(page.locator('[data-file-path="src/pushed.ts"]').first()).toBeVisible();
      await expect(reload).toHaveCount(0);
      await expect(publish).toBeEnabled();
      expect(loads.diff).toBe(diffLoads + 1);
    }
  });
}

test("holds the reload while a new comment has text", async ({ page }) => {
  const { heads } = await mockMovingHead(page);
  await page.goto("/pulls/github/acme/widgets/42/files");
  await openReviewComposer(page, 8);
  heads.platform = "pushed-head";
  await emitDetailRefresh(page);
  const reload = page.getByRole("button", { name: "Reload", exact: true });
  const composer = page.getByPlaceholder("Leave a comment");
  await expect(reload).toBeEnabled();

  await fillReviewComposer(page, "Unsent comment");
  await expect(reload).toBeDisabled();
  await expect(reload).toHaveAttribute("title", "Submit or cancel unsent comments before reloading");
  await composer.fill("  ");
  await expect(reload).toBeEnabled();

  await composer.fill("Unsent comment");
  await expect(reload).toBeDisabled();
  await page.locator(".inline-composer").getByRole("button", { name: "Cancel" }).click();
  await expect(reload).toBeEnabled();

  await openReviewComposer(page, 8);
  await fillReviewComposer(page, "Added comment");
  await expect(reload).toBeDisabled();
  await page.getByRole("button", { name: "Add comment", exact: true }).click();
  await expect(composer).toHaveCount(0);
  await expect(reload).toBeEnabled();

  // A collapsed file keeps the text, so the reload stays off until the file is gone.
  await openReviewComposer(page, 10);
  await fillReviewComposer(page, "Kept comment");
  await page.getByRole("button", { name: "Collapse file", exact: true }).click();
  await expect(composer).toHaveCount(0);
  await expect(reload).toBeDisabled();
  await page.getByRole("button", { name: "Expand file", exact: true }).click();
  await expect(composer).toHaveValue("Kept comment");
  await page.getByRole("button", { name: /^Plans\/docs/ }).click();
  await expect(composer).toHaveCount(0);
  await expect(reload).toBeEnabled();
});

test("holds the reload while a thread reply has text", async ({ page }) => {
  const { heads, path } = await mockMovingHead(page);
  await page.route(`${path}/discussions/1/reply`, (route) => fulfillJson(route, {}, 201));
  await page.goto("/pulls/github/acme/widgets/42/files");
  const thread = page.locator('.diff-area [data-review-thread-id="1"]');
  const open = thread.getByRole("button", { name: "Reply" });
  const reply = thread.getByPlaceholder("Reply to thread");
  await expect(open).toBeVisible();
  heads.platform = "pushed-head";
  await emitDetailRefresh(page);
  const reload = page.getByRole("button", { name: "Reload", exact: true });
  await expect(reload).toBeEnabled();

  await open.click();
  await reply.fill("Unsent reply");
  await expect(reload).toBeDisabled();
  await expect(reload).toHaveAttribute("title", "Submit or cancel unsent comments before reloading");
  await reply.fill("  ");
  await expect(reload).toBeEnabled();

  await reply.fill("Unsent reply");
  await expect(reload).toBeDisabled();
  await thread.getByRole("button", { name: "Cancel" }).click();
  await expect(reload).toBeEnabled();

  await open.click();
  await reply.fill("Sent reply");
  await expect(reload).toBeDisabled();
  await thread.getByRole("button", { name: "Reply" }).click();
  await expect(reply).toHaveCount(0);
  await expect(reload).toBeEnabled();

  await open.click();
  await reply.fill("Unsent reply");
  await expect(reload).toBeDisabled();
  await page.getByRole("button", { name: "Collapse file", exact: true }).click();
  await expect(reply).toHaveCount(0);
  await expect(reload).toBeEnabled();
});

for (const state of ["closed", "merged"]) {
  test(`publishes after a reload when a pushed pull request is ${state}`, async ({ page }) => {
    const { heads, loads, path } = await mockMovingHead(page);
    const published: unknown[] = [];
    await page.route(`${path}/review-draft/publish`, async (route) => {
      const review = route.request().postDataJSON() as { expected_head_sha?: string };
      if (review.expected_head_sha !== heads.diff) {
        await fulfillJson(route, { code: "conflict", details: { reason: "stale_state" } }, 409);
        return;
      }
      published.push(review);
      await fulfillJson(route, { status: "published" });
    });
    await page.goto("/pulls/github/acme/widgets/42/files");
    const summary = page.getByPlaceholder("Review summary");
    const publish = page.getByRole("button", { name: "Publish review" });
    const reload = page.getByRole("button", { name: "Reload", exact: true });
    await summary.fill("Unsent review summary");
    await page.locator(".draft-tray").getByRole("button", { name: "Delete draft comment" }).click();
    await expect(page.getByText("Unsent review summary", { exact: true }).first()).toBeVisible();

    heads.platform = "pushed-head";
    heads.diff = "pushed-head";
    await emitDetailRefresh(page);
    await expect(reload).toBeVisible();
    heads.state = state;
    // The second refresh starts only after the page has applied the first one.
    for (const refresh of [1, 2]) {
      const detailLoads = loads.detail;
      await emitDetailRefresh(page);
      await expect.poll(() => loads.detail, `refresh ${refresh}`).toBeGreaterThan(detailLoads);
    }
    await expect(publish).toBeDisabled();
    await expect(summary).toHaveValue("Unsent review summary");

    await reload.click();
    await expect(page.locator('[data-file-path="src/pushed.ts"]').first()).toBeVisible();
    await expect(reload).toHaveCount(0);
    await publish.click();
    await expect
      .poll(() => published)
      .toEqual([{ action: "comment", body: "Unsent review summary", expected_head_sha: "pushed-head" }]);
    await expect(summary).toHaveCount(0);
  });

  test(`keeps the review draft of a ${state} pull request when its head moves`, async ({ page }) => {
    const { heads, loads } = await mockMovingHead(page, state);
    await page.goto("/pulls/github/acme/widgets/42/files");
    const publish = page.locator(".draft-tray").getByRole("button", { name: "Publish review" });
    await expect(publish).toBeEnabled();
    const diffLoads = loads.diff;

    heads.platform = "pushed-head";
    // The second refresh starts only after the page has applied the first one.
    for (const refresh of [1, 2]) {
      const detailLoads = loads.detail;
      await emitDetailRefresh(page);
      await expect.poll(() => loads.detail, `refresh ${refresh}`).toBeGreaterThan(detailLoads);
    }

    await expect(publish).toBeEnabled();
    await expect(page.locator(".draft-tray")).toContainText("Saved comment");
    await expect(page.getByRole("button", { name: "Reload", exact: true })).toHaveCount(0);
    expect(loads.diff).toBe(diffLoads);
  });
}

test("keeps the refusal of an outdated review visible until the diff is reloaded", async ({ page }) => {
  const { heads, path } = await mockMovingHead(page);
  const refusal = "reviewed diff data is out of date for this pull request; refresh and re-review it";
  const displayedHeads: unknown[] = [];
  await page.route(`${path}/review-draft/publish`, async (route) => {
    displayedHeads.push((route.request().postDataJSON() as { expected_head_sha?: string }).expected_head_sha);
    heads.platform = "pushed-head";
    heads.diff = "pushed-head";
    await fulfillJson(route, { code: "conflict", detail: refusal, details: { reason: "stale_state" } }, 409);
  });
  await page.goto("/pulls/github/acme/widgets/42/files");
  const tray = page.locator(".draft-tray");
  const summary = page.getByPlaceholder("Review summary");
  const publish = page.getByRole("button", { name: "Publish review" });
  await summary.fill("Unsent review summary");
  await publish.click();

  const reload = page.getByRole("button", { name: "Reload", exact: true });
  await expect(reload).toBeEnabled();
  await expect(tray.getByText(refusal)).toBeVisible();
  await expect(publish).toBeDisabled();
  await expect(summary).toHaveValue("Unsent review summary");

  await reload.click();
  await expect(page.locator('[data-file-path="src/pushed.ts"]').first()).toBeVisible();
  await expect(publish).toBeEnabled();
  await expect(summary).toHaveValue("Unsent review summary");
  await expect(tray).toContainText("Saved comment");
  await publish.click();
  await expect.poll(() => displayedHeads).toEqual(["diff-head", "pushed-head"]);
});

test("keeps remaining GitLab draft state visible after a partial publish", async ({ page }) => {
  await mockInlineReviewAPI(page, baseCapabilities, "gitlab", "gitlab.com", diffResponse, undefined, {
    publishStatus: "partially_published",
    remainingDraftComments: [
      {
        id: "remaining-1",
        body: "Still needs follow-up.",
        path: "src/main.ts",
        side: "right",
        line: 2,
        new_line: 2,
        line_type: "add",
        diff_head_sha: "diff-head",
        created_at: "2026-03-30T14:02:00Z",
        updated_at: "2026-03-30T14:02:00Z",
      },
    ],
  });

  await page.goto("/pulls/gitlab/acme/widgets/42/files");
  await openReviewComposer(page, 2);
  await fillReviewComposer(page, "Please cover this line.");
  await page.getByRole("button", { name: "Add comment", exact: true }).click();

  const summary = page.getByPlaceholder("Review summary");
  await summary.fill("Review summary to keep.");
  await page.getByRole("button", { name: "Publish review" }).click();

  await expect(summary).toHaveValue("Review summary to keep.");
  await expect(page.locator(".review-warning")).toContainText("Review was partially published");
  await expect(page.getByText("1 draft comment")).toBeVisible();
  await expect(page.locator(".inline-draft-comment")).toContainText("Still needs follow-up.");
});

test("hides inline review controls when provider draft review is unsupported", async ({ page }) => {
  await mockInlineReviewAPI(page, {
    ...baseCapabilities,
    review_draft_mutation: false,
    supported_review_actions: [],
  });

  await page.goto("/pulls/github/acme/widgets/42");
  await page.getByRole("tab", { name: "Files changed" }).click();
  await expect(reviewLineControl(page, 2)).toHaveCount(0);
});

test("resolves a published inline review thread from the timeline", async ({ page }) => {
  await mockInlineReviewAPI(page);

  await page.goto("/pulls/github/acme/widgets/42");
  await expect(page.getByText("src/main.ts:2")).toBeVisible();
  await page.getByRole("button", { name: "Resolve" }).click();
  await expect(page.getByText("Resolved")).toBeVisible();
});

test("shows published inline review context in conversation and jumps to the diff line", async ({ page }) => {
  await mockInlineReviewAPI(page);

  await page.goto("/pulls/github/acme/widgets/42");

  await expect(page.getByLabel("Commented diff context")).toContainText("const b = 2;");
  await page.getByRole("button", { name: "Jump to diff" }).click();

  await expect(page.getByRole("tab", { name: "Files changed" })).toHaveAttribute("aria-selected", "true");
  await expect(diffLine(page, 2)).toBeVisible();
});

test("keeps published inline review context loaded after switching back from files", async ({ page }) => {
  await mockInlineReviewAPI(page);

  await page.goto("/pulls/github/acme/widgets/42/files");
  await expect(page.getByRole("tab", { name: "Files changed" })).toHaveAttribute("aria-selected", "true");

  await page.getByRole("tab", { name: "Conversation" }).click();
  await expect(page).toHaveURL(/\/pulls\/github\/acme\/widgets\/42$/);
  await expect(page.getByLabel("Commented diff context")).toContainText("const b = 2;");
  await expect(page.getByText("Loading diff")).toHaveCount(0);

  await page.getByRole("tab", { name: "Files changed" }).click();
  await expect(page.getByRole("tab", { name: "Files changed" })).toHaveAttribute("aria-selected", "true");
});

test("preserves PR detail scroll positions while switching tabs", async ({ page }) => {
  await mockInlineReviewAPI(page, baseCapabilities, "github", "github.com", scrollingDiffResponse(), undefined, {
    detailBody: Array.from({ length: 120 }, (_, index) => `Conversation filler line ${index}`).join("\n\n"),
  });

  await page.goto("/pulls/github/acme/widgets/42");
  await page.addStyleTag({
    content: ".pull-detail { min-height: 1800px; }",
  });
  const conversationScroller = page.getByRole("region", { name: "Pull request conversation" });
  await expect(conversationScroller).toBeVisible();
  await conversationScroller.evaluate((element) => {
    element.scrollTop = 420;
    element.dispatchEvent(new Event("scroll", { bubbles: true }));
  });
  await expect.poll(async () => conversationScroller.evaluate((element) => element.scrollTop)).toBeGreaterThan(350);

  await page.getByRole("tab", { name: "Files changed" }).click();
  const diffArea = page.locator(".diff-area .kit-scrollbox__viewport");
  await expect(diffArea).toBeVisible();
  await diffArea.evaluate((element) => {
    element.scrollTop = 560;
    element.dispatchEvent(new Event("scroll", { bubbles: true }));
  });

  await page.getByRole("tab", { name: "Conversation" }).click();
  await expect.poll(async () => conversationScroller.evaluate((element) => element.scrollTop)).toBeGreaterThan(350);

  await page.getByRole("tab", { name: "Files changed" }).click();
  await expect.poll(async () => diffArea.evaluate((element) => element.scrollTop)).toBeGreaterThan(480);
});

test("preserves PR detail scroll position after pushed refresh events", async ({ page }) => {
  await installDetailRefreshEvents(page);
  await mockInlineReviewAPI(page, baseCapabilities, "github", "github.com", scrollingDiffResponse(), undefined, {
    detailBody: Array.from({ length: 120 }, (_, index) => `Conversation filler line ${index}`).join("\n\n"),
    detailFetchedAtSequence: ["2026-03-30T14:00:00Z", "2026-03-30T14:05:00Z"],
  });

  await page.goto("/pulls/github/acme/widgets/42");
  await page.addStyleTag({
    content: ".pull-detail { min-height: 1800px; }",
  });
  const conversationScroller = page.getByRole("region", { name: "Pull request conversation" });
  await expect(conversationScroller).toBeVisible();
  await conversationScroller.evaluate((element) => {
    element.scrollTop = 420;
    element.dispatchEvent(new Event("scroll", { bubbles: true }));
  });
  await expect.poll(async () => conversationScroller.evaluate((element) => element.scrollTop)).toBeGreaterThan(350);

  const refreshResponse = page.waitForResponse(
    (response) =>
      response.url().endsWith("/api/v1/pulls/github/acme/widgets/42") && response.request().method() === "GET",
  );
  await emitDetailRefresh(page);
  await refreshResponse;

  await expect.poll(async () => conversationScroller.evaluate((element) => element.scrollTop)).toBeGreaterThan(350);
});

test("opens the sticky draft review action menu upward", async ({ page }) => {
  await mockInlineReviewAPI(page, baseCapabilities, "github", "github.com", scrollingDiffResponse(), undefined, {
    initialDraftComments: [
      {
        id: "draft-1",
        body: "foo",
        path: "src/file-12.ts",
        side: "right",
        line: 30,
        new_line: 30,
        line_type: "add",
        diff_head_sha: "diff-head",
        created_at: "2026-03-30T14:01:00Z",
        updated_at: "2026-03-30T14:01:00Z",
      },
    ],
  });

  await page.goto("/pulls/github/acme/widgets/42/files");
  await expect(page.getByText("1 draft comment")).toBeVisible();
  await page.getByRole("combobox", { name: "Review action: Comment" }).click();

  const triggerBox = await page.locator(".review-action-select .kit-select-dropdown__trigger").boundingBox();
  const listBox = await page.locator(".review-action-select .kit-select-dropdown__list").boundingBox();

  expect(triggerBox).not.toBeNull();
  expect(listBox).not.toBeNull();
  expect(listBox!.y + listBox!.height).toBeLessThanOrEqual(triggerBox!.y + 1);
});

test("enables inline review on public Forgejo and Gitea files routes", async ({ page }) => {
  await mockInlineReviewAPI(page, baseCapabilities, "forgejo", "codeberg.org");
  await page.goto("/pulls/forgejo/acme/widgets/42/files");
  await expect(reviewLineControl(page, 2)).toBeVisible();

  await mockInlineReviewAPI(page, baseCapabilities, "gitea", "gitea.com");
  await page.goto("/pulls/gitea/acme/widgets/42/files");
  await expect(reviewLineControl(page, 2)).toBeVisible();
});

test("does not create multiline draft ranges across separate PR diff hunks", async ({ page }) => {
  let resolveCreatedRange!: (range: Record<string, unknown>) => void;
  const createdRangePromise = new Promise<Record<string, unknown>>((resolve) => {
    resolveCreatedRange = resolve;
  });
  await mockInlineReviewAPI(page, baseCapabilities, "github", "github.com", multiHunkDiffResponse, (body) => {
    resolveCreatedRange(body.range);
  });

  await page.goto("/pulls/github/acme/widgets/42/files");
  await selectReviewLine(page, 1);
  await selectReviewLine(page, 20, "new", true);

  const selected = page.locator(".gutter-new.gutter--selected");
  await expect(selected).toHaveCount(1);
  await expect(selected).toHaveText("20");

  await openSelectedReviewRange(page);
  await fillReviewComposer(page, "Only the second hunk.");
  await page.getByRole("button", { name: "Add comment", exact: true }).click();

  const createdRange = await createdRangePromise;
  expect(createdRange).toMatchObject({
    path: "src/main.ts",
    side: "right",
    line: 20,
    new_line: 20,
  });
  expect(createdRange).not.toHaveProperty("start_line");
  expect(createdRange).not.toHaveProperty("start_side");
});

// Long enough that only the lines near the viewport are drawn.
const longFileDiffResponse = {
  stale: false,
  whitespace_only_count: 0,
  files: [
    {
      path: "src/main.ts",
      old_path: "src/main.ts",
      status: "added",
      additions: 4000,
      deletions: 0,
      is_binary: false,
      hunks: [
        {
          old_start: 0,
          old_count: 0,
          new_start: 1,
          new_count: 4000,
          section: "",
          lines: Array.from({ length: 4000 }, (_, index) => ({
            type: "add",
            old_num: null,
            new_num: index + 1,
            content: `const value${index + 1} = ${index + 1};`,
          })),
        },
      ],
    },
  ],
};

test("jumps from a timeline comment to a line deep in a long file", async ({ page }) => {
  const detailEvents = pullDetail().events.map((event) => ({
    ...event,
    diff_thread: { ...(event.diff_thread as Record<string, unknown>), line: 900, new_line: 900 },
  }));
  await mockInlineReviewAPI(page, baseCapabilities, "github", "github.com", longFileDiffResponse, undefined, {
    detailEvents,
  });

  await page.goto("/pulls/github/acme/widgets/42");
  await page.getByRole("button", { name: "Jump to diff" }).click();

  await expect(diffLine(page, 900)).toBeInViewport();
  await expect(page.locator(".diff-area").getByText("Existing inline comment")).toBeInViewport();
});

function draftOnLine(line: number): MockInlineReviewOptions {
  return {
    detailEvents: [],
    initialDraftComments: [
      {
        id: "draft-1",
        body: "Please cover this line.",
        path: "src/main.ts",
        side: "right",
        line,
        new_line: line,
        line_type: "add",
        diff_head_sha: "diff-head",
        created_at: "2026-03-30T14:01:00Z",
        updated_at: "2026-03-30T14:01:00Z",
      },
    ],
  };
}

for (const line of [300, 3006]) {
  test(`focuses a saved draft on undrawn line ${line} after reload`, async ({ page }) => {
    await mockInlineReviewAPI(
      page,
      baseCapabilities,
      "github",
      "github.com",
      longFileDiffResponse,
      undefined,
      draftOnLine(line),
    );

    await page.goto("/pulls/github/acme/widgets/42/files");
    const tray = page.getByRole("region", { name: "Draft review comments" });
    await expect(tray).toBeVisible();
    await page.reload();
    await tray.scrollIntoViewIfNeeded();
    await expect(diffLine(page, line)).toHaveCount(0);
    await tray.locator(".draft-jump").click();

    await expect(diffLine(page, line)).toBeInViewport();
    await expect(page.locator(".inline-draft-comment")).toBeInViewport();
    await expect(page.locator(".inline-draft-comment")).toBeFocused();
  });
}

test("expands a collapsed file when jumping to one of its lines", async ({ page }) => {
  await mockInlineReviewAPI(
    page,
    baseCapabilities,
    "github",
    "github.com",
    longFileDiffResponse,
    undefined,
    draftOnLine(400),
  );

  await page.goto("/pulls/github/acme/widgets/42/files");
  const fileToggle = page.locator(".diff-area .file-header [aria-expanded]");
  await fileToggle.click();
  await expect(fileToggle).toHaveAttribute("aria-expanded", "false");
  await page.getByRole("region", { name: "Draft review comments" }).locator(".draft-jump").click();

  await expect(diffLine(page, 400)).toBeInViewport();
});

// Two changes far apart, so the lines between them sit under a collapsed bar.
const fileLines = Array.from({ length: 2000 }, (_, index) => `const value${index + 1} = ${index + 1};`);
const hunkAt = (start: number) => ({
  old_start: start,
  old_count: 7,
  new_start: start,
  new_count: 7,
  section: "",
  lines: fileLines.slice(start - 1, start + 6).flatMap<Record<string, unknown>>((content, index) => {
    const line = start + index;
    if (index !== 3) return [{ type: "context", old_num: line, new_num: line, content }];
    return [
      { type: "delete", old_num: line, new_num: null, content: `${content} // old` },
      { type: "add", old_num: null, new_num: line, content },
    ];
  }),
});
const gappedDiffResponse = {
  stale: false,
  whitespace_only_count: 0,
  files: [
    {
      path: "src/main.ts",
      old_path: "src/main.ts",
      status: "modified",
      additions: 2,
      deletions: 2,
      is_binary: false,
      hunks: [hunkAt(1497), hunkAt(1597)],
    },
  ],
};

async function mockGappedFile(
  page: Page,
  options: MockInlineReviewOptions,
  diff: typeof gappedDiffResponse = gappedDiffResponse,
): Promise<void> {
  await mockInlineReviewAPI(
    page,
    baseCapabilities,
    "github",
    "github.com",
    diff as unknown as typeof diffResponse,
    undefined,
    options,
  );
  await page.route("**/api/v1/pulls/github/acme/widgets/42/file-preview**", async (route) => {
    await fulfillJson(route, {
      path: "src/main.ts",
      media_type: "text/plain",
      encoding: "base64",
      content: Buffer.from(`${fileLines.join("\n")}\n`).toString("base64"),
    });
  });
}

function timelineCommentOn(line: number) {
  return pullDetail().events.map((event) => ({
    ...event,
    diff_thread: {
      ...(event.diff_thread as Record<string, unknown>),
      line,
      new_line: line,
      old_line: line,
      line_type: "context",
    },
  }));
}

test("opens hidden lines when jumping to a timeline comment on one", async ({ page }) => {
  await mockGappedFile(page, { detailEvents: timelineCommentOn(1550) });

  await page.goto("/pulls/github/acme/widgets/42");
  await page.getByRole("button", { name: "Jump to diff" }).click();

  await expect(diffLine(page, 1550)).toBeInViewport();
  await expect(page.locator(".diff-area").getByText("Existing inline comment")).toBeInViewport();
  await expect(page.locator(".diff-area").getByText("Line unavailable")).toHaveCount(0);

  // Collapsing the file closes the opened lines, so the card has to come back.
  const fileToggle = page.locator(".diff-area .file-header [aria-expanded]");
  await fileToggle.click();
  await fileToggle.click();
  await expect(page.locator(".diff-area").getByText("Line unavailable")).toHaveCount(1);
});

test("opens hidden lines below the last change when jumping to a comment there", async ({ page }) => {
  await mockGappedFile(page, { detailEvents: timelineCommentOn(1900) });

  await page.goto("/pulls/github/acme/widgets/42");
  await page.getByRole("button", { name: "Jump to diff" }).click();

  await expect(diffLine(page, 1900)).toBeInViewport();
  await expect(page.locator(".diff-area").getByText("Existing inline comment")).toBeInViewport();
});

test("opens hidden lines when jumping to a draft comment on one", async ({ page }) => {
  const [draft] = draftOnLine(400).initialDraftComments!;
  await mockGappedFile(page, {
    detailEvents: [],
    initialDraftComments: [{ ...draft!, line: 1550, new_line: 1550, old_line: 1550, line_type: "context" }],
  });

  await page.goto("/pulls/github/acme/widgets/42/files");
  await page.getByRole("region", { name: "Draft review comments" }).locator(".draft-jump").click();

  await expect(diffLine(page, 1550)).toBeInViewport();
  await expect(page.locator(".inline-draft-comment")).toBeInViewport();
});

test("opens hidden lines in a file that is not drawn yet for a draft comment", async ({ page }) => {
  const longFile = { ...longFileDiffResponse.files[0]!, path: "src/long.ts", old_path: "src/long.ts" };
  const diff = { ...gappedDiffResponse, files: [longFile, gappedDiffResponse.files[0]!] };
  const [draft] = draftOnLine(400).initialDraftComments!;
  await mockGappedFile(
    page,
    {
      detailEvents: [],
      initialDraftComments: [{ ...draft!, line: 1550, new_line: 1550, old_line: 1550, line_type: "context" }],
    },
    diff as unknown as typeof gappedDiffResponse,
  );

  await page.goto("/pulls/github/acme/widgets/42/files");
  const tray = page.getByRole("region", { name: "Draft review comments" });
  await tray.scrollIntoViewIfNeeded();
  const farFile = page.locator('.diff-area [data-file-path="src/main.ts"]');
  await expect(farFile.locator(".text-diff")).toBeAttached();
  await expect(farFile.locator(".kit-pierre-diff")).toHaveCount(0);
  await tray.locator(".draft-jump").click();

  await expect(diffLine(page, 1550)).toBeInViewport();
  await expect(page.locator(".inline-draft-comment")).toBeInViewport();
  await expect(page.locator(".inline-draft-comment")).toBeFocused();
});

test("keeps other hidden lines closed when jumping again below the last change", async ({ page }) => {
  const [draft] = draftOnLine(400).initialDraftComments!;
  await mockGappedFile(page, {
    detailEvents: [],
    initialDraftComments: [{ ...draft!, line: 1900, new_line: 1900, old_line: 1900, line_type: "context" }],
  });

  await page.goto("/pulls/github/acme/widgets/42/files");
  const jump = page.getByRole("region", { name: "Draft review comments" }).locator(".draft-jump");
  await jump.click();
  await expect(diffLine(page, 1900)).toBeInViewport();

  const diffArea = page.locator(".diff-area .kit-scrollbox__viewport");
  // Retried until the first jump has finished and let go of the scroll position.
  await expect(async () => {
    await diffArea.evaluate((area) => {
      area.scrollTop = 0;
    });
    await expect(diffLine(page, 1900)).toHaveCount(0, { timeout: 500 });
  }).toPass();
  await jump.click();
  await expect(diffLine(page, 1900)).toBeInViewport();

  await diffArea.evaluate((area) => {
    area.scrollTop = 0;
  });
  await expect(diffArea.getByText("1496 unmodified lines").first()).toBeInViewport();
});

test("stops jumping to a hidden line when the file cannot be loaded", async ({ page }) => {
  await mockGappedFile(page, { detailEvents: timelineCommentOn(1550) });
  await page.route("**/api/v1/pulls/github/acme/widgets/42/file-preview**", (route) => route.fulfill({ status: 500 }));
  // Short enough that the collapsed file scrolls.
  await page.setViewportSize({ width: 1280, height: 320 });

  await page.goto("/pulls/github/acme/widgets/42");
  await page.getByRole("button", { name: "Jump to diff" }).click();
  await expect(page.getByText("Could not load more context:")).toBeAttached();

  // A jump still waiting would pull the view back to the file every frame.
  const scrollTop = await page.locator(".diff-area .kit-scrollbox__viewport").evaluate(async (area) => {
    area.scrollTop = 120;
    for (let frame = 0; frame < 10; frame += 1) await new Promise(requestAnimationFrame);
    return area.scrollTop;
  });
  expect(scrollTop).toBe(120);
});

test("keeps other hidden lines closed while loading the file for a jump below the last change", async ({ page }) => {
  await mockGappedFile(page, { detailEvents: timelineCommentOn(1900) });

  await page.goto("/pulls/github/acme/widgets/42");
  await page.getByRole("button", { name: "Jump to diff" }).click();
  await expect(diffLine(page, 1900)).toBeInViewport();

  // Retried until the jump has let go of the scroll position.
  const diffArea = page.locator(".diff-area .kit-scrollbox__viewport");
  await expect(async () => {
    await diffArea.evaluate((area) => {
      area.scrollTop = 0;
    });
    await expect(diffArea.getByText("1496 unmodified lines").first()).toBeInViewport({ timeout: 500 });
  }).toPass();
  await expect(diffLine(page, 1503)).toBeAttached();
  await expect(diffLine(page, 1550)).toHaveCount(0);
});

test("lets go of the view after jumping to a line with no bar above it", async ({ page }) => {
  const diff = { ...gappedDiffResponse, files: [{ ...gappedDiffResponse.files[0]!, hunks: [hunkAt(1)] }] };
  await mockGappedFile(page, { detailEvents: timelineCommentOn(1900) }, diff);
  // Short enough that the collapsed file scrolls.
  await page.setViewportSize({ width: 1280, height: 320 });

  await page.goto("/pulls/github/acme/widgets/42");
  await page.getByRole("button", { name: "Jump to diff" }).click();
  await expect(page.locator(".diff-area").getByText("Line unavailable")).toBeAttached();

  // A jump still waiting would pull the view back to the file every frame.
  await page.waitForTimeout(6000);
  const scrollTop = await page.locator(".diff-area .kit-scrollbox__viewport").evaluate(async (area) => {
    area.scrollTop = 120;
    for (let frame = 0; frame < 10; frame += 1) await new Promise(requestAnimationFrame);
    return area.scrollTop;
  });
  expect(scrollTop).toBe(120);
});
