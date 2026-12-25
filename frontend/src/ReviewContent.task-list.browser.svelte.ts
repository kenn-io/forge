import { afterEach, describe, expect, it } from "vite-plus/test";
import { cleanup, render } from "vitest-browser-svelte";
import "./app.css";

import ReviewContent from "./lib/components/roborev/ReviewContent.svelte";
import { STORES_KEY } from "./lib/context.js";

describe("review task lists", () => {
  afterEach(cleanup);

  it("replaces the bullet with the checkbox, in tight and loose lists", async () => {
    const output = "- [ ] tight\n- plain\n\ntext\n\n- [x] loose\n\n- [ ] items";
    const { container } = await render(ReviewContent, {
      props: { output },
      context: new Map([[STORES_KEY, {}]]),
    });

    const bullets = Array.from(container.querySelectorAll("li"), (item) => getComputedStyle(item).listStyleType);
    expect(bullets).toEqual(["none", "disc", "none", "none"]);
  });
});
