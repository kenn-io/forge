import type { DiffFile } from "../api/types.js";

export type DiffFileCategory = "plansDocs" | "generated" | "code" | "tests" | "other";
export type DiffFileCategoryFilter = DiffFileCategory | "all";
export type DiffFileCategoryCounts = Record<DiffFileCategoryFilter, number>;
type CategorizableDiffFile = Pick<DiffFile, "path"> & {
  is_binary?: boolean;
  is_generated?: boolean;
};

export const diffFileCategoryOptions: {
  value: DiffFileCategoryFilter;
  label: string;
}[] = [
  { value: "plansDocs", label: "Plans/docs" },
  { value: "code", label: "Code" },
  { value: "tests", label: "Tests" },
  { value: "other", label: "Other" },
  { value: "generated", label: "Generated" },
  { value: "all", label: "All" },
];

const docsExtensions = new Set([".adoc", ".markdown", ".md", ".mdx", ".rst", ".txt"]);

// Binary asset extensions used as a fallback when Git binary metadata is
// unavailable (such as in the Source tree browser).
const binaryExtensions = new Set([
  // Images
  ".avif",
  ".bmp",
  ".gif",
  ".heic",
  ".heif",
  ".icns",
  ".ico",
  ".jpeg",
  ".jpg",
  ".png",
  ".psd",
  ".tif",
  ".tiff",
  ".webp",
  // Fonts
  ".eot",
  ".otf",
  ".ttf",
  ".woff",
  ".woff2",
  // Archives and packages
  ".7z",
  ".bz2",
  ".deb",
  ".dmg",
  ".ear",
  ".gz",
  ".iso",
  ".jar",
  ".pkg",
  ".rar",
  ".rpm",
  ".tar",
  ".tgz",
  ".war",
  ".whl",
  ".xz",
  ".zip",
  ".zst",
  // Audio, video, documents, and compiled binaries
  ".a",
  ".aac",
  ".avi",
  ".class",
  ".dll",
  ".dylib",
  ".exe",
  ".flac",
  ".m4a",
  ".mkv",
  ".mov",
  ".mp3",
  ".mp4",
  ".o",
  ".ogg",
  ".pdf",
  ".pyc",
  ".pyo",
  ".so",
  ".sqlite",
  ".sqlite3",
  ".wasm",
  ".wav",
  ".webm",
]);

const testDirectoryNames = new Set([
  "test",
  "tests",
  "__tests__",
  "e2e",
  "spec",
  "specs",
  "cypress",
  "androidtest",
  "androidunittest",
  "androidinstrumentedtest",
  "commontest",
  "desktoptest",
  "functionaltest",
  "integrationtest",
  "iostest",
  "jstest",
  "jvmtest",
  "linuxtest",
  "macostest",
  "mingwtest",
  "nativetest",
  "wasmjstest",
]);

const camelCaseTestFileRe = /(?:Test|Tests|Spec)\.(?:java|kt|kts|scala|swift|cs|php|m|mm)$/;

const generatedBasenames = new Set([
  "bun.lock",
  "bun.lockb",
  "cargo.lock",
  "composer.lock",
  "deno.lock",
  "flake.lock",
  "gemfile.lock",
  "go.sum",
  "gradle.lockfile",
  "mix.lock",
  "npm-shrinkwrap.json",
  "package-lock.json",
  "pipfile.lock",
  "pnpm-lock.yaml",
  "poetry.lock",
  "pubspec.lock",
  ".terraform.lock.hcl",
  "terraform.lock.hcl",
  "uv.lock",
  "yarn.lock",
]);
const generatedSuffixes = [".lock", ".lock.json", ".lock.yaml", ".lock.yml"];

function rawPathParts(path: string): string[] {
  return path.split(/[\\/]+/).filter(Boolean);
}

function pathParts(path: string): string[] {
  return rawPathParts(path).map((part) => part.toLowerCase());
}

function rawBasename(path: string): string {
  const parts = rawPathParts(path);
  return parts[parts.length - 1] ?? "";
}

function basename(path: string): string {
  const parts = pathParts(path);
  return parts[parts.length - 1] ?? "";
}

function extension(path: string): string {
  const base = basename(path);
  const dot = base.lastIndexOf(".");
  return dot >= 0 ? base.slice(dot) : "";
}

function isCodeTxtName(base: string): boolean {
  return (
    base === "cmakelists.txt" ||
    (base.startsWith("requirements") && base.endsWith(".txt")) ||
    (base.startsWith("constraints") && base.endsWith(".txt"))
  );
}

function hasTestSignal(parts: string[], base: string, rawBase: string): boolean {
  return (
    parts.some((part) => testDirectoryNames.has(part)) ||
    base.includes(".test.") ||
    base.includes(".spec.") ||
    base.includes(".cy.") ||
    base.includes("_test.") ||
    base.includes("_tests.") ||
    base.includes("_unittest.") ||
    base.startsWith("test_") ||
    base.endsWith(".snap") ||
    camelCaseTestFileRe.test(rawBase)
  );
}

function hasDocsSignal(base: string, ext: string): boolean {
  if (isCodeTxtName(base)) return false;
  const docsName = ["changelog", "code_of_conduct", "contributing", "license", "notice", "readme", "security"].some(
    (name) => base === name || base.startsWith(`${name}.`),
  );
  return docsExtensions.has(ext) || docsName;
}

function hasGeneratedSignal(base: string): boolean {
  return generatedBasenames.has(base) || generatedSuffixes.some((suffix) => base.endsWith(suffix));
}

export function categorizeDiffFile(file: string | CategorizableDiffFile): DiffFileCategory {
  const path = typeof file === "string" ? file : file.path;
  const parts = pathParts(path);
  const rawBase = rawBasename(path);
  const base = rawBase.toLowerCase();
  const ext = extension(path);
  const binaryMetadata = typeof file === "string" ? undefined : file.is_binary;
  const generatedMetadata = typeof file === "string" ? undefined : file.is_generated;

  if (generatedMetadata === true) return "generated";
  if (generatedMetadata !== false && hasGeneratedSignal(base)) return "generated";
  if (binaryMetadata === true) return "other";
  if (binaryMetadata !== false && binaryExtensions.has(ext)) return "other";
  if (hasTestSignal(parts, base, rawBase)) return "tests";
  if (hasDocsSignal(base, ext)) return "plansDocs";
  return "code";
}

export function filterDiffFilesByCategory(files: DiffFile[], filter: DiffFileCategoryFilter): DiffFile[] {
  if (filter === "all") return files;
  return files.filter((file) => categorizeDiffFile(file) === filter);
}

export function countDiffFilesByCategory(files: DiffFile[]): DiffFileCategoryCounts {
  const counts: DiffFileCategoryCounts = {
    plansDocs: 0,
    generated: 0,
    code: 0,
    tests: 0,
    other: 0,
    all: files.length,
  };

  for (const file of files) {
    counts[categorizeDiffFile(file)] += 1;
  }

  return counts;
}
