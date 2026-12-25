import { describe, expect, it } from "vite-plus/test";
import { summarizeMarkdownBody } from "./markdown-excerpt.js";

describe("summarizeMarkdownBody", () => {
  it("returns empty string for empty or whitespace-only input", () => {
    expect(summarizeMarkdownBody("")).toBe("");
    expect(summarizeMarkdownBody("   \n\t  ")).toBe("");
    expect(summarizeMarkdownBody(null)).toBe("");
    expect(summarizeMarkdownBody(undefined)).toBe("");
  });

  it("drops the marker line of a GitHub note", () => {
    expect(summarizeMarkdownBody("> [!NOTE]\r\n> Read this.\r\n\r\n> [!tip]\n> Try that.")).toBe(
      "Read this. Try that.",
    );
  });

  it("strips HTML comments, fenced code blocks, images, and markdown formatting", () => {
    const raw = [
      "<!-- Describe your changes here -->",
      "## Summary",
      "",
      "This PR sets **cache-pool** to `default-tier` in `region-a` and fixes `snake_case_name`.",
      "",
      "- [x] Updates [the client](https://example.com/client)",
      "- [ ] Keeps ![screenshot](https://example.com/shot.png) out of the summary",
      "",
      "```go",
      'func main() { fmt.Println("ignore code") }',
      "```",
      "",
      "> Quoted note with _emphasis_ and ~~old~~ text.",
    ].join("\n");

    expect(summarizeMarkdownBody(raw, 400)).toBe(
      "Summary This PR sets cache-pool to default-tier in region-a and fixes snake_case_name. Updates the client Keeps out of the summary Quoted note with emphasis and old text.",
    );
  });

  it.each([
    ["Replace `Result<Error>` with `Result<Value>`.", "Replace Result<Error> with Result<Value>."],
    ["Use `<Button>` not `<a>`", "Use <Button> not <a>"],
    ["<b>It's</b> `Vec<T>` and <i>more</i>", "It's Vec<T> and more"],
  ])("keeps types and tags inside code: %s", (raw, expected) => {
    expect(summarizeMarkdownBody(raw)).toBe(expected);
  });

  it("keeps types inside code marked with several backticks", () => {
    expect(summarizeMarkdownBody("Return ``Result<Error>`` early")).toContain("Result<Error>");
  });

  it.each([
    "A stray ` tick\n\n<b>bold</b> and `code`",
    "A stray ` tick\r\n\r\n<b>bold</b> and `code`",
    "\\`<b>not code</b>\\`",
    "`` <b>unmatched</b> `",
  ])("still removes tags outside code: %j", (raw) => {
    expect(summarizeMarkdownBody(raw)).not.toContain("<");
  });

  it("truncates cleanly at a word boundary with an ellipsis", () => {
    const raw =
      "First sentence describes the architecture change in detail so the hover card stays compact and readable.";
    const summary = summarizeMarkdownBody(raw, 55);
    expect(summary).toBe("First sentence describes the architecture change in…");
  });

  it("never splits an emoji at the limit", () => {
    expect(summarizeMarkdownBody(`${"a".repeat(8)}👩‍💻 and more`, 10)).toBe("aaaaaaaa…");
    expect(summarizeMarkdownBody(`${"a".repeat(9)}😀`, 10)).toBe("aaaaaaaaa…");
  });

  it("keeps as many characters as the limit allows", () => {
    expect(summarizeMarkdownBody("a".repeat(11), 10)).toBe(`${"a".repeat(10)}…`);
  });
});
