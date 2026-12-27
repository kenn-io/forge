// Browser-tier analog of App.palette-pr-detail-commands.test.ts. PR-detail
// palette commands (`pr.approve`, `pr.ready`, `pr.draft`, `pr.approveWorkflows`) run through
// the real app shell mounted in a real Chromium page, with the API mocked at the
// fetch boundary. The merge palette command is intentionally not registered (the
// trigger lives in PullDetail.svelte's local component state). The app is mounted
// for real so the asserted approve POST flows through the same closure the
// detail-pane button uses.
//
// A real Chromium page provides matchMedia/ResizeObserver/IntersectionObserver/
// canvas natively, so the jsdom installAppDomGlobals() shim is gone; the browser
// harness stubs only EventSource.
//
// The palette rows render as <button class="palette-row"> behind {#if
// isPaletteOpen()}, with a .palette-row-label span carrying the command label.
// The presence/absence assertions stay queried against the real DOM by that
// button role (paletteRowsNamed), so a regression that surfaces the command
// anyway -- which is exactly what the closed-PR and non-draft absence cases guard
// -- still fails. The approve effect is observed as the POST on the mock wire.

import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";

import {
  mountBrowserApp,
  pressKey,
  resetKeyboardModuleState,
  type MountedBrowserApp,
} from "./test/browserAppHarness.js";
import { jsonResponse, type MockRouteOverride } from "./test/mockApiFetch.js";

const capabilities = {
  read_repositories: true,
  read_merge_requests: true,
  read_issues: true,
  read_comments: true,
  read_releases: true,
  read_ci: true,
  read_labels: true,
  comment_mutation: true,
  state_mutation: true,
  merge_mutation: true,
  label_mutation: true,
  review_mutation: true,
  workflow_approval: true,
  ready_for_review: true,
  draft_mutation: true,
  issue_mutation: true,
  review_draft_mutation: false,
  review_thread_resolution: false,
  review_suggestion_application: false,
  read_review_threads: false,
  native_multiline_ranges: false,
  mutation_head_binding: false,
  thread_reply: false,
  thread_resolve: false,
  supported_review_actions: [],
};

const repo = {
  provider: "github",
  platform_host: "github.com",
  repo_path: "acme/widgets",
  owner: "acme",
  name: "widgets",
  capabilities,
};

type PR55Options = { state?: "open" | "closed"; isDraft?: boolean; repo?: object };

const pr55Route = (
  { state = "open", isDraft = false, repo: detailRepo = repo }: PR55Options,
  req: Parameters<MockRouteOverride>[0],
) => {
  if (req.method !== "GET" || req.url.pathname !== "/api/v1/pulls/github/acme/widgets/55") return null;
  return jsonResponse({
    merge_request: {
      ID: 3,
      RepoID: 1,
      GitHubID: 301,
      Number: 55,
      URL: "https://github.com/acme/widgets/pull/55",
      Title: "Refactor theme system",
      Author: "luisa",
      State: state,
      IsDraft: isDraft,
      Body: "Consolidates theme tokens.",
      HeadBranch: "refactor/theme",
      BaseBranch: "main",
      Additions: 80,
      Deletions: 40,
      CommentCount: 0,
      ReviewDecision: "",
      CIStatus: "pending",
      CIChecksJSON: "[]",
      CreatedAt: "2026-03-29T14:00:00Z",
      UpdatedAt: "2026-03-30T14:00:00Z",
      LastActivityAt: "2026-03-30T14:00:00Z",
      MergedAt: null,
      ClosedAt: state === "closed" ? "2026-03-30T14:00:00Z" : null,
      Starred: false,
      repo_owner: "acme",
      repo_name: "widgets",
      platform_host: "github.com",
      repo: detailRepo,
      worktree_links: [],
    },
    events: [],
    repo: detailRepo,
    repo_owner: "acme",
    repo_name: "widgets",
    platform_host: "github.com",
    detail_loaded: true,
    detail_fetched_at: "2026-03-30T14:00:00Z",
    worktree_links: [],
  });
};

const pr55 =
  (options: PR55Options): MockRouteOverride =>
  (req) =>
    pr55Route(options, req);

const closedPR55 = pr55({ state: "closed" });

function paletteDialogEl(): HTMLElement | null {
  return document.querySelector<HTMLElement>("[role='dialog'][aria-label='Command palette']");
}

function paletteInput(): HTMLInputElement {
  const input = document.querySelector<HTMLInputElement>(".palette-input input");
  expect(input).not.toBeNull();
  return input!;
}

async function openPaletteWith(query: string): Promise<void> {
  pressKey("k", { meta: true });
  // The dialog mounts and its input takes focus on open. Poll the real DOM for
  // both facts the way the jsdom openPaletteWith() did, then type the query.
  await vi.waitFor(() => {
    expect(paletteDialogEl()).not.toBeNull();
    expect(document.activeElement).toBe(paletteInput());
  });
  const input = paletteInput();
  input.value = query;
  input.dispatchEvent(new Event("input", { bubbles: true }));
}

function paletteRowsNamed(pattern: RegExp): HTMLElement[] {
  // Palette rows render as <button class="palette-row">; query by the actual
  // button role and match on the accessible text so a regression that surfaces
  // the command anyway would fail this assertion. page.getByRole's name regex
  // resolves the same accessible text, but counting against the real DOM keeps
  // the >0 / ===0 semantics exact (a matched row may live in more than one
  // palette group).
  return Array.from(document.querySelectorAll<HTMLElement>("button.palette-row")).filter((row) =>
    pattern.test(row.textContent ?? ""),
  );
}

describe("PR-detail palette commands", () => {
  vi.setConfig({ testTimeout: 20_000 });

  let mounted: MountedBrowserApp | null = null;

  beforeEach(async () => {
    // The container store classifies layout by #app's clientWidth; a narrow
    // viewport renders the mobile branch (no AppHeader, no palette trigger). The
    // jsdom harness forced a 1280px desktop width; the browser analog sizes the
    // real Chromium viewport so the desktop shell renders.
    await page.viewport(1280, 900);
  });

  afterEach(async () => {
    mounted?.unmount();
    mounted = null;
    localStorage.clear();
    await resetKeyboardModuleState();
  });

  it("Approve PR runs from the palette and triggers the approve flow", async () => {
    mounted = await mountBrowserApp("/pulls/github/acme/widgets/42");
    await expect.element(page.getByText("Adds Playwright smoke tests", { exact: false })).toBeVisible();

    await openPaletteWith("approve pr");
    // The command must actually surface for the open, approvable PR -- this also
    // keeps the absence assertions below non-vacuous.
    await vi.waitFor(() => expect(paletteRowsNamed(/Approve PR/i).length).toBeGreaterThan(0));

    pressKey("Enter", {}, paletteInput());

    // The action wires through the same closure the detail-pane approve button
    // uses; the observable effect is the approve POST on the wire.
    const approvePost = await vi.waitFor(() => {
      const post = mounted!.api.requests.find(
        (req) => req.method === "POST" && req.url.pathname === "/api/v1/pulls/github/acme/widgets/42/approve",
      );
      expect(post).toBeTruthy();
      return post!;
    });

    // The approve must pin the head the detail view rendered so the server can
    // reject the action when the head moved after review.
    const body = JSON.parse(approvePost.bodyText || "{}") as { expected_head_sha?: string };
    expect(body.expected_head_sha).toBe("42aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa42");
  });

  it("opens from the comment box and returns to the draft", async () => {
    mounted = await mountBrowserApp("/pulls/github/acme/widgets/42");
    const comment = page.getByRole("textbox", { name: /Write a comment/ });
    await comment.click();
    await userEvent.keyboard("Looks good");
    await userEvent.keyboard("{Control>}k{/Control}");
    await vi.waitFor(() => expect(document.activeElement).toBe(paletteInput()));

    await userEvent.keyboard("{Escape}");
    await vi.waitFor(() => expect(paletteDialogEl()).toBeNull());
    await userEvent.keyboard(" to me");
    await expect.element(comment).toHaveTextContent("Looks good to me");
  });

  it("Approve PR is absent from the palette when the PR is closed", async () => {
    mounted = await mountBrowserApp("/pulls/github/acme/widgets/55", { overrides: [closedPR55] });
    await expect.element(page.getByText("Consolidates theme tokens", { exact: false })).toBeVisible();

    await openPaletteWith("approve pr");

    expect(paletteRowsNamed(/Approve PR/i)).toHaveLength(0);
  });

  it("Convert to draft runs from the palette and posts the draft state", async () => {
    const statePath = "/api/v1/pulls/github/acme/widgets/55/github-state";
    mounted = await mountBrowserApp("/pulls/github/acme/widgets/55", {
      overrides: [
        pr55({}),
        (req) => (req.method === "POST" && req.url.pathname === statePath ? jsonResponse({ status: "draft" }) : null),
      ],
    });
    await expect.element(page.getByText("Consolidates theme tokens", { exact: false })).toBeVisible();

    await openPaletteWith("convert to draft");
    await vi.waitFor(() => expect(paletteRowsNamed(/Convert to draft/i).length).toBeGreaterThan(0));

    pressKey("Enter", {}, paletteInput());

    const statePost = await vi.waitFor(() => {
      const post = mounted!.api.requests.find((req) => req.method === "POST" && req.url.pathname === statePath);
      expect(post).toBeTruthy();
      return post!;
    });
    expect(JSON.parse(statePost.bodyText || "{}")).toEqual({ state: "draft" });
  });

  it.each([
    ["the PR is already a draft", { isDraft: true }],
    [
      "the provider lacks the capability",
      { repo: { ...repo, capabilities: { ...capabilities, draft_mutation: false } } },
    ],
    [
      "the operation is unavailable",
      {
        repo: {
          ...repo,
          operations: {
            mark_draft: {
              available: false,
              code: "missing_write_credential",
              unavailable_reason: "No user credential for writes on github.com",
            },
          },
        },
      },
    ],
  ])("Convert to draft is absent from the palette when %s", async (_case, detailOptions) => {
    mounted = await mountBrowserApp("/pulls/github/acme/widgets/55", { overrides: [pr55(detailOptions)] });
    await expect.element(page.getByText("Consolidates theme tokens", { exact: false })).toBeVisible();

    await openPaletteWith("convert to draft");

    expect(paletteRowsNamed(/Convert to draft/i)).toHaveLength(0);
  });

  it("Mark ready for review appears only when the PR is a draft", async () => {
    mounted = await mountBrowserApp("/pulls/github/acme/widgets/42");
    await expect.element(page.getByText("Adds Playwright smoke tests", { exact: false })).toBeVisible();

    await openPaletteWith("ready for review");

    // Non-draft PR; the action should be filtered out by `when`.
    expect(paletteRowsNamed(/Mark ready for review/i)).toHaveLength(0);
  });
});

describe("pane layout palette commands", () => {
  vi.setConfig({ testTimeout: 20_000 });

  let mounted: MountedBrowserApp | null = null;

  beforeEach(async () => {
    await page.viewport(1280, 900);
  });

  afterEach(async () => {
    mounted?.unmount();
    mounted = null;
    localStorage.clear();
    await resetKeyboardModuleState();
  });

  // Leaves on screen. A leaf whose panes are all unavailable (no workspace here)
  // stays in the DOM, hidden, so it does not count.
  function visibleLeaves(): HTMLElement[] {
    return Array.from(document.querySelectorAll<HTMLElement>(".tabbed-panel-leaf")).filter(
      (leaf) => leaf.closest("[hidden]") === null,
    );
  }

  async function runCommand(query: string, pattern: RegExp): Promise<void> {
    await openPaletteWith(query);
    await vi.waitFor(() => expect(paletteRowsNamed(pattern).length).toBeGreaterThan(0));
    pressKey("Enter", {}, paletteInput());
  }

  it("splits the active pane out of its leaf and resets back", async () => {
    mounted = await mountBrowserApp("/pulls/github/acme/widgets/42");
    await expect.element(page.getByText("Adds Playwright smoke tests", { exact: false })).toBeVisible();

    // Conversation and files share a leaf by default, so nothing is split yet.
    expect(visibleLeaves()).toHaveLength(1);

    await runCommand("split pane right", /Split pane right/i);
    await vi.waitFor(() => expect(visibleLeaves()).toHaveLength(2));

    // Reset is surface-scoped and is the only way back to the default tree once
    // panes have been rearranged.
    await runCommand("reset pane layout", /Reset pane layout/i);
    await vi.waitFor(() => expect(visibleLeaves()).toHaveLength(1));
  });

  it("offers Maximize and Restore according to the current zoom", async () => {
    mounted = await mountBrowserApp("/pulls/github/acme/widgets/42");
    await expect.element(page.getByText("Adds Playwright smoke tests", { exact: false })).toBeVisible();

    await openPaletteWith("pane");
    await vi.waitFor(() => expect(paletteRowsNamed(/Maximize pane/i).length).toBeGreaterThan(0));
    expect(paletteRowsNamed(/Restore pane size/i)).toHaveLength(0);

    // Run it from the palette already open rather than reopening: the toggle
    // that opens the palette also closes it.
    const input = paletteInput();
    input.value = "maximize pane";
    input.dispatchEvent(new Event("input", { bubbles: true }));
    await vi.waitFor(() => expect(paletteRowsNamed(/Maximize pane/i).length).toBeGreaterThan(0));
    pressKey("Enter", {}, paletteInput());

    await vi.waitFor(() => {
      const zoom = document.querySelector<HTMLElement>("[data-testid='pane-toggle-zoom']");
      expect(zoom?.getAttribute("aria-pressed")).toBe("true");
    });

    // The pair swaps rather than both showing: the zoom is a single toggle.
    await openPaletteWith("pane");
    await vi.waitFor(() => expect(paletteRowsNamed(/Restore pane size/i).length).toBeGreaterThan(0));
    expect(paletteRowsNamed(/Maximize pane/i)).toHaveLength(0);
  });

  it("does not offer pane commands while the layout is flattened", async () => {
    // Below the flatten width every structural edit is disabled, so the palette
    // must not be a back door into rearranging a tree that is not on screen.
    mounted = await mountBrowserApp("/pulls/github/acme/widgets/42");
    await expect.element(page.getByText("Adds Playwright smoke tests", { exact: false })).toBeVisible();
    await page.viewport(560, 900);
    await vi.waitFor(() => expect(document.querySelector("[data-testid='pane-toggle-zoom']")).toBeNull());

    await openPaletteWith("pane");

    expect(paletteRowsNamed(/Split pane right/i)).toHaveLength(0);
    expect(paletteRowsNamed(/Maximize pane/i)).toHaveLength(0);
    expect(paletteRowsNamed(/Reset pane layout/i)).toHaveLength(0);
  });

  it("does not offer pane commands on a list with nothing selected", async () => {
    // The page is a pane surface but has no layout mounted, so a command would
    // rearrange a tree that only a future selection will render.
    mounted = await mountBrowserApp("/pulls");
    await vi.waitFor(() => expect(document.querySelector(".detail-pane-layout")).toBeNull());

    await openPaletteWith("pane");

    expect(paletteRowsNamed(/Split pane right/i)).toHaveLength(0);
    expect(paletteRowsNamed(/Reset pane layout/i)).toHaveLength(0);
  });

  it("does not offer pane commands outside a pane surface", async () => {
    // The Workspaces tab has its own tree with its own drag scope; detail pane
    // commands must not reach it.
    mounted = await mountBrowserApp("/workspaces");

    await openPaletteWith("pane");

    expect(paletteRowsNamed(/Split pane right/i)).toHaveLength(0);
    expect(paletteRowsNamed(/Maximize pane/i)).toHaveLength(0);
    expect(paletteRowsNamed(/Reset pane layout/i)).toHaveLength(0);
  });
});
