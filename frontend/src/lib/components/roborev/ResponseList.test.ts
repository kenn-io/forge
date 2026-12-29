import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { SvelteMap } from "svelte/reactivity";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { STORES_KEY } from "../../context.js";
import ResponseList from "./ResponseList.svelte";

interface Callbacks {
  readonly onSuccess: () => void;
  readonly onFailure: () => void;
}

describe("Roborev comment box", () => {
  beforeEach(() => localStorage.clear());
  afterEach(() => {
    cleanup();
    localStorage.clear();
  });

  const selected = new SvelteMap<"job", number>();

  // The drawer removes this box on the Log and Prompt tabs and mounts it again on
  // Review. It keeps the box when another job is selected.
  function openReview(jobId: number, addComment = vi.fn()) {
    cleanup();
    selected.set("job", jobId);
    render(ResponseList, {
      context: new Map([
        [
          STORES_KEY,
          {
            roborevReview: {
              getSelectedJobId: () => selected.get("job"),
              getResponses: () => [],
              isClosed: () => false,
              addComment,
            },
          },
        ],
      ]),
    });
    return addComment;
  }

  const box = () => screen.getByPlaceholderText<HTMLTextAreaElement>("Add a comment...");
  const type = (value: string) => fireEvent.input(box(), { target: { value } });
  const send = () => fireEvent.click(screen.getByRole("button", { name: "Comment" }));

  it("keeps each job's unsent text when another job is selected or the box is removed", async () => {
    const addComment = openReview(7);
    await type("about job 7");

    selected.set("job", 8);
    await waitFor(() => expect(box().value).toBe(""));
    await type("about job 8");
    selected.set("job", 7);
    await waitFor(() => expect(box().value).toBe("about job 7"));

    openReview(8, addComment);
    expect(box().value).toBe("about job 8");
    await send();
    expect(addComment).toHaveBeenCalledExactlyOnceWith(8, "about job 8", expect.anything());
  });

  it("puts a failed comment back and clears a sent one, even if the box was removed meanwhile", async () => {
    const addComment = openReview(7);
    await type("  please check this  ");
    await send();
    expect(addComment).toHaveBeenCalledWith(7, "please check this", expect.anything());
    expect(box().disabled).toBe(true);

    openReview(7, addComment);
    expect(box().disabled).toBe(true);
    (addComment.mock.calls[0]![2] as Callbacks).onFailure();
    await waitFor(() => expect(box().value).toBe("  please check this  "));
    expect(box().disabled).toBe(false);

    await send();
    (addComment.mock.calls[1]![2] as Callbacks).onSuccess();
    await waitFor(() => expect(box().disabled).toBe(false));
    expect(box().value).toBe("");
    openReview(7);
    expect(box().value).toBe("");
  });

  it("submits on Cmd/Ctrl+Enter only once the word is accepted", async () => {
    const addComment = openReview(42);
    await type("にほん");

    await fireEvent.keyDown(box(), { key: "Enter", ctrlKey: true, isComposing: true });
    await fireEvent.keyDown(box(), { key: "Enter", metaKey: true, keyCode: 229 });
    expect(addComment).not.toHaveBeenCalled();

    await fireEvent.keyDown(box(), { key: "Enter", ctrlKey: true });
    expect(addComment).toHaveBeenCalledExactlyOnceWith(42, "にほん", expect.anything());
  });
});
