import {
  buildMarkdownRichPreview as buildKitMarkdownRichPreview,
  type MarkdownAnchorTarget,
  type MarkdownRichPreview,
  type MarkdownRichPreviewBlock,
} from "@kenn-io/kit-ui/utils/markdown-rich-preview";
import type { DiffFile } from "../api/types.js";
import { splitFrontmatter } from "../api/docs/markdown.js";
import { extractMarkdownDefinitionLines, renderMarkdownBlocks, type RepoContext } from "./markdown.js";

export type { MarkdownRichPreview, MarkdownRichPreviewBlock };

export interface MarkdownRichPreviewOptions {
  splitOldLines?: readonly number[] | undefined;
  splitNewLines?: readonly number[] | undefined;
}

const FORGE_MARKDOWN_DATA_ATTRS = [
  "data-provider",
  "data-platform-host",
  "data-owner",
  "data-name",
  "data-repo-path",
  "data-number",
  "data-item-type",
  "data-external-url",
  "data-task-index",
];

export function buildMarkdownRichPreview(
  sides: { readonly before: string; readonly after: string },
  repo: RepoContext,
  options: MarkdownRichPreviewOptions = {},
): MarkdownRichPreview {
  return buildKitMarkdownRichPreview(fenceFrontmatter(sides), {
    renderer: {
      renderBlocks: (raw) => renderMarkdownBlocks(raw, repo),
      extractDefinitionLines: (raw) => extractMarkdownDefinitionLines(raw, repo),
    },
    allowedAttributes: FORGE_MARKDOWN_DATA_ATTRS,
    splitOldLines: options.splitOldLines,
    splitNewLines: options.splitNewLines,
  });
}

// Markdown reads front matter as a rule and a heading. Fencing it line for line
// keeps its changes visible and the comment anchors in place.
function fenceFrontmatter(sides: { readonly before: string; readonly after: string }) {
  const fence = (source: string) => {
    const { frontmatter, body } = splitFrontmatter(source);
    return frontmatter === null ? source : `~~~yaml\n${frontmatter}\n~~~\n${body}`;
  };
  return { before: fence(sides.before), after: fence(sides.after) };
}

// A line outside every hunk is unchanged, so it sits on both sides. A comment there
// has to split a list on both, or the unchanged list reads as changed.
export function withUnchangedCounterparts(
  hunks: DiffFile["hunks"] | null,
  targets: readonly MarkdownAnchorTarget[],
): MarkdownAnchorTarget[] {
  return targets.flatMap((target) => {
    const old = target.side === "old";
    let shift = 0;
    for (const hunk of hunks ?? []) {
      if (hunk.lines?.some((line) => (old ? line.old_num : line.new_num) === target.line)) return [target];
      const end = old ? hunk.old_start + hunk.old_count : hunk.new_start + hunk.new_count;
      if (end <= target.line) shift += hunk.new_count - hunk.old_count;
    }
    return [target, { side: old ? "new" : "old", line: old ? target.line + shift : target.line - shift }];
  });
}
