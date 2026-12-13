import { describe, expect, it } from "vite-plus/test";
import { render } from "vitest-browser-svelte";

import "../../../app.css";
import UnbrokenFlags from "../kata/UnbrokenFlags.svelte";

const message =
  "Link Widget to a repository in Settings, Kata mappings, or run kata init --project Widget in its local folder added to Forge.";

// Number of lines the text "--project" is painted on inside the alert.
function flagLines(alert: Element): number {
  const walker = document.createTreeWalker(alert, NodeFilter.SHOW_TEXT);
  for (let node = walker.nextNode(); node; node = walker.nextNode()) {
    const start = node.textContent!.indexOf("--project");
    if (start < 0) continue;
    const range = document.createRange();
    range.setStart(node, start);
    range.setEnd(node, start + "--project".length);
    return new Set([...range.getClientRects()].map((rect) => Math.round(rect.top))).size;
  }
  throw new Error("alert does not show --project");
}

describe("Kata command message", () => {
  it("keeps --project on one line at any width", async () => {
    const { container } = await render(UnbrokenFlags, { props: { text: message } });
    expect(container.textContent?.trim()).toBe(message);
    const split: number[] = [];
    for (let width = 100; width <= 500; width += 2) {
      container.style.width = `${width}px`;
      if (flagLines(container) !== 1) split.push(width);
    }
    expect(split).toEqual([]);
  });
});
