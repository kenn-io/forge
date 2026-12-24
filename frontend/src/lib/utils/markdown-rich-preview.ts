import {
  buildMarkdownRichPreview as buildKitMarkdownRichPreview,
  type MarkdownAnchorTarget,
  type MarkdownRichPreview,
  type MarkdownRichPreviewBlock,
} from "@kenn-io/kit-ui/utils/markdown-rich-preview";
import type { DiffFile } from "../api/types.js";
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
  source: DiffFile | { readonly before: string; readonly after: string },
  repo: RepoContext,
  options: MarkdownRichPreviewOptions = {},
): MarkdownRichPreview {
  return buildKitMarkdownRichPreview(source, {
    renderer: {
      renderBlocks: (raw) => renderMarkdownBlocks(raw, repo),
      extractDefinitionLines: (raw) => extractMarkdownDefinitionLines(raw, repo),
    },
    allowedAttributes: FORGE_MARKDOWN_DATA_ATTRS,
    splitOldLines: options.splitOldLines,
    splitNewLines: options.splitNewLines,
  });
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
