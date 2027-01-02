import type { TreeNode } from "./types";

/**
 * Wikilink and intra-folder link resolution.
 *
 * Obsidian-style [[wikilink]] targets are matched against the folder tree
 * using both an exact path index and a basename index. The latter lets
 * users write bare [[Foo]] without remembering where in the tree it
 * lives. Where multiple notes share a basename, the resolver flags the
 * ambiguity so the UI can prompt the reader before navigating.
 */

export interface WikilinkTarget {
  // Raw inner text minus the brackets. Useful for fallback display.
  raw: string;
  // Target portion before "|" alias and before "#" anchor.
  target: string;
  alias?: string;
  anchor?: string;
}

export type WikilinkResolution =
  | { kind: "resolved"; path: string }
  | { kind: "ambiguous"; candidates: string[] }
  | { kind: "missing" };

export interface FolderIndex {
  byPath: Map<string, string>; // normalized path → canonical rel_path
  byBasename: Map<string, string[]>; // basename (no ext) → matching rel_paths
  images: ImageIndex;
}

export interface ImageIndex {
  byPath: Map<string, string>; // path as written and normalized → canonical rel_path
  byName: Map<string, string>; // normalized file name → first matching rel_path
}

const MD_EXT = /\.(md|markdown)$/i;

export function normalizeLinkKey(value: string): string {
  return value.normalize("NFC").toLowerCase();
}

export function buildFolderIndex(tree: TreeNode | null): FolderIndex {
  const byPath = new Map<string, string>();
  const byBasename = new Map<string, string[]>();
  const images = buildImageIndex(tree?.images ?? []);
  if (tree) walk(tree);
  return { byPath, byBasename, images };

  function walk(node: TreeNode) {
    if (!node.is_dir && MD_EXT.test(node.name)) {
      const path = node.rel_path;
      const lowerPath = normalizeLinkKey(path);
      const pathNoExt = lowerPath.replace(MD_EXT, "");
      // Index both with and without extension for forgiving matches.
      byPath.set(lowerPath, path);
      byPath.set(pathNoExt, path);
      const basename = normalizeLinkKey(node.name).replace(MD_EXT, "");
      const existing = byBasename.get(basename) ?? [];
      existing.push(path);
      byBasename.set(basename, existing);
    }
    for (const child of node.children ?? []) walk(child);
  }
}

export function isAssetRef(path: string): boolean {
  return /\.(png|jpe?g|gif|webp)$/i.test(path);
}

export function buildImageIndex(paths: readonly string[]): ImageIndex {
  const byPath = new Map<string, string>();
  const byName = new Map<string, string>();
  for (const path of paths) {
    const nfcPath = path.normalize("NFC");
    const lowerPath = normalizeLinkKey(path);
    // chart.png and Chart.png can both exist, so an exact name wins.
    if (!byPath.has(lowerPath)) byPath.set(lowerPath, path);
    byPath.set(nfcPath, path);
    const name = lowerPath.slice(lowerPath.lastIndexOf("/") + 1);
    if (!byName.has(name)) byName.set(name, path);
  }
  return { byPath, byName };
}

export function lookupImagePath(path: string, images: ImageIndex): string | null {
  return images.byPath.get(path.normalize("NFC")) ?? images.byPath.get(normalizeLinkKey(path)) ?? null;
}

// Resolve ![[image.png]]: next to the note, then from the folder root, then
// for a bare name the first image anywhere in the folder.
export function resolveImageEmbed(target: string, currentPath: string, images: ImageIndex): string | null {
  const normalizedTarget = target.normalize("NFC");
  const beside = joinFolderPath(currentPath, normalizedTarget);
  const found = (beside === null ? null : lookupImagePath(beside, images)) ?? lookupImagePath(normalizedTarget, images);
  return (
    found ?? (normalizedTarget.includes("/") ? null : (images.byName.get(normalizeLinkKey(normalizedTarget)) ?? null))
  );
}

export function parseWikilink(inner: string): WikilinkTarget {
  let target = inner.trim();
  let alias: string | undefined;
  let anchor: string | undefined;
  const aliasIdx = target.indexOf("|");
  if (aliasIdx !== -1) {
    alias = target.slice(aliasIdx + 1).trim();
    target = target.slice(0, aliasIdx).trim();
  }
  const anchorIdx = target.indexOf("#");
  if (anchorIdx !== -1) {
    anchor = target.slice(anchorIdx + 1).trim();
    target = target.slice(0, anchorIdx).trim();
  }
  const parsed: WikilinkTarget = { raw: inner, target };
  if (alias !== undefined) parsed.alias = alias;
  if (anchor !== undefined) parsed.anchor = anchor;
  return parsed;
}

function lookupNotePath(candidate: string, index: FolderIndex): string | undefined {
  const key = normalizeLinkKey(candidate);
  return index.byPath.get(key) ?? index.byPath.get(key.replace(MD_EXT, ""));
}

function resolveCandidates(candidates: readonly string[], requestedExt: string | null): WikilinkResolution {
  if (candidates.length === 0) return { kind: "missing" };
  if (candidates.length === 1) return { kind: "resolved", path: candidates[0]! };
  if (requestedExt) {
    const exactExt = candidates.filter((path) => normalizeLinkKey(path).endsWith(requestedExt));
    if (exactExt.length === 1) return { kind: "resolved", path: exactExt[0]! };
    if (exactExt.length > 1) return { kind: "ambiguous", candidates: exactExt };
  }
  return { kind: "ambiguous", candidates: [...candidates] };
}

export function resolveWikilink(target: string, index: FolderIndex, currentDocPath = ""): WikilinkResolution {
  const cleaned = target.trim().normalize("NFC");
  if (!cleaned) return { kind: "missing" };
  const lowered = cleaned.toLowerCase();
  const extMatch = MD_EXT.exec(lowered);
  const requestedExt = extMatch ? extMatch[0] : null;
  const withoutExt = requestedExt ? lowered.slice(0, -requestedExt.length) : lowered;

  // Bare filename (no "/"): exact root path when an extension is given,
  // then fall back to basename lookup anywhere in the folder.
  if (!cleaned.includes("/")) {
    if (requestedExt) {
      const direct = index.byPath.get(lowered);
      if (direct) return { kind: "resolved", path: direct };
    }
    return resolveCandidates(index.byBasename.get(withoutExt) ?? [], requestedExt);
  }

  const isExplicitRelative =
    cleaned.startsWith("./") || cleaned.startsWith("../") || cleaned === "." || cleaned === "..";
  const isRootAnchored = cleaned.startsWith("/");

  // 1. Full path from folder root (unless explicitly relative like ../Deploy).
  if (!isExplicitRelative) {
    const rootTarget = isRootAnchored ? cleaned.replace(/^\/+/, "") : cleaned;
    if (rootTarget) {
      const direct = lookupNotePath(rootTarget, index);
      if (direct) return { kind: "resolved", path: direct };
    }
  }

  // 2. Path relative to the current note's folder.
  if (!isRootAnchored) {
    const relative = joinFolderPath(currentDocPath, cleaned);
    if (relative) {
      const found = lookupNotePath(relative, index);
      if (found) return { kind: "resolved", path: found };
    }
  }

  if (isExplicitRelative || isRootAnchored) {
    return { kind: "missing" };
  }

  // 3. Shortened suffix path (e.g. [[run/Now]] matching docs/ops/run/Now.md).
  const normalized = joinFolderPath("", cleaned);
  if (!normalized) return { kind: "missing" };
  const suffix = `/${normalizeLinkKey(normalized)}`;
  const suffixNoExt = `/${normalizeLinkKey(normalized).replace(MD_EXT, "")}`;
  const uniquePaths = new Set(index.byPath.values());
  const matches: string[] = [];
  for (const path of uniquePaths) {
    const normPath = normalizeLinkKey(path);
    if (normPath.replace(MD_EXT, "").endsWith(suffixNoExt) || (requestedExt && normPath.endsWith(suffix))) {
      matches.push(path);
    }
  }
  return resolveCandidates(matches, requestedExt);
}

// Resolve a relative href like "../Projects/foo.md" or "assets/logo.png"
// against the directory the current doc lives in. Returns null when the
// traversal would escape the folder root.
export function joinFolderPath(currentPath: string, href: string): string | null {
  const currentDir = currentPath.includes("/") ? currentPath.slice(0, currentPath.lastIndexOf("/")) : "";
  const rootRelative = href.startsWith("/");
  const segments = !rootRelative && currentDir ? currentDir.split("/") : [];
  const parts = rootRelative ? href.replace(/^\/+/, "").split("/") : href.split("/");
  for (const part of parts) {
    if (part === "" || part === ".") continue;
    if (part === "..") {
      if (segments.length === 0) return null;
      segments.pop();
      continue;
    }
    segments.push(part);
  }
  return segments.join("/");
}

// Markdown-link-only wrapper around joinFolderPath. Returns null for
// hrefs that don't look like a markdown file so the renderer can leave
// them alone (e.g. asset references handled separately).
export function resolveRelativeDocPath(currentPath: string, href: string): string | null {
  if (!MD_EXT.test(href)) return null;
  return joinFolderPath(currentPath, href);
}
