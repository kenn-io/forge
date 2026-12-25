import { Effect } from "effect";
import { describe, expect, it, vi } from "vite-plus/test";

import { makeTestAppRuntime } from "../../testing/effect-layers.js";
import { createReviewStore } from "./review.svelte.js";

describe("review store", () => {
  it.each([7, undefined])("drops a load failure when the selection moves to %s", async (next) => {
    const runtime = makeTestAppRuntime({} as never);
    const store = createReviewStore({
      client: async () => new Response(null, { status: 500 }),
      runtime,
      owner: "review-test",
    });
    store.setSelectedJobId(42);
    store.loadReview(42);
    await vi.waitFor(() => expect(store.getError()).toBe("Failed to load review"));

    store.setSelectedJobId(next);

    expect(store.getError()).toBeNull();
    await Effect.runPromise(runtime.disposeEffect);
  });
});
