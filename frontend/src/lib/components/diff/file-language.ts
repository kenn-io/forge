import { getFiletypeFromFileName, type SupportedLanguages } from "@pierre/diffs";

// Objective-C, Wolfram, and MATLAB all use .m, so the extension alone cannot
// pick a grammar. These checks follow GitHub Linguist's .m heuristics, in its
// order: Objective-C directives first, because C function pointers such as
// (*callback) also look like the start of a Wolfram comment.
const objectiveCPattern =
  /^\s*(@(interface|class|protocol|property|end|synchronised|selector|implementation)\b|#import\s+.+\.h[">])/m;
const wolframCommentStartPattern = /\(\*/;
const wolframCommentEndPattern = /\*\)$/m;
const matlabCommentPattern = /^\s*%/m;

// Picks the highlighting grammar for a file. The text decides only for .m;
// every other file uses Pierre's filename mapping. A diff carries only changed
// and context lines, so .m text without a clear sign stays Objective-C.
export function fileLanguage(path: string, text: string): SupportedLanguages {
  if (!path.endsWith(".m")) return getFiletypeFromFileName(path);
  if (objectiveCPattern.test(text)) return "objective-c";
  if (wolframCommentStartPattern.test(text) && wolframCommentEndPattern.test(text)) return "wolfram";
  if (matlabCommentPattern.test(text)) return "matlab";
  return "objective-c";
}
