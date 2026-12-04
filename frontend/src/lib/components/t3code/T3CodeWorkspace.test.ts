import { fireEvent, render, screen } from "@testing-library/svelte";
import { describe, expect, it, vi } from "vitest";
import T3CodeWorkspace from "./T3CodeWorkspace.svelte";

describe("T3CodeWorkspace", () => {
  it("renders an embedded T3 Code iframe targeting the proxied thread path", async () => {
    const onConnectionChange = vi.fn();
    render(T3CodeWorkspace, {
      props: {
        environmentId: "env-local",
        threadId: "thread-123",
        label: "T3 Code",
        active: true,
        onConnectionChange,
      },
    });

    const iframe = screen.getByTitle("T3 Code chat") as HTMLIFrameElement;
    expect(iframe.getAttribute("src")).toBe("/api/t3code/env-local/thread-123");

    await fireEvent.load(iframe);
    expect(onConnectionChange).toHaveBeenCalledWith(true);
  });

  it("shows a fallback state when thread metadata is missing", () => {
    const onConnectionChange = vi.fn();
    render(T3CodeWorkspace, {
      props: {
        environmentId: "",
        threadId: "",
        label: "T3 Code",
        active: true,
        onConnectionChange,
      },
    });

    expect(screen.getByText(/thread metadata is missing/i)).toBeTruthy();
    expect(onConnectionChange).toHaveBeenCalledWith(false);
  });
});
