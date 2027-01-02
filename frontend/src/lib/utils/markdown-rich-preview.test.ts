// @vitest-environment jsdom

import { describe, expect, it } from "vite-plus/test";
import type { DiffFile } from "../api/types.js";
import { hunkText } from "../testing/hunk-text.js";
import { buildMarkdownRichPreview } from "./markdown-rich-preview.js";

// The old and new documents that hold these lines.
function documents(lines: DiffFile["hunks"][number]["lines"]) {
  const file: DiffFile = {
    path: "README.md",
    old_path: "README.md",
    status: "modified",
    is_binary: false,
    is_generated: false,
    is_whitespace_only: false,
    additions: 0,
    deletions: 0,
    patch: "",
    hunks: [{ old_start: 1, old_count: 20, new_start: 1, new_count: 20, lines }],
  };
  return { before: hunkText(file, "old"), after: hunkText(file, "new") };
}

describe("buildMarkdownRichPreview", () => {
  const repo = { provider: "github", owner: "acme", name: "widgets", repoPath: "acme/widgets" };

  it("keeps a table under a leading rule at its source lines", () => {
    const page = "---\n\nName | Value\n---|---\nalpha | 1\n\nAfter the table\n";
    const preview = buildMarkdownRichPreview({ before: page, after: page }, repo);

    const table = preview.blocks.find((block) => block.unifiedHtml.includes("<table"));
    expect(table?.newStart).toBe(3);
    expect(preview.blocks.find((block) => block.unifiedHtml.includes("After the table"))?.newStart).toBe(7);
  });

  it("preserves reference context without splitting untargeted list blocks", () => {
    const preview = buildMarkdownRichPreview(
      documents([
        { type: "context", content: "- first", old_num: 1, new_num: 1 },
        { type: "context", content: "", old_num: 2, new_num: 2 },
        { type: "context", content: "- second", old_num: 3, new_num: 3 },
        { type: "context", content: "", old_num: 4, new_num: 4 },
        { type: "context", content: "[ref]: https://example.com", old_num: 5, new_num: 5 },
        { type: "context", content: "", old_num: 6, new_num: 6 },
        { type: "add", content: "See [the ref][ref]", new_num: 7 },
      ]),
      repo,
    );

    const html = preview.blocks.map((block) => block.unifiedHtml).join("");
    expect(html).not.toContain("kit-markdown-diff__split-list");
    expect(html.match(/<ul/g)).toHaveLength(1);
    expect(html).toContain('<a href="https://example.com">the ref</a>');
    expect(preview.blocks.some((block) => block.newStart === 7 && block.newEnd === 7)).toBe(true);
  });

  it("exposes list item block ranges when a target line needs an internal anchor", () => {
    const preview = buildMarkdownRichPreview(
      documents([
        { type: "context", content: "- first", old_num: 1, new_num: 1 },
        { type: "context", content: "- second", old_num: 2, new_num: 2 },
        { type: "context", content: "- third", old_num: 3, new_num: 3 },
      ]),
      repo,
      { splitOldLines: [2], splitNewLines: [2] },
    );

    const html = preview.blocks.map((block) => block.unifiedHtml).join("");
    expect(html).toContain("kit-markdown-diff__split-list");
    expect(html.match(/<ul/g)).toHaveLength(2);
    expect(preview.blocks.filter((block) => block.unifiedHtml.includes("<li>")).map((block) => block.newLines)).toEqual(
      [[1, 2], [3]],
    );
  });

  it("keeps untargeted trailing list items in one segment", () => {
    const preview = buildMarkdownRichPreview(
      documents([
        { type: "context", content: "- first", old_num: 1, new_num: 1 },
        { type: "context", content: "- second", old_num: 2, new_num: 2 },
        { type: "context", content: "- third", old_num: 3, new_num: 3 },
        { type: "context", content: "- fourth", old_num: 4, new_num: 4 },
      ]),
      repo,
      { splitOldLines: [2], splitNewLines: [2] },
    );

    const listBlocks = preview.blocks.filter((block) => block.unifiedHtml.includes("kit-markdown-diff__split-list"));
    expect(listBlocks.map((block) => block.newLines)).toEqual([
      [1, 2],
      [3, 4],
    ]);
    expect(listBlocks).toHaveLength(2);
  });

  it("keeps a split wrapper when a requested list anchor produces one segment", () => {
    const preview = buildMarkdownRichPreview(
      documents([
        { type: "context", content: "- first", old_num: 1, new_num: 1 },
        { type: "context", content: "- second", old_num: 2, new_num: 2 },
      ]),
      repo,
      { splitOldLines: [2], splitNewLines: [2] },
    );

    const listBlocks = preview.blocks.filter((block) => block.unifiedHtml.includes("kit-markdown-diff__split-list"));
    expect(listBlocks).toHaveLength(1);
    expect(listBlocks[0]?.newLines).toEqual([1, 2]);
  });

  it("preserves ordered list numbering when list item anchors split a list", () => {
    const preview = buildMarkdownRichPreview(
      documents([
        { type: "context", content: "3. first", old_num: 1, new_num: 1 },
        { type: "context", content: "4. second", old_num: 2, new_num: 2 },
        { type: "context", content: "5. third", old_num: 3, new_num: 3 },
      ]),
      repo,
      { splitOldLines: [2], splitNewLines: [2] },
    );

    const orderedLists = preview.blocks
      .map((block) => block.unifiedHtml)
      .filter((html) => html.includes("kit-markdown-diff__split-list"));
    expect(orderedLists).toHaveLength(2);
    expect(orderedLists[0]).toContain('start="3"');
    expect(orderedLists[1]).toContain('start="5"');
  });

  it("aligns unchanged ordered list chunks when synthetic split starts differ", () => {
    const preview = buildMarkdownRichPreview(
      documents([
        { type: "context", content: "1. Alpha", old_num: 1, new_num: 1 },
        { type: "add", content: "2. Inserted", new_num: 2 },
        { type: "context", content: "3. Beta", old_num: 2, new_num: 3 },
        { type: "context", content: "4. Gamma", old_num: 3, new_num: 4 },
      ]),
      repo,
      { splitOldLines: [1], splitNewLines: [1, 2] },
    );

    const trailing = preview.blocks.find((block) => block.oldLines?.includes(2) && block.newLines?.includes(3));
    expect(trailing).toBeTruthy();
    expect(trailing!.unifiedHtml).toContain("Beta");
    expect(trailing!.unifiedHtml).toContain('start="3"');
    expect(trailing!.unifiedHtml).not.toContain("<del");
    expect(trailing!.unifiedHtml).not.toContain("<ins");
    expect(trailing!.beforeHtml).toContain('start="2"');
    expect(trailing!.beforeHtml).not.toContain("<del");
    expect(trailing!.beforeHtml).not.toContain("<ins");
    expect(trailing!.afterHtml).toContain('start="3"');
    expect(trailing!.afterHtml).not.toContain("<del");
    expect(trailing!.afterHtml).not.toContain("<ins");
  });

  it("keeps nested lists inside the owning top-level split item", () => {
    const preview = buildMarkdownRichPreview(
      documents([
        { type: "context", content: "- parent", old_num: 1, new_num: 1 },
        { type: "context", content: "  - child", old_num: 2, new_num: 2 },
        { type: "context", content: "- sibling", old_num: 3, new_num: 3 },
        { type: "context", content: "- tail", old_num: 4, new_num: 4 },
      ]),
      repo,
      { splitOldLines: [3], splitNewLines: [3] },
    );

    const listBlocks = preview.blocks.filter((block) => block.unifiedHtml.includes("kit-markdown-diff__split-list"));
    expect(listBlocks.map((block) => block.newLines)).toEqual([[1, 2, 3], [4]]);
    expect(listBlocks[0]?.unifiedHtml).toContain("child");
    expect(listBlocks[1]?.unifiedHtml).not.toContain("child");
  });

  it("preserves paragraph-wrapped loose list items when a target line splits the list", () => {
    const preview = buildMarkdownRichPreview(
      documents([
        { type: "context", content: "- first", old_num: 1, new_num: 1 },
        { type: "context", content: "", old_num: 2, new_num: 2 },
        { type: "context", content: "  first detail", old_num: 3, new_num: 3 },
        { type: "context", content: "- second", old_num: 4, new_num: 4 },
        { type: "context", content: "", old_num: 5, new_num: 5 },
        { type: "context", content: "  second detail", old_num: 6, new_num: 6 },
        { type: "context", content: "- third", old_num: 7, new_num: 7 },
      ]),
      repo,
      { splitOldLines: [4], splitNewLines: [4] },
    );

    const listBlocks = preview.blocks.filter((block) => block.unifiedHtml.includes("kit-markdown-diff__split-list"));
    expect(listBlocks.map((block) => block.newLines)).toEqual([[1, 2, 3, 4, 5, 6], [7]]);
    expect(listBlocks[0]?.unifiedHtml).toContain("<p>second</p>");
    expect(listBlocks[0]?.unifiedHtml).toContain("<p>second detail</p>");
    expect(listBlocks[1]?.unifiedHtml).not.toContain("second detail");
  });

  it("projects split block additions without inline underline markup on every word", () => {
    const preview = buildMarkdownRichPreview(
      documents([
        { type: "context", content: "## Title", old_num: 1, new_num: 1 },
        { type: "context", content: "", old_num: 2, new_num: 2 },
        { type: "add", content: "Added paragraph with several words", new_num: 3 },
      ]),
      repo,
    );

    const added = preview.blocks.find((block) => block.newStart === 3);
    expect(added?.unifiedHtml).toContain('class="kit-markdown-diff__mark kit-markdown-diff__block"');
    expect(added?.unifiedHtml).not.toContain(">Added</ins>");
    expect(added?.beforeHtml).toContain("kit-markdown-diff__placeholder");
    expect(added?.afterHtml).toContain("Added paragraph with several words");
  });

  it("uses a coarse fallback for large block comparisons", () => {
    // After the common heading, 2,001 blocks per side exceed kit-ui's 4,000,000 comparison limit.
    const page = (text: string) => {
      const paragraphs = `${text}\n\n`.repeat(1_000);
      return `# Title\n\n${paragraphs}Shared paragraph\n\n${paragraphs}`;
    };
    const preview = buildMarkdownRichPreview({ before: page("Old"), after: page("New") }, repo);

    expect(preview.blocks[0]?.hasChanges).toBe(false);
    expect(preview.blocks.slice(1).some((block) => block.oldStart != null && block.newStart != null)).toBe(false);
    expect(preview.blocks.slice(1).some((block) => block.oldStart != null)).toBe(true);
    expect(preview.blocks.slice(1).some((block) => block.newStart != null)).toBe(true);
  });

  it("joins single line breaks inside paragraphs instead of inserting hard breaks", () => {
    const before = "This is a wrapped\nparagraph across\nthree lines.\n";
    const after = "This is a wrapped\nparagraph across\nfour lines.\n";
    const preview = buildMarkdownRichPreview({ before, after }, repo);

    const html = preview.blocks.map((block) => block.unifiedHtml).join("");
    expect(html).not.toContain("<br");
    expect(html).toContain("This is a wrapped");
    expect(html).toContain("<del");
    expect(html).toContain("<ins");
  });

  it("renders leading YAML front matter as a code block while preserving source line numbers", () => {
    const before = "---\ntitle: Old Guide\ntags:\n  - ops\n---\n\n# Deploy\n\nBody text.\n";
    const after = "---\ntitle: New Guide\ntags:\n  - ops\n---\n\n# Deploy\n\nBody text.\n";
    const preview = buildMarkdownRichPreview({ before, after }, repo);

    const fm = preview.blocks[0]!;
    expect(fm.oldStart).toBe(1);
    expect(fm.oldEnd).toBe(5);
    expect(fm.newStart).toBe(1);
    expect(fm.newEnd).toBe(5);
    expect(fm.unifiedHtml).toContain("<pre");
    expect(fm.unifiedHtml).not.toContain("<h2");
    expect(fm.unifiedHtml).toContain("Old");
    expect(fm.unifiedHtml).toContain("New");

    const heading = preview.blocks.find((block) => block.unifiedHtml.includes("<h1>"));
    expect(heading?.newStart).toBe(7);
    const body = preview.blocks.find((block) => block.unifiedHtml.includes("Body text."));
    expect(body?.newStart).toBe(9);
  });

  it("keeps leading horizontal rule followed by prose untouched", () => {
    const page = "---\nBetween two rules.\n---\n\nAfter.\n";
    const preview = buildMarkdownRichPreview({ before: page, after: page }, repo);
    const html = preview.blocks.map((block) => block.unifiedHtml).join("");
    expect(html).not.toContain("<pre");
  });

  it("resolves relative images and links against the old and new commit versions", () => {
    const oldSHA = "1111111111111111111111111111111111111111";
    const newSHA = "2222222222222222222222222222222222222222";
    const before =
      "See [install](install.md#steps) and ![setup](../assets/setup.png).\n\nOld ![shot](../assets/old.png).\n";
    const after =
      "See [install](install.md#steps) and ![setup](../assets/setup.png).\n\nNew ![shot](../assets/new.png).\n";
    const preview = buildMarkdownRichPreview({ before, after }, repo, {
      filePath: "docs/guide.md",
      oldFilePath: "docs/guide.md",
      oldRefSHA: oldSHA,
      newRefSHA: newSHA,
    });

    // Unchanged paragraph has no false diff and points before -> oldSHA, after -> newSHA.
    const unchanged = preview.blocks[0]!;
    expect(unchanged.hasChanges).toBe(false);
    expect(unchanged.beforeHtml).toContain(`ref_type=commit&amp;ref_sha=${oldSHA}`);
    expect(unchanged.beforeHtml).toContain("path=assets%2Fsetup.png");
    expect(unchanged.beforeHtml).toContain("path=docs%2Finstall.md");
    expect(unchanged.beforeHtml).toContain("mode=preview#steps");
    expect(unchanged.beforeHtml).toContain('target="_blank"');
    expect(unchanged.afterHtml).toContain(`ref_type=commit&amp;ref_sha=${newSHA}`);
    expect(unchanged.afterHtml).toContain("path=assets%2Fsetup.png");

    // Changed paragraph in unified view loads deleted image from oldSHA and added image from newSHA.
    const changed = preview.blocks[1]!;
    const template = document.createElement("template");
    template.innerHTML = changed.unifiedHtml;
    const deletedImg = template.content.querySelector("del img");
    const insertedImg = template.content.querySelector("ins img");
    expect(deletedImg?.getAttribute("src")).toContain(`ref_sha=${oldSHA}`);
    expect(deletedImg?.getAttribute("src")).toContain("path=assets%2Fold.png");
    expect(insertedImg?.getAttribute("src")).toContain(`ref_sha=${newSHA}`);
    expect(insertedImg?.getAttribute("src")).toContain("path=assets%2Fnew.png");
  });

  it("keeps in-page section links and provider item references intact when rewriting relative links", () => {
    const sha = "2222222222222222222222222222222222222222";
    const page = "## Intro\n\nJump to [intro](#intro), see #42, or read [docs](https://example.com).\n";
    const preview = buildMarkdownRichPreview({ before: page, after: page }, repo, {
      filePath: "docs/guide.md",
      oldFilePath: "docs/guide.md",
      oldRefSHA: sha,
      newRefSHA: sha,
    });
    const template = document.createElement("template");
    template.innerHTML = preview.blocks.map((block) => block.unifiedHtml).join("");
    const [section, issue, external] = template.content.querySelectorAll("a");
    expect(section?.getAttribute("href")).toBe("#intro");
    expect(section?.hasAttribute("target")).toBe(false);
    expect(issue?.getAttribute("data-number")).toBe("42");
    expect(external?.getAttribute("href")).toBe("https://example.com");
  });
});
