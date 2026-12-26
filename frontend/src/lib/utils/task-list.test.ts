import { describe, expect, it } from "vite-plus/test";
import { renderMarkdownSync } from "./markdown.js";
import { listTaskItems, moveTaskListItem, toggleTaskListItem } from "./task-list.js";

interface RenderedTask {
  index: number;
  label: string;
  checked: boolean;
}

// The checkboxes a reader can click, labelled by their own first line of text.
function renderedTasks(source: string): RenderedTask[] {
  const root = document.createElement("div");
  root.innerHTML = renderMarkdownSync(source, undefined, { interactiveTasks: true, collapseSingleLineBreaks: true });
  return [...root.querySelectorAll<HTMLInputElement>("input[data-task-index]")].map((box) => ({
    index: Number(box.dataset["taskIndex"]),
    label: (box.closest("label")?.nextSibling?.textContent ?? "").trim().split("\n")[0]!,
    checked: box.checked,
  }));
}

function moveRendered(source: string, from: string, to: string): string {
  const indexOf = (label: string) => {
    const task = renderedTasks(source).find((candidate) => candidate.label === label);
    if (!task) throw new Error(`no rendered task ${label}`);
    return task.index;
  };
  return moveTaskListItem(source, indexOf(from), indexOf(to));
}

describe("rendered checkboxes and their source", () => {
  const bodies: [name: string, source: string, labels: string[]][] = [
    ["multi-line comment", "<!--\n- [ ] sample\n-->\n\n- [ ] one\n- [ ] two", ["one", "two"]],
    ["single-line comment", "<!-- - [ ] sample -->\n- [ ] one\n- [ ] two", ["one", "two"]],
    ["comment with blank lines", "<!--\n\n- [ ] sample\n\n-->\n- [ ] one\n- [x] two", ["one", "two"]],
    ["comment between items", "- [ ] one\n<!--\n- [ ] sample\n-->\n- [ ] two", ["one", "two"]],
    ["comment inside an item", "- [ ] one\n  <!--\n  - [ ] sample\n  -->\n- [ ] two", ["one", "two"]],
    ["unclosed comment", "- [ ] one\n- [ ] two\n\n<!--\n- [ ] sample", ["one", "two"]],
    ["tasks in and after a details block", "<details>\n\n- [ ] one\n\n</details>\n\n- [ ] two", ["one", "two"]],
    ["sample in a raw HTML block", "<div>\n- [ ] sample\n</div>\n\n- [ ] one\n- [ ] two", ["one", "two"]],
    ["fenced code", "```\n- [ ] sample\n```\n- [ ] one\n- [ ] two", ["one", "two"]],
    ["fenced code in an item", "- [ ] one\n  ```\n  - [ ] sample\n  ```\n- [ ] two", ["one", "two"]],
    ["indented code", "    - [ ] sample\n\n- [ ] one\n- [ ] two", ["one", "two"]],
    ["indented code in an item", "- [ ] one\n\n      - [ ] sample\n\n- [ ] two", ["one", "two"]],
    ["blockquote", "> - [ ] quoted\n\n- [ ] one\n- [ ] two", ["one", "two"]],
    ["blockquote in an item", "- [ ] one\n  > - [ ] quoted\n- [ ] two", ["one", "two"]],
    ["empty checkbox", "- [ ]\n- [ ] one\n- [ ] two", ["one", "two"]],
    ["tab after the checkbox", "- [ ]\tsample\n- [ ] one\n- [ ] two", ["one", "two"]],
    ["checkbox as indented code", "-      [ ] sample\n- [ ] one\n- [ ] two", ["one", "two"]],
    ["nested items", "- [ ] one\n  - [x] two\n    - [ ] three\n- [ ] four", ["one", "two", "three", "four"]],
    ["nested under a plain item", "- plain\n  - [ ] one\n  - [ ] two", ["one", "two"]],
    [
      "list markers sharing a line",
      "- - [ ] one\n  - [ ] two\n- [ ] - [ ] three\n- [ ] four",
      ["one", "two", "- [ ] three", "four"],
    ],
    ["tab indentation", "- [ ] one\n\t- [ ] two\n-\t[ ] three", ["one", "two", "three"]],
    ["ordered items", "1. [ ] one\n2. [x] two\n10) [ ] three", ["one", "two", "three"]],
    ["comment that swallows the next item", "- [ ] one\n- [ ] two\nmore\n  <!--\n- [ ] sample\n-->", ["one", "two"]],
    [
      "text after an item's comment",
      "- [ ] one\n- [ ] two\n  <!-- note -->\n**Next**\n- [ ] three",
      ["one", "two", "three"],
    ],
    ["blank lines between items", "- [ ] one\n\n  more\n\n\n- [ ] two", ["one", "two"]],
    ["unindented continuation line", "- [ ] one\nmore\n- [ ] two", ["one", "two"]],
    ["heading after an item", "- [ ] one\n## Next\n- [ ] two", ["one", "two"]],
    ["CRLF", "<!--\r\n- [ ] sample\r\n-->\r\n- [ ] one\r\n  - [ ] two\r\n", ["one", "two"]],
    [
      "Unicode",
      "\u{1F680} caf\u00e9\n\n- [ ] \u{1F680} \u65e5\u672c\n- [ ] e\u0301t\u00e9",
      ["\u{1F680} \u65e5\u672c", "e\u0301t\u00e9"],
    ],
  ];

  it.each(bodies)("toggles only the clicked item: %s", (_name, source, labels) => {
    const before = renderedTasks(source);
    expect(before.map((task) => task.label)).toEqual(labels);
    for (const clicked of before) {
      const saved = toggleTaskListItem(source, clicked.index);
      expect(renderedTasks(saved)).toEqual(
        before.map((task) => (task === clicked ? { ...task, checked: !task.checked } : task)),
      );
      // One checkbox character changes and nothing else.
      expect(saved).toHaveLength(source.length);
      expect(saved.split("").filter((char, i) => char !== source[i])).toEqual([clicked.checked ? " " : "x"]);
    }
  });
});

describe("listTaskItems", () => {
  it("returns an empty list for empty input", () => {
    expect(listTaskItems("")).toEqual([]);
  });

  it("returns an empty list when there are no tasks", () => {
    expect(listTaskItems("plain prose\nno tasks here")).toEqual([]);
  });

  it("captures index, checked state, and line number in document order", () => {
    const src = [
      "intro line",
      "- [ ] first",
      "  text",
      "- [x] second",
      "* [X] third (uppercase)",
      "1. [ ] fourth (ordered)",
      "2) [x] fifth (ordered with paren)",
    ].join("\n");
    expect(listTaskItems(src)).toMatchObject([
      { index: 0, checked: false, line: 1 },
      { index: 1, checked: true, line: 3 },
      { index: 2, checked: true, line: 4 },
      { index: 3, checked: false, line: 5 },
      { index: 4, checked: true, line: 6 },
    ]);
  });

  it("keeps a longer fence open across shorter inner fences", () => {
    // A 4-backtick fence is allowed to contain a literal 3-backtick
    // line; the close fence must match the opener's char and have at
    // least as many backticks. Without this rule, the inner ``` would
    // prematurely close the block and the second `[ ] inside` would
    // wrongly count as a task, shifting indices for the real task.
    const src = ["````", "```", "- [ ] inside fenced block", "```", "````", "- [ ] real task after fence"].join("\n");
    expect(listTaskItems(src)).toMatchObject([{ index: 0, checked: false, line: 5 }]);
  });

  it("does not treat 4-space-indented fence syntax as a real fence", () => {
    // CommonMark: at top level, 4+ leading spaces means indented code,
    // even if the rest of the line is `` ``` ``. The `` ``` `` inside
    // the indented block must NOT open a fence — if it did, the real
    // task that follows would be hidden inside the bogus fenced
    // block and the index would drift.
    const src = ["    ```", "    - [ ] indented code line", "    ```", "- [ ] real task after indented code"].join(
      "\n",
    );
    expect(listTaskItems(src)).toMatchObject([{ index: 0, checked: false, line: 3 }]);
  });

  it("does not close a backtick fence with a tilde fence", () => {
    const src = [
      "```",
      "- [ ] inside backtick fence",
      "~~~",
      "- [ ] still inside backtick fence",
      "```",
      "- [ ] real task after fence",
    ].join("\n");
    expect(listTaskItems(src)).toMatchObject([{ index: 0, checked: false, line: 5 }]);
  });

  it("ignores task-shaped lines inside fenced code blocks", () => {
    const src = ["- [ ] real one", "```", "- [ ] not a task", "- [x] also fenced", "```", "- [x] real two"].join("\n");
    expect(listTaskItems(src)).toMatchObject([
      { index: 0, checked: false, line: 0 },
      { index: 1, checked: true, line: 5 },
    ]);
  });

  it("handles indented (nested) task list items", () => {
    const src = "- [ ] outer\n  - [x] inner";
    expect(listTaskItems(src)).toMatchObject([
      { index: 0, checked: false, line: 0 },
      { index: 1, checked: true, line: 1 },
    ]);
  });

  it("skips task-shaped lines inside indented code blocks", () => {
    // Top-level indented (4-space) code block. Marked treats this
    // as a code block, so the inner `- [ ]` is plain text, not a
    // task. listTaskItems must agree.
    const src = ["    - [ ] in indented code block", "    - [x] still in code block", "", "- [ ] real task"].join("\n");
    expect(listTaskItems(src)).toMatchObject([{ index: 0, checked: false, line: 3 }]);
  });

  it("treats tab-indented task-shaped lines at top level as code", () => {
    const src = "\t- [ ] tab indented\n- [ ] real task";
    expect(listTaskItems(src)).toMatchObject([{ index: 0, checked: false, line: 1 }]);
  });

  it("rejects checkbox markers without a trailing space (matches marked)", () => {
    // Marked treats `- [ ]nospace` as plain text, not a task — the
    // source helper must agree or data-task-index would drift.
    const src = "- [ ]nospace\n- [ ] withspace";
    expect(listTaskItems(src)).toMatchObject([{ index: 0, checked: false, line: 1 }]);
  });

  it("keeps nested task items inside a list (not as code blocks)", () => {
    // The 4-space indent here is continuation of the list, NOT
    // a code block — list context preserves the nesting rules.
    const src = "- [ ] outer\n    - [ ] inner";
    expect(listTaskItems(src)).toMatchObject([
      { index: 0, checked: false, line: 0 },
      { index: 1, checked: false, line: 1 },
    ]);
  });
});

describe("toggleTaskListItem", () => {
  it("flips an unchecked box to checked", () => {
    expect(toggleTaskListItem("- [ ] a", 0)).toBe("- [x] a");
  });

  it("flips a checked box to unchecked", () => {
    expect(toggleTaskListItem("- [x] a", 0)).toBe("- [ ] a");
  });

  it("normalizes uppercase X to space when unchecking", () => {
    expect(toggleTaskListItem("- [X] a", 0)).toBe("- [ ] a");
  });

  it("returns source unchanged when the index is out of range", () => {
    expect(toggleTaskListItem("- [ ] a", 5)).toBe("- [ ] a");
  });

  it("returns source unchanged when the index is negative", () => {
    expect(toggleTaskListItem("- [ ] a", -1)).toBe("- [ ] a");
  });

  it("toggles only the targeted item and leaves others intact", () => {
    const src = "- [ ] first\n- [ ] second\n- [x] third";
    expect(toggleTaskListItem(src, 1)).toBe("- [ ] first\n- [x] second\n- [x] third");
  });

  it("preserves line content after the checkbox", () => {
    const src = "- [ ] item with **bold** and `code`";
    expect(toggleTaskListItem(src, 0)).toBe("- [x] item with **bold** and `code`");
  });

  it("ignores task-shaped lines inside fenced code blocks when counting", () => {
    const src = ["- [ ] outer one", "```", "- [ ] fenced", "```", "- [ ] outer two"].join("\n");
    const out = toggleTaskListItem(src, 1);
    // index 1 is "outer two", not the fenced line
    expect(out).toBe(["- [ ] outer one", "```", "- [ ] fenced", "```", "- [x] outer two"].join("\n"));
  });

  it("supports ordered-list task markers", () => {
    expect(toggleTaskListItem("1. [ ] step one", 0)).toBe("1. [x] step one");
  });

  it("supports ordered-list task markers using ')' (CommonMark)", () => {
    // marked accepts `1)` as an ordered-list marker, so the source
    // helpers must too — otherwise data-task-index would drift.
    expect(toggleTaskListItem("1) [ ] step one", 0)).toBe("1) [x] step one");
  });

  it("does not flip task-shaped lines inside indented code blocks", () => {
    const src = ["    - [ ] in indented code block", "- [ ] real task"].join("\n");
    // Index 0 is the real task on line 1, not the code-block line.
    expect(toggleTaskListItem(src, 0)).toBe(["    - [ ] in indented code block", "- [x] real task"].join("\n"));
  });

  it("supports nested task items by document order", () => {
    const src = "- [ ] outer\n  - [ ] inner";
    expect(toggleTaskListItem(src, 1)).toBe("- [ ] outer\n  - [x] inner");
  });
});

describe("moveTaskListItem", () => {
  it("refuses equal indentation at different list depths", () => {
    const source = "  - [ ] A\n\n## Next\n- [ ] B\n  - [ ] C";
    expect(moveTaskListItem(source, 0, 2, "before")).toBe(source);
  });

  it("allows a drop immediately before a commented item", () => {
    const source = "- [ ] A\n- [ ] B\n- [ ] C <!-- note -->";
    expect(moveTaskListItem(source, 0, 2, "before")).toBe("- [ ] B\n- [ ] A\n- [ ] C <!-- note -->");
  });

  it("preserves blank lines when dropping in the current gap", () => {
    const source = "- [ ] A\n\n- [ ] B";
    expect(moveTaskListItem(source, 1, 0, "after")).toBe(source);
    expect(moveTaskListItem(source, 0, 1, "before")).toBe(source);
  });

  it("drops before the first subtask of the next parent", () => {
    const source = "- [ ] A\n  - [ ] One\n- [ ] B\n  - [ ] Two";
    expect(moveTaskListItem(source, 1, 3, "before")).toBe("- [ ] A\n- [ ] B\n  - [ ] One\n  - [ ] Two");
  });

  it("drops after the last subtask of the previous parent", () => {
    const source = "- [ ] A\n  - [ ] One\n- [ ] B\n  - [ ] Two";
    expect(moveTaskListItem(source, 3, 1, "after")).toBe("- [ ] A\n  - [ ] One\n  - [ ] Two\n- [ ] B");
  });

  it("drops after a whole task block when dragging upward", () => {
    const source = "- [ ] Verify\n  - [ ] Linux\n- [ ] Publish\n- [ ] Prepare";
    expect(moveTaskListItem(source, 3, 0, "after")).toBe("- [ ] Verify\n  - [ ] Linux\n- [ ] Prepare\n- [ ] Publish");
  });

  it("refuses a drop above a subtask even when its parent is at the dragged task's level", () => {
    const source = "- [ ] Prepare\n- [ ] Verify\n  - [ ] Linux";
    expect(moveTaskListItem(source, 0, 2, "before")).toBe(source);
  });

  it("moves an item downward to a later position", () => {
    const src = "- [ ] A\n- [ ] B\n- [ ] C";
    expect(moveTaskListItem(src, 0, 2)).toBe("- [ ] B\n- [ ] C\n- [ ] A");
  });

  it("moves an item upward to an earlier position", () => {
    const src = "- [ ] A\n- [ ] B\n- [ ] C";
    expect(moveTaskListItem(src, 2, 0)).toBe("- [ ] C\n- [ ] A\n- [ ] B");
  });

  it("swaps two adjacent items", () => {
    const src = "- [ ] A\n- [ ] B\n- [ ] C";
    expect(moveTaskListItem(src, 0, 1)).toBe("- [ ] B\n- [ ] A\n- [ ] C");
    expect(moveTaskListItem(src, 1, 0)).toBe("- [ ] B\n- [ ] A\n- [ ] C");
  });

  it("returns source unchanged when from === to", () => {
    const src = "- [ ] A\n- [ ] B";
    expect(moveTaskListItem(src, 0, 0)).toBe(src);
  });

  it("returns source unchanged when an index is out of range", () => {
    const src = "- [ ] A\n- [ ] B";
    expect(moveTaskListItem(src, 0, 5)).toBe(src);
    expect(moveTaskListItem(src, 5, 0)).toBe(src);
    expect(moveTaskListItem(src, -1, 0)).toBe(src);
  });

  it("preserves checked state of the moved item", () => {
    const src = "- [ ] A\n- [x] B\n- [ ] C";
    expect(moveTaskListItem(src, 1, 0)).toBe("- [x] B\n- [ ] A\n- [ ] C");
  });

  it("preserves non-task content between task items", () => {
    const src = "- [ ] A\n\nsome prose\n\n- [ ] B\n- [ ] C";
    expect(moveTaskListItem(src, 0, 2)).toBe("\nsome prose\n\n- [ ] B\n- [ ] C\n- [ ] A");
  });

  it.each([
    [
      "unindented continuation, moving down",
      "- [ ] Prepare staging\n- [ ] Delete old backups\nonly after sign-off\n- [ ] Publish release",
      "Delete old backups",
      "Publish release",
      "- [ ] Prepare staging\n- [ ] Publish release\n- [ ] Delete old backups\nonly after sign-off",
    ],
    [
      "unindented continuation of the target",
      "- [ ] A\n- [ ] B\nmore B\n- [ ] C",
      "A",
      "B",
      "- [ ] B\nmore B\n- [ ] A\n- [ ] C",
    ],
    [
      "unindented continuation, moving up",
      "- [ ] A\n- [ ] B\n- [ ] C\nmore C",
      "C",
      "A",
      "- [ ] C\nmore C\n- [ ] A\n- [ ] B",
    ],
    [
      "unindented continuation of a nested item",
      "- [ ] A\n  - [ ] A1\nmore A1\n  - [ ] A2\n- [ ] B",
      "A1",
      "A2",
      "- [ ] A\n  - [ ] A2\n  - [ ] A1\nmore A1\n- [ ] B",
    ],
    ["heading right after an item", "- [ ] A\n- [ ] B\n## Next", "A", "B", "- [ ] B\n- [ ] A\n## Next"],
    [
      "comment above",
      "<!--\n- [ ] sample\n-->\n- [ ] A\n- [ ] B",
      "A",
      "B",
      "<!--\n- [ ] sample\n-->\n- [ ] B\n- [ ] A",
    ],
    [
      "comment between two lists",
      "- [ ] A\n<!--\n- [ ] sample\n-->\n- [ ] B",
      "A",
      "B",
      "<!--\n- [ ] sample\n-->\n- [ ] B\n- [ ] A",
    ],
    [
      "comment in an item outside the move",
      "- [ ] A\n  <!-- note -->\n- [ ] B\n- [ ] C",
      "B",
      "C",
      "- [ ] A\n  <!-- note -->\n- [ ] C\n- [ ] B",
    ],
    ["CRLF without a final newline", "- [ ] A\r\nmore A\r\n- [ ] B", "B", "A", "- [ ] B\r\n- [ ] A\r\nmore A"],
    ["ordered items", "1. [ ] A\nmore A\n2. [ ] B", "A", "B", "2. [ ] B\n1. [ ] A\nmore A"],
  ])("moves whole rendered items: %s", (_name, source, from, to, want) => {
    expect(moveRendered(source, from, to)).toBe(want);
  });

  it.each([
    // Only "sample" is inside the comment, but its item ends before the "-->".
    ["the target opens a comment", "- [ ] A\n- [ ] B\nonly after sign-off\n  <!--\n- [ ] sample\n-->", "A", "B"],
    // GitHub ends B at the comment, so A would land under "Next".
    ["the target holds a comment", "- [ ] A\n- [ ] B\n  <!-- note -->\n**Next**\n- [ ] C", "A", "B"],
    ["the moved item holds a comment", "- [ ] A <!-- note -->\n- [ ] B", "A", "B"],
    ["a plain item it crosses holds a comment", "- [ ] A\n- plain\n  <!-- note -->\n- [ ] B", "A", "B"],
    ["the target holds an HTML block", "- [ ] A\n- [ ] B\n  <div>note</div>\n- [ ] C", "A", "B"],
    ["the target quotes an HTML block", "- [ ] A\n- [ ] B\n  > <div>note</div>\n- [ ] C", "A", "B"],
    // The heading ends B's text, so "note" is its own paragraph. Directly
    // after A it would read as part of A.
    ["a following paragraph would join the moved item", "- [ ] A\n- [ ] B\n  # Done\nnote", "A", "B"],
    // Only an ordered item numbered 1 can directly follow a paragraph, so B
    // would stop being a task.
    ["the moved item would become prose", "Steps:\n1. [ ] A\n2. [ ] B", "B", "A"],
    // The first line of A also opens the bullet that holds B.
    ["the item shares its line with an outer bullet", "- - [ ] A\n  - [ ] B\n- - [ ] C", "A", "C"],
  ])("leaves the body alone when %s", (_name, source, from, to) => {
    expect(moveRendered(source, from, to)).toBe(source);
  });

  it("skips fenced task-shaped lines when counting", () => {
    const src = ["- [ ] real one", "```", "- [ ] fenced", "```", "- [ ] real two", "- [ ] real three"].join("\n");
    expect(moveTaskListItem(src, 0, 2)).toBe(
      ["```", "- [ ] fenced", "```", "- [ ] real two", "- [ ] real three", "- [ ] real one"].join("\n"),
    );
  });

  it("carries continuation lines along with the moved task", () => {
    const src = ["- [ ] first", "- [ ] second", "  continued text", "  more continuation", "- [ ] third"].join("\n");
    expect(moveTaskListItem(src, 1, 2)).toBe(
      ["- [ ] first", "- [ ] third", "- [ ] second", "  continued text", "  more continuation"].join("\n"),
    );
  });

  it("carries nested sub-task children along with the moved task", () => {
    const src = ["- [ ] outer first", "  - [ ] inner a", "  - [ ] inner b", "- [ ] outer second"].join("\n");
    // Move outer-first (index 0) to outer-second's slot (index 3).
    expect(moveTaskListItem(src, 0, 3)).toBe(
      ["- [ ] outer second", "- [ ] outer first", "  - [ ] inner a", "  - [ ] inner b"].join("\n"),
    );
  });

  it("does not see indented-code task-shaped lines as targets", () => {
    const src = ["    - [ ] in indented code block", "- [ ] real first", "- [ ] real second"].join("\n");
    expect(moveTaskListItem(src, 0, 1)).toBe(
      ["    - [ ] in indented code block", "- [ ] real second", "- [ ] real first"].join("\n"),
    );
  });

  it("returns source unchanged when dragging a task onto its own nested child", () => {
    const src = "- [ ] outer\n  - [ ] inner\n- [ ] sibling";
    // index 0 is outer, index 1 is inner. inner sits inside outer's
    // block, so moving outer to land on inner is a no-op.
    expect(moveTaskListItem(src, 0, 1)).toBe(src);
  });

  it("rejects cross-hierarchy moves between different indent levels", () => {
    const src = ["- [ ] outer", "  - [ ] inner", "- [ ] another outer"].join("\n");
    // inner (index 1, indent 2) onto outer (index 0, indent 0) —
    // different indents, refuse the move so we don't reparent it.
    expect(moveTaskListItem(src, 1, 0)).toBe(src);
    // Same direction: outer onto inner — also rejected.
    expect(moveTaskListItem(src, 2, 1)).toBe(src);
  });

  it("allows moves between same-level siblings under different parents", () => {
    // Both nested tasks live at indent 2 — even though they sit
    // under different parents, the moved indentation matches so
    // the markdown structure stays well-formed.
    const src = ["- [ ] outer A", "  - [ ] child A1", "- [ ] outer B", "  - [ ] child B1"].join("\n");
    // child A1 (index 1) to child B1 (index 3) — same indent.
    expect(moveTaskListItem(src, 1, 3)).toBe(
      ["- [ ] outer A", "- [ ] outer B", "  - [ ] child B1", "  - [ ] child A1"].join("\n"),
    );
  });

  it("carries blank-separated continuation paragraphs along with the task", () => {
    // Markdown allows a list item's body to span blank-separated
    // paragraphs as long as continuation stays indented. moveTask
    // must drag the whole multi-paragraph item together.
    const src = ["- [ ] first", "", "  paragraph two of first", "- [ ] second"].join("\n");
    expect(moveTaskListItem(src, 0, 1)).toBe(
      ["- [ ] second", "- [ ] first", "", "  paragraph two of first"].join("\n"),
    );
  });

  it("preserves blank lines and prose outside the moved block", () => {
    const src = ["Intro line", "", "- [ ] A", "- [ ] B", "  with continuation", "", "Trailing prose"].join("\n");
    // Move A (index 0) to B's slot (index 1). B carries its
    // continuation; A becomes a single-line block.
    expect(moveTaskListItem(src, 0, 1)).toBe(
      ["Intro line", "", "- [ ] B", "  with continuation", "- [ ] A", "", "Trailing prose"].join("\n"),
    );
  });
});
