import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { cleanup, render } from "vitest-browser-svelte";
import { Markdown } from "@kenn-io/kit-ui";
import "./app.css";

import ReviewContent from "./lib/components/roborev/ReviewContent.svelte";
import { STORES_KEY } from "./lib/context.js";

// kit-ui-check-ignore: review text under test, not app markup.
const raw = '<input type="checkbox"> raw';
const output = `- [ ] tight\n- plain\n- ${raw}\n\ntext\n\n- [x] loose\n\n- [ ] items\n\n- ${raw}`;

async function expectTaskBulletsHidden(container: Element): Promise<void> {
  await vi.waitFor(() => expect(container.querySelectorAll("li")).toHaveLength(6));
  const bullets = Array.from(container.querySelectorAll("li"), (item) => getComputedStyle(item).listStyleType);
  expect(bullets).toEqual(["none", "disc", "disc", "none", "none", "disc"]);
}

describe("review and chat task lists", () => {
  afterEach(cleanup);

  it("replaces the bullet with a task checkbox only, in tight and loose lists", async () => {
    const { container } = await render(ReviewContent, {
      props: { output },
      context: new Map([[STORES_KEY, {}]]),
    });
    await expectTaskBulletsHidden(container);
  });

  it("does the same in the Markdown component chat uses", async () => {
    const { container } = await render(Markdown, { props: { source: output } });
    await expectTaskBulletsHidden(container);
  });
});
