// This pipeline stays on marked+DOMPurify directly rather than kit-ui's
// createMarkdownRenderer: interactive task lists need marked renderer
// overrides (checkbox/listitem/blockquote with per-render index state) and
// the non-data draggable attribute, neither expressible through kit's
// extensions/codeFence/data-* hook surface. The fence primitives that DO
// fit (escapeHtml, codeFenceLanguage, codeHighlightPlan and its budgets,
// allowedShikiStyle) are imported from kit-ui below, so highlighting
// budgets and the shiki style allowlist stay in parity by construction.
// kit-ui-check-ignore: task-list renderer overrides exceed kit markdown hooks
import { Marked } from "marked";
import { Effect, Schema } from "effect";
// kit-ui-check-ignore: task-list renderer overrides exceed kit markdown hooks
import type { RendererObject, TokenizerAndRendererExtension, Tokens } from "marked";
// kit-ui-check-ignore: sanitizer must run app-side around the custom renderer
import DOMPurify from "dompurify";
// kit-ui-check-ignore: sanitizer must run app-side around the custom renderer
import type { DOMPurify as DOMPurifyInstance, UponSanitizeAttributeHook } from "dompurify";
import { allowedShikiStyle, codeFenceLanguage, codeHighlightPlan, escapeHtml } from "@kenn-io/kit-ui/utils/markdown";
import { mermaidCodeFence } from "@kenn-io/kit-ui/utils/markdown-mermaid";
import { getSingletonHighlighter, type BundledLanguage, type Highlighter } from "shiki";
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
import type { ItemReferenceType } from "./item-reference.js";

export interface RepoContext {
  provider: string;
  platformHost?: string | undefined;
  owner: string;
  name: string;
  repoPath: string;
  itemURL?: string | undefined;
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
    typeof token.number !== "number" ||
    (token.itemType !== undefined && token.itemType !== "pr" && token.itemType !== "issue") ||
    typeof token.text !== "string"
  ) {
    throw new Error("Unexpected itemRef token shape");
  }
}

function renderItemRefToken(token: Tokens.Generic): string {
  assertItemRefToken(token);
  return `<a ${itemReferenceAnchorAttributes(token)}>${token.text}</a>`;
}

export function providerItemRefExtension(repo?: RepoContext): TokenizerAndRendererExtension {
  const supportsBangMR = canonicalProvider(repo?.provider ?? "") === "gitlab";
  return {
    name: "itemRef",
    level: "inline",
    start(src: string): number | undefined {
      const marker = supportsBangMR ? "[#!]" : "#";
      const crossIdx = src.search(new RegExp(`[\\w.-]+/[\\w./-]+${marker}\\d`));
      // Bare: look for # preceded by start or non-word
      const bareIdx = src.search(/(^|[^\w])#\d/);
      const mrBareIdx = supportsBangMR ? src.search(/(^|[^\w])!\d/) : -1;
      const adjusted = bareIdx >= 0 && src[bareIdx] !== "#" ? bareIdx + 1 : bareIdx;
      const adjustedMR = mrBareIdx >= 0 && src[mrBareIdx] !== "!" ? mrBareIdx + 1 : mrBareIdx;
      return [crossIdx, adjusted, adjustedMR].filter((idx) => idx >= 0).sort((a, b) => a - b)[0];
    },
    tokenizer(
      this: { lexer?: { state?: { inLink?: boolean; inRawBlock?: boolean } } },
      src: string,
    ): ItemRefToken | undefined {
      const state = this.lexer?.state;
      if (state?.inLink || state?.inRawBlock || !repo) return undefined;

      const crossMatch = src.match(/^([\w.-]+(?:\/[\w.-]+)+)([#!])(\d+)(?!\w)/);
      if (crossMatch) {
        const repoPath = crossMatch[1]!;
        const marker = crossMatch[2]!;
        if (marker === "!" && !supportsBangMR) return undefined;
        const parts = repoPath.split("/");
        const name = parts.pop()!;
        const owner = parts.join("/");
        return {
          type: "itemRef",
          raw: crossMatch[0],
          provider: repo.provider,
          platformHost: repo.platformHost,
          owner,
          name,
          repoPath,
          number: parseInt(crossMatch[3]!, 10),
          itemType: marker === "!" ? "pr" : supportsBangMR ? "issue" : undefined,
          text: crossMatch[0],
        };
      }

      if (supportsBangMR) {
        const mrBareMatch = src.match(/^!(\d+)(?!\w)/);
        if (mrBareMatch) {
          return {
            type: "itemRef",
            raw: mrBareMatch[0],
            provider: repo.provider,
            platformHost: repo.platformHost,
            owner: repo.owner,
            name: repo.name,
            repoPath: repo.repoPath,
            number: parseInt(mrBareMatch[1]!, 10),
            itemType: "pr",
            text: mrBareMatch[0],
          };
        }
      }

      const bareMatch = src.match(/^#(\d+)(?!\w)/);
      if (bareMatch) {
        return {
          type: "itemRef",
          raw: bareMatch[0],
          provider: repo.provider,
          platformHost: repo.platformHost,
          owner: repo.owner,
          name: repo.name,
          repoPath: repo.repoPath,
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

// Per-render state for the custom checkbox renderer. Marked is single-
// threaded synchronous, so a module-level variable is safe.
//
// `itemStack` is a stack of pending listitem invocation scopes. When a
// listitem fires, it pushes a fresh frame; the checkbox renderer (for
// THIS item's `[ ]`) writes its allocated index to the top frame; the
// listitem reads the same frame back on its way out and pops. Nested
// task children push their own frames on top, so a parent's frame is
// preserved while inner items emit their own checkboxes.
type ListItemFrame = { checkboxIndex: number };
let renderState: {
  taskIndex: number;
  interactiveTasks: boolean;
  highlightCode: boolean;
  highlightedCodeTokens?: WeakSet<Tokens.Code> | undefined;
  shikiNonce: string;
  itemStack: ListItemFrame[];
  // Counts blockquote nesting depth so listitem can detect when it
  // sits inside `> ...`. The source-side task helpers (task-list.ts)
  // don't enter blockquotes, so the renderer must skip interactivity
  // there — otherwise data-task-index values would drift from the
  // source and clicks would mutate the wrong line.
  blockquoteDepth: number;
  repo?: RepoContext | undefined;
  mediaOutcomes?: ReadonlyMap<string, MarkdownMediaOutcome> | undefined;
} = {
  taskIndex: 0,
  interactiveTasks: false,
  highlightCode: true,
  highlightedCodeTokens: undefined,
  shikiNonce: "",
  itemStack: [],
  blockquoteDepth: 0,
  repo: undefined,
};

const htmlCache = new Map<string, Promise<string>>();
const markedCache = new Map<string, Marked>();
const MARKDOWN_ALLOWED_ATTRS = [
  "style",
  "target",
  "data-provider",
  "data-platform-host",
  "data-owner",
  "data-name",
  "data-repo-path",
  "data-number",
  "data-item-type",
  "data-external-url",
  "data-task-index",
  "data-kenn-forge-shiki",
  "data-kenn-forge-media",
  "draggable",
];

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

const SHIKI_LIGHT_THEME = "github-light-default";
const SHIKI_DARK_THEME = "github-dark-default";
const SHIKI_THEMES = {
  light: SHIKI_LIGHT_THEME,
  dark: SHIKI_DARK_THEME,
} as const;
const SHIKI_PLAINTEXT_LANG = "text";
const SHIKI_SHELL_LANG = "shellscript";
const SHIKI_GENERATED_ATTR = "data-kenn-forge-shiki";
// Marks players this renderer generated, so the sanitizer can tell them from
// raw <video> markup in the source. Stripped from the output.
const MEDIA_GENERATED_ATTR = "data-kenn-forge-media";
const GITLAB_VIDEO_EXTENSION = /\.(mp4|m4v|mov|webm|ogv)$/i;
let shikiHighlighter: Highlighter | undefined;
let shikiHighlighterPromise: Promise<Highlighter> | undefined;
let shikiNonceFallbackCounter = 0;

function getShikiHighlighter(): Promise<Highlighter> {
  shikiHighlighterPromise ??= getSingletonHighlighter({
    themes: [SHIKI_LIGHT_THEME, SHIKI_DARK_THEME],
    langs: [],
  }).then((highlighter) => {
    shikiHighlighter = highlighter;
    return highlighter;
  });
  return shikiHighlighterPromise;
}

function plainCodeBlock(text: string): string {
  return `<pre><code>${escapeHtml(text)}</code></pre>`;
}

function renderHighlightedCode(token: Tokens.Code): string {
  if (!renderState.highlightCode || !shikiHighlighter) return plainCodeBlock(token.text);
  if (!renderState.highlightedCodeTokens?.has(token)) return plainCodeBlock(token.text);
  const lang = codeFenceLanguage(token.lang);
  try {
    return markTrustedShikiHtml(
      shikiHighlighter.codeToHtml(token.text, { lang, themes: SHIKI_THEMES, defaultColor: false }),
    );
  } catch {
    return markTrustedShikiHtml(
      shikiHighlighter.codeToHtml(token.text, {
        lang: SHIKI_PLAINTEXT_LANG,
        themes: SHIKI_THEMES,
        defaultColor: false,
      }),
    );
  }
}

function markTrustedShikiHtml(html: string): string {
  const marker = `${SHIKI_GENERATED_ATTR}="${renderState.shikiNonce}"`;
  return html.replace("<pre ", `<pre ${marker} `).replaceAll("<span ", `<span ${marker} `);
}

const taskListRenderer: RendererObject = {
  // A pasted provider URL for a pull request or issue on the rendering
  // repository's host becomes an in-app item reference. Marked routes
  // bare autolinked URLs and [text](url) links through this same hook, so
  // both forms stay inside kenn-forge instead of opening the provider site.
  link(token) {
    const repo = renderState.repo;
    const ref = repo ? parseProviderItemURL(token.href, repo) : null;
    if (!ref) return false;
    const text = this.parser.parseInline(token.tokens);
    return `<a ${itemReferenceAnchorAttributes(ref)}>${text}</a>`;
  },
  // GitHub plays an attachment link that is the whole paragraph, once the
  // probe has confirmed the attachment is a video.
  paragraph(token): string | false {
    const repo = renderState.repo;
    if (!repo || canonicalProvider(repo.provider) !== "github") return false;
    const source = standaloneAttachmentLink(token, repo);
    if (!source || renderState.mediaOutcomes?.get(source) !== "video") return false;
    return generatedPlayer(source);
  },
  // GitLab plays image syntax that names a video file.
  image(token): string | false {
    const repo = renderState.repo;
    if (!repo || canonicalProvider(repo.provider) !== "gitlab") return false;
    const path = token.href.split(/[?#]/, 1)[0] ?? "";
    if (!GITLAB_VIDEO_EXTENSION.test(path)) return false;
    return generatedPlayer(gitLabUploadURL(token.href, repo)?.toString() ?? token.href);
  },
  blockquote(token): string {
    renderState.blockquoteDepth++;
    const inner = this.parser.parse(token.tokens);
    renderState.blockquoteDepth--;
    return `<blockquote>\n${inner}</blockquote>\n`;
  },
  code(token: Tokens.Code): string | false {
    return mermaidCodeFence(token.text, codeFenceLanguage(token.lang)) ?? renderHighlightedCode(token);
  },
  // The checkbox renderer is called during the recursive parse
  // of a listitem's inner tokens. It allocates the next task
  // index and writes it onto the top frame of itemStack so the
  // enclosing listitem can pick up THIS item's index — even if
  // nested children push and pop frames of their own first.
  // The source-side helpers (task-list.ts) don't enter
  // blockquotes, so inside one emit the default disabled
  // checkbox to keep indices aligned.
  checkbox({ checked }): string {
    const inBlockquote = renderState.blockquoteDepth > 0;
    const interactive = renderState.interactiveTasks && !inBlockquote;
    const checkedAttr = checked ? ' checked=""' : "";
    if (interactive) {
      const index = renderState.taskIndex++;
      const stack = renderState.itemStack;
      if (stack.length > 0) {
        stack[stack.length - 1]!.checkboxIndex = index;
      }
      // kit-ui-check-ignore: generated sanitized HTML uses delegated task indices and cannot instantiate a Svelte Checkbox
      return `<input${checkedAttr} type="checkbox" data-task-index="${renderState.shikiNonce}:${index}">`;
    }
    // kit-ui-check-ignore: generated sanitized HTML uses delegated task indices and cannot instantiate a Svelte Checkbox
    return `<input${checkedAttr} disabled="" type="checkbox">`;
  },
  listitem(token): string {
    const frame: ListItemFrame = { checkboxIndex: -1 };
    renderState.itemStack.push(frame);
    const inner = this.parser.parse(token.tokens);
    renderState.itemStack.pop();
    if (!token.task) return `<li>${inner}</li>\n`;
    const interactive = renderState.interactiveTasks && renderState.blockquoteDepth === 0;
    if (!interactive) {
      return `<li class="task-list-item">${inner}</li>\n`;
    }
    const index = frame.checkboxIndex;
    const handle =
      `<span class="task-drag-handle" ` +
      `data-task-index="${renderState.shikiNonce}:${index}" ` +
      `draggable="true" ` +
      `role="button" ` +
      `tabindex="-1" ` +
      `aria-label="Drag to reorder">` +
      DRAG_HANDLE_SVG +
      `</span>`;
    return (
      `<li class="task-list-item task-list-item--interactive" ` +
      `data-task-index="${renderState.shikiNonce}:${index}">` +
      `${handle}${inner}</li>\n`
    );
  },
};

function getMarked(repo?: RepoContext, opts: RenderMarkdownOpts = {}): Marked {
  const collapse = !!opts.collapseSingleLineBreaks;
  const key = `${collapse ? 1 : 0}\0${repo ? `${repo.provider}/${repo.platformHost ?? ""}/${repo.repoPath}` : ""}`;
  let instance = markedCache.get(key);
  if (!instance) {
    instance = new Marked({ breaks: !collapse, gfm: true });
    instance.use({ extensions: [providerItemRefExtension(repo)] });
    instance.use({
      renderer: taskListRenderer,
    });
    markedCache.set(key, instance);
  }
  return instance;
}

// The block tokens every render starts from. Repository references and line
// break handling only affect inline text, so they are not needed here.
export function lexMarkdown(raw: string): Tokens.Generic[] {
  return getMarked().lexer(raw) as Tokens.Generic[];
}

export interface RenderedMarkdownBlock {
  key: string;
  startLine: number;
  endLine: number;
  html: string;
}

function resetRenderState(
  opts: RenderMarkdownOpts,
  repo?: RepoContext,
  highlightCode = true,
  highlightedCodeTokens?: WeakSet<Tokens.Code>,
): void {
  renderState = {
    taskIndex: 0,
    interactiveTasks: !!opts.interactiveTasks,
    highlightCode,
    highlightedCodeTokens,
    shikiNonce: shikiNonce(),
    itemStack: [],
    blockquoteDepth: 0,
    repo,
    mediaOutcomes: opts.mediaOutcomes,
  };
}

function generatedPlayer(source: string): string {
  return `<video ${MEDIA_GENERATED_ATTR}="${renderState.shikiNonce}" src="${escapeHtml(source)}"></video>\n`;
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
  getMarked(repo).walkTokens(getMarked(repo).lexer(raw), (token) => {
    if (token.type !== "paragraph") return;
    const source = standaloneAttachmentLink(token as Tokens.Paragraph, repo);
    if (source && !sources.includes(source)) sources.push(source);
  });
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
  resetRenderState({});
  // A parsed document is inert, so nothing loads or plays before the rules apply.
  const { body } = new DOMParser().parseFromString(html, "text/html");
  normalizeMarkdownVideos(body);
  return body.innerHTML;
}

// Applies each provider's rule for <video> markup. Generated players carry
// this render's nonce; anything else came from the source text.
function normalizeMarkdownVideos(root: HTMLElement): void {
  const repo = renderState.repo;
  const provider = repo ? canonicalProvider(repo.provider) : "";
  for (const video of root.querySelectorAll("video")) {
    const generated = video.getAttribute(MEDIA_GENERATED_ATTR) === renderState.shikiNonce;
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
  let origin = `https://${host}`;
  if (repo.itemURL) {
    try {
      const item = new URL(repo.itemURL);
      if (item.protocol === "http:" || item.protocol === "https:") origin = item.origin;
    } catch {
      // Keep the platform host when the item URL is malformed.
    }
  }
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

// A private instance configured once. Passing the config per call made
// DOMPurify parse it again for every body, and the shared default instance
// carries other pipelines' hooks, so these could not stay registered on it.
let markdownPurifier: DOMPurifyInstance | undefined;

function getMarkdownPurifier(): DOMPurifyInstance {
  if (markdownPurifier === undefined) {
    markdownPurifier = DOMPurify();
    markdownPurifier.setConfig({ ADD_ATTR: MARKDOWN_ALLOWED_ATTRS, RETURN_DOM: true });
    markdownPurifier.addHook("uponSanitizeAttribute", shikiStyleSanitizer);
    markdownPurifier.addHook("uponSanitizeAttribute", markdownURLSanitizer);
    markdownPurifier.addHook("uponSanitizeAttribute", taskIndexSanitizer);
  }
  return markdownPurifier;
}

function sanitizeMarkdownHtml(html: string): string {
  // The instance config sets RETURN_DOM, which the sanitize overloads cannot see.
  const body: unknown = getMarkdownPurifier().sanitize(html);
  if (!(body instanceof HTMLElement)) throw new Error("DOMPurify returned a non-element document root");
  normalizeMarkdownVideos(body);
  return body.innerHTML.replaceAll(new RegExp(`\\s${SHIKI_GENERATED_ATTR}="[^"]*"`, "g"), "");
}

// The renderer writes task positions behind this render's nonce. One written
// in the source text would send a click to another task.
const taskIndexSanitizer: UponSanitizeAttributeHook = (_node, data) => {
  if (data.attrName !== "data-task-index") return;
  const prefix = `${renderState.shikiNonce}:`;
  if (data.attrValue.startsWith(prefix)) data.attrValue = data.attrValue.slice(prefix.length);
  else data.keepAttr = false;
};

const markdownURLSanitizer: UponSanitizeAttributeHook = (node, data) => {
  const repo = renderState.repo;
  if (!repo) return;
  const tag = node.tagName.toLowerCase();
  if (data.attrName === "href" && tag === "a") {
    data.attrValue = attachmentURL(data.attrValue, repo) ?? data.attrValue;
  } else if (data.attrName === "src" && tag === "img") {
    const provider = canonicalProvider(repo.provider);
    const source =
      provider === "gitea" || provider === "forgejo"
        ? attachmentURL(data.attrValue, repo)
        : proxiedMarkdownImageSource(data.attrValue, repo);
    if (source) data.attrValue = source;
  }
};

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

function shikiNonce(): string {
  const crypto = globalThis.crypto;
  if (crypto?.randomUUID) return crypto.randomUUID();
  if (crypto?.getRandomValues) {
    const bytes = new Uint8Array(16);
    crypto.getRandomValues(bytes);
    return Array.from(bytes, (byte) => byte.toString(16).padStart(2, "0")).join("");
  }
  return `${Date.now()}-${shikiNonceFallbackCounter++}`;
}

const shikiStyleSanitizer: UponSanitizeAttributeHook = (node, data) => {
  if (data.attrName !== "style") return;
  const tagName = node.tagName.toLowerCase();
  const trustedShikiNode = node.getAttribute(SHIKI_GENERATED_ATTR) === renderState.shikiNonce;
  const isStyledShikiNode =
    trustedShikiNode &&
    ((tagName === "pre" && node.classList.contains("shiki")) || (tagName === "span" && node.closest("pre.shiki")));
  const allowed = isStyledShikiNode ? allowedShikiStyle(data.attrValue) : "";
  if (allowed) data.attrValue = allowed;
  else data.keepAttr = false;
};

function visibleTokenLineCount(raw: string): number {
  if (!raw) return 0;
  const visibleRaw = raw.endsWith("\n") ? raw.slice(0, -1) : raw;
  if (!visibleRaw) return 0;
  return visibleRaw.split("\n").length;
}

function tokenLineBreakCount(raw: string): number {
  return raw.match(/\n/g)?.length ?? 0;
}

function tokenRendersVisibleBlock(token: Tokens.Generic): boolean {
  return token.type !== "space" && token.type !== "def";
}

function detailsDepthDelta(token: Tokens.Generic): number {
  if (token.type !== "html") return 0;
  let depth = 0;
  for (const match of token.raw.matchAll(/<\/?details\b[^>]*>/gi)) {
    depth += match[0].startsWith("</") ? -1 : 1;
  }
  return depth;
}

function opensDetailsBlock(token: Tokens.Generic): boolean {
  return detailsDepthDelta(token) > 0;
}

function tokenRaw(tokens: Tokens.Generic[]): string {
  return tokens.map((token) => token.raw).join("");
}

async function loadCodeFenceLanguage(lang: string, highlighter: Highlighter): Promise<void> {
  if (lang === SHIKI_PLAINTEXT_LANG) return;
  try {
    const resolvedLang = highlighter.resolveLangAlias(lang);
    if (highlighter.getLoadedLanguages().includes(resolvedLang)) return;
    await highlighter.loadLanguage(lang as BundledLanguage);
  } catch {
    // Unknown fence info strings render as escaped plain text.
  }
}

async function loadCodeFenceLanguages(languages: string[]): Promise<void> {
  if (languages.length === 0) return;
  const highlighter = shikiHighlighter ?? (await getShikiHighlighter());
  await Promise.all(languages.map((lang) => loadCodeFenceLanguage(lang, highlighter)));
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
      const highlighter = shikiHighlighter ?? (await getShikiHighlighter());
      await loadCodeFenceLanguage(SHIKI_SHELL_LANG, highlighter);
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

export function renderMarkdownBlocks(
  raw: string,
  repo?: RepoContext,
  opts: RenderMarkdownOpts = {},
): RenderedMarkdownBlock[] {
  if (!raw) return [];
  const marked = getMarked(repo);
  const tokens = marked.lexer(raw) as Tokens.Generic[];
  // Rich-preview block slicing is synchronous by design; keep code fences
  // plain here instead of making output depend on prior async Shiki loads.
  resetRenderState(opts, repo, false);
  const blocks: RenderedMarkdownBlock[] = [];
  let line = 1;
  for (let i = 0; i < tokens.length; i++) {
    const token = tokens[i]!;
    const startLine = line;
    if (opensDetailsBlock(token)) {
      const groupedTokens = [token];
      let depth = detailsDepthDelta(token);
      while (depth > 0 && i + 1 < tokens.length) {
        const next = tokens[++i]!;
        groupedTokens.push(next);
        depth += detailsDepthDelta(next);
      }
      const raw = tokenRaw(groupedTokens);
      const lineCount = visibleTokenLineCount(raw);
      if (lineCount > 0) {
        blocks.push({
          key: `${blocks.length}:details:${startLine}`,
          startLine,
          endLine: startLine + lineCount - 1,
          html: sanitizeMarkdownHtml(marked.parser(groupedTokens) as string),
        });
      }
      line += tokenLineBreakCount(raw);
      continue;
    }
    const lineCount = visibleTokenLineCount(token.raw);
    if (tokenRendersVisibleBlock(token) && lineCount > 0) {
      blocks.push({
        key: `${blocks.length}:${token.type}:${startLine}`,
        startLine,
        endLine: startLine + lineCount - 1,
        html: sanitizeMarkdownHtml(marked.parser([token]) as string),
      });
    }
    line += tokenLineBreakCount(token.raw);
  }
  return blocks;
}

export function extractMarkdownDefinitionLines(raw: string, repo?: RepoContext): string[] {
  if (!raw) return [];
  const marked = getMarked(repo);
  const tokens = marked.lexer(raw) as Tokens.Generic[];
  const lines: string[] = [];
  for (const token of tokens) {
    if (token.type !== "def" || !token.raw) continue;
    const raw = token.raw.endsWith("\n") ? token.raw.slice(0, -1) : token.raw;
    if (raw) lines.push(...raw.split("\n"));
  }
  return lines;
}

export function renderMarkdown(raw: string, repo?: RepoContext, opts: RenderMarkdownOpts = {}): Promise<string> {
  if (!raw) return Promise.resolve("");
  const interactiveTasks = !!opts.interactiveTasks;
  const collapse = !!opts.collapseSingleLineBreaks;
  const repoKey = repo ? `${repo.provider}/${repo.platformHost ?? ""}/${repo.repoPath}\0${repo.itemURL ?? ""}` : "";
  // A link rendered while a probe failed must not be reused after a later
  // probe confirms the video.
  const mediaKey = [...(opts.mediaOutcomes ?? [])]
    .map(([source, outcome]) => `${source}=${outcome}`)
    .sort()
    .join("\u0001");
  const key = `${repoKey}\0${interactiveTasks ? 1 : 0}\0${collapse ? 1 : 0}\0${mediaKey}\0${raw}`;
  const cached = htmlCache.get(key);
  if (cached !== undefined) return cached;

  const html = renderMarkdownUncached(raw, repo, opts);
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

async function renderMarkdownUncached(
  raw: string,
  repo: RepoContext | undefined,
  opts: RenderMarkdownOpts,
): Promise<string> {
  const marked = getMarked(repo, opts);
  const tokens = marked.lexer(raw) as Tokens.Generic[];
  // Mermaid fences render as diagram markup, so they never spend the
  // shared highlight budget.
  const highlightPlan = codeHighlightPlan(marked, tokens, (_code, lang) => lang === "mermaid");
  await loadCodeFenceLanguages(highlightPlan.languages);
  return renderMarkdownTokens(marked, tokens, opts, repo, true, highlightPlan.tokens);
}

function markdownMediaCandidates(raw: string, repo?: RepoContext): MarkdownMediaCandidate[] {
  if (!repo) return [];
  return githubAttachmentParagraphSources(raw, repo).flatMap((source) => {
    const mediaURL = markdownMediaRequestPath(source, repo);
    return mediaURL === null ? [] : [{ source, mediaURL }];
  });
}

export function renderMarkdownSync(raw: string, repo?: RepoContext, opts: RenderMarkdownOpts = {}): string {
  if (!raw) return "";
  const marked = getMarked(repo, opts);
  const tokens = marked.lexer(raw) as Tokens.Generic[];
  // Known answers apply at once, so a confirmed video mounts as a player
  // instead of a link that the probe later swaps out.
  const mediaOutcomes = opts.mediaOutcomes ?? settledMarkdownMediaOutcomes(markdownMediaCandidates(raw, repo));
  return renderMarkdownTokens(marked, tokens, { ...opts, mediaOutcomes }, repo, false);
}

function renderMarkdownTokens(
  marked: Marked,
  tokens: Tokens.Generic[],
  opts: RenderMarkdownOpts,
  repo?: RepoContext,
  highlightCode = true,
  highlightedCodeTokens?: WeakSet<Tokens.Code>,
): string {
  resetRenderState(opts, repo, highlightCode, highlightedCodeTokens);
  return sanitizeMarkdownHtml(marked.parser(tokens) as string);
}
