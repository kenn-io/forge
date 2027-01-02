// Forge's adjustments to kit-ui's Markdown renderer: repository links, task
// lists, images, and videos.
import { Effect, Schema } from "effect";
// kit-ui-check-ignore: types for the renderer overrides passed to kit-ui
import type { RendererObject, TokenizerAndRendererExtension, Tokens } from "marked";
import {
  createMarkdownRenderer,
  escapeHtml,
  lexMarkdown,
  markdownAlertRenderer,
  markdownCheckboxHtml,
  markdownTaskIndexAttribute,
  type MarkdownBlockRenderer,
  type MarkdownPerRender,
  type MarkdownRenderer,
} from "@kenn-io/kit-ui/utils/markdown";
import { mermaidCodeFence } from "@kenn-io/kit-ui/utils/markdown-mermaid";
import { getSingletonHighlighter } from "shiki";
import {
  getGetMarkdownImageOnHostUrl,
  getGetMarkdownImageUrl,
  getGetMarkdownMediaOnHostUrl,
  getGetMarkdownMediaUrl,
} from "../api/generated/repositories/repositories.js";
import {
  canonicalProvider,
  providerHostRouteParams,
  providerRouteParams,
  providerUsesHostRoute,
  resolvedPlatformHost,
} from "../api/provider-routes.js";
import { configuredAPIPath } from "../api/runtime-base.js";
import { itemReferenceAnchorAttributes, parseProviderItemURL } from "./item-reference.js";
import {
  resolveMarkdownMediaOutcomes,
  settledMarkdownMediaOutcomes,
  type MarkdownMediaCandidate,
} from "./markdown-media.js";
import type { ItemReferenceType, ResolvableItemReference } from "./item-reference.js";

export interface RepoContext {
  provider: string;
  platformHost?: string | undefined;
  owner: string;
  name: string;
  repoPath: string;
  itemURL?: string | undefined;
  webURL?: string | undefined;
  defaultBranch?: string | undefined;
}

export class MarkdownRenderError extends Schema.TaggedError<MarkdownRenderError>()("MarkdownRenderError", {
  cause: Schema.Defect(),
}) {}

type ItemRefToken = Tokens.Generic & {
  type: "itemRef";
  raw: string;
  provider: string;
  platformHost?: string | undefined;
  owner: string;
  name: string;
  repoPath: string;
  webURL?: string | undefined;
  number: number;
  itemType?: ItemReferenceType | undefined;
  text: string;
};

function assertItemRefToken(token: Tokens.Generic): asserts token is ItemRefToken {
  if (
    token.type !== "itemRef" ||
    typeof token.raw !== "string" ||
    typeof token.provider !== "string" ||
    (token.platformHost !== undefined && typeof token.platformHost !== "string") ||
    typeof token.owner !== "string" ||
    typeof token.name !== "string" ||
    typeof token.repoPath !== "string" ||
    (token.webURL !== undefined && typeof token.webURL !== "string") ||
    typeof token.number !== "number" ||
    (token.itemType !== undefined && token.itemType !== "pr" && token.itemType !== "issue") ||
    typeof token.text !== "string"
  ) {
    throw new Error("Unexpected itemRef token shape");
  }
}

function encodeRepoPathSegments(repoPath: string): string {
  return repoPath
    .split("/")
    .filter(Boolean)
    .map((part) => encodeURIComponent(part))
    .join("/");
}

function repoOrigin(repo: RepoContext): string | null {
  const host = resolvedPlatformHost(repo.provider, repo.platformHost).toLowerCase();
  for (const candidate of [repo.webURL, repo.itemURL]) {
    if (!candidate) continue;
    try {
      const parsed = new URL(candidate);
      if ((parsed.protocol === "http:" || parsed.protocol === "https:") && parsed.host.toLowerCase() === host) {
        return parsed.origin;
      }
    } catch {
      // Ignore malformed URLs and fall back to the next candidate.
    }
  }
  return null;
}

function repoWebBaseURL(repo: RepoContext): string {
  const host = resolvedPlatformHost(repo.provider, repo.platformHost);
  const trimmed = repo.webURL?.trim();
  if (trimmed) {
    try {
      const parsed = new URL(trimmed);
      if (parsed.protocol === "http:" || parsed.protocol === "https:") {
        let base = trimmed.replace(/\/+$/, "");
        if (
          canonicalProvider(repo.provider) === "bitbucket" &&
          host.toLowerCase() !== "bitbucket.org" &&
          base.endsWith("/browse")
        ) {
          base = base.slice(0, -"/browse".length);
        }
        return base;
      }
    } catch {
      // Fall through to origin + repoPath.
    }
  }
  const origin = repoOrigin(repo) ?? `https://${host}`;
  if (canonicalProvider(repo.provider) === "bitbucket" && host.toLowerCase() !== "bitbucket.org") {
    return `${origin}/projects/${encodeURIComponent(repo.owner)}/repos/${encodeURIComponent(repo.name)}`;
  }
  return `${origin}/${encodeRepoPathSegments(repo.repoPath)}`;
}

function sameRepoWebURL(repo: RepoContext): string | undefined {
  if (repo.webURL?.trim()) return repoWebBaseURL(repo);
  const origin = repoOrigin(repo);
  return origin ? repoWebBaseURL(repo) : undefined;
}

function crossRepoWebURL(repo: RepoContext, owner: string, name: string, repoPath: string): string | undefined {
  const origin = repoOrigin(repo);
  if (!origin) return undefined;
  const host = resolvedPlatformHost(repo.provider, repo.platformHost);
  if (canonicalProvider(repo.provider) === "bitbucket" && host.toLowerCase() !== "bitbucket.org") {
    return `${origin}/projects/${encodeURIComponent(owner)}/repos/${encodeURIComponent(name)}`;
  }
  return `${origin}/${encodeRepoPathSegments(repoPath)}`;
}

function parseGitLabShortItemHref(href: string, repo: RepoContext): ResolvableItemReference | null {
  if (canonicalProvider(repo.provider) !== "gitlab") return null;
  const match = href.match(/^([#!])(\d+)$/);
  if (!match) return null;
  const webURL = sameRepoWebURL(repo);
  return {
    provider: repo.provider,
    platformHost: repo.platformHost,
    owner: repo.owner,
    name: repo.name,
    repoPath: repo.repoPath,
    ...(webURL ? { webURL } : {}),
    number: parseInt(match[2]!, 10),
    itemType: match[1] === "!" ? "pr" : "issue",
  };
}

function renderItemRefToken(token: Tokens.Generic): string {
  assertItemRefToken(token);
  return `<a ${itemReferenceAnchorAttributes(token)}>${token.text}</a>`;
}

export function providerItemRefExtension(repo?: RepoContext): TokenizerAndRendererExtension {
  const supportsBangMR = canonicalProvider(repo?.provider ?? "") === "gitlab";
  const crossStartRe = new RegExp(`(^|[^\\w./&-])[\\w.-]+(?:/[\\w.-]+)+${supportsBangMR ? "[#!]" : "#"}\\d`);
  return {
    name: "itemRef",
    level: "inline",
    start(src: string): number | undefined {
      const crossMatch = crossStartRe.exec(src);
      const crossIdx = crossMatch ? crossMatch.index + crossMatch[1]!.length : -1;
      // Bare: look for # or ! preceded by start or non-word, excluding `&` so
      // HTML numeric character entities (`&#39;`, `&#35;17`) stay intact.
      const bareIdx = src.search(/(^|[^\w&])#\d/);
      const mrBareIdx = supportsBangMR ? src.search(/(^|[^\w&])!\d/) : -1;
      const adjusted = bareIdx >= 0 && src[bareIdx] !== "#" ? bareIdx + 1 : bareIdx;
      const adjustedMR = mrBareIdx >= 0 && src[mrBareIdx] !== "!" ? mrBareIdx + 1 : mrBareIdx;
      return [crossIdx, adjusted, adjustedMR].filter((idx) => idx >= 0).sort((a, b) => a - b)[0];
    },
    tokenizer(
      this: { lexer?: { state?: { inLink?: boolean; inRawBlock?: boolean } } },
      src: string,
      tokens: Tokens.Generic[],
    ): ItemRefToken | undefined {
      const state = this.lexer?.state;
      if (state?.inLink || state?.inRawBlock || !repo) return undefined;
      const prevChar = tokens.length > 0 ? (tokens[tokens.length - 1]?.raw.slice(-1) ?? "") : "";

      if (prevChar === "" || !/[\w./&-]/.test(prevChar)) {
        const crossMatch = src.match(/^([\w.-]+(?:\/[\w.-]+)+)([#!])(\d+)(?!\w)/);
        if (crossMatch) {
          const repoPath = crossMatch[1]!;
          const marker = crossMatch[2]!;
          if (marker === "!" && !supportsBangMR) return undefined;
          const parts = repoPath.split("/");
          const name = parts.pop()!;
          const owner = parts.join("/");
          const webURL = crossRepoWebURL(repo, owner, name, repoPath);
          return {
            type: "itemRef",
            raw: crossMatch[0],
            provider: repo.provider,
            platformHost: repo.platformHost,
            owner,
            name,
            repoPath,
            ...(webURL ? { webURL } : {}),
            number: parseInt(crossMatch[3]!, 10),
            itemType: marker === "!" ? "pr" : supportsBangMR ? "issue" : undefined,
            text: crossMatch[0],
          };
        }
      }

      if (prevChar !== "" && /[\w&]/.test(prevChar)) return undefined;

      if (supportsBangMR) {
        const mrBareMatch = src.match(/^!(\d+)(?!\w)/);
        if (mrBareMatch) {
          const webURL = sameRepoWebURL(repo);
          return {
            type: "itemRef",
            raw: mrBareMatch[0],
            provider: repo.provider,
            platformHost: repo.platformHost,
            owner: repo.owner,
            name: repo.name,
            repoPath: repo.repoPath,
            ...(webURL ? { webURL } : {}),
            number: parseInt(mrBareMatch[1]!, 10),
            itemType: "pr",
            text: mrBareMatch[0],
          };
        }
      }

      const bareMatch = src.match(/^#(\d+)(?!\w)/);
      if (bareMatch) {
        const webURL = sameRepoWebURL(repo);
        return {
          type: "itemRef",
          raw: bareMatch[0],
          provider: repo.provider,
          platformHost: repo.platformHost,
          owner: repo.owner,
          name: repo.name,
          repoPath: repo.repoPath,
          ...(webURL ? { webURL } : {}),
          number: parseInt(bareMatch[1]!, 10),
          itemType: supportsBangMR ? "issue" : undefined,
          text: bareMatch[0],
        };
      }
      return undefined;
    },
    renderer(token): string {
      return renderItemRefToken(token);
    },
  };
}

export interface RenderMarkdownOpts {
  // When true, GFM task-list checkboxes render as enabled <input> elements
  // tagged with data-task-index="N" (zero-based, in document order). The
  // caller is responsible for intercepting clicks and persisting state —
  // unhandled clicks toggle visually but do not save.
  interactiveTasks?: boolean;
  // When true, a single newline inside a paragraph is a CommonMark soft
  // break that joins the surrounding text; only a blank line separates
  // paragraphs. When false (the default), newlines render as hard <br>
  // breaks the way GitHub renders comments.
  collapseSingleLineBreaks?: boolean;
  // Probe results for standalone GitHub attachment links, keyed by the
  // attachment URL. Only "video" turns the link into a player.
  mediaOutcomes?: ReadonlyMap<string, MarkdownMediaOutcome> | undefined;
}

// "link" is a confirmed non-video; "unknown" is a failed probe that says
// nothing about the asset and must be probed again later.
export type MarkdownMediaOutcome = "video" | "link" | "unknown";

const htmlCache = new Map<string, Promise<string>>();

// Six-dot drag handle SVG used to grab a task-list item. Inlined so
// the rendered markdown is self-contained and no extra fetch is needed.
const DRAG_HANDLE_SVG =
  `<svg viewBox="0 0 12 16" width="12" height="16" aria-hidden="true">` +
  `<circle cx="3" cy="3" r="1.2"/>` +
  `<circle cx="9" cy="3" r="1.2"/>` +
  `<circle cx="3" cy="8" r="1.2"/>` +
  `<circle cx="9" cy="8" r="1.2"/>` +
  `<circle cx="3" cy="13" r="1.2"/>` +
  `<circle cx="9" cy="13" r="1.2"/>` +
  `</svg>`;

// Lucide's video and chevron-down icons for the header above each player.
const VIDEO_ICON_SVG =
  `<svg class="markdown-video-icon" viewBox="0 0 24 24" width="16" height="16" fill="none" stroke="currentColor" ` +
  `stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">` +
  `<path d="m16 13 5.223 3.482a.5.5 0 0 0 .777-.416V7.87a.5.5 0 0 0-.752-.432L16 10.5"/>` +
  `<rect x="2" y="6" width="14" height="12" rx="2"/>` +
  `</svg>`;
const CHEVRON_DOWN_SVG =
  `<svg class="markdown-video-chevron" viewBox="0 0 24 24" width="16" height="16" fill="none" stroke="currentColor" ` +
  `stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">` +
  `<path d="m6 9 6 6 6-6"/>` +
  `</svg>`;

const SHIKI_THEMES = {
  light: "github-light-default",
  dark: "github-dark-default",
} as const;
const SHIKI_SHELL_LANG = "shellscript";
// Marks players this renderer generated, so afterSanitize can tell them from
// raw <video> markup in the source. Stripped from the output.
const MEDIA_GENERATED_ATTR = "data-kenn-forge-media";
const GITLAB_VIDEO_EXTENSION = /\.(mp4|m4v|mov|webm|ogv)$/i;
let mediaNonceFallbackCounter = 0;

// Forge's renderer overrides and state for one document.
function forgeRender(
  repo: RepoContext | undefined,
  interactiveTasks: boolean,
  mediaOutcomes: RenderMarkdownOpts["mediaOutcomes"],
): MarkdownPerRender {
  const mediaNonce = newMediaNonce();
  const alertBlockquote = markdownAlertRenderer().blockquote!;
  let taskIndex = 0;
  // The task index of each open list item's own checkbox. Nested items push
  // above their parent, so the parent's index survives them.
  const itemStack: number[] = [];
  // The source-side task helpers (task-list.ts) don't enter blockquotes, so
  // tasks inside one, alerts included, take no index. Otherwise indices would
  // drift from the source and clicks would mutate the wrong line.
  let blockquoteDepth = 0;
  const generatedPlayer = (source: string, inline = false): string =>
    `<video ${MEDIA_GENERATED_ATTR}="${mediaNonce}" src="${escapeHtml(source)}"></video>${inline ? "" : "\n"}`;

  const renderer: RendererObject = {
    // A pasted provider URL for a pull request or issue on the rendering
    // repository's host becomes an in-app item reference. Marked routes
    // bare autolinked URLs and [text](url) links through this same hook, so
    // both forms stay inside kenn-forge instead of opening the provider site.
    link(token) {
      if (!repo) return false;
      const ref = parseProviderItemURL(token.href, repo) ?? parseGitLabShortItemHref(token.href, repo);
      if (!ref) return false;
      const text = this.parser.parseInline(token.tokens);
      return `<a ${itemReferenceAnchorAttributes(ref)}>${text}</a>`;
    },
    // GitHub plays an attachment link that is the whole paragraph, once the
    // probe has confirmed the attachment is a video.
    paragraph(token) {
      if (!repo || canonicalProvider(repo.provider) !== "github") return false;
      const source = standaloneAttachmentLink(token, repo);
      if (!source || mediaOutcomes?.get(source) !== "video") return false;
      return generatedPlayer(source);
    },
    // GitLab plays image syntax that names a video file.
    image(token) {
      if (!repo || canonicalProvider(repo.provider) !== "gitlab") return false;
      const path = token.href.split(/[?#]/, 1)[0] ?? "";
      if (!GITLAB_VIDEO_EXTENSION.test(path)) return false;
      return generatedPlayer(gitLabUploadURL(token.href, repo)?.toString() ?? token.href, true);
    },
    // kit-ui shows unknown and unmatched tags as text, which also reveals tasks
    // in an unclosed comment that task-list.ts does not count. The source is
    // drawn as written instead, and the sanitizer still applies.
    html: (token) => token.raw,
    blockquote(token) {
      blockquoteDepth++;
      const alert = alertBlockquote.call(this, token);
      const html = alert === false ? `<blockquote>\n${this.parser.parse(token.tokens)}</blockquote>\n` : alert;
      blockquoteDepth--;
      return html;
    },
    checkbox({ checked }) {
      if (!interactiveTasks || blockquoteDepth > 0) return markdownCheckboxHtml(checked);
      const index = taskIndex++;
      if (itemStack.length > 0) itemStack[itemStack.length - 1] = index;
      return markdownCheckboxHtml(checked, index);
    },
    listitem(token) {
      itemStack.push(-1);
      const inner = this.parser.parse(token.tokens);
      const index = itemStack.pop()!;
      if (!token.task) return `<li>${inner}</li>\n`;
      if (!interactiveTasks || blockquoteDepth > 0) return `<li class="task-list-item">${inner}</li>\n`;
      const handle =
        `<span class="task-drag-handle" ` +
        `${markdownTaskIndexAttribute(index)} ` +
        `draggable="true" ` +
        `role="button" ` +
        `tabindex="-1" ` +
        `aria-label="Drag to reorder">` +
        DRAG_HANDLE_SVG +
        `</span>`;
      return (
        `<li class="task-list-item task-list-item--interactive" ` +
        `${markdownTaskIndexAttribute(index)}>` +
        `${handle}${inner}</li>\n`
      );
    },
  };

  return {
    renderer,
    afterSanitize: (root) => finishDocument(root, repo, mediaNonce),
  };
}

function finishDocument(root: HTMLElement, repo: RepoContext | undefined, mediaNonce: string): void {
  unlinkKennAddresses(root);
  if (repo) rewriteRepositoryURLs(root, repo);
  if (repo && canonicalProvider(repo.provider) === "gitlab") applyGitLabMediaAttributes(root);
  nameTaskCheckboxes(root);
  normalizeMarkdownVideos(root, repo, mediaNonce);
}

function parseGitLabMediaDimension(raw: string): string | null {
  const match = raw.trim().match(/^(\d+(?:\.\d+)?)(px|%)?$/i);
  if (!match) return null;
  const value = Number(match[1]);
  if (!Number.isFinite(value) || value <= 0) return null;
  const unit = match[2]?.toLowerCase() ?? "";
  return unit === "%" ? `${match[1]}%` : match[1]!;
}

function parseGitLabMediaAttributeList(inner: string): { width?: string; height?: string } | null {
  const trimmed = inner.trim();
  if (!trimmed) return null;
  let width: string | undefined;
  let height: string | undefined;
  let index = 0;
  const tokenRe = /([a-zA-Z][\w-]*)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s,]+))/y;
  while (index < trimmed.length) {
    while (index < trimmed.length && /[\s,]/.test(trimmed[index]!)) index++;
    if (index >= trimmed.length) break;
    tokenRe.lastIndex = index;
    const match = tokenRe.exec(trimmed);
    if (!match) return null;
    const key = match[1]!.toLowerCase();
    const rawValue = match[2] ?? match[3] ?? match[4] ?? "";
    if (key === "width") {
      const parsed = parseGitLabMediaDimension(rawValue);
      if (!parsed) return null;
      width = parsed;
    } else if (key === "height") {
      const parsed = parseGitLabMediaDimension(rawValue);
      if (!parsed) return null;
      height = parsed;
    } else {
      return null;
    }
    index = tokenRe.lastIndex;
  }
  if (!width && !height) return null;
  return { ...(width ? { width } : {}), ...(height ? { height } : {}) };
}

function applyGitLabMediaAttributes(root: HTMLElement): void {
  for (const media of root.querySelectorAll<HTMLElement>("img, video")) {
    const next = media.nextSibling;
    if (!next || next.nodeType !== Node.TEXT_NODE) continue;
    const text = next.textContent ?? "";
    const match = text.match(/^\{([^{}\r\n]+)\}/);
    if (!match) continue;
    const attrs = parseGitLabMediaAttributeList(match[1]!);
    if (!attrs) continue;
    if (attrs.width) media.setAttribute("width", attrs.width);
    if (attrs.height) media.setAttribute("height", attrs.height);
    const remainder = text.slice(match[0].length);
    if (remainder.length === 0) next.remove();
    else next.textContent = remainder;
  }
}

// kit-ui keeps kenn:// links, typed as Markdown or as HTML; here they stay text.
// The href is read as typed: link.protocol misses addresses that don't parse.
function unlinkKennAddresses(root: HTMLElement): void {
  for (const link of root.querySelectorAll<HTMLAnchorElement>("a[href]"))
    if (/^\s*kenn:/i.test(link.getAttribute("href")!)) link.replaceWith(...link.childNodes);
}

// kit-ui names every task box "Task", so clickable ones would sound alike.
function nameTaskCheckboxes(root: HTMLElement): void {
  for (const box of root.querySelectorAll("input[data-task-index]")) {
    const item = box.closest("li")?.cloneNode(true) as Element | undefined;
    if (!item) continue;
    for (const part of item.querySelectorAll("ul, ol, .task-drag-handle, .kit-checkbox")) part.remove();
    for (const image of item.querySelectorAll("img")) image.replaceWith(image.alt);
    const name = item.textContent?.replace(/\s+/g, " ").trim();
    if (name) box.setAttribute("aria-label", name);
  }
}

// With plainCode, code fences stay uncolored.
export function markdownRenderer(
  repo?: RepoContext,
  opts: RenderMarkdownOpts = {},
  plainCode = false,
): MarkdownRenderer & MarkdownBlockRenderer {
  const interactiveTasks = !!opts.interactiveTasks;
  return createMarkdownRenderer({
    breaks: !opts.collapseSingleLineBreaks,
    extensions: [providerItemRefExtension(repo)],
    codeFence: plainCode
      ? (code, lang) => mermaidCodeFence(code, lang) ?? `<pre><code>${escapeHtml(code)}</code></pre>`
      : mermaidCodeFence,
    perRender: () => forgeRender(repo, interactiveTasks, opts.mediaOutcomes),
  });
}

function standaloneAttachmentLink(token: Tokens.Paragraph, repo: RepoContext): string | null {
  const [only, ...rest] = token.tokens;
  if (rest.length > 0 || only?.type !== "link") return null;
  const link = only as Tokens.Link;
  // A bare autolink's source text is the URL itself; labelled links and
  // angle-bracket links do not play on GitHub.
  if (link.raw !== link.href) return null;
  return isGitHubAttachment(link.href, repo) ? link.href : null;
}

// GitHub's two attachment link shapes on the platform host. The
// repository-scoped shape only counts for this repository, matching the
// server (platform/github/markdown_media.go).
function isGitHubAttachment(source: string, repo: RepoContext): boolean {
  let url: URL;
  try {
    url = new URL(source);
  } catch {
    return false;
  }
  const host = resolvedPlatformHost(repo.provider, repo.platformHost);
  if (url.protocol !== "https:" || url.host.toLowerCase() !== host.toLowerCase() || url.search) return false;
  const segments = url.pathname.split("/").slice(1);
  if (segments.length === 3 && segments[0] === "user-attachments" && segments[1] === "assets") return !!segments[2];
  return (
    segments.length === 5 &&
    `${segments[0]}/${segments[1]}`.toLowerCase() === repo.repoPath.toLowerCase() &&
    segments[2] === "assets" &&
    /^\d+$/.test(segments[3] ?? "") &&
    !!segments[4]
  );
}

export function githubAttachmentParagraphSources(raw: string, repo: RepoContext): string[] {
  if (!raw || canonicalProvider(repo.provider) !== "github") return [];
  const sources: string[] = [];
  for (const token of lexMarkdown(raw)) {
    if (token.type !== "paragraph") continue;
    const source = standaloneAttachmentLink(token as Tokens.Paragraph, repo);
    if (source && !sources.includes(source)) sources.push(source);
  }
  return sources;
}

// The media route for a provider-hosted video this repository's credential
// can read: GitHub attachments and GitLab project uploads.
export function proxiedMarkdownMediaSource(source: string, repo: RepoContext): string | null {
  const path = markdownMediaRequestPath(source, repo);
  return path === null ? null : configuredAPIPath(path);
}

// The same route relative to the API base, for generated-client requests.
export function markdownMediaRequestPath(source: string, repo: RepoContext): string | null {
  const provider = canonicalProvider(repo.provider);
  let url: URL;
  if (provider === "github") {
    if (!isGitHubAttachment(source, repo)) return null;
    url = new URL(source);
  } else if (provider === "gitlab") {
    const upload = gitLabUploadURL(source, repo);
    if (!upload) return null;
    url = upload;
  } else {
    return null;
  }
  const params = { source: url.toString() };
  return providerUsesHostRoute(repo)
    ? getGetMarkdownMediaOnHostUrl(providerHostRouteParams(repo), params)
    : getGetMarkdownMediaUrl(providerRouteParams(repo), params);
}

// For HTML another renderer drew with no repository, such as kit-ui's for reviews.
export function normalizeRenderedVideos(html: string): string {
  // A parsed document is inert, so nothing loads or plays before the rules apply.
  const { body } = new DOMParser().parseFromString(html, "text/html");
  normalizeMarkdownVideos(body);
  return body.innerHTML;
}

// Applies each provider's rule for <video> markup. Generated players carry
// this render's nonce; anything else came from the source text.
function normalizeMarkdownVideos(root: HTMLElement, repo?: RepoContext, mediaNonce?: string): void {
  const provider = repo ? canonicalProvider(repo.provider) : "";
  for (const video of root.querySelectorAll("video")) {
    const generated = mediaNonce !== undefined && video.getAttribute(MEDIA_GENERATED_ATTR) === mediaNonce;
    video.removeAttribute(MEDIA_GENERATED_ATTR);
    if (!repo) {
      normalizePlayer(video, videoFileName(firstVideoSource(video)));
      continue;
    }
    if (!generated && provider !== "github" && provider !== "gitea" && provider !== "forgejo") {
      video.remove();
      continue;
    }
    const sources = [video, ...video.querySelectorAll("source")];
    // The header names the file from the source as written, before the
    // media route replaces it.
    let playableSource: string | null = null;
    for (const element of sources) {
      const src = element.getAttribute("src");
      if (src === null) continue;
      const resolved = resolvedMarkdownVideoSource(src, repo, provider, generated);
      if (resolved === null) {
        if (element === video) element.removeAttribute("src");
        else element.remove();
        continue;
      }
      element.setAttribute("src", resolved);
      playableSource ??= src;
    }
    if (playableSource === null) {
      video.remove();
      continue;
    }
    normalizePlayer(video, videoFileName(playableSource));
  }
}

function attachmentURL(source: string, repo: RepoContext): string | null {
  const provider = canonicalProvider(repo.provider);
  if (provider === "gitlab") return gitLabUploadURL(source, repo)?.toString() ?? null;
  if (provider !== "gitea" && provider !== "forgejo") return null;
  if (!source.startsWith("/attachments/") && !source.startsWith("attachments/")) return null;
  const host = resolvedPlatformHost(provider, repo.platformHost);
  const origin = repoOrigin(repo) ?? `https://${host}`;
  return source.startsWith("/") ? origin + source : `${origin}/${repo.repoPath}/${source}`;
}

function resolvedMarkdownVideoSource(
  src: string,
  repo: RepoContext,
  provider: string,
  generated: boolean,
): string | null {
  const proxied = proxiedMarkdownMediaSource(src, repo);
  if (proxied) return proxied;
  if (provider === "gitea" || provider === "forgejo") {
    return attachmentURL(src, repo) ?? src;
  }
  // GitLab plays image syntax that points anywhere; GitHub keeps raw
  // players only for its own attachments.
  return generated && provider === "gitlab" ? src : null;
}

function firstVideoSource(video: HTMLVideoElement): string | null {
  return video.getAttribute("src") ?? video.querySelector("source[src]")?.getAttribute("src") ?? null;
}

// The last path segment when it reads as a file name. GitHub attachment
// addresses end in an opaque id, so their header keeps the generic label.
function videoFileName(source: string | null): string | null {
  if (source === null) return null;
  let segment: string;
  try {
    segment = new URL(source, "https://markdown.invalid/").pathname.split("/").pop() ?? "";
    segment = decodeURIComponent(segment);
  } catch {
    return null;
  }
  return /^[^.].*\.[a-z0-9]{2,5}$/i.test(segment) ? segment : null;
}

function normalizePlayer(video: HTMLVideoElement, fileName: string | null): void {
  video.removeAttribute("autoplay");
  video.setAttribute("controls", "");
  // An idle player must not fetch: Firefox keeps reading ahead on each one,
  // and a few would hold every connection the browser allows to the daemon.
  video.setAttribute("preload", "none");
  video.classList.add("markdown-video");
  // Names the kit-ui player that replaces this one (markdown-video-player.svelte.ts).
  if (fileName) video.dataset["fileName"] = fileName;
  // The frame gives the load-failure notice a stable parent to swap the
  // player in (markdown-video-fallback.ts). A span stays valid inside a
  // paragraph.
  const doc = video.ownerDocument;
  const frame = doc.createElement("span");
  frame.className = "markdown-video-frame";
  video.replaceWith(frame);
  frame.append(markdownVideoHeader(doc, fileName), video);
}

// Collapses and expands the player; markdown-video-toggle.ts handles clicks.
// A button rather than a details element: a block-level details element would
// split the paragraph a GitLab inline video sits in when the HTML is parsed again.
function markdownVideoHeader(doc: Document, fileName: string | null): HTMLButtonElement {
  const header = doc.createElement("button");
  header.type = "button";
  header.className = "markdown-video-header";
  header.setAttribute("aria-expanded", "true");
  const name = doc.createElement("span");
  name.className = "markdown-video-name";
  name.textContent = fileName ?? "Video";
  header.innerHTML = VIDEO_ICON_SVG;
  header.append(name);
  header.insertAdjacentHTML("beforeend", CHEVRON_DOWN_SVG);
  return header;
}

function gitLabRelativeRepoFileURL(href: string, repo: RepoContext): string | null {
  const trimmed = href.trim();
  if (!trimmed || trimmed.startsWith("#") || trimmed.startsWith("/") || trimmed.startsWith("?")) return null;
  if (/^[a-zA-Z][a-zA-Z\d+.-]*:/.test(trimmed)) return null;
  const match = trimmed.match(/^([^?#]+)(\?[^#]*)?(#.*)?$/);
  if (!match) return null;
  const rawPath = match[1]!;
  const query = match[2] ?? "";
  const fragment = match[3] ?? "";
  const isDir = rawPath.endsWith("/");
  const stack: string[] = [];
  for (const part of rawPath.split("/")) {
    if (part === "" || part === ".") continue;
    if (part === "..") {
      if (stack.length === 0) return null;
      stack.pop();
      continue;
    }
    stack.push(part);
  }
  if (stack.length === 0) return null;
  const normalizedPath = new URL(stack.join("/"), "https://markdown.invalid/").pathname.slice(1);
  const branch = (repo.defaultBranch?.trim() || "HEAD")
    .split("/")
    .filter(Boolean)
    .map((part) => encodeURIComponent(part))
    .join("/");
  const kind = isDir ? "tree" : "blob";
  return `${repoWebBaseURL(repo)}/-/${kind}/${branch}/${normalizedPath}${query}${fragment}`;
}

function rewriteRepositoryURLs(root: HTMLElement, repo: RepoContext): void {
  const provider = canonicalProvider(repo.provider);
  for (const link of root.querySelectorAll("a[href]")) {
    const href = link.getAttribute("href")!;
    const source = attachmentURL(href, repo);
    if (source) {
      link.setAttribute("href", source);
      continue;
    }
    if (provider === "gitlab" && !link.classList.contains("item-ref")) {
      const relativeFileURL = gitLabRelativeRepoFileURL(href, repo);
      if (relativeFileURL) {
        link.setAttribute("href", relativeFileURL);
        link.setAttribute("target", "_blank");
        link.setAttribute("rel", "noopener noreferrer");
      }
    }
  }
  for (const image of root.querySelectorAll("img[src]")) {
    const src = image.getAttribute("src")!;
    const source =
      provider === "gitea" || provider === "forgejo" ? attachmentURL(src, repo) : proxiedMarkdownImageSource(src, repo);
    if (source) image.setAttribute("src", source);
  }
}

function proxiedMarkdownImageSource(source: string, repo: RepoContext): string | null {
  const provider = canonicalProvider(repo.provider);
  if (provider !== "github" && provider !== "gitlab") return null;
  try {
    let url: URL;
    if (provider === "gitlab") {
      const upload = gitLabUploadURL(source, repo);
      if (!upload) return null;
      url = upload;
    } else {
      url = new URL(source);
      if (url.protocol !== "https:") return null;
      if (!isProxiedGitHubImage(url, resolvedPlatformHost(repo.provider, repo.platformHost), repo.repoPath))
        return null;
    }
    const params = { source: url.toString() };
    return configuredAPIPath(
      providerUsesHostRoute(repo)
        ? getGetMarkdownImageOnHostUrl(providerHostRouteParams(repo), params)
        : getGetMarkdownImageUrl(providerRouteParams(repo), params),
    );
  } catch {
    return null;
  }
}

// GitHub images that need the repository credential: private user-attachments
// uploads, and files committed to this repository referenced through blob or
// raw web URLs. Other repositories' files stay on direct loading because the
// route's credential is only known to reach this repository. The server
// applies the same rules (internal/github/markdown_images.go).
function isProxiedGitHubImage(url: URL, host: string, repoPath: string): boolean {
  const urlHost = url.host.toLowerCase();
  const platformHost = host.toLowerCase();
  const segments = url.pathname.split("/").filter(Boolean);
  const inRepository = segments.slice(0, 2).join("/").toLowerCase() === repoPath.toLowerCase();
  if (urlHost === platformHost) {
    if (url.pathname.startsWith("/user-attachments/assets/")) return true;
    return inRepository && (segments[2] === "blob" || segments[2] === "raw") && segments.length >= 5;
  }
  if (urlHost === "raw.githubusercontent.com" && platformHost === "github.com") {
    return inRepository && segments.length >= 4;
  }
  return false;
}

// A GitLab upload the repository credential can read, as an absolute URL on
// the platform host. Images and videos share this rule, and so does the
// server (platform/gitlab/markdown_images.go).
function gitLabUploadURL(source: string, repo: RepoContext): URL | null {
  const host = resolvedPlatformHost(repo.provider, repo.platformHost);
  const path = source.replace(/^\//, "");
  let absolute = source;
  if (path.startsWith("uploads/")) absolute = `https://${host}/${repo.repoPath}/${path}`;
  else if (!/^https:\/\//i.test(source)) absolute = `https://${host}/${path}`;
  let url: URL;
  try {
    url = new URL(absolute);
  } catch {
    return null;
  }
  if (url.host.toLowerCase() !== host.toLowerCase()) return null;
  if (url.pathname.startsWith(`/${repo.repoPath}/uploads/`) || /^\/-\/project\/\d+\/uploads\//.test(url.pathname))
    return url;
  return null;
}

function newMediaNonce(): string {
  const crypto = globalThis.crypto;
  if (crypto?.randomUUID) return crypto.randomUUID();
  if (crypto?.getRandomValues) {
    const bytes = new Uint8Array(16);
    crypto.getRandomValues(bytes);
    return Array.from(bytes, (byte) => byte.toString(16).padStart(2, "0")).join("");
  }
  return `${Date.now()}-${mediaNonceFallbackCounter++}`;
}

// One highlighted piece of a shell command, colored for each app theme.
export interface ShellToken {
  content: string;
  light?: string | undefined;
  dark?: string | undefined;
}

// Highlights a shell command with the code-fence themes. Returns tokens
// instead of HTML so callers render text nodes and need no sanitizing.
export const highlightShellCommandEffect = Effect.fn("Markdown.highlightShell")(function* (command: string) {
  return yield* Effect.tryPromise({
    try: async (): Promise<ShellToken[]> => {
      const highlighter = await getSingletonHighlighter({
        themes: [SHIKI_THEMES.light, SHIKI_THEMES.dark],
        langs: [SHIKI_SHELL_LANG],
      });
      const { tokens } = highlighter.codeToTokens(command, {
        lang: SHIKI_SHELL_LANG,
        themes: SHIKI_THEMES,
        defaultColor: false,
      });
      return tokens.flatMap((line, index) => [
        ...(index > 0 ? [{ content: "\n" }] : []),
        ...line.map((token) => ({
          content: token.content,
          light: token.htmlStyle?.["--shiki-light"],
          dark: token.htmlStyle?.["--shiki-dark"],
        })),
      ]);
    },
    catch: (cause) => MarkdownRenderError.make({ cause }),
  });
});

export function renderMarkdown(raw: string, repo?: RepoContext, opts: RenderMarkdownOpts = {}): Promise<string> {
  if (!raw) return Promise.resolve("");
  const interactiveTasks = !!opts.interactiveTasks;
  const collapse = !!opts.collapseSingleLineBreaks;
  const repoKey = repo
    ? `${repo.provider}/${repo.platformHost ?? ""}/${repo.repoPath}\0${repo.itemURL ?? ""}\0${repo.webURL ?? ""}\0${repo.defaultBranch ?? ""}`
    : "";
  // A link rendered while a probe failed must not be reused after a later
  // probe confirms the video.
  const mediaKey = [...(opts.mediaOutcomes ?? [])]
    .map(([source, outcome]) => `${source}=${outcome}`)
    .sort()
    .join("\u0001");
  const key = `${repoKey}\0${interactiveTasks ? 1 : 0}\0${collapse ? 1 : 0}\0${mediaKey}\0${raw}`;
  const cached = htmlCache.get(key);
  if (cached !== undefined) return cached;

  const html = markdownRenderer(repo, opts).render(raw);
  if (htmlCache.size > 500) htmlCache.clear();
  htmlCache.set(key, html);
  html.catch(() => {
    htmlCache.delete(key);
  });
  return html;
}

const renderMarkdownAttempt = (raw: string, repo: RepoContext | undefined, opts: RenderMarkdownOpts) =>
  Effect.tryPromise({
    try: () => renderMarkdown(raw, repo, opts),
    catch: (cause) => MarkdownRenderError.make({ cause }),
  });

export const renderMarkdownEffect = Effect.fn("Markdown.render")(function* (
  raw: string,
  repo?: RepoContext,
  opts: RenderMarkdownOpts = {},
) {
  // GitHub decides from upload metadata whether a bare attachment link is a
  // video; Forge only has the URL, so it asks the media route first.
  const candidates = markdownMediaCandidates(raw, repo);
  const mediaOutcomes = candidates.length > 0 ? yield* resolveMarkdownMediaOutcomes(candidates) : opts.mediaOutcomes;
  return yield* renderMarkdownAttempt(raw, repo, { ...opts, mediaOutcomes });
});

// Renders with only the attachment answers already known, so highlighting
// never waits on a media probe that can take 30 seconds.
export const renderMarkdownKnownMediaEffect = Effect.fn("Markdown.renderKnownMedia")(function* (
  raw: string,
  repo?: RepoContext,
  opts: RenderMarkdownOpts = {},
) {
  const mediaOutcomes = opts.mediaOutcomes ?? settledMarkdownMediaOutcomes(markdownMediaCandidates(raw, repo));
  return yield* renderMarkdownAttempt(raw, repo, { ...opts, mediaOutcomes });
});

function markdownMediaCandidates(raw: string, repo?: RepoContext): MarkdownMediaCandidate[] {
  if (!repo) return [];
  return githubAttachmentParagraphSources(raw, repo).flatMap((source) => {
    const mediaURL = markdownMediaRequestPath(source, repo);
    return mediaURL === null ? [] : [{ source, mediaURL }];
  });
}

export function renderMarkdownSync(raw: string, repo?: RepoContext, opts: RenderMarkdownOpts = {}): string {
  if (!raw) return "";
  // Known answers apply at once, so a confirmed video mounts as a player
  // instead of a link that the probe later swaps out.
  const mediaOutcomes = opts.mediaOutcomes ?? settledMarkdownMediaOutcomes(markdownMediaCandidates(raw, repo));
  // Plain code keeps the first paint fast.
  return markdownRenderer(repo, { ...opts, mediaOutcomes }, true).renderSync(raw);
}
