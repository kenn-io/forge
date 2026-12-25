import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { cleanup, render } from "vitest-browser-svelte";
import "./app.css";

import ReviewContent from "./lib/components/roborev/ReviewContent.svelte";
import { STORES_KEY } from "./lib/context.js";

describe("review task lists", () => {
  afterEach(cleanup);

  it("replaces the bullet with a task checkbox only, in tight and loose lists", async () => {
    // kit-ui-check-ignore: review text under test, not app markup.
    const raw = '<input type="checkbox"> raw';
    const output = `- [ ] tight\n- plain\n- ${raw}\n\ntext\n\n- [x] loose\n\n- [ ] items\n\n- ${raw}`;
    const { container } = await render(ReviewContent, {
      props: { output },
      context: new Map([[STORES_KEY, {}]]),
    });

    await vi.waitFor(() => expect(container.querySelectorAll("li")).toHaveLength(6));
    const bullets = Array.from(container.querySelectorAll("li"), (item) => getComputedStyle(item).listStyleType);
    expect(bullets).toEqual(["none", "disc", "disc", "none", "none", "disc"]);
  });
});
