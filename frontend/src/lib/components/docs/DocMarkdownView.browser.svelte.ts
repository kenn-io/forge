import { describe, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { render } from "vitest-browser-svelte";

import { buildFolderIndex } from "../../api/docs/folderLinks";
import type { DocsMarkdownOptions } from "../../api/docs/markdown";
import DocMarkdownViewRuntimeHarness from "./DocMarkdownViewRuntimeHarness.svelte";

function options(): DocsMarkdownOptions {
  return {
    folderID: "notes",
    currentDocPath: "README.md",
    index: buildFolderIndex(null),
    buildDocURL: (_folderID, relPath) => `/docs?doc=${encodeURIComponent(relPath)}`,
    buildBlobURL: (_folderID, relPath) => `/api/v1/docs/folders/notes/blob?path=${encodeURIComponent(relPath)}`,
  };
}

describe("DocMarkdownView details blocks (browser)", () => {
  it("renders GitHub-style details blocks as native toggleable disclosures", async () => {
    const { container } = await render(DocMarkdownViewRuntimeHarness, {
      props: {
        source: [
          // kit-ui-check-ignore: markdown source under test, not app markup
          "<details>",
          "",
          "<summary>Tips for collapsed sections</summary>",
          "",
          "### You can add a header",
          "",
          "You can add text within a collapsed section.",
          "",
          "</details>",
        ].join("\n"),
        options: options(),
      },
    });

    const details = container.querySelector("details");
    expect(details).not.toBeNull();
    const heading = container.querySelector("h3");
    expect(heading).not.toBeNull();
    const summary = page.getByText("Tips for collapsed sections");

    await expect.element(summary).toBeVisible();
    expect(details?.open).toBe(false);
    expect(heading?.checkVisibility()).toBe(false);

    await summary.click();

    expect(details?.open).toBe(true);
    expect(heading?.checkVisibility()).toBe(true);

    await summary.click();

    expect(details?.open).toBe(false);
    expect(heading?.checkVisibility()).toBe(false);
  });
});

// Renders into a short scrolling parent and reports the latest highlighted heading.
async function renderScrolling(source: string[]) {
  const onState = vi.fn<(state: { activeId: string | null }) => void>();
  const { container } = await render(DocMarkdownViewRuntimeHarness, {
    props: { source: source.join("\n\n"), options: options(), onState },
  });
  const scroller = container.querySelector(".doc-markdown")!.parentElement!;
  scroller.style.cssText = "height: 200px; overflow: auto";
  return { container, scroller, active: () => onState.mock.lastCall?.[0].activeId };
}

// Long enough for a scroll event to have been handled.
const nextFrame = () => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done)));

const filler = Array.from({ length: 10 }, (_, i) => `Filler ${i + 1}.`);

describe("DocMarkdownView outline highlight (browser)", () => {
  it("skips a heading hidden inside a closed details block", async () => {
    const { scroller, active } = await renderScrolling([
      "# Top",
      "<details>\n<summary>More</summary>", // kit-ui-check-ignore: Markdown fixture
      "## Hidden",
      "</details>",
      ...filler,
      "## Last",
    ]);

    scroller.scrollTo(0, 100);
    await nextFrame();

    expect(active()).toBe("top");
  });

  it("keeps a selected heading highlighted while content above it grows", async () => {
    const { container, scroller, active } = await renderScrolling([
      "[Go](#last)",
      "# Top",
      ...filler,
      "## Last",
      "End.",
    ]);
    await page.getByText("Go").click();
    await expect.poll(active).toBe("last");
    const before = scroller.scrollTop;
    await nextFrame();

    // As when an image finishes loading: the browser adjusts scrollTop to hold the view still.
    container.querySelector<HTMLElement>("h1")!.style.height = "150px";
    await nextFrame();

    expect(scroller.scrollTop).toBeGreaterThan(before);
    expect(active()).toBe("last");
    scroller.scrollTo(0, 0);
    await expect.poll(active).toBe("top");
  });
});
