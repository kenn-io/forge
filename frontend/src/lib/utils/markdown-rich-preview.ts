import {
  buildMarkdownRichPreview as buildKitMarkdownRichPreview,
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
  source: DiffFile,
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
