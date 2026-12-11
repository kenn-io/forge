import type { FileContents, FileDiffMetadata } from "@pierre/diffs";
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
