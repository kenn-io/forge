import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/svelte";
import { Effect } from "effect";
import { flushSync } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { makeAppRuntime, type OwnedAppRuntime } from "../../app/runtime.js";
import type { PREvent } from "../../api/types.js";
import PRReviewTimelineTestHarness from "./PRReviewTimelineTestHarness.svelte";

const HEAD = "96027d7aa1b2c3d4e5f60718293a4b5c6d7e8f90";
let runtime: OwnedAppRuntime;
let reviewOutput: string;
let jobStatus: string;
let otherJobs: object[];
let streamCount: number;
let closedStreamCount: number;
let sendEvent: () => void;

const providerComment: PREvent = {
  Author: "roborev-ci[bot]",
  Body: "<!-- roborev-pr-comment -->\n## roborev: Combined Review (`180f8e3`)\n\n**Verdict:** Changes require fixes for 1 finding.\n\n### High\n\n- `widget.go:3`: Leaks the connection\n",
  CreatedAt: "2026-11-10T18:00:00Z",
  DedupeKey: "comment-31",
  DirectURL: "https://github.com/acme/widgets/pull/7#issuecomment-31",
  EventType: "issue_comment",
  ID: 31,
  MergeRequestID: 1,
  MetadataJSON: "",
  PlatformExternalID: "31",
  PlatformID: 31,
  Resolvable: false,
  Resolved: false,
  Summary: "",
  ThreadID: null,
};

const localJob = () => ({
  id: 8,
  agent: "codex",
  agentic: false,
  enqueued_at: "2026-11-10T19:00:00Z",
  finished_at: "2026-11-10T19:05:00Z",
  git_ref: HEAD,
  job_type: "review",
  prompt_prebuilt: false,
  repo_id: 1,
  retry_count: 0,
  status: jobStatus,
  verdict: "P",
  finding_counts: { critical: 0, high: 0, medium: 0, low: 0 },
});

function urlOf(input: RequestInfo | URL): URL {
  return new URL(typeof input === "string" ? input : input instanceof URL ? input.href : input.url, "http://localhost");
}

function stubServer(options: {
  daemonAvailable: boolean;
  branch?: string | undefined;
  logResponse?: () => Response;
}): URL[] {
  const calls: URL[] = [];
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input: RequestInfo | URL) => {
    const url = urlOf(input);
    calls.push(url);
    switch (url.pathname) {
      case "/api/v1/roborev/status":
        return Response.json({
          available: options.daemonAvailable,
          version: "0.75.0",
          endpoint: "http://127.0.0.1:7373",
        });
      case "/api/roborev/api/status":
        return Response.json({
          active_workers: 0,
          applied_jobs: 0,
          canceled_jobs: 0,
          completed_jobs: 1,
          failed_jobs: 0,
          max_workers: 2,
          queue_paused: false,
          queued_jobs: 0,
          rebased_jobs: 0,
          running_jobs: 0,
          skipped_jobs: 0,
          version: "0.75.0",
        });
      case "/api/v1/workspaces/ws-1":
        return Response.json({
          id: "ws-1",
          worktree_path: "/work/widgets",
          git_head_ref: "feature/widgets",
          workspace_branch: options.branch,
          changes: { branch: "main" },
          status: "ready",
        });
      case "/api/roborev/api/repos/resolve":
        return Response.json({ tracked: true, repo: { root_path: "/repos/widgets", identity: "", name: "widgets" } });
      case "/api/roborev/api/jobs":
        return Response.json({ jobs: [localJob(), ...otherJobs], has_more: false });
      case "/api/roborev/api/job/cancel":
        jobStatus = "canceled";
        return Response.json({ success: true });
      case "/api/roborev/api/job/output":
        return options.logResponse?.() ?? new Response(null, { status: 404 });
      case "/api/roborev/api/stream/events":
        streamCount += 1;
        return new Response(
          new ReadableStream({
            start(controller) {
              const event = {
                type: "review.completed",
                ts: "2026-11-10T19:05:00Z",
                job_id: 8,
                repo: "/repos/widgets",
                repo_name: "widgets",
                sha: HEAD,
              };
              sendEvent = () => controller.enqueue(new TextEncoder().encode(`${JSON.stringify(event)}\n`));
            },
            cancel() {
              closedStreamCount += 1;
            },
          }),
        );
      case "/api/roborev/api/review":
        if (jobStatus === "running") return Response.json({ error: "Review not found" }, { status: 404 });
        return Response.json({
          id: 80,
          job_id: 8,
          agent: "codex",
          closed: false,
          created_at: "2026-11-10T19:05:00Z",
          output: reviewOutput,
          prompt: "",
        });
      case "/api/roborev/api/comments":
        return Response.json({ responses: [] });
      default:
        return Response.json({}, { status: 404 });
    }
  });
  return calls;
}

function renderTimeline(
  workspaceId: string | null,
  workspacePending = false,
  events: PREvent[] = [providerComment],
  onRefresh = () => {},
) {
  return render(PRReviewTimelineTestHarness, {
    props: { runtime, onRefresh, timelineProps: { events, headSha: HEAD, workspaceId, workspacePending } },
  });
}

describe("PRReviewTimeline", () => {
  beforeEach(() => {
    runtime = makeAppRuntime();
    reviewOutput = "Local review found nothing";
    jobStatus = "done";
    otherJobs = [];
    streamCount = 0;
    closedStreamCount = 0;
    sendEvent = () => {};
  });

  afterEach(async () => {
    cleanup();
    vi.restoreAllMocks();
    localStorage.clear();
    await Effect.runPromise(runtime.disposeEffect);
  });

  it.each([
    ["Forge created a branch for it", "kenn-forge/pr-7", "kenn-forge/pr-7"],
    ["no workspace branch is recorded", undefined, "feature/widgets"],
  ])("keeps reviews scoped to the PR when %s", async (_name, branch, expected) => {
    const calls = stubServer({ daemonAvailable: true, branch });
    renderTimeline("ws-1");

    await waitFor(() =>
      expect(calls.find((url) => url.pathname === "/api/roborev/api/jobs")?.searchParams.get("branch")).toBe(expected),
    );
  });

  it("lists provider and workspace reviews in order and opens each in a drawer", async () => {
    // The shared "hide closed" preference must not drop addressed reviews from the history.
    localStorage.setItem("kenn-forge:roborev:hideClosed", "1");
    const calls = stubServer({ daemonAvailable: true });
    renderTimeline("ws-1");

    await waitFor(() => expect(screen.getAllByRole("listitem")).toHaveLength(2));
    const [first, second] = screen.getAllByRole("listitem");
    expect(first?.textContent).toContain("180f8e3");
    expect(first?.textContent).toContain("1 finding");
    expect(first?.textContent).toContain("Superseded");
    expect(second?.textContent).toContain("96027d7");
    expect(second?.textContent).toContain("Clean");
    expect(second?.textContent).toContain("Current");

    const jobsQuery = calls.find((url) => url.pathname === "/api/roborev/api/jobs")?.searchParams;
    expect(jobsQuery?.get("repo")).toBe("/repos/widgets");
    expect(jobsQuery?.get("branch")).toBe("feature/widgets");
    expect(jobsQuery?.get("include_findings")).toBe("true");
    expect(jobsQuery?.get("limit")).toBe("0");
    expect(jobsQuery?.has("closed")).toBe(false);
    expect(calls.find((url) => url.pathname === "/api/roborev/api/repos/resolve")?.searchParams.get("path")).toBe(
      "/work/widgets",
    );

    await fireEvent.click(within(first as HTMLElement).getByRole("button"));
    await waitFor(() => expect(screen.getByText("Leaks the connection", { exact: false })).toBeTruthy());

    await fireEvent.click(within(second as HTMLElement).getByRole("button"));
    await waitFor(() => expect(screen.getByText("Local review found nothing")).toBeTruthy());
    expect(screen.queryByText("Leaks the connection", { exact: false })).toBeNull();
    expect(calls.find((url) => url.pathname === "/api/roborev/api/review")?.searchParams.get("job_id")).toBe("8");
  });

  it("reloads the open local review when the timeline refreshes", async () => {
    stubServer({ daemonAvailable: true });
    renderTimeline("ws-1");

    await waitFor(() => expect(screen.getAllByRole("listitem")).toHaveLength(2));
    await fireEvent.click(within(screen.getAllByRole("listitem")[1] as HTMLElement).getByRole("button"));
    await waitFor(() => expect(screen.getByText("Local review found nothing")).toBeTruthy());

    reviewOutput = "Local review finished later";
    await fireEvent.click(screen.getByRole("button", { name: "Refresh Roborev reviews" }));
    await waitFor(() => expect(screen.getByText("Local review finished later")).toBeTruthy());
  });

  it("updates a row when its review is canceled from the drawer", async () => {
    jobStatus = "running";
    stubServer({ daemonAvailable: true });
    renderTimeline("ws-1");

    await waitFor(() => expect(screen.getAllByRole("listitem")[1]?.textContent).toContain("Running"));
    await fireEvent.click(within(screen.getAllByRole("listitem")[1] as HTMLElement).getByRole("button"));
    await fireEvent.click(await screen.findByRole("button", { name: "Cancel" }));

    await waitFor(() => expect(screen.getAllByRole("listitem")[1]?.textContent).toContain("Failed"));
  });

  it.each([
    ["the panel is shown", true],
    ["only the drawer is still open", false],
  ])("shows a watched review's result when it finishes while %s", async (_name, panelShown) => {
    jobStatus = "running";
    // A running fix job is not on the timeline, so it must not keep the daemon watched.
    otherJobs = [{ ...localJob(), id: 9, job_type: "fix" }];
    const calls = stubServer({ daemonAvailable: true });
    const view = renderTimeline("ws-1");
    await waitFor(() => expect(screen.getAllByRole("listitem")[1]?.textContent).toContain("Running"));
    await fireEvent.click(within(screen.getAllByRole("listitem")[1] as HTMLElement).getByRole("button"));
    await waitFor(() => expect(screen.getByText("Review in progress...")).toBeTruthy());
    // Opening the stream lists the jobs again; wait for that so only the event can deliver the result.
    const listings = () =>
      calls.filter((url) => url.pathname === "/api/roborev/api/jobs" && !url.searchParams.has("id"));
    await waitFor(() => expect(listings()).toHaveLength(2));
    // A rerender reloads a shown panel, which would deliver the result without the event.
    if (!panelShown) await view.rerender({ panelShown });

    jobStatus = "done";
    sendEvent();

    await waitFor(() => expect(screen.getByText("Local review found nothing")).toBeTruthy());
    if (panelShown) expect(screen.getAllByRole("listitem")[1]?.textContent).toContain("Clean");
    await waitFor(() => expect(closedStreamCount).toBe(1));
  });

  it("pauses the running review and log streams while the tab is hidden", async () => {
    jobStatus = "running";
    const hidden = vi.spyOn(document, "hidden", "get").mockReturnValue(false);
    const onLogClose = vi.fn();
    const logResponse = vi
      .fn(() => new Response(null, { status: 503 }))
      .mockReturnValueOnce(
        new Response(
          new ReadableStream({
            start(controller) {
              controller.enqueue(new TextEncoder().encode('{"text":"first output"}\n'));
            },
            cancel: onLogClose,
          }),
        ),
      );
    stubServer({ daemonAvailable: true, logResponse });
    renderTimeline("ws-1");
    await waitFor(() => expect(streamCount).toBe(1));
    await fireEvent.click(within(screen.getAllByRole("listitem")[1] as HTMLElement).getByRole("button"));
    await fireEvent.click(await screen.findByRole("button", { name: "Log" }));
    await screen.findByText("first output");

    hidden.mockReturnValue(true);
    document.dispatchEvent(new Event("visibilitychange"));
    await waitFor(() => expect(closedStreamCount).toBe(1));
    await waitFor(() => expect(onLogClose).toHaveBeenCalledOnce());

    hidden.mockReturnValue(false);
    document.dispatchEvent(new Event("visibilitychange"));
    await waitFor(() => expect(streamCount).toBe(2));
    await waitFor(() => expect(logResponse).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(screen.queryByText("Streaming...")).toBeNull());
    expect(screen.getByText("first output")).toBeTruthy();
  });

  it("stops listening once neither the panel nor the drawer shows a running review", async () => {
    stubServer({ daemonAvailable: true });
    otherJobs = [{ ...localJob(), id: 9, status: "running" }];
    const view = renderTimeline("ws-1");
    const openReview = async (index: number) => {
      await waitFor(() => expect(screen.getAllByRole("listitem")).toHaveLength(3));
      await fireEvent.click(within(screen.getAllByRole("listitem")[index] as HTMLElement).getByRole("button"));
    };

    // The panel closes over the running review, then its drawer closes too.
    await openReview(2);
    await waitFor(() => expect(streamCount).toBe(1));
    await view.rerender({ panelShown: false });
    await fireEvent.click(screen.getByRole("button", { name: "Close review details" }));
    await waitFor(() => expect(closedStreamCount).toBe(1));

    // The panel closes over a finished review while another is running.
    await view.rerender({ panelShown: true });
    await openReview(1);
    await waitFor(() => expect(streamCount).toBe(2));
    await view.rerender({ panelShown: false });
    await waitFor(() => expect(closedStreamCount).toBe(2));
  });

  it("says the workspace is not ready instead of reading local reviews", async () => {
    const calls = stubServer({ daemonAvailable: true });
    renderTimeline(null, true);

    expect(screen.getByText("Workspace is not ready")).toBeTruthy();
    expect(screen.getAllByRole("listitem")).toHaveLength(1);
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(calls.filter((url) => url.pathname.includes("roborev"))).toEqual([]);
  });

  it("keeps provider reviews when the local daemon is unreachable", async () => {
    stubServer({ daemonAvailable: false });
    renderTimeline("ws-1");

    await waitFor(() => expect(screen.getByText("Roborev daemon not reachable")).toBeTruthy());
    expect(screen.getAllByRole("listitem")).toHaveLength(1);
  });

  it("checks the local daemon again from Retry", async () => {
    const calls = stubServer({ daemonAvailable: false });
    renderTimeline("ws-1");
    await waitFor(() => expect(screen.getByText("Roborev daemon not reachable")).toBeTruthy());
    const daemonReads = () => calls.filter((url) => url.pathname.includes("roborev")).length;
    const before = daemonReads();

    await fireEvent.click(screen.getByRole("button", { name: "Retry" }));

    await waitFor(() => expect(daemonReads()).toBeGreaterThan(before));
  });

  it("reads nothing from the daemon without a workspace", async () => {
    const calls = stubServer({ daemonAvailable: true });
    renderTimeline(null);

    expect(screen.getAllByRole("listitem")).toHaveLength(1);
    expect(calls.filter((url) => url.pathname.includes("roborev"))).toEqual([]);
  });

  it("refreshes the pull request comments as well as local reviews", async () => {
    const calls = stubServer({ daemonAvailable: true });
    const onRefresh = vi.fn();
    renderTimeline("ws-1", false, [providerComment], onRefresh);
    await waitFor(() => expect(screen.getAllByRole("listitem")).toHaveLength(2));
    const listings = () => calls.filter((url) => url.pathname === "/api/roborev/api/jobs").length;
    const before = listings();

    await fireEvent.click(screen.getByRole("button", { name: "Refresh Roborev reviews" }));

    expect(onRefresh).toHaveBeenCalledTimes(1);
    await waitFor(() => expect(listings()).toBe(before + 1));
  });

  it("shows tags written in review text and keeps diagram blocks in both drawers", async () => {
    stubServer({ daemonAvailable: true });
    const written = "Run kata show <ref> on a Vec<u8>\n\n```mermaid\ngraph TD; A-->B\n```\n";
    reviewOutput = `Local: ${written}`;
    renderTimeline("ws-1", false, [{ ...providerComment, Body: `${providerComment.Body}\nProvider: ${written}` }]);
    await waitFor(() => expect(screen.getAllByRole("listitem")).toHaveLength(2));

    for (const [index, source] of ["Provider", "Local"].entries()) {
      await fireEvent.click(within(screen.getAllByRole("listitem")[index] as HTMLElement).getByRole("button"));
      await waitFor(() => expect(screen.getByText(`${source}: Run kata show <ref> on a Vec<u8>`)).toBeTruthy());
      expect(document.querySelector("pre.mermaid")?.textContent).toContain("graph TD; A-->B");
    }
  });

  it("never shows the previous review under another review's header", async () => {
    stubServer({ daemonAvailable: true });
    const other: PREvent = {
      ...providerComment,
      ID: 32,
      DedupeKey: "comment-32",
      // The login without "[bot]" tells this review's header from the first one's.
      Author: "roborev-ci",
      MetadataJSON: '{"actor_account_type":"bot"}',
      CreatedAt: "2026-11-10T20:00:00Z",
      Body: providerComment.Body.replace("Leaks the connection", "Closes the pool twice"),
    };
    renderTimeline(null, false, [providerComment, other]);
    const [first, second] = screen.getAllByRole("listitem");
    const drawer = () => screen.getByRole("region", { name: "Review details" });
    await fireEvent.click(within(first as HTMLElement).getByRole("button"));
    await waitFor(() => expect(within(drawer()).getByText("Leaks the connection", { exact: false })).toBeTruthy());

    // Look before the new body finishes rendering, which a failed render never does.
    within(second as HTMLElement)
      .getByRole("button")
      .click();
    flushSync();

    expect(within(drawer()).getByText("roborev-ci")).toBeTruthy();
    expect(within(drawer()).queryByText("Leaks the connection", { exact: false })).toBeNull();
    await waitFor(() => expect(within(drawer()).getByText("Closes the pool twice", { exact: false })).toBeTruthy());
  });

  it("never autoplays a video written in a review", async () => {
    stubServer({ daemonAvailable: true });
    const raw = `\n\n<video autoplay muted loop src="/x.mp4"></video>\n`;
    renderTimeline(null, false, [{ ...providerComment, Body: `${providerComment.Body}${raw}` }]);
    await fireEvent.click(within(screen.getByRole("listitem")).getByRole("button"));

    await waitFor(() => expect(document.querySelector("video")).not.toBeNull());
    const video = document.querySelector("video") as HTMLVideoElement;
    expect(video.hasAttribute("autoplay")).toBe(false);
    expect(video.hasAttribute("controls")).toBe(true);
    expect(video.getAttribute("preload")).toBe("none");
  });

  it("shows the latest text of an open roborev-ci review after the comment is edited", async () => {
    stubServer({ daemonAvailable: true });
    const view = renderTimeline(null);
    await fireEvent.click(within(screen.getByRole("listitem")).getByRole("button"));
    await waitFor(() => expect(screen.getByText("Leaks the connection", { exact: false })).toBeTruthy());

    const edited = {
      ...providerComment,
      Body: providerComment.Body.replace("Leaks the connection", "Closes the pool twice"),
    };
    await view.rerender({
      runtime,
      timelineProps: { events: [edited], headSha: HEAD, workspaceId: null, workspacePending: false },
    });

    await waitFor(() => expect(screen.getByText("Closes the pool twice", { exact: false })).toBeTruthy());
    expect(screen.queryByText("Leaks the connection", { exact: false })).toBeNull();
  });

  it("shows a verdict badge in the drawer only when the review body does not state it", async () => {
    stubServer({ daemonAvailable: true });
    const truncated: PREvent = {
      ...providerComment,
      ID: 32,
      DedupeKey: "comment-32",
      CreatedAt: "2026-11-10T20:00:00Z",
      Body: `${providerComment.Body}\n2 more findings in the full review\n`,
    };
    renderTimeline(null, false, [providerComment, truncated]);
    const drawer = () => screen.getByRole("region", { name: "Review details" });
    const [stated, partial] = screen.getAllByRole("listitem");

    await fireEvent.click(within(stated as HTMLElement).getByRole("button"));
    await waitFor(() => expect(within(drawer()).getByText("Leaks the connection", { exact: false })).toBeTruthy());
    expect(within(drawer()).queryByText("1 finding")).toBeNull();

    await fireEvent.click(within(partial as HTMLElement).getByRole("button"));
    await waitFor(() => expect(within(drawer()).getByText("3 findings")).toBeTruthy());
  });
});
