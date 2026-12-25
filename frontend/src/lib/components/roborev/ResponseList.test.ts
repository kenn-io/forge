import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

const addComment = vi.hoisted(() => vi.fn());

vi.mock("../../context.js", () => ({
  getStores: () => ({
    roborevReview: {
      getSelectedJobId: () => 42,
      getResponses: () => [],
      isClosed: () => false,
      addComment,
    },
  }),
}));

import ResponseList from "./ResponseList.svelte";

describe("ResponseList", () => {
  afterEach(() => {
    cleanup();
  });

  it("submits on Cmd/Ctrl+Enter only once the word is accepted", async () => {
    render(ResponseList);
    const box = screen.getByPlaceholderText("Add a comment...");
    await fireEvent.input(box, { target: { value: "にほん" } });

    await fireEvent.keyDown(box, { key: "Enter", ctrlKey: true, isComposing: true });
    await fireEvent.keyDown(box, { key: "Enter", metaKey: true, keyCode: 229 });
    expect(addComment).not.toHaveBeenCalled();

    await fireEvent.keyDown(box, { key: "Enter", ctrlKey: true });
    expect(addComment).toHaveBeenCalledExactlyOnceWith(42, "にほん", expect.anything());
  });
});
