import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import PromptViewer from "./PromptViewer.svelte";

const loadReview = vi.hoisted(() => vi.fn());

vi.mock("../../context.js", () => ({
  getStores: () => ({
    roborevReview: {
      getPrompt: () => "",
      getError: () => "Failed to load review",
      getSelectedJobId: () => 42,
      loadReview,
    },
  }),
}));

describe("PromptViewer", () => {
  afterEach(cleanup);

  it("offers Try again when the review failed to load", async () => {
    render(PromptViewer);

    expect(screen.getByText("Failed to load review")).toBeTruthy();
    expect(screen.queryByText("No prompt available.")).toBeNull();
    await fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    expect(loadReview).toHaveBeenCalledWith(42);
  });
});
