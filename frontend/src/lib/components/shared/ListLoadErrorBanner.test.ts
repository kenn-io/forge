import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import ListLoadErrorBanner from "./ListLoadErrorBanner.svelte";

afterEach(() => {
  cleanup();
});

describe("ListLoadErrorBanner", () => {
  it("reloads the list from Retry and holds it while a reload runs", async () => {
    const onretry = vi.fn();
    const view = render(ListLoadErrorBanner, { props: { error: "Could not reach Kenn Forge", onretry } });

    expect(screen.getByRole("alert").textContent).toContain("Couldn't update the list: Could not reach Kenn Forge");
    await fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect(onretry).toHaveBeenCalledTimes(1);

    await view.rerender({ error: "Could not reach Kenn Forge", onretry, retrying: true });
    expect((screen.getByRole("button", { name: "Retry" }) as HTMLButtonElement).disabled).toBe(true);
  });
});
