// kit-ui-check-ignore: token types only; rendering and sanitizing stay in markdown.ts
import type { Tokens } from "marked";
import { lexMarkdown } from "./markdown.js";

// Source positions of the task-list items renderMarkdown makes interactive.
// They come from the renderer's own lexer, so a task's data-task-index and
// its place in the source cannot disagree about what counts as a task.

// Every list marker that opens on the task's line, then its checkbox. The
// first group is what precedes the task's own marker.
const LIST_MARKER = String.raw`(?:[-*+]|\d{1,9}[.)])[\t ]+`;
const TASK_LINE = new RegExp(String.raw`^(([\t ]*(?:${LIST_MARKER})*)${LIST_MARKER}\[)([ xX])\]`);
const COMMENT_MARKER = /<!--|-->/;
const LINE_BREAK = /\r\n|\r|\n/g;

export interface TaskItem {
  // Zero-based index of this task in document order.
  index: number;
  // Whether the checkbox is currently checked.
  checked: boolean;
  // Line number (zero-based) where the checkbox lives.
  line: number;
  // First line after the item, counting its continuation lines and nested
  // items but not the blank lines that separate it from what follows.
  endLine: number;
  // Column of the character between the checkbox brackets.
  checkboxColumn: number;
  // Text before the item's own list marker.
  indent: string;
}

function lineBreakCount(raw: string): number {
  return raw.match(LINE_BREAK)?.length ?? 0;
}

interface TaskSource {
  tasks: TaskItem[];
  // First line of every block inside a list item that holds an HTML block or
  // a comment marker.
  htmlLines: number[];
}

function holdsHtmlBlock(token: Tokens.Generic): boolean {
  if (token.type === "html" && token["block"] === true) return true;
  const children = (token["items"] ?? token.tokens ?? []) as Tokens.Generic[];
  return children.some(holdsHtmlBlock);
}

// A token's raw text covers whole source lines, and marked keeps one line of
// item text per source line, so line numbers survive nesting even though the
// indentation does not. Blockquotes are not entered: the renderer leaves
// their checkboxes disabled and gives them no index.
function collectTasks(
  tokens: Tokens.Generic[],
  startLine: number,
  lines: string[],
  { tasks, htmlLines }: TaskSource,
  inItem = false,
): void {
  let line = startLine;
  for (const token of tokens) {
    if (token.type === "list") {
      let itemLine = line;
      for (const item of (token as Tokens.List).items) {
        if (item.task) {
          const [, prefix, indent, mark] = lines[itemLine]!.match(TASK_LINE)!;
          tasks.push({
            index: tasks.length,
            checked: mark !== " ",
            line: itemLine,
            endLine: itemLine + lineBreakCount(item.raw.trimEnd()) + 1,
            checkboxColumn: prefix!.length,
            indent: indent!,
          });
        }
        collectTasks(item.tokens, itemLine, lines, { tasks, htmlLines }, true);
        itemLine += lineBreakCount(item.raw);
      }
    } else if (inItem && (COMMENT_MARKER.test(token.raw) || holdsHtmlBlock(token))) {
      htmlLines.push(line);
    }
    line += lineBreakCount(token.raw);
  }
}

function parseTasks(source: string): TaskSource {
  const parsed: TaskSource = { tasks: [], htmlLines: [] };
  collectTasks(lexMarkdown(source), 0, source.split(LINE_BREAK), parsed);
  return parsed;
}

export function listTaskItems(source: string): TaskItem[] {
  return parseTasks(source).tasks;
}

function joinLines(lines: string[], source: string): string {
  const breaks = source.match(LINE_BREAK) ?? [];
  return lines.map((line, i) => line + (breaks[i] ?? "")).join("");
}

// The line of the innermost task that each line belongs to.
function taskLineOwners(tasks: TaskItem[], lineCount: number): (number | undefined)[] {
  const owners = new Array<number | undefined>(lineCount).fill(undefined);
  for (const task of tasks) owners.fill(task.line, task.line, task.endLine);
  return owners;
}

// Returns a new source string with the Nth task-list item moved to
// the position currently occupied by the Mth task-list item, or to
// the specified side of that item for a drag and drop. The
// moved item carries its continuation lines and nested sub-tasks
// with it. The source is returned unchanged when either index is out
// of range, when they're equal, when an item in the way holds HTML, or
// when the move would change which task some other text belongs to.
export function moveTaskListItem(source: string, fromIndex: number, toIndex: number, side?: "before" | "after"): string {
  const { tasks, htmlLines } = parseTasks(source);
  const from = tasks[fromIndex];
  let to = tasks[toIndex];
  if (!from || !to) return source;
  // Refuse cross-hierarchy moves: dropping a nested item onto a
  // top-level sibling (or vice versa) would silently change the
  // markdown structure — the moved block keeps its original indent
  // and would reparent or orphan itself. Only same-indent moves
  // (true siblings under the same parent list) are allowed. An item
  // that shares its line with an outer bullet cannot move alone.
  if (from.indent !== to.indent || from.indent.trim() !== "") return source;
  // A drop between siblings belongs after the whole preceding block,
  // even when its last checkbox is a descendant.
  if (fromIndex < toIndex && side === "before") {
    to = tasks.findLast((task) => task.index < toIndex && task.indent === from.indent);
  } else if (fromIndex > toIndex && side === "after") {
    const end = to.endLine;
    to = tasks.find((task) => task.line >= end && task.indent === from.indent);
  }
  if (!to) return source;
  // Refuse no-ops: dragging a task onto something inside its own
  // block would either be a no-op or self-overlap, both of which we
  // pass through unchanged.
  if (to.line >= from.line && to.line < from.endLine) return source;

  // Marked and the providers disagree about where an item with a comment or
  // an HTML block ends, so a move past one could land inside the comment or
  // take text the provider shows outside the item.
  const firstLine = Math.min(from.line, to.line);
  const endLine = Math.max(from.endLine, to.endLine);
  if (htmlLines.some((line) => line >= firstLine && line < endLine)) return source;

  const lines = source.split(LINE_BREAK);
  const original = lines.map((_, i) => i);
  const moved = original.slice(from.line, from.endLine);
  const rest = [...original.slice(0, from.line), ...original.slice(from.endLine)];
  // Where to insert depends on direction: moving down lands the block
  // where the target block ended (minus the removed block's length);
  // moving up lands it where the target block started.
  const insertAt = from.line < to.line ? to.endLine - moved.length : to.line;
  const order = [...rest.slice(0, insertAt), ...moved, ...rest.slice(insertAt)];
  const result = joinLines(
    order.map((line) => lines[line]!),
    source,
  );

  // New neighbours can change how a line parses: a paragraph can be absorbed
  // by the item now above it, or an ordered item can stop being a list item.
  const before = taskLineOwners(tasks, lines.length);
  const after = taskLineOwners(listTaskItems(result), lines.length);
  const keepsOwners = order.every((line, i) => {
    const owner = after[i];
    return lines[line]!.trim() === "" || before[line] === (owner === undefined ? undefined : order[owner]);
  });
  return keepsOwners ? result : source;
}

// Returns a new source string with the Nth task-list checkbox toggled.
// If `index` is out of range, the source is returned unchanged.
export function toggleTaskListItem(source: string, index: number): string {
  const task = listTaskItems(source)[index];
  if (!task) return source;
  const lines = source.split(LINE_BREAK);
  const line = lines[task.line]!;
  lines[task.line] =
    line.slice(0, task.checkboxColumn) + (task.checked ? " " : "x") + line.slice(task.checkboxColumn + 1);
  return joinLines(lines, source);
}
