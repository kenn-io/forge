import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { Effect } from "effect";
import { SvelteMap } from "svelte/reactivity";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { createLogStore, type LogStore } from "../../stores/roborev/log.svelte.js";
import { makeTestAppRuntime } from "../../testing/effect-layers.js";
import LogViewer from "./LogViewer.svelte";

const state = vi.hoisted(() => ({ log: undefined as unknown }));

vi.mock("../../context.js", () => ({
  getStores: () => ({ roborevLog: state.log as LogStore }),
}));

describe("LogViewer", () => {
  let runtime: ReturnType<typeof makeTestAppRuntime>;

  afterEach(async () => {
    cleanup();
    vi.unstubAllGlobals();
    await Effect.runPromise(runtime.disposeEffect);
  });

  async function renderScrollingLog() {
    const job = new SvelteMap([["selected", { id: 42, status: "running", startedAt: "2026-07-15T00:00:00Z" }]]);
    let stream!: ReadableStreamDefaultController<Uint8Array>;
    const requests: string[] = [];
    // Forge's proxy refuses a stream request that does not name its media type.
    vi.stubGlobal("fetch", async (request: Request) => {
      requests.push(request.url);
      // The saved log of a finished job.
      if (!request.url.includes("stream=1")) return Response.json({ lines: [{ text: "one" }, { text: "saved" }] });
      if (request.headers.get("Accept") !== "application/x-ndjson") return new Response(null, { status: 406 });
      return new Response(new ReadableStream<Uint8Array>({ start: (controller) => void (stream = controller) }));
    });
    const send = (record: object) => stream.enqueue(new TextEncoder().encode(`${JSON.stringify(record)}\n`));
    const append = (text: string) => send({ text });
    runtime = makeTestAppRuntime({} as never);
    state.log = createLogStore({ runtime, baseUrl: "http://localhost/api/roborev" });

    // Getters, as the drawer passes them: a refresh replaces the job object.
    const props = {
      get jobId() {
        return job.get("selected")!.id;
      },
      get jobStatus() {
        return job.get("selected")!.status;
      },
      get startedAt() {
        return job.get("selected")!.startedAt;
      },
    };
    const { container } = render(LogViewer, { props });
    const log = container.querySelector<HTMLElement>(".log-container")!;
    // jsdom has no layout: each line is 20px tall in a 40px viewport.
    Object.defineProperties(log, {
      clientHeight: { get: () => 40 },
      scrollHeight: { get: () => log.querySelectorAll(".log-line").length * 20 },
    });
    ["one", "two", "three"].forEach(append);
    await screen.findByText("three");
    await vi.waitFor(() => expect(log.scrollTop).toBe(60));

    const end = () => stream.close();

    return { job, log, send, append, end, requests };
  }

  it("keeps earlier lines in view as new ones arrive, and Follow catches up", async () => {
    const { log, append } = await renderScrollingLog();

    log.scrollTop = 0;
    await fireEvent.scroll(log);
    append("four");
    await screen.findByText("four");
    expect(log.scrollTop).toBe(0);
    const follow = screen.getByRole("button", { name: "Follow" });
    expect(follow.getAttribute("aria-pressed")).toBe("false");

    await fireEvent.click(follow);
    await fireEvent.scroll(log);
    append("five");
    await screen.findByText("five");
    await vi.waitFor(() => expect(log.scrollTop).toBe(100));
    expect(follow.getAttribute("aria-pressed")).toBe("true");
  });

  it.each(["running", "done"])("keeps the reader's place when a refresh reports the job %s", async (status) => {
    const { job, log, requests } = await renderScrollingLog();
    log.scrollTop = 10;
    await fireEvent.scroll(log);

    job.set("selected", { ...job.get("selected")!, status });
    await new Promise((resolve) => setTimeout(resolve, 20));

    expect(requests).toHaveLength(1);
    expect(log.querySelectorAll(".log-line")).toHaveLength(3);
    expect(log.scrollTop).toBe(10);
  });

  it("streams the new run when a finished job starts again", async () => {
    const { job, requests } = await renderScrollingLog();

    job.set("selected", { id: 42, status: "running", startedAt: "2026-07-15T01:00:00Z" });

    await vi.waitFor(() => expect(requests).toHaveLength(2));
  });

  it("shows the saved log when the stream ends", async () => {
    const { send, end } = await renderScrollingLog();

    send({ type: "complete", status: "done" });
    end();

    await screen.findByText("saved");
  });

  it("shows Follow as on when the next job's log fits without scrolling", async () => {
    const { job, log, append } = await renderScrollingLog();
    log.scrollTop = 0;
    await fireEvent.scroll(log);

    job.set("selected", { ...job.get("selected")!, id: 43 });
    await vi.waitFor(() => expect(log.querySelectorAll(".log-line")).toHaveLength(0));
    append("four");
    await screen.findByText("four");

    expect(screen.getByRole("button", { name: "Follow" }).getAttribute("aria-pressed")).toBe("true");
  });

  it("does not show the stream's complete record as a line", async () => {
    const { log, send, append } = await renderScrollingLog();

    send({ type: "complete", status: "done" });
    append("four");
    await screen.findByText("four");

    expect(log.querySelectorAll(".log-line")).toHaveLength(4);
  });

  it("reports a refused stream once", async () => {
    const onError = vi.fn();
    vi.stubGlobal("fetch", async () => new Response(null, { status: 502 }));
    runtime = makeTestAppRuntime({} as never);
    const store = createLogStore({ runtime, baseUrl: "http://localhost/api/roborev", onError });

    store.startStreaming(42);
    await vi.waitFor(() => expect(onError).toHaveBeenCalled());
    await new Promise((resolve) => setTimeout(resolve, 20));

    expect(onError).toHaveBeenCalledTimes(1);
  });
});
