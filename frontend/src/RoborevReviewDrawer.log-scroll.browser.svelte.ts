// Scrolling the live log needs real layout: the drawer body and the log are
// nested scroll containers, and which one scrolls is invisible to jsdom.
import { Effect } from "effect";
import { SvelteMap } from "svelte/reactivity";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { cleanup, render } from "vitest-browser-svelte";

// Layout assertions are only meaningful under the production reset and tokens.
import "./app.css";
import { makeAppRuntime } from "./lib/app/runtime.js";
import { STORES_KEY } from "./lib/context.js";
import ReviewDrawerRuntimeHarness from "./lib/components/roborev/ReviewDrawerRuntimeHarness.svelte";
import { createLogStore } from "./lib/stores/roborev/log.svelte.js";

describe("review drawer live log scrolling", () => {
  let runtime: ReturnType<typeof makeAppRuntime> | undefined;

  afterEach(async () => {
    cleanup();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
    if (runtime) await Effect.runPromise(runtime.disposeEffect);
    runtime = undefined;
  });

  it("keeps the reader's place as output arrives and on refresh, and Follow catches up", async () => {
    await page.viewport(900, 500);
    let stream!: ReadableStreamDefaultController<Uint8Array>;
    let requests = 0;
    // Forge's proxy refuses a stream request that does not name its media type.
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      requests += 1;
      if (new Request(input, init).headers.get("Accept") !== "application/x-ndjson") {
        return new Response(null, { status: 406 });
      }
      return new Response(new ReadableStream<Uint8Array>({ start: (controller) => void (stream = controller) }));
    });
    const send = (record: object) => stream.enqueue(new TextEncoder().encode(`${JSON.stringify(record)}\n`));

    const job = {
      id: 42,
      agent: "codex",
      agentic: false,
      enqueued_at: "2026-07-15T00:00:00Z",
      started_at: "2026-07-15T00:00:10Z",
      git_ref: "f64141d9aa",
      job_type: "review",
      prompt_prebuilt: false,
      repo_id: 1,
      retry_count: 0,
      status: "running",
    };
    const jobs = new SvelteMap([[job.id, job]]);
    runtime = makeAppRuntime();

    await render(ReviewDrawerRuntimeHarness, {
      props: { runtime },
      context: new Map<symbol, unknown>([
        [
          STORES_KEY,
          {
            roborevJobs: {
              getVisibleJobs: () => [jobs.get(job.id)],
              getSelectedJobId: () => job.id,
              setPanelMemberInterest: vi.fn(),
              getPanelMembers: () => undefined,
            },
            roborevReview: {
              getSelectedJob: () => null,
              getSelectedJobId: () => job.id,
              getOutput: () => "",
              getResponses: () => [],
              getReview: () => null,
              getError: () => null,
              isLoading: () => false,
              isReviewNotFound: () => true,
              isClosed: () => false,
            },
            roborevLog: createLogStore({ runtime, baseUrl: "/api/roborev" }),
          },
        ],
      ]),
    });
    await page.getByRole("button", { name: "Log", exact: true }).click();

    const log = () => document.querySelector<HTMLElement>(".log-container")!;
    const lines = () => [...document.querySelectorAll<HTMLElement>(".log-line")];
    // On screen and not clipped by the log, the drawer body, or the footer.
    const visible = (line: HTMLElement) => {
      const box = line.getBoundingClientRect();
      return line.contains(document.elementFromPoint(box.left + 4, box.top + box.height / 2));
    };
    const append = async (count: number) => {
      const next = lines().length + count;
      for (let line = next - count + 1; line <= next; line += 1) send({ text: `line ${line}` });
      await vi.waitFor(() => expect(lines()).toHaveLength(next));
    };

    await vi.waitFor(() => expect(stream).toBeDefined());
    await append(60);
    await vi.waitFor(() => expect(visible(lines().at(-1)!)).toBe(true));
    expect(log().scrollTop).toBeGreaterThan(0);

    const follow = page.getByRole("button", { name: "Follow" });
    log().scrollTop = 200;
    await expect.element(follow).toHaveAttribute("aria-pressed", "false");
    const hidden = vi.spyOn(document, "hidden", "get").mockReturnValue(true);
    document.dispatchEvent(new Event("visibilitychange"));
    await vi.waitFor(() => expect(stream.desiredSize).toBe(0));
    hidden.mockReturnValue(false);
    document.dispatchEvent(new Event("visibilitychange"));
    await vi.waitFor(() => expect(requests).toBe(2));
    send({ text: "line 1" });
    await new Promise(requestAnimationFrame);
    for (let line = 2; line <= 61; line++) send({ text: `line ${line}` });
    await vi.waitFor(() => expect(lines()).toHaveLength(61));
    expect(log().scrollTop).toBe(200);

    log().scrollTop = 0;
    await expect.element(follow).toHaveAttribute("aria-pressed", "false");
    await append(5);
    expect(log().scrollTop).toBe(0);
    expect(visible(lines()[0]!)).toBe(true);

    await follow.click();
    await expect.element(follow).toHaveAttribute("aria-pressed", "true");
    expect(visible(lines().at(-1)!)).toBe(true);
    await append(5);
    await vi.waitFor(() => expect(visible(lines().at(-1)!)).toBe(true));

    log().scrollTop = 0;
    await expect.element(follow).toHaveAttribute("aria-pressed", "false");
    jobs.set(job.id, { ...job });
    // The stream's closing record is not a line of output.
    send({ type: "complete", status: "done" });
    await append(1);
    expect(requests).toBe(2);
    expect(log().scrollTop).toBe(0);
    expect(visible(lines()[0]!)).toBe(true);
  });
});
