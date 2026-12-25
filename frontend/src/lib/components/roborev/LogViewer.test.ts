import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { Effect } from "effect";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { createLogStore, type LogStore } from "../../stores/roborev/log.svelte.js";
import { makeTestAppRuntime } from "../../testing/effect-layers.js";
import LogViewer from "./LogViewer.svelte";

const state = vi.hoisted(() => ({ log: undefined as unknown }));

vi.mock("../../context.js", () => ({
  getStores: () => ({ roborevLog: state.log as LogStore }),
}));

describe("LogViewer", () => {
  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
  });

  it("keeps earlier lines in view as new ones arrive, and Follow catches up", async () => {
    let stream!: ReadableStreamDefaultController<Uint8Array>;
    const body = new ReadableStream<Uint8Array>({ start: (controller) => void (stream = controller) });
    // Forge's proxy refuses a stream request that does not name its media type.
    vi.stubGlobal("fetch", async (request: Request) =>
      request.headers.get("Accept") === "application/x-ndjson"
        ? new Response(body)
        : new Response(null, { status: 406 }),
    );
    const append = (text: string) => stream.enqueue(new TextEncoder().encode(`${JSON.stringify({ text })}\n`));
    const runtime = makeTestAppRuntime({} as never);
    state.log = createLogStore({ runtime, baseUrl: "http://localhost/api/roborev" });

    const { container } = render(LogViewer, { props: { jobId: 42, jobStatus: "running" } });
    const log = container.querySelector<HTMLElement>(".log-container")!;
    // jsdom has no layout: each line is 20px tall in a 40px viewport.
    Object.defineProperties(log, {
      clientHeight: { get: () => 40 },
      scrollHeight: { get: () => log.querySelectorAll(".log-line").length * 20 },
    });
    ["one", "two", "three"].forEach(append);
    await screen.findByText("three");
    await vi.waitFor(() => expect(log.scrollTop).toBe(60));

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

    await Effect.runPromise(runtime.disposeEffect);
  });
});
