import {
  buildMarkdownRichPreview as buildKitMarkdownRichPreview,
  type MarkdownAnchorTarget,
  type MarkdownRichPreview,
  type MarkdownRichPreviewBlock,
} from "@kenn-io/kit-ui/utils/markdown-rich-preview";
import type { MarkdownDiffSide } from "@kenn-io/kit-ui/utils/markdown-diff";
import { joinFolderPath } from "../api/docs/folderLinks.js";
import {
  getGetRepoBrowserAssetOnHostUrl,
  getGetRepoBrowserAssetUrl,
} from "../api/generated/repositories/repositories.js";
import { providerHostRouteParams, providerRouteParams, providerUsesHostRoute } from "../api/provider-routes.js";
import { configuredAPIPath } from "../api/runtime-base.js";
import type { DiffFile } from "../api/types.js";
import { buildRepoBrowserRoute } from "../routes.js";
import { decodeURIComponentSafe } from "./decode-uri-component.js";
import { markdownRenderer, type RepoContext } from "./markdown.js";

export type { MarkdownRichPreview, MarkdownRichPreviewBlock };

export interface MarkdownRichPreviewOptions {
  splitOldLines?: readonly number[] | undefined;
  splitNewLines?: readonly number[] | undefined;
  filePath?: string | undefined;
  oldFilePath?: string | undefined;
  oldRefSHA?: string | undefined;
  newRefSHA?: string | undefined;
}

const FORGE_MARKDOWN_DATA_ATTRS = [
  "data-provider",
  "data-platform-host",
  "data-owner",
  "data-name",
  "data-repo-path",
  "data-number",
  "data-item-type",
  "data-external-url",
  "data-task-index",
];

const REPO_BROWSER_ASSET_EXT = /\.(avif|bmp|gif|jpe?g|png|webp)$/i;
const REPO_BROWSER_MARKDOWN_EXT = /\.(md|markdown|mdx|mdown|mkd)$/i;
const ENCODED_UTF8_CHAR =
  /%[0-7][\da-f]|%[cd][\da-f]%[89ab][\da-f]|%e[\da-f](?:%[89ab][\da-f]){2}|%f[0-4](?:%[89ab][\da-f]){3}/gi;
const YAML_KEY_LINE = /^[A-Za-z0-9_."'-][^:\r\n]*:(?:[ \t]|$)/;

export function buildMarkdownRichPreview(
  sides: { readonly before: string; readonly after: string },
  repo: RepoContext,
  options: MarkdownRichPreviewOptions = {},
): MarkdownRichPreview {
  const prepared = {
    before: rewriteLeadingFrontmatter(sides.before),
    after: rewriteLeadingFrontmatter(sides.after),
  };
  const hasFileContext = Boolean(options.filePath || options.oldFilePath);
  return buildKitMarkdownRichPreview(prepared, {
    renderer: markdownRenderer(repo, { collapseSingleLineBreaks: true }),
    allowedAttributes: FORGE_MARKDOWN_DATA_ATTRS,
    splitOldLines: options.splitOldLines,
    splitNewLines: options.splitNewLines,
    transformFragment: hasFileContext ? (root, side) => rewriteRelativeTargets(root, side, repo, options) : undefined,
  });
}

// Turn leading YAML front matter (--- ... ---) into a fenced yaml code block
// with the exact same line count so review comments keep their 1-based line
// anchors and front matter edits render as readable diffs instead of headings.
export function rewriteLeadingFrontmatter(markdown: string): string {
  if (!markdown || (!markdown.startsWith("---") && !markdown.startsWith("\uFEFF---"))) return markdown;
  const lines = markdown.split("\n");
  const first = (lines[0] ?? "").replace(/\r$/, "");
  if (!/^\uFEFF?---[ \t]*$/.test(first)) return markdown;

  let closeIndex = -1;
  for (let i = 1; i < lines.length; i++) {
    const line = lines[i]!.replace(/\r$/, "");
    if (/^(?:---|\.\.\.)[ \t]*$/.test(line)) {
      closeIndex = i;
      break;
    }
  }
  if (closeIndex <= 1) return markdown;

  const inner = lines.slice(1, closeIndex);
  // A blank line right after "---" means a leading horizontal rule, not front matter.
  if (inner[0]!.trim() === "") return markdown;

  let hasKey = false;
  let maxTicks = 2;
  for (const rawLine of inner) {
    const line = rawLine.replace(/\r$/, "");
    if (line.trim() !== "" && !/^[ \t]*#/.test(line)) {
      if (YAML_KEY_LINE.test(line)) {
        hasKey = true;
      } else if (!/^[ \t]+/.test(line) && !/^-[ \t]+/.test(line)) {
        return markdown;
      }
    }
    for (const run of line.matchAll(/`+/g)) {
      if (run[0].length > maxTicks) maxTicks = run[0].length;
    }
  }
  if (!hasKey) return markdown;

  const fence = "`".repeat(maxTicks + 1);
  const openEnding = lines[0]!.endsWith("\r") ? "\r" : "";
  const closeEnding = lines[closeIndex]!.endsWith("\r") ? "\r" : "";
  lines[0] = `${fence}yaml${openEnding}`;
  lines[closeIndex] = `${fence}${closeEnding}`;
  return lines.join("\n");
}

function rewriteRelativeTargets(
  root: HTMLElement,
  viewSide: MarkdownDiffSide,
  repo: RepoContext,
  options: MarkdownRichPreviewOptions,
): void {
  const apiPrefix = configuredAPIPath("/api/");
  const targetContext = (element: Element) => {
    const side = elementSide(element, viewSide);
    return {
      docPath: side === "old" ? options.oldFilePath || options.filePath : options.filePath,
      refSHA: side === "old" ? options.oldRefSHA : options.newRefSHA,
    };
  };

  for (const image of root.querySelectorAll<HTMLImageElement>("img[src]")) {
    const src = cleanURI(image.getAttribute("src") ?? "");
    if (!src || isNonRelativeOrResolvedURL(src, apiPrefix)) continue;
    const { docPath, refSHA } = targetContext(image);
    if (!docPath) continue;
    const [rawPath] = splitPathAndAnchor(src);
    const bare = decodePath(rawPath);
    if (!REPO_BROWSER_ASSET_EXT.test(bare)) continue;
    const joined = joinFolderPath(docPath, bare);
    if (joined === null) continue;
    image.setAttribute("src", buildRepoBrowserAssetURL(repo, joined, refSHA));
  }

  for (const anchor of root.querySelectorAll<HTMLAnchorElement>("a[href]")) {
    if (anchor.hasAttribute("data-number")) continue;
    const href = cleanURI(anchor.getAttribute("href") ?? "");
    if (!href || href.startsWith("#") || isNonRelativeOrResolvedURL(href, apiPrefix)) continue;
    const { docPath, refSHA } = targetContext(anchor);
    if (!docPath) continue;
    const [rawPath, rawAnchor] = splitPathAndAnchor(href);
    const bare = decodePath(rawPath);
    const fragment = rawAnchor ? decodeURIComponentSafe(rawAnchor) : undefined;
    const joined = joinFolderPath(docPath, bare);
    if (joined === null) {
      anchor.removeAttribute("href");
      continue;
    }
    if (REPO_BROWSER_ASSET_EXT.test(bare)) {
      anchor.setAttribute("href", buildRepoBrowserAssetURL(repo, joined, refSHA));
      anchor.setAttribute("target", "_blank");
      anchor.setAttribute("rel", "noopener noreferrer");
      continue;
    }
    const targetPath = bare ? joined : docPath;
    const routeHref = buildRepoBrowserRoute({
      provider: repo.provider,
      platformHost: repo.platformHost,
      repoPath: repo.repoPath,
      owner: repo.owner,
      name: repo.name,
      ...(refSHA ? { refType: "commit", refSHA } : {}),
      path: targetPath,
      ...(REPO_BROWSER_MARKDOWN_EXT.test(targetPath) ? { viewMode: "preview" as const } : {}),
      ...(fragment ? { anchor: fragment } : {}),
    });
    anchor.setAttribute("href", routeHref);
    anchor.setAttribute("target", "_blank");
    anchor.setAttribute("rel", "noopener noreferrer");
  }
}

function elementSide(element: Element, viewSide: MarkdownDiffSide): "old" | "new" {
  if (viewSide === "before") return "old";
  if (viewSide === "after") return "new";
  if (
    element.closest("del.kit-markdown-diff__mark") !== null ||
    element.closest('.kit-markdown-diff__structural[data-diff-kind="delete"]') !== null
  ) {
    return "old";
  }
  return "new";
}

function buildRepoBrowserAssetURL(repo: RepoContext, path: string, refSHA?: string): string {
  const params = {
    repo_path: repo.repoPath,
    path,
    ...(refSHA ? { ref_type: "commit" as const, ref_sha: refSHA } : {}),
  };
  const route = providerUsesHostRoute(repo)
    ? getGetRepoBrowserAssetOnHostUrl(providerHostRouteParams(repo), params)
    : getGetRepoBrowserAssetUrl(providerRouteParams(repo), params);
  return configuredAPIPath(route);
}

function cleanURI(value: string): string {
  return value.replace(/[\t\n\r]/g, "").trim();
}

function isNonRelativeOrResolvedURL(value: string, apiPrefix: string): boolean {
  if (/^[a-z][a-z0-9+.-]*:/i.test(value)) return true;
  if (/^[/\\]{2}/.test(value)) return true;
  if (value.startsWith(apiPrefix)) return true;
  return false;
}

function decodePath(path: string): string {
  return path.replace(ENCODED_UTF8_CHAR, decodeURIComponentSafe);
}

function splitPathAndAnchor(href: string): [string, string | undefined] {
  const idx = href.indexOf("#");
  const target = idx === -1 ? href : href.slice(0, idx);
  const query = target.indexOf("?");
  const path = query === -1 ? target : target.slice(0, query);
  return [path, idx === -1 ? undefined : href.slice(idx + 1)];
}

// A line outside every hunk is unchanged, so it sits on both sides. A comment there
// has to split a list on both, or the unchanged list reads as changed.
export function withUnchangedCounterparts(
  hunks: DiffFile["hunks"] | null,
  targets: readonly MarkdownAnchorTarget[],
): MarkdownAnchorTarget[] {
  return targets.flatMap((target) => {
    const old = target.side === "old";
    let shift = 0;
    for (const hunk of hunks ?? []) {
      if (hunk.lines?.some((line) => (old ? line.old_num : line.new_num) === target.line)) return [target];
      const end = old ? hunk.old_start + hunk.old_count : hunk.new_start + hunk.new_count;
      if (end <= target.line) shift += hunk.new_count - hunk.old_count;
    }
    return [target, { side: old ? "new" : "old", line: old ? target.line + shift : target.line - shift }];
  });
}
