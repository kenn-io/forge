import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import ReviewContent from "./ReviewContent.svelte";

const loadReview = vi.hoisted(() => vi.fn());

vi.mock("../../context.js", () => ({
  getStores: () => ({
    roborevReview: {
      getOutput: () => "",
      getError: () => "Failed to load review",
      getSelectedJobId: () => 42,
      isLoading: () => false,
      isReviewNotFound: () => false,
      loadReview,
    },
  }),
}));

vi.mock("../../app/runtime-context.js", () => ({ getAppRuntime: () => ({}) }));

describe("ReviewContent", () => {
  afterEach(cleanup);

  it("says a review failed to load and offers Try again", async () => {
    render(ReviewContent);

    expect(screen.getByRole("alert").textContent).toContain("Failed to load review");
    expect(screen.queryByText("No review output available.")).toBeNull();
    await fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    expect(loadReview).toHaveBeenCalledWith(42);
  });
});
