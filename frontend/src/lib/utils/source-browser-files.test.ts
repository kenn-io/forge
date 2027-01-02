import { describe, expect, it } from "vite-plus/test";
import {
  buildSourceBrowserFileEntries,
  countSourceBrowserFileEntriesByCategory,
  filterSourceBrowserFileEntriesByCategory,
} from "./source-browser-files.js";

describe("source browser file entries", () => {
  it("categorizes tree entries for filtering and counts", () => {
    const entries = buildSourceBrowserFileEntries([
      { path: "README.md", type: "blob", size: 12 },
      { path: "src/app.ts", type: "blob", size: 30 },
      { path: "src/app.test.ts", type: "blob", size: 40 },
      { path: "bun.lock", type: "blob", size: 50 },
      { path: "assets/logo.png", type: "blob", size: 60 },
      { path: "fonts/inter.woff2", type: "blob", size: 70 },
      { path: "dist/release.zip", type: "blob", size: 80 },
    ]);

    expect(entries.map((entry) => [entry.path, entry.category])).toEqual([
      ["README.md", "plansDocs"],
      ["src/app.ts", "code"],
      ["src/app.test.ts", "tests"],
      ["bun.lock", "generated"],
      ["assets/logo.png", "other"],
      ["fonts/inter.woff2", "other"],
      ["dist/release.zip", "other"],
    ]);
    expect(filterSourceBrowserFileEntriesByCategory(entries, "tests").map((entry) => entry.path)).toEqual([
      "src/app.test.ts",
    ]);
    expect(filterSourceBrowserFileEntriesByCategory(entries, "code").map((entry) => entry.path)).toEqual([
      "src/app.ts",
    ]);
    expect(countSourceBrowserFileEntriesByCategory(entries)).toEqual({
      all: 7,
      plansDocs: 1,
      generated: 1,
      code: 1,
      tests: 1,
      other: 3,
    });
  });
});
