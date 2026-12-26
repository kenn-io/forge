import { readFileSync } from "node:fs";
import { expect, type Locator, type Page, test } from "@playwright/test";

import type { LaunchTarget, ProblemError } from "../../src/lib/api/generated/models/index.js";
import type { ResolveRepoOutputBody } from "../../src/lib/api/roborev/generated/models/index.js";
import { createMockApiHandler } from "../../src/test/mockApiFetch.js";
import { mockApi, mockSettings } from "./support/mockApi";

type ProblemBody = ProblemError;

function problem(code: ProblemBody["code"], status: number, detail?: string): ProblemBody {
  return { type: "about:blank", code, status, ...(detail === undefined ? {} : { detail }) };
}

function clearWorkspaceSidebarTabStorage(): void {
  for (const key of Object.keys(localStorage)) {
    if (key.startsWith("kenn-forge-workspace-sidebar-tab:")) localStorage.removeItem(key);
  }
}

function workspaceRepoRef(owner = "acme", name = "widgets", host = "github.com", provider = "github") {
  return {
    provider,
    platform_host: host,
    owner,
    name,
    repo_path: `${owner}/${name}`,
  };
}

const testWorkspace = {
  id: "ws-123",
  platform_host: "github.com",
  repo_owner: "acme",
  repo_name: "widgets",
  repo: workspaceRepoRef(),
  item_type: "pull_request",
  item_number: 42,
  source_item_visible: true,
  git_head_ref: "feature/auth",
  worktree_path: "/tmp/worktrees/ws-123",
  tmux_session: "kenn-forge-ws-123",
  tmux_pane_title: null,
  tmux_working: false,
  tmux_activity_source: "unknown",
  tmux_last_output_at: null,
  status: "ready",
  created_at: "2026-04-10T12:00:00Z",
  enrichment_status: "fresh",
  mr_title: "Add auth middleware",
  mr_state: "open",
  mr_is_draft: false,
};

const testIssueWorkspace = {
  id: "ws-issue-7",
  platform_host: "github.com",
  repo_owner: "acme",
  repo_name: "widgets",
  repo: workspaceRepoRef(),
  item_type: "issue",
  item_number: 7,
  source_item_visible: true,
  git_head_ref: "kenn-forge/issue-7",
  worktree_path: "/tmp/worktrees/ws-issue-7",
  tmux_session: "kenn-forge-ws-issue-7",
  tmux_working: false,
  tmux_activity_source: "unknown",
  tmux_last_output_at: null,
  status: "ready",
  created_at: "2026-04-10T12:00:00Z",
  enrichment_status: "fresh",
  mr_title: "Theme toggle does not stick",
  mr_state: "open",
};

const testIssueWorkspaceWithAssociatedPR = {
  ...testIssueWorkspace,
  associated_pr_number: 42,
};

const roborevRepos = {
  repos: [
    {
      name: "widgets",
      root_path: "/home/dev/widgets",
      count: 5,
    },
  ],
  total_count: 1,
};

const roborevJobs = {
  jobs: [
    {
      id: 1,
      status: "done",
      verdict: "pass",
      agent: "code-review",
      job_type: "review",
      git_ref: "abc12345",
      commit_subject: "Add auth middleware",
      enqueued_at: "2026-04-10T12:00:00Z",
      branch: "feature/auth",
      repo_name: "widgets",
      repo_id: 1,
      agentic: false,
      prompt_prebuilt: false,
      retry_count: 0,
      token_usage: '{"total_output_tokens":28800,"peak_context_tokens":118000,"cost_usd":0.42,"has_cost":true}',
    },
  ],
  has_more: false,
  stats: { done: 1, closed: 0, open: 0 },
};

const roborevReview = {
  id: 1,
  job_id: 1,
  output: "No issues found. Code follows project conventions.",
  closed: false,
};

const roborevStatus = {
  available: true,
  version: "0.52.0",
  endpoint: "http://127.0.0.1:17373",
  active_workers: 1,
  max_workers: 4,
  queued_jobs: 2,
  running_jobs: 1,
  completed_jobs: 5,
  failed_jobs: 0,
  canceled_jobs: 0,
};

const workspaceRuntime: { launch_targets: LaunchTarget[]; sessions: RuntimeSession[] } = {
  launch_targets: [
    {
      key: "codex",
      label: "Codex",
      kind: "agent",
      source: "builtin",
      command: ["codex"],
      available: true,
    },
    {
      key: "shell",
      label: "Shell",
      kind: "shell",
      source: "system",
      command: ["tmux"],
      available: false,
      disabled_reason: "tmux not found",
    },
    {
      key: "plain_shell",
      label: "Plain shell",
      kind: "plain_shell",
      source: "system",
      command: ["/bin/sh"],
      available: true,
    },
  ],
  sessions: [],
};

type RuntimeSession = {
  key: string;
  workspace_id: string;
  target_key: string;
  label: string;
  kind: string;
  status: "starting" | "running" | "exited" | "error";
  created_at: string;
};
type WorkspaceRuntime = Omit<typeof workspaceRuntime, "sessions"> & {
  sessions: RuntimeSession[];
};
type RuntimeEvents = {
  launches: string[];
  renames: Array<{ sessionKey: string; label: string }>;
  deletes: string[];
};

/**
 * Mock all routes needed for terminal view tests.
 * Registers mockApi first (catch-all), then layers
 * workspace and roborev routes on top so they take
 * priority (Playwright uses LIFO route matching).
 */
// Fields the server may set on a workspace that the base fixtures leave out or null.
type WorkspaceFixtureFields = {
  tmux_pane_title?: string | null;
  associated_pr_number?: number | null;
  error_message?: string;
};
type WorkspaceFixture =
  | (Omit<typeof testWorkspace, keyof WorkspaceFixtureFields> & WorkspaceFixtureFields)
  | (Omit<typeof testIssueWorkspace, keyof WorkspaceFixtureFields> & WorkspaceFixtureFields);
type WorkspaceCommitFixture = {
  sha: string;
  message: string;
  author_name: string;
  authored_at: string;
};

async function installLinkedItemWorkspaceDetail(
  page: import("@playwright/test").Page,
  itemType: "pull_request" | "issue",
  workspace: WorkspaceFixture,
): Promise<void> {
  const api = createMockApiHandler();
  const routePrefix = itemType === "pull_request" ? "/api/v1/pulls/" : "/api/v1/issues/";
  await page.route(
    (url) => url.pathname.startsWith(routePrefix) && url.pathname.endsWith(`/${workspace.item_number}`),
    async (route) => {
      const request = route.request();
      const response = api.handle({
        method: request.method().toUpperCase(),
        url: new URL(request.url()),
        bodyText: request.postData() ?? "",
      });
      const body = (await response.json()) as Record<string, unknown>;
      await route.fulfill({
        status: response.status,
        contentType: response.headers.get("Content-Type") ?? "application/json",
        body: JSON.stringify({
          ...body,
          workspace: { id: workspace.id, status: workspace.status },
        }),
      });
    },
  );
}

async function setupTerminalMocks(
  page: import("@playwright/test").Page,
  opts?: {
    workspace?: WorkspaceFixture;
    roborevRepos?: typeof roborevRepos;
    roborevJobs?: typeof roborevJobs;
    roborevStatus?: typeof roborevStatus;
    roborevReview?: typeof roborevReview;
    roborevResolution?: ResolveRepoOutputBody;
    workspaceDetailResponses?: Array<{
      status: number;
      body?: unknown;
    }>;
    workspaceDeleteResponses?: Array<{
      status: number;
      body?: unknown;
    }>;
    workspaceRetryResponse?: {
      status: number;
      body?: unknown;
    };
    diffRequests?: string[];
    commitRequests?: string[];
    workspaceCommitResponses?: WorkspaceCommitFixture[][];
    runtime?: WorkspaceRuntime;
    runtimeEvents?: RuntimeEvents;
  },
): Promise<{ runtime: WorkspaceRuntime }> {
  const ws = opts?.workspace ?? testWorkspace;
  const rrRepos = opts?.roborevRepos ?? roborevRepos;
  const rrJobs = opts?.roborevJobs ?? roborevJobs;
  const rrStatus = opts?.roborevStatus ?? roborevStatus;
  const rrReview = opts?.roborevReview ?? roborevReview;
  const detailResponses = [...(opts?.workspaceDetailResponses ?? [])];
  const deleteResponses = [...(opts?.workspaceDeleteResponses ?? [])];
  const commitResponses = [
    ...(opts?.workspaceCommitResponses ?? [
      [
        {
          sha: "sha2",
          message: "second commit",
          author_name: "Alice",
          authored_at: "2026-01-01T00:00:00Z",
        },
        {
          sha: "sha1",
          message: "first commit",
          author_name: "Alice",
          authored_at: "2026-01-01T00:00:00Z",
        },
      ],
    ]),
  ];
  let commitResponseIndex = 0;
  const runtime = JSON.parse(JSON.stringify(opts?.runtime ?? workspaceRuntime)) as WorkspaceRuntime;

  // Register catch-all first — later routes override.
  await mockApi(page);

  await page.route("**/api/v1/events", async (route) => {
    await route.fulfill({
      status: 200,
      contentType: "text/event-stream",
      body: "",
    });
  });

  // Register list route first, then specific route.
  // Playwright uses LIFO matching, so the specific
  // /workspaces/:id registered last takes priority
  // over the list-only pattern.
  await page.route("**/api/v1/snapshot**", async (route) => {
    if (route.request().method() === "GET") {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({ workspaces: [ws] }),
      });
      return;
    }
    await route.fulfill({ status: 200 });
  });

  await page.route(`**/api/v1/workspaces/${ws.id}/retry`, async (route) => {
    const response = opts?.workspaceRetryResponse ?? {
      status: 202,
      body: { ...ws, status: "creating" },
    };
    await route.fulfill({
      status: response.status,
      contentType: "application/json",
      body: JSON.stringify(response.body ?? {}),
    });
  });

  await page.route(`**/api/v1/workspaces/${ws.id}/refresh`, async (route) => {
    if (route.request().method() !== "POST") {
      await route.fulfill({ status: 405 });
      return;
    }
    await route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify(ws),
    });
  });

  await page.route(`**/api/v1/workspaces/${ws.id}/files*`, async (route) => {
    opts?.diffRequests?.push(route.request().url());
    await route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({
        stale: false,
        whitespace_only_count: 0,
        files: [
          {
            path: "src/auth.go",
            old_path: "src/auth.go",
            status: "modified",
            is_binary: false,
            is_whitespace_only: false,
            additions: 1,
            deletions: 1,
            hunks: [],
            patch: "",
          },
        ],
      }),
    });
  });

  await page.route(`**/api/v1/workspaces/${ws.id}/diff*`, async (route) => {
    opts?.diffRequests?.push(route.request().url());
    await route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({
        stale: false,
        whitespace_only_count: 0,
        files: [
          {
            path: "src/auth.go",
            old_path: "src/auth.go",
            status: "modified",
            is_binary: false,
            is_whitespace_only: false,
            additions: 1,
            deletions: 1,
            hunks: [],
            patch: "",
          },
        ],
      }),
    });
  });

  await page.route(`**/api/v1/workspaces/${ws.id}/commits`, async (route) => {
    opts?.commitRequests?.push(route.request().url());
    const commits = commitResponses[Math.min(commitResponseIndex, commitResponses.length - 1)] ?? [];
    commitResponseIndex += 1;
    await route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({
        commits,
      }),
    });
  });

  await page.route(
    (url) => url.pathname === `/api/v1/workspaces/${ws.id}`,
    async (route) => {
      if (route.request().method() === "GET") {
        const nextResponse = detailResponses.shift();
        if (nextResponse) {
          await route.fulfill({
            status: nextResponse.status,
            contentType: "application/json",
            body: JSON.stringify(nextResponse.body ?? {}),
          });
          return;
        }
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify(ws),
        });
        return;
      }
      // DELETE
      const nextDelete = deleteResponses.shift();
      if (nextDelete) {
        if (nextDelete.body === undefined) {
          await route.fulfill({ status: nextDelete.status });
          return;
        }
        await route.fulfill({
          status: nextDelete.status,
          contentType: "application/json",
          body: JSON.stringify(nextDelete.body),
        });
        return;
      }
      await route.fulfill({ status: 204 });
    },
  );

  await page.route(
    (url) => url.pathname === `/api/v1/workspaces/${ws.id}/runtime`,
    async (route) => {
      if (route.request().method() === "GET") {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify(runtime),
        });
        return;
      }
      await route.fulfill({ status: 405 });
    },
  );

  await page.route(`**/api/v1/workspaces/${ws.id}/runtime/sessions`, async (route) => {
    if (route.request().method() !== "POST") {
      await route.fulfill({ status: 405 });
      return;
    }
    const body = JSON.parse(route.request().postData() ?? "{}") as {
      target_key?: string;
    };
    const target = runtime.launch_targets.find((candidate) => candidate.key === body.target_key);
    if (!target || !target.available) {
      await route.fulfill({
        status: 400,
        contentType: "application/json",
        body: JSON.stringify({
          detail: "launch target unavailable",
        }),
      });
      return;
    }
    opts?.runtimeEvents?.launches.push(target.key);
    let session = runtime.sessions.find(
      (candidate) => candidate.target_key === target.key && ["running", "starting"].includes(candidate.status),
    );
    if (!session) {
      const previous = runtime.sessions.find((candidate) => candidate.target_key === target.key);
      const created: RuntimeSession = {
        key: previous?.key ?? `${ws.id}:${target.key}`,
        workspace_id: ws.id,
        target_key: target.key,
        label: target.label,
        kind: target.kind,
        status: "running",
        created_at: "2026-04-10T12:00:00Z",
      };
      session = created;
      runtime.sessions = [...runtime.sessions.filter((candidate) => candidate.key !== created.key), created];
    }
    await route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify(session),
    });
  });

  await page.route(
    (url) => url.pathname.startsWith(`/api/v1/workspaces/${ws.id}/runtime/sessions/`),
    async (route) => {
      const url = new URL(route.request().url());
      const sessionKey = decodeURIComponent(url.pathname.split("/").at(-1) ?? "");

      if (route.request().method() === "PATCH") {
        const body = JSON.parse(route.request().postData() ?? "{}") as {
          label?: string;
        };
        const label = body.label?.trim() ?? "";
        const current = runtime.sessions.find((session) => session.key === sessionKey);
        if (!current || !label) {
          await route.fulfill({
            status: 404,
            contentType: "application/json",
            body: JSON.stringify({ detail: "session not found" }),
          });
          return;
        }
        const updated = {
          ...current,
          label,
        };
        runtime.sessions = runtime.sessions.map((session) => (session.key === sessionKey ? updated : session));
        opts?.runtimeEvents?.renames.push({ sessionKey, label });
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify(updated),
        });
        return;
      }

      if (route.request().method() !== "DELETE") {
        await route.continue();
        return;
      }
      runtime.sessions = runtime.sessions.filter((session) => session.key !== sessionKey);
      opts?.runtimeEvents?.deletes.push(sessionKey);
      await route.fulfill({ status: 204 });
    },
  );

  // Route roborev API calls using a predicate to avoid
  // matching Vite module URLs like /@fs/.../api/roborev/...
  await page.route(
    (url) => url.pathname === "/api/v1/roborev/status",
    async (route) => {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify(rrStatus),
      });
    },
  );

  await page.route(
    (url) => url.pathname.startsWith("/api/roborev/"),
    async (route) => {
      const url = new URL(route.request().url());
      if (url.pathname.endsWith("/api/repos/resolve")) {
        const repo = rrRepos.repos[0];
        await route.fulfill({
          json:
            opts?.roborevResolution ??
            (repo && url.searchParams.get("path") === ws.worktree_path
              ? { tracked: true, repo: { ...repo, identity: "" } }
              : { tracked: false }),
        });
        return;
      }
      if (url.pathname.endsWith("/api/repos")) {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify(rrRepos),
        });
        return;
      }
      if (url.pathname.endsWith("/api/jobs") || url.pathname.includes("/api/jobs?")) {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify(rrJobs),
        });
        return;
      }
      if (url.pathname.endsWith("/status")) {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify(rrStatus),
        });
        return;
      }
      // A fetched review is what makes the drawer offer Close Review, so the
      // footer can be exercised with its full action set.
      if (url.pathname.endsWith("/api/review")) {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify(rrReview),
        });
        return;
      }
      if (url.pathname.endsWith("/api/comments")) {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({ comments: [] }),
        });
        return;
      }
      if (url.pathname.includes("/stream/events")) {
        await route.fulfill({
          status: 200,
          contentType: "text/event-stream",
          body: "",
        });
        return;
      }
      await route.fulfill({ status: 404 });
    },
  );

  return { runtime };
}

async function installControllableTerminalWebSockets(
  page: import("@playwright/test").Page,
  opts?: { acpState?: Record<string, unknown> },
): Promise<void> {
  await page.addInitScript((acpState) => {
    class ControllableTerminalWebSocket extends EventTarget {
      static CONNECTING = 0;
      static OPEN = 1;
      static CLOSING = 2;
      static CLOSED = 3;

      binaryType = "arraybuffer";
      extensions = "";
      onclose: ((event: CloseEvent) => void) | null = null;
      onerror: ((event: Event) => void) | null = null;
      onmessage: ((event: MessageEvent) => void) | null = null;
      onopen: ((event: Event) => void) | null = null;
      protocol = "";
      readyState = ControllableTerminalWebSocket.OPEN;
      readonly sent: string[] = [];
      readonly url: string;

      constructor(url: string | URL) {
        super();
        this.url = String(url);
        const sockets = (
          window as unknown as { __kenn_forgeControllableTerminalSockets: ControllableTerminalWebSocket[] }
        ).__kenn_forgeControllableTerminalSockets;
        sockets.push(this);
        queueMicrotask(() => {
          const opened = new Event("open");
          this.dispatchEvent(opened);
          this.onopen?.(opened);
          // ACP chat sockets open with a chat state snapshot instead of terminal replay.
          if (new URL(this.url).searchParams.get("protocol") === "acp") {
            if (acpState) this.emitControl(acpState);
          } else {
            this.emitControl({ type: "replay_ready" });
          }
        });
      }

      emitControl(message: Record<string, unknown>): void {
        const event = new MessageEvent("message", { data: JSON.stringify(message) });
        this.dispatchEvent(event);
        this.onmessage?.(event);
      }

      close(): void {
        this.readyState = ControllableTerminalWebSocket.CLOSED;
        const closed = new CloseEvent("close");
        this.dispatchEvent(closed);
        this.onclose?.(closed);
      }

      send(data?: unknown): void {
        if (typeof data === "string") this.sent.push(data);
      }
    }

    Object.defineProperty(window, "__kenn_forgeControllableTerminalSockets", {
      configurable: true,
      value: [] as ControllableTerminalWebSocket[],
    });
    window.WebSocket = ControllableTerminalWebSocket as unknown as typeof WebSocket;
  }, opts?.acpState);
}

async function emitTerminalControl(
  page: import("@playwright/test").Page,
  sessionKey: string,
  message: Record<string, unknown>,
): Promise<void> {
  await page.evaluate(
    ({ sessionKey, message }) => {
      const sockets = (
        window as unknown as {
          __kenn_forgeControllableTerminalSockets: Array<{
            url: string;
            emitControl: (message: Record<string, unknown>) => void;
          }>;
        }
      ).__kenn_forgeControllableTerminalSockets;
      const socket = sockets.find(({ url }) => url.includes(encodeURIComponent(sessionKey)));
      if (!socket) throw new Error(`Missing terminal socket for ${sessionKey}`);
      socket.emitControl(message);
    },
    { sessionKey, message },
  );
}

async function dragWorkflowTabToGroup(
  page: import("@playwright/test").Page,
  tabLabel: string,
  groupIndex: number,
  position: "center" | "left-edge",
): Promise<void> {
  await page.evaluate(
    ({ tabLabel, groupIndex, position }) => {
      const source = Array.from(document.querySelectorAll('[role="tab"]')).find((element) =>
        element.textContent?.includes(tabLabel),
      );
      const target = Array.from(document.querySelectorAll('[aria-label="Workflow group drop targets"]'))[groupIndex];
      if (!(source instanceof HTMLElement)) {
        throw new Error(`Missing workflow tab: ${tabLabel}`);
      }
      if (!(target instanceof HTMLElement)) {
        throw new Error(`Missing workflow group: ${groupIndex}`);
      }

      const transfer = new DataTransfer();
      source.dispatchEvent(
        new DragEvent("dragstart", {
          bubbles: true,
          cancelable: true,
          dataTransfer: transfer,
        }),
      );

      const rect = target.getBoundingClientRect();
      const clientX = position === "left-edge" ? rect.left + 4 : rect.left + rect.width / 2;
      const clientY = rect.top + rect.height / 2;
      target.dispatchEvent(
        new DragEvent("dragover", {
          bubbles: true,
          cancelable: true,
          clientX,
          clientY,
          dataTransfer: transfer,
        }),
      );
      target.dispatchEvent(
        new DragEvent("drop", {
          bubbles: true,
          cancelable: true,
          clientX,
          clientY,
          dataTransfer: transfer,
        }),
      );
      source.dispatchEvent(
        new DragEvent("dragend", {
          bubbles: true,
          cancelable: true,
          dataTransfer: transfer,
        }),
      );
    },
    { tabLabel, groupIndex, position },
  );
}

function workflowDragRuntime(): WorkspaceRuntime {
  return {
    ...workspaceRuntime,
    sessions: [
      {
        key: "ws-123:codex",
        workspace_id: "ws-123",
        target_key: "codex",
        label: "Codex",
        kind: "agent",
        status: "running",
        created_at: "2026-04-10T12:00:00Z",
      },
      {
        key: "ws-123:reviewer",
        workspace_id: "ws-123",
        target_key: "codex",
        label: "Reviewer",
        kind: "agent",
        status: "running",
        created_at: "2026-04-10T12:00:00Z",
      },
    ],
  };
}

function workflowDragLayout() {
  return {
    version: 1,
    open: false,
    dock: "bottom",
    height: 300,
    activeSessionKey: null,
    tree: null,
    terminalGroups: [],
    activeTerminalGroupID: null,
    sessionRegions: {
      "ws-123:codex": "workflow",
      "ws-123:reviewer": "workflow",
    },
    workflowMode: "tabs",
    workflowTree: {
      type: "split",
      id: "workflow-root",
      direction: "horizontal",
      ratio: 0.5,
      first: {
        type: "leaf",
        id: "workflow-left",
        tabs: ["home", "session:ws-123:codex"],
        activeTabKey: "session:ws-123:codex",
      },
      second: {
        type: "leaf",
        id: "workflow-right",
        tabs: ["session:ws-123:reviewer"],
        activeTabKey: "session:ws-123:reviewer",
      },
    },
    activeWorkflowLeafID: "workflow-left",
    recentWorkflowLeafIDs: ["workflow-left", "workflow-right"],
    customSessionLabels: {},
  };
}

function topDockedTerminalWorkflowLayout() {
  return {
    version: 1,
    open: true,
    dock: "top",
    height: 300,
    activeSessionKey: null,
    tree: null,
    terminalGroups: [],
    activeTerminalGroupID: null,
    sessionRegions: {
      "ws-123:codex": "workflow",
    },
    workflowMode: "tabs",
    workflowTree: {
      type: "leaf",
      id: "workflow-root",
      tabs: ["home", "terminal", "session:ws-123:codex"],
      activeTabKey: "home",
    },
    activeWorkflowLeafID: "workflow-root",
    recentWorkflowLeafIDs: ["workflow-root"],
    customSessionLabels: {},
  };
}

function closedTopDockedTerminalWorkflowLayout() {
  return {
    version: 1,
    open: false,
    dock: "top",
    height: 300,
    activeSessionKey: "ws-123:plain_shell",
    tree: {
      type: "leaf",
      id: "terminal-leaf",
      sessionKey: "ws-123:plain_shell",
    },
    terminalGroups: [
      {
        id: "terminal-group",
        activeSessionKey: "ws-123:plain_shell",
        tree: {
          type: "leaf",
          id: "terminal-leaf",
          sessionKey: "ws-123:plain_shell",
        },
      },
    ],
    activeTerminalGroupID: "terminal-group",
    sessionRegions: {
      "ws-123:plain_shell": "terminal",
    },
    workflowMode: "tabs",
    workflowTree: {
      type: "leaf",
      id: "workflow-root",
      tabs: ["home", "terminal"],
      activeTabKey: "home",
    },
    activeWorkflowLeafID: "workflow-root",
    recentWorkflowLeafIDs: ["workflow-root"],
    customSessionLabels: {},
  };
}

function hasWorkspaceDiffRequest(
  requests: string[],
  expected: {
    base: string;
    commit?: string | null;
  },
): boolean {
  return requests.some((requestURL) => {
    const url = new URL(requestURL);
    return (
      url.pathname === "/api/v1/workspaces/ws-123/diff" &&
      url.searchParams.get("base") === expected.base &&
      (expected.commit === undefined ||
        (expected.commit === null
          ? !url.searchParams.has("commit") && !url.searchParams.has("from") && !url.searchParams.has("to")
          : url.searchParams.get("commit") === expected.commit))
    );
  });
}

function shellWorkflowPreset() {
  const shellSourceKey = "preset-shell";
  return {
    id: "preset-shell",
    name: "Shell focus",
    createdAt: "2026-04-10T12:00:00.000Z",
    updatedAt: "2026-04-10T12:00:00.000Z",
    sessions: [
      {
        sourceKey: shellSourceKey,
        targetKey: "plain_shell",
        region: "workflow",
        label: "Shell",
      },
    ],
    layout: {
      version: 1,
      open: false,
      dock: "bottom",
      height: 300,
      activeSessionKey: null,
      tree: null,
      terminalGroups: [],
      activeTerminalGroupID: null,
      sessionRegions: {
        [shellSourceKey]: "workflow",
      },
      workflowMode: "tabs",
      workflowTree: {
        type: "leaf",
        id: "workflow-root",
        tabs: ["home", `session:${shellSourceKey}`],
        activeTabKey: `session:${shellSourceKey}`,
      },
      activeWorkflowLeafID: "workflow-root",
      recentWorkflowLeafIDs: ["workflow-root"],
      customSessionLabels: {},
    },
  };
}

test("roborev status mock ignores Vite module URLs", async ({ page }) => {
  await setupTerminalMocks(page);
  await page.goto("/");

  const response = await page.evaluate(async () => {
    const res = await fetch("/@fs/tmp/project/api/v1/roborev/status");
    return {
      status: res.status,
      body: await res.json(),
    };
  });

  expect(response).toEqual({
    status: 404,
    body: {
      error: "Unhandled GET /@fs/tmp/project/api/v1/roborev/status",
    },
  });
});

test("provider-aware detail mocks enforce provider and host identity", async ({ page }) => {
  await setupTerminalMocks(page);
  await page.goto("/");

  const statuses = await page.evaluate(async () => {
    const paths = [
      "/api/v1/pulls/github/acme/widgets/42",
      "/api/v1/pulls/github/acme/widgets/84",
      "/api/v1/host/example.com/pulls/github/acme/widgets/84",
      "/api/v1/pulls/gitlab/acme/widgets/42",
      "/api/v1/issues/github/acme/widgets/7",
      "/api/v1/issues/gitlab/acme/widgets/7",
    ];
    return Object.fromEntries(
      await Promise.all(
        paths.map(async (path) => {
          const response = await fetch(path);
          return [path, response.status];
        }),
      ),
    );
  });

  expect(statuses).toEqual({
    "/api/v1/pulls/github/acme/widgets/42": 200,
    "/api/v1/pulls/github/acme/widgets/84": 404,
    "/api/v1/host/example.com/pulls/github/acme/widgets/84": 200,
    "/api/v1/pulls/gitlab/acme/widgets/42": 404,
    "/api/v1/issues/github/acme/widgets/7": 200,
    "/api/v1/issues/gitlab/acme/widgets/7": 404,
  });
});

test("phone workspace list keeps its selected terminal alive through linked PR navigation", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.addInitScript(() => {
    type RecordedSocket = { url: string };
    const recordedSockets: RecordedSocket[] = [];
    Object.defineProperty(window, "__kenn_forgeMobileTerminalSockets", { value: recordedSockets });

    class MockTerminalWebSocket extends EventTarget {
      static CONNECTING = 0;
      static OPEN = 1;
      static CLOSING = 2;
      static CLOSED = 3;

      binaryType = "arraybuffer";
      extensions = "";
      onclose: ((event: CloseEvent) => void) | null = null;
      onerror: ((event: Event) => void) | null = null;
      onmessage: ((event: MessageEvent) => void) | null = null;
      onopen: ((event: Event) => void) | null = null;
      protocol = "";
      readyState = MockTerminalWebSocket.OPEN;
      readonly url: string;

      constructor(url: string | URL) {
        super();
        this.url = String(url);
        recordedSockets.push({ url: this.url });
        queueMicrotask(() => {
          const opened = new Event("open");
          this.dispatchEvent(opened);
          this.onopen?.(opened);
          const replayReady = new MessageEvent("message", {
            data: JSON.stringify({ type: "replay_ready" }),
          });
          this.dispatchEvent(replayReady);
          this.onmessage?.(replayReady);
        });
      }

      close(): void {
        this.readyState = MockTerminalWebSocket.CLOSED;
        const closed = new CloseEvent("close");
        this.dispatchEvent(closed);
        this.onclose?.(closed);
      }

      send(): void {}
    }

    window.WebSocket = MockTerminalWebSocket as unknown as typeof WebSocket;
  });
  await setupTerminalMocks(page, {
    runtime: {
      ...workspaceRuntime,
      sessions: [
        {
          key: "ws-123:codex",
          workspace_id: "ws-123",
          target_key: "codex",
          label: "Codex",
          kind: "agent",
          status: "running",
          created_at: "2026-04-10T12:00:00Z",
        },
      ],
    },
  });

  await page.goto("/m/workspaces");

  await expect(page.locator(".mobile-workspace-list").getByRole("button", { name: "Menu" })).toBeVisible();
  await expect(page.getByRole("searchbox", { name: "Filter workspaces" })).toBeVisible();
  await page.getByRole("button", { name: "Workspace filters" }).click();
  await expect(page.getByRole("dialog", { name: "Workspace filters" })).toBeVisible();
  await expect(page.getByRole("radio", { name: /Org \/ repo/ })).toBeChecked();
  await page.getByRole("button", { name: "Close filters" }).click();

  await page.getByRole("searchbox", { name: "Filter workspaces" }).fill("feature/auth");
  await expect(page.getByRole("button", { name: "Open workspace Add auth middleware" })).toBeVisible();
  await page.getByRole("searchbox", { name: "Filter workspaces" }).fill("");
  await page.getByRole("button", { name: "Open workspace Add auth middleware" }).click();

  await expect(page).toHaveURL(/\/m\/workspaces\/local\/ws-123$/);
  await expect(page.getByRole("combobox", { name: /Terminal session/ })).toHaveText("Codex");
  await expect(page.locator(".mobile-workspace-terminal__stage")).toBeVisible();
  await expect
    .poll(() =>
      page.evaluate(
        () =>
          (
            window as unknown as {
              __kenn_forgeMobileTerminalSockets: Array<{ url: string }>;
            }
          ).__kenn_forgeMobileTerminalSockets.filter(({ url }) => url.includes("/ws/v1/workspaces/")).length,
      ),
    )
    .toBe(2);

  await page.getByRole("button", { name: "Open linked PR #42" }).click();
  await expect(page).toHaveURL(/\/m\/workspaces\/local\/ws-123\/item$/);
  await expect(page.locator(".mobile-workspace-item .pull-detail .detail-title")).toContainText(
    "Add browser regression coverage",
  );
  await expect
    .poll(() =>
      page.evaluate(
        () =>
          (
            window as unknown as {
              __kenn_forgeMobileTerminalSockets: Array<{ url: string }>;
            }
          ).__kenn_forgeMobileTerminalSockets.filter(({ url }) => url.includes("/ws/v1/workspaces/")).length,
      ),
    )
    .toBe(2);

  await page.getByRole("button", { name: "Back to workspace terminal" }).click();
  await expect(page).toHaveURL(/\/m\/workspaces\/local\/ws-123$/);
  await expect(page.getByRole("combobox", { name: /Terminal session/ })).toHaveText("Codex");
  await expect
    .poll(() =>
      page.evaluate(
        () =>
          (
            window as unknown as {
              __kenn_forgeMobileTerminalSockets: Array<{ url: string }>;
            }
          ).__kenn_forgeMobileTerminalSockets.filter(({ url }) => url.includes("/ws/v1/workspaces/")).length,
      ),
    )
    .toBe(2);
});

test("phone workspace terminal opens its linked issue and returns", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await setupTerminalMocks(page, { workspace: testIssueWorkspace });

  await page.goto("/m/workspaces/local/ws-issue-7");

  await expect(page.getByRole("button", { name: "Open linked issue #7" })).toBeVisible();
  await page.getByRole("button", { name: "Open linked issue #7" }).click();
  await expect(page).toHaveURL(/\/m\/workspaces\/local\/ws-issue-7\/item$/);
  await expect(page.locator(".mobile-workspace-item .issue-detail .detail-title")).toContainText(
    "Theme toggle does not stick",
  );

  await page.getByRole("button", { name: "Back to workspace terminal" }).click();
  await expect(page).toHaveURL(/\/m\/workspaces\/local\/ws-issue-7$/);
  await expect(page.getByRole("combobox", { name: /Terminal session/ })).toHaveText("Workspace");
});

test("phone offers the durable workspace terminal when no runtime session is launched", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await installControllableTerminalWebSockets(page);
  await setupTerminalMocks(page);

  await page.goto("/m/workspaces/local/ws-123");

  await expect(page.getByRole("combobox", { name: /Terminal session/ })).toHaveText("Workspace");
  await expect(page.locator(".mobile-workspace-terminal__stage")).toBeVisible();
  await expect
    .poll(() =>
      page.evaluate(() =>
        (
          window as unknown as {
            __kenn_forgeControllableTerminalSockets: Array<{ url: string }>;
          }
        ).__kenn_forgeControllableTerminalSockets.map(({ url }) => new URL(url).pathname),
      ),
    )
    .toContain("/ws/v1/workspaces/ws-123/terminal");

  await page.getByRole("button", { name: "Terminal options" }).click();
  await expect(page.getByRole("button", { name: /Stop terminal/ })).toHaveCount(0);
});

const t3Embed = readFileSync(new URL("../../../internal/server/t3codeapi/embed.js", import.meta.url), "utf8");

test("T3 Code routes only its own socket through the Kenn Desktop bridge", async ({ page }) => {
  const sockets: string[] = [];
  await page.routeWebSocket(/.*/, (socket) => {
    sockets.push(socket.url());
  });
  await page.route("**/forge/", (route) =>
    route.fulfill({
      contentType: "text/html",
      body: `<script>
        window.__BASE_PATH__ = "/forge/";
        window.__KENN_EMBEDDED_WEBSOCKET_BASE_URL__ = "ws://127.0.0.1:1234/bridge/";
      </script><iframe src="/forge/api/t3code/env/one"></iframe>`,
    }),
  );
  await page.route("**/forge/api/t3code/env/one", (route) =>
    route.fulfill({
      contentType: "text/html",
      body: `<script data-proxy-base="/forge/api/t3code">${t3Embed}</script>
      <script>
        new WebSocket("ws://" + location.host + "/ws?ticket=example");
        new WebSocket("wss://example.org/ws");
      </script>`,
    }),
  );

  await page.goto("/forge/");
  await expect
    .poll(() => sockets.toSorted())
    .toEqual(["ws://127.0.0.1:1234/bridge/api/t3code/ws?ticket=example", "wss://example.org/ws"]);
});

test("a T3 Code reload stays inside the proxy before the chat finishes booting", async ({ page }) => {
  const requests: string[] = [];
  await page.route("**/*", (route) => {
    const { pathname, search } = new URL(route.request().url());
    if (pathname === "/") {
      return route.fulfill({
        contentType: "text/html",
        body: '<iframe src="/forge/api/t3code/env/one?forge-embed"></iframe>',
      });
    }
    if (route.request().resourceType() !== "document") return route.abort();
    requests.push(pathname + search);
    return route.fulfill({
      contentType: "text/html",
      body: `<script data-forge-t3-embed="1" data-proxy-base="/forge/api/t3code">${t3Embed}</script>
      <body><script>
        if (location.pathname === "/env/one") {
          history.replaceState(null, "", "/env/two");
          location.reload();
        } else {
          document.body.textContent = location.pathname + location.search;
        }
      </script>`,
    });
  });

  await page.goto("/");
  await expect(page.frameLocator("iframe").locator("body")).toHaveText("/env/two");
  expect(requests).toEqual(["/forge/api/t3code/env/one?forge-embed", "/forge/api/t3code/env/two?forge-embed"]);
  await page.unrouteAll({ behavior: "wait" });
});

test("a blocked T3 Code reload reconnects through the proxy and stops if the proxy is also blocked", async ({
  page,
}) => {
  const session = {
    key: "ws-123:chat",
    workspace_id: "ws-123",
    label: "Workspace Chat",
    status: "running" as const,
    created_at: "2026-04-10T12:00:00Z",
    kind: "t3code",
    target_key: "t3code",
    t3code_environment_id: "env-local",
    t3code_thread_id: "thread-1",
  };
  await setupTerminalMocks(page, { runtime: { ...workspaceRuntime, sessions: [session] } });
  const blocked = {
    contentType: "text/html",
    headers: { "Content-Security-Policy": "frame-ancestors 'none'", "X-Frame-Options": "DENY" },
    body: "<html>Forge</html>",
  };
  let loads = 0;
  await page.route("**/env-local/thread-1", (route) => route.fulfill(blocked));
  await page.route("**/api/t3code/env-local/thread-1?forge-embed", (route) => {
    loads++;
    if (loads === 3) return route.fulfill(blocked);
    return route.fulfill({
      contentType: "text/html",
      body: `<script data-forge-t3-embed="1">history.replaceState(null, "", "/env-local/thread-1")</script>
        <button onclick="location.reload()">Reload chat ${loads}</button>`,
    });
  });

  await page.goto("/terminal/ws-123");
  await page.getByRole("tab", { name: "Workspace Chat" }).click();
  const chat = page.frameLocator(".t3code-shared-frame");
  await chat.getByText("Reload chat 1").click({ noWaitAfter: true });
  await chat.getByText("Reload chat 2").click({ noWaitAfter: true });
  const error = page.locator(".t3code-error");
  await expect(error).toContainText("blocked");
  await error.getByText("Diagnostics").click();
  await expect(error).toContainText("ERR_BLOCKED_BY_RESPONSE");
  await expect(error).not.toContainText("server-runtime.json");
  expect(loads).toBe(3);
  await error.getByRole("button", { name: "Retry" }).click();
  await expect(chat.getByText("Reload chat 4")).toBeVisible();
  await page.unrouteAll({ behavior: "wait" });
});

const acpChatSession: RuntimeSession = {
  key: "ws-123:chat",
  workspace_id: "ws-123",
  target_key: "codex-acp",
  label: "Workspace Chat",
  kind: "acp",
  status: "running",
  created_at: "2026-04-10T12:00:00Z",
};

const acpChatState = {
  messages: [
    { id: "entry-0", previousId: "", version: 1, role: "user", text: "Add retry handling to the sync client." },
    {
      id: "entry-1",
      previousId: "entry-0",
      version: 1,
      role: "assistant",
      text: "Added a bounded retry with backoff and a test for the give-up path.",
    },
  ],
  configOptions: [],
  configuring: false,
  messageOffset: 0,
  messageCount: 2,
  messageCursor: 2,
  lastMessageId: "entry-1",
  permissions: [],
  busy: false,
  connected: true,
  error: "",
};

test("dark chat workspace uses the approved canvas color", async ({ page }) => {
  await page.emulateMedia({ colorScheme: "dark" });
  await installControllableTerminalWebSockets(page, { acpState: acpChatState });
  await setupTerminalMocks(page, { runtime: { ...workspaceRuntime, sessions: [acpChatSession] } });
  await page.goto("/terminal/ws-123");
  await page.getByRole("tab", { name: "Workspace Chat" }).click();
  await expect(page.getByLabel("Assistant").first()).toBeVisible();
  await expect(page.locator(".acp-workspace")).toHaveCSS("background-color", "rgb(12, 13, 16)");
});

for (const { session, options } of [
  { session: "terminal", options: "Terminal options" },
  { session: "chat", options: "Chat options" },
] as const) {
  test(`phone deletes the open workspace from its ${session} options`, async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await installControllableTerminalWebSockets(page, session === "chat" ? { acpState: acpChatState } : undefined);
    await setupTerminalMocks(
      page,
      session === "chat" ? { runtime: { ...workspaceRuntime, sessions: [acpChatSession] } } : undefined,
    );

    await page.goto("/m/workspaces/local/ws-123");
    if (session === "chat") {
      await expect(
        page.getByLabel("Assistant").getByText("Added a bounded retry with backoff and a test for the give-up path."),
      ).toBeVisible();
    }
    await page.getByRole("button", { name: options }).click();
    await page.getByRole("dialog", { name: options }).getByRole("button", { name: "Delete workspace…" }).click();
    const confirmation = page.getByRole("dialog", { name: "Delete workspace?" });
    await expect(confirmation).toBeVisible();

    const deleted = page.waitForRequest(
      (request) => request.method() === "DELETE" && new URL(request.url()).pathname === "/api/v1/workspaces/ws-123",
    );
    await confirmation.getByRole("button", { name: "Delete workspace", exact: true }).click();
    await deleted;
    await expect(page).toHaveURL(/\/m\/workspaces$/);
  });
}

test("phone sends a quick action prompt to the open ACP chat or launches a new session", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await installControllableTerminalWebSockets(page, { acpState: acpChatState });
  await setupTerminalMocks(page, {
    runtime: {
      launch_targets: [
        { key: "codex-acp", label: "Workspace Chat", kind: "acp", source: "config", available: true },
        { key: "helper", label: "Helper", kind: "agent", source: "config", available: true },
      ],
      sessions: [acpChatSession],
    },
  });
  await page.route("**/api/v1/settings", async (route) => {
    if (route.request().method() !== "GET") {
      await route.fallback();
      return;
    }
    await route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({
        ...mockSettings,
        quick_actions: [
          {
            label: "Review PR",
            agent: "missing",
            prompt: "Review this pull request for regressions and edge cases.\nList concrete findings.",
          },
          {
            label: "Fix CI",
            agent: "helper",
            prompt: "Inspect the failing CI checks and fix the root cause.",
          },
        ],
      }),
    });
  });

  const handoffRequests: Array<Record<string, unknown>> = [];
  await page.route("**/api/v1/workspaces/ws-123/runtime/agent-handoffs", async (route) => {
    const body = route.request().postDataJSON() as Record<string, unknown>;
    handoffRequests.push(body);
    await route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({
        session: {
          key: "ws-123:helper",
          workspace_id: "ws-123",
          target_key: "helper",
          label: "Helper",
          kind: "agent",
          status: "running",
          created_at: "2026-04-10T12:05:00Z",
        },
        initial_message: { state: "delivered", target_key: "helper", message_bytes: 53 },
      }),
    });
  });

  await page.goto("/m/workspaces/local/ws-123");
  await expect(
    page.getByLabel("Assistant").getByText("Added a bounded retry with backoff and a test for the give-up path."),
  ).toBeVisible();

  await page.getByRole("button", { name: "Chat options" }).click();
  const chatOptions = page.getByRole("dialog", { name: "Chat options" });
  await expect(chatOptions).toBeVisible();
  await chatOptions.getByRole("button", { name: /Quick actions/ }).click();

  const quickActions = page.getByRole("dialog", { name: "Quick actions" });
  await expect(quickActions).toBeVisible();
  await expect(quickActions.getByRole("button", { name: "Send Review PR to Workspace Chat" })).toBeVisible();
  await expect(quickActions.getByRole("button", { name: "Send Fix CI to Workspace Chat" })).toBeVisible();
  await expect(quickActions.getByRole("button", { name: "Launch Fix CI in new Helper session" })).toBeVisible();
  await expect(quickActions.getByRole("button", { name: /Launch Review PR/ })).toHaveCount(0);

  // Phone layout guard: zero horizontal overflow and buttons stay inside the viewport.
  const layout = await page.evaluate(() => ({
    scrollWidth: document.documentElement.scrollWidth,
    innerWidth: window.innerWidth,
  }));
  expect(layout.scrollWidth).toBeLessThanOrEqual(layout.innerWidth);
  const launchBox = await quickActions
    .getByRole("button", { name: "Launch Fix CI in new Helper session" })
    .boundingBox();
  expect(launchBox).not.toBeNull();
  expect(launchBox!.x + launchBox!.width).toBeLessThanOrEqual(390);

  await quickActions.getByRole("button", { name: "Send Review PR to Workspace Chat" }).click();
  await expect(quickActions).toBeHidden();

  await expect
    .poll(() =>
      page.evaluate(() => {
        const sockets = (
          window as unknown as {
            __kenn_forgeControllableTerminalSockets: Array<{ url: string; sent: string[] }>;
          }
        ).__kenn_forgeControllableTerminalSockets;
        const chatSocket = sockets.find(({ url }) => new URL(url).searchParams.get("protocol") === "acp");
        return (chatSocket?.sent ?? []).map((raw) => JSON.parse(raw) as { type: string; text?: string });
      }),
    )
    .toContainEqual(
      expect.objectContaining({
        type: "prompt",
        text: "Review this pull request for regressions and edge cases.\nList concrete findings.",
      }),
    );

  // Launching a quick action in a new session still works from the same sheet.
  await page.getByRole("button", { name: "Chat options" }).click();
  await page
    .getByRole("dialog", { name: "Chat options" })
    .getByRole("button", { name: /Quick actions/ })
    .click();
  await page
    .getByRole("dialog", { name: "Quick actions" })
    .getByRole("button", { name: "Launch Fix CI in new Helper session" })
    .click();
  await expect
    .poll(() => handoffRequests)
    .toEqual([
      {
        target_key: "helper",
        message: "Inspect the failing CI checks and fix the root cause.",
      },
    ]);
});

test("phone quick actions truncate long prompt previews without clipping the launch icon on a shell", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await installControllableTerminalWebSockets(page);
  await setupTerminalMocks(page, {
    runtime: {
      launch_targets: [{ key: "helper", label: "Helper", kind: "agent", source: "config", available: true }],
      sessions: [],
    },
  });
  const longPrompt =
    "Investigate every failing check across the full build, inspect the regression in detail, add focused tests, and verify the fix locally before pushing.";
  await page.route("**/api/v1/settings", async (route) => {
    if (route.request().method() !== "GET") {
      await route.fallback();
      return;
    }
    await route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({
        ...mockSettings,
        quick_actions: [{ label: "Fix CI thoroughly across all checks", agent: "helper", prompt: longPrompt }],
      }),
    });
  });

  const handoffRequests: Array<Record<string, unknown>> = [];
  await page.route("**/api/v1/workspaces/ws-123/runtime/agent-handoffs", async (route) => {
    handoffRequests.push(route.request().postDataJSON() as Record<string, unknown>);
    await route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({
        session: {
          key: "ws-123:helper",
          workspace_id: "ws-123",
          target_key: "helper",
          label: "Helper",
          kind: "agent",
          status: "running",
          created_at: "2026-04-10T12:05:00Z",
        },
        initial_message: { state: "delivered", target_key: "helper", message_bytes: longPrompt.length },
      }),
    });
  });

  await page.goto("/m/workspaces/local/ws-123");
  await expect(page.getByRole("combobox", { name: /Terminal session/ })).toHaveText("Workspace");

  await page.getByRole("button", { name: "Terminal options" }).click();
  await page
    .getByRole("dialog", { name: "Terminal options" })
    .getByRole("button", { name: /Quick actions/ })
    .click();

  const quickActions = page.getByRole("dialog", { name: "Quick actions" });
  await expect(quickActions).toBeVisible();
  const actionButton = quickActions.getByRole("button", { name: "Fix CI thoroughly across all checks" });
  await expect(actionButton).toBeVisible();

  const metrics = await page.evaluate(() => {
    const dialog = document.querySelector<HTMLElement>('[role="dialog"][aria-label="Quick actions"]');
    const body = dialog?.querySelector<HTMLElement>(".kit-modal-body");
    return {
      docScrollWidth: document.documentElement.scrollWidth,
      innerWidth: window.innerWidth,
      bodyScrollWidth: body?.scrollWidth ?? 0,
      bodyClientWidth: body?.clientWidth ?? 0,
    };
  });
  expect(metrics.docScrollWidth).toBeLessThanOrEqual(metrics.innerWidth);
  expect(metrics.bodyScrollWidth).toBeLessThanOrEqual(metrics.bodyClientWidth);

  const buttonBox = await actionButton.boundingBox();
  const launchIconBox = await actionButton.locator("> svg").boundingBox();
  expect(buttonBox).not.toBeNull();
  expect(launchIconBox).not.toBeNull();
  expect(buttonBox!.x + buttonBox!.width).toBeLessThanOrEqual(390);
  expect(launchIconBox!.x + launchIconBox!.width).toBeLessThanOrEqual(390);
  expect(launchIconBox!.width).toBeGreaterThanOrEqual(16);

  await actionButton.click();
  await expect.poll(() => handoffRequests).toEqual([{ target_key: "helper", message: longPrompt }]);
});

test("chat messages stay put when a new message makes the conversation scroll", async ({
  baseURL,
  browserName,
  playwright,
}) => {
  test.skip(browserName !== "chromium", "--hide-scrollbars is a Chromium launch argument");
  // Headless Chromium hides scrollbars by default, which would hide the
  // scrollbar-width shift this test guards against.
  const browser = await playwright.chromium.launch({ ignoreDefaultArgs: ["--hide-scrollbars"] });
  try {
    const page = await browser.newPage({ baseURL: baseURL!, viewport: { width: 1700, height: 900 } });
    await installControllableTerminalWebSockets(page, { acpState: acpChatState });
    await setupTerminalMocks(page, { runtime: { ...workspaceRuntime, sessions: [acpChatSession] } });

    await page.goto("/terminal/ws-123");
    await page.getByRole("tab", { name: "Workspace Chat" }).click();
    const firstMessage = page.getByLabel("Assistant").first();
    await expect(firstMessage).toBeVisible();
    const scroller = page.locator(".conversation");
    await expect(scroller).toHaveAttribute("data-kit-overlay-scroll-viewport", "");
    await expect.poll(() => scroller.evaluate((element) => element.scrollHeight > element.clientHeight)).toBe(false);
    const shortBox = await firstMessage.boundingBox();

    const messages = Array.from({ length: 60 }, (_, index) => ({
      id: `entry-${index}`,
      previousId: index === 0 ? "" : `entry-${index - 1}`,
      version: 1,
      role: index % 2 === 0 ? "user" : "assistant",
      text: `Message ${index}`,
    }));
    await emitTerminalControl(page, acpChatSession.key, {
      ...acpChatState,
      messages,
      messageCount: messages.length,
      messageCursor: messages.length,
      lastMessageId: "entry-59",
    });
    await expect(page.getByLabel("Assistant").getByText("Message 59", { exact: true }).first()).toBeVisible();
    await expect(page.locator(".acp-workspace > .kit-scrollbar--y")).toHaveCount(1);

    const metrics = await scroller.evaluate((element: HTMLElement) => ({
      scrolls: element.scrollHeight > element.clientHeight,
      scrollbarWidth: element.offsetWidth - element.clientWidth,
    }));
    expect(metrics.scrolls).toBe(true);
    expect(metrics.scrollbarWidth).toBe(0);
    expect((await firstMessage.boundingBox())?.x).toBe(shortBox?.x);
  } finally {
    await browser.close();
  }
});

test("phone keeps the durable workspace terminal available when runtime discovery fails", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await installControllableTerminalWebSockets(page);
  await setupTerminalMocks(page);
  await page.route(
    (url) => url.pathname === "/api/v1/workspaces/ws-123/runtime",
    async (route) => {
      await route.fulfill({
        status: 503,
        contentType: "application/problem+json",
        body: JSON.stringify(problem("serviceUnavailable", 503, "runtime discovery unavailable")),
      });
    },
  );

  await page.goto("/m/workspaces/local/ws-123");

  await expect(page.getByRole("combobox", { name: /Terminal session/ })).toHaveText("Workspace");
  await expect(page.locator(".mobile-workspace-terminal__stage")).toBeVisible();
  await expect(page.getByText("Runtime sessions unavailable")).toBeVisible();
  await expect(page.getByRole("button", { name: "Retry runtime sessions" })).toBeVisible();
});

test("phone dismisses stop confirmation when the selected session generation changes", async ({ page }) => {
  await page.clock.install();
  await page.setViewportSize({ width: 390, height: 844 });
  const runtimeEvents: RuntimeEvents = { launches: [], renames: [], deletes: [] };
  const mocked = await setupTerminalMocks(page, {
    runtimeEvents,
    runtime: {
      ...workspaceRuntime,
      sessions: [
        {
          key: "ws-123:codex",
          workspace_id: "ws-123",
          target_key: "codex",
          label: "Codex",
          kind: "agent",
          status: "running",
          created_at: "2026-04-10T12:00:00Z",
        },
      ],
    },
  });

  await page.goto("/m/workspaces/local/ws-123");
  await page.getByRole("button", { name: "Terminal options" }).click();
  await page.getByRole("button", { name: "Stop terminal Codex" }).click();
  await expect(page.getByRole("dialog", { name: "Stop terminal?" })).toBeVisible();

  mocked.runtime.sessions = mocked.runtime.sessions.map((session) => ({
    ...session,
    created_at: "2026-04-10T12:05:00Z",
  }));
  await page.clock.fastForward(5_100);

  await expect(page.getByRole("dialog", { name: "Stop terminal?" })).toHaveCount(0);
  expect(runtimeEvents.deletes).toEqual([]);
});

test("phone applies a launched session before the runtime reconcile finishes", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  const mocked = await setupTerminalMocks(page);
  let runtimeReads = 0;
  let releaseReconcile: () => void = () => {};
  const reconcilePending = new Promise<void>((resolve) => {
    releaseReconcile = resolve;
  });
  await page.route(
    (url) => url.pathname === "/api/v1/workspaces/ws-123/runtime",
    async (route) => {
      if (route.request().method() !== "GET") {
        await route.fallback();
        return;
      }
      runtimeReads += 1;
      if (runtimeReads > 2) await reconcilePending;
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify(mocked.runtime),
      });
    },
  );

  try {
    await page.goto("/m/workspaces/local/ws-123");
    await page.getByRole("button", { name: "Terminal options" }).click();
    await page.getByRole("button", { name: "New terminal" }).click();
    await page.getByRole("dialog", { name: "Launch workspace session" }).getByRole("button", { name: "Codex" }).click();

    await expect.poll(() => runtimeReads).toBe(3);
    await expect(page.getByRole("combobox", { name: /Terminal session/ })).toHaveText("Codex");
  } finally {
    releaseReconcile();
  }
});

test("phone removes a stopped session before the runtime reconcile finishes", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  const mocked = await setupTerminalMocks(page, {
    runtime: {
      ...workspaceRuntime,
      sessions: [
        {
          key: "ws-123:codex",
          workspace_id: "ws-123",
          target_key: "codex",
          label: "Codex",
          kind: "agent",
          status: "running",
          created_at: "2026-04-10T12:00:00Z",
        },
      ],
    },
  });
  let runtimeReads = 0;
  let releaseReconcile: () => void = () => {};
  const reconcilePending = new Promise<void>((resolve) => {
    releaseReconcile = resolve;
  });
  await page.route(
    (url) => url.pathname === "/api/v1/workspaces/ws-123/runtime",
    async (route) => {
      if (route.request().method() !== "GET") {
        await route.fallback();
        return;
      }
      runtimeReads += 1;
      if (runtimeReads > 1) await reconcilePending;
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify(mocked.runtime),
      });
    },
  );

  try {
    await page.goto("/m/workspaces/local/ws-123");
    await page.getByRole("button", { name: "Terminal options" }).click();
    await page.getByRole("button", { name: "Stop terminal Codex" }).click();
    await page.getByRole("dialog", { name: "Stop terminal?" }).getByRole("button", { name: "Stop terminal" }).click();

    await expect.poll(() => runtimeReads).toBe(2);
    await expect(page.getByRole("combobox", { name: /Terminal session/ })).toHaveText("Workspace");
  } finally {
    releaseReconcile();
  }
});

test("phone runtime mutation failures remain visible with an existing session", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await setupTerminalMocks(page, {
    runtime: {
      ...workspaceRuntime,
      sessions: [
        {
          key: "ws-123:codex",
          workspace_id: "ws-123",
          target_key: "codex",
          label: "Codex",
          kind: "agent",
          status: "running",
          created_at: "2026-04-10T12:00:00Z",
        },
      ],
    },
  });
  await page.route(
    (url) => url.pathname.startsWith("/api/v1/workspaces/ws-123/runtime/sessions"),
    async (route) => {
      const message = route.request().method() === "POST" ? "launch service unavailable" : "stop service unavailable";
      await route.fulfill({
        status: 500,
        contentType: "application/problem+json",
        body: JSON.stringify(problem("internalError", 500, message)),
      });
    },
  );

  await page.goto("/m/workspaces/local/ws-123");
  await page.getByRole("button", { name: "Terminal options" }).click();
  await page.getByRole("button", { name: "New terminal" }).click();
  await page
    .getByRole("dialog", { name: "Launch workspace session" })
    .getByRole("button")
    .filter({ hasText: "system" })
    .click();
  const launchFailure = page.locator(".kit-flash-banner").filter({ hasText: /launch/i });
  await expect(launchFailure).toBeVisible();
  await expect(launchFailure).toHaveAttribute("data-kit-tone", "danger");

  await page.getByRole("button", { name: "Close launch session" }).click();
  await page.getByRole("button", { name: "Terminal options" }).click();
  await page.getByRole("button", { name: "Stop terminal Codex" }).click();
  await page.getByRole("dialog", { name: "Stop terminal?" }).getByRole("button", { name: "Stop terminal" }).click();
  const stopFailure = page.locator(".kit-flash-banner").filter({ hasText: /stop/i });
  await expect(stopFailure).toBeVisible();
  await expect(stopFailure).toHaveAttribute("data-kit-tone", "danger");
});

test("phone terminal sheets reserve global keyboard shortcuts", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await setupTerminalMocks(page, {
    runtime: {
      ...workspaceRuntime,
      sessions: [
        {
          key: "ws-123:codex",
          workspace_id: "ws-123",
          target_key: "codex",
          label: "Codex",
          kind: "agent",
          status: "running",
          created_at: "2026-04-10T12:00:00Z",
        },
      ],
    },
  });

  await page.goto("/m/workspaces/local/ws-123");
  await page.getByRole("button", { name: "Terminal options" }).click();
  await page.keyboard.press("Meta+K");
  await expect(page.getByRole("dialog", { name: "Command palette" })).toHaveCount(0);

  await page.getByRole("button", { name: "New terminal" }).click();
  await page.keyboard.press("Meta+K");
  await expect(page.getByRole("dialog", { name: "Command palette" })).toHaveCount(0);
});

for (const [status, heading] of [
  ["deleting", "Deleting workspace…"],
  ["deletion_failed", "Workspace deletion failed"],
] as const) {
  test(`phone labels the ${status} workspace state accurately`, async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await setupTerminalMocks(page, {
      workspace: { ...testWorkspace, status } as WorkspaceFixture,
    });

    await page.goto("/m/workspaces/local/ws-123");

    await expect(page.locator(".mobile-workspace-terminal__state strong")).toHaveText(heading);
  });
}

test("phone terminal clears a draft before falling back to another session", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await installControllableTerminalWebSockets(page);
  const mocked = await setupTerminalMocks(page, {
    runtime: {
      ...workspaceRuntime,
      sessions: [
        {
          key: "ws-123:codex",
          workspace_id: "ws-123",
          target_key: "codex",
          label: "Codex",
          kind: "agent",
          status: "running",
          created_at: "2026-04-10T12:00:00Z",
        },
        {
          key: "ws-123:plain_shell",
          workspace_id: "ws-123",
          target_key: "plain_shell",
          label: "Shell",
          kind: "shell",
          status: "running",
          created_at: "2026-04-10T12:01:00Z",
        },
      ],
    },
  });

  await page.goto("/m/workspaces/local/ws-123");
  await expect(page.getByRole("combobox", { name: /Terminal session/ })).toHaveText("Codex");
  await page.getByRole("button", { name: "Open terminal composer" }).click();
  await page.getByRole("textbox", { name: "Terminal command" }).fill("do not send elsewhere");

  await expect
    .poll(() =>
      page.evaluate(() =>
        (
          window as unknown as {
            __kenn_forgeControllableTerminalSockets: Array<{ url: string }>;
          }
        ).__kenn_forgeControllableTerminalSockets.some(({ url }) => url.includes(encodeURIComponent("ws-123:codex"))),
      ),
    )
    .toBe(true);
  mocked.runtime.sessions = mocked.runtime.sessions.filter(({ key }) => key !== "ws-123:codex");
  await emitTerminalControl(page, "ws-123:codex", { type: "exited", code: 0 });

  await expect(page.getByRole("combobox", { name: /Terminal session/ })).toHaveText("Shell");
  await expect(page.getByRole("textbox", { name: "Terminal command" })).toHaveCount(0);
  await page.getByRole("button", { name: "Open terminal composer" }).click();
  await expect(page.getByRole("textbox", { name: "Terminal command" })).toHaveValue("");
});

test("phone terminal clears a draft when the selected session is relaunched with the same key", async ({ page }) => {
  await page.clock.install();
  await page.setViewportSize({ width: 390, height: 844 });
  await installControllableTerminalWebSockets(page);
  const mocked = await setupTerminalMocks(page, {
    runtime: {
      ...workspaceRuntime,
      sessions: [
        {
          key: "ws-123:codex",
          workspace_id: "ws-123",
          target_key: "codex",
          label: "Codex",
          kind: "agent",
          status: "running",
          created_at: "2026-04-10T12:00:00Z",
        },
      ],
    },
  });

  await page.goto("/m/workspaces/local/ws-123");
  await page.getByRole("button", { name: "Open terminal composer" }).click();
  await page.getByRole("textbox", { name: "Terminal command" }).fill("belongs to the old session");

  mocked.runtime.sessions = mocked.runtime.sessions.map((session) => ({
    ...session,
    created_at: "2026-04-10T12:05:00Z",
  }));
  await page.clock.fastForward(5_100);

  await expect(page.getByRole("textbox", { name: "Terminal command" })).toHaveCount(0);
  await page.getByRole("button", { name: "Open terminal composer" }).click();
  await expect(page.getByRole("textbox", { name: "Terminal command" })).toHaveValue("");
});

test("phone workspace list opens a linked item and returns to the list", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await setupTerminalMocks(page);

  await page.goto("/m/workspaces");
  await page.getByRole("button", { name: "Open linked item #42" }).click();

  await expect(page).toHaveURL(/\/m\/workspaces\/local\/ws-123\/item$/);
  await expect(page.getByRole("button", { name: "Back to workspaces" })).toBeVisible();
  await page.getByRole("button", { name: "Back to workspaces" }).click();
  await expect(page).toHaveURL(/\/m\/workspaces$/);
});

test("phone item routes do not start terminal runtime work without a terminal origin", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await installControllableTerminalWebSockets(page);
  const runtimeRequests: string[] = [];
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (request.method() === "GET" && url.pathname.endsWith("/runtime")) runtimeRequests.push(url.pathname);
  });
  await setupTerminalMocks(page, {
    runtime: {
      ...workspaceRuntime,
      sessions: [
        {
          key: "ws-123:codex",
          workspace_id: "ws-123",
          target_key: "codex",
          label: "Codex",
          kind: "agent",
          status: "running",
          created_at: "2026-04-10T12:00:00Z",
        },
      ],
    },
  });

  await page.goto("/m/workspaces");
  await page.getByRole("button", { name: "Open linked item #42" }).click();
  await expect(page).toHaveURL(/\/m\/workspaces\/local\/ws-123\/item$/);
  await expect(page.locator(".mobile-workspace-item .pull-detail .detail-title")).toBeVisible();

  await page.goto("/m/workspaces/local/ws-123/item");
  await expect(page.locator(".mobile-workspace-item .pull-detail .detail-title")).toBeVisible();
  expect(runtimeRequests).toEqual([]);
  await expect
    .poll(() =>
      page.evaluate(
        () =>
          (
            window as unknown as {
              __kenn_forgeControllableTerminalSockets: Array<{ url: string }>;
            }
          ).__kenn_forgeControllableTerminalSockets.filter(({ url }) => url.includes("/ws/v1/workspaces/")).length,
      ),
    )
    .toBe(0);
});

test("phone pull request workspace action stays in the mobile workspace workflow", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await setupTerminalMocks(page);
  await installLinkedItemWorkspaceDetail(page, "pull_request", testWorkspace);

  await page.goto("/m/workspaces");
  await page.getByRole("button", { name: "Open linked item #42" }).click();
  await page.getByRole("button", { name: "Open Workspace" }).click();

  await expect(page).toHaveURL(/\/m\/workspaces\/local\/ws-123$/);
  await page.getByRole("button", { name: "Back to workspaces" }).click();
  await expect(page).toHaveURL(/\/m\/workspaces$/);
});

test("phone list item tabs open a workspace that returns to the list", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await setupTerminalMocks(page);
  await installLinkedItemWorkspaceDetail(page, "pull_request", testWorkspace);

  await page.goto("/m/workspaces");
  await page.getByRole("button", { name: "Open linked item #42" }).click();
  await page.getByRole("tab", { name: "Files" }).click();
  await page.getByRole("tab", { name: "Conversation" }).click();
  await page.getByRole("button", { name: "Open Workspace" }).click();

  await expect(page).toHaveURL(/\/m\/workspaces\/local\/ws-123$/);
  await page.getByRole("button", { name: "Back to workspaces" }).click();
  await expect(page).toHaveURL(/\/m\/workspaces$/);
});

test("phone issue workspace action returns to its mobile terminal", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await setupTerminalMocks(page, { workspace: testIssueWorkspace });
  await installLinkedItemWorkspaceDetail(page, "issue", testIssueWorkspace);

  await page.goto("/m/workspaces/local/ws-issue-7/item");
  await page.getByRole("button", { name: "Open Workspace" }).click();

  await expect(page).toHaveURL(/\/m\/workspaces\/local\/ws-issue-7$/);
  await expect(page.getByRole("combobox", { name: /Terminal session/ })).toHaveText("Workspace");
});

test("direct phone workspace item tabs return to the workspace terminal", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await setupTerminalMocks(page);

  await page.goto("/m/workspaces");
  await page.goto("/m/workspaces/local/ws-123/item");
  await page.getByRole("tab", { name: "Files" }).click();
  await expect(page).toHaveURL(/\/m\/workspaces\/local\/ws-123\/item\/files$/);

  await page.getByRole("button", { name: "Back to workspace terminal" }).click();
  await expect(page).toHaveURL(/\/m\/workspaces\/local\/ws-123$/);

  await page.evaluate(() => history.back());
  await expect(page).toHaveURL(/\/m\/workspaces$/);
});

test("phone workspace item fits its tabs and diff controls in two rows", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await setupTerminalMocks(page);

  await page.route("**/api/v1/pulls/github/acme/widgets/42/commits", async (route) => {
    await route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({
        commits: [
          {
            sha: "abc1234567890123456789012345678901234567",
            message: "commit one",
            authored_at: "2026-04-01T00:00:00Z",
            author_name: "user-a",
          },
        ],
      }),
    });
  });

  await page.goto("/m/workspaces/local/ws-123/item/files");

  const header = page.locator(".mobile-workspace-item__toolbar");
  await expect(header.getByRole("button", { name: "Back to workspace terminal" })).toBeVisible();
  await expect(header.getByRole("tab", { name: "Files" })).toHaveAttribute("aria-selected", "true");
  await expect(header.getByRole("button", { name: "Menu" })).toBeVisible();

  const toolbar = page.locator(".diff-toolbar");
  const category = toolbar.getByRole("combobox", { name: /^Files: All/ });
  const scope = toolbar.getByRole("button", { name: /Select commit range/ });
  const jump = toolbar.getByRole("button", { name: "Jump to file" });
  const more = toolbar.getByRole("button", { name: "More diff filters" });
  for (const control of [category, scope, jump, more]) await expect(control).toBeVisible();

  // Every diff control shares one row and stays on screen.
  const boxes = await Promise.all([category, scope, jump, more].map((control) => control.boundingBox()));
  const tops = boxes.map((box) => Math.round(box!.y));
  expect(new Set(tops).size).toBe(1);
  for (const box of boxes) expect(box!.x + box!.width).toBeLessThanOrEqual(390);

  // The file tree starts hidden; the overflow menu brings it back.
  await expect(page.locator(".files-sidebar")).toHaveCount(0);

  // The commit menu opens from mid-toolbar but must stay on screen, Clear included.
  await scope.click();
  const scopeMenu = page.locator(".diff-scope-picker__menu");
  const commitRow = scopeMenu.getByRole("button", { name: /commit one/ });
  await expect(commitRow).toBeVisible();
  for (const element of [scopeMenu, commitRow]) {
    const box = await element.boundingBox();
    expect(box!.x).toBeGreaterThanOrEqual(0);
    expect(box!.x + box!.width).toBeLessThanOrEqual(390);
  }
  await commitRow.click();
  const clear = scopeMenu.getByRole("button", { name: "Clear" });
  await expect(clear).toBeVisible();
  const clearBox = await clear.boundingBox();
  expect(clearBox!.x + clearBox!.width).toBeLessThanOrEqual(390);
  await clear.click();
  await expect(toolbar.getByRole("button", { name: /Select commit range: HEAD/ })).toBeVisible();
  await scope.click();

  await category.click();
  await page.getByRole("option", { name: /^Code/ }).click();
  await expect(toolbar.getByRole("combobox", { name: /^Files: Code/ })).toBeVisible();

  await more.click();
  await expect(page.getByRole("button", { name: /(Collapse|Expand) all diffs/ })).toBeVisible();
  await page.getByRole("switch", { name: "File list" }).click();
  await expect(page.locator(".files-sidebar")).toBeVisible();
});

test("phone Fleet workspace terminal opens its linked item", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await setupTerminalMocks(page);
  await page.route("**/api/v1/fleet/hosts/member/workspaces/ws-123", async (route) => {
    await route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify(testWorkspace),
    });
  });
  await page.route(
    (url) => url.pathname === "/api/v1/fleet/hosts/member/workspaces/ws-123/runtime",
    async (route) => {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify(workspaceRuntime),
      });
    },
  );

  await page.goto("/m/workspaces/fleet/member/ws-123");

  await expect(page.getByRole("combobox", { name: /Terminal session/ })).toHaveCount(0);
  await expect(page.getByText("No terminal sessions")).toBeVisible();
  await page.getByRole("button", { name: "Open linked PR #42" }).click();

  await expect(page).toHaveURL(/\/m\/workspaces\/fleet\/member\/ws-123\/item$/);
  await expect(page.locator(".mobile-workspace-item__badge")).toHaveText("PR #42");
  await page.getByRole("button", { name: "Back to workspace terminal" }).click();
  await expect(page).toHaveURL(/\/m\/workspaces\/fleet\/member\/ws-123$/);
});

test("phone workspace setup failure retries through the shared workflow", async ({ page }) => {
  let retryCalls = 0;
  let releaseRetry: () => void = () => {};
  const retryPending = new Promise<void>((resolve) => {
    releaseRetry = resolve;
  });
  await page.setViewportSize({ width: 390, height: 844 });
  await setupTerminalMocks(page, {
    workspace: {
      ...testWorkspace,
      status: "error",
      error_message: "tmux bootstrap failed",
    },
    workspaceRetryResponse: {
      status: 202,
      body: { ...testWorkspace, status: "creating" },
    },
  });
  await page.route("**/api/v1/workspaces/ws-123/retry", async (route) => {
    retryCalls += 1;
    await retryPending;
    await route.fulfill({
      status: 202,
      contentType: "application/json",
      body: JSON.stringify({ ...testWorkspace, status: "creating" }),
    });
  });

  await page.goto("/m/workspaces/local/ws-123");
  const state = page.locator(".mobile-workspace-terminal__state");
  await expect(state).toContainText("tmux bootstrap failed");
  await state.getByRole("button", { name: "Retry" }).click();

  await expect.poll(() => retryCalls).toBe(1);
  await expect(state.getByRole("button", { name: "Retry" })).toBeDisabled();
  releaseRetry();
  await expect(state).toContainText("Setting up workspace…");
});

test("typed workspace deletion returns the phone workflow to the workspace list", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await installControllableTerminalWebSockets(page);
  await page.addInitScript(() => {
    const instances: Array<{
      listeners: Map<string, Set<(event: MessageEvent) => void>>;
    }> = [];

    class FakeEventSource {
      listeners = new Map<string, Set<(event: MessageEvent) => void>>();

      constructor() {
        instances.push(this);
      }

      addEventListener(type: string, callback: (event: MessageEvent) => void): void {
        const bucket = this.listeners.get(type) ?? new Set();
        bucket.add(callback);
        this.listeners.set(type, bucket);
      }

      close(): void {}
    }

    (window as typeof window & { EventSource: typeof EventSource }).EventSource =
      FakeEventSource as unknown as typeof EventSource;
    (
      window as typeof window & {
        __emitWorkspaceDeleted: (payload: Record<string, unknown>) => void;
      }
    ).__emitWorkspaceDeleted = (payload) => {
      const event = new MessageEvent("workspace_deleted", { data: JSON.stringify(payload) });
      for (const instance of instances) {
        for (const listener of instance.listeners.get("workspace_deleted") ?? []) listener(event);
      }
    };
  });
  await setupTerminalMocks(page, {
    runtime: {
      ...workspaceRuntime,
      sessions: [
        {
          key: "ws-123:codex",
          workspace_id: "ws-123",
          target_key: "codex",
          label: "Codex",
          kind: "agent",
          status: "running",
          created_at: "2026-04-10T12:00:00Z",
        },
        {
          key: "ws-123:plain_shell",
          workspace_id: "ws-123",
          target_key: "plain_shell",
          label: "Shell",
          kind: "shell",
          status: "running",
          created_at: "2026-04-10T12:01:00Z",
        },
      ],
    },
  });

  await page.goto("/m/workspaces/local/ws-123");
  await expect(page.locator(".session-host-wrapper")).toHaveCount(3);
  await page.evaluate(() => {
    (
      window as typeof window & {
        __emitWorkspaceDeleted: (payload: Record<string, unknown>) => void;
      }
    ).__emitWorkspaceDeleted({
      workspace_id: "ws-123",
      provider: "github",
      platform_host: "github.com",
      owner: "acme",
      name: "widgets",
      repo_path: "acme/widgets",
      number: 42,
      item_type: "pull_request",
    });
  });

  await expect(page).toHaveURL(/\/m\/workspaces$/);
  await expect(page.locator(".session-host-wrapper")).toHaveCount(0);
});

test("missing phone workspace runtime returns to the workspace list", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await setupTerminalMocks(page);
  await page.route(
    (url) => url.pathname === "/api/v1/workspaces/ws-123/runtime",
    async (route) => {
      await route.fulfill({
        status: 404,
        contentType: "application/problem+json",
        body: JSON.stringify({ status: 404, code: "workspaceNotFound", detail: "workspace not found" }),
      });
    },
  );

  await page.goto("/m/workspaces/local/ws-123");

  await expect(page).toHaveURL(/\/m\/workspaces$/);
});

test("missing phone workspace item returns to the workspace list", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await setupTerminalMocks(page);
  await page.route(
    (url) => url.pathname === "/api/v1/workspaces/ws-123",
    async (route) => {
      await route.fulfill({
        status: 404,
        contentType: "application/problem+json",
        body: JSON.stringify({ status: 404, code: "workspaceNotFound", detail: "workspace not found" }),
      });
    },
  );

  await page.goto("/m/workspaces/local/ws-123/item");

  await expect(page).toHaveURL(/\/m\/workspaces$/);
});

test("unavailable Fleet runtime stays in context with Reconnect", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await setupTerminalMocks(page);
  await page.route("**/api/v1/fleet/hosts/member/workspaces/ws-123", async (route) => {
    await route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify(testWorkspace),
    });
  });
  await page.route(
    (url) => url.pathname === "/api/v1/fleet/hosts/member/workspaces/ws-123/runtime",
    async (route) => {
      await route.fulfill({
        status: 404,
        contentType: "application/problem+json",
        body: JSON.stringify({ status: 404, code: "notFound", detail: "Fleet host unavailable" }),
      });
    },
  );

  await page.goto("/m/workspaces/fleet/member/ws-123");

  await expect(page).toHaveURL(/\/m\/workspaces\/fleet\/member\/ws-123$/);
  await expect(page.getByText("Terminal runtime unavailable")).toBeVisible();
  await expect(page.getByRole("button", { name: "Reconnect" })).toBeVisible();
});

test.describe("terminal state icons", () => {
  test.beforeEach(async ({ page }) => {
    await page.addInitScript(clearWorkspaceSidebarTabStorage);
    await page.addInitScript(() => {
      localStorage.removeItem("kenn-forge-workspace-sidebar-open");
      localStorage.removeItem("kenn-forge-workspace-sidebar-width");
    });
  });

  test("creating workspace shows spinner icon", async ({ page }) => {
    await setupTerminalMocks(page, {
      workspace: {
        ...testWorkspace,
        status: "creating",
      },
    });

    await page.goto("/terminal/ws-123");

    const stateMessage = page.locator(".state-message");
    await expect(stateMessage).toContainText("Setting up workspace...");
    await expect(stateMessage.locator(".kit-spinner")).toBeVisible();
  });

  test("refresh preserves workspace diff target and commit selection", async ({ page }) => {
    const diffRequests: string[] = [];
    const commitRequests: string[] = [];
    await setupTerminalMocks(page, { diffRequests, commitRequests });

    await page.goto("/terminal/ws-123");
    await page.locator(".panel-toggle-btn", { hasText: "Diff" }).click();

    await expect.poll(() => hasWorkspaceDiffRequest(diffRequests, { base: "head" })).toBe(true);

    await page.getByRole("button", { name: "Compare with merge target" }).click();
    await expect.poll(() => hasWorkspaceDiffRequest(diffRequests, { base: "merge-target" })).toBe(true);

    await page.getByRole("button", { name: /Select commit range/ }).click();
    await page.getByRole("button", { name: /second commit/ }).click();
    await expect.poll(() => hasWorkspaceDiffRequest(diffRequests, { base: "merge-target", commit: "sha2" })).toBe(true);

    diffRequests.length = 0;
    commitRequests.length = 0;
    await page.getByRole("button", { name: "Refresh workspace details" }).click();

    await expect.poll(() => hasWorkspaceDiffRequest(diffRequests, { base: "merge-target", commit: "sha2" })).toBe(true);
    await expect.poll(() => commitRequests.length).toBeGreaterThan(0);
    await expect(page.getByRole("button", { name: "Compare with merge target" })).toHaveAttribute(
      "aria-pressed",
      "true",
    );
  });

  test("refresh clears workspace diff commit selection when the commit disappears", async ({ page }) => {
    const diffRequests: string[] = [];
    const commitRequests: string[] = [];
    await setupTerminalMocks(page, {
      diffRequests,
      commitRequests,
      workspaceCommitResponses: [
        [
          {
            sha: "sha2",
            message: "second commit",
            author_name: "Alice",
            authored_at: "2026-01-01T00:00:00Z",
          },
        ],
        [
          {
            sha: "sha3",
            message: "third commit",
            author_name: "Alice",
            authored_at: "2026-01-02T00:00:00Z",
          },
        ],
      ],
    });

    await page.goto("/terminal/ws-123");
    await page.locator(".panel-toggle-btn", { hasText: "Diff" }).click();

    await page.getByRole("button", { name: "Compare with merge target" }).click();
    await expect.poll(() => hasWorkspaceDiffRequest(diffRequests, { base: "merge-target" })).toBe(true);

    const scopeTrigger = page.getByRole("button", { name: /Select commit range/ });
    await scopeTrigger.click();
    await page.getByRole("button", { name: /second commit/ }).click();
    await expect.poll(() => hasWorkspaceDiffRequest(diffRequests, { base: "merge-target", commit: "sha2" })).toBe(true);
    await expect(scopeTrigger).toHaveAccessibleName(/Select commit range: sha2/);

    diffRequests.length = 0;
    commitRequests.length = 0;
    await page.getByRole("button", { name: "Refresh workspace details" }).click();

    await expect.poll(() => commitRequests.length).toBeGreaterThan(0);
    await expect.poll(() => hasWorkspaceDiffRequest(diffRequests, { base: "merge-target", commit: null })).toBe(true);
    expect(diffRequests.some((requestURL) => new URL(requestURL).searchParams.get("commit") === "sha2")).toBe(false);
    await expect(scopeTrigger).toHaveAccessibleName(/Select commit range: HEAD/);
    await expect(page.getByRole("button", { name: "Compare with merge target" })).toHaveAttribute(
      "aria-pressed",
      "true",
    );
  });

  test("workspace load failure shows alert icon and retry recovers", async ({ page }) => {
    await setupTerminalMocks(page, {
      workspaceDetailResponses: [
        {
          status: 500,
          body: problem("internalError", 500),
        },
        {
          status: 200,
          body: testWorkspace,
        },
      ],
    });

    await page.goto("/terminal/ws-123");

    const stateMessage = page.locator(".state-message.error");
    await expect(stateMessage).toContainText("Failed to load workspace (500)");
    await expect(stateMessage.getByLabel("Workspace load failed")).toBeVisible();

    await stateMessage.getByRole("button", { name: "Retry" }).click();

    await expect(page.locator(".header-name")).toContainText("Add auth middleware");
  });

  test("workspace setup error retries setup and recovers", async ({ page }) => {
    let retryCalls = 0;
    await setupTerminalMocks(page, {
      workspaceDetailResponses: [
        {
          status: 200,
          body: {
            ...testWorkspace,
            status: "error",
            error_message: "tmux bootstrap failed",
          },
        },
        {
          status: 200,
          body: testWorkspace,
        },
      ],
      workspaceRetryResponse: {
        status: 202,
        body: { ...testWorkspace, status: "creating" },
      },
    });
    await page.route("**/api/v1/workspaces/ws-123/retry", async (route) => {
      retryCalls += 1;
      await route.fulfill({
        status: 202,
        contentType: "application/json",
        body: JSON.stringify({
          ...testWorkspace,
          status: "creating",
        }),
      });
    });

    await page.goto("/terminal/ws-123");

    const stateMessage = page.locator(".state-message.error");
    await expect(stateMessage).toContainText("tmux bootstrap failed");
    await expect(stateMessage.getByLabel("Workspace setup failed")).toBeVisible();

    await stateMessage.getByRole("button", { name: "Retry" }).click();

    await expect.poll(() => retryCalls).toBe(1);
    await expect(page.locator(".header-name")).toContainText("Add auth middleware");
  });

  test("workspace setup error can be deleted", async ({ page }) => {
    await setupTerminalMocks(page, {
      workspaceDetailResponses: [
        {
          status: 200,
          body: {
            ...testWorkspace,
            status: "error",
            error_message: "ensure clone failed",
          },
        },
      ],
    });

    await page.goto("/terminal/ws-123");

    const stateMessage = page.locator(".state-message.error");
    await expect(stateMessage).toContainText("ensure clone failed");

    await stateMessage.getByRole("button", { name: "Delete" }).click();
    await page
      .getByRole("dialog", { name: "Delete workspace?" })
      .getByRole("button", { name: "Delete workspace" })
      .click();

    await expect(page).toHaveURL(/\/workspaces$/);
  });

  test("force-delete prompt confirms and retries delete with force=true", async ({ page }) => {
    const deleteRequests: string[] = [];
    page.on("request", (req) => {
      if (req.method() === "DELETE" && req.url().includes("/api/v1/workspaces/ws-123")) {
        deleteRequests.push(req.url());
      }
    });

    await setupTerminalMocks(page, {
      workspaceDeleteResponses: [
        {
          status: 409,
          body: problem("worktreeDirty", 409, "Worktree has uncommitted changes."),
        },
        { status: 204 },
      ],
    });

    await page.goto("/terminal/ws-123");

    await page.locator(".header-bar").getByRole("button", { name: "Delete" }).click();
    await page
      .getByRole("dialog", { name: "Delete workspace?" })
      .getByRole("button", { name: "Delete workspace" })
      .click();

    const dialog = page.getByRole("dialog", {
      name: "Force delete workspace?",
    });
    await expect(dialog).toBeVisible();
    await expect(dialog).toContainText("Worktree has uncommitted changes.");

    await dialog.getByRole("button", { name: "Force delete" }).click();

    await expect(page).toHaveURL(/\/workspaces$/);
    expect(deleteRequests).toHaveLength(2);
    expect(deleteRequests[1]).toContain("force=true");
  });

  test("in-flight successful force DELETE does not yank the user off the route they chose", async ({ page }) => {
    await setupTerminalMocks(page);

    let deleteCount = 0;
    await page.route(
      (url) => url.pathname === "/api/v1/workspaces/ws-123",
      async (route) => {
        if (route.request().method() !== "DELETE") {
          await route.fallback();
          return;
        }
        deleteCount += 1;
        if (deleteCount === 1) {
          await route.fulfill({
            status: 409,
            contentType: "application/json",
            body: JSON.stringify(problem("worktreeDirty", 409, "Worktree has uncommitted changes.")),
          });
          return;
        }
        await new Promise((resolve) => setTimeout(resolve, 400));
        await route.fulfill({ status: 204 });
      },
    );

    await page.goto("/terminal/ws-123");

    await page.locator(".header-bar").getByRole("button", { name: "Delete" }).click();
    await page
      .getByRole("dialog", { name: "Delete workspace?" })
      .getByRole("button", { name: "Delete workspace" })
      .click();

    const dialog = page.getByRole("dialog", {
      name: "Force delete workspace?",
    });
    await expect(dialog).toBeVisible();
    await dialog.getByRole("button", { name: "Force delete" }).click();

    await page.evaluate(() => {
      history.pushState(null, "", "/pulls");
      window.dispatchEvent(new PopStateEvent("popstate"));
    });

    await page.waitForTimeout(700);

    await expect(page).toHaveURL(/\/pulls$/);
  });

  test("force-delete prompt cancel keeps the workspace and the modal closes", async ({ page }) => {
    const deleteRequests: string[] = [];
    page.on("request", (req) => {
      if (req.method() === "DELETE" && req.url().includes("/api/v1/workspaces/ws-123")) {
        deleteRequests.push(req.url());
      }
    });

    await setupTerminalMocks(page, {
      workspaceDeleteResponses: [
        {
          status: 409,
          body: problem("worktreeDirty", 409, "Worktree has uncommitted changes."),
        },
      ],
    });

    await page.goto("/terminal/ws-123");

    await page.locator(".header-bar").getByRole("button", { name: "Delete" }).click();
    await page
      .getByRole("dialog", { name: "Delete workspace?" })
      .getByRole("button", { name: "Delete workspace" })
      .click();

    const dialog = page.getByRole("dialog", {
      name: "Force delete workspace?",
    });
    await expect(dialog).toBeVisible();

    await dialog.getByRole("button", { name: "Cancel" }).click();

    await expect(dialog).toBeHidden();
    await expect(page).not.toHaveURL(/\/workspaces$/);
    expect(deleteRequests).toHaveLength(1);
  });

  test("force-delete prompt traps focus, makes background inert, and restores focus on cancel", async ({ page }) => {
    await setupTerminalMocks(page, {
      workspaceDeleteResponses: [
        {
          status: 409,
          body: problem("worktreeDirty", 409, "Worktree has uncommitted changes."),
        },
      ],
    });

    await page.goto("/terminal/ws-123");

    const headerDelete = page.locator(".header-bar").getByRole("button", { name: "Delete" });
    await headerDelete.click();
    await page
      .getByRole("dialog", { name: "Delete workspace?" })
      .getByRole("button", { name: "Delete workspace" })
      .click();

    const dialog = page.getByRole("dialog", {
      name: "Force delete workspace?",
    });
    await expect(dialog).toBeVisible();

    const cancel = dialog.getByRole("button", { name: "Cancel" });
    const force = dialog.getByRole("button", {
      name: "Force delete",
    });

    // Initial focus lands on Cancel — the safe default for a destructive action.
    await expect(cancel).toBeFocused();

    // The workspace shell beneath the modal is inert and unreachable.
    await expect(page.locator(".terminal-view")).toHaveAttribute("inert", "");

    // The commit check disables Force delete until it finishes; Tab skips disabled buttons.
    await expect(force).toBeEnabled();

    // Tab cycles within the dialog (Cancel -> Force delete -> Cancel).
    await page.keyboard.press("Tab");
    await expect(force).toBeFocused();
    await page.keyboard.press("Tab");
    await expect(cancel).toBeFocused();
    await page.keyboard.press("Shift+Tab");
    await expect(force).toBeFocused();

    // Closing the dialog restores focus to the trigger.
    await cancel.click();
    await expect(dialog).toBeHidden();
    await expect(page.locator(".terminal-view")).not.toHaveAttribute("inert", "");
    await expect(headerDelete).toBeFocused();
  });

  test("force-delete prompt is dismissed when the workspace route changes", async ({ page }) => {
    const deleteRequests: string[] = [];
    page.on("request", (req) => {
      if (req.method() === "DELETE") {
        deleteRequests.push(req.url());
      }
    });

    await setupTerminalMocks(page, {
      workspaceDeleteResponses: [
        {
          status: 409,
          body: problem("worktreeDirty", 409, "Worktree has uncommitted changes."),
        },
      ],
    });

    await page.goto("/terminal/ws-123");

    await page.locator(".header-bar").getByRole("button", { name: "Delete" }).click();
    await page
      .getByRole("dialog", { name: "Delete workspace?" })
      .getByRole("button", { name: "Delete workspace" })
      .click();

    const dialog = page.getByRole("dialog", {
      name: "Force delete workspace?",
    });
    await expect(dialog).toBeVisible();

    // The component persists across workspaceId changes (no {#key} wrapper),
    // so the prompt would otherwise stay open after navigation and leak a
    // destructive confirmation onto the next workspace.
    await page.evaluate(() => {
      history.pushState(null, "", "/workspaces");
      window.dispatchEvent(new PopStateEvent("popstate"));
    });

    await expect(dialog).toBeHidden();
    // Only the initial DELETE fired — no force-delete reached the server
    // after the route change dismissed the prompt.
    expect(deleteRequests).toHaveLength(1);
    expect(deleteRequests[0]).not.toContain("force=true");
  });

  test("in-flight 409 response does not surface a prompt after the user has navigated away", async ({ page }) => {
    await setupTerminalMocks(page);

    const responseMayComplete = Promise.withResolvers<void>();
    const requestStarted = Promise.withResolvers<void>();
    await page.route(
      (url) => url.pathname === "/api/v1/workspaces/ws-123",
      async (route) => {
        if (route.request().method() !== "DELETE") {
          await route.fallback();
          return;
        }
        requestStarted.resolve();
        await responseMayComplete.promise;
        await route.fulfill({
          status: 409,
          contentType: "application/json",
          body: JSON.stringify(problem("worktreeDirty", 409, "Worktree has uncommitted changes.")),
        });
      },
    );

    await page.goto("/terminal/ws-123");

    // Kick off the DELETE, then immediately leave the workspace.
    // The DELETE handler in handleDelete is async, so this is the
    // exact race condition the post-await guard exists to handle.
    await page.locator(".header-bar").getByRole("button", { name: "Delete" }).click();
    await page
      .getByRole("dialog", { name: "Delete workspace?" })
      .getByRole("button", { name: "Delete workspace" })
      .click();
    await requestStarted.promise;
    await page.evaluate(() => {
      history.pushState(null, "", "/workspaces");
      window.dispatchEvent(new PopStateEvent("popstate"));
    });

    responseMayComplete.resolve();

    // Allow the released response to reach the UI before checking absence.
    await page.waitForTimeout(700);

    await expect(
      page.getByRole("dialog", {
        name: "Force delete workspace?",
      }),
    ).toBeHidden();
  });

  test("stale 409 does not reopen the prompt after the user leaves and returns to the same workspace", async ({
    page,
  }) => {
    await setupTerminalMocks(page);

    const responseMayComplete = Promise.withResolvers<void>();
    const requestStarted = Promise.withResolvers<void>();
    await page.route(
      (url) => url.pathname === "/api/v1/workspaces/ws-123",
      async (route) => {
        if (route.request().method() !== "DELETE") {
          await route.fallback();
          return;
        }
        requestStarted.resolve();
        await responseMayComplete.promise;
        await route.fulfill({
          status: 409,
          contentType: "application/json",
          body: JSON.stringify(problem("worktreeDirty", 409, "Worktree has uncommitted changes.")),
        });
      },
    );

    await page.goto("/terminal/ws-123");

    await page.locator(".header-bar").getByRole("button", { name: "Delete" }).click();
    await page
      .getByRole("dialog", { name: "Delete workspace?" })
      .getByRole("button", { name: "Delete workspace" })
      .click();
    await requestStarted.promise;

    // A round-trip back to the same workspace would defeat an
    // id-only guard: the captured targetId matches the current
    // workspaceId, but the prompt should still not reappear
    // because the user has explicitly left and returned. Two
    // separate evaluate calls mirror real user clicks — each
    // pops an event-loop turn so Svelte's effects flush between
    // them and the generation counter advances.
    await page.evaluate(() => {
      history.pushState(null, "", "/workspaces");
      window.dispatchEvent(new PopStateEvent("popstate"));
    });
    await page.evaluate(() => {
      history.pushState(null, "", "/terminal/ws-123");
      window.dispatchEvent(new PopStateEvent("popstate"));
    });

    responseMayComplete.resolve();

    await page.waitForTimeout(800);

    await expect(
      page.getByRole("dialog", {
        name: "Force delete workspace?",
      }),
    ).toBeHidden();
  });

  test("in-flight successful DELETE does not yank the user off the route they chose", async ({ page }) => {
    await setupTerminalMocks(page);

    const responseMayComplete = Promise.withResolvers<void>();
    const requestStarted = Promise.withResolvers<void>();
    await page.route(
      (url) => url.pathname === "/api/v1/workspaces/ws-123",
      async (route) => {
        if (route.request().method() !== "DELETE") {
          await route.fallback();
          return;
        }
        requestStarted.resolve();
        await responseMayComplete.promise;
        await route.fulfill({ status: 204 });
      },
    );

    await page.goto("/terminal/ws-123");

    await page.locator(".header-bar").getByRole("button", { name: "Delete" }).click();
    await page
      .getByRole("dialog", { name: "Delete workspace?" })
      .getByRole("button", { name: "Delete workspace" })
      .click();
    await requestStarted.promise;

    // Without the post-await guard in handleDelete, the stale
    // 204 would call navigate("/workspaces") and the user would
    // be yanked away from /pulls.
    await page.evaluate(() => {
      history.pushState(null, "", "/pulls");
      window.dispatchEvent(new PopStateEvent("popstate"));
    });

    responseMayComplete.resolve();

    await page.waitForTimeout(700);

    await expect(page).toHaveURL(/\/pulls$/);
  });

  test("successful DELETE after A→B→A still navigates away from the deleted workspace", async ({ page }) => {
    await setupTerminalMocks(page);

    const responseMayComplete = Promise.withResolvers<void>();
    const requestStarted = Promise.withResolvers<void>();
    await page.route(
      (url) => url.pathname === "/api/v1/workspaces/ws-123",
      async (route) => {
        if (route.request().method() !== "DELETE") {
          await route.fallback();
          return;
        }
        requestStarted.resolve();
        await responseMayComplete.promise;
        await route.fulfill({ status: 204 });
      },
    );

    await page.goto("/terminal/ws-123");

    await page.locator(".header-bar").getByRole("button", { name: "Delete" }).click();
    await page
      .getByRole("dialog", { name: "Delete workspace?" })
      .getByRole("button", { name: "Delete workspace" })
      .click();
    await requestStarted.promise;

    // Round-trip back to the same workspace before the 204 lands.
    // The generation token has advanced, but the workspace the
    // user is looking at has just been destroyed on the server —
    // we must still navigate away rather than leave them staring
    // at a dead workspace.
    await page.evaluate(() => {
      history.pushState(null, "", "/workspaces");
      window.dispatchEvent(new PopStateEvent("popstate"));
    });
    await page.evaluate(() => {
      history.pushState(null, "", "/terminal/ws-123");
      window.dispatchEvent(new PopStateEvent("popstate"));
    });

    responseMayComplete.resolve();

    await expect(page).toHaveURL(/\/workspaces$/);
  });
});

test.describe("workspace launcher", () => {
  test.beforeEach(async ({ page }) => {
    await page.addInitScript(clearWorkspaceSidebarTabStorage);
    await page.addInitScript(() => {
      localStorage.removeItem("kenn-forge-workspace-list-sidebar-width");
      localStorage.removeItem("kenn-forge-workspace-sidebar-open");
      localStorage.removeItem("kenn-forge-workspace-sidebar-width");
    });
    await setupTerminalMocks(page);
  });

  async function holdWorkspaceLaunches(page: import("@playwright/test").Page, failureDetail?: string) {
    let requested!: () => void;
    let release!: () => void;
    const launchRequested = new Promise<void>((resolve) => {
      requested = resolve;
    });
    const launchReleased = new Promise<void>((resolve) => {
      release = resolve;
    });
    let held = true;
    await page.route("**/api/v1/workspaces/ws-123/runtime/sessions", async (route) => {
      if (route.request().method() === "POST" && held) {
        held = false;
        requested();
        await launchReleased;
        if (failureDetail !== undefined) {
          await route.fulfill({
            status: 500,
            contentType: "application/problem+json",
            body: JSON.stringify(problem("internalError", 500, failureDetail)),
          });
          return;
        }
      }
      await route.fallback();
    });
    return { launchRequested, release };
  }

  async function setupLauncherWithEverySection(page: import("@playwright/test").Page, agentLabel: string) {
    const runtime = structuredClone(workspaceRuntime);
    runtime.launch_targets[0]!.label = agentLabel;
    runtime.launch_targets.push({
      key: "chat",
      label: "Chat agent",
      kind: "acp",
      source: "config",
      command: ["chat"],
      available: true,
    });
    await setupTerminalMocks(page, { runtime });
    await page.route("**/api/v1/settings", async (route) => {
      if (route.request().method() !== "GET") {
        await route.fallback();
        return;
      }
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({
          ...mockSettings,
          quick_actions: [{ label: "Review", agent: "codex", prompt: "Review this change" }],
        }),
      });
    });
  }

  for (const { pane, viewport, agentLabel } of [
    { pane: "wide", viewport: { width: 1280, height: 720 }, agentLabel: "Codex" },
    {
      pane: "narrow",
      viewport: { width: 860, height: 720 },
      agentLabel: "Codex with a label far too long to fit on one launch card in this pane",
    },
  ]) {
    test(`a launching card leaves the ${pane} panel exactly where it was`, async ({ page }) => {
      await page.setViewportSize(viewport);
      await setupLauncherWithEverySection(page, agentLabel);
      const { launchRequested, release } = await holdWorkspaceLaunches(page);
      await page.goto("/terminal/ws-123");

      const panel = page.getByRole("dialog", { name: "Launch a session" });
      const clicked = panel.getByRole("button", { name: agentLabel });
      const label = clicked.locator(".launch-target-label");
      const sibling = panel.getByRole("button", { name: "Shell", exact: true });
      const laterSection = panel.getByRole("button", { name: "Chat agent", exact: true });
      const quickAction = panel.getByRole("button", { name: "Review" });
      await expect(quickAction).toBeVisible();
      const geometry = async () => ({
        panel: await panel.boundingBox(),
        clicked: await clicked.boundingBox(),
        label: await label.boundingBox(),
        sibling: await sibling.boundingBox(),
        laterSection: await laterSection.boundingBox(),
        quickAction: await quickAction.boundingBox(),
      });
      const before = await geometry();

      await clicked.click();
      await launchRequested;

      expect(await geometry()).toEqual(before);
      await expect(clicked.locator(".kit-spinner")).toBeVisible();
      expect(await clicked.evaluate((card) => card.scrollWidth <= card.clientWidth)).toBe(true);
      await expect(clicked).toBeFocused();

      release();
      await expect(panel).toBeHidden();
    });
  }

  test("a launch shows one indicator: the card with the panel open, the centered frame without it", async ({
    page,
  }) => {
    await setupLauncherWithEverySection(page, "Codex");
    const { launchRequested, release } = await holdWorkspaceLaunches(page);
    await page.goto("/terminal/ws-123");

    const panel = page.getByRole("dialog", { name: "Launch a session" });
    await panel.getByRole("button", { name: "Codex" }).click();
    await launchRequested;

    await expect(panel.getByRole("status")).toHaveText("Launching Codex...");
    const stage = page.getByRole("region", { name: "Workflow panes" });
    const frameMessage = stage.locator(".state-message");
    await expect(frameMessage).toHaveCount(0);

    // Focus stayed on the card, so Escape still reaches the panel.
    await page.keyboard.press("Escape");
    await expect(panel).toBeHidden();

    await expect(frameMessage).toHaveText("Launching Codex...");
    const stageBox = (await stage.boundingBox())!;
    expect(await frameMessage.boundingBox()).toEqual(stageBox);
    const textBox = (await frameMessage.getByText("Launching Codex...").boundingBox())!;
    expect(Math.abs(textBox.y + textBox.height / 2 - (stageBox.y + stageBox.height / 2))).toBeLessThan(1);

    release();
    await expect(stage.getByRole("tab", { name: "Codex" })).toBeVisible();
    await expect(frameMessage).toHaveCount(0);
  });

  test("a launch from the panel hands focus from the card to the new terminal", async ({ page }) => {
    await setupLauncherWithEverySection(page, "Codex");
    const { launchRequested, release } = await holdWorkspaceLaunches(page);
    await page.goto("/terminal/ws-123");

    const panel = page.getByRole("dialog", { name: "Launch a session" });
    const card = panel.getByRole("button", { name: "Codex" });
    await card.click();
    await launchRequested;
    await expect(card).toBeFocused();

    release();

    await expect(panel).toBeHidden();
    await expect(
      page.locator('[data-pane-key="session:ws-123:codex"] .terminal-container .xterm-helper-textarea'),
    ).toBeFocused();
  });

  test("a failed launch reports its error and leaves the launching card usable", async ({ page }) => {
    await setupLauncherWithEverySection(page, "Codex");
    const { launchRequested, release } = await holdWorkspaceLaunches(page, "launch service unavailable");
    await page.goto("/terminal/ws-123");

    const panel = page.getByRole("dialog", { name: "Launch a session" });
    const card = panel.getByRole("button", { name: "Codex" });
    await card.click();
    await launchRequested;
    await expect(panel.getByRole("status")).toHaveText("Launching Codex...");

    release();

    const failure = page.locator(".kit-flash-banner").filter({ hasText: /launch/i });
    await expect(failure).toBeVisible();
    await expect(failure).toHaveAttribute("data-kit-tone", "danger");
    await expect(panel.getByRole("status")).toHaveText("");
    await expect(card.locator(".kit-spinner")).toHaveCount(0);

    await card.click();
    await expect(panel).toBeHidden();
    await expect(
      page.getByRole("region", { name: "Workflow panes" }).getByRole("tab", { name: "Codex" }),
    ).toBeVisible();
  });

  test("shows launch choices without launching a runtime session in an empty workspace", async ({ page }) => {
    const terminalSockets: string[] = [];
    const sessionLaunches: string[] = [];
    page.on("request", (request) => {
      if (
        request.method() === "POST" &&
        new URL(request.url()).pathname === "/api/v1/workspaces/ws-123/runtime/sessions"
      ) {
        sessionLaunches.push(request.url());
      }
    });
    page.on("websocket", (socket) => {
      const url = socket.url();
      if (url.includes("/terminal")) {
        terminalSockets.push(url);
      }
    });

    await page.goto("/terminal/ws-123");

    await expect(page.getByRole("region", { name: "Session launcher" })).toBeVisible();
    await expect(page.getByRole("button", { name: "Launch" })).toBeVisible();
    await expect(page.getByRole("button", { name: "Codex" })).toBeVisible();
    await expect(page.getByRole("button", { name: "Shell", exact: true })).toBeEnabled();
    await expect(
      page.getByRole("button", {
        name: "Open terminal panel",
      }),
    ).toBeVisible();
    await expect(page.getByText("Plain shell")).toHaveCount(0);
    await expect
      .poll(() => terminalSockets.map((url) => new URL(url).pathname))
      .toContain("/ws/v1/workspaces/ws-123/terminal");
    expect(terminalSockets.filter((url) => url.includes("/runtime/sessions/"))).toHaveLength(0);
    expect(sessionLaunches).toHaveLength(0);
  });

  test("shows a restored runtime session immediately", async ({ page }) => {
    await setupTerminalMocks(page, {
      runtime: {
        ...workspaceRuntime,
        sessions: [
          {
            key: "ws-123:codex",
            workspace_id: "ws-123",
            target_key: "codex",
            label: "Codex",
            kind: "agent",
            status: "running",
            created_at: "2026-04-10T12:00:00Z",
          },
        ],
      },
    });

    await page.addInitScript(() => {
      const OriginalWebSocket = window.WebSocket;
      const urls: string[] = [];
      Object.defineProperty(window, "__kenn_forgeWebSocketUrls", {
        value: urls,
      });
      window.WebSocket = class extends OriginalWebSocket {
        constructor(url: string | URL, protocols?: string | string[]) {
          urls.push(String(url));
          if (protocols === undefined) {
            super(url);
          } else {
            super(url, protocols);
          }
        }
      };
    });

    await page.goto("/terminal/ws-123");

    const tabs = page.getByRole("region", { name: "Workflow panes" });
    await expect(tabs.getByRole("tab", { name: "Codex" })).toBeVisible();
    await expect(page.locator('[data-pane-key="session:ws-123:codex"] .terminal-container')).toBeVisible();
    await expect
      .poll(async () => {
        const urls = await page.evaluate(() =>
          (
            (
              window as unknown as {
                __kenn_forgeWebSocketUrls: string[];
              }
            ).__kenn_forgeWebSocketUrls ?? []
          ).filter((url) => url.includes("/ws/v1/workspaces/ws-123/")),
        );
        return urls.some((url) => url.includes("/runtime/sessions/ws-123%3Acodex/terminal"));
      })
      .toBe(true);
  });

  test("selects the top-docked terminal when moving a workflow session into it", async ({ page }) => {
    await setupTerminalMocks(page, {
      runtime: {
        ...workspaceRuntime,
        sessions: [
          {
            key: "ws-123:codex",
            workspace_id: "ws-123",
            target_key: "codex",
            label: "Codex",
            kind: "agent",
            status: "running",
            created_at: "2026-04-10T12:00:00Z",
          },
        ],
      },
    });
    await page.addInitScript((layout) => {
      localStorage.setItem("kenn-forge-workspace-terminal-layout:ws-123", JSON.stringify(layout));
      localStorage.setItem("kenn-forge-workspace-active-tab:ws-123", "session:ws-123:codex");
    }, topDockedTerminalWorkflowLayout());

    await page.goto("/terminal/ws-123");

    const workflow = page.getByRole("region", {
      name: "Workflow panes",
    });
    await expect(workflow.getByRole("tab", { name: "Codex" })).toHaveAttribute("aria-selected", "true");
    await expect(workflow.getByRole("tab", { name: "Terminal" })).toHaveAttribute("aria-selected", "false");

    await workflow.getByRole("button", { name: "Move Codex to terminal" }).click();

    await expect(workflow.getByRole("tab", { name: "Terminal" })).toHaveAttribute("aria-selected", "true");
    await expect(workflow.locator('[data-pane-key="terminal"] .terminal-container')).toBeVisible();
  });

  test("keeps a closed top-docked terminal reachable when terminal sessions exist", async ({ page }) => {
    await setupTerminalMocks(page, {
      runtime: {
        ...workspaceRuntime,
        sessions: [
          {
            key: "ws-123:plain_shell",
            workspace_id: "ws-123",
            target_key: "plain_shell",
            label: "Shell",
            kind: "plain_shell",
            status: "running",
            created_at: "2026-04-10T12:00:00Z",
          },
        ],
      },
    });
    await page.addInitScript((layout) => {
      localStorage.setItem("kenn-forge-workspace-terminal-layout:ws-123", JSON.stringify(layout));
      localStorage.setItem("kenn-forge-workspace-active-tab:ws-123", "home");
    }, closedTopDockedTerminalWorkflowLayout());

    await page.goto("/terminal/ws-123");

    const workflow = page.getByRole("region", {
      name: "Workflow panes",
    });
    const terminalTab = workflow.getByRole("tab", {
      name: "Terminal",
    });
    const workspaceTab = workflow.getByRole("tab", { name: "Workspace", exact: true });
    const terminalPane = workflow.locator('[data-pane-key="terminal"]');
    await expect(workspaceTab).toHaveAttribute("aria-selected", "true");
    await expect(workflow.locator('[data-pane-key="home"] .terminal-container')).toBeVisible();
    await expect(terminalTab).toBeVisible();
    await expect(terminalTab).toHaveAttribute("aria-selected", "false");
    await expect(terminalPane.locator(".terminal-container")).toHaveCount(0);

    await terminalTab.click();

    await expect(workspaceTab).toHaveAttribute("aria-selected", "false");
    await expect(terminalTab).toHaveAttribute("aria-selected", "true");
    await expect(terminalPane.getByRole("button", { name: "Close terminal panel", exact: true }).first()).toBeVisible();
    await expect(terminalPane.locator(".terminal-container")).toBeVisible();
  });

  test("applies a workflow preset that restores the Shell workflow tab", async ({ page }) => {
    await page.addInitScript((preset) => {
      localStorage.removeItem("kenn-forge-workspace-terminal-layout:ws-123");
      localStorage.setItem("kenn-forge-workspace-layout-presets", JSON.stringify([preset]));
      localStorage.setItem("kenn-forge-workspace-active-tab:ws-123", "home");
    }, shellWorkflowPreset());
    await setupTerminalMocks(page);

    await page.goto("/terminal/ws-123");

    await page.getByRole("button", { name: "Workflow presets" }).click();
    await page
      .getByRole("dialog", { name: "Workflow presets" })
      .getByRole("button", { name: "Shell focus", exact: true })
      .click();

    const workflow = page.getByRole("region", {
      name: "Workflow panes",
    });
    await expect(workflow.getByRole("tab", { name: "Shell" })).toHaveAttribute("aria-selected", "true");
    await expect(workflow.locator('[data-pane-key="session:ws-123:plain_shell"] .terminal-container')).toBeVisible();
  });

  test("renders workflow panes flush with the workspace stage", async ({ page }) => {
    await setupTerminalMocks(page, {
      runtime: workflowDragRuntime(),
    });
    await page.addInitScript((layout) => {
      localStorage.setItem("kenn-forge-workspace-terminal-layout:ws-123", JSON.stringify(layout));
    }, workflowDragLayout());

    await page.goto("/terminal/ws-123");
    await expect(page.locator(".tabbed-panel-split")).toBeVisible();

    const metrics = await page.evaluate(() => {
      const titleBar = document.querySelector(".header-bar");
      const stage = document.querySelector(".workspace-stage");
      const split = document.querySelector(".workspace-stage .tabbed-panel-split");
      const firstLeaf = document.querySelector(".workspace-stage .tabbed-panel-leaf");
      if (!titleBar || !stage || !split || !firstLeaf) {
        throw new Error("Missing workflow header, stage, or split panel");
      }

      const titleBarRect = titleBar.getBoundingClientRect();
      const stageRect = stage.getBoundingClientRect();
      const splitRect = split.getBoundingClientRect();
      const firstLeafRect = firstLeaf.getBoundingClientRect();
      const titleBarStyles = getComputedStyle(titleBar);
      const stageStyles = getComputedStyle(stage);

      return {
        firstLeafBorderLeft: getComputedStyle(firstLeaf).borderLeftWidth,
        titleBorderLeft: titleBarStyles.borderLeftWidth,
        titleToFirstLeafLeft: firstLeafRect.left - titleBarRect.left,
        titleToStageTop: stageRect.top - titleBarRect.bottom,
        padding: [stageStyles.paddingTop, stageStyles.paddingRight, stageStyles.paddingBottom, stageStyles.paddingLeft],
        delta: {
          left: splitRect.left - stageRect.left,
          top: splitRect.top - stageRect.top,
          right: stageRect.right - splitRect.right,
          bottom: stageRect.bottom - splitRect.bottom,
        },
      };
    });

    // The workspace list's split handle is the divider beside the header and panes.
    expect(metrics.titleBorderLeft).toBe("0px");
    expect(metrics.firstLeafBorderLeft).toBe("0px");
    expect(Math.abs(metrics.titleToFirstLeafLeft)).toBeLessThanOrEqual(0.5);
    expect(Math.abs(metrics.titleToStageTop)).toBeLessThanOrEqual(0.5);
    expect(metrics.padding).toEqual(["0px", "0px", "0px", "0px"]);
    expect(Math.abs(metrics.delta.left)).toBeLessThanOrEqual(0.5);
    expect(Math.abs(metrics.delta.top)).toBeLessThanOrEqual(0.5);
    expect(Math.abs(metrics.delta.right)).toBeLessThanOrEqual(0.5);
    expect(Math.abs(metrics.delta.bottom)).toBeLessThanOrEqual(0.5);
  });

  test("moves active focus between standalone workflow panes", async ({ page }) => {
    await setupTerminalMocks(page, {
      runtime: workflowDragRuntime(),
    });
    await page.addInitScript((layout) => {
      localStorage.setItem("kenn-forge-workspace-terminal-layout:ws-123", JSON.stringify(layout));
      localStorage.setItem("kenn-forge-workspace-active-tab:ws-123", "session:ws-123:codex");
    }, workflowDragLayout());

    await page.goto("/terminal/ws-123");
    const codexPane = page.locator('[data-pane-key="session:ws-123:codex"]');
    const reviewerPane = page.locator('[data-pane-key="session:ws-123:reviewer"]');
    const codexLeaf = codexPane.locator("xpath=ancestor::*[contains(@class, 'tabbed-panel-leaf')][1]");
    const reviewerLeaf = reviewerPane.locator("xpath=ancestor::*[contains(@class, 'tabbed-panel-leaf')][1]");

    await expect(page.locator(".workspace-stage .tabbed-panel-leaf.input-active")).toHaveCount(0);
    await codexLeaf.getByRole("tab", { name: /^Codex/ }).focus();
    await expect(codexLeaf).toHaveClass(/input-active/);
    const activeBorder = await codexLeaf.evaluate((leaf) => ({
      overlayContent: getComputedStyle(leaf, "::after").content,
      insetShadow: getComputedStyle(leaf).boxShadow,
    }));
    expect(activeBorder.overlayContent).toBe("none");
    expect(activeBorder.insetShadow).toContain("inset");

    // The inset focus shadow paints beneath descendants, and a hosted terminal
    // fills its pane with opaque layers. The marker survives only because the
    // leaf reserves the outer 1px of its padding box, so no child may reach it.
    const ringClearance = await codexLeaf.evaluate((leaf) => {
      const rect = leaf.getBoundingClientRect();
      const style = getComputedStyle(leaf);
      const inner = {
        left: rect.left + parseFloat(style.borderLeftWidth) + 1,
        top: rect.top + parseFloat(style.borderTopWidth) + 1,
        right: rect.right - parseFloat(style.borderRightWidth) - 1,
        bottom: rect.bottom - parseFloat(style.borderBottomWidth) - 1,
      };
      const epsilon = 0.01;
      return [...leaf.children].map((child) => {
        const box = child.getBoundingClientRect();
        return {
          className: child.className,
          insideRing:
            box.width === 0 ||
            box.height === 0 ||
            (box.left >= inner.left - epsilon &&
              box.top >= inner.top - epsilon &&
              box.right <= inner.right + epsilon &&
              box.bottom <= inner.bottom + epsilon),
        };
      });
    });
    for (const child of ringClearance) {
      expect(child.insideRing, `${child.className} must not cover the focus ring`).toBe(true);
    }

    await reviewerLeaf.getByRole("tab", { name: /^Reviewer/ }).focus();
    await expect(reviewerLeaf).toHaveClass(/input-active/);
    await expect(codexLeaf).not.toHaveClass(/input-active/);

    await codexPane.hover();
    await page.mouse.wheel(0, 120);
    await expect(reviewerLeaf).toHaveClass(/input-active/);
    await expect(codexLeaf).not.toHaveClass(/input-active/);

    await page.locator(".panel-toggle-btn", { hasText: "Diff" }).click();
    const rightSidebar = page.locator(".right-sidebar");
    await expect(rightSidebar).toBeVisible();
    await rightSidebar.locator(".kit-scrollbox__viewport").focus();
    await expect(rightSidebar).toHaveClass(/input-active/);
    await expect(page.locator(".workspace-stage .tabbed-panel-leaf.input-active")).toHaveCount(0);

    await codexLeaf.getByRole("tab", { name: /^Codex/ }).focus();
    await expect(codexLeaf).toHaveClass(/input-active/);
    await expect(rightSidebar).not.toHaveClass(/input-active/);
  });

  test("shows one Workspaces option in the compact page menu on terminal routes", async ({ page }) => {
    await page.setViewportSize({ width: 820, height: 720 });
    await setupTerminalMocks(page, {
      runtime: workflowDragRuntime(),
    });

    await page.goto("/terminal/ws-123");

    const pageSelect = page.getByRole("combobox", {
      name: "Page: Workspaces",
    });
    await expect(pageSelect).toBeVisible();
    await pageSelect.click();

    const workspaceOption = page.getByRole("option", {
      name: "Workspaces",
    });
    await expect(workspaceOption).toHaveCount(1);
    await expect(workspaceOption).toHaveAttribute("aria-selected", "true");
  });

  test("workflow pane drops append in the center and split at the edge", async ({ page }) => {
    await setupTerminalMocks(page, {
      runtime: workflowDragRuntime(),
    });
    await page.addInitScript((layout) => {
      localStorage.setItem("kenn-forge-workspace-terminal-layout:ws-123", JSON.stringify(layout));
    }, workflowDragLayout());

    await page.goto("/terminal/ws-123");

    await expect(page.locator(".tabbed-panel-leaf")).toHaveCount(2);
    await dragWorkflowTabToGroup(page, "Reviewer", 0, "center");
    await expect(page.locator(".tabbed-panel-leaf")).toHaveCount(1);
    await expect(
      page
        .locator(".tabbed-panel-leaf")
        .first()
        .getByRole("tab", { name: /Reviewer/ }),
    ).toBeVisible();

    await page.evaluate((layout) => {
      localStorage.setItem("kenn-forge-workspace-terminal-layout:ws-123", JSON.stringify(layout));
    }, workflowDragLayout());
    await page.reload();

    await expect(page.locator(".tabbed-panel-leaf")).toHaveCount(2);
    await dragWorkflowTabToGroup(page, "Reviewer", 0, "left-edge");
    await expect(page.locator(".tabbed-panel-leaf")).toHaveCount(2);
    await expect(
      page
        .locator(".tabbed-panel-leaf")
        .first()
        .getByRole("tab", { name: /Reviewer/ }),
    ).toBeVisible();
  });

  test("saves updates applies and deletes workflow presets without randomUUID", async ({ page }) => {
    await page.addInitScript(() => {
      localStorage.removeItem("kenn-forge-workspace-terminal-layout:ws-123");
      localStorage.removeItem("kenn-forge-workspace-layout-presets");
    });
    const runtimeEvents: RuntimeEvents = {
      launches: [],
      renames: [],
      deletes: [],
    };
    const mocked = await setupTerminalMocks(page, {
      runtimeEvents,
    });

    await page.goto("/terminal/ws-123");
    await page.getByRole("button", { name: "Codex" }).click();
    await expect(page.getByRole("tab", { name: "Codex" })).toBeVisible();
    await page
      .getByRole("button", {
        name: "Open terminal panel",
      })
      .click();
    await expect(page.locator(".terminal-panel.open .terminal-container")).toBeVisible();

    await page.getByRole("button", { name: "Rename Codex" }).click();
    const renameDialog = page.getByRole("dialog", {
      name: "Rename tab",
    });
    await renameDialog.getByLabel("Name").fill("Reviewer");
    await renameDialog.getByRole("button", { name: "Save" }).click();
    await expect(page.getByRole("tab", { name: "Reviewer" })).toBeVisible();

    let presetPromptMessage = "";
    page.once("dialog", async (dialog) => {
      presetPromptMessage = dialog.message();
      await dialog.accept("Review pair");
    });
    await page.getByRole("button", { name: "Workflow presets" }).click();
    await page.evaluate(() => {
      Object.defineProperty(crypto, "randomUUID", { value: undefined, configurable: true });
    });
    await page
      .getByRole("dialog", { name: "Workflow presets" })
      .getByRole("button", { name: "Save as preset" })
      .click();
    await page.evaluate(() => Reflect.deleteProperty(crypto, "randomUUID"));
    expect(presetPromptMessage).toBe("Preset name");
    await expect
      .poll(() =>
        page.evaluate(() => {
          const raw = localStorage.getItem("kenn-forge-workspace-layout-presets");
          const presets = raw ? JSON.parse(raw) : [];
          return presets.map((preset: { name: string }) => preset.name);
        }),
      )
      .toEqual(["Review pair"]);

    await page.getByRole("button", { name: "Rename Reviewer" }).click();
    await renameDialog.getByLabel("Name").fill("Navigator");
    await renameDialog.getByRole("button", { name: "Save" }).click();
    await expect(page.getByRole("tab", { name: "Navigator" })).toBeVisible();

    await page.getByRole("button", { name: "Workflow presets" }).click();
    const presetDialog = page.getByRole("dialog", {
      name: "Workflow presets",
    });
    await expect(
      presetDialog.getByRole("button", {
        name: "Update selected",
      }),
    ).toBeEnabled();
    await presetDialog.getByRole("button", { name: "Update selected" }).click();
    await expect
      .poll(() =>
        page.evaluate(() => {
          const raw = localStorage.getItem("kenn-forge-workspace-layout-presets");
          const presets = raw ? JSON.parse(raw) : [];
          return presets[0]?.sessions.find((session: { targetKey: string }) => session.targetKey === "codex")?.label;
        }),
      )
      .toBe("Navigator");

    await page.locator('.terminal-panel .panel-action[aria-label="Close terminal panel"]').click();
    await expect(page.locator(".terminal-panel.open")).toHaveCount(0);
    mocked.runtime.sessions = [];
    runtimeEvents.launches = [];
    runtimeEvents.renames = [];
    runtimeEvents.deletes = [];

    await page.getByRole("button", { name: "Workflow presets" }).click();
    await page
      .getByRole("dialog", { name: "Workflow presets" })
      .getByRole("button", { name: "Review pair", exact: true })
      .click();
    await expect.poll(() => runtimeEvents.launches).toEqual(["codex", "plain_shell"]);
    await expect
      .poll(() => runtimeEvents.renames)
      .toEqual([
        {
          sessionKey: "ws-123:codex",
          label: "Navigator",
        },
      ]);
    await expect(page.getByRole("tab", { name: "Navigator" })).toBeVisible();
    await expect(page.locator(".terminal-panel.open .terminal-container")).toBeVisible();
    await expect
      .poll(() =>
        page.evaluate(() => {
          const raw = localStorage.getItem("kenn-forge-workspace-terminal-layout:ws-123");
          const layout = raw ? JSON.parse(raw) : null;
          return {
            open: layout?.open,
            codexRegion: layout?.sessionRegions?.["ws-123:codex"],
            shellRegion: layout?.sessionRegions?.["ws-123:plain_shell"],
          };
        }),
      )
      .toEqual({
        open: true,
        codexRegion: "workflow",
        shellRegion: "terminal",
      });

    await page.getByRole("button", { name: "Workflow presets" }).click();
    await page
      .getByRole("dialog", { name: "Workflow presets" })
      .getByRole("button", { name: "Delete Review pair" })
      .click();
    await expect
      .poll(() =>
        page.evaluate(() => {
          const raw = localStorage.getItem("kenn-forge-workspace-layout-presets");
          return raw ? JSON.parse(raw).length : 0;
        }),
      )
      .toBe(0);
    await expect(page.getByRole("dialog", { name: "Workflow presets" }).getByText("No presets saved")).toBeVisible();
  });

  test("launches an agent into a compact running tab", async ({ page }) => {
    await page.goto("/terminal/ws-123");

    await page.getByRole("button", { name: "Codex" }).click();

    const tabs = page.getByRole("region", { name: "Workflow panes" });
    await expect(tabs.getByRole("tab", { name: "Codex" })).toBeVisible();
    await expect(page.locator('[data-pane-key="session:ws-123:codex"] .terminal-container')).toBeVisible();
  });

  test("xterm workspace terminal sends resize frames after viewport changes", async ({ page }) => {
    test.setTimeout(60_000);
    await page.addInitScript(() => {
      type RecordedSocket = {
        isListening: () => boolean;
        receiveReplayReady: () => void;
        sent: unknown[];
        url: string;
      };
      const recordedSockets: RecordedSocket[] = [];
      Object.defineProperty(window, "__kenn_forgeRecordedTerminalSockets", {
        value: recordedSockets,
      });
      const NativeWebSocket = window.WebSocket;

      class MockTerminalWebSocket extends EventTarget {
        static CONNECTING = 0;
        static OPEN = 1;
        static CLOSING = 2;
        static CLOSED = 3;

        binaryType = "arraybuffer";
        extensions = "";
        onclose: ((event: CloseEvent) => void) | null = null;
        onerror: ((event: Event) => void) | null = null;
        onmessage: ((event: MessageEvent) => void) | null = null;
        onopen: ((event: Event) => void) | null = null;
        protocol = "";
        readyState = MockTerminalWebSocket.OPEN;
        readonly url: string;
        private readonly messageListeners?: Set<EventListenerOrEventListenerObject>;
        private readonly record?: RecordedSocket;

        constructor(url: string | URL, protocols?: string | string[]) {
          super();
          this.url = String(url);
          if (!this.url.includes("/ws/v1/workspaces/")) {
            return new NativeWebSocket(url, protocols);
          }
          const messageListeners = new Set<EventListenerOrEventListenerObject>();
          this.messageListeners = messageListeners;
          this.record = {
            isListening: () =>
              this.readyState === MockTerminalWebSocket.OPEN && (messageListeners.size > 0 || this.onmessage !== null),
            receiveReplayReady: () => {
              const replayReady = new MessageEvent("message", {
                data: JSON.stringify({ type: "replay_ready" }),
              });
              this.dispatchEvent(replayReady);
              this.onmessage?.(replayReady);
            },
            url: this.url,
            sent: [],
          };
          recordedSockets.push(this.record);
          queueMicrotask(() => {
            const event = new Event("open");
            this.dispatchEvent(event);
            this.onopen?.(event);
          });
        }

        override addEventListener(
          type: string,
          listener: EventListenerOrEventListenerObject | null,
          options?: boolean | AddEventListenerOptions,
        ): void {
          super.addEventListener(type, listener, options);
          if (type === "message" && listener !== null) {
            this.messageListeners?.add(listener);
          }
        }

        override removeEventListener(
          type: string,
          listener: EventListenerOrEventListenerObject | null,
          options?: boolean | EventListenerOptions,
        ): void {
          super.removeEventListener(type, listener, options);
          if (type === "message" && listener !== null) {
            this.messageListeners?.delete(listener);
          }
        }

        close(): void {
          this.readyState = MockTerminalWebSocket.CLOSED;
          const event = new CloseEvent("close");
          this.dispatchEvent(event);
          this.onclose?.(event);
        }

        send(data: unknown): void {
          if (!this.record) return;
          if (typeof data === "string") {
            this.record.sent.push(data);
            return;
          }
          this.record.sent.push("[binary]");
        }
      }

      window.WebSocket = MockTerminalWebSocket as unknown as typeof WebSocket;
    });

    await page.goto("/terminal/ws-123", {
      waitUntil: "domcontentloaded",
    });
    const launchTarget = page.getByRole("button", { name: "Codex" });
    await expect(launchTarget).toBeVisible();
    await launchTarget.click();

    await expect(page.locator('[data-pane-key="session:ws-123:codex"] .terminal-container .xterm')).toBeVisible();
    // Xterm opens synchronously while the Effect terminal session forks
    // asynchronously; wait until the socket exists and has attached its
    // message listener before delivering replay_ready.
    await expect
      .poll(async () =>
        page.evaluate(() =>
          (
            window as unknown as {
              __kenn_forgeRecordedTerminalSockets: Array<{
                isListening: () => boolean;
                url: string;
              }>;
            }
          ).__kenn_forgeRecordedTerminalSockets.some(
            (socket) => socket.url.includes("/runtime/sessions/ws-123%3Acodex/terminal") && socket.isListening(),
          ),
        ),
      )
      .toBe(true);
    await page.evaluate(() => {
      for (const socket of (
        window as unknown as {
          __kenn_forgeRecordedTerminalSockets: Array<{
            isListening: () => boolean;
            receiveReplayReady: () => void;
            url: string;
          }>;
        }
      ).__kenn_forgeRecordedTerminalSockets) {
        if (socket.url.includes("/runtime/sessions/ws-123%3Acodex/terminal") && socket.isListening()) {
          socket.receiveReplayReady();
        }
      }
    });
    await expect
      .poll(async () =>
        page.evaluate(() =>
          (
            window as unknown as {
              __kenn_forgeRecordedTerminalSockets: Array<{
                sent: unknown[];
                url: string;
              }>;
            }
          ).__kenn_forgeRecordedTerminalSockets
            .filter((socket) => socket.url.includes("/runtime/sessions/ws-123%3Acodex/terminal"))
            .some((socket) =>
              socket.sent.some((frame) => {
                if (typeof frame !== "string") return false;
                try {
                  return JSON.parse(frame).type === "claim_resize";
                } catch {
                  return false;
                }
              }),
            ),
        ),
      )
      .toBe(true);
    await page.evaluate(() => {
      for (const socket of (
        window as unknown as {
          __kenn_forgeRecordedTerminalSockets: Array<{
            sent: unknown[];
          }>;
        }
      ).__kenn_forgeRecordedTerminalSockets) {
        socket.sent = [];
      }
    });

    await page.setViewportSize({ width: 900, height: 700 });
    await page.setViewportSize({ width: 1200, height: 800 });

    await expect
      .poll(async () =>
        page.evaluate(() =>
          (
            window as unknown as {
              __kenn_forgeRecordedTerminalSockets: Array<{
                sent: unknown[];
                url: string;
              }>;
            }
          ).__kenn_forgeRecordedTerminalSockets
            .filter((socket) => socket.url.includes("/runtime/sessions/ws-123%3Acodex/terminal"))
            .some((socket) =>
              socket.sent.some((frame) => {
                if (typeof frame !== "string") return false;
                try {
                  const type = JSON.parse(frame).type;
                  return type === "resize" || type === "claim_resize";
                } catch {
                  return false;
                }
              }),
            ),
        ),
      )
      .toBe(true);
  });

  test("xterm uses stable rendering for colored terminal diff output in Firefox", async ({ page, browserName }) => {
    test.skip(browserName !== "firefox", "Firefox-specific xterm rendering regression coverage");
    await page.addInitScript(() => {
      Object.defineProperty(window, "__kenn_forgeOpenedTerminalSockets", {
        value: [] as string[],
      });
      const NativeWebSocket = window.WebSocket;
      const diffOutput = [
        "\x1b[31m--- a/internal/db/queries.go\x1b[0m\r\n",
        "\x1b[41m\x1b[37m-        Number: 701,\x1b[0m\r\n",
        '\x1b[41m\x1b[37m-        URL: "https://github.com/acme/widget/pull/701",\x1b[0m\r\n',
        '\x1b[41m\x1b[37m-        Title: "Sort PR workspace",\x1b[0m\r\n',
      ].join("");

      class MockTerminalWebSocket extends EventTarget {
        static CONNECTING = 0;
        static OPEN = 1;
        static CLOSING = 2;
        static CLOSED = 3;

        binaryType = "arraybuffer";
        extensions = "";
        onclose: ((event: CloseEvent) => void) | null = null;
        onerror: ((event: Event) => void) | null = null;
        onmessage: ((event: MessageEvent) => void) | null = null;
        onopen: ((event: Event) => void) | null = null;
        protocol = "";
        readyState = MockTerminalWebSocket.OPEN;
        readonly url: string;

        constructor(url: string) {
          super();
          this.url = url;
          queueMicrotask(() => {
            (
              window as unknown as { __kenn_forgeOpenedTerminalSockets: string[] }
            ).__kenn_forgeOpenedTerminalSockets.push(this.url);
            const event = new Event("open");
            this.dispatchEvent(event);
            this.onopen?.(event);
            const message = new MessageEvent("message", {
              data: new TextEncoder().encode(diffOutput).buffer,
            });
            this.dispatchEvent(message);
            this.onmessage?.(message);
          });
        }

        close(): void {
          this.readyState = MockTerminalWebSocket.CLOSED;
          const event = new CloseEvent("close");
          this.dispatchEvent(event);
          this.onclose?.(event);
        }

        send(): void {
          // The rendering assertion only needs inbound terminal output.
        }
      }

      // Only workspace terminal sockets are mocked; every other socket stays native.
      window.WebSocket = new Proxy(NativeWebSocket, {
        construct(target, args: [string | URL, (string | string[])?]) {
          const [url, protocols] = args;
          return String(url).includes("/ws/v1/workspaces/")
            ? new MockTerminalWebSocket(String(url))
            : new target(url, protocols);
        },
      });
    });

    await page.goto("/terminal/ws-123", {
      waitUntil: "domcontentloaded",
    });
    await page.getByRole("button", { name: "Codex" }).click();

    await expect(page.locator('[data-pane-key="session:ws-123:codex"] .terminal-container .xterm')).toBeVisible();
    await expect
      .poll(() =>
        page.evaluate(() =>
          (window as unknown as { __kenn_forgeOpenedTerminalSockets: string[] }).__kenn_forgeOpenedTerminalSockets.some(
            (url) => url.includes("/runtime/sessions/ws-123%3Acodex/terminal"),
          ),
        ),
      )
      .toBe(true);
    await expect(
      page.locator('[data-pane-key="session:ws-123:codex"] .terminal-container .xterm-screen canvas'),
    ).toHaveCount(0);
  });

  test("xterm workspace terminal normalizes Windows multiline paste as one payload", async ({ page }) => {
    await page.addInitScript(() => {
      type RecordedSocket = {
        sent: unknown[];
        url: string;
      };
      const recordedSockets: RecordedSocket[] = [];
      Object.defineProperty(window, "__kenn_forgeRecordedTerminalSockets", {
        value: recordedSockets,
      });
      const NativeWebSocket = window.WebSocket;

      class MockTerminalWebSocket extends EventTarget {
        static CONNECTING = 0;
        static OPEN = 1;
        static CLOSING = 2;
        static CLOSED = 3;

        binaryType = "arraybuffer";
        extensions = "";
        onclose: ((event: CloseEvent) => void) | null = null;
        onerror: ((event: Event) => void) | null = null;
        onmessage: ((event: MessageEvent) => void) | null = null;
        onopen: ((event: Event) => void) | null = null;
        protocol = "";
        readyState = MockTerminalWebSocket.OPEN;
        readonly url: string;
        private readonly record?: RecordedSocket;

        constructor(url: string | URL, protocols?: string | string[]) {
          super();
          this.url = String(url);
          if (!this.url.includes("/ws/v1/workspaces/")) {
            return new NativeWebSocket(url, protocols);
          }
          this.record = { url: this.url, sent: [] };
          recordedSockets.push(this.record);
          queueMicrotask(() => {
            const event = new Event("open");
            this.dispatchEvent(event);
            this.onopen?.(event);
          });
        }

        close(): void {
          this.readyState = MockTerminalWebSocket.CLOSED;
          const event = new CloseEvent("close");
          this.dispatchEvent(event);
          this.onclose?.(event);
        }

        send(data: unknown): void {
          if (!this.record) return;
          if (data instanceof ArrayBuffer) {
            this.record.sent.push(Array.from(new Uint8Array(data)));
            return;
          }
          if (ArrayBuffer.isView(data)) {
            this.record.sent.push(Array.from(new Uint8Array(data.buffer, data.byteOffset, data.byteLength)));
            return;
          }
          this.record.sent.push(data);
        }
      }

      window.WebSocket = MockTerminalWebSocket as unknown as typeof WebSocket;
    });

    await page.goto("/terminal/ws-123", {
      waitUntil: "domcontentloaded",
    });
    const launchTarget = page.getByRole("button", { name: "Codex" });
    await expect(launchTarget).toBeVisible();
    await launchTarget.click();

    await expect(page.locator('[data-pane-key="session:ws-123:codex"] .terminal-container .xterm')).toBeVisible();
    await page.evaluate(() => {
      for (const socket of (
        window as unknown as {
          __kenn_forgeRecordedTerminalSockets: Array<{
            sent: unknown[];
          }>;
        }
      ).__kenn_forgeRecordedTerminalSockets) {
        socket.sent = [];
      }
    });

    const terminal = page.locator('[data-pane-key="session:ws-123:codex"] .terminal-container');
    await terminal.evaluate((element) => {
      const event = new Event("paste", {
        bubbles: true,
        cancelable: true,
      }) as ClipboardEvent;
      Object.defineProperty(event, "clipboardData", {
        value: {
          getData: (type: string) => (type === "text/plain" ? "first\r\nsecond\r\nthird" : ""),
        },
      });
      element.dispatchEvent(event);
    });

    await expect
      .poll(async () =>
        page.evaluate(() => {
          const decoder = new TextDecoder();
          return (
            window as unknown as {
              __kenn_forgeRecordedTerminalSockets: Array<{
                sent: unknown[];
                url: string;
              }>;
            }
          ).__kenn_forgeRecordedTerminalSockets
            .filter((socket) => socket.url.includes("/runtime/sessions/ws-123%3Acodex/terminal"))
            .flatMap((socket) => socket.sent)
            .map((frame) => (Array.isArray(frame) ? decoder.decode(new Uint8Array(frame)) : frame));
        }),
      )
      .toContainEqual("first\rsecond\rthird");
  });

  test("opens the plain shell from the bottom terminal panel", async ({ page }) => {
    const terminalSockets: string[] = [];
    page.on("websocket", (socket) => {
      terminalSockets.push(socket.url());
    });

    await page.goto("/terminal/ws-123");
    await page
      .getByRole("button", {
        name: "Open terminal panel",
      })
      .click();

    await expect(page.locator(".terminal-panel.open .terminal-container")).toBeVisible();
    const dividerMetrics = await page.evaluate(() => {
      const panel = document.querySelector(".terminal-panel.bottom.open");
      const resizer = document.querySelector(".terminal-panel.bottom.open > .kit-split-resize-handle");
      const stage = document.querySelector(".workspace-stage");
      if (!panel || !resizer || !stage) {
        throw new Error("Missing bottom dock panel, resizer, or workspace stage");
      }

      const panelRect = panel.getBoundingClientRect();
      const resizerRect = resizer.getBoundingClientRect();
      const stageRect = stage.getBoundingClientRect();
      const panelStyles = getComputedStyle(panel);
      const resizerStyles = getComputedStyle(resizer);
      const stageStyles = getComputedStyle(stage);
      return {
        panelBorderTop: panelStyles.borderTopWidth,
        resizerCursor: resizerStyles.cursor,
        resizerToPanelTop: Math.round(resizerRect.top - panelRect.top),
        stageBorderBottom: stageStyles.borderBottomWidth,
        stageToPanel: Math.round(panelRect.top - stageRect.bottom),
      };
    });
    // The handle is the whole divider: 1px, flush with the stage, no borders beside it.
    expect(dividerMetrics).toEqual({
      panelBorderTop: "0px",
      resizerCursor: "row-resize",
      resizerToPanelTop: 0,
      stageBorderBottom: "0px",
      stageToPanel: 0,
    });
    await expect
      .poll(() => terminalSockets.some((url) => url.includes("/runtime/sessions/ws-123%3Aplain_shell/terminal")))
      .toBe(true);
  });

  test("restarts an exited shell session when opening the terminal panel", async ({ page }) => {
    const shellEnsures: string[] = [];
    page.on("request", (request) => {
      if (request.method() === "POST" && request.url().includes("/runtime/sessions")) {
        shellEnsures.push(request.url());
      }
    });

    await setupTerminalMocks(page, {
      runtime: {
        ...workspaceRuntime,
        sessions: [
          {
            key: "ws-123:plain_shell",
            workspace_id: "ws-123",
            target_key: "plain_shell",
            label: "Plain shell",
            kind: "plain_shell",
            status: "exited",
            created_at: "2026-04-10T12:00:00Z",
          },
        ],
      },
    });

    await page.goto("/terminal/ws-123");
    await page
      .getByRole("button", {
        name: "Open terminal panel",
      })
      .click();

    await expect.poll(() => shellEnsures.length).toBe(1);
    await expect(page.locator(".terminal-panel.open .terminal-container")).toBeVisible();
  });

  test("renders bottom terminal split panes flush with consistent dividers", async ({ page }) => {
    const splitTree = {
      type: "split",
      id: "terminal-split-root",
      direction: "horizontal",
      ratio: 0.5,
      first: {
        type: "leaf",
        id: "terminal-left",
        sessionKey: "ws-123:plain_shell",
      },
      second: {
        type: "leaf",
        id: "terminal-right",
        sessionKey: "ws-123:shell_2",
      },
    };
    await setupTerminalMocks(page, {
      runtime: {
        ...workspaceRuntime,
        sessions: [
          {
            key: "ws-123:plain_shell",
            workspace_id: "ws-123",
            target_key: "plain_shell",
            label: "Shell",
            kind: "plain_shell",
            status: "running",
            created_at: "2026-04-10T12:00:00Z",
          },
          {
            key: "ws-123:shell_2",
            workspace_id: "ws-123",
            target_key: "plain_shell",
            label: "Shell 2",
            kind: "plain_shell",
            status: "running",
            created_at: "2026-04-10T12:00:00Z",
          },
        ],
      },
    });
    await page.addInitScript((tree) => {
      localStorage.setItem(
        "kenn-forge-workspace-terminal-layout:ws-123",
        JSON.stringify({
          version: 1,
          open: true,
          dock: "bottom",
          height: 300,
          activeSessionKey: "ws-123:shell_2",
          tree,
          terminalGroups: [
            {
              id: "terminal-group",
              activeSessionKey: "ws-123:shell_2",
              tree,
            },
          ],
          activeTerminalGroupID: "terminal-group",
          sessionRegions: {
            "ws-123:plain_shell": "terminal",
            "ws-123:shell_2": "terminal",
          },
          workflowMode: "tabs",
          workflowTree: {
            type: "leaf",
            id: "workflow-root",
            tabs: ["home"],
            activeTabKey: "home",
          },
          activeWorkflowLeafID: "workflow-root",
          recentWorkflowLeafIDs: ["workflow-root"],
          customSessionLabels: {},
        }),
      );
    }, splitTree);

    await page.goto("/terminal/ws-123");
    await expect(page.locator(".terminal-panel.open .terminal-leaf")).toHaveCount(2);
    await expect(page.locator(".terminal-panel.open .xterm-viewport")).toHaveCount(2);

    const accentBlue = await page.evaluate(() => {
      const probe = document.createElement("div");
      probe.style.color = "var(--accent-blue)";
      document.body.append(probe);
      const color = getComputedStyle(probe).color;
      probe.remove();
      return color;
    });
    const splitMetrics = await page.evaluate((accent) => {
      const body = document.querySelector(".terminal-panel.bottom.open .panel-body");
      const tree = document.querySelector(".terminal-panel.bottom.open .terminal-tree");
      const selector = document.querySelector(".terminal-panel.bottom.open .terminal-selector");
      const split = document.querySelector(".terminal-panel.bottom.open .terminal-split");
      const activeHeader = document.querySelector(".terminal-panel.bottom.open .terminal-leaf.active .leaf-header");
      const activeLeaf = activeHeader?.closest(".terminal-leaf");
      const firstLeaf = document.querySelector(".terminal-panel.bottom.open .terminal-leaf");
      const firstViewport = firstLeaf?.querySelector(".xterm-viewport");
      const secondLeaf = document.querySelector(
        ".terminal-panel.bottom.open .terminal-split.horizontal > .split-child.second > .terminal-leaf",
      );
      const divider = document.querySelector(
        ".terminal-panel.bottom.open .terminal-split.horizontal > .kit-split-resize-handle",
      );
      if (
        !body ||
        !tree ||
        !selector ||
        !split ||
        !activeHeader ||
        !activeLeaf ||
        !firstLeaf ||
        !firstViewport ||
        !secondLeaf ||
        !divider
      ) {
        throw new Error("Missing bottom terminal split layout");
      }

      const bodyRect = body.getBoundingClientRect();
      const treeRect = tree.getBoundingClientRect();
      const selectorRect = selector.getBoundingClientRect();
      const splitRect = split.getBoundingClientRect();
      const firstLeafRect = firstLeaf.getBoundingClientRect();
      const firstViewportRect = firstViewport.getBoundingClientRect();
      const dividerRect = divider.getBoundingClientRect();
      const treeStyles = getComputedStyle(tree);
      const firstLeafStyles = getComputedStyle(firstLeaf);
      const firstViewportStyles = getComputedStyle(firstViewport);
      const secondLeafStyles = getComputedStyle(secondLeaf);
      const activeLeafStyles = getComputedStyle(activeLeaf);
      const activeHeaderStyles = getComputedStyle(activeHeader);
      return {
        activeHeaderBoxShadow: activeHeaderStyles.boxShadow,
        activeLeftBorderUsesAccent: activeLeafStyles.borderLeftColor === accent,
        activeLeafBorderTopWidth: activeLeafStyles.borderTopWidth,
        firstLeafBorderRight: firstLeafStyles.borderRightWidth,
        firstLeafToSplitLeft: Math.round(firstLeafRect.left - splitRect.left),
        firstLeafToSplitTop: Math.round(firstLeafRect.top - splitRect.top),
        firstViewportBackground: firstViewportStyles.backgroundColor,
        firstViewportToLeafRight: Math.round(firstLeafRect.right - firstViewportRect.right),
        secondLeafBorderLeft: secondLeafStyles.borderLeftWidth,
        splitToTreeBottom: Math.round(treeRect.bottom - splitRect.bottom),
        splitToTreeLeft: Math.round(splitRect.left - treeRect.left),
        splitToTreeTop: Math.round(splitRect.top - treeRect.top),
        // The grab margin must reach over the xterm canvases on both sides.
        splitterGrabsBesideLine: [dividerRect.left - 1, dividerRect.right + 1].every(
          (x) => document.elementFromPoint(x, dividerRect.top + dividerRect.height / 2) === divider,
        ),
        treePadding: [treeStyles.paddingTop, treeStyles.paddingRight, treeStyles.paddingBottom, treeStyles.paddingLeft],
        treeToBodyLeft: Math.round(treeRect.left - bodyRect.left),
        treeToBodyTop: Math.round(treeRect.top - bodyRect.top),
        treeToSelector: Math.round(selectorRect.left - treeRect.right),
      };
    }, accentBlue);
    expect(splitMetrics).toEqual({
      activeHeaderBoxShadow: `${accentBlue} 0px 2px 0px 0px inset`,
      activeLeafBorderTopWidth: "0px",
      activeLeftBorderUsesAccent: false,
      firstLeafBorderRight: "0px",
      firstLeafToSplitLeft: 0,
      firstLeafToSplitTop: 0,
      firstViewportBackground: "rgb(247, 247, 244)",
      firstViewportToLeafRight: 0,
      secondLeafBorderLeft: "0px",
      splitToTreeBottom: 0,
      splitToTreeLeft: 0,
      splitToTreeTop: 0,
      splitterGrabsBesideLine: true,
      treePadding: ["0px", "0px", "0px", "0px"],
      treeToBodyLeft: 0,
      treeToBodyTop: 0,
      treeToSelector: 0,
    });

    const readHeaderMetrics = () =>
      page.evaluate(() =>
        Array.from(document.querySelectorAll(".terminal-panel.bottom.open .terminal-leaf")).map((leaf) => {
          const header = leaf.querySelector(".leaf-header");
          const label = leaf.querySelector(".leaf-label")?.textContent ?? "";
          if (!header) {
            throw new Error("Missing terminal leaf header");
          }
          const headerRect = header.getBoundingClientRect();
          const leafRect = leaf.getBoundingClientRect();
          return {
            active: leaf.classList.contains("active"),
            headerBoxShadow: getComputedStyle(header).boxShadow,
            headerHeight: Math.round(headerRect.height),
            headerTop: Math.round(headerRect.top),
            label,
            leafTop: Math.round(leafRect.top),
          };
        }),
      );
    const beforeSwitch = await readHeaderMetrics();
    const inactiveTitle = page.locator(".terminal-panel.bottom.open .terminal-leaf:not(.active) .leaf-title");
    await expect(inactiveTitle).toHaveCount(1);
    await inactiveTitle.click();
    const afterSwitch = await readHeaderMetrics();
    expect(
      afterSwitch.map(({ headerHeight, headerTop, label, leafTop }) => ({
        headerHeight,
        headerTop,
        label,
        leafTop,
      })),
    ).toEqual(
      beforeSwitch.map(({ headerHeight, headerTop, label, leafTop }) => ({
        headerHeight,
        headerTop,
        label,
        leafTop,
      })),
    );
    expect(afterSwitch).toMatchObject([
      {
        active: true,
        headerBoxShadow: `${accentBlue} 0px 2px 0px 0px inset`,
        label: "Shell",
      },
      {
        active: false,
        headerBoxShadow: "none",
        label: "Shell 2",
      },
    ]);
  });
});

// -------------------------------------------------------
// Group 1: Toggle Behavior
// -------------------------------------------------------

test.describe("sidebar toggle behavior", () => {
  test.beforeEach(async ({ page }) => {
    // Clear any persisted sidebar state before each test.
    await page.addInitScript(clearWorkspaceSidebarTabStorage);
    await page.addInitScript(() => {
      localStorage.removeItem("kenn-forge-workspace-list-sidebar-width");
      localStorage.removeItem("kenn-forge-workspace-sidebar-open");
      localStorage.removeItem("kenn-forge-workspace-sidebar-width");
    });
    await setupTerminalMocks(page);
  });

  test("workspace row shows working indicator with activity source", async ({ page }) => {
    await setupTerminalMocks(page, {
      workspace: {
        ...testWorkspace,
        tmux_pane_title: "⠴ t3code-b5014b03",
        tmux_working: true,
        tmux_activity_source: "title",
      },
    });

    await page.goto("/terminal/ws-123");

    const row = page.locator(".ws-row", {
      hasText: "Add auth middleware",
    });
    const pulse = row.getByLabel("Working (title): ⠴ t3code-b5014b03");
    await expect(pulse).toBeVisible();
    await expect(pulse).toHaveAttribute("title", "Working (title): ⠴ t3code-b5014b03");
    await expect(pulse).toHaveAttribute("aria-label", "Working (title): ⠴ t3code-b5014b03");
  });

  test("workspace list polls while mounted", async ({ page }) => {
    await setupTerminalMocks(page);
    let listRequests = 0;
    await page.route("**/api/v1/snapshot**", async (route) => {
      if (route.request().method() === "GET") {
        listRequests += 1;
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({
            workspaces: [testWorkspace],
          }),
        });
        return;
      }
      await route.fulfill({ status: 200 });
    });

    await page.goto("/terminal/ws-123");

    await expect.poll(() => listRequests).toBeGreaterThanOrEqual(1);
    await expect.poll(() => listRequests, { timeout: 6500 }).toBeGreaterThanOrEqual(2);
  });

  test("workspace list resize reclamps the right sidebar", async ({ page }) => {
    await page.setViewportSize({ width: 980, height: 720 });
    await page.goto("/terminal/ws-123");

    const listSidebar = page.locator(".workspace-list-sidebar");
    await expect(listSidebar).toBeVisible();

    await page.getByRole("button", { name: "Workspace controls", exact: true }).click();
    const prBtn = page.getByRole("dialog", { name: "Workspace controls" }).locator(".panel-toggle-btn", {
      hasText: "PR",
    });
    await prBtn.click();
    await page.keyboard.press("Escape");
    const rightSidebar = page.locator(".right-sidebar");
    await expect(rightSidebar).toBeVisible();

    const initialListWidth = await listSidebar.evaluate((el) => el.getBoundingClientRect().width);
    const initialRightSidebarWidth = await rightSidebar.evaluate((el) => el.getBoundingClientRect().width);

    const handle = page.getByRole("separator", {
      name: "Resize sidebar",
    });
    await expect(handle).toBeVisible();
    await handle.focus();
    for (let i = 0; i < 8; i += 1) {
      await page.keyboard.press("ArrowRight");
    }

    await expect
      .poll(async () => rightSidebar.evaluate((el) => el.getBoundingClientRect().width))
      .toBeLessThan(initialRightSidebarWidth - 20);

    const resizedListWidth = await listSidebar.evaluate((el) => el.getBoundingClientRect().width);
    expect(resizedListWidth).toBeGreaterThan(initialListWidth + 40);

    const terminalWidth = await page.locator(".terminal-area").evaluate((el) => el.getBoundingClientRect().width);
    expect(terminalWidth).toBeGreaterThanOrEqual(300);
  });

  test("clicking the PR toggle opens sidebar with PR content", async ({ page }) => {
    await page.goto("/terminal/ws-123");

    const prBtn = page.locator(".panel-toggle-btn", {
      hasText: "PR",
    });
    await expect(prBtn).toBeVisible();
    await prBtn.click();

    // Sidebar should now be visible
    await expect(page.locator(".right-sidebar")).toBeVisible();
    const workflowPanelMetrics = await page.evaluate(() => {
      const handle = document.querySelector('[role="separator"][aria-label="Resize workspace details"]');
      const stage = document.querySelector(".workspace-stage");
      const launcher = document.querySelector(".workspace-stage .launcher-overlay");
      if (!handle || !stage || !launcher) {
        throw new Error("Missing handle, workspace stage, or session launcher");
      }

      const handleRect = handle.getBoundingClientRect();
      const stageRect = stage.getBoundingClientRect();
      const launcherRect = launcher.getBoundingClientRect();
      return {
        handleWidth: Math.round(handleRect.width),
        launcherToStageRight: Math.round(stageRect.right - launcherRect.right),
        launcherToSplitter: Math.round(handleRect.left - launcherRect.right),
        stageOverflowY: getComputedStyle(stage).overflowY,
      };
    });
    expect(workflowPanelMetrics).toEqual({
      handleWidth: 1,
      launcherToStageRight: 0,
      launcherToSplitter: 0,
      stageOverflowY: "hidden",
    });
    // PR button should be active
    await expect(prBtn).toHaveClass(/active/);
  });

  test("merge modal overlays the bottom terminal splitter", async ({ page }) => {
    await page.goto("/terminal/ws-123");

    await page
      .getByRole("button", {
        name: "Open terminal panel",
      })
      .click();
    await expect(page.locator(".terminal-panel.bottom.open > .kit-split-resize-handle")).toBeVisible();

    const prBtn = page.locator(".panel-toggle-btn", {
      hasText: "PR",
    });
    await prBtn.click();

    await expect(page.locator(".right-sidebar .detail-title")).toContainText("Add browser regression coverage");

    await page.locator(".right-sidebar .btn--merge").first().click();
    await expect(
      page.locator(".right-sidebar .kit-modal-title", {
        hasText: "Merge Pull Request",
      }),
    ).toBeVisible();

    const topElementIsModal = await page.evaluate(() => {
      const resizer = document.querySelector(".terminal-panel.bottom.open > .kit-split-resize-handle");
      if (!(resizer instanceof HTMLElement)) {
        throw new Error("Missing bottom terminal panel resizer");
      }
      const rect = resizer.getBoundingClientRect();
      const topElement = document.elementFromPoint(rect.left + rect.width / 2, rect.top + rect.height / 2);
      return topElement instanceof HTMLElement && topElement.closest(".kit-modal-overlay") !== null;
    });

    expect(topElementIsModal).toBe(true);
  });

  test("label picker paints over the workspace details splitter", async ({ page }) => {
    await page.goto("/terminal/ws-123");
    await page.locator(".panel-toggle-btn", { hasText: "PR" }).click();
    await expect(page.locator(".right-sidebar .detail-title")).toContainText("Add browser regression coverage");

    await page.locator(".right-sidebar .chips-row").getByRole("button", { name: "Labels", exact: true }).click();
    const picker = page.getByRole("dialog", { name: "Edit labels" });
    await expect(picker).toBeVisible();

    // The picker opens leftward from the Labels chip, across the splitter
    // into the terminal area. Where the two overlap, the picker must be on top.
    const overlap = await page.evaluate(() => {
      const handle = document.querySelector('[role="separator"][aria-label="Resize workspace details"]');
      const popover = document.querySelector(".label-editor-popover");
      if (!(handle instanceof HTMLElement) || !(popover instanceof HTMLElement)) {
        throw new Error("Missing workspace details splitter or label picker");
      }
      const handleRect = handle.getBoundingClientRect();
      const popoverRect = popover.getBoundingClientRect();
      const x = handleRect.left + handleRect.width / 2;
      const y = popoverRect.top + popoverRect.height / 2;
      return {
        crossesSplitter: popoverRect.left < handleRect.left && popoverRect.right > handleRect.right,
        pickerOnTop: document.elementFromPoint(x, y)?.closest(".label-editor-popover") === popover,
      };
    });
    expect(overlap).toEqual({ crossesSplitter: true, pickerOnTop: true });
  });

  test("clicking the active toggle closes the sidebar", async ({ page }) => {
    await page.goto("/terminal/ws-123");

    const prBtn = page.locator(".panel-toggle-btn", {
      hasText: "PR",
    });
    // Open
    await prBtn.click();
    await expect(page.locator(".right-sidebar")).toBeVisible();

    // Click the same toggle again — should close
    await prBtn.click();
    await expect(page.locator(".right-sidebar")).toHaveCount(0);
    await expect(prBtn).not.toHaveClass(/active/);
  });

  // The review drawer's own footer geometry is covered in the browser lane
  // (RoborevReviewDrawer.footer-layout.browser.svelte.ts). What only the real
  // app can answer is whether this pane actually hands the footer that width:
  // .right-sidebar clips its overflow, so an action past its edge is
  // unreachable rather than merely clipped-looking. Width comes from seeded
  // localStorage because loadSidebarWidth() clamps up to MIN_SIDEBAR_WIDTH,
  // which pins the exact production floor without a flaky pointer drag.
  test("review actions stay reachable in a minimum-width sidebar", async ({ page }) => {
    // A running job that already has a review is the widest the footer gets:
    // Close Review, Rerun, Cancel, and Copy Output all present at once. That
    // is the set the narrow sidebar has to survive.
    await setupTerminalMocks(page, {
      roborevJobs: {
        ...roborevJobs,
        jobs: [{ ...roborevJobs.jobs[0]!, status: "running", verdict: "" }],
      },
    });
    await page.addInitScript(() => {
      localStorage.setItem("kenn-forge-workspace-sidebar-width", "0");
    });
    await page.goto("/terminal/ws-123");

    await page.locator(".panel-toggle-btn", { hasText: "Reviews" }).click();
    const sidebar = page.locator(".right-sidebar");
    await expect(sidebar).toBeVisible();
    expect((await sidebar.boundingBox())!.width).toBe(280);

    // Open the drawer on the seeded job so the footer renders.
    await sidebar.locator(".job-row").first().click();
    // FitStages keeps hidden measurement copies of the row; the first group in
    // document order is the stage actually on screen.
    const actions = sidebar.locator("[aria-label='Review actions']").first().locator("button");
    await expect(actions.first()).toBeVisible();

    // Pin the whole set, not just "some buttons exist": the point of seeding a
    // running job with a review is that all four are present, so losing one
    // must fail here rather than quietly shrink what the geometry covers. The
    // icon stage carries its names on aria-label.
    await expect
      .poll(async () =>
        Promise.all(
          (await actions.all()).map(
            async (a) => (await a.getAttribute("aria-label")) ?? (await a.textContent())!.trim(),
          ),
        ),
      )
      .toEqual(["Close Review", "Rerun", "Cancel", "Copy Output"]);

    const sidebarBox = (await sidebar.boundingBox())!;
    const count = await actions.count();
    for (let i = 0; i < count; i++) {
      const action = actions.nth(i);
      await expect(action).toBeVisible();
      const box = (await action.boundingBox())!;
      expect(box.width).toBeGreaterThan(0);
      expect(box.x).toBeGreaterThanOrEqual(sidebarBox.x - 0.5);
      expect(box.x + box.width).toBeLessThanOrEqual(sidebarBox.x + sidebarBox.width + 0.5);
    }

    // Reachable, not merely within bounds: a clipped control is not hittable.
    await actions.last().click({ trial: true });
  });

  test("clicking Reviews switches tab without closing", async ({ page }) => {
    await page.goto("/terminal/ws-123");

    const prBtn = page.locator(".panel-toggle-btn", {
      hasText: "PR",
    });
    const reviewsBtn = page.locator(".panel-toggle-btn", {
      hasText: "Reviews",
    });

    // Open PR tab
    await prBtn.click();
    await expect(page.locator(".right-sidebar")).toBeVisible();
    await expect(prBtn).toHaveClass(/active/);

    // Switch to Reviews
    await reviewsBtn.click();
    await expect(page.locator(".right-sidebar")).toBeVisible();
    await expect(reviewsBtn).toHaveClass(/active/);
    await expect(prBtn).not.toHaveClass(/active/);
  });

  test("Cmd+] toggles sidebar open and closed", async ({ page }) => {
    await page.goto("/terminal/ws-123");
    await expect(page.getByRole("dialog", { name: "Launch a session" })).toBeVisible();
    await page.keyboard.press("Escape");
    await page.locator(".terminal-view").focus();

    // Start closed
    await expect(page.locator(".right-sidebar")).toHaveCount(0);

    // Open via keyboard
    await page.keyboard.press("Meta+]");
    await expect(page.locator(".right-sidebar")).toBeVisible();

    // Close via keyboard
    await page.keyboard.press("Meta+]");
    await expect(page.locator(".right-sidebar")).toHaveCount(0);
  });

  test("Cmd+] leaves the workspace sidebar closed while the command palette owns focus", async ({ page }) => {
    await page.goto("/terminal/ws-123");
    await expect(page.getByRole("dialog", { name: "Launch a session" })).toBeVisible();
    await page.keyboard.press("Escape");

    await page.keyboard.press("Meta+K");
    const palette = page.getByRole("dialog", { name: "Command palette" });
    await expect(palette).toBeVisible();
    await expect(palette.getByRole("textbox", { name: "Search command palette" })).toBeFocused();

    await page.keyboard.press("Meta+]");

    await expect(page.locator(".right-sidebar")).toHaveCount(0);
    await expect(palette.getByRole("textbox", { name: "Search command palette" })).toBeFocused();
  });

  test("Cmd+] leaves the workspace sidebar closed while application chrome owns focus", async ({ page }) => {
    await page.goto("/terminal/ws-123");
    await expect(page.getByRole("dialog", { name: "Launch a session" })).toBeVisible();
    const settings = page.getByRole("button", { name: "Settings" });
    await settings.focus();
    await expect(settings).toBeFocused();

    await page.keyboard.press("Meta+]");

    await expect(page.locator(".right-sidebar")).toHaveCount(0);
    await expect(settings).toBeFocused();
  });

  test("closing focused workspace details returns focus to the workspace", async ({ page }) => {
    await page.goto("/terminal/ws-123");
    await page.locator(".panel-toggle-btn", { hasText: "PR" }).click();

    const details = page.getByRole("region", { name: "Workspace details pane" });
    const detailsViewport = details.locator(".kit-scrollbox__viewport").first();
    await detailsViewport.focus();
    await expect(detailsViewport).toBeFocused();

    await page.keyboard.press("Meta+]");

    await expect(details).toHaveCount(0);
    await expect(page.locator(".terminal-view")).toBeFocused();
  });

  test("moving the focused bottom terminal into Workflow returns focus to the workspace", async ({ page }) => {
    await page.goto("/terminal/ws-123");
    await page.getByRole("button", { name: "Open terminal panel" }).click();
    // Opening the panel hands the keyboard to its terminal. Wait for that
    // focus to land before taking it for the move control, or the queued
    // explicit request arrives after the button focus and takes it back.
    await expect(page.locator(".terminal-panel.bottom .xterm-helper-textarea")).toBeFocused();

    const moveToWorkflow = page.getByRole("button", { name: "Move terminal panel to workflow" });
    await moveToWorkflow.focus();
    await expect(moveToWorkflow).toBeFocused();
    await moveToWorkflow.click();

    await expect(page.locator(".terminal-panel.bottom")).toHaveCount(0);
    await expect(page.getByRole("tab", { name: "Terminal" })).toBeVisible();
    await expect(page.locator(".terminal-view")).toBeFocused();
  });
});

test.describe("workspace list fleet inventory", () => {
  test.beforeEach(async ({ page }) => {
    await page.addInitScript(clearWorkspaceSidebarTabStorage);
    await page.addInitScript(() => {
      localStorage.removeItem("kenn-forge-workspace-list-sidebar-width");
      localStorage.removeItem("kenn-forge-workspace-sidebar-open");
      localStorage.removeItem("kenn-forge-workspace-sidebar-width");
    });
    await mockApi(page);
    await page.route("**/api/v1/events", async (route) => {
      await route.fulfill({
        status: 200,
        contentType: "text/event-stream",
        body: "",
      });
    });
  });

  test("shows remote workspaces from reachable fleet peers", async ({ page }) => {
    const remoteHostKey = "a8f1c287d6be4fd9988d067e76d2554e";
    const remoteHostName = "Build spoke";
    const remoteWorkspace = {
      ...testIssueWorkspace,
      id: "member-ws-23",
      item_number: 23,
      git_head_ref: "kenn-forge/issue-23-federation-test",
      worktree_path: "/data/member/worktrees/github.com/kenn-io/kit/issue-23",
      mr_title: "Member workspace",
      repo_owner: "kenn-io",
      repo_name: "kit",
      repo: workspaceRepoRef("kenn-io", "kit"),
      fleet_host_key: remoteHostKey,
      fleet_host_name: remoteHostName,
    };

    await page.route(
      (url) => url.pathname === "/api/v1/snapshot",
      async (route) => {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({
            hosts: [
              {
                configKey: "hub",
                diagnostics: [],
                id: "hub",
                kind: "self",
                name: "hub",
                operationAvailability: {
                  workspaceRead: { available: true },
                  terminalAttach: { available: true },
                },
                platform: "linux",
                preferredTransport: "local",
                reachable: true,
                tmuxSessions: [],
              },
              {
                configKey: remoteHostKey,
                diagnostics: [],
                id: remoteHostKey,
                kind: "remote",
                name: remoteHostName,
                operationAvailability: {
                  workspaceRead: { available: true },
                  terminalAttach: { available: true },
                },
                platform: "linux",
                preferredTransport: "http",
                reachable: true,
                tmuxSessions: [],
              },
            ],
            workspaces: [remoteWorkspace],
          }),
        });
      },
    );
    await page.route(`**/api/v1/fleet/hosts/${remoteHostKey}/workspaces/member-ws-23`, async (route) => {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify(remoteWorkspace),
      });
    });
    await page.route(
      (url) => url.pathname === `/api/v1/fleet/hosts/${remoteHostKey}/workspaces/member-ws-23/runtime`,
      async (route) => {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({
            launch_targets: [],
            sessions: [],
          }),
        });
      },
    );

    await page.goto("/workspaces");

    const sidebar = page.locator(".workspace-list-sidebar");
    await expect(sidebar).not.toContainText("Fleet");
    await expect(sidebar).not.toContainText(remoteHostKey);

    const row = sidebar.locator(".ws-row", { hasText: "Member workspace" });
    await expect(row).toBeVisible();
    await expect(row).not.toContainText(remoteHostName);
    await row.click();

    await expect(page).toHaveURL(new RegExp(`/terminal/fleet/${remoteHostKey}/member-ws-23$`));
    await page.getByRole("button", { name: "Workspace info", exact: true }).click();
    await expect(page.getByRole("dialog", { name: "Workspace info", exact: true })).toContainText("Member workspace");
  });

  test("hides singleton self fleet host status", async ({ page }) => {
    await page.route(
      (url) => url.pathname === "/api/v1/snapshot",
      async (route) => {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({
            hosts: [
              {
                configKey: "member",
                diagnostics: [],
                id: "member",
                kind: "self",
                name: "member",
                operationAvailability: {
                  workspaceRead: { available: true },
                  terminalAttach: { available: true },
                },
                platform: "linux",
                preferredTransport: "local",
                reachable: true,
                tmuxSessions: [],
              },
            ],
            workspaces: [],
          }),
        });
      },
    );

    await page.goto("/workspaces");

    const sidebar = page.locator(".workspace-list-sidebar");
    await expect(sidebar).toBeVisible();
    await expect(sidebar).not.toContainText("Fleet");
    await expect(sidebar).not.toContainText("1/1");
    await expect(sidebar).not.toContainText("member");
  });
});

// -------------------------------------------------------
// Group 2: Persistence
// -------------------------------------------------------

test.describe("sidebar persistence", () => {
  // Persistence tests reload the page, so we must NOT
  // use addInitScript (it re-runs on reload and would
  // clear the values we want to persist). Instead we
  // clear localStorage via evaluate after first goto.
  test.beforeEach(async ({ page }) => {
    await setupTerminalMocks(page);
  });

  async function clearSidebarStorage(page: import("@playwright/test").Page): Promise<void> {
    await page.evaluate(clearWorkspaceSidebarTabStorage);
    await page.evaluate(() => {
      localStorage.removeItem("kenn-forge-workspace-sidebar-open");
      localStorage.removeItem("kenn-forge-workspace-sidebar-width");
    });
  }

  test("sidebar open state persists across reload", async ({ page }) => {
    await page.goto("/terminal/ws-123");
    await clearSidebarStorage(page);

    // Open sidebar
    const prBtn = page.locator(".panel-toggle-btn", {
      hasText: "PR",
    });
    await prBtn.click();
    await expect(page.locator(".right-sidebar")).toBeVisible();

    // Verify localStorage written
    const stored = await page.evaluate(() => localStorage.getItem("kenn-forge-workspace-sidebar-open"));
    expect(stored).toBe("true");

    // Reload — sidebar should still be open
    await page.reload();
    await expect(page.locator(".right-sidebar")).toBeVisible();
  });

  test("sidebar tab persists across reload", async ({ page }) => {
    await page.goto("/terminal/ws-123");
    await clearSidebarStorage(page);

    // Open Reviews tab
    const reviewsBtn = page.locator(".panel-toggle-btn", {
      hasText: "Reviews",
    });
    await reviewsBtn.click();
    await expect(reviewsBtn).toHaveClass(/active/);

    // Verify localStorage
    const tab = await page.evaluate(() => localStorage.getItem("kenn-forge-workspace-sidebar-tab:ws-123"));
    expect(tab).toBe("reviews");

    // Reload
    await page.reload();
    const reviewsBtnAfter = page.locator(".panel-toggle-btn", {
      hasText: "Reviews",
    });
    await expect(reviewsBtnAfter).toHaveClass(/active/);
  });

  test("sidebar width persists after resize and reload", async ({ page }) => {
    await page.goto("/terminal/ws-123");
    await clearSidebarStorage(page);

    // Open sidebar
    await page.locator(".panel-toggle-btn", { hasText: "PR" }).click();
    await expect(page.locator(".right-sidebar")).toBeVisible();

    const handle = page.getByRole("separator", { name: "Resize workspace details" });
    const box = await handle.boundingBox();
    expect(box).toBeTruthy();

    if (box) {
      // Drag left to make sidebar wider
      await page.mouse.move(box.x + 2, box.y + box.height / 2);
      await page.mouse.down();
      await page.mouse.move(box.x - 100, box.y + box.height / 2);
      await page.mouse.up();
    }

    // Width should have increased from default 360
    const width = await page.evaluate(() => localStorage.getItem("kenn-forge-workspace-sidebar-width"));
    expect(Number(width)).toBeGreaterThan(360);

    const savedWidth = Number(width);

    // Reload and check sidebar opens at saved width
    await page.reload();
    await expect(page.locator(".right-sidebar")).toBeVisible();

    const actualWidth = await page.locator(".right-sidebar").evaluate((el: HTMLElement) => el.offsetWidth);
    // Allow some tolerance for rounding
    expect(actualWidth).toBeGreaterThanOrEqual(savedWidth - 2);
    expect(actualWidth).toBeLessThanOrEqual(savedWidth + 2);
  });

  test("temporary layout constraints preserve and restore the preferred sidebar width", async ({ page }) => {
    await page.setViewportSize({ width: 1080, height: 720 });
    await page.addInitScript(() => {
      localStorage.setItem("kenn-forge-workspace-list-sidebar-width", "260");
      localStorage.setItem("kenn-forge-workspace-sidebar-open", "true");
      localStorage.setItem("kenn-forge-workspace-sidebar-width", "400");
    });
    await page.goto("/terminal/ws-123");

    const rightSidebar = page.locator(".right-sidebar");
    await expect(rightSidebar).toBeVisible();
    await expect.poll(() => rightSidebar.evaluate((el: HTMLElement) => el.offsetWidth)).toBe(400);

    await page.setViewportSize({ width: 900, height: 720 });
    await expect.poll(() => rightSidebar.evaluate((el: HTMLElement) => el.offsetWidth)).toBeLessThan(280);

    const handle = page.getByRole("separator", { name: "Resize workspace details" });
    const box = await handle.boundingBox();
    expect(box).toBeTruthy();
    if (box) {
      await page.mouse.move(box.x + 2, box.y + box.height / 2);
      await page.mouse.down();
      await page.mouse.move(box.x - 40, box.y + box.height / 2);
      await page.mouse.up();
    }

    await expect
      .poll(() => page.evaluate(() => localStorage.getItem("kenn-forge-workspace-sidebar-width")))
      .toBe("400");

    await page.setViewportSize({ width: 1080, height: 720 });
    await expect.poll(() => rightSidebar.evaluate((el: HTMLElement) => el.offsetWidth)).toBe(400);
    await expect
      .poll(() => page.evaluate(() => localStorage.getItem("kenn-forge-workspace-sidebar-width")))
      .toBe("400");
  });
});

// -------------------------------------------------------
// Group 3: PR Tab
// -------------------------------------------------------

test.describe("sidebar PR tab", () => {
  test.beforeEach(async ({ page }) => {
    await page.addInitScript(clearWorkspaceSidebarTabStorage);
    await page.addInitScript(() => {
      localStorage.removeItem("kenn-forge-workspace-sidebar-open");
      localStorage.removeItem("kenn-forge-workspace-sidebar-width");
    });
    await setupTerminalMocks(page);
  });

  test("PR tab loads PR detail for workspace with linked PR", async ({ page }) => {
    await page.goto("/terminal/ws-123");

    // Open PR tab
    await page.locator(".panel-toggle-btn", { hasText: "PR" }).click();
    await expect(page.locator(".right-sidebar")).toBeVisible();

    // PR detail component should show PR title
    await expect(page.locator(".right-sidebar .detail-title")).toContainText("Add browser regression coverage");
  });

  test("stack links change the workspace sidebar PR without leaving the workspace", async ({ page }) => {
    const api = createMockApiHandler();
    const members = [
      { number: 42, title: "Add browser regression coverage", position: 1, base_branch: "main" },
      { number: 55, title: "Refactor theme system", position: 2, base_branch: "feature/coverage" },
    ].map((member) => ({
      ...member,
      state: "open",
      ci_status: "success",
      review_decision: "APPROVED",
      mergeable_state: "clean",
      is_draft: false,
      blocked_by: null,
    }));
    await page.route(
      /\/api\/v1\/pulls\/github\/acme\/widgets\/(42|55)(?:\/stack|\/sync(?:\/async)?)?$/,
      async (route) => {
        const url = new URL(route.request().url());
        const number = Number(url.pathname.split("/")[7]);
        const stack = {
          stack_id: 1,
          stack_name: "theme",
          position: number === 42 ? 1 : 2,
          size: 2,
          health: "healthy",
          members,
        };
        if (url.pathname.endsWith("/stack")) {
          await route.fulfill({ json: stack });
          return;
        }
        const detail = await api
          .handle({ method: "GET", url: new URL(`/api/v1/pulls/github/acme/widgets/${number}`, url), bodyText: "" })
          .json();
        await route.fulfill({ json: { ...detail, stack } });
      },
    );

    await page.goto("/workspaces");
    await page.locator(".workspace-list-sidebar .ws-row .item-bubble").click();
    await expect(page).toHaveURL(/\/terminal\/ws-123$/);
    const sidebar = page.locator(".right-sidebar");
    await sidebar.getByTestId("stack-chip").click();
    await sidebar.getByRole("button", { name: "#55 Refactor theme system" }).click();

    await expect(page).toHaveURL(/\/terminal\/ws-123$/);
    await expect(sidebar.locator(".detail-title")).toHaveText("Refactor theme system");
    await expect(sidebar.locator(".stack-row--current")).toContainText("#55 Refactor theme system");
    await page.screenshot({ path: test.info().outputPath("workspace-stack-navigation.png") });
    await sidebar.getByRole("button", { name: "#42 Add browser regression coverage" }).click();
    await expect(sidebar.locator(".detail-title")).toHaveText("Add browser regression coverage");
    await sidebar.getByRole("button", { name: "#55 Refactor theme system" }).click();

    await page.reload();
    await page.locator(".panel-toggle-btn", { hasText: "PR" }).click();
    await expect(sidebar.locator(".detail-title")).toHaveText("Refactor theme system");
    await expect(page).toHaveURL(/\/terminal\/ws-123$/);
  });

  test("searches PRs by title and zero-padded number and remembers the viewed PR after reload", async ({ page }) => {
    const searches: URL[] = [];
    const api = createMockApiHandler();
    await page.route("**/api/v1/pulls?**", async (route) => {
      const url = new URL(route.request().url());
      if (url.searchParams.has("limit") && url.searchParams.get("limit") !== "30") return route.fallback();
      searches.push(url);
      expect(url.searchParams.has("repo")).toBe(false);
      const response = api.handle({ method: "GET", url, bodyText: "" });
      const pulls = await response.json();
      await route.fulfill({
        json: pulls
          .filter((pull: { Number: number }) => pull.Number === 55 && url.searchParams.get("state") === "all")
          .map((pull: object) => ({
            ...pull,
            State: "merged",
            MergedAt: null,
          })),
      });
    });
    await page.goto("/terminal/ws-123");
    await page.locator(".panel-toggle-btn", { hasText: "PR" }).click();
    const sidebar = page.locator(".right-sidebar");
    const searchButton = page.getByRole("button", { name: "Search PRs and issues", exact: true });
    await expect(searchButton).toBeVisible();
    await expect(sidebar.locator(".detail-title")).toHaveText("Add browser regression coverage");
    await page.screenshot({ path: test.info().outputPath("workspace-pr-search-button.png") });
    await searchButton.click();
    const search = page.getByRole("combobox", { name: "Search PRs and issues", exact: true });
    await expect(search).toBeFocused();
    await search.fill("theme");
    await expect(page.getByRole("option", { name: /#55.*Refactor theme system/ })).toHaveCount(0);
    await page.getByRole("checkbox", { name: "Include closed" }).check();
    await expect(page.getByRole("option", { name: /#55.*Refactor theme system.*Merged/ })).toBeVisible();
    await expect.poll(() => searches.some((url) => url.searchParams.get("q") === "theme")).toBe(true);
    await search.fill("#0055");
    await expect.poll(() => searches.some((url) => url.searchParams.get("q") === "#0055")).toBe(true);
    await expect(page.getByRole("option", { name: /#55.*Refactor theme system/ })).toBeVisible();
    await page.screenshot({ path: test.info().outputPath("workspace-pr-picker.png") });
    await search.press("ArrowDown");
    await search.press("ArrowUp");
    await search.press("Enter");
    await expect(sidebar.locator(".detail-title")).toHaveText("Refactor theme system");
    await expect(search).toBeHidden();
    await expect(searchButton).toBeFocused();
    await searchButton.click();
    await search.press("Escape");
    await expect(search).toBeHidden();
    await expect(searchButton).toBeFocused();

    await page.reload();
    await page.locator(".panel-toggle-btn", { hasText: "PR" }).click();
    await expect(sidebar.locator(".detail-title")).toHaveText("Refactor theme system");
    await page.getByRole("button", { name: "Refresh workspace details" }).click();
    await expect(sidebar.locator(".detail-title")).toHaveText("Refactor theme system");
    await searchButton.click();
    await page.getByRole("checkbox", { name: "Include closed" }).check();
    await search.fill("#0055");
    await expect(page.getByRole("option", { name: /#55.*Refactor theme system/ })).toBeVisible();
    await search.press("Enter");
    await expect(search).toBeHidden();
    await expect(sidebar.locator(".detail-title")).toHaveText("Refactor theme system");
    await searchButton.click();
    await page.getByRole("option", { name: "Use linked PR", exact: true }).click();
    await expect(sidebar.locator(".detail-title")).toHaveText("Add browser regression coverage");
  });

  test("searches open PRs and issues across repositories and remembers each selection", async ({ page }) => {
    const api = createMockApiHandler();
    const pullDetail = await api
      .handle({ method: "GET", url: new URL("http://localhost/api/v1/pulls/github/acme/widgets/55"), bodyText: "" })
      .json();
    const issueDetail = await api
      .handle({ method: "GET", url: new URL("http://localhost/api/v1/issues/github/acme/widgets/7"), bodyText: "" })
      .json();
    const repo = {
      ...pullDetail.repo,
      ...workspaceRepoRef("other", "gadgets", "example.com"),
      platform_repo_id: 1900,
    };
    const identity = { repo, repo_owner: "other", repo_name: "gadgets", platform_host: "example.com" };
    const foreignPR = {
      ...pullDetail.merge_request,
      ...identity,
      Number: 55,
      Title: "Cross-repository PR",
      URL: "https://example.com/other/gadgets/pull/55",
    };
    const foreignIssue = {
      ...issueDetail.issue,
      ...identity,
      Number: 55,
      Title: "Cross-repository issue",
      URL: "https://example.com/other/gadgets/issues/55",
    };
    const searches: URL[] = [];
    await page.route(/\/api\/v1\/(pulls|issues)\?/, async (route) => {
      const url = new URL(route.request().url());
      if (url.searchParams.has("limit")) return route.fallback();
      searches.push(url);
      expect(url.searchParams.has("repo")).toBe(false);
      expect(url.searchParams.get("state")).toBe("open");
      await route.fulfill({
        json: url.pathname.endsWith("/pulls") ? [pullDetail.merge_request, foreignPR] : [foreignIssue],
      });
    });
    await page.route(
      /\/api\/v1\/host\/example\.com\/(pulls|issues)\/github\/other\/gadgets\/55(?:\/sync(?:\/async)?)?$/,
      async (route) => {
        const isPR = new URL(route.request().url()).pathname.includes("/pulls/");
        await route.fulfill({
          json: isPR
            ? { ...pullDetail, ...identity, merge_request: foreignPR }
            : { ...issueDetail, ...identity, issue: foreignIssue },
        });
      },
    );
    await page.goto("/terminal/ws-123");
    const searchButton = page.getByRole("button", { name: "Search PRs and issues", exact: true });
    const sidebar = page.locator(".right-sidebar");
    await expect(searchButton).toBeVisible();
    const initialRequests = searches.length;
    expect(initialRequests).toBeGreaterThan(0);
    await searchButton.click();
    const search = page.getByRole("combobox", { name: "Search PRs and issues", exact: true });
    await search.fill("#55");
    const externalPR = page.getByRole("option", { name: /#55.*Cross-repository PR/ });
    const externalIssue = page.getByRole("option", { name: /#55.*Cross-repository issue/ });
    await expect(externalPR).toContainText("other/gadgets");
    await expect(externalIssue).toContainText("other/gadgets");
    await expect(page.getByRole("option", { name: /#55.*Refactor theme system/ })).toBeVisible();
    expect(searches).toHaveLength(initialRequests);
    expect(searches.every((url) => !url.searchParams.has("q"))).toBe(true);
    await page.screenshot({ path: test.info().outputPath("workspace-item-search.png") });
    await externalPR.click();
    await expect(sidebar.locator(".detail-title")).toHaveText("Cross-repository PR");

    await searchButton.click();
    await externalIssue.click();
    const issueTab = page.getByRole("button", { name: "Issue", exact: true });
    await expect(issueTab).toHaveClass(/active/);
    await expect(sidebar.locator(".detail-title")).toHaveText("Cross-repository issue");
    await page.screenshot({ path: test.info().outputPath("workspace-selected-issue.png") });
    await page.reload();
    await issueTab.click();
    await expect(sidebar.locator(".detail-title")).toHaveText("Cross-repository issue");
    await page.getByRole("button", { name: "PR", exact: true }).click();
    await expect(sidebar.locator(".detail-title")).toHaveText("Cross-repository PR");
    await searchButton.click();
    await page.getByRole("option", { name: "Clear issue selection", exact: true }).click();
    await expect(issueTab).toHaveCount(0);
    await expect(sidebar.locator(".detail-title")).toHaveText("Cross-repository PR");
    await searchButton.click();
    await page.getByRole("option", { name: "Use linked PR", exact: true }).click();
    await expect(sidebar.locator(".detail-title")).toHaveText("Add browser regression coverage");
  });

  for (const item of [
    { workspace: testWorkspace, tab: "PR", width: "650" },
    { workspace: testIssueWorkspace, tab: "Issue", width: "350" },
  ]) {
    test(`${item.tab} label popup covers the workspace details focus border`, async ({ page }) => {
      await setupTerminalMocks(page, { workspace: item.workspace });
      await page.setViewportSize({ width: 1600, height: 1000 });
      await page.addInitScript((width) => {
        localStorage.setItem("kenn-forge-workspace-sidebar-width", width);
        localStorage.setItem("kenn-forge-theme", "dark");
      }, item.width);
      await page.route("**/api/v1/repo/github/acme/widgets/labels", async (route) => {
        await route.fulfill({
          json: { labels: [{ name: "bug", color: "d73a4a", description: "Something is not working" }] },
        });
      });
      await page.goto(`/terminal/${item.workspace.id}`);
      await page.locator(".panel-toggle-btn", { hasText: item.tab }).click();
      const sidebar = page.locator(".right-sidebar");
      await sidebar
        .locator(".label-editor-anchor")
        .getByRole("button", { name: "Labels", exact: true })
        .first()
        .click();
      await expect(page.getByLabel("Filter labels")).toBeFocused();
      const dialog = page.getByRole("dialog", { name: "Edit labels" });
      await expect(dialog.getByRole("menuitemcheckbox")).toBeVisible();
      await expect(sidebar).toHaveClass(/input-active/);
      const paneBox = (await sidebar.boundingBox())!;
      const popupBox = (await dialog.boundingBox())!;
      expect(popupBox.x).toBeLessThan(paneBox.x - 5);
      expect(popupBox.x + popupBox.width).toBeGreaterThan(paneBox.x + 5);
      // Compare actual pixels across the pane edge in the popup's bottom padding.
      // A focus overlay painted above the popup makes these strips different.
      const clip = { x: paneBox.x, y: popupBox.y + popupBox.height - 5, width: 1, height: 2 };
      const edge = await page.screenshot({ clip });
      const adjacent = await page.screenshot({ clip: { ...clip, x: clip.x + 3 } });
      expect(edge.equals(adjacent), "pane focus border must not paint through the label popup").toBe(true);

      await page.screenshot({ path: test.info().outputPath("label-popup.png") });

      // The active pane must still have a visible stroke on all four edges away
      // from the popup. Compare each border pixel to its neighboring pane pixel.
      const middleX = Math.floor(paneBox.x + paneBox.width / 2);
      const middleY = Math.floor(paneBox.y + paneBox.height * 0.75);
      for (const [x, y, innerX, innerY] of [
        [paneBox.x, middleY, paneBox.x + 2, middleY],
        [paneBox.x + paneBox.width - 1, middleY, paneBox.x + paneBox.width - 3, middleY],
        [middleX, paneBox.y, middleX, paneBox.y + 2],
        [middleX, paneBox.y + paneBox.height - 1, middleX, paneBox.y + paneBox.height - 3],
      ]) {
        const borderPixel = await page.screenshot({ clip: { x: x!, y: y!, width: 1, height: 1 } });
        const innerPixel = await page.screenshot({ clip: { x: innerX!, y: innerY!, width: 1, height: 1 } });
        expect(borderPixel.equals(innerPixel), `focus border must remain visible at ${x}, ${y}`).toBe(false);
      }
      await page.getByLabel("Filter labels").press("Escape");
      await expect(dialog).toBeHidden();
      await sidebar
        .locator(".label-editor-anchor")
        .getByRole("button", { name: "Labels", exact: true })
        .first()
        .focus();
      await expect(sidebar).toHaveClass(/input-active/);
      const uncoveredEdge = await page.screenshot({ clip });
      expect(uncoveredEdge.equals(edge), "the border must reappear where the popup closed").toBe(false);
    });
  }

  for (const itemType of ["issue", "adhoc"] as const) {
    test(`${itemType} workspace gains a PR tab only after choosing a PR`, async ({ page }) => {
      const noLinkedPR = {
        ...testIssueWorkspace,
        item_type: itemType,
        item_number: itemType === "issue" ? 7 : 0,
        associated_pr_number: null,
      };
      await setupTerminalMocks(page, { workspace: noLinkedPR });
      await page.goto("/terminal/ws-issue-7");

      const prTab = page.getByRole("button", { name: "PR", exact: true });
      const searchButton = page.getByRole("button", { name: "Search PRs and issues", exact: true });
      const originalTab = page.getByRole("button", { name: itemType === "issue" ? "Issue" : "Diff", exact: true });
      await expect(prTab).toHaveCount(0);
      await originalTab.click();
      if (itemType === "adhoc")
        await page.screenshot({ path: test.info().outputPath("workspace-pr-no-selection.png") });
      await searchButton.click();
      await expect(originalTab).toHaveClass(/active/);
      await expect(prTab).toHaveCount(0);
      await page.getByRole("combobox", { name: "Search PRs and issues", exact: true }).press("Escape");
      await expect(prTab).toHaveCount(0);
      await expect(originalTab).toHaveClass(/active/);

      await searchButton.click();
      await page.getByRole("option", { name: /#55.*Refactor theme system/ }).click();
      await expect(prTab).toHaveClass(/active/);
      const sidebar = page.locator(".right-sidebar");
      await expect(sidebar.locator(".detail-title")).toHaveText("Refactor theme system");
      if (itemType === "adhoc") await page.screenshot({ path: test.info().outputPath("workspace-pr-selected.png") });
      await page.reload();
      await prTab.click();
      await expect(sidebar.locator(".detail-title")).toHaveText("Refactor theme system");
      await page.getByRole("button", { name: "Diff", exact: true }).click();
      await expect(sidebar.getByRole("button", { name: "Compare with merge target" })).toHaveCount(0);
      await searchButton.click();
      await page.getByRole("option", { name: "Clear PR selection", exact: true }).click();
      await expect(prTab).toHaveCount(0);
      await expect(searchButton).toBeVisible();
    });
  }
});

// -------------------------------------------------------
// Group 3.5: Workspace List Bubble
// -------------------------------------------------------

test.describe("workspace list bubble opens right sidebar", () => {
  test.beforeEach(async ({ page }) => {
    await page.addInitScript(clearWorkspaceSidebarTabStorage);
    await page.addInitScript(() => {
      localStorage.removeItem("kenn-forge-workspace-sidebar-open");
      localStorage.removeItem("kenn-forge-workspace-sidebar-width");
    });
  });

  test("clicking PR bubble opens PR tab in the right sidebar", async ({ page }) => {
    await setupTerminalMocks(page);
    await page.goto("/terminal/ws-123");

    // Sidebar should start collapsed.
    await expect(page.locator(".right-sidebar")).toHaveCount(0);

    await page.locator(".workspace-list-sidebar .ws-row .item-bubble").click();

    await expect(page.locator(".right-sidebar")).toBeVisible();
    await expect(page.locator(".panel-toggle-btn", { hasText: "PR" })).toHaveClass(/\bactive\b/);
  });

  test("clicking issue bubble opens Issue tab for issue workspace", async ({ page }) => {
    await setupTerminalMocks(page, {
      workspace: testIssueWorkspace,
    });
    await page.goto("/terminal/ws-issue-7");

    await expect(page.locator(".right-sidebar")).toHaveCount(0);

    await page.locator(".workspace-list-sidebar .ws-row .item-bubble").click();

    await expect(page.locator(".right-sidebar")).toBeVisible();
    await expect(page.locator(".panel-toggle-btn", { hasText: "Issue" })).toHaveClass(/\bactive\b/);
  });

  test("Enter keypress on PR bubble does not navigate row", async ({ page }) => {
    await setupTerminalMocks(page);
    await page.goto("/terminal/ws-123");

    const bubble = page.locator(".workspace-list-sidebar .ws-row .item-bubble");
    await bubble.focus();
    await page.keyboard.press("Enter");

    // Sidebar should open without unintended navigation
    // (the row's Enter handler must not fire when the
    // event originates inside the bubble button).
    await expect(page.locator(".right-sidebar")).toBeVisible();
    await expect(page).toHaveURL(/\/terminal\/ws-123$/);
  });

  test("clicking bubble from /workspaces routes and keeps sidebar populated", async ({ page }) => {
    await setupTerminalMocks(page);
    await page.goto("/workspaces");

    // The /workspaces route has no specific workspace selected
    // but still mounts the workspace list sidebar.
    await expect(page.locator(".workspace-list-sidebar .ws-row")).toHaveCount(1);
    await expect(page.locator(".terminal-main .state-message")).toContainText("Select a workspace from the sidebar");

    await page.locator(".workspace-list-sidebar .ws-row .item-bubble").click();

    // Navigation lands on the terminal route for the clicked
    // workspace, the sidebar stays populated rather than
    // emptying out, and the right sidebar opens to PR.
    await expect(page).toHaveURL(/\/terminal\/ws-123$/);
    await expect(page.locator(".workspace-list-sidebar .ws-row")).toHaveCount(1);
    await expect(page.locator(".right-sidebar")).toBeVisible();
    await expect(page.locator(".panel-toggle-btn", { hasText: "PR" })).toHaveClass(/\bactive\b/);
  });

  test("clicking bubble for a different workspace from /terminal navigates and keeps sidebar populated", async ({
    page,
  }) => {
    const wsA = { ...testWorkspace, id: "ws-aaa", item_number: 1 };
    const wsB = { ...testWorkspace, id: "ws-bbb", item_number: 2 };

    // First catch-all so unmocked detail routes resolve to a valid
    // workspace shape; specific routes below override.
    await mockApi(page);
    await page.route("**/api/v1/events", async (route) => {
      await route.fulfill({
        status: 200,
        contentType: "text/event-stream",
        body: "",
      });
    });
    await page.route("**/api/v1/snapshot**", async (route) => {
      if (route.request().method() === "GET") {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({ workspaces: [wsA, wsB] }),
        });
        return;
      }
      await route.fulfill({ status: 200 });
    });
    for (const ws of [wsA, wsB]) {
      await page.route(`**/api/v1/workspaces/${ws.id}`, async (route) => {
        if (route.request().method() === "GET") {
          await route.fulfill({
            status: 200,
            contentType: "application/json",
            body: JSON.stringify(ws),
          });
          return;
        }
        await route.fulfill({ status: 204 });
      });
      await page.route(
        (url) => url.pathname === `/api/v1/workspaces/${ws.id}/runtime`,
        async (route) => {
          await route.fulfill({
            status: 200,
            contentType: "application/json",
            body: JSON.stringify({
              launch_targets: [],
              sessions: [],
            }),
          });
        },
      );
    }

    await page.goto(`/terminal/${wsA.id}`);
    await expect(page.locator(".workspace-list-sidebar .ws-row")).toHaveCount(2);
    await expect(page).toHaveURL(new RegExp(`/terminal/${wsA.id}$`));

    // Click the bubble for the other workspace.
    await page
      .locator(".workspace-list-sidebar .ws-row .item-bubble", {
        hasText: `#${wsB.item_number}`,
      })
      .click();

    // Should route to the other workspace, sidebar stays full,
    // right sidebar opens to PR.
    await expect(page).toHaveURL(new RegExp(`/terminal/${wsB.id}$`));
    await expect(page.locator(".workspace-list-sidebar .ws-row")).toHaveCount(2);
    await expect(page.locator(".right-sidebar")).toBeVisible();
    await expect(page.locator(".panel-toggle-btn", { hasText: "PR" })).toHaveClass(/\bactive\b/);
  });

  test("clicking bubble does not bubble up to row navigation", async ({ page }) => {
    // The row click handler must skip when the event originates
    // inside the bubble. If it didn't, the row would navigate
    // before the bubble could open the right sidebar — leaving
    // the sidebar closed.
    await setupTerminalMocks(page);
    await page.goto("/terminal/ws-123");

    let routeChanges = 0;
    page.on("framenavigated", () => {
      routeChanges += 1;
    });

    await page.locator(".workspace-list-sidebar .ws-row .item-bubble").click();

    await expect(page.locator(".right-sidebar")).toBeVisible();
    // Click on the bubble for the currently selected workspace
    // should not have triggered a frame/route navigation.
    expect(routeChanges).toBe(0);
  });

  test("clicking bubble twice toggles the right sidebar", async ({ page }) => {
    await setupTerminalMocks(page);
    await page.goto("/terminal/ws-123");

    const bubble = page.locator(".workspace-list-sidebar .ws-row .item-bubble");

    await bubble.click();
    await expect(page.locator(".right-sidebar")).toBeVisible();

    await bubble.click();
    await expect(page.locator(".right-sidebar")).toHaveCount(0);
  });

  test("PR bubble x-position stays stable across rows with varied meta", async ({ page }) => {
    // Regression: the bubble previously sat inside .ws-row-text and
    // its X position drifted left when the row had no push pills or
    // diff stats. Pinning the bubble to its own right column makes
    // the X position identical across rows regardless of meta.
    const wsBare = {
      ...testWorkspace,
      id: "ws-bare",
      item_number: 1,
      git_head_ref: "fix/x",
    };
    const wsBranchOnly = {
      ...testWorkspace,
      id: "ws-branch-long",
      item_number: 22,
      git_head_ref: "feature/very-long-branch-name-that-fills-the-row",
    };
    const wsAhead = {
      ...testWorkspace,
      id: "ws-ahead",
      item_number: 333,
      git_head_ref: "feature/ahead",
      commits_ahead: 7,
      commits_behind: 0,
    };
    const wsAheadBehindDiff = {
      ...testWorkspace,
      id: "ws-busy",
      item_number: 4444,
      git_head_ref: "feature/busy",
      commits_ahead: 12,
      commits_behind: 5,
      mr_additions: 1500,
      mr_deletions: 2400,
      worktree_dirty: true,
      agent_state: "working",
      agent_state_updated_at: "2026-04-11T12:05:00Z",
    };
    const wsAheadBehindDiffClean = {
      ...testWorkspace,
      id: "ws-busy-clean",
      item_number: 5555,
      git_head_ref: "feature/busy",
      commits_ahead: 12,
      commits_behind: 5,
      mr_additions: 1500,
      mr_deletions: 2400,
      worktree_dirty: false,
    };
    const wsAdHoc = {
      ...testWorkspace,
      id: "ws-adhoc",
      item_type: "adhoc",
      item_number: 0,
      git_head_ref: "feature/new-work",
      mr_title: null,
      mr_state: null,
      worktree_dirty: true,
      agent_state: "done",
      agent_state_updated_at: "2026-04-11T12:00:00Z",
    };
    const list = [wsBare, wsBranchOnly, wsAhead, wsAheadBehindDiff, wsAheadBehindDiffClean, wsAdHoc];

    await mockApi(page);
    await page.addInitScript(() => {
      localStorage.setItem("kenn-forge:workspaceListSort", "agent-status");
    });
    await page.route("**/api/v1/events", async (route) => {
      await route.fulfill({
        status: 200,
        contentType: "text/event-stream",
        body: "",
      });
    });
    await page.route("**/api/v1/snapshot**", async (route) => {
      if (route.request().method() === "GET") {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({ workspaces: list }),
        });
        return;
      }
      await route.fulfill({ status: 200 });
    });
    for (const ws of list) {
      await page.route(`**/api/v1/workspaces/${ws.id}`, async (route) => {
        if (route.request().method() === "GET") {
          await route.fulfill({
            status: 200,
            contentType: "application/json",
            body: JSON.stringify(ws),
          });
          return;
        }
        await route.fulfill({ status: 204 });
      });
      await page.route(
        (url) => url.pathname === `/api/v1/workspaces/${ws.id}/runtime`,
        async (route) => {
          await route.fulfill({
            status: 200,
            contentType: "application/json",
            body: JSON.stringify({
              launch_targets: [],
              sessions: [],
            }),
          });
        },
      );
    }

    await page.goto("/workspaces");
    await expect(page.locator(".workspace-list-sidebar .ws-row")).toHaveCount(list.length);
    const busyRow = page.locator(".workspace-list-sidebar .ws-row", {
      has: page.getByTitle("Open PR #4444"),
    });
    const cleanBusyRow = page.locator(".workspace-list-sidebar .ws-row", {
      has: page.getByTitle("Open PR #5555"),
    });
    await expect(busyRow.locator(".kit-diff-stats")).toHaveCount(1);
    await expect(page.locator(".workspace-list-sidebar .worktree-dirty")).toHaveCount(2);
    await expect(page.locator(".workspace-list-sidebar .worktree-dirty-slot")).toHaveCount(0);
    await expect(page.locator(".workspace-list-sidebar .ws-row-aside .worktree-dirty")).toHaveCount(0);
    await expect(page.locator(".workspace-list-sidebar .ws-row-meta > .branch-chip + .worktree-dirty")).toHaveCount(2);

    const diffBox = await busyRow.locator(".workspace-diff-stats").boundingBox();
    const cleanDiffBox = await cleanBusyRow.locator(".workspace-diff-stats").boundingBox();
    const pushBox = await busyRow.locator(".push-state").boundingBox();
    const cleanPushBox = await cleanBusyRow.locator(".push-state").boundingBox();
    const pencilBox = await busyRow.locator(".worktree-dirty").boundingBox();
    const branchBox = await busyRow.locator(".branch-chip").boundingBox();
    const bubbleBox = await busyRow.locator(".item-bubble").boundingBox();
    const busyRowBox = await busyRow.boundingBox();
    const cleanBusyRowBox = await cleanBusyRow.boundingBox();
    expect(diffBox).not.toBeNull();
    expect(cleanDiffBox).not.toBeNull();
    expect(pushBox).not.toBeNull();
    expect(cleanPushBox).not.toBeNull();
    expect(pencilBox).not.toBeNull();
    expect(branchBox).not.toBeNull();
    expect(bubbleBox).not.toBeNull();
    expect(busyRowBox).not.toBeNull();
    expect(cleanBusyRowBox).not.toBeNull();
    if (
      diffBox != null &&
      cleanDiffBox != null &&
      pushBox != null &&
      cleanPushBox != null &&
      pencilBox != null &&
      branchBox != null &&
      bubbleBox != null &&
      busyRowBox != null &&
      cleanBusyRowBox != null
    ) {
      expect(Math.abs(diffBox.x + diffBox.width - (cleanDiffBox.x + cleanDiffBox.width))).toBeLessThanOrEqual(1);
      expect(Math.abs(pushBox.x - cleanPushBox.x)).toBeLessThanOrEqual(1);
      // The pencil sits on the meta line between the branch chip and the
      // push counts. Kept out of the aside column it can neither widen
      // that column nor add a third line, so a dirty row is exactly as
      // tall as an otherwise identical clean row, and on a full line it
      // borrows width from the branch name rather than moving the chips.
      expect(pencilBox.x).toBeGreaterThanOrEqual(branchBox.x + branchBox.width);
      expect(pencilBox.x + pencilBox.width).toBeLessThanOrEqual(pushBox.x);
      expect(Math.abs(pencilBox.y + pencilBox.height / 2 - (branchBox.y + branchBox.height / 2))).toBeLessThanOrEqual(
        2,
      );
      expect(Math.abs(busyRowBox.height - cleanBusyRowBox.height)).toBeLessThanOrEqual(1);
    }

    const adHocRow = page.locator(".workspace-list-sidebar .ws-row", { hasText: "feature/new-work" });
    const adHocSlotBox = await adHocRow.locator(".item-bubble-slot").boundingBox();
    const adHocTimeBox = await adHocRow.locator(".workspace-sort-time").boundingBox();
    const adHocBranchBox = await adHocRow.locator(".branch-chip").boundingBox();
    const adHocPencilBox = await adHocRow.locator(".worktree-dirty").boundingBox();
    expect(adHocSlotBox).not.toBeNull();
    expect(adHocTimeBox).not.toBeNull();
    expect(adHocBranchBox).not.toBeNull();
    expect(adHocPencilBox).not.toBeNull();
    if (adHocSlotBox && adHocTimeBox && adHocBranchBox && adHocPencilBox && bubbleBox) {
      const expectedRight = bubbleBox.x + bubbleBox.width;
      expect(Math.abs(adHocSlotBox.x + adHocSlotBox.width - expectedRight)).toBeLessThanOrEqual(1);
      expect(Math.abs(adHocTimeBox.x + adHocTimeBox.width - expectedRight)).toBeLessThanOrEqual(1);
      expect(adHocTimeBox.y).toBeGreaterThanOrEqual(adHocSlotBox.y + adHocSlotBox.height);
      expect(adHocPencilBox.x).toBeGreaterThan(adHocBranchBox.x + adHocBranchBox.width);
      expect(adHocPencilBox.x + adHocPencilBox.width).toBeLessThan(adHocTimeBox.x);
      expect(
        Math.abs(adHocPencilBox.y + adHocPencilBox.height / 2 - (adHocBranchBox.y + adHocBranchBox.height / 2)),
      ).toBeLessThanOrEqual(2);
    }

    const bubbles = page.locator(".workspace-list-sidebar .ws-row .item-bubble");
    const boxes: Array<{ right: number }> = [];
    for (let i = 0; i < (await bubbles.count()); i += 1) {
      const box = await bubbles.nth(i).boundingBox();
      expect(box).not.toBeNull();
      if (box != null) {
        boxes.push({ right: box.x + box.width });
      }
    }

    const rights = boxes.map((b) => b.right);
    const maxRight = Math.max(...rights);
    const minRight = Math.min(...rights);
    // All bubbles should align to the same right column. Allow a
    // sub-pixel tolerance for browser rounding.
    expect(maxRight - minRight).toBeLessThanOrEqual(1);
  });

  // Desktop and phone parity are separate tests: each full navigation through
  // the Vite dev server is slow under CI worker load, and four in one test
  // exhausted the per-test budget on the first attempt.
  test("workspace recency uses item-list typography on desktop", async ({ page }) => {
    await setupTerminalMocks(page);
    await page.addInitScript(() => {
      localStorage.setItem("kenn-forge:workspaceListSort", "created");
    });

    await page.goto("/workspaces");
    const desktopTime = page.locator(".workspace-sort-time");
    await expect(desktopTime).toBeVisible();
    const desktopTypography = await desktopTime.evaluate((element) => {
      const style = getComputedStyle(element);
      return { fontFamily: style.fontFamily, fontSize: style.fontSize, lineHeight: style.lineHeight };
    });

    await page.goto("/pulls");
    const pullTime = page.locator(".pull-item .time").first();
    await expect(pullTime).toBeVisible();
    const pullTypography = await pullTime.evaluate((element) => {
      const style = getComputedStyle(element);
      return { fontFamily: style.fontFamily, fontSize: style.fontSize, lineHeight: style.lineHeight };
    });
    expect(desktopTypography).toEqual(pullTypography);
  });

  test("workspace recency uses item-list typography on phones without overflow", async ({ page }) => {
    await setupTerminalMocks(page);
    await page.addInitScript(() => {
      localStorage.setItem("kenn-forge:workspaceListSort", "created");
    });

    await page.setViewportSize({ width: 390, height: 844 });
    await page.goto("/m/pulls");
    const mobilePullTime = page.locator(".mobile-shell .pull-item .time").first();
    await expect(mobilePullTime).toBeVisible();
    const mobilePullTypography = await mobilePullTime.evaluate((element) => {
      const style = getComputedStyle(element);
      return { fontFamily: style.fontFamily, fontSize: style.fontSize, lineHeight: style.lineHeight };
    });

    await page.goto("/m/workspaces");
    const mobileTime = page.locator(".mobile-workspace-row__sort-time");
    const mobileRow = page.locator(".mobile-workspace-row");
    await expect(mobileTime).toBeVisible();
    const mobileTypography = await mobileTime.evaluate((element) => {
      const style = getComputedStyle(element);
      return { fontFamily: style.fontFamily, fontSize: style.fontSize, lineHeight: style.lineHeight };
    });
    expect(mobileTypography).toEqual(mobilePullTypography);

    const rowBox = await mobileRow.boundingBox();
    const timeBox = await mobileTime.boundingBox();
    expect(rowBox).not.toBeNull();
    expect(timeBox).not.toBeNull();
    if (rowBox && timeBox) {
      expect(timeBox.x).toBeGreaterThanOrEqual(rowBox.x);
      expect(timeBox.x + timeBox.width).toBeLessThanOrEqual(rowBox.x + rowBox.width);
    }
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
  });

  test("filters workspace rows by repo, title, and item number", async ({ page }) => {
    const wsTitle = {
      ...testWorkspace,
      id: "ws-title",
      repo_owner: "kenn-io",
      repo_name: "taskboard",
      repo: workspaceRepoRef("kenn-io", "taskboard"),
      item_number: 9,
      mr_title: "Migrate native HTTP surface to Huma v2",
    };
    const wsRepo = {
      ...testWorkspace,
      id: "ws-repo",
      repo_owner: "kenn-io",
      repo_name: "kenn-platform",
      repo: workspaceRepoRef("kenn-io", "kenn-platform"),
      item_number: 2,
      mr_title: "Hosted code fetch and caching strategy",
    };
    const wsNumber = {
      ...testIssueWorkspace,
      id: "ws-number",
      repo_owner: "kenn-io",
      repo_name: "kenn-forge",
      repo: workspaceRepoRef("kenn-io", "kenn-forge"),
      item_number: 224,
      mr_title: "Add notification inbox triage",
    };
    const list = [wsTitle, wsRepo, wsNumber];

    await mockApi(page);
    await page.route("**/api/v1/events", async (route) => {
      await route.fulfill({
        status: 200,
        contentType: "text/event-stream",
        body: "",
      });
    });
    await page.route("**/api/v1/snapshot**", async (route) => {
      if (route.request().method() === "GET") {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({ workspaces: list }),
        });
        return;
      }
      await route.fulfill({ status: 200 });
    });

    await page.goto("/workspaces");

    const rows = page.locator(".workspace-list-sidebar .ws-row");
    const filter = page.getByLabel("Filter workspaces");
    await expect(rows).toHaveCount(3);

    await filter.fill("huma");
    await expect(rows).toHaveCount(1);
    await expect(rows.first()).toContainText("Migrate native HTTP surface to Huma v2");

    await filter.fill("kenn-platform");
    await expect(rows).toHaveCount(1);
    await expect(rows.first()).toContainText("Hosted code fetch and caching strategy");

    await filter.fill("#224");
    await expect(rows).toHaveCount(1);
    await expect(rows.first()).toContainText("Add notification inbox triage");

    await filter.fill("not-present");
    await expect(rows).toHaveCount(0);
    await expect(page.locator(".workspace-list-sidebar")).toContainText("No workspaces match.");
  });
});

// -------------------------------------------------------
// Group 3.4: Workspace list sorting
// -------------------------------------------------------

test.describe("workspace list sorting", () => {
  // Three workspaces across two repos, in API order
  // (created_at DESC). The most recently active workspace is
  // neither the newest nor in the first repo group, so each sort
  // mode produces a distinct row order.
  const wsNew = {
    ...testWorkspace,
    id: "ws-new",
    item_number: 3,
    mr_title: "Newest created",
    item_author: "alice",
    created_at: "2026-05-12T12:00:00Z",
    tmux_last_output_at: "2026-05-12T13:00:00Z",
  };
  const wsMid = {
    ...testWorkspace,
    id: "ws-mid",
    repo_owner: "kenn-io",
    repo_name: "agentsview",
    repo: workspaceRepoRef("kenn-io", "agentsview"),
    item_number: 2,
    mr_title: "Most recently active",
    item_author: "bob",
    created_at: "2026-05-11T12:00:00Z",
    tmux_last_output_at: "2026-05-14T09:00:00Z",
  };
  const wsOld = {
    ...testWorkspace,
    id: "ws-old",
    item_number: 1,
    mr_title: "Oldest without activity",
    created_at: "2026-05-10T12:00:00Z",
  };

  test.beforeEach(async ({ page }) => {
    await mockApi(page);
    await page.route("**/api/v1/events", async (route) => {
      await route.fulfill({
        status: 200,
        contentType: "text/event-stream",
        body: "",
      });
    });
    await page.route("**/api/v1/snapshot**", async (route) => {
      if (route.request().method() === "GET") {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({ workspaces: [wsNew, wsMid, wsOld] }),
        });
        return;
      }
      await route.fulfill({ status: 200 });
    });
  });

  test("filters workspaces by author and clears back to anyone", async ({ page }) => {
    await page.goto("/workspaces");
    const names = page.locator(".workspace-list-sidebar .ws-name");
    await expect(names).toHaveCount(3);
    const trigger = page.getByTitle("Filter workspaces", { exact: true });
    await trigger.click();
    await page.getByRole("button", { name: /^Author/ }).click();
    const authors = page.getByRole("dialog", { name: "Author" });
    await authors.getByRole("button", { name: "alice", exact: true }).click();
    await expect(names).toHaveText(["Newest created"]);
    await expect(trigger).toContainText("alice");
    await authors.getByRole("button", { name: "bob", exact: true }).click();
    await expect(names).toHaveText(["Most recently active"]);
    await expect(trigger).toContainText("bob");
    await page.getByRole("button", { name: "Reset filters" }).click();
    await expect(names).toHaveCount(3);
  });

  test("shift-click selects a row range instead of text and offers bulk deletion", async ({ page }) => {
    await page.goto("/workspaces");
    const sidebar = page.locator(".workspace-list-sidebar");
    const rows = sidebar.locator(".ws-row");
    await expect(rows).toHaveCount(3);

    await rows.filter({ hasText: "Newest created" }).click({ modifiers: ["Shift"] });
    await rows.filter({ hasText: "Most recently active" }).click({ modifiers: ["Shift"] });

    await expect(sidebar.locator(".ws-row.multi-selected .ws-name")).toHaveText([
      "Newest created",
      "Oldest without activity",
      "Most recently active",
    ]);
    expect(await page.evaluate(() => window.getSelection()?.toString() ?? "")).toBe("");
    await expect(page).toHaveURL(/\/workspaces$/);

    await rows.filter({ hasText: "Oldest without activity" }).click({ button: "right" });
    await expect(page.getByRole("menuitem", { name: "Delete 3 workspaces..." })).toBeVisible();
  });

  test("runs a quick action, stops sessions, and pulls across selected workspaces", async ({ page }) => {
    const requests: string[] = [];
    await page.route("**/api/v1/settings", async (route) => {
      if (route.request().method() !== "GET") {
        await route.fallback();
        return;
      }
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({
          ...mockSettings,
          quick_actions: [{ label: "Review", agent: "codex", prompt: "Review this change" }],
          launch_targets: [
            { key: "codex", label: "Codex", kind: "agent", source: "builtin", command: ["codex"], available: true },
          ],
        }),
      });
    });
    await page.route(/\/api\/v1\/workspaces\/ws-[a-z]+\/runtime(\/.*)?$/, async (route) => {
      const request = route.request();
      const path = new URL(request.url()).pathname;
      const workspaceId = path.split("/")[4]!;
      if (request.method() === "GET" && path.endsWith("/runtime")) {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({
            launch_targets: [],
            sessions: [
              {
                key: `${workspaceId}-agent`,
                kind: "agent",
                label: "Codex",
                target_key: "codex",
                workspace_id: workspaceId,
                status: "running",
                display_region: "workflow",
                created_at: "2026-05-12T12:00:00Z",
              },
            ],
          }),
        });
        return;
      }
      requests.push(`${request.method()} ${path}`);
      if (request.method() === "DELETE") {
        await route.fulfill({ status: 204 });
        return;
      }
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({
          session: { key: `${workspaceId}-review`, target_key: "codex" },
          initial_message: { state: "delivered", target_key: "codex", message_bytes: 18 },
        }),
      });
    });
    await page.goto("/workspaces");
    const rows = page.locator(".workspace-list-sidebar .ws-row");
    await expect(rows).toHaveCount(3);
    const selectAll = async () => {
      await rows.filter({ hasText: "Newest created" }).click({ modifiers: ["Shift"] });
      await rows.filter({ hasText: "Most recently active" }).click({ modifiers: ["Shift"] });
      await rows.filter({ hasText: "Oldest without activity" }).click({ button: "right" });
    };

    await selectAll();
    await page.getByRole("menuitem", { name: /Review in 3 workspaces/ }).click();
    const runDialog = page.getByRole("dialog", { name: 'Run "Review" in 3 workspaces?' });
    await runDialog.getByRole("button", { name: "Run in 3 workspaces" }).click();
    await expect(page.getByText('Started "Review" in 3 workspaces.')).toBeVisible();
    expect(requests.toSorted()).toEqual([
      "POST /api/v1/workspaces/ws-mid/runtime/agent-handoffs",
      "POST /api/v1/workspaces/ws-new/runtime/agent-handoffs",
      "POST /api/v1/workspaces/ws-old/runtime/agent-handoffs",
    ]);

    requests.length = 0;
    await selectAll();
    await page.getByRole("menuitem", { name: "Stop sessions in 3 workspaces..." }).click();
    const stopDialog = page.getByRole("dialog", { name: "Stop sessions in 3 workspaces?" });
    await stopDialog.getByRole("button", { name: "Stop sessions in 3 workspaces" }).click();
    await expect(page.getByText("Stopped 3 sessions in 3 workspaces.")).toBeVisible();
    expect(requests.toSorted()).toEqual([
      "DELETE /api/v1/workspaces/ws-mid/runtime/sessions/ws-mid-agent",
      "DELETE /api/v1/workspaces/ws-new/runtime/sessions/ws-new-agent",
      "DELETE /api/v1/workspaces/ws-old/runtime/sessions/ws-old-agent",
    ]);
    await expect(rows).toHaveCount(3);

    await page.route(/\/api\/v1\/workspaces\/ws-[a-z]+\/pull$/, async (route) => {
      const workspaceId = new URL(route.request().url()).pathname.split("/")[4];
      if (workspaceId === "ws-mid") {
        await route.fulfill({
          status: 409,
          contentType: "application/problem+json",
          body: JSON.stringify({
            type: "about:blank",
            title: "Conflict",
            status: 409,
            code: "conflict",
            detail: "worktree branch is already in sync",
            details: { reason: "in_sync" },
          }),
        });
        return;
      }
      await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ id: workspaceId }) });
    });
    await selectAll();
    await page.getByRole("menuitem", { name: "Pull remote changes in 3 workspaces" }).click();
    await expect(page.getByText("Pulled 2 of 3 workspaces; 1 already up to date.")).toBeVisible();
  });

  test("offers creation and activity sorts and persists the choice across reloads", async ({ page }) => {
    await page.goto("/workspaces");

    const names = page.locator(".workspace-list-sidebar .ws-name");
    const headers = page.locator(".workspace-list-sidebar .sidebar-group-header");
    await expect(names).toHaveText(["Newest created", "Oldest without activity", "Most recently active"]);
    await expect(headers).toHaveCount(2);

    const sortTrigger = page.getByTitle("Filter workspaces");
    await sortTrigger.click();
    await page.locator(".kit-filter-dropdown__panel").getByRole("button", { name: "Created", exact: true }).click();

    await expect(names).toHaveText(["Newest created", "Most recently active", "Oldest without activity"]);
    await expect(headers).toHaveCount(0);
    // Without group headers each row carries its own repo context.
    await expect(page.locator(".workspace-list-sidebar .repo-context").first()).toContainText("acme/widgets");

    await sortTrigger.click();
    await page.locator(".kit-filter-dropdown__panel").getByRole("button", { name: "Activity", exact: true }).click();

    // ws-old has no tmux output and falls back to creation time.
    await expect(names).toHaveText(["Most recently active", "Newest created", "Oldest without activity"]);

    await page.reload();

    await expect(names).toHaveText(["Most recently active", "Newest created", "Oldest without activity"]);
    await expect(headers).toHaveCount(0);

    await sortTrigger.click();
    await page.locator(".kit-filter-dropdown__panel").getByRole("button", { name: "Org / repo", exact: true }).click();

    await expect(headers).toHaveCount(2);
    await expect(names).toHaveText(["Newest created", "Oldest without activity", "Most recently active"]);
  });

  test("pins workspaces from different projects above the list and remembers unpinning", async ({ page }, testInfo) => {
    await page.route("**/api/v1/snapshot**", async (route) => {
      await route.fulfill({
        json: {
          workspaces: [
            wsNew,
            {
              ...wsMid,
              repo_owner: "acme",
              repo_name: "web",
              repo: workspaceRepoRef("acme", "web"),
            },
            wsOld,
          ],
        },
      });
    });
    await page.goto("/workspaces");
    const sidebar = page.locator(".workspace-list-sidebar");
    const names = sidebar.locator(".ws-name");
    await sidebar.locator(".ws-row").filter({ hasText: "Most recently active" }).click({ button: "right" });
    await page.getByRole("menuitem", { name: "Pin workspace", exact: true }).click();
    await sidebar.locator(".ws-row").filter({ hasText: "Oldest without activity" }).click({ button: "right" });
    await page.getByRole("menuitem", { name: "Pin workspace", exact: true }).click();

    await expect(names).toHaveText(["Most recently active", "Oldest without activity", "Newest created"]);
    const pinned = sidebar
      .locator(".sidebar-list-group")
      .filter({ has: page.getByRole("button", { name: "Pinned 2" }) });
    await expect(pinned.locator(".repo-context-name")).toHaveText(["acme/web", "acme/widgets"]);
    await expect(pinned).toBeInViewport();
    await sidebar.screenshot({ path: testInfo.outputPath("pinned-workspaces.png") });

    await page.reload();
    await expect(names).toHaveText(["Most recently active", "Oldest without activity", "Newest created"]);
    await sidebar.locator(".ws-row").filter({ hasText: "Most recently active" }).click({ button: "right" });
    await page.getByRole("menuitem", { name: "Unpin workspace", exact: true }).click();
    await sidebar.locator(".ws-row").filter({ hasText: "Oldest without activity" }).click({ button: "right" });
    await page.getByRole("menuitem", { name: "Unpin workspace", exact: true }).click();
    await page.reload();
    await expect(names).toHaveText(["Newest created", "Oldest without activity", "Most recently active"]);
    await expect(sidebar.getByRole("button", { name: /^Pinned/ })).toHaveCount(0);
  });

  test("toggles visibility options and persists provider-aware labels", async ({ page }) => {
    const wsGithub = {
      ...testWorkspace,
      id: "ws-github-provider",
      item_number: 10,
      mr_title: "GitHub provider workspace",
      mr_additions: 8,
      mr_deletions: 3,
    };
    const wsGitea = {
      ...testWorkspace,
      id: "ws-gitea-provider",
      repo: workspaceRepoRef("acme", "widgets", "github.com", "gitea"),
      item_number: 11,
      mr_title: "Gitea provider workspace",
      mr_additions: 5,
      mr_deletions: 1,
    };
    const wsForge = {
      ...testWorkspace,
      id: "ws-kenn-forge",
      repo_owner: "kenn-io",
      repo_name: "kenn-forge",
      repo: workspaceRepoRef("kenn-io", "kenn-forge"),
      item_number: 12,
      mr_title: "Kenn Forge workspace",
      mr_additions: 13,
      mr_deletions: 2,
    };

    await page.route("**/api/v1/snapshot**", async (route) => {
      if (route.request().method() === "GET") {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({ workspaces: [wsGithub, wsGitea, wsForge] }),
        });
        return;
      }
      await route.fulfill({ status: 200 });
    });

    await page.goto("/workspaces");

    const groupLabels = page.locator(".workspace-list-sidebar .sidebar-group-header__name");
    await expect(groupLabels).toHaveText([
      "github/github.com/acme/widgets",
      "gitea/github.com/acme/widgets",
      "kenn-io/kenn-forge",
    ]);
    await expect(page.locator(".workspace-list-sidebar .workspace-diff-stats")).toHaveCount(3);

    const viewTrigger = page.getByTitle("Filter workspaces");
    await viewTrigger.click();
    await page.locator(".kit-filter-dropdown__panel").getByRole("button", { name: "Hide org name" }).click();

    await expect(groupLabels).toHaveText([
      "github/github.com/acme/widgets",
      "gitea/github.com/acme/widgets",
      "kenn-forge",
    ]);

    await page.locator(".kit-filter-dropdown__panel").getByRole("button", { name: "Show PR diff stats" }).click();
    await expect(page.locator(".workspace-list-sidebar .workspace-diff-stats")).toHaveCount(0);

    await page.reload();

    await expect(groupLabels).toHaveText([
      "github/github.com/acme/widgets",
      "gitea/github.com/acme/widgets",
      "kenn-forge",
    ]);
    await expect(page.locator(".workspace-list-sidebar .workspace-diff-stats")).toHaveCount(0);
  });

  test("filter trigger hugs the collapse toggle and the dropdown opens end-aligned", async ({ page }) => {
    await page.goto("/workspaces");

    const trigger = page.getByTitle("Filter workspaces");
    const toggle = page.getByRole("button", { name: "Collapse Workspaces sidebar" });
    await expect(trigger).toBeVisible();
    await expect(toggle).toBeVisible();

    const triggerBox = await trigger.boundingBox();
    const toggleBox = await toggle.boundingBox();
    expect(triggerBox).not.toBeNull();
    expect(toggleBox).not.toBeNull();

    // Regression: two competing auto margins (sort wrapper + toggle
    // push class) once split the header's free space and stranded
    // the trigger mid-header. The trigger must sit directly beside
    // the toggle at the right edge.
    const gap = toggleBox!.x - (triggerBox!.x + triggerBox!.width);
    expect(gap).toBeGreaterThanOrEqual(0);
    expect(gap).toBeLessThanOrEqual(12);

    await trigger.click();
    const dropdown = page.locator(".kit-filter-dropdown__panel");
    await expect(dropdown).toBeVisible();
    const dropdownBox = await dropdown.boundingBox();
    expect(dropdownBox).not.toBeNull();

    // The filter menu is end-aligned so it stays inside the
    // rail while the trigger remains beside the collapse toggle.
    expect(Math.abs(dropdownBox!.x + dropdownBox!.width - (triggerBox!.x + triggerBox!.width))).toBeLessThanOrEqual(
      1.5,
    );
  });
});

// -------------------------------------------------------
// Group 3.5: Delayed-response navigation (no flash, no
// stale-action targets)
// -------------------------------------------------------

test.describe("delayed-response navigation", () => {
  test.beforeEach(async ({ page }) => {
    await page.addInitScript(clearWorkspaceSidebarTabStorage);
    await page.addInitScript(() => {
      localStorage.removeItem("kenn-forge-workspace-sidebar-open");
      localStorage.removeItem("kenn-forge-workspace-sidebar-width");
    });
  });

  test("switching workspaces shows the loading state until the new load resolves", async ({ page }) => {
    // Workspace A loads instantly. Workspace B's GET is held back
    // so the UI is forced into the transition window. Liveness
    // rendering replaces A's view with the loading state there —
    // a stale header with disabled (or worse, live) actions must
    // never linger while the route already points at B.
    const wsA = {
      ...testWorkspace,
      id: "ws-aaa",
      item_number: 1,
      mr_title: "A title",
    };
    const wsB = {
      ...testWorkspace,
      id: "ws-bbb",
      item_number: 2,
      mr_title: "B title",
    };

    await mockApi(page);
    await page.route("**/api/v1/events", async (route) => {
      await route.fulfill({
        status: 200,
        contentType: "text/event-stream",
        body: "",
      });
    });
    await page.route("**/api/v1/snapshot**", async (route) => {
      if (route.request().method() === "GET") {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({ workspaces: [wsA, wsB] }),
        });
        return;
      }
      await route.fulfill({ status: 200 });
    });

    // wsA — instant.
    await page.route(`**/api/v1/workspaces/${wsA.id}`, async (route) => {
      if (route.request().method() === "GET") {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify(wsA),
        });
        return;
      }
      await route.fulfill({ status: 204 });
    });
    await page.route(
      (url) => url.pathname === `/api/v1/workspaces/${wsA.id}/runtime`,
      async (route) => {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({
            launch_targets: [],
            sessions: [],
          }),
        });
      },
    );

    // wsB — delayed. Resolved manually below so the test can
    // observe the in-place transition.
    let releaseB: () => void = () => {};
    const bDelay = new Promise<void>((resolve) => {
      releaseB = resolve;
    });
    await page.route(`**/api/v1/workspaces/${wsB.id}`, async (route) => {
      if (route.request().method() === "GET") {
        await bDelay;
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify(wsB),
        });
        return;
      }
      await route.fulfill({ status: 204 });
    });
    await page.route(
      (url) => url.pathname === `/api/v1/workspaces/${wsB.id}/runtime`,
      async (route) => {
        await bDelay;
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({
            launch_targets: [],
            sessions: [],
          }),
        });
      },
    );

    await page.goto(`/terminal/${wsA.id}`);

    // Confirm wsA is visible (its title sits in the header bar).
    await expect(page.locator(".terminal-main .header-name")).toContainText(wsA.mr_title);

    // Click row B from the sidebar.
    await page
      .locator(".workspace-list-sidebar .ws-row", {
        hasText: `#${wsB.item_number}`,
      })
      .click();

    // URL has switched to B, but B's data hasn't arrived yet — the
    // loading state owns the window. A's header (and its actions,
    // which could otherwise misfire at B's id) must be gone.
    await expect(page).toHaveURL(new RegExp(`/terminal/${wsB.id}$`));
    await expect(page.locator(".terminal-main .state-message")).toContainText("Setting up workspace...");
    await expect(page.locator(".terminal-main .header-name")).toHaveCount(0);
    await expect(page.locator(".terminal-main .header-btn.danger")).toHaveCount(0);

    // Release B's response — the UI resolves to wsB with live actions.
    releaseB();
    await expect(page.locator(".terminal-main .header-name")).toContainText(wsB.mr_title);
    await expect(page.locator(".terminal-main .header-btn.danger")).toBeEnabled();
  });

  test("terminal panel closes when navigating to a different workspace", async ({ page }) => {
    // Regression: keeping the bottom terminal open across a workspace
    // change kept the previous workspace's shell TerminalPane
    // mounted with its WebSocket pointing at workspace A. The
    // user could see workspace B but type into A's shell.
    const wsA = {
      ...testWorkspace,
      id: "ws-aaa",
      item_number: 1,
      mr_title: "A title",
    };
    const wsB = {
      ...testWorkspace,
      id: "ws-bbb",
      item_number: 2,
      mr_title: "B title",
    };
    const shellSession = (wsId: string) => ({
      key: `${wsId}:plain_shell`,
      workspace_id: wsId,
      target_key: "plain_shell",
      label: "Plain shell",
      kind: "plain_shell",
      status: "running" as const,
      created_at: "2026-04-10T12:00:00Z",
    });

    await mockApi(page);
    await page.route("**/api/v1/events", async (route) => {
      await route.fulfill({
        status: 200,
        contentType: "text/event-stream",
        body: "",
      });
    });
    await page.route("**/api/v1/snapshot**", async (route) => {
      if (route.request().method() === "GET") {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({ workspaces: [wsA, wsB] }),
        });
        return;
      }
      await route.fulfill({ status: 200 });
    });
    for (const ws of [wsA, wsB]) {
      await page.route(`**/api/v1/workspaces/${ws.id}`, async (route) => {
        if (route.request().method() === "GET") {
          await route.fulfill({
            status: 200,
            contentType: "application/json",
            body: JSON.stringify(ws),
          });
          return;
        }
        await route.fulfill({ status: 204 });
      });
      await page.route(
        (url) => url.pathname === `/api/v1/workspaces/${ws.id}/runtime`,
        async (route) => {
          await route.fulfill({
            status: 200,
            contentType: "application/json",
            body: JSON.stringify({
              ...workspaceRuntime,
              sessions: [shellSession(ws.id)],
            }),
          });
        },
      );
    }

    await page.goto(`/terminal/${wsA.id}`);
    // Open the terminal panel for A.
    await page.getByRole("button", { name: "Open terminal panel" }).click();
    await expect(page.locator(".terminal-panel.open .terminal-container")).toBeVisible();

    // Navigate to B by clicking its row.
    await page
      .locator(".workspace-list-sidebar .ws-row", {
        hasText: `#${wsB.item_number}`,
      })
      .click();
    await expect(page).toHaveURL(new RegExp(`/terminal/${wsB.id}$`));

    // The panel must close so the previous workspace's shell
    // pane unmounts and its WebSocket tears down. Otherwise
    // keystrokes from B's session would be routed to A's shell.
    await expect(page.locator(".terminal-panel.open .terminal-container")).toHaveCount(0);
  });

  test("previous workspace's runtime sessions are not visible while B's runtime is loading", async ({ page }) => {
    // Regression: after the workspace fetch resolved, runtime
    // still held the previous workspace's payload until its own
    // fetch completed. The workspace stage briefly rendered A's
    // session tabs (and launch targets) inside B's view, with
    // actionsBlocked already false.
    const wsA = {
      ...testWorkspace,
      id: "ws-aaa",
      item_number: 1,
      mr_title: "A title",
    };
    const wsB = {
      ...testWorkspace,
      id: "ws-bbb",
      item_number: 2,
      mr_title: "B title",
    };
    const sessionA = {
      key: "ws-aaa:helper",
      workspace_id: "ws-aaa",
      target_key: "helper",
      label: "Helper A",
      kind: "agent" as const,
      status: "running" as const,
      created_at: "2026-04-10T12:00:00Z",
    };

    await mockApi(page);
    await page.route("**/api/v1/events", async (route) => {
      await route.fulfill({
        status: 200,
        contentType: "text/event-stream",
        body: "",
      });
    });
    await page.route("**/api/v1/snapshot**", async (route) => {
      if (route.request().method() === "GET") {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({ workspaces: [wsA, wsB] }),
        });
        return;
      }
      await route.fulfill({ status: 200 });
    });
    // wsA: instant.
    await page.route(`**/api/v1/workspaces/${wsA.id}`, async (route) => {
      if (route.request().method() === "GET") {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify(wsA),
        });
        return;
      }
      await route.fulfill({ status: 204 });
    });
    await page.route(
      (url) => url.pathname === `/api/v1/workspaces/${wsA.id}/runtime`,
      async (route) => {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({
            ...workspaceRuntime,
            sessions: [sessionA],
          }),
        });
      },
    );
    // wsB: workspace GET is fast, runtime GET is held.
    await page.route(`**/api/v1/workspaces/${wsB.id}`, async (route) => {
      if (route.request().method() === "GET") {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify(wsB),
        });
        return;
      }
      await route.fulfill({ status: 204 });
    });
    let releaseBRuntime: () => void = () => {};
    const bRuntimeDelay = new Promise<void>((resolve) => {
      releaseBRuntime = resolve;
    });
    await page.route(
      (url) => url.pathname === `/api/v1/workspaces/${wsB.id}/runtime`,
      async (route) => {
        await bRuntimeDelay;
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify(workspaceRuntime),
        });
      },
    );

    await page.goto(`/terminal/${wsA.id}`);
    // A's session tab should be visible.
    await expect(page.getByRole("tab", { name: sessionA.label, exact: true })).toBeVisible();

    await page
      .locator(".workspace-list-sidebar .ws-row", {
        hasText: `#${wsB.item_number}`,
      })
      .click();

    // B's own base terminal remains available while its runtime request
    // is held, without exposing A's session tabs or panes.
    await expect(page.locator(".terminal-main .header-name")).toContainText(wsB.mr_title);
    await expect(page.getByRole("tab", { name: "Workspace", exact: true })).toHaveAttribute("aria-selected", "true");
    await expect(page.getByRole("tab", { name: sessionA.label, exact: true })).toHaveCount(0);
    await expect(page.locator(`.workspace-stage [data-pane-key="session:${sessionA.key}"]`)).toHaveCount(0);

    const runtimeResponse = page.waitForResponse(
      (response) => new URL(response.url()).pathname === `/api/v1/workspaces/${wsB.id}/runtime`,
    );
    releaseBRuntime();
    await runtimeResponse;

    // B stays usable after discovery resolves without resurrecting A.
    await expect(page.getByRole("tab", { name: "Workspace", exact: true })).toHaveAttribute("aria-selected", "true");
    await expect(page.getByRole("tab", { name: sessionA.label, exact: true })).toHaveCount(0);
    await expect(page.locator(".workspace-stage .state-message")).toHaveCount(0);
  });

  test("an in-flight retry does not leave the next workspace's controls stuck", async ({ page }) => {
    // Regression: retryingSetup is only cleared in its finally block
    // when the workspace is still current. Navigating away while a
    // retry is in flight skipped that cleanup, leaving the flag stuck
    // true and disabling the next workspace's Retry control.
    const wsA = {
      ...testWorkspace,
      id: "ws-aaa",
      item_number: 1,
      mr_title: "A title",
      status: "error",
      error_message: "setup failed A",
    };
    const wsB = {
      ...testWorkspace,
      id: "ws-bbb",
      item_number: 2,
      mr_title: "B title",
      status: "error",
      error_message: "setup failed B",
    };

    await mockApi(page);
    await page.route("**/api/v1/events", async (route) => {
      await route.fulfill({
        status: 200,
        contentType: "text/event-stream",
        body: "",
      });
    });
    await page.route("**/api/v1/snapshot**", async (route) => {
      if (route.request().method() === "GET") {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({ workspaces: [wsA, wsB] }),
        });
        return;
      }
      await route.fulfill({ status: 200 });
    });
    for (const ws of [wsA, wsB]) {
      await page.route(`**/api/v1/workspaces/${ws.id}`, async (route) => {
        if (route.request().method() === "GET") {
          await route.fulfill({
            status: 200,
            contentType: "application/json",
            body: JSON.stringify(ws),
          });
          return;
        }
        await route.fulfill({ status: 204 });
      });
      await page.route(
        (url) => url.pathname === `/api/v1/workspaces/${ws.id}/runtime`,
        async (route) => {
          await route.fulfill({
            status: 200,
            contentType: "application/json",
            body: JSON.stringify({ launch_targets: [], sessions: [] }),
          });
        },
      );
    }
    // A's retry never resolves so retryingSetup stays true across the
    // navigation to B.
    await page.route(`**/api/v1/workspaces/${wsA.id}/retry`, async () => {
      await new Promise(() => {});
    });

    await page.goto(`/terminal/${wsA.id}`);

    const errorA = page.locator(".terminal-main .state-message.error");
    await expect(errorA).toContainText("setup failed A");
    const retryA = errorA.getByRole("button", { name: "Retry" });
    await expect(retryA).toBeEnabled();
    await retryA.click();
    // The in-flight retry disables A's own Retry control.
    await expect(retryA).toBeDisabled();

    // Switch to workspace B while A's retry is still in flight.
    await page
      .locator(".workspace-list-sidebar .ws-row", {
        hasText: `#${wsB.item_number}`,
      })
      .click();
    await expect(page).toHaveURL(new RegExp(`/terminal/${wsB.id}$`));

    const errorB = page.locator(".terminal-main .state-message.error");
    await expect(errorB).toContainText("setup failed B");
    // B's Retry control must not inherit A's stale in-flight state.
    await expect(errorB.getByRole("button", { name: "Retry" })).toBeEnabled();
  });

  test("right sidebar diff keeps the rendered workspace's host during a cross-host switch", async ({ page }) => {
    // Regression: during the in-place transition the previous workspace
    // stays rendered while the route's host key already points at the
    // new workspace. The right sidebar combined the old workspace id
    // with the new host key, so the diff panel could fetch the local
    // workspace's id from the wrong fleet host.
    const localWorkspace = {
      ...testWorkspace,
      id: "ws-local",
      item_number: 1,
      mr_title: "Local A",
    };
    const memberWorkspace = {
      ...testWorkspace,
      id: "ws-member",
      item_number: 2,
      mr_title: "Member B",
      worktree_path: "/data/member/worktrees/ws-member",
      fleet_host_key: "member",
      fleet_host_name: "member",
    };

    const fleetMemberRequests: string[] = [];
    page.on("request", (request) => {
      const path = new URL(request.url()).pathname;
      if (path.startsWith("/api/v1/fleet/hosts/member/")) {
        fleetMemberRequests.push(path);
      }
    });

    await mockApi(page);
    await page.route("**/api/v1/events", async (route) => {
      await route.fulfill({
        status: 200,
        contentType: "text/event-stream",
        body: "",
      });
    });
    await page.route(
      (url) => url.pathname === "/api/v1/snapshot",
      async (route) => {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({
            hosts: [
              {
                configKey: "hub",
                diagnostics: [],
                id: "hub",
                kind: "self",
                name: "hub",
                operationAvailability: {},
                platform: "linux",
                preferredTransport: "local",
                reachable: true,
                tmuxSessions: [],
              },
              {
                configKey: "member",
                diagnostics: [],
                id: "member",
                kind: "remote",
                name: "member",
                operationAvailability: {
                  workspaceRead: { available: true },
                  terminalAttach: { available: true },
                },
                platform: "linux",
                preferredTransport: "http",
                reachable: true,
                tmuxSessions: [],
              },
            ],
            workspaces: [localWorkspace, memberWorkspace],
          }),
        });
      },
    );
    // Local workspace A — instant.
    await page.route(`**/api/v1/workspaces/${localWorkspace.id}`, async (route) => {
      if (route.request().method() === "GET") {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify(localWorkspace),
        });
        return;
      }
      await route.fulfill({ status: 204 });
    });
    await page.route(
      (url) => url.pathname === `/api/v1/workspaces/${localWorkspace.id}/runtime`,
      async (route) => {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({ launch_targets: [], sessions: [] }),
        });
      },
    );
    for (const suffix of ["files", "diff"]) {
      await page.route(`**/api/v1/workspaces/${localWorkspace.id}/${suffix}*`, async (route) => {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({ stale: false, whitespace_only_count: 0, files: [] }),
        });
      });
    }

    // Member workspace B detail is held so the transition window stays
    // open: the URL points at B while A is still rendered.
    let releaseB: () => void = () => {};
    const bDelay = new Promise<void>((resolve) => {
      releaseB = resolve;
    });
    await page.route(
      (url) => url.pathname === `/api/v1/fleet/hosts/member/workspaces/${memberWorkspace.id}`,
      async (route) => {
        await bDelay;
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify(memberWorkspace),
        });
      },
    );
    await page.route(
      (url) => url.pathname === `/api/v1/fleet/hosts/member/workspaces/${memberWorkspace.id}/runtime`,
      async (route) => {
        await bDelay;
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({ launch_targets: [], sessions: [] }),
        });
      },
    );

    await page.goto(`/terminal/${localWorkspace.id}`);
    await expect(page.locator(".terminal-main .header-name")).toContainText("Local A");

    // Open the diff tab so the right sidebar's diff panel is active and
    // confirm it fetches the local workspace from the local host.
    const localFilesRequest = page.waitForRequest(
      (request) => new URL(request.url()).pathname === `/api/v1/workspaces/${localWorkspace.id}/files`,
    );
    await page.locator(".panel-toggle-btn", { hasText: "Diff" }).click();
    await localFilesRequest;

    // Switch to the member-hosted workspace; its detail is held, so the
    // route host is "member" while B's data hasn't arrived.
    const bDetailRequest = page.waitForRequest(
      (request) => new URL(request.url()).pathname === `/api/v1/fleet/hosts/member/workspaces/${memberWorkspace.id}`,
    );
    await page.locator(".workspace-list-sidebar .ws-row", { hasText: "Member B" }).click();
    await expect(page).toHaveURL(new RegExp(`/terminal/fleet/member/${memberWorkspace.id}$`));
    // Liveness rendering unmounts A's view (including its diff sidebar)
    // for the loading state while B's detail is held, so nothing can
    // combine A's id with the member host during the window.
    await expect(page.locator(".terminal-main .state-message")).toContainText("Setting up workspace...");
    await bDetailRequest;

    // The only member-host calls may be B's own detail/runtime. The
    // diff panel must not have fetched the local workspace's id from
    // the member host.
    await expect
      .poll(() => fleetMemberRequests.filter((path) => path.includes(`/workspaces/${localWorkspace.id}`)))
      .toEqual([]);

    releaseB();
    await expect(page.locator(".terminal-main .header-name")).toContainText("Member B");
  });
});

// -------------------------------------------------------
// Group 4: Issue Workspace Sidebar
// -------------------------------------------------------

test.describe("issue workspace sidebar", () => {
  test.beforeEach(async ({ page }) => {
    await page.addInitScript(clearWorkspaceSidebarTabStorage);
    await page.addInitScript(() => {
      localStorage.removeItem("kenn-forge-workspace-sidebar-open");
      localStorage.removeItem("kenn-forge-workspace-sidebar-width");
    });
  });

  test("issue workspaces offer PR search without an empty PR tab", async ({ page }) => {
    await setupTerminalMocks(page, {
      workspace: testIssueWorkspace,
    });
    await page.goto("/terminal/ws-issue-7");

    await expect(page.locator(".panel-toggle-btn", { hasText: "Issue" })).toBeVisible();
    await expect(page.locator(".panel-toggle-btn", { hasText: "PR" })).toHaveCount(0);
    await expect(page.getByRole("button", { name: "Search PRs and issues" })).toBeVisible();
    await expect(page.locator(".panel-toggle-btn", { hasText: "Reviews" })).toHaveCount(0);
  });

  test("manual refresh rechecks issue workspace PR association", async ({ page }) => {
    let refreshRequests = 0;

    await setupTerminalMocks(page, {
      workspace: testIssueWorkspace,
    });
    await page.route("**/api/v1/workspaces/ws-issue-7/refresh", async (route) => {
      refreshRequests += 1;
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify(testIssueWorkspaceWithAssociatedPR),
      });
    });
    await page.goto("/terminal/ws-issue-7");

    await expect(page.locator(".panel-toggle-btn", { hasText: "Issue" })).toBeVisible();
    await expect(page.locator(".panel-toggle-btn", { hasText: "PR" })).toHaveCount(0);
    await expect(page.getByRole("button", { name: "Search PRs and issues" })).toBeVisible();

    const refreshButton = page.getByRole("button", { name: "Refresh workspace details" });
    await expect(refreshButton).toHaveAttribute("aria-label", "Refresh workspace details");
    await refreshButton.click();

    await expect.poll(() => refreshRequests).toBe(1);
    await expect(page.locator(".panel-toggle-btn", { hasText: "PR" })).toBeVisible();
  });

  test("issue toggle opens issue detail for issue-backed workspaces", async ({ page }) => {
    await setupTerminalMocks(page, {
      workspace: testIssueWorkspace,
    });
    await page.goto("/terminal/ws-issue-7");

    await page.locator(".panel-toggle-btn", { hasText: "Issue" }).click();

    await expect(page.locator(".right-sidebar")).toBeVisible();
    await expect(page.locator(".right-sidebar .detail-title")).toContainText("Theme toggle does not stick");
  });

  test("issue toggle includes workspace platform_host in detail requests", async ({ page }) => {
    const mirroredWorkspace = {
      ...testIssueWorkspace,
      platform_host: "example.com",
      repo: workspaceRepoRef("acme", "widgets", "example.com"),
    };
    const seenHosts: string[] = [];
    const mirroredIssueDetail = {
      issue: {
        ID: 2,
        RepoID: 2,
        GitHubID: 202,
        Number: 7,
        URL: "https://example.com/acme/widgets/issues/7",
        Title: "Mirror host issue",
        Author: "marius",
        State: "open",
        Body: "",
        CommentCount: 1,
        LabelsJSON: "[]",
        CreatedAt: "2026-03-28T14:00:00Z",
        UpdatedAt: "2026-03-30T14:00:00Z",
        LastActivityAt: "2026-03-30T14:00:00Z",
        ClosedAt: null,
        Starred: false,
      },
      events: [],
      platform_host: "example.com",
      repo: workspaceRepoRef("acme", "widgets", "example.com"),
      repo_owner: "acme",
      repo_name: "widgets",
      detail_loaded: true,
      detail_fetched_at: "2026-03-30T14:00:00Z",
    };

    await setupTerminalMocks(page, {
      workspace: mirroredWorkspace,
    });

    await page.route("**/api/v1/host/example.com/issues/github/acme/widgets/7", async (route) => {
      seenHosts.push("example.com");
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify(mirroredIssueDetail),
      });
    });
    await page.route("**/api/v1/host/example.com/issues/github/acme/widgets/7/sync", async (route) => {
      seenHosts.push("example.com");
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify(mirroredIssueDetail),
      });
    });

    await page.goto("/terminal/ws-issue-7");
    await page.locator(".panel-toggle-btn", { hasText: "Issue" }).click();

    await expect(page.locator(".right-sidebar .detail-title")).toContainText("Mirror host issue");
    await expect.poll(() => seenHosts).toEqual(["example.com"]);
  });

  test("issue workspace with associated PR shows Issue and PR tabs but no Reviews", async ({ page }) => {
    await setupTerminalMocks(page, {
      workspace: testIssueWorkspaceWithAssociatedPR,
    });
    await page.goto("/terminal/ws-issue-7");

    await expect(page.locator(".panel-toggle-btn", { hasText: "Issue" })).toBeVisible();
    await expect(page.locator(".panel-toggle-btn", { hasText: "PR" })).toBeVisible();
    await expect(page.locator(".panel-toggle-btn", { hasText: "Reviews" })).toHaveCount(0);
  });

  test("issue workspace PR tab hides workspace create and open actions", async ({ page }) => {
    await setupTerminalMocks(page, {
      workspace: testIssueWorkspaceWithAssociatedPR,
    });
    await page.goto("/terminal/ws-issue-7");

    await page.locator(".panel-toggle-btn", { hasText: "PR" }).click();

    await expect(page.locator(".right-sidebar .detail-title")).toContainText("Add browser regression coverage");
    await expect(
      page.locator(".right-sidebar").getByRole("button", {
        name: /^(Create|Open) Workspace/,
      }),
    ).toHaveCount(0);
  });

  test("issue workspace gains a linked PR after workspace_status refetch and keeps the selected tab", async ({
    page,
  }) => {
    let currentWorkspace: WorkspaceFixture = {
      ...testIssueWorkspace,
      associated_pr_number: null,
    };

    await page.addInitScript(() => {
      localStorage.setItem("kenn-forge-workspace-sidebar-open", "true");
      localStorage.setItem("kenn-forge-workspace-sidebar-tab:ws-issue-7", "issue");

      const instances: Array<{
        listeners: Map<string, Set<(event: MessageEvent) => void>>;
      }> = [];

      class FakeEventSource {
        listeners = new Map<string, Set<(event: MessageEvent) => void>>();

        constructor() {
          instances.push(this);
        }

        addEventListener(type: string, callback: (event: MessageEvent) => void): void {
          const bucket = this.listeners.get(type) ?? new Set();
          bucket.add(callback);
          this.listeners.set(type, bucket);
        }

        close(): void {}
      }

      (window as typeof window & { EventSource: typeof EventSource }).EventSource =
        FakeEventSource as unknown as typeof EventSource;
      (
        window as typeof window & {
          __emitWorkspaceStatus: (payload: { id: string }) => void;
        }
      ).__emitWorkspaceStatus = (payload) => {
        const event = new MessageEvent("workspace_status", {
          data: JSON.stringify(payload),
        });
        for (const instance of instances) {
          const listeners = instance.listeners.get("workspace_status") ?? new Set();
          for (const listener of listeners) {
            listener(event);
          }
        }
      };
    });

    await mockApi(page);
    await page.route("**/api/v1/snapshot**", async (route) => {
      if (route.request().method() !== "GET") {
        await route.fulfill({ status: 200 });
        return;
      }
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({ workspaces: [currentWorkspace] }),
      });
    });
    await page.route("**/api/v1/workspaces/ws-issue-7", async (route) => {
      if (route.request().method() !== "GET") {
        await route.fulfill({ status: 204 });
        return;
      }
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify(currentWorkspace),
      });
    });

    await page.goto("/terminal/ws-issue-7");

    await expect(page.locator(".panel-toggle-btn", { hasText: "PR" })).toHaveCount(0);

    currentWorkspace = testIssueWorkspaceWithAssociatedPR;
    await page.evaluate(() => {
      (
        window as typeof window & {
          __emitWorkspaceStatus: (payload: { id: string }) => void;
        }
      ).__emitWorkspaceStatus({ id: "ws-issue-7" });
    });

    const issueButton = page.locator(".panel-toggle-btn", { hasText: "Issue" });
    const prButton = page.locator(".panel-toggle-btn", { hasText: "PR" });
    await expect(prButton).toBeVisible();
    await expect(issueButton).toBeVisible();
    await expect(issueButton).toHaveClass(/active/);

    await prButton.click();
    await expect(prButton).toHaveClass(/active/);
    await expect(page.locator(".right-sidebar .detail-title")).toContainText("Add browser regression coverage");

    await page.evaluate(() => {
      (
        window as typeof window & {
          __emitWorkspaceStatus: (payload: { id: string }) => void;
        }
      ).__emitWorkspaceStatus({ id: "ws-issue-7" });
    });
    await expect(prButton).toHaveClass(/active/);
  });
});

// -------------------------------------------------------
// Group 5: Reviews Tab
// -------------------------------------------------------

test.describe("sidebar Reviews tab", () => {
  test.beforeEach(async ({ page }) => {
    await page.addInitScript(clearWorkspaceSidebarTabStorage);
    await page.addInitScript(() => {
      localStorage.removeItem("kenn-forge-workspace-sidebar-open");
      localStorage.removeItem("kenn-forge-workspace-sidebar-width");
    });
  });

  test("loads local reviews on display and explicit refresh, then stops when hidden", async ({ page }) => {
    await setupTerminalMocks(page);
    const reviewRequests: string[] = [];
    page.on("request", (request) => {
      const path = new URL(request.url()).pathname;
      if (path.startsWith("/api/roborev/") || path === "/api/v1/roborev/status") {
        reviewRequests.push(path);
      }
    });
    await page.clock.install();
    await page.goto("/terminal/ws-123");
    const reviewsTab = page.locator(".panel-toggle-btn", { hasText: "Reviews" });
    await expect(reviewsTab).toBeVisible();
    expect(reviewRequests).toEqual([]);

    await reviewsTab.click();
    await expect(page.locator(".right-sidebar .job-row")).toBeVisible();
    const refresh = page.getByRole("button", { name: "Refresh local reviews" });
    await expect(refresh).toBeEnabled();
    const requestsWhileOpen = reviewRequests.length;
    await page.clock.fastForward("01:00");
    expect(reviewRequests).toHaveLength(requestsWhileOpen);
    const jobsBeforeRefresh = reviewRequests.filter((path) => path.endsWith("/api/jobs")).length;
    await refresh.click();
    await expect
      .poll(() => reviewRequests.filter((path) => path.endsWith("/api/jobs")).length)
      .toBeGreaterThan(jobsBeforeRefresh);
    await expect(refresh).toBeEnabled();

    await reviewsTab.click();
    await expect(page.locator(".right-sidebar")).toBeHidden();
    const requestsWhileClosed = reviewRequests.length;
    await page.clock.fastForward("01:00");
    expect(reviewRequests).toHaveLength(requestsWhileClosed);

    await reviewsTab.click();
    await expect(page.locator(".right-sidebar .job-row")).toBeVisible();
    expect(reviewRequests.length).toBeGreaterThan(requestsWhileClosed);
  });

  test("Reviews tab preserves a daemon version that already starts with v", async ({ page }) => {
    await setupTerminalMocks(page, {
      roborevStatus: {
        ...roborevStatus,
        version: "v0.52.0",
      },
    });
    await page.goto("/terminal/ws-123");

    await page.locator(".panel-toggle-btn", { hasText: "Reviews" }).click();
    await expect(page.locator(".right-sidebar")).toBeVisible();

    await expect(page.locator('.right-sidebar .daemon-status [title="Daemon version"]')).toHaveText("v0.52.0");
  });

  for (const status of ["running", "done"]) {
    test(`shows the job prompt when a ${status} job has no review prompt`, async ({ page }) => {
      const prompt = "Review the new middleware for missing authentication checks.";
      const job = { ...roborevJobs.jobs[0]!, status, verdict: status === "running" ? "" : "pass", prompt };
      await setupTerminalMocks(page, { roborevJobs: { ...roborevJobs, jobs: [job] } });
      await page.route(
        (url) => url.pathname === "/api/roborev/api/review",
        (route) =>
          status === "running"
            ? route.fulfill({ status: 404, json: { error: "Review not found" } })
            : route.fulfill({ json: { ...roborevReview, prompt: "" } }),
      );
      await page.goto("/terminal/ws-123");
      await page.locator(".panel-toggle-btn", { hasText: "Reviews" }).click();
      await page.locator(".right-sidebar .job-row").click();
      const drawer = page.locator(".review-drawer");
      await drawer.getByRole("button", { name: "Prompt", exact: true }).click();
      await expect(drawer.getByText(prompt)).toBeVisible();
    });
  }

  for (const { outcome, filter } of [
    { outcome: "done", filter: "" },
    { outcome: "failed", filter: "" },
    { outcome: "done", filter: "Running" },
  ]) {
    const view = filter ? ` under the ${filter} filter` : "";
    test(`updates a watched review when the running job is ${outcome}${view}, then stops listening`, async ({
      page,
    }) => {
      const running = { ...roborevJobs.jobs[0]!, status: "running", verdict: "" };
      let finished = false;
      await setupTerminalMocks(page);
      await page.route(
        (url) => url.pathname === "/api/roborev/api/jobs",
        (route) => {
          const job = finished ? { ...running, status: outcome, verdict: "" } : running;
          const status = new URL(route.request().url()).searchParams.get("status");
          return route.fulfill({ json: { ...roborevJobs, jobs: !status || status === job.status ? [job] : [] } });
        },
      );
      await page.route(
        (url) => url.pathname === "/api/roborev/api/review",
        (route) =>
          finished && outcome === "done"
            ? route.fulfill({ json: roborevReview })
            : route.fulfill({ status: 404, json: { error: "Review not found" } }),
      );
      await page.route("**/api/roborev/api/status", (route) =>
        route.fulfill({ json: { ...roborevStatus, active_workers: finished ? 0 : 1 } }),
      );
      let streams = 0;
      let finish: () => void = () => {};
      const release = new Promise<void>((resolve) => (finish = resolve));
      await page.route("**/api/roborev/api/stream/events", async (route) => {
        streams += 1;
        await release;
        finished = true;
        await route.fulfill({
          contentType: "application/x-ndjson",
          body: `${JSON.stringify({ type: `review.${outcome === "done" ? "completed" : "failed"}`, ts: "2026-04-10T12:01:00Z", job_id: 1, repo: "/tmp/widgets", repo_name: "widgets", sha: "abc12345" })}\n`,
        });
      });
      await page.clock.install();
      await page.goto("/terminal/ws-123");
      await page.locator(".panel-toggle-btn", { hasText: "Reviews" }).click();
      if (filter) {
        await page.getByTitle("Filter reviews by status").click();
        await page.getByRole("button", { name: filter, exact: true }).click();
      }
      await page.locator(".right-sidebar .job-row").click();
      const drawer = page.locator(".review-drawer");
      await expect(drawer.getByText("Review in progress...")).toBeVisible();
      await expect(page.getByTitle("Active / max workers")).toHaveText(`Workers 1/${roborevStatus.max_workers}`);

      finish();

      await expect(drawer.getByText("Review in progress...")).toHaveCount(0);
      await expect(
        drawer.getByText(outcome === "done" ? roborevReview.output : "No review output available."),
      ).toBeVisible();
      await expect(page.getByTitle("Active / max workers")).toHaveText(`Workers 0/${roborevStatus.max_workers}`);
      await expect(page.locator(".right-sidebar .job-row")).toHaveCount(filter ? 0 : 1);
      await page.clock.fastForward("01:00");
      expect(streams).toBe(1);
    });
  }

  test("updates a watched panel member that reruns under a finished panel", async ({ page }) => {
    const parent = {
      ...roborevJobs.jobs[0]!,
      panel_run_uuid: "run-1",
      panel_role: "synthesis",
      panel_summary: { members_total: 1, members_terminal: 0 },
    };
    const member = { ...roborevJobs.jobs[0]!, id: 2, panel_run_uuid: "run-1", panel_role: "member" };
    let status = "running";
    await setupTerminalMocks(page);
    await page.route(
      (url) => url.pathname === "/api/roborev/api/jobs",
      (route) => {
        const jobs = new URL(route.request().url()).searchParams.has("panel_run") ? [{ ...member, status }] : [parent];
        return route.fulfill({ json: { ...roborevJobs, jobs } });
      },
    );
    await page.route(
      (url) => url.pathname === "/api/roborev/api/review",
      (route) =>
        status === "done"
          ? route.fulfill({ json: roborevReview })
          : route.fulfill({ status: 404, json: { error: "Review not found" } }),
    );
    let finish: () => void = () => {};
    const release = new Promise<void>((resolve) => (finish = resolve));
    await page.route("**/api/roborev/api/stream/events", async (route) => {
      await release;
      status = "done";
      await route.fulfill({
        contentType: "application/x-ndjson",
        body: `${JSON.stringify({ type: "review.completed", ts: "2026-04-10T12:01:00Z", job_id: 2, repo: "/tmp/widgets", repo_name: "widgets", sha: "abc12345" })}\n`,
      });
    });
    await page.goto("/terminal/ws-123");
    await page.locator(".panel-toggle-btn", { hasText: "Reviews" }).click();
    await page.locator(".right-sidebar").getByRole("button", { name: "Expand panel", exact: true }).click();
    await page.locator(".right-sidebar .job-row.member").click();
    const drawer = page.locator(".review-drawer");
    await expect(drawer.getByText("Review in progress...")).toBeVisible();

    finish();

    await expect(drawer.getByText(roborevReview.output)).toBeVisible();
  });

  test("Refresh reads a selected review once when its status changed", async ({ page }) => {
    let status = "running";
    let reviewReads = 0;
    await setupTerminalMocks(page);
    await page.route(
      (url) => url.pathname === "/api/roborev/api/jobs",
      (route) => route.fulfill({ json: { ...roborevJobs, jobs: [{ ...roborevJobs.jobs[0]!, status }] } }),
    );
    await page.route(
      (url) => url.pathname === "/api/roborev/api/review",
      (route) => {
        reviewReads += 1;
        return route.fulfill({ json: roborevReview });
      },
    );
    // A stream that never answers leaves Refresh as the only update.
    await page.route("**/api/roborev/api/stream/events", () => {});
    await page.goto("/terminal/ws-123");
    await page.locator(".panel-toggle-btn", { hasText: "Reviews" }).click();
    await page.locator(".right-sidebar .job-row").click();
    await expect(page.locator(".review-drawer").getByText(roborevReview.output)).toBeVisible();

    status = "done";
    const readsBeforeRefresh = reviewReads;
    const refresh = page.getByRole("button", { name: "Refresh local reviews" });
    await refresh.click();
    await expect(refresh).toBeEnabled();
    await page.waitForLoadState("networkidle");
    expect(reviewReads).toBe(readsBeforeRefresh + 1);
  });

  test("closing a local review refreshes the visible filtered job list", async ({ page }) => {
    await setupTerminalMocks(page);
    let closed = false;
    let reviewReads = 0;
    page.on("request", (request) => {
      if (new URL(request.url()).pathname === "/api/roborev/api/review") reviewReads += 1;
    });
    await page.route("**/api/roborev/api/review/close", async (route) => {
      closed = true;
      await route.fulfill({ json: { success: true } });
    });
    await page.route(
      (url) => url.pathname === "/api/roborev/api/review",
      (route) => route.fulfill({ json: { ...roborevReview, closed } }),
    );
    await page.route(
      (url) => url.pathname === "/api/roborev/api/jobs",
      (route) => {
        const url = new URL(route.request().url());
        const jobs = closed && url.searchParams.get("closed") === "false" ? [] : roborevJobs.jobs;
        return route.fulfill({ json: { ...roborevJobs, jobs } });
      },
    );
    await page.goto("/terminal/ws-123");
    await page.locator(".panel-toggle-btn", { hasText: "Reviews" }).click();
    await page.getByRole("checkbox", { name: "Hide closed" }).check();
    await page.locator(".right-sidebar .job-row").click();
    await expect(page.getByRole("button", { name: "Close Review", exact: true })).toBeVisible();
    const readsBeforeClose = reviewReads;
    await page.getByRole("button", { name: "Close Review", exact: true }).click();
    await expect(page.getByRole("button", { name: "Reopen", exact: true })).toBeVisible();
    await expect(page.locator(".right-sidebar .job-row")).toHaveCount(0);
    // Closing reads the review once to confirm; the row leaving the list adds no reload.
    expect(reviewReads).toBe(readsBeforeClose + 1);
  });

  test("local review comments remain accepted and show a warning when refresh fails", async ({ page }) => {
    await setupTerminalMocks(page);
    const comment = "Review comment with an unavailable refresh";
    let acceptedComments = 0;
    await page.route("**/api/roborev/api/comment", async (route) => {
      acceptedComments += 1;
      await route.fulfill({
        status: 201,
        json: {
          id: 2,
          job_id: 1,
          responder: "web",
          response: route.request().postDataJSON().comment,
          created_at: "2026-04-10T12:01:00Z",
        },
      });
    });
    await page.route("**/api/roborev/api/comments?**", (route) =>
      acceptedComments > 0 ? route.abort("failed") : route.fulfill({ json: { responses: [] } }),
    );
    await page.goto("/terminal/ws-123");
    await page.locator(".panel-toggle-btn", { hasText: "Reviews" }).click();
    await page.locator(".right-sidebar .job-row").click();
    const textarea = page.locator(".comment-input .comment-textarea");
    await textarea.fill(comment);
    await page.locator(".submit-btn").click();

    await expect(page.locator(".response-item", { hasText: comment })).toHaveCount(1);
    await expect(textarea).toHaveValue("");
    await expect(page.locator(".kit-flash-banner")).toContainText(
      "Comment was added, but the refreshed review is unavailable",
    );
    expect(acceptedComments).toBe(1);
  });

  test("Reviews tab resolves the workspace path before showing local jobs", async ({ page }) => {
    await setupTerminalMocks(page);
    const resolvedPaths: string[] = [];
    const jobRepositories: string[] = [];
    page.on("request", (request) => {
      const url = new URL(request.url());
      if (url.pathname.endsWith("/api/repos/resolve")) resolvedPaths.push(url.searchParams.get("path") ?? "");
      if (url.pathname === "/api/roborev/api/jobs") jobRepositories.push(url.searchParams.get("repo") ?? "");
    });
    await page.goto("/terminal/ws-123");

    // Open Reviews tab
    await page.locator(".panel-toggle-btn", { hasText: "Reviews" }).click();
    await expect(page.locator(".right-sidebar")).toBeVisible();

    // Job list should render the mock job
    await expect(page.locator(".right-sidebar .job-row")).toBeVisible();
    await expect(page.locator(".right-sidebar .job-row")).toContainText("Add auth middleware");
    await expect(page.locator(".right-sidebar .job-table thead")).toContainText("Cost");
    await expect(page.locator(".right-sidebar .job-row")).toContainText("~$0.42");
    expect(resolvedPaths).toContain(testWorkspace.worktree_path);
    expect(jobRepositories).toContain(roborevRepos.repos[0]!.root_path);
  });

  test("local reviews do not guess a repository from a matching name", async ({ page }) => {
    await setupTerminalMocks(page, {
      roborevRepos: { repos: [{ name: "widgets", root_path: "/tmp/other/widgets", count: 1 }], total_count: 1 },
      roborevResolution: { tracked: false },
    });
    const jobRequests: string[] = [];
    page.on("request", (request) => {
      const url = new URL(request.url());
      if (url.pathname === "/api/roborev/api/jobs") jobRequests.push(request.url());
    });
    await page.goto("/terminal/ws-123");
    await page.locator(".panel-toggle-btn", { hasText: "Reviews" }).click();

    await expect(page.locator(".right-sidebar .kit-empty-state")).toContainText("No reviews for this worktree");
    expect(jobRequests).toEqual([]);
  });

  test("Reviews tab shows empty state when no repo matches", async ({ page }) => {
    await setupTerminalMocks(page, {
      roborevRepos: { repos: [], total_count: 0 },
    });
    await page.goto("/terminal/ws-123");

    // Open Reviews tab
    await page.locator(".panel-toggle-btn", { hasText: "Reviews" }).click();
    await expect(page.locator(".right-sidebar")).toBeVisible();

    // Should show empty/no-reviews message
    await expect(page.locator(".right-sidebar .kit-empty-state")).toContainText("No reviews");
  });

  test("local reviews allow choosing a repository when the workspace is untracked", async ({ page }) => {
    await setupTerminalMocks(page, {
      roborevRepos: {
        repos: [
          { name: "widgets", root_path: "/tmp/clone-a/acme/widgets", count: 1 },
          { name: "widgets", root_path: "/tmp/clone-b/acme/widgets", count: 1 },
        ],
        total_count: 2,
      },
      roborevResolution: { tracked: false },
    });
    await page.goto("/terminal/ws-123");
    await page.locator(".panel-toggle-btn", { hasText: "Reviews" }).click();
    await expect(page.locator(".right-sidebar .kit-empty-state")).toContainText("No reviews for this worktree");
    await page.locator('.right-sidebar .picker-button[title="Filter by repository"]').click();
    await page.locator(".right-sidebar .dropdown-item.repo-item").first().click();
    await expect(page.locator(".right-sidebar .job-row")).toBeVisible();
  });

  async function switchWhileSearching(page: Page, picker: Locator, branch: string) {
    const search = page.locator(".right-sidebar").getByPlaceholder("Search by ref...");
    await search.focus();
    await page.evaluate(() => window.dispatchEvent(new CustomEvent("checkout", { detail: "switch" })));
    await expect(picker).toContainText(branch);
    await expect(search).toBeFocused();
  }

  test("branch picker follows checkout changes and allows clearing the filter", async ({ page }) => {
    await setupTerminalMocks(page);
    await page.addInitScript(() => {
      class WorkspaceEvents extends EventTarget {
        constructor(url: string) {
          super();
          if (new URL(url, location.href).searchParams.get("workspace_id") === "ws-123") {
            window.addEventListener("checkout", this.changed);
          }
        }

        changed = (event: Event) => {
          const data = JSON.stringify({ workspace_id: "ws-123", version: (event as CustomEvent).detail });
          this.dispatchEvent(new MessageEvent("workspace_diff_changed", { data }));
        };

        close() {
          window.removeEventListener("checkout", this.changed);
        }
      }
      window.EventSource = WorkspaceEvents as unknown as typeof EventSource;
    });
    let branch: string | undefined = "local/auth";
    await page.route("**/api/v1/workspaces/ws-123?changes=true", (route) =>
      route.fulfill({ json: { ...testWorkspace, changes: { branch } } }),
    );
    await page.goto("/terminal/ws-123");

    // Open Reviews tab
    await page.locator(".panel-toggle-btn", { hasText: "Reviews" }).click();
    await expect(page.locator(".right-sidebar")).toBeVisible();

    // Branch filter should show workspace branch
    const picker = page.locator('.right-sidebar .picker-button[title="Filter by repository"]');
    await expect(picker).toContainText(branch);
    branch = "local/next";
    await switchWhileSearching(page, picker, branch);
    branch = undefined;
    await page.evaluate(() => window.dispatchEvent(new CustomEvent("checkout", { detail: "detach" })));
    await expect(picker).toContainText("feature/auth");

    // Selecting All Repos clears the branch filter
    await picker.click();
    await page
      .locator(".right-sidebar .dropdown-item", {
        hasText: "All Repos",
      })
      .click();
    await expect(picker).toContainText("All Repos");
  });

  test("selecting a job does not navigate to /reviews", async ({ page }) => {
    await setupTerminalMocks(page);
    await page.goto("/terminal/ws-123");

    // Open Reviews tab
    await page.locator(".panel-toggle-btn", { hasText: "Reviews" }).click();
    await expect(page.locator(".right-sidebar .job-row")).toBeVisible();

    // Click the job row
    await page.locator(".right-sidebar .job-row").first().click();

    // URL should stay on /terminal, not navigate
    await expect(page).toHaveURL(/\/terminal\/ws-123/);
    // Job row should get selected state
    await expect(page.locator(".right-sidebar .job-row").first()).toHaveClass(/selected/);
  });
});

test.describe("workspace list drag reorder", () => {
  const repoWorkspace = (id: string, title: string, number: number, branch: string) => ({
    ...testWorkspace,
    id,
    item_number: number,
    mr_title: title,
    git_head_ref: branch,
  });
  const alpha = repoWorkspace("ws-alpha", "Alpha workspace", 1, "feature/keep-alpha");
  const bravo = repoWorkspace("ws-bravo", "Bravo workspace", 2, "feature/hide-bravo");
  const charlie = repoWorkspace("ws-charlie", "Charlie workspace", 3, "feature/keep-charlie");
  const other = {
    ...repoWorkspace("ws-other", "Other repo workspace", 4, "feature/other"),
    repo_name: "gadgets",
    repo: workspaceRepoRef("acme", "gadgets"),
  };
  const delta = {
    ...repoWorkspace("ws-delta", "Delta workspace", 5, "feature/delta"),
    repo_name: "gadgets",
    repo: workspaceRepoRef("acme", "gadgets"),
  };

  test.beforeEach(async ({ page }) => {
    await mockApi(page);
    await page.route("**/api/v1/events", async (route) => {
      await route.fulfill({ status: 200, contentType: "text/event-stream", body: "" });
    });
    await page.route("**/api/v1/snapshot**", async (route) => {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({ workspaces: [alpha, bravo, charlie, other, delta] }),
      });
    });
  });

  const sidebar = (page: import("@playwright/test").Page) => page.locator(".workspace-list-sidebar");
  const row = (page: import("@playwright/test").Page, title: string) =>
    sidebar(page).locator(".ws-row", { hasText: title });
  const groupTitles = (page: import("@playwright/test").Page, group: string) =>
    sidebar(page)
      .locator(".sidebar-list-group", { has: page.getByRole("button", { name: new RegExp(`^${group}`) }) })
      .locator(".ws-name");

  // Drops onto the top or bottom edge of the target row, which places the
  // dragged row before or after it.
  async function dragRow(
    page: import("@playwright/test").Page,
    source: string,
    target: string,
    side: "before" | "after",
  ): Promise<void> {
    const box = await row(page, target).boundingBox();
    if (!box) throw new Error(`row ${target} is not visible`);
    await row(page, source).dragTo(row(page, target), {
      targetPosition: { x: box.width / 2, y: side === "before" ? 3 : box.height - 3 },
    });
  }

  test("reorders a repo group and keeps the order after reload", async ({ page }) => {
    await page.goto("/workspaces");
    const widgets = groupTitles(page, "acme/widgets");
    await expect(widgets).toHaveText(["Alpha workspace", "Bravo workspace", "Charlie workspace"]);

    await dragRow(page, "Charlie workspace", "Alpha workspace", "before");
    await expect(widgets).toHaveText(["Charlie workspace", "Alpha workspace", "Bravo workspace"]);
    await expect(sidebar(page).locator(".reorder-source, .reorder-drop-before, .reorder-drop-after")).toHaveCount(0);

    await dragRow(page, "Charlie workspace", "Bravo workspace", "after");
    await expect(widgets).toHaveText(["Alpha workspace", "Bravo workspace", "Charlie workspace"]);

    await dragRow(page, "Alpha workspace", "Bravo workspace", "after");
    await expect(widgets).toHaveText(["Bravo workspace", "Alpha workspace", "Charlie workspace"]);

    await page.reload();
    await expect(widgets).toHaveText(["Bravo workspace", "Alpha workspace", "Charlie workspace"]);
  });

  test("shows where a dragged row will land", async ({ page }) => {
    await page.goto("/workspaces");
    await expect(groupTitles(page, "acme/widgets")).toHaveCount(3);
    const source = (await row(page, "Charlie workspace").boundingBox())!;
    const target = (await row(page, "Alpha workspace").boundingBox())!;
    const neighbor = (await row(page, "Bravo workspace").boundingBox())!;
    const other = (await row(page, "Other repo workspace").boundingBox())!;
    const x = source.x + source.width / 2;

    await page.mouse.move(x, source.y + source.height / 2);
    await page.mouse.down();
    await page.mouse.move(x, source.y + 4, { steps: 4 });
    await expect(row(page, "Charlie workspace")).toHaveClass(/reorder-source/);

    await page.mouse.move(x, target.y + 4, { steps: 8 });
    await expect(row(page, "Alpha workspace")).toHaveClass(/reorder-drop-before/);
    await page.mouse.move(x, target.y + target.height - 4, { steps: 4 });
    await expect(row(page, "Alpha workspace")).toHaveClass(/reorder-drop-after/);

    // Directly below Bravo is where Charlie already sits.
    await page.mouse.move(x, neighbor.y + neighbor.height - 4, { steps: 4 });
    await expect(sidebar(page).locator(".reorder-drop-before, .reorder-drop-after")).toHaveCount(0);
    await page.mouse.move(x, other.y + 4, { steps: 6 });
    await expect(sidebar(page).locator(".reorder-drop-before, .reorder-drop-after")).toHaveCount(0);

    await page.mouse.move(x, target.y + 4, { steps: 6 });
    await page.mouse.up();
    await expect(groupTitles(page, "acme/widgets")).toHaveText([
      "Charlie workspace",
      "Alpha workspace",
      "Bravo workspace",
    ]);
    await expect(sidebar(page).locator(".reorder-source, .reorder-drop-before, .reorder-drop-after")).toHaveCount(0);
  });

  test("does not move a workspace into another group", async ({ page }) => {
    await page.goto("/workspaces");
    await expect(groupTitles(page, "acme/widgets")).toHaveCount(3);
    await expect(groupTitles(page, "acme/gadgets")).toHaveText(["Other repo workspace", "Delta workspace"]);
    const source = (await row(page, "Delta workspace").boundingBox())!;
    const target = (await row(page, "Alpha workspace").boundingBox())!;
    const x = source.x + source.width / 2;

    await page.mouse.move(x, source.y + source.height / 2);
    await page.mouse.down();
    await page.mouse.move(x, source.y + 4, { steps: 4 });
    await expect(row(page, "Delta workspace")).toHaveClass(/reorder-source/);

    await page.mouse.move(x, target.y + 4, { steps: 10 });
    await page.mouse.move(x, target.y + target.height - 4, { steps: 4 });
    await expect(sidebar(page).locator(".reorder-drop-before, .reorder-drop-after")).toHaveCount(0);

    await page.mouse.up();
    await expect(row(page, "Delta workspace")).not.toHaveClass(/reorder-source/);
    await expect(groupTitles(page, "acme/widgets")).toHaveText([
      "Alpha workspace",
      "Bravo workspace",
      "Charlie workspace",
    ]);
    await expect(groupTitles(page, "acme/gadgets")).toHaveText(["Other repo workspace", "Delta workspace"]);
  });

  test("reorders pinned workspaces", async ({ page }) => {
    await page.goto("/workspaces");
    for (const title of ["Alpha workspace", "Other repo workspace"]) {
      await row(page, title).click({ button: "right" });
      await page.getByRole("menuitem", { name: "Pin workspace", exact: true }).click();
    }
    const pinned = groupTitles(page, "Pinned");
    await expect(pinned).toHaveText(["Alpha workspace", "Other repo workspace"]);

    await dragRow(page, "Other repo workspace", "Alpha workspace", "before");
    await expect(pinned).toHaveText(["Other repo workspace", "Alpha workspace"]);

    await page.reload();
    await expect(pinned).toHaveText(["Other repo workspace", "Alpha workspace"]);
  });

  test("keeps rows hidden by a filter in place", async ({ page }) => {
    await page.goto("/workspaces");
    const widgets = groupTitles(page, "acme/widgets");
    await expect(widgets).toHaveCount(3);

    const search = page.getByRole("searchbox", { name: "Filter workspaces" });
    await search.fill("keep");
    await expect(widgets).toHaveText(["Alpha workspace", "Charlie workspace"]);
    await dragRow(page, "Charlie workspace", "Alpha workspace", "before");
    await expect(widgets).toHaveText(["Charlie workspace", "Alpha workspace"]);

    await search.fill("");
    await expect(widgets).toHaveText(["Charlie workspace", "Alpha workspace", "Bravo workspace"]);
  });
});

test("workspace rows show linked pull request status without growing, and detail it in a card beside the list", async ({
  page,
}) => {
  const wsPlain = {
    ...testWorkspace,
    id: "ws-plain",
    item_number: 101,
    mr_title: "Add auth middleware",
    created_at: "2026-04-12T12:00:00Z",
  };
  const wsWaiting = {
    ...testWorkspace,
    id: "ws-waiting",
    item_number: 102,
    created_at: "2026-04-10T12:00:00Z",
    item_author: "alice",
    agent_state: "done",
    agent_state_updated_at: "2026-04-11T12:00:00Z",
    tmux_pane_title: "agent: retry backoff",
    commits_ahead: 2,
    worktree_dirty: true,
    git_head_ref: "feature/retry-backoff",
    mr_title: "Add request retry backoff",
    mr_additions: 591,
    mr_deletions: 50,
    mr_review_decision: "approved",
    mr_deferred_merge_pending: true,
    mr_comment_count: 2,
    mr_checks: [
      ...Array.from({ length: 29 }, (_, index) => ({
        name: `unit-${index}`,
        status: "completed",
        conclusion: "success",
      })),
      ...Array.from({ length: 5 }, (_, index) => ({ name: `e2e-${index}`, status: "in_progress" })),
    ],
  };
  const wsBlocked = {
    ...testWorkspace,
    id: "ws-blocked",
    item_number: 103,
    created_at: "2026-04-11T12:00:00Z",
    git_head_ref: "fix/date-parsing",
    mr_title: "Fix date parsing",
    mr_review_decision: "changes_requested",
    mr_merge_queued: true,
    mr_mergeable_state: "dirty",
    mr_checks: [
      { name: "lint", status: "completed", conclusion: "failure" },
      { name: "build", status: "completed", conclusion: "failure" },
      { name: "unit", status: "completed", conclusion: "success" },
    ],
  };
  // Newer rows above push the two status rows down the list, so the lowest
  // one has no room below it in a short window.
  const wsNewer = Array.from({ length: 4 }, (_, index) => ({
    ...testWorkspace,
    id: `ws-newer-${index}`,
    item_number: 201 + index,
    mr_title: `Newer change ${index + 1}`,
    created_at: `2026-04-${13 + index}T12:00:00Z`,
  }));
  const list = [...wsNewer, wsPlain, wsBlocked, wsWaiting];

  await mockApi(page);
  await page.addInitScript(() => {
    localStorage.setItem("kenn-forge:workspaceListSort", "created");
  });
  await page.route("**/api/v1/events", async (route) => {
    await route.fulfill({ status: 200, contentType: "text/event-stream", body: "" });
  });
  await page.route("**/api/v1/snapshot**", async (route) => {
    await route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({ workspaces: list }),
    });
  });

  await page.goto("/workspaces");
  const rows = page.locator(".workspace-list-sidebar .ws-row");
  await expect(rows).toHaveCount(list.length);
  const plainRow = rows.filter({ has: page.getByTitle("Open PR #101") });
  const waitingRow = rows.filter({ has: page.getByTitle("Open PR #102") });
  const blockedRow = rows.filter({ has: page.getByTitle("Open PR #103") });

  await expect(waitingRow.getByLabel("PR approved")).toBeVisible();
  await expect(waitingRow.getByLabel("Merges after CI")).toBeVisible();
  await expect(waitingRow.getByTestId("ci-token-pending")).toHaveText("5");
  await expect(waitingRow.getByLabel("2 comments")).toBeVisible();
  await expect(blockedRow.getByLabel("Changes requested")).toBeVisible();
  await expect(blockedRow.getByLabel("In merge queue")).toBeVisible();
  await expect(blockedRow.getByTestId("ci-token-failed")).toHaveText("2");
  await expect(blockedRow.getByTitle("Has merge conflicts")).toBeVisible();
  await expect(plainRow.locator(".ws-row-meta .ci")).toHaveCount(0);

  // At the default rail width a row with status icons drops its line counts
  // to make room, so every row keeps the plain row's height and no meta line
  // spills past its row.
  await expect(waitingRow.locator(".workspace-diff-stats")).toBeHidden();
  const plainHeight = (await plainRow.boundingBox())!.height;
  for (const row of [waitingRow, blockedRow]) {
    // Firefox reports fractional heights that differ in the fifth decimal.
    expect((await row.boundingBox())!.height).toBeCloseTo(plainHeight, 1);
    const overflow = await row.locator(".ws-row-meta").evaluate((meta) => meta.scrollWidth - meta.clientWidth);
    expect(overflow).toBeLessThanOrEqual(0);
  }

  // The card opens beside the list, top edges lined up, and covers no row.
  const card = page.getByRole("tooltip");
  const value = (label: string) => card.locator(`dt:text-is("${label}") + dd`);
  await blockedRow.hover();
  await expect(card).toContainText("Fix date parsing");
  await expect(value("Pull request")).toHaveText("#103 Open");
  await expect(value("Review")).toHaveText("Changes requested");
  await expect(value("CI").locator("> *")).toHaveText(["2 failed, 1 passed", "lint, build"]);
  await expect(value("Merge")).toHaveText("Conflicts, In merge queue");
  const blockedBox = (await blockedRow.boundingBox())!;
  const blockedCard = (await card.boundingBox())!;
  expect(blockedCard.x).toBeGreaterThanOrEqual(blockedBox.x + blockedBox.width);
  expect(Math.abs(blockedCard.y - blockedBox.y)).toBeLessThanOrEqual(1);

  // Without room below the row, the bottom edges line up and the card stays
  // inside the window.
  await page.mouse.move(900, 600);
  await expect(card).toHaveCount(0);
  await page.setViewportSize({ width: 1280, height: 560 });
  await waitingRow.hover();
  await expect(card).toContainText("Add request retry backoff");
  await expect(card.locator("dt")).toHaveText([
    "Pull request",
    "Author",
    "Review",
    "CI",
    "Merge",
    "Changes",
    "Comments",
    "Agent",
    "Worktree",
    "Created",
  ]);
  // Running checks are a count only; names are for the few that failed.
  await expect(value("CI").locator("> *")).toHaveText(["5 running, 29 passed"]);
  await expect(value("Merge")).toHaveText("After CI");
  await expect(value("Agent").locator("> *").nth(1)).toHaveText("agent: retry backoff");
  await expect(value("Worktree")).toHaveText("2 ahead, 0 behind upstream, dirty");
  const waitingBox = (await waitingRow.boundingBox())!;
  const waitingCard = (await card.boundingBox())!;
  expect(waitingBox.y + waitingCard.height).toBeGreaterThan(560);
  expect(waitingCard.x).toBeGreaterThanOrEqual(waitingBox.x + waitingBox.width);
  expect(Math.abs(waitingCard.y + waitingCard.height - (waitingBox.y + waitingBox.height))).toBeLessThanOrEqual(1);
  expect(waitingCard.y).toBeGreaterThanOrEqual(0);

  // At the narrowest rail the row sheds the comment count and the passed
  // check count, so the states that block a merge still fit beside the item
  // column and the row keeps its height.
  await page.mouse.move(900, 500);
  await expect(card).toHaveCount(0);
  await page.setViewportSize({ width: 1280, height: 720 });
  await page.evaluate(() => localStorage.setItem("kenn-forge-sidebar-width", "220"));
  await page.reload();
  await expect(rows).toHaveCount(list.length);
  expect((await page.locator(".workspace-list-sidebar").boundingBox())!.width).toBe(220);
  const narrowPlainHeight = (await plainRow.boundingBox())!.height;
  for (const row of [waitingRow, blockedRow]) {
    expect((await row.boundingBox())!.height).toBeCloseTo(narrowPlainHeight, 1);
    const metaBox = (await row.locator(".ws-row-meta").boundingBox())!;
    const asideBox = (await row.locator(".ws-row-aside").boundingBox())!;
    expect(metaBox.x + metaBox.width).toBeLessThanOrEqual(asideBox.x);
  }
  await expect(waitingRow.getByLabel("2 comments")).toBeHidden();
  await expect(waitingRow.getByTestId("ci-token-passed")).toBeHidden();
  await expect(blockedRow.getByTestId("ci-token-passed")).toBeHidden();
  const blockedMeta = (await blockedRow.locator(".ws-row-meta").boundingBox())!;
  for (const icon of [
    blockedRow.getByLabel("Changes requested"),
    blockedRow.getByLabel("In merge queue"),
    blockedRow.getByTestId("ci-token-failed"),
    blockedRow.getByTitle("Has merge conflicts"),
  ]) {
    const box = (await icon.boundingBox())!;
    expect(box.x).toBeGreaterThanOrEqual(blockedMeta.x);
    expect(box.x + box.width).toBeLessThanOrEqual(blockedMeta.x + blockedMeta.width + 0.5);
  }
  const waitingMeta = (await waitingRow.locator(".ws-row-meta").boundingBox())!;
  for (const icon of [
    waitingRow.getByLabel("PR approved"),
    waitingRow.getByLabel("Merges after CI"),
    waitingRow.getByTestId("ci-token-pending"),
  ]) {
    const box = (await icon.boundingBox())!;
    expect(box.x + box.width).toBeLessThanOrEqual(waitingMeta.x + waitingMeta.width + 0.5);
  }
});
