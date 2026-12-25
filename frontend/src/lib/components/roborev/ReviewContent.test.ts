import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { Effect } from "effect";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { createReviewStore, type ReviewStore } from "../../stores/roborev/review.svelte.js";
import { makeTestAppRuntime } from "../../testing/effect-layers.js";
import ReviewContent from "./ReviewContent.svelte";

const retryLoad = vi.hoisted(() => vi.fn());
const live = vi.hoisted(() => ({ store: undefined as ReviewStore | undefined }));

vi.mock("../../context.js", () => ({
  getStores: () => ({
    roborevReview: live.store ?? {
      getOutput: () => "",
      getError: () => "Failed to load review",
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
});
