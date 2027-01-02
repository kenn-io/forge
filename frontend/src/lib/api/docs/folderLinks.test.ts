import { describe, expect, test } from "vite-plus/test";
import type { TreeNode } from "./types";
import {
  buildFolderIndex,
  joinFolderPath,
  parseWikilink,
  resolveRelativeDocPath,
  resolveWikilink,
} from "./folderLinks";

const tree: TreeNode = {
  name: "Notes",
  rel_path: "",
  is_dir: true,
  children: [
    {
      name: "Projects",
      rel_path: "Projects",
      is_dir: true,
      children: [
        { name: "alpha.md", rel_path: "Projects/alpha.md", is_dir: false, size: 1 },
        { name: "obsidian.md", rel_path: "Projects/obsidian.md", is_dir: false, size: 1 },
      ],
    },
    {
      name: "Daily",
      rel_path: "Daily",
      is_dir: true,
      children: [{ name: "alpha.md", rel_path: "Daily/alpha.md", is_dir: false, size: 1 }],
    },
    { name: "README.md", rel_path: "README.md", is_dir: false, size: 1 },
  ],
};

describe("buildFolderIndex", () => {
  test("indexes by exact path and by basename", () => {
    const index = buildFolderIndex(tree);
    expect(index.byPath.get("projects/alpha.md")).toBe("Projects/alpha.md");
    expect(index.byPath.get("projects/alpha")).toBe("Projects/alpha.md");
    expect(index.byPath.get("readme.md")).toBe("README.md");
    expect(index.byBasename.get("alpha")).toEqual(expect.arrayContaining(["Projects/alpha.md", "Daily/alpha.md"]));
  });
});

describe("parseWikilink", () => {
  test("splits alias and anchor", () => {
    expect(parseWikilink("Foo")).toEqual({ raw: "Foo", target: "Foo" });
    expect(parseWikilink("Foo|Display Text")).toEqual({
      raw: "Foo|Display Text",
      target: "Foo",
      alias: "Display Text",
    });
    expect(parseWikilink("Foo#section-1")).toEqual({
      raw: "Foo#section-1",
      target: "Foo",
      anchor: "section-1",
    });
    expect(parseWikilink("folder/Foo#sec|Custom")).toEqual({
      raw: "folder/Foo#sec|Custom",
      target: "folder/Foo",
      anchor: "sec",
      alias: "Custom",
    });
  });
});

describe("resolveWikilink", () => {
  const index = buildFolderIndex(tree);

  test("unambiguous basename resolves to single path", () => {
    expect(resolveWikilink("obsidian", index)).toEqual({
      kind: "resolved",
      path: "Projects/obsidian.md",
    });
  });

  test("ambiguous basename returns all candidates", () => {
    expect(resolveWikilink("alpha", index)).toEqual({
      kind: "ambiguous",
      candidates: expect.arrayContaining(["Projects/alpha.md", "Daily/alpha.md"]),
    });
  });

  test("path-qualified target resolves exactly even when basename is ambiguous", () => {
    expect(resolveWikilink("Projects/alpha", index)).toEqual({
      kind: "resolved",
      path: "Projects/alpha.md",
    });
  });

  test("missing target is reported", () => {
    expect(resolveWikilink("nonexistent", index)).toEqual({ kind: "missing" });
  });

  test("resolves relative paths from the current note's folder", () => {
    const nested: TreeNode = {
      name: "Notes",
      rel_path: "",
      is_dir: true,
      children: [
        {
          name: "docs",
          rel_path: "docs",
          is_dir: true,
          children: [
            { name: "Deploy.md", rel_path: "docs/Deploy.md", is_dir: false, size: 1 },
            {
              name: "ops",
              rel_path: "docs/ops",
              is_dir: true,
              children: [
                { name: "Run.md", rel_path: "docs/ops/Run.md", is_dir: false, size: 1 },
                { name: "Local.md", rel_path: "docs/ops/Local.md", is_dir: false, size: 1 },
              ],
            },
          ],
        },
      ],
    };
    const nestedIndex = buildFolderIndex(nested);
    expect(resolveWikilink("../Deploy", nestedIndex, "docs/ops/Run.md")).toEqual({
      kind: "resolved",
      path: "docs/Deploy.md",
    });
    expect(resolveWikilink("./Local", nestedIndex, "docs/ops/Run.md")).toEqual({
      kind: "resolved",
      path: "docs/ops/Local.md",
    });
    expect(resolveWikilink("ops/Local", nestedIndex, "docs/Deploy.md")).toEqual({
      kind: "resolved",
      path: "docs/ops/Local.md",
    });
    expect(resolveWikilink("../../../Deploy", nestedIndex, "docs/ops/Run.md")).toEqual({ kind: "missing" });
  });

  test("resolves shortened suffix paths and flags ambiguous suffixes", () => {
    const nested: TreeNode = {
      name: "Notes",
      rel_path: "",
      is_dir: true,
      children: [
        {
          name: "docs",
          rel_path: "docs",
          is_dir: true,
          children: [
            {
              name: "run",
              rel_path: "docs/run",
              is_dir: true,
              children: [{ name: "Now.md", rel_path: "docs/run/Now.md", is_dir: false, size: 1 }],
            },
          ],
        },
        {
          name: "a",
          rel_path: "a",
          is_dir: true,
          children: [
            {
              name: "shared",
              rel_path: "a/shared",
              is_dir: true,
              children: [{ name: "Guide.md", rel_path: "a/shared/Guide.md", is_dir: false, size: 1 }],
            },
          ],
        },
        {
          name: "b",
          rel_path: "b",
          is_dir: true,
          children: [
            {
              name: "shared",
              rel_path: "b/shared",
              is_dir: true,
              children: [{ name: "Guide.md", rel_path: "b/shared/Guide.md", is_dir: false, size: 1 }],
            },
          ],
        },
      ],
    };
    const nestedIndex = buildFolderIndex(nested);
    expect(resolveWikilink("run/Now", nestedIndex, "README.md")).toEqual({
      kind: "resolved",
      path: "docs/run/Now.md",
    });
    expect(resolveWikilink("shared/Guide", nestedIndex, "README.md")).toEqual({
      kind: "ambiguous",
      candidates: expect.arrayContaining(["a/shared/Guide.md", "b/shared/Guide.md"]),
    });
  });

  test("falls back to basename lookup for bare filenames with a markdown extension", () => {
    expect(resolveWikilink("obsidian.md", index)).toEqual({
      kind: "resolved",
      path: "Projects/obsidian.md",
    });
    expect(resolveWikilink("alpha.md", index)).toEqual({
      kind: "ambiguous",
      candidates: expect.arrayContaining(["Projects/alpha.md", "Daily/alpha.md"]),
    });
    expect(resolveWikilink("README.md", index)).toEqual({
      kind: "resolved",
      path: "README.md",
    });
  });

  test("matches NFC and NFD accented filenames while preserving the on-disk path", () => {
    const nfdName = "U\u0308ber uns.md";
    const nfdRel = `notes/${nfdName}`;
    const nfdTree: TreeNode = {
      name: "Notes",
      rel_path: "",
      is_dir: true,
      children: [
        {
          name: "notes",
          rel_path: "notes",
          is_dir: true,
          children: [{ name: nfdName, rel_path: nfdRel, is_dir: false, size: 1 }],
        },
      ],
    };
    const nfdIndex = buildFolderIndex(nfdTree);
    expect(resolveWikilink("Über uns", nfdIndex)).toEqual({ kind: "resolved", path: nfdRel });
    expect(resolveWikilink("Über uns.md", nfdIndex)).toEqual({ kind: "resolved", path: nfdRel });
    expect(resolveWikilink("notes/Über uns", nfdIndex)).toEqual({ kind: "resolved", path: nfdRel });
  });
});

describe("resolveRelativeDocPath", () => {
  test("joins relative segments against the current doc's directory", () => {
    expect(resolveRelativeDocPath("Projects/alpha.md", "../README.md")).toBe("README.md");
    expect(resolveRelativeDocPath("Projects/alpha.md", "./obsidian.md")).toBe("Projects/obsidian.md");
    expect(resolveRelativeDocPath("README.md", "Projects/obsidian.md")).toBe("Projects/obsidian.md");
  });

  test("returns null for non-markdown hrefs", () => {
    expect(resolveRelativeDocPath("Projects/alpha.md", "../assets/logo.png")).toBeNull();
  });

  test("returns null when traversal escapes the folder root", () => {
    expect(resolveRelativeDocPath("README.md", "../escape.md")).toBeNull();
  });

  test("resolves leading slash paths from the docs folder root", () => {
    expect(resolveRelativeDocPath("Projects/alpha.md", "/README.md")).toBe("README.md");
    expect(joinFolderPath("Projects/alpha.md", "/assets/logo.png")).toBe("assets/logo.png");
  });
});
