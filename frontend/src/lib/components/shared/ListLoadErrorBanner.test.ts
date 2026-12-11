import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import ListLoadErrorBanner from "./ListLoadErrorBanner.svelte";

afterEach(() => {
  cleanup();
});

describe("ListLoadErrorBanner", () => {
  it("reloads the list from Retry", async () => {
    const onretry = vi.fn();
    render(ListLoadErrorBanner, { props: { error: "Could not reach Kenn Forge", onretry } });

    expect(screen.getByRole("alert").textContent).toContain("Couldn't update the list: Could not reach Kenn Forge");
    await fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect(onretry).toHaveBeenCalledTimes(1);
  });
});
