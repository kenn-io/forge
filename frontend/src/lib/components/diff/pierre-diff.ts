import { DEFAULT_VIRTUAL_FILE_METRICS, type FileContents, type FileDiffMetadata } from "@pierre/diffs";
import {
  appThemeType,
  debugPierreDiff,
  diffFileWithPatch as kitDiffFileWithPatch,
  parsePierreFileDiff as kitParsePierreFileDiff,
  parsePierreFileDiffWithContents as kitParsePierreFileDiffWithContents,
  patchPath,
  pierreDiffDebugEnabled,
  pierreFileContents,
  sparseContextMayDistortSyntax,
} from "@kenn-io/kit-ui/utils/pierre-diff";
import type { DiffFile } from "../../api/types.js";
import { syntaxHighlightingDisabledForAutomation } from "./pierre-worker-pool.js";

export {
  appThemeType,
  debugPierreDiff,
  patchPath,
  pierreDiffDebugEnabled,
  pierreFileContents,
  sparseContextMayDistortSyntax,
};

export function diffFileWithPatch(file: DiffFile): DiffFile {
  const normalized = kitDiffFileWithPatch(file);
  if (normalized.patch === file.patch) return file;
  return { ...file, patch: normalized.patch };
}

export function parsePierreFileDiff(
  file: DiffFile,
  options: { enableDemandContextExpansion?: boolean } = {},
): FileDiffMetadata | undefined {
  return kitParsePierreFileDiff(file, {
    ...options,
    disableSyntaxHighlighting: syntaxHighlightingDisabledForAutomation(),
  });
}

export function parsePierreFileDiffWithContents(
  file: DiffFile,
  contents: { oldFile: FileContents; newFile: FileContents },
): FileDiffMetadata | undefined {
  return kitParsePierreFileDiffWithContents(file, contents, {
    disableSyntaxHighlighting: syntaxHighlightingDisabledForAutomation(),
  });
}

// Pierre doesn't export its "line-info" hunk separator height.
const hunkSeparatorHeight = 32;

/**
 * Height Pierre will draw a file's diff body at, from the API hunks, so a file
 * that isn't built yet takes up the same room. Word wrap can only make it taller.
 */
export function estimatedDiffHeight(file: DiffFile, viewMode: "unified" | "split"): number {
  const { lineHeight, spacing } = DEFAULT_VIRTUAL_FILE_METRICS;
  const hunks = file.hunks ?? [];
  if (hunks.length === 0) return 0;

  let height = spacing * 2;
  let nextLine = 1;
  for (const [index, hunk] of hunks.entries()) {
    if (hunk.new_start > nextLine) {
      // The first separator has no gap above it.
      height += hunkSeparatorHeight + spacing * (index === 0 ? 1 : 2);
    }
    nextLine = hunk.new_start + hunk.new_count;
    height += rowCount(hunk.lines, viewMode) * lineHeight;
  }
  return height;
}

function rowCount(lines: DiffFile["hunks"][number]["lines"], viewMode: "unified" | "split"): number {
  // Pierre adds a "No newline at end of file" row under an unterminated last
  // line: one per side in unified view, one shared row in split view.
  const unterminated = lines.filter((line) => line.no_newline).length;
  if (viewMode === "unified") return lines.length + unterminated;

  // Split view puts each run of deletions beside the additions that follow it.
  let rows = 0;
  let deletions = 0;
  let additions = 0;
  for (const line of lines) {
    if (line.type === "delete") {
      deletions += 1;
    } else if (line.type === "add") {
      additions += 1;
    } else {
      rows += Math.max(deletions, additions) + 1;
      deletions = 0;
      additions = 0;
    }
  }
  return rows + Math.max(deletions, additions) + Math.min(unterminated, 1);
}
