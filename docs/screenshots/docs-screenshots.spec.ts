import { expect, test, type Locator, type Page } from "@playwright/test";
import { execFile } from "node:child_process";
import { mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import { promisify } from "node:util";
import { deflateRawSync } from "node:zlib";

import {
  startIsolatedE2EServerWithOptions,
  startIsolatedWorkspaceE2EServerWithOptions,
} from "../../frontend/tests/e2e-full/support/e2eServer";

const outputDir = process.env.KENN_FORGE_DOCS_SCREENSHOT_DIR;
// Constant capture clock so relative timestamps, activity windows, and seeded
// fixtures produce identical SVG bytes across dates and commits. Never derive
// this from wall-clock time or DOCS_SCREENSHOTS_DATE.
const fixedCaptureNow = "2026-04-28T12:00:00Z";
const fixedCaptureNowMs = Date.parse(fixedCaptureNow);
const execFileAsync = promisify(execFile);
let syntheticDocsRoot: string | null = null;
let syntheticDocsRegistered = false;

type ThemeName = "light" | "dark";

const syntheticCodexTranscript = [
  "› Implement in-flight request coalescing for the widget cache.",
  "",
  "• Inspected",
  "  └ cache.mjs",
  "  └ cache.test.mjs",
  "",
  "• Implemented in-flight request coalescing.",
  "  └ Concurrent loads share one request.",
  "  └ Failed requests clear so later calls retry.",
  "",
  "Test result: node --test — 3 passed, 0 failed.",
].join("\n");

const syntheticCodexPalettes = {
  light: {
    background: "oklch(97.5% 0.008 250)",
    foreground: "oklch(30% 0.025 255)",
    promptBackground: "oklch(93.5% 0.012 250)",
    promptBorder: "oklch(83% 0.02 250)",
    promptMarker: "oklch(27% 0.025 255)",
    promptText: "oklch(52% 0.025 250)",
    model: "oklch(47% 0.105 80)",
    separator: "oklch(63% 0.02 250)",
    workingDirectory: "oklch(48% 0.085 150)",
  },
  dark: {
    background: "#0d1117",
    foreground: "#c9d1d9",
    promptBackground: "#343941",
    promptBorder: "#444b55",
    promptMarker: "#f0f3f6",
    promptText: "#9da4ad",
    model: "#f6e2b7",
    separator: "#6e7681",
    workingDirectory: "#abdfa7",
  },
} as const;

type CaptureCase = {
  name:
    | "docs-workspace"
    | "maintainer-overview"
    | "issue-triager"
    | "code-reviewer"
    | "code-reviewer-agent-launch"
    | "repository-source"
    | "repository-security"
    | "repository-security-modal"
    | "workspace-codex-session"
    | "workspace-pr-details"
    | "mobile-workspace-session"
    | "settings-overview"
    | "worklist"
    | "pull-list-bulk-actions"
    | "activity-threaded"
    | "first-run";
  theme: ThemeName;
  path: string;
  viewport?: { width: number; height: number };
  readySelector: string;
  readyText: string;
  requiredSelector?: string;
  requiredButtonName?: string;
  loadingText?: RegExp;
  waitForSync?: boolean;
  prepare?: (page: Page, baseURL: string) => Promise<void>;
  afterReady?: (page: Page, theme: ThemeName) => Promise<void>;
  description: string;
};

async function openCodexLaunchMenu(page: Page): Promise<void> {
  await page.getByRole("button", { name: "Create Workspace options" }).click();
  await expect(page.getByRole("menuitem", { name: "Codex" })).toBeVisible();
}

async function showRepositorySecurityOverview(page: Page): Promise<void> {
  await page.locator(".repo-page__sort-dropdown").getByRole("button", { name: "Name" }).click();
  await page.locator(".kit-filter-dropdown__panel").getByRole("button", { name: "Security severity" }).click();
  await expect(page.locator(".repo-card").first()).toContainText("4 vulnerabilities");
}

async function showRepositorySecurityModal(page: Page): Promise<void> {
  await showRepositorySecurityOverview(page);
  const widgetsCard = page
    .locator(".repo-card")
    .filter({ has: page.getByRole("button", { name: /acme\s*\/\s*widgets/ }) })
    .first();
  await widgetsCard.getByRole("button", { name: /4 vulnerabilities/ }).click();
  const dialog = page.getByRole("dialog", { name: /Security alerts for acme\/widgets/ });
  await expect(dialog).toBeVisible();
  await expect(dialog).toContainText("CVE-2026-1042");
  await expect(dialog.getByText(/Loading security alerts/i)).toHaveCount(0);
}

async function registerSyntheticDocsFolder(page: Page, baseURL: string): Promise<void> {
  if (syntheticDocsRegistered) return;
  if (!syntheticDocsRoot) throw new Error("synthetic Docs root was not created");
  const response = await page.request.post(`${baseURL}/api/v1/docs/folders`, {
    data: {
      id: "engineering",
      name: "Engineering",
      path: syntheticDocsRoot,
    },
  });
  expect(response.status()).toBe(201);
  syntheticDocsRegistered = true;
}

const syntheticWorklist = {
  title: "Review queue for this week",
  recipe: [
    "Open pull requests and issues in acme/widgets and acme/tools that need a maintainer this week.",
    "Ready to merge: approved pull requests with passing CI.",
    "Needs review: open pull requests waiting on a maintainer.",
    "Needs a reply: open issues with no maintainer response.",
  ].join("\n"),
  created_by: "Codex",
  items: [
    {
      item: { type: "pr", provider: "github", platform_host: "github.com", owner: "acme", name: "widgets", number: 1 },
      score: 9,
      section: "Ready to merge",
      note: "Approved with passing CI. Adds a cache in front of widget lookups and invalidates it on update.",
    },
    {
      item: { type: "pr", provider: "github", platform_host: "github.com", owner: "acme", name: "tools", number: 1 },
      score: 7,
      section: "Ready to merge",
      note: "Small, self-contained parser with tests.",
      caveat: "Check the new flag names against the CLI docs.",
      caveat_level: "info",
    },
    {
      item: { type: "pr", provider: "github", platform_host: "github.com", owner: "acme", name: "widgets", number: 2 },
      score: 8,
      section: "Needs review",
      note: "Fixes intermittent event loop hangs under load.",
      caveat: "Conflicts with main. Ask the author to rebase before reviewing.",
      caveat_level: "warning",
    },
    {
      item: { type: "pr", provider: "github", platform_host: "github.com", owner: "acme", name: "widgets", number: 7 },
      score: 5,
      section: "Needs review",
      note: "Patch release of a transitive dependency.",
    },
    {
      item: { type: "issue", provider: "github", platform_host: "github.com", owner: "acme", name: "widgets", number: 13 },
      score: 10,
      section: "Needs a reply",
      note: "Reports prototype pollution in option merging.",
      caveat: "Confirm the affected versions before replying in public.",
      caveat_level: "critical",
    },
    {
      item: { type: "issue", provider: "github", platform_host: "github.com", owner: "acme", name: "widgets", number: 10 },
      score: 6,
      section: "Needs a reply",
      note: "Includes reproduction steps. Needs a triage label.",
    },
    {
      item: { type: "issue", provider: "github", platform_host: "github.com", owner: "acme", name: "tools", number: 5 },
      score: 4,
      section: "Needs a reply",
      note: "Feature request with a proposed file format.",
    },
  ],
};

type WorklistItemResponse = {
  repo: { provider: string; platform_host: string; platform_repo_id?: number; bitbucket_repository_uuid?: string };
  item_type: string;
  number: number;
};

// Imports the synthetic list through the same endpoint a shared worklist link
// uses, then marks one item handled so the rail shows a dimmed, checked row.
async function ensureSyntheticWorklist(page: Page, baseURL: string): Promise<void> {
  const fragment = `v1.${deflateRawSync(Buffer.from(JSON.stringify(syntheticWorklist))).toString("base64url")}`;
  const importResponse = await page.request.post(`${baseURL}/api/v1/worklists/import`, { data: { fragment } });
  if (importResponse.status() !== 200) {
    throw new Error(`POST worklist import returned ${importResponse.status()}: ${await importResponse.text()}`);
  }
  const imported = (await importResponse.json()) as { worklist_id: number; skipped_count: number };
  expect(imported.skipped_count).toBe(0);

  const listResponse = await page.request.get(`${baseURL}/api/v1/worklists/${imported.worklist_id}`);
  if (listResponse.status() !== 200) {
    throw new Error(`GET worklist returned ${listResponse.status()}: ${await listResponse.text()}`);
  }
  const list = (await listResponse.json()) as { items: WorklistItemResponse[] };
  const handled = list.items.find((item) => item.item_type === "pr" && item.number === 7);
  if (!handled) throw new Error("synthetic worklist is missing its handled item");
  const markResponse = await page.request.post(`${baseURL}/api/v1/worklists/${imported.worklist_id}/handled`, {
    data: {
      handled: true,
      items: [
        {
          provider: handled.repo.provider,
          platform_host: handled.repo.platform_host,
          platform_repo_id: handled.repo.platform_repo_id,
          item_type: handled.item_type,
          number: handled.number,
        },
      ],
    },
  });
  if (markResponse.status() !== 200) {
    throw new Error(`POST worklist handled returned ${markResponse.status()}: ${await markResponse.text()}`);
  }
}

async function showWorklistItem(page: Page): Promise<void> {
  const rail = page.getByRole("region", { name: "Review queue for this week items" });
  await rail.getByRole("button", { name: "Add widget caching layer" }).click();
  await expect(page.getByRole("region", { name: "Worklist item context" })).toContainText("Approved with passing CI");
  await expect(page.locator(".worklist-detail .pull-detail .detail-title")).toContainText("Add widget caching layer");
  await expect(page.getByText(/Loading discussion/i)).toHaveCount(0);
  await waitForIdleSync(page);
}

async function embedSyntheticCodexTranscript(workspace: Locator, theme: ThemeName): Promise<void> {
  const terminal = workspace.locator(".terminal-container:visible").first();
  await expect(terminal).toBeVisible();
  await terminal.evaluate((element, { transcript, palette }) => {
    const existing = element.querySelector(".docs-codex-transcript");
    if (existing) existing.remove();

    const content = document.createElement("div");
    content.className = "docs-codex-transcript";
    content.setAttribute("aria-label", "Synthetic Codex session transcript");
    content.style.cssText = [
      "position: absolute",
      "inset: 0",
      "z-index: 3",
      "box-sizing: border-box",
      "overflow: hidden",
      `background: ${palette.background}`,
      `color: ${palette.foreground}`,
      'font-family: "MesloLGS NF", "SF Mono", Menlo, Consolas, monospace',
      "font-size: 12.5px",
      "line-height: 1.4",
      "display: flex",
      "flex-direction: column",
    ].join("; ");

    const output = document.createElement("pre");
    output.textContent = transcript;
    output.style.cssText = [
      "box-sizing: border-box",
      "flex: 1 1 auto",
      "min-height: 0",
      "margin: 0",
      "padding: 14px 22px 6px",
      "overflow: hidden",
      "color: inherit",
      "font: inherit",
      "white-space: pre-wrap",
    ].join("; ");

    const composer = document.createElement("div");
    composer.setAttribute("aria-label", "Codex prompt composer");
    composer.style.cssText = ["box-sizing: border-box", "flex: 0 0 auto", "margin: 0 12px 10px"].join("; ");

    const prompt = document.createElement("div");
    prompt.style.cssText = [
      "box-sizing: border-box",
      "display: flex",
      "align-items: center",
      "gap: 10px",
      "min-height: 44px",
      "padding: 10px 14px",
      `border: 1px solid ${palette.promptBorder}`,
      `background: ${palette.promptBackground}`,
    ].join("; ");

    const promptMarker = document.createElement("span");
    promptMarker.textContent = "›";
    promptMarker.style.cssText = `color: ${palette.promptMarker}; font-weight: 700`;

    const promptText = document.createElement("span");
    promptText.textContent = "Summarize recent commits";
    promptText.style.cssText = `color: ${palette.promptText}`;
    prompt.append(promptMarker, promptText);

    const status = document.createElement("div");
    status.setAttribute("aria-label", "Codex model and workspace status");
    status.style.cssText = [
      "display: flex",
      "align-items: center",
      "gap: 8px",
      "padding: 3px 14px 0",
      "font-size: 12.5px",
      "line-height: 1.4",
    ].join("; ");

    const model = document.createElement("span");
    model.textContent = "gpt-5.6-sol high";
    model.style.cssText = `color: ${palette.model}`;

    const separator = document.createElement("span");
    separator.textContent = "·";
    separator.style.cssText = `color: ${palette.separator}`;

    const workingDirectory = document.createElement("span");
    workingDirectory.textContent = "~/src/kenn-io/forge";
    workingDirectory.style.cssText = `color: ${palette.workingDirectory}`;
    status.append(model, separator, workingDirectory);

    composer.append(prompt, status);
    content.append(output, composer);
    element.appendChild(content);
  }, { transcript: syntheticCodexTranscript, palette: syntheticCodexPalettes[theme] });
}

async function showCodexWorkspace(page: Page, theme: ThemeName): Promise<void> {
  const row = page.locator(".workspace-list-sidebar .ws-row", { hasText: "Add widget caching layer" });
  await row.click();
  await expect(row).toHaveClass(/\bselected\b/);
  const workspace = page.locator(".terminal-view");
  const codexTab = workspace.getByRole("region", { name: "Workflow panes" }).getByRole("tab", { name: "Codex" });
  await expect(codexTab).toBeVisible();
  await codexTab.click();
  await expect(codexTab).toHaveAttribute("aria-selected", "true");
  await embedSyntheticCodexTranscript(workspace, theme);
}

async function showWorkspacePRDetails(page: Page, theme: ThemeName): Promise<void> {
  await showCodexWorkspace(page, theme);

  const prButton = page.locator(".terminal-view").getByRole("button", { name: "PR", exact: true });
  await prButton.click();
  await expect(prButton).toHaveClass(/\bactive\b/);
  await expect(page.locator(".right-sidebar .pull-detail .detail-title")).toContainText("Add widget caching layer");
  await expect(page.getByText(/Loading discussion/i)).toHaveCount(0);
  await waitForIdleSync(page);
}

async function showMobileCodexWorkspace(page: Page, theme: ThemeName): Promise<void> {
  await page.getByRole("button", { name: /^Open workspace Add widget caching layer/ }).click();
  await expect(page).toHaveURL(/\/m\/workspaces\/local\//);

  const workspace = page.getByRole("region", { name: "Workspace terminal" });
  await expect(workspace).toBeVisible();
  const sessionSwitcher = workspace.getByRole("combobox", { name: /Terminal session/ });
  await expect(sessionSwitcher).toContainText("Codex");

  const terminal = workspace.locator(".terminal-container:visible").first();
  await expect(terminal).toBeVisible();
  await terminal.evaluate(
    (element, { transcript, palette }) => {
      const existing = element.querySelector(".docs-mobile-codex-transcript");
      if (existing) existing.remove();

      const output = document.createElement("pre");
      output.className = "docs-mobile-codex-transcript";
      output.setAttribute("aria-label", "Synthetic Codex session transcript");
      output.textContent = transcript;
      output.style.cssText = [
        "position: absolute",
        "inset: 0",
        "z-index: 3",
        "box-sizing: border-box",
        "margin: 0",
        "padding: 16px 14px",
        "overflow: hidden",
        `background: ${palette.background}`,
        `color: ${palette.foreground}`,
        'font-family: "MesloLGS NF", "SF Mono", Menlo, Consolas, monospace',
        "font-size: 11.5px",
        "line-height: 1.45",
        "white-space: pre-wrap",
      ].join("; ");
      element.appendChild(output);
    },
    { transcript: syntheticCodexTranscript, palette: syntheticCodexPalettes[theme] },
  );

  await workspace.getByRole("button", { name: "Open terminal composer" }).click();
  const composer = workspace.getByRole("textbox", { name: "Terminal command" });
  await composer.fill("Summarize recent commits");
  await expect(composer).toHaveValue("Summarize recent commits");
  // The terminal refits after the composer opens. Until then its viewport
  // overlaps the composer, and print export paints it over the composer.
  const composerForm = workspace.locator(".mobile-workspace-terminal__composer");
  await expect
    .poll(async () => {
      const [viewportBox, composerBox] = await Promise.all([
        terminal.locator(".xterm-viewport").boundingBox(),
        composerForm.boundingBox(),
      ]);
      return viewportBox && composerBox ? viewportBox.y + viewportBox.height <= composerBox.y : false;
    })
    .toBe(true);
  await terminal.evaluate((element) => {
    element.classList.add("docs-hide-xterm");
  });
}

async function showActivityCodexWorkspace(page: Page, theme: ThemeName): Promise<void> {
  const prRow = page
    .locator(".activity-row")
    .filter({ has: page.locator(".badge", { hasText: "PR" }) })
    .filter({ hasText: "Add widget caching layer" })
    .first();
  await prRow.click();

  const detail = page.locator(".activity-detail");
  await expect(page.locator(".activity-shell.activity-shell--split")).toBeVisible();
  await expect(detail.locator(".detail-title")).toContainText("Add widget caching layer");

  const workspace = page.locator(".detail-pane-workspace-slot .workspace-host-wrapper");
  await expect(workspace).toBeVisible();
  const workflow = workspace.getByRole("region", { name: "Workflow panes" });
  const codexTab = workflow.getByRole("tab", { name: "Codex" });
  await expect(codexTab).toBeVisible();
  await codexTab.click();
  await expect(codexTab).toHaveAttribute("aria-selected", "true");
  await expect(workspace.locator(".terminal-view")).toBeVisible();
  await embedSyntheticCodexTranscript(workspace, theme);
  await waitForIdleSync(page);
}

async function showPullSelectionMenu(page: Page): Promise<void> {
  const rows = page.locator(".pr-list-row");
  await rows.filter({ hasText: "Add widget caching layer" }).click();
  await expect(page.locator(".pull-detail .detail-title")).toContainText("Add widget caching layer");
  await rows.filter({ hasText: "Add CLI flag parser" }).click({ modifiers: ["ControlOrMeta"] });
  await rows.filter({ hasText: "Bump lodash" }).click({ modifiers: ["ControlOrMeta"] });
  await expect(page.locator(".pr-list-row.multi-selected")).toHaveCount(3);
  await rows.filter({ hasText: "Bump lodash" }).click({ button: "right" });
  await expect(page.getByRole("menuitem", { name: /^Merge\b/ })).toBeVisible();
  await waitForIdleSync(page);
}

async function showThreadedActivity(page: Page): Promise<void> {
  const trigger = page.locator(".activity-feed .kit-filter-dropdown__btn");
  const panel = page.locator(".kit-filter-dropdown__panel");
  await trigger.click();
  await expect(panel).toBeVisible();
  await panel.getByRole("button", { name: "Threaded", exact: true }).click();
  await page.keyboard.press("Escape");
  await expect(panel).toBeHidden();
  await trigger.blur();
  await expect(page.locator(".threaded-view .repo-header").first()).toBeVisible();
  await waitForIdleSync(page);
}

const cases: CaptureCase[] = [
  {
    name: "issue-triager",
    theme: "light",
    path: "/issues/github/acme/widgets/10",
    readySelector: ".issue-detail .detail-title",
    readyText: "Widget rendering broken on Safari",
    requiredButtonName: "Create Workspace",
    loadingText: /Loading comments/i,
    waitForSync: true,
    description: "Issue triage view with the newest issue context first and a workspace action in the detail pane.",
  },
  {
    name: "issue-triager",
    theme: "dark",
    path: "/issues/github/acme/widgets/10",
    readySelector: ".issue-detail .detail-title",
    readyText: "Widget rendering broken on Safari",
    requiredButtonName: "Create Workspace",
    loadingText: /Loading comments/i,
    waitForSync: true,
    description:
      "Issue triage view in dark mode with the newest issue context first and a workspace action in the detail pane.",
  },
  {
    name: "code-reviewer",
    theme: "light",
    path: "/pulls/github/acme/widgets/1",
    readySelector: ".pull-detail .detail-title",
    readyText: "Add widget caching layer",
    requiredButtonName: "Create Workspace",
    loadingText: /Loading discussion/i,
    waitForSync: true,
    description:
      "Code review view with recent PR activity, review state, CI context, and workspace creation in one pane.",
  },
  {
    name: "code-reviewer",
    theme: "dark",
    path: "/pulls/github/acme/widgets/1",
    readySelector: ".pull-detail .detail-title",
    readyText: "Add widget caching layer",
    requiredButtonName: "Create Workspace",
    loadingText: /Loading discussion/i,
    waitForSync: true,
    description:
      "Code review view in dark mode with recent PR activity, review state, CI context, and workspace creation in one pane.",
  },
  {
    name: "code-reviewer-agent-launch",
    theme: "light",
    path: "/pulls/github/acme/widgets/1",
    readySelector: ".pull-detail .detail-title",
    readyText: "Add widget caching layer",
    loadingText: /Loading discussion/i,
    waitForSync: true,
    prepare: configureSyntheticCodexAgent,
    afterReady: openCodexLaunchMenu,
    description: "Code review view with the Create Workspace menu open to launch a configured Codex agent.",
  },
  {
    name: "code-reviewer-agent-launch",
    theme: "dark",
    path: "/pulls/github/acme/widgets/1",
    readySelector: ".pull-detail .detail-title",
    readyText: "Add widget caching layer",
    loadingText: /Loading discussion/i,
    waitForSync: true,
    prepare: configureSyntheticCodexAgent,
    afterReady: openCodexLaunchMenu,
    description:
      "Code review view in dark mode with the Create Workspace menu open to launch a configured Codex agent.",
  },
  {
    name: "repository-source",
    theme: "light",
    path: "/repo/browser?provider=github&repo_path=acme%2Fwidgets&ref_type=branch&ref_name=main&path=README.md&mode=preview",
    readySelector: ".repo-browser__path",
    readyText: "README.md",
    requiredSelector: ".repo-browser__markdown",
    loadingText: /Loading repository|Loading file|Loading history/i,
    description: "Repository source browser with the selected branch, file tree, rendered Markdown, and file history.",
  },
  {
    name: "repository-source",
    theme: "dark",
    path: "/repo/browser?provider=github&repo_path=acme%2Fwidgets&ref_type=branch&ref_name=main&path=README.md&mode=preview",
    readySelector: ".repo-browser__path",
    readyText: "README.md",
    requiredSelector: ".repo-browser__markdown",
    loadingText: /Loading repository|Loading file|Loading history/i,
    description:
      "Repository source browser in dark mode with the selected branch, file tree, rendered Markdown, and file history.",
  },
  {
    name: "repository-security",
    theme: "light",
    path: "/repos",
    readySelector: ".repo-page",
    readyText: "Open vulnerabilities",
    requiredSelector: ".repo-card",
    loadingText: /Loading repositories/i,
    afterReady: showRepositorySecurityOverview,
    description:
      "Repositories overview sorted by Security severity with the Open vulnerabilities counter, Security filter menu, per-repository vulnerability breakdowns, and explicit unavailable states.",
  },
  {
    name: "repository-security",
    theme: "dark",
    path: "/repos",
    readySelector: ".repo-page",
    readyText: "Open vulnerabilities",
    requiredSelector: ".repo-card",
    loadingText: /Loading repositories/i,
    afterReady: showRepositorySecurityOverview,
    description:
      "Repositories overview in dark mode sorted by Security severity with the Open vulnerabilities counter, Security filter menu, per-repository vulnerability breakdowns, and explicit unavailable states.",
  },
  {
    name: "repository-security-modal",
    theme: "light",
    path: "/repos",
    readySelector: ".repo-page",
    readyText: "Open vulnerabilities",
    requiredSelector: ".repo-card",
    loadingText: /Loading repositories/i,
    afterReady: showRepositorySecurityModal,
    description:
      "Repository security alerts modal showing severity badges, CVE and GHSA identifiers, scanner source, affected package and manifest path, and patched versions.",
  },
  {
    name: "repository-security-modal",
    theme: "dark",
    path: "/repos",
    readySelector: ".repo-page",
    readyText: "Open vulnerabilities",
    requiredSelector: ".repo-card",
    loadingText: /Loading repositories/i,
    afterReady: showRepositorySecurityModal,
    description:
      "Repository security alerts modal in dark mode showing severity badges, CVE and GHSA identifiers, scanner source, affected package and manifest path, and patched versions.",
  },
  {
    name: "docs-workspace",
    theme: "light",
    path: "/docs?folder=engineering&doc=README.md",
    readySelector: ".docs-detail",
    readyText: "Engineering notes",
    requiredButtonName: "Edit",
    loadingText: /Loading folders|Loading document|Loading tree/i,
    prepare: registerSyntheticDocsFolder,
    description: "Docs workspace with a registered folder, Markdown file tree, rendered document, and outline.",
  },
  {
    name: "docs-workspace",
    theme: "dark",
    path: "/docs?folder=engineering&doc=README.md",
    readySelector: ".docs-detail",
    readyText: "Engineering notes",
    requiredButtonName: "Edit",
    loadingText: /Loading folders|Loading document|Loading tree/i,
    prepare: registerSyntheticDocsFolder,
    description:
      "Docs workspace in dark mode with a registered folder, Markdown file tree, rendered document, and outline.",
  },
  {
    name: "worklist",
    theme: "light",
    path: "/worklists",
    readySelector: ".worklist-title-row",
    readyText: "Review queue for this week",
    waitForSync: true,
    prepare: ensureSyntheticWorklist,
    afterReady: showWorklistItem,
    description:
      "Worklists with an agent-ranked review queue grouped by section, one handled row, and the selected pull request open beside it.",
  },
  {
    name: "worklist",
    theme: "dark",
    path: "/worklists",
    readySelector: ".worklist-title-row",
    readyText: "Review queue for this week",
    waitForSync: true,
    prepare: ensureSyntheticWorklist,
    afterReady: showWorklistItem,
    description:
      "Worklists in dark mode with an agent-ranked review queue grouped by section, one handled row, and the selected pull request open beside it.",
  },
  {
    name: "pull-list-bulk-actions",
    theme: "light",
    path: "/pulls",
    readySelector: ".pull-list",
    readyText: "Add widget caching layer",
    waitForSync: true,
    afterReady: showPullSelectionMenu,
    description: "Pull request list with three selected rows and the selection's action menu open, including Merge.",
  },
  {
    name: "pull-list-bulk-actions",
    theme: "dark",
    path: "/pulls",
    readySelector: ".pull-list",
    readyText: "Add widget caching layer",
    waitForSync: true,
    afterReady: showPullSelectionMenu,
    description:
      "Pull request list in dark mode with three selected rows and the selection's action menu open, including Merge.",
  },
  {
    name: "activity-threaded",
    theme: "light",
    path: "/",
    readySelector: ".activity-feed",
    readyText: "Add widget caching layer",
    loadingText: /Loading activity/i,
    waitForSync: true,
    afterReady: showThreadedActivity,
    description: "Threaded Activity with events grouped under their pull request or issue, by repository.",
  },
  {
    name: "activity-threaded",
    theme: "dark",
    path: "/",
    readySelector: ".activity-feed",
    readyText: "Add widget caching layer",
    loadingText: /Loading activity/i,
    waitForSync: true,
    afterReady: showThreadedActivity,
    description:
      "Threaded Activity in dark mode with events grouped under their pull request or issue, by repository.",
  },
  {
    name: "workspace-codex-session",
    theme: "light",
    path: "/workspaces",
    readySelector: ".workspace-list-sidebar",
    readyText: "Add widget caching layer",
    waitForSync: true,
    prepare: ensureSyntheticCodexWorkspace,
    afterReady: showCodexWorkspace,
    description: "Workspaces view with the pull request worktree selected and its Codex session available.",
  },
  {
    name: "workspace-codex-session",
    theme: "dark",
    path: "/workspaces",
    readySelector: ".workspace-list-sidebar",
    readyText: "Add widget caching layer",
    waitForSync: true,
    prepare: ensureSyntheticCodexWorkspace,
    afterReady: showCodexWorkspace,
    description:
      "Workspaces view in dark mode with the pull request worktree selected and its Codex session available.",
  },
  {
    name: "workspace-pr-details",
    theme: "light",
    path: "/workspaces",
    readySelector: ".workspace-list-sidebar",
    readyText: "Add widget caching layer",
    waitForSync: true,
    prepare: ensureSyntheticCodexWorkspace,
    afterReady: showWorkspacePRDetails,
    description:
      "Workspaces view with a pull request worktree, its Codex session, and the linked PR open in the right sidebar.",
  },
  {
    name: "workspace-pr-details",
    theme: "dark",
    path: "/workspaces",
    readySelector: ".workspace-list-sidebar",
    readyText: "Add widget caching layer",
    waitForSync: true,
    prepare: ensureSyntheticCodexWorkspace,
    afterReady: showWorkspacePRDetails,
    description:
      "Workspaces view in dark mode with a pull request worktree, its Codex session, and the linked PR open in the right sidebar.",
  },
  {
    name: "mobile-workspace-session",
    theme: "light",
    path: "/m/workspaces",
    viewport: { width: 390, height: 844 },
    readySelector: ".mobile-workspace-list",
    readyText: "Add widget caching layer",
    prepare: ensureSyntheticCodexWorkspace,
    afterReady: showMobileCodexWorkspace,
    description: "Phone workspace with Codex selected, terminal output visible, and the touch composer open.",
  },
  {
    name: "mobile-workspace-session",
    theme: "dark",
    path: "/m/workspaces",
    viewport: { width: 390, height: 844 },
    readySelector: ".mobile-workspace-list",
    readyText: "Add widget caching layer",
    prepare: ensureSyntheticCodexWorkspace,
    afterReady: showMobileCodexWorkspace,
    description:
      "Phone workspace in dark mode with Codex selected, terminal output visible, and the touch composer open.",
  },
  {
    name: "maintainer-overview",
    theme: "light",
    path: "/",
    readySelector: ".activity-feed",
    readyText: "Add widget caching layer",
    loadingText: /Loading activity/i,
    waitForSync: true,
    prepare: ensureSyntheticCodexWorkspace,
    afterReady: showActivityCodexWorkspace,
    description:
      "Activity with a selected pull request, its live workspace, and the workspace's selected Codex session.",
  },
  {
    name: "maintainer-overview",
    theme: "dark",
    path: "/",
    readySelector: ".activity-feed",
    readyText: "Add widget caching layer",
    loadingText: /Loading activity/i,
    waitForSync: true,
    prepare: ensureSyntheticCodexWorkspace,
    afterReady: showActivityCodexWorkspace,
    description:
      "Activity in dark mode with a selected pull request, its live workspace, and the workspace's selected Codex session.",
  },
  {
    name: "settings-overview",
    theme: "light",
    path: "/settings?section=settings-repositories",
    readySelector: ".settings-page",
    readyText: "Repositories",
    requiredSelector: ".settings-panel:not([hidden])",
    requiredButtonName: "Add repositories…",
    loadingText: /Loading settings/i,
    description: "Settings with its searchable category menu and configured repository controls.",
  },
  {
    name: "settings-overview",
    theme: "dark",
    path: "/settings?section=settings-repositories",
    readySelector: ".settings-page",
    readyText: "Repositories",
    requiredSelector: ".settings-panel:not([hidden])",
    requiredButtonName: "Add repositories…",
    loadingText: /Loading settings/i,
    description: "Settings in dark mode with its searchable category menu and configured repository controls.",
  },
];

const firstRunCases: CaptureCase[] = [
  {
    name: "first-run",
    theme: "light",
    path: "/",
    readySelector: ".onboarding",
    readyText: "Which repositories do you work on?",
    requiredSelector: ".provider-readiness",
    requiredButtonName: "Continue with GitHub",
    description:
      "First-run code forge readiness with an authenticated synthetic GitHub account and other provider paths.",
  },
  {
    name: "first-run",
    theme: "dark",
    path: "/",
    readySelector: ".onboarding",
    readyText: "Which repositories do you work on?",
    requiredSelector: ".provider-readiness",
    requiredButtonName: "Continue with GitHub",
    description:
      "First-run code forge readiness in dark mode with an authenticated synthetic GitHub account and other provider paths.",
  },
];

async function preparePage(page: Page, theme: ThemeName): Promise<void> {
  // Keep captures offline and deterministic so synthetic fixtures never fetch
  // live external avatars (which can embed third-party JPEGs and fail sync-docs-assets.sh).
  await page.route(/^https?:\/\/(?!127\.0\.0\.1\b|localhost\b|\[::1\])/, (route) => route.abort());
  await page.addInitScript(
    ({ themeName, nowMs }) => {
      const OriginalDate = Date;
      const DateProxy = new Proxy(OriginalDate, {
        construct(target, args) {
          return args.length === 0 ? Reflect.construct(target, [nowMs]) : Reflect.construct(target, args);
        },
        apply() {
          return new OriginalDate(nowMs).toString();
        },
        get(target, prop, receiver) {
          if (prop === "now") return () => nowMs;
          return Reflect.get(target, prop, receiver);
        },
      });
      Object.defineProperty(globalThis, "Date", {
        value: DateProxy,
        writable: true,
        configurable: true,
      });
      localStorage.setItem("kenn-forge-theme", themeName);
      localStorage.setItem("kenn-forge-sidebar", "expanded");
    },
    { themeName: theme, nowMs: fixedCaptureNowMs },
  );
}

async function waitForDesktopStatusBarReady(page: Page): Promise<void> {
  const statusBar = page.locator(".kit-status-bar");
  await expect(statusBar).toBeVisible();
  await expect(statusBar.locator(".budget-bars")).toBeVisible();
  const left = statusBar.locator(".kit-status-bar__section--left");
  await expect(left).toContainText(/[1-9]\d* PRs/);
  await expect(left).toContainText(/[1-9]\d* issues/);
  await expect(left).toContainText(/[1-9]\d* code-host repos/);
  const right = statusBar.locator(".kit-status-bar__section--right");
  await expect(right).toContainText(/\b(?:not synced|synced\b)/);
}

async function stabilizePage(page: Page): Promise<void> {
  await page.addStyleTag({
    content: `
      *, *::before, *::after {
        animation: none !important;
        transition: none !important;
        caret-color: transparent !important;
      }
      /* Hide live xterm canvases behind synthetic overlays even if xterm mounts asynchronously. */
      .terminal-container:has(.docs-codex-transcript) .xterm,
      .terminal-container.docs-hide-xterm .xterm {
        visibility: hidden !important;
      }
    `,
  });
}

async function waitForIdleSync(page: Page): Promise<void> {
  const syncButton = page.getByRole("button", { name: "Sync", exact: true });
  const syncingText = page.getByText(/syncing/i);
  const itemSyncIndicator = page.getByRole("status", { name: /syncing/i });
  await expect(async () => {
    await expect(syncButton).toBeEnabled();
    await expect(syncingText).toHaveCount(0);
    await expect(itemSyncIndicator).toHaveCount(0);
    await page.waitForTimeout(250);
    await expect(syncButton).toBeEnabled();
    await expect(syncingText).toHaveCount(0);
    await expect(itemSyncIndicator).toHaveCount(0);
  }).toPass({ timeout: 15_000 });
}

async function configureSyntheticCodexAgent(page: Page, baseURL: string): Promise<void> {
  const desiredAgent = {
    key: "codex",
    label: "Codex",
    command: ["/bin/sh", "-lc", "while :; do sleep 3600; done"],
    enabled: true,
  };
  const currentResponse = await page.request.get(`${baseURL}/api/v1/settings`);
  if (currentResponse.status() !== 200) {
    throw new Error(`GET settings returned ${currentResponse.status()}: ${await currentResponse.text()}`);
  }
  const currentSettings = (await currentResponse.json()) as {
    agents: Array<typeof desiredAgent>;
    launch_targets: Array<{ key: string; available: boolean }>;
  };
  const currentAgent = currentSettings.agents.find((agent) => agent.key === desiredAgent.key);
  if (
    currentAgent?.label === desiredAgent.label &&
    currentAgent.enabled === desiredAgent.enabled &&
    JSON.stringify(currentAgent.command) === JSON.stringify(desiredAgent.command)
  ) {
    expect(currentSettings.launch_targets).toEqual(
      expect.arrayContaining([expect.objectContaining({ key: "codex", available: true })]),
    );
    return;
  }

  const response = await page.request.put(`${baseURL}/api/v1/settings`, {
    data: { agents: [desiredAgent] },
  });
  if (response.status() !== 200) {
    throw new Error(`PUT settings returned ${response.status()}: ${await response.text()}`);
  }
  const settings = (await response.json()) as {
    launch_targets: Array<{ key: string; available: boolean }>;
  };
  expect(settings.launch_targets).toEqual(
    expect.arrayContaining([expect.objectContaining({ key: "codex", available: true })]),
  );
}

async function waitForBackendIdleSync(page: Page, baseURL: string): Promise<void> {
  await expect
    .poll(
      async () => {
        const response = await page.request.get(`${baseURL}/api/v1/sync/status`);
        if (response.status() !== 200) {
          throw new Error(`GET sync status returned ${response.status()}: ${await response.text()}`);
        }
        return ((await response.json()) as { running: boolean }).running;
      },
      { timeout: 60_000 },
    )
    .toBe(false);
}

type WorkspaceResponse = {
  id: string;
  status: string;
  error_message?: string | null;
  item_type?: string;
  item_number?: number;
  repo?: {
    provider: string;
    platform_host: string;
    owner: string;
    name: string;
  };
};

async function ensureSyntheticCodexWorkspace(page: Page, baseURL: string): Promise<void> {
  await configureSyntheticCodexAgent(page, baseURL);
  const listResponse = await page.request.get(`${baseURL}/api/v1/workspaces`);
  if (listResponse.status() !== 200) {
    throw new Error(`GET workspaces returned ${listResponse.status()}: ${await listResponse.text()}`);
  }
  const listed = (await listResponse.json()) as { workspaces: WorkspaceResponse[] };
  let workspace = listed.workspaces.find(
    (candidate) =>
      candidate.repo?.provider === "github" &&
      candidate.repo.platform_host === "github.com" &&
      candidate.repo.owner === "acme" &&
      candidate.repo.name === "widgets" &&
      candidate.item_type === "pull_request" &&
      candidate.item_number === 1,
  );

  if (!workspace) {
    const createResponse = await page.request.post(`${baseURL}/api/v1/workspaces`, {
      data: {
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "widgets",
        mr_number: 1,
      },
    });
    if (createResponse.status() !== 202) {
      throw new Error(`POST workspace returned ${createResponse.status()}: ${await createResponse.text()}`);
    }
    workspace = (await createResponse.json()) as WorkspaceResponse;
  }

  for (let attempt = 0; attempt < 100 && workspace.status !== "ready"; attempt += 1) {
    const statusResponse = await page.request.get(`${baseURL}/api/v1/workspaces/${workspace.id}`);
    if (statusResponse.status() !== 200) {
      throw new Error(`GET workspace returned ${statusResponse.status()}: ${await statusResponse.text()}`);
    }
    workspace = (await statusResponse.json()) as WorkspaceResponse;
    if (workspace.status === "error") {
      throw new Error(workspace.error_message ?? `workspace ${workspace.id} failed to become ready`);
    }
    if (workspace.status !== "ready") {
      await new Promise((resolve) => setTimeout(resolve, 100));
    }
  }
  expect(workspace.status).toBe("ready");

  const runtimeResponse = await page.request.get(`${baseURL}/api/v1/workspaces/${workspace.id}/runtime`);
  if (runtimeResponse.status() !== 200) {
    throw new Error(`GET workspace runtime returned ${runtimeResponse.status()}: ${await runtimeResponse.text()}`);
  }
  const runtime = (await runtimeResponse.json()) as { sessions?: Array<{ target_key: string }> };
  if (!(runtime.sessions ?? []).some((session) => session.target_key === "codex")) {
    const launchResponse = await page.request.post(`${baseURL}/api/v1/workspaces/${workspace.id}/runtime/sessions`, {
      data: { target_key: "codex" },
    });
    if (launchResponse.status() !== 200) {
      throw new Error(`POST runtime session returned ${launchResponse.status()}: ${await launchResponse.text()}`);
    }
  }
}

async function removeConfiguredRepositories(page: Page, baseURL: string): Promise<void> {
  const response = await page.request.get(`${baseURL}/api/v1/settings`);
  expect(response.ok()).toBe(true);
  const settings = (await response.json()) as {
    repos: Array<{
      provider: string;
      platform_host: string;
      owner: string;
      name: string;
    }>;
  };
  for (const repo of settings.repos) {
    const removed = await page.request.delete(
      `${baseURL}/api/v1/host/${encodeURIComponent(repo.platform_host)}` +
        `/repo/${encodeURIComponent(repo.provider)}/${encodeURIComponent(repo.owner)}/${encodeURIComponent(repo.name)}`,
      { headers: { "content-type": "application/json" } },
    );
    expect(removed.ok()).toBe(true);
  }
}

async function prepareFirstRunPage(page: Page, baseURL: string): Promise<void> {
  await removeConfiguredRepositories(page, baseURL);
  await page.addInitScript(() => {
    localStorage.removeItem("kenn-forge:first-run-onboarding");
    sessionStorage.removeItem("kenn-forge:first-run-onboarding");
  });
  await page.route("**/api/v1/tooling-status", async (route) => {
    await route.fulfill({
      contentType: "application/json",
      body: JSON.stringify({
        git: { available: true, version: "2.50" },
        gh: { available: true, authenticated: true, host: "github.com", user: "maintainer" },
        glab: { available: false, authenticated: false, host: "gitlab.com" },
      }),
    });
  });
}

function escapeXMLText(value: string): string {
  return value.replaceAll("&", "&amp;").replaceAll("<", "&lt;").replaceAll(">", "&gt;");
}

function normalizeNativeSVG(
  svg: string,
  input: {
    title: string;
    description: string;
    width: number;
    height: number;
  },
): string {
  const svgStart = svg.indexOf("<svg");
  const openingTagEnd = svg.indexOf(">", svgStart);
  if (svgStart < 0 || openingTagEnd < 0) {
    throw new Error("pdftocairo output did not contain an SVG root element");
  }

  const openingTag = svg
    .slice(svgStart, openingTagEnd + 1)
    .replace(/\swidth="[^"]*"/, ` width="${input.width}"`)
    .replace(/\sheight="[^"]*"/, ` height="${input.height}"`)
    .replace(/>$/, ' role="img" aria-labelledby="title desc">');
  const metadata =
    `<title id="title">${escapeXMLText(input.title)}</title>` +
    `<desc id="desc">${escapeXMLText(input.description)}</desc>`;

  return `${svg.slice(0, svgStart)}${openingTag}${metadata}${svg.slice(openingTagEnd + 1).trimEnd()}\n`;
}

async function validateCaptureDOM(page: Page): Promise<void> {
  const captureText = await page.evaluate(() => {
    const attributeNames = ["aria-label", "title", "alt", "placeholder"];
    const attributes = Array.from(document.querySelectorAll("*"), (element) =>
      attributeNames.flatMap((name) => {
        const value = element.getAttribute(name);
        return value ? [value] : [];
      }),
    ).flat();
    const inputValues = Array.from(document.querySelectorAll("input, textarea"), (element) =>
      element instanceof HTMLInputElement || element instanceof HTMLTextAreaElement ? element.value : "",
    ).filter(Boolean);
    return [document.body.innerText, ...attributes, ...inputValues].join("\n");
  });

  if (/\/var\/folders|kenn-forge-e2e-\d+|kenn-forge-docs-capture-/i.test(captureText)) {
    throw new Error("Documentation screenshot contains a private path");
  }
  if (/\bsyncing\b/i.test(captureText)) {
    throw new Error("Documentation screenshot contains a transient syncing state");
  }
}

async function nativeSVGSnapshot(
  page: Page,
  input: {
    title: string;
    description: string;
    width: number;
    height: number;
  },
): Promise<string> {
  const temporaryDir = await mkdtemp(path.join(os.tmpdir(), "kenn-forge-docs-svg-"));
  const pdfPath = path.join(temporaryDir, "capture.pdf");
  const svgPath = path.join(temporaryDir, "capture.svg");

  try {
    await page.evaluate(async () => {
      await document.fonts.ready;
      await new Promise<void>((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve())));
    });
    await validateCaptureDOM(page);
    await page.emulateMedia({ media: "screen" });
    await page.pdf({
      path: pdfPath,
      width: `${input.width}px`,
      height: `${input.height}px`,
      printBackground: true,
      margin: { top: "0", right: "0", bottom: "0", left: "0" },
      pageRanges: "1",
    });
    try {
      await execFileAsync("pdftocairo", ["-svg", "-f", "1", "-l", "1", pdfPath, svgPath]);
    } catch (error) {
      throw new Error("pdftocairo failed; install Poppler to generate documentation screenshots", { cause: error });
    }
    return normalizeNativeSVG(await readFile(svgPath, "utf8"), input);
  } finally {
    await rm(temporaryDir, { recursive: true, force: true });
  }
}

test.describe("docs screenshot export safety", () => {
  test("rejects private paths before text becomes SVG glyphs", async ({ page }) => {
    await page.setContent("<main>Workspace: /var/folders/private/kenn-forge-e2e-123</main>");

    await expect(
      nativeSVGSnapshot(page, {
        title: "unsafe path",
        description: "unsafe path fixture",
        width: 1280,
        height: 820,
      }),
    ).rejects.toThrow(/private path/i);
  });

  test("rejects transient syncing attributes before export", async ({ page }) => {
    await page.setContent('<main><span aria-label="Syncing">Repository activity</span></main>');

    await expect(
      nativeSVGSnapshot(page, {
        title: "unsafe sync state",
        description: "unsafe sync state fixture",
        width: 1280,
        height: 820,
      }),
    ).rejects.toThrow(/syncing/i);
  });

  test("freezes browser Date to fixedCaptureNow without breaking explicit Date parsing", async ({ page }) => {
    await preparePage(page, "light");
    await page.goto("about:blank");
    await page.setContent("<main>clock check</main>");

    const result = await page.evaluate(() => ({
      now: Date.now(),
      noArgISO: new Date().toISOString(),
      parsedISO: new Date("2026-03-28T12:00:00Z").toISOString(),
      isDateInstance: new Date() instanceof Date,
      calledAsFunction: Date(),
    }));
    expect(result.now).toBe(fixedCaptureNowMs);
    expect(result.noArgISO).toBe("2026-04-28T12:00:00.000Z");
    expect(result.parsedISO).toBe("2026-03-28T12:00:00.000Z");
    expect(result.isDateInstance).toBe(true);
    expect(result.calledAsFunction).toContain("2026");
  });
});

async function captureCase(page: Page, baseURL: string, capture: CaptureCase): Promise<void> {
  if (capture.viewport) {
    await page.setViewportSize(capture.viewport);
  }
  await preparePage(page, capture.theme);
  await capture.prepare?.(page, baseURL);
  if (capture.waitForSync) {
    await waitForBackendIdleSync(page, baseURL);
  }
  await page.goto(`${baseURL}${capture.path}`);
  await stabilizePage(page);
  await expect(page.locator(capture.readySelector)).toContainText(capture.readyText);
  if (capture.requiredSelector) {
    await expect(page.locator(`${capture.requiredSelector}:visible`).first()).toBeVisible();
  }
  if (capture.requiredButtonName) {
    await expect(page.getByRole("button", { name: capture.requiredButtonName, exact: true }).first()).toBeVisible();
  }
  if (capture.loadingText) {
    await expect(page.getByText(capture.loadingText)).toHaveCount(0);
  }
  if (capture.waitForSync) {
    await waitForIdleSync(page);
  }
  if (!capture.viewport && capture.name !== "first-run") {
    await waitForDesktopStatusBarReady(page);
  }
  await capture.afterReady?.(page, capture.theme);
  await expect
    .poll(() => page.evaluate(() => document.documentElement.classList.contains("dark")))
    .toBe(capture.theme === "dark");

  if (
    capture.name === "workspace-codex-session" ||
    capture.name === "workspace-pr-details" ||
    capture.name === "maintainer-overview"
  ) {
    const terminal = page.locator(".docs-codex-transcript:visible").first();
    const composer = terminal.getByLabel("Codex prompt composer");
    const status = terminal.getByLabel("Codex model and workspace status");
    await expect(composer).toContainText("Summarize recent commits");
    await expect(status).toContainText(/gpt-5\.6-sol high\s*·\s*~\/src\/kenn-io\/forge/);
    const [terminalBox, composerBox, statusBox] = await Promise.all([
      terminal.boundingBox(),
      composer.boundingBox(),
      status.boundingBox(),
    ]);
    expect(terminalBox).not.toBeNull();
    expect(composerBox).not.toBeNull();
    expect(statusBox).not.toBeNull();
    expect(composerBox!.y + composerBox!.height).toBeLessThanOrEqual(terminalBox!.y + terminalBox!.height);
    expect(statusBox!.y + statusBox!.height).toBeLessThanOrEqual(terminalBox!.y + terminalBox!.height);

    const [terminalLightness, composerLightness] = await terminal.evaluate((element) => {
      const sample = (target: Element): number => {
        const canvas = document.createElement("canvas");
        canvas.width = 1;
        canvas.height = 1;
        const context = canvas.getContext("2d");
        if (!context) throw new Error("2D canvas context is unavailable");
        context.fillStyle = getComputedStyle(target).backgroundColor;
        context.fillRect(0, 0, 1, 1);
        return Array.from(context.getImageData(0, 0, 1, 1).data.slice(0, 3)).reduce(
          (sum, channel) => sum + channel,
          0,
        );
      };
      const prompt = element.querySelector('[aria-label="Codex prompt composer"] > div');
      if (!prompt) throw new Error("Codex prompt surface was not found");
      return [sample(element), sample(prompt)];
    });
    if (capture.theme === "light") {
      expect(terminalLightness).toBeGreaterThan(650);
      expect(composerLightness).toBeGreaterThan(600);
    } else {
      expect(terminalLightness).toBeLessThan(100);
      expect(composerLightness).toBeLessThan(250);
    }
  }

  if (capture.name === "mobile-workspace-session") {
    const workspace = page.getByRole("region", { name: "Workspace terminal" });
    await expect(workspace.getByRole("combobox", { name: /Terminal session/ })).toContainText("Codex");
    const composer = workspace.getByRole("textbox", { name: "Terminal command" });
    await expect(composer).toHaveValue("Summarize recent commits");
    await expect(workspace.locator(".docs-mobile-codex-transcript")).toContainText("3 passed, 0 failed");
    await expect
      .poll(async () => {
        const box = await composer.boundingBox();
        return box ? Math.ceil(box.y + box.height) : Number.POSITIVE_INFINITY;
      })
      .toBeLessThanOrEqual(page.viewportSize()?.height ?? 844);
  }

  if (capture.name === "workspace-pr-details") {
    await expect(page.locator(".terminal-view").getByRole("button", { name: "PR", exact: true })).toHaveClass(
      /\bactive\b/,
    );
    await expect(page.locator(".right-sidebar .pull-detail .detail-title")).toContainText("Add widget caching layer");
  }

  if (capture.name === "settings-overview") {
    const navigation = page.getByRole("navigation", { name: "Settings" });
    await expect(navigation).toBeVisible();
    await expect(navigation.getByRole("button", { name: /^Repositories\b/ })).toBeVisible();
    await expect(navigation.getByRole("button", { name: /^Workspace agents\b/ })).toBeVisible();
  }

  if (capture.waitForSync) {
    await waitForBackendIdleSync(page, baseURL);
    await waitForIdleSync(page);
  }

  const svg = await nativeSVGSnapshot(page, {
    title: `${capture.name} ${capture.theme}`,
    description: capture.description,
    width: page.viewportSize()?.width ?? 1280,
    height: page.viewportSize()?.height ?? 820,
  });
  expect(svg).not.toMatch(/<foreignObject\b/);
  expect(svg).not.toMatch(/<script\b/i);
  expect(svg).not.toMatch(/\b(?:href|xlink:href)="https?:/i);
  for (const [, dataURI] of svg.matchAll(/\b(?:href|xlink:href)=["'](data:[^"']*)/gi)) {
    expect(dataURI).toMatch(/^data:image\/png;base64,[A-Za-z0-9+/=]+$/i);
  }
  expect(svg).not.toMatch(/\/var\/folders|kenn-forge-e2e-\d+|kenn-forge-docs-capture-/i);
  expect(svg).toContain(`width="${page.viewportSize()?.width ?? 1280}"`);
  expect(svg).toContain(`height="${page.viewportSize()?.height ?? 820}"`);
  expect(svg).toContain(`<title id="title">${capture.name} ${capture.theme}</title>`);
  expect(svg).toMatch(/<path\b/);
  await writeFile(path.join(outputDir!, `${capture.name}-${capture.theme}.svg`), svg);
}

test.describe("docs workflow screenshots", () => {
  let server: Awaited<ReturnType<typeof startIsolatedWorkspaceE2EServerWithOptions>> | null = null;

  test.beforeAll(async () => {
    if (!outputDir) {
      throw new Error("KENN_FORGE_DOCS_SCREENSHOT_DIR must point to the staged docs asset directory");
    }
    server = await startIsolatedWorkspaceE2EServerWithOptions({ fixedNow: fixedCaptureNow });
    syntheticDocsRoot = await mkdtemp(path.join(os.tmpdir(), "kenn-forge-docs-capture-"));
    await mkdir(path.join(syntheticDocsRoot, "guides"), { recursive: true });
    await writeFile(
      path.join(syntheticDocsRoot, "README.md"),
      [
        "# Engineering notes",
        "",
        "Use this folder for decisions that need to stay close to the code.",
        "",
        "## Working agreements",
        "",
        "- Keep examples small and runnable.",
        "- Link the pull request that changed a decision.",
        "- Remove instructions that no longer match the product.",
        "",
        "## Guides",
        "",
        "Start with [[guides/reviewing]].",
        "",
      ].join("\n"),
    );
    await writeFile(
      path.join(syntheticDocsRoot, "guides", "reviewing.md"),
      ["# Reviewing changes", "", "Read the current behavior before changing the guide.", ""].join("\n"),
    );
    await mkdir(outputDir, { recursive: true });
  });

  test.afterAll(async () => {
    await server?.stop();
    if (syntheticDocsRoot) {
      await rm(syntheticDocsRoot, { recursive: true, force: true });
      syntheticDocsRoot = null;
      syntheticDocsRegistered = false;
    }
  });

  for (const capture of cases) {
    test(`${capture.name} ${capture.theme}`, async ({ page }) => {
      if (!server) throw new Error("e2e server was not started");
      await captureCase(page, server.info.base_url, capture);
    });
  }
});

test.describe("docs first-run screenshots", () => {
  let server: Awaited<ReturnType<typeof startIsolatedE2EServerWithOptions>> | null = null;
  let captureHome: string | null = null;

  test.beforeAll(async () => {
    if (!outputDir) {
      throw new Error("KENN_FORGE_DOCS_SCREENSHOT_DIR must point to the staged docs asset directory");
    }
    captureHome = await mkdtemp(path.join(os.tmpdir(), "kenn-forge-first-run-home-"));
    const previousHome = process.env.HOME;
    const previousUserProfile = process.env.USERPROFILE;
    try {
      process.env.HOME = captureHome;
      process.env.USERPROFILE = captureHome;
      server = await startIsolatedE2EServerWithOptions({ freshProcess: true, fixedNow: fixedCaptureNow });
    } finally {
      if (previousHome === undefined) delete process.env.HOME;
      else process.env.HOME = previousHome;
      if (previousUserProfile === undefined) delete process.env.USERPROFILE;
      else process.env.USERPROFILE = previousUserProfile;
    }
    await mkdir(outputDir, { recursive: true });
  });

  test.afterAll(async () => {
    await server?.stop();
    if (captureHome) await rm(captureHome, { recursive: true, force: true });
  });

  for (const capture of firstRunCases) {
    test(`${capture.name} ${capture.theme}`, async ({ page }) => {
      if (!server) throw new Error("e2e server was not started");
      await prepareFirstRunPage(page, server.info.base_url);
      const repositories = await page.request.get(`${server.info.base_url}/api/v1/filesystem/repositories`);
      expect(repositories.ok()).toBe(true);
      expect((await repositories.json()).repositories).toEqual([]);
      await captureCase(page, server.info.base_url, capture);
    });
  }
});
