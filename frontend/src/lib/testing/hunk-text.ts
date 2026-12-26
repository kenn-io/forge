import type { DiffFile } from "../api/types.js";

// The file as its hunks show it, with blank lines where the diff leaves gaps.
export function hunkText(file: DiffFile, side: "old" | "new"): string {
  const lines: string[] = [];
  for (const line of (file.hunks ?? []).flatMap((hunk) => hunk.lines ?? [])) {
    const number = side === "old" ? line.old_num : line.new_num;
    if (number != null) lines[number - 1] = line.content;
  }
  return Array.from(lines, (line) => line ?? "").join("\n");
}
