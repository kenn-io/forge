import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { Effect } from "effect";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { createReviewStore, type ReviewStore } from "../../stores/roborev/review.svelte.js";
import { makeTestAppRuntime } from "../../testing/effect-layers.js";
import ReviewContent from "./ReviewContent.svelte";

const retryLoad = vi.hoisted(() => vi.fn());
const live = vi.hoisted(() => ({ store: undefined as ReviewStore | undefined, jobs: undefined as object | undefined }));

vi.mock("../../context.js", () => ({
  getStores: () => ({
    roborevJobs: live.jobs,
    roborevReview: live.store ?? {
      getOutput: () => "",
      getError: () => ({ title: "Failed to load review" }),
      getSelectedJobId: () => 42,
      isLoading: () => false,
      isReviewNotFound: () => false,
      retryLoad,
    },
  }),
}));

describe("ReviewContent", () => {
  afterEach(() => {
    cleanup();
    live.store = undefined;
    live.jobs = undefined;
  });

  it("trusts the table row when the review's job lookup fails", () => {
    live.store = {
      getOutput: () => "",
      getError: () => null,
      isLoading: () => false,
      isReviewNotFound: () => true,
      getSelectedJob: () => null,
    } as unknown as ReviewStore;
    live.jobs = { getSelectedJobId: () => 42, getVisibleJobs: () => [{ id: 42, status: "failed" }] };
    render(ReviewContent);

    expect(screen.queryByText("Review in progress...")).toBeNull();
    expect(screen.getByText("No review output available.")).toBeTruthy();
  });

  it("does not call a review in progress when nothing says its job is", async () => {
    const runtime = makeTestAppRuntime({} as never);
    const store = createReviewStore({
      client: (url) => {
        const path = new URL(String(url), "http://test").pathname;
        if (path.endsWith("/api/jobs")) return Promise.reject(new TypeError("Failed to fetch"));
        if (path.endsWith("/api/review")) return Promise.resolve(Response.json({}, { status: 404 }));
        return Promise.resolve(Response.json({ responses: [] }));
      },
      runtime,
      owner: "review-test",
    });
    live.store = store;
    // The finished job has left a filtered list.
    live.jobs = { getSelectedJobId: () => 42, getVisibleJobs: () => [] };
    store.setSelectedJobId(42);
    store.loadReview(42);
    render(ReviewContent);

    expect(await screen.findByText("No review output available.")).toBeTruthy();
    await Effect.runPromise(runtime.disposeEffect);
  });

  it("says a review failed to load and offers Try again", async () => {
    render(ReviewContent);

    expect(screen.getByText("Failed to load review")).toBeTruthy();
    expect(screen.queryByText("No review output available.")).toBeNull();
    await fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    expect(retryLoad).toHaveBeenCalled();
  });

  it("keeps the failure and Try again on screen while retrying", async () => {
    const runtime = makeTestAppRuntime({} as never);
    let fail = true;
    let retried = 0;
    const store = createReviewStore({
      client: () => {
        if (fail) return Promise.resolve(new Response(null, { status: 500 }));
        retried += 1;
        return new Promise<Response>(() => {});
      },
      runtime,
      owner: "review-test",
    });
    live.store = store;
    store.setSelectedJobId(42);
    store.loadReview(42);
    render(ReviewContent);
    const retry = await screen.findByRole("button", { name: "Try again" });

    fail = false;
    await fireEvent.click(retry);
    await vi.waitFor(() => expect(retried).toBeGreaterThan(0));

    expect(screen.getByText("Failed to load review")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Try again" })).toBeTruthy();
    await Effect.runPromise(runtime.disposeEffect);
  });

  it.each([
    [
      "the status and body the server sent",
      () => Promise.resolve(Response.json({ error: "roborev daemon is not reachable" }, { status: 502 })),
      "Error code: 502",
      'Failed to load review\nError code: 502\n{"error":"roborev daemon is not reachable"}',
    ],
    [
      "that the server never answered",
      () => Promise.reject(new TypeError("Failed to fetch")),
      "Couldn't reach the server. Error code: network",
      "Failed to load review\nError code: network\nTypeError: Failed to fetch",
    ],
  ])("shows and copies %s", async (_name, client, description, details) => {
    const writeText = vi.fn(() => Promise.resolve());
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
    const runtime = makeTestAppRuntime({} as never);
    const store = createReviewStore({ client, runtime, owner: "review-test" });
    live.store = store;
    store.setSelectedJobId(42);
    store.loadReview(42);
    render(ReviewContent);

    expect(await screen.findByText(description)).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: /Copy details/ }));
    await vi.waitFor(() => expect(writeText).toHaveBeenCalledWith(details));
    await Effect.runPromise(runtime.disposeEffect);
  });
});
