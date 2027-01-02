import { describe, expect, it } from "vite-plus/test";
import type { DiffFile } from "../api/types.js";
import { categorizeDiffFile } from "./diff-categories.js";

// No generated metadata, so categorization falls back to the path.
function file(path: string): Omit<DiffFile, "is_generated"> {
  return {
    path,
    old_path: path,
    status: "modified",
    is_binary: false,
    is_whitespace_only: false,
    additions: 1,
    deletions: 1,
    patch: "@@ -1 +1 @@\n-old\n+new\n",
    hunks: [],
  };
}

function binaryFile(path: string): Omit<DiffFile, "is_generated"> {
  return {
    ...file(path),
    is_binary: true,
    patch: "",
  };
}

describe("diff file categorization", () => {
  it("treats non-binary changed files as code without per-language allowlisting", () => {
    expect(categorizeDiffFile(file("flake.nix"))).toBe("code");
    expect(categorizeDiffFile(file("config/forge.toml"))).toBe("code");
    expect(categorizeDiffFile(file("Makefile"))).toBe("code");
    expect(categorizeDiffFile(file("docs/scripts/bootstrap.sh"))).toBe("code");
    expect(categorizeDiffFile(file("docs/screenshots/playwright.config.ts"))).toBe("code");
  });

  it("treats lockfiles as generated", () => {
    expect(categorizeDiffFile(file("flake.lock"))).toBe("generated");
    expect(categorizeDiffFile(file("pixi.lock"))).toBe("generated");
    expect(categorizeDiffFile(file("pnpm-lock.yaml"))).toBe("generated");
    expect(categorizeDiffFile(file("package-lock.json"))).toBe("generated");
    expect(categorizeDiffFile(binaryFile("flake.lock"))).toBe("generated");
  });

  it("keeps non-generated binary files outside the code bucket", () => {
    expect(categorizeDiffFile(binaryFile("assets/logo.png"))).toBe("other");
    expect(categorizeDiffFile(binaryFile("docs/logo.png"))).toBe("other");
    expect(categorizeDiffFile(binaryFile("tests/fixtures/screenshot.png"))).toBe("other");
    expect(categorizeDiffFile(binaryFile("release/forge.tar.gz"))).toBe("other");
  });

  it("classifies CMakeLists.txt, requirements*.txt, and constraints*.txt as code and .markdown as docs", () => {
    expect(categorizeDiffFile(file("CMakeLists.txt"))).toBe("code");
    expect(categorizeDiffFile(file("sub/CMakeLists.txt"))).toBe("code");
    expect(categorizeDiffFile(file("requirements.txt"))).toBe("code");
    expect(categorizeDiffFile(file("requirements-dev.txt"))).toBe("code");
    expect(categorizeDiffFile(file("constraints.txt"))).toBe("code");
    expect(categorizeDiffFile(file("docs/guide.markdown"))).toBe("plansDocs");
    expect(categorizeDiffFile(file("notes.txt"))).toBe("plansDocs");
  });

  it("recognizes C, C++, Android, Kotlin, Java, and Cypress tests without false positives", () => {
    expect(categorizeDiffFile(file("absl/algorithm/algorithm_test.cc"))).toBe("tests");
    expect(categorizeDiffFile(file("src/hash_test.c"))).toBe("tests");
    expect(categorizeDiffFile(file("src/parser_unittest.cc"))).toBe("tests");
    expect(categorizeDiffFile(file("cypress/e2e/login.cy.tsx"))).toBe("tests");
    expect(categorizeDiffFile(file("app/src/androidTest/java/com/example/Main.kt"))).toBe("tests");
    expect(categorizeDiffFile(file("lib/src/jvmTest/kotlin/Client.kt"))).toBe("tests");
    expect(categorizeDiffFile(file("lib/src/commonTest/kotlin/Parser.kt"))).toBe("tests");
    expect(categorizeDiffFile(file("okhttp/src/HttpUrlTest.kt"))).toBe("tests");
    expect(categorizeDiffFile(file("src/CacheTest.java"))).toBe("tests");
    expect(categorizeDiffFile(file("src/contest.java"))).toBe("code");
  });

  it("places images, fonts, and archives under other when binary metadata is absent", () => {
    expect(categorizeDiffFile("assets/logo.png")).toBe("other");
    expect(categorizeDiffFile("fonts/inter.woff2")).toBe("other");
    expect(categorizeDiffFile("release/bundle.tar.gz")).toBe("other");
    expect(categorizeDiffFile("docs/manual.pdf")).toBe("other");
    expect(categorizeDiffFile("tests/fixtures/snapshot.png")).toBe("other");
  });
});
