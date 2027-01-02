<script lang="ts">
  import { Effect } from "effect";
  import { slug } from "github-slugger";
  import { untrack } from "svelte";
  import Modal from "../shared/Modal.svelte";
  import { decodeURIComponentSafe } from "../../utils/decode-uri-component.js";
  import { renderDocsMarkdown, renderHighlightedDocsMarkdown, type DocsMarkdownOptions } from "../../api/docs/markdown";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import { observeIntersections } from "../../browser/observers.js";

  const runtime = getAppRuntime();

  export interface HeadingEntry {
    id: string;
    level: number;
    text: string;
  }

  export interface DocMarkdownState {
    headings: HeadingEntry[];
    activeId: string | null;
  }

  interface Props {
    source: string;
    options: DocsMarkdownOptions;
    onState?: (state: DocMarkdownState) => void;
    onSelectDoc?: (relPath: string, anchor?: string) => void;
    onSelectKataReference?: (reference: string, project?: string, kind?: "reference" | "uid") => void;
    // Bind to scroll the doc to a specific heading. Set by parent when
    // route includes an anchor, or when the user clicks an outline entry.
    scrollToAnchor?: string | null;
    // Fired once a scroll for the current scrollToAnchor has been
    // attempted, so the parent can treat the anchor as one-shot and not
    // re-apply it to a later document that has the same heading id.
    onAnchorConsumed?: () => void;
  }

  let {
    source,
    options,
    onState,
    onSelectDoc,
    onSelectKataReference,
    scrollToAnchor = null,
    onAnchorConsumed,
  }: Props = $props();

  let container: HTMLDivElement | null = $state(null);
  let selected: { element: HTMLElement; offset: number } | undefined;
  let ambiguous: { candidates: string[]; anchor?: string } | null = $state(null);

  let html = $derived(renderDocsMarkdown(source, options));
  // Heading scan runs over the rendered HTML string, not the DOM, so the
  // outline is in sync with what's about to be rendered without waiting
  // for a paint or microtask. IntersectionObserver still attaches once
  // the container is live (see effect below).
  let headings: HeadingEntry[] = $derived(extractHeadings(html));

  // The first paint colors only languages already loaded. Color the rest once
  // theirs load, inside the `pre` elements on the page: replacing one would
  // break `{@html}`, which tracks its first and last nodes.
  $effect(() => {
    void [html, source]; // a new fence language can leave the HTML the same
    if (!container?.querySelector("pre > code")) return;
    const execution = untrack(() =>
      runtime.runCommand(
        Effect.tryPromise(() => renderHighlightedDocsMarkdown(source, options)).pipe(
          Effect.flatMap((rendered) => Effect.sync(() => colorCode(rendered))),
        ),
        { operation: "highlight document code", safeContext: { length: source.length }, onFailure: () => {} },
      ),
    );
    return execution.interrupt;
  });

  $effect(() => {
    void html;
    const scroller = container?.parentElement;
    if (!container || !scroller) return;
    selected = undefined;
    onState?.({ headings, activeId: headings[0]?.id ?? null });
    if (typeof IntersectionObserver === "undefined") return;
    const headingElements = container.querySelectorAll<HTMLHeadingElement>("h1,h2,h3,h4,h5,h6");
    const execution = untrack(() =>
      runtime.runCommand(
        Effect.scoped(
          observeIntersections(
            headingElements,
            (entries) => {
              // A selected heading near the end stays short of the top, so keep
              // it highlighted until it moves on screen. Content that grows above
              // it changes scrollTop without moving it.
              if (selected && Math.abs(offsetIn(scroller, selected.element) - selected.offset) <= 1) return;
              selected = undefined;
              for (const entry of entries) {
                if (!entry.isIntersecting || !(entry.target instanceof HTMLElement)) continue;
                onState?.({ headings, activeId: entry.target.id });
                return;
              }
            },
            { rootMargin: "0px 0px -75% 0px", threshold: 0 },
          ).pipe(Effect.andThen(Effect.never)),
        ),
        { operation: "observe document headings", safeContext: {}, onFailure: () => {} },
      ),
    );
    return execution.interrupt;
  });

  $effect(() => {
    const id = scrollToAnchor;
    if (!container || !id) return;
    const execution = untrack(() =>
      runtime.runMicrotask(
        () => {
          scrollHeadingIntoView(id);
          onAnchorConsumed?.();
        },
        { operation: "scroll document heading into view", safeContext: { heading: id } },
      ),
    );
    return execution.interrupt;
  });

  function colorCode(rendered: string) {
    if (!container) return;
    const template = document.createElement("template");
    template.innerHTML = rendered;
    const colored = template.content.querySelectorAll("pre > code");
    container.querySelectorAll("pre > code").forEach((code, index) => {
      const from = colored[index]?.parentElement;
      if (!from?.classList.contains("shiki")) return;
      const block = code.parentElement!;
      for (const { name, value } of from.attributes) block.setAttribute(name, value);
      block.replaceChildren(...from.childNodes);
    });
  }

  function extractHeadings(rawHtml: string): HeadingEntry[] {
    const template = document.createElement("template");
    template.innerHTML = rawHtml;
    const result: HeadingEntry[] = [];
    for (const heading of template.content.querySelectorAll<HTMLHeadingElement>(
      "h1[id], h2[id], h3[id], h4[id], h5[id], h6[id]",
    )) {
      const id = heading.getAttribute("id");
      if (!id) continue;
      const level = Number.parseInt(heading.tagName.slice(1), 10);
      const text = (heading.textContent ?? "").trim();
      result.push({ id, level, text });
    }
    return result;
  }

  function scrollHeadingIntoView(id: string) {
    if (!container) return;
    // An ID written in HTML matches as written; link text such as
    // "Getting Started" matches the ID generated for that heading.
    const el =
      container.querySelector<HTMLElement>(`#${escapeCssIdent(id)}`) ??
      container.querySelector<HTMLElement>(`#${escapeCssIdent(slug(id) || id)}`);
    // Instant scroll — smooth scrolling stalls perceived response on
    // long documents and the heading is already visually targeted, so
    // there's nothing for the animation to communicate.
    if (!el) return;
    el.scrollIntoView({ behavior: "auto", block: "start" });
    const scroller = container.parentElement;
    if (scroller && headings.some((heading) => heading.id === el.id)) {
      // A hidden heading has no position to hold.
      selected = el.checkVisibility?.() === false ? undefined : { element: el, offset: offsetIn(scroller, el) };
      onState?.({ headings, activeId: el.id });
    }
  }

  function offsetIn(scroller: Element, element: Element): number {
    return element.getBoundingClientRect().top - scroller.getBoundingClientRect().top;
  }

  function escapeCssIdent(value: string): string {
    if (typeof CSS !== "undefined" && typeof CSS.escape === "function") {
      return CSS.escape(value);
    }
    return value.replace(/[^a-zA-Z0-9_-]/g, "\\$&");
  }

  function handleClick(event: MouseEvent) {
    const target = event.target;
    if (!(target instanceof Element)) return;
    const anchor = target.closest("a");
    if (!anchor) return;

    const wikilinkKind = anchor.getAttribute("data-wikilink");
    const docLink = anchor.getAttribute("data-doc-link");
    const linkAnchor = anchor.getAttribute("data-anchor") ?? undefined;
    const kataLink = anchor.getAttribute("data-kata-link");
    const anchorLink = anchor.getAttribute("data-anchor-link");
    const kataShortId = anchor.getAttribute("data-kata-short-id");
    const kataProject = anchor.getAttribute("data-kata-project") ?? undefined;

    if (wikilinkKind === "ambiguous" && docLink) {
      event.preventDefault();
      ambiguous = linkAnchor
        ? { candidates: docLink.split("|"), anchor: linkAnchor }
        : { candidates: docLink.split("|") };
      return;
    }
    if (docLink !== null) {
      event.preventDefault();
      onSelectDoc?.(docLink, linkAnchor);
      return;
    }
    if (kataShortId) {
      event.preventDefault();
      onSelectKataReference?.(kataShortId, kataProject, "reference");
      return;
    }
    if (kataLink === "issue") {
      event.preventDefault();
      // The renderer parks the UID in data-kata-uid so the scheme
      // doesn't have to pass DOMPurify's URI allowlist.
      const uid =
        anchor.getAttribute("data-kata-uid") ?? (anchor.getAttribute("href") ?? "").replace(/^kata:\/\/issue\//, "");
      if (uid) onSelectKataReference?.(uid, undefined, "uid");
      return;
    }
    if (anchorLink) {
      event.preventDefault();
      const id = (anchor.getAttribute("href") ?? "").slice(1);
      if (!id) return;
      const heading = decodeURIComponentSafe(id);
      if (onSelectDoc) onSelectDoc(options.currentDocPath, heading);
      else scrollHeadingIntoView(heading);
      return;
    }
  }

  function chooseAmbiguous(path: string) {
    const anchor = ambiguous?.anchor;
    ambiguous = null;
    onSelectDoc?.(path, anchor);
  }

  function closeAmbiguous() {
    ambiguous = null;
  }
</script>

<!--
  Click delegation is the only practical way to intercept anchors inside
  the {@html ...} payload — those links don't exist in the Svelte tree
  for direct listeners. Anchors inside still get keyboard activation
  via the browser default for <a> elements.
-->
<!-- svelte-ignore a11y_click_events_have_key_events -->
<!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
<div class="doc-markdown" bind:this={container} onclick={handleClick} role="document">
  {@html html}
</div>

<Modal open={ambiguous !== null} title="Pick a note" onClose={closeAmbiguous} width={420} showClose>
  <p class="picker-hint">Multiple notes share this name. Choose one:</p>
  <ul class="picker-list">
    {#each ambiguous?.candidates ?? [] as candidate (candidate)}
      <li>
        <button class="picker-row" type="button" onclick={() => chooseAmbiguous(candidate)}>
          {candidate}
        </button>
      </li>
    {/each}
  </ul>
</Modal>

<style>
  .doc-markdown {
    color: var(--text-primary);
    /* 16px matches IssueDetail body so editorial prose reads at the
       same size across Tasks and Docs. Held as a literal (not --fs-md,
       which is chrome-scale 14px) for the same reason called out in
       app.css. */
    font-size: var(--font-size-lg);
    line-height: 1.65;
  }

  .doc-markdown :global(h1),
  .doc-markdown :global(h2),
  .doc-markdown :global(h3),
  .doc-markdown :global(h4),
  .doc-markdown :global(h5),
  .doc-markdown :global(h6) {
    line-height: 1.25;
    letter-spacing: -0.01em;
    color: var(--text-primary);
    scroll-margin-top: 16px;
  }

  .doc-markdown :global(h1) {
    font-size: var(--font-size-4xl);
    margin: 0 0 12px;
    font-weight: 700;
  }
  .doc-markdown :global(h2) {
    font-size: var(--font-size-3xl);
    margin: 22px 0 10px;
    font-weight: 600;
  }
  .doc-markdown :global(h3) {
    font-size: var(--font-size-doc-h3);
    margin: 18px 0 8px;
    font-weight: 600;
  }
  .doc-markdown :global(h4) {
    font-size: var(--font-size-doc-h4);
    margin: 14px 0 6px;
    font-weight: 600;
  }
  .doc-markdown :global(h5),
  .doc-markdown :global(h6) {
    font-size: var(--font-size-doc-body);
    margin: 12px 0 4px;
    font-weight: 600;
    color: var(--text-secondary);
  }

  .doc-markdown :global(p) {
    margin: 0 0 12px;
  }

  .doc-markdown :global(ul),
  .doc-markdown :global(ol) {
    margin: 0 0 12px;
    padding-left: 22px;
  }

  .doc-markdown :global(li + li) {
    margin-top: 4px;
  }

  .doc-markdown :global(li input) {
    margin: 0 7px 0 0;
    vertical-align: -0.1em;
  }

  /* The checkbox of a task takes the place of its bullet. A numbered task keeps its number. */
  .doc-markdown :global(ul > li:has(> input:first-child, > p:first-child > input:first-child)) {
    list-style: none;
  }

  .doc-markdown :global(ul > li > input:first-child),
  .doc-markdown :global(ul > li > p:first-child > input:first-child) {
    margin-left: -20px;
  }

  .doc-markdown :global(a) {
    color: var(--accent-blue);
    text-decoration: none;
    border-bottom: 1px solid color-mix(in srgb, var(--accent-blue) 25%, transparent);
    transition:
      border-color 0.15s,
      color 0.15s;
  }

  .doc-markdown :global(a:hover) {
    border-bottom-color: var(--accent-blue);
  }

  .doc-markdown :global(.wikilink) {
    color: var(--accent-blue);
    background: color-mix(in srgb, var(--accent-blue) 10%, transparent);
    padding: 0 4px;
    border-radius: var(--radius-sm);
    border-bottom: none;
  }

  .doc-markdown :global(.wikilink:hover) {
    background: color-mix(in srgb, var(--accent-blue) 18%, transparent);
  }

  .doc-markdown :global(.wikilink--ambiguous) {
    border-bottom: 1px dashed var(--accent-blue);
    background: color-mix(in srgb, var(--accent-blue) 6%, transparent);
  }

  .doc-markdown :global(.wikilink--missing) {
    color: var(--text-muted);
    background: var(--bg-inset);
    padding: 0 4px;
    border-radius: var(--radius-sm);
    text-decoration: line-through;
    cursor: not-allowed;
  }

  .doc-markdown :global(.kata-link) {
    color: var(--accent-blue);
    text-decoration: none;
    padding: 0 4px;
    border-radius: var(--radius-sm);
    background: var(--accent-blue-soft);
    font-family: var(--font-mono);
    font-size: var(--font-size-prose-small);
    cursor: pointer;
  }

  .doc-markdown :global(.kata-link:hover) {
    background: var(--accent-blue-line);
  }

  .doc-markdown :global(.kata-mention) {
    color: var(--accent-purple);
    background: var(--accent-blue-soft);
    padding: 0 4px;
    border-radius: var(--radius-sm);
    font-family: var(--font-mono);
    font-size: var(--font-size-prose-small);
  }

  .doc-markdown :global(code) {
    padding: 1px 5px;
    border-radius: var(--radius-sm);
    background: var(--bg-inset);
    font-family: var(--font-mono);
    font-size: var(--font-size-prose-small);
  }

  .doc-markdown :global(pre) {
    margin: 0 0 14px;
    padding: 12px 14px;
    border-radius: var(--radius-md);
    background: var(--bg-inset);
    overflow-x: auto;
    font-family: var(--font-mono);
    font-size: var(--font-size-prose-small);
    line-height: 1.5;
  }

  .doc-markdown :global(pre code) {
    background: transparent;
    padding: 0;
    font-size: inherit;
  }

  .doc-markdown :global(blockquote) {
    margin: 0 0 12px;
    padding: 4px 0 4px 14px;
    border-left: 3px solid var(--border-default);
    color: var(--text-secondary);
  }

  .doc-markdown :global(details) {
    margin: 0 0 12px;
  }

  .doc-markdown :global(summary) {
    cursor: pointer;
    font-weight: 600;
  }

  .doc-markdown :global(details[open] > summary) {
    margin-bottom: 8px;
  }

  .doc-markdown :global(img) {
    max-width: 100%;
    height: auto;
    border-radius: var(--radius-md);
    margin: 4px 0 16px;
  }

  .doc-markdown :global(table) {
    border-collapse: collapse;
    margin: 0 0 14px;
    font-size: var(--font-size-sm);
  }

  .doc-markdown :global(th),
  .doc-markdown :global(td) {
    padding: 6px 10px;
    border: 1px solid var(--border-muted);
  }

  .doc-markdown :global(th:not([align])),
  .doc-markdown :global(td:not([align])) {
    text-align: left;
  }

  .doc-markdown :global(th[align="left"]),
  .doc-markdown :global(td[align="left"]) {
    text-align: left;
  }

  .doc-markdown :global(th[align="center"]),
  .doc-markdown :global(td[align="center"]) {
    text-align: center;
  }

  .doc-markdown :global(th[align="right"]),
  .doc-markdown :global(td[align="right"]) {
    text-align: right;
  }

  .doc-markdown :global(th) {
    background: var(--bg-inset);
    font-weight: 600;
  }

  .doc-markdown :global(kbd) {
    display: inline-block;
    padding: 1px 5px;
    font-family: var(--font-mono);
    font-size: var(--font-size-prose-small);
    line-height: 1.3;
    color: var(--text-primary);
    background: var(--bg-inset);
    border: 1px solid var(--border-default);
    border-radius: var(--radius-sm);
    box-shadow: inset 0 -1px 0 var(--border-default);
  }

  .doc-markdown :global(dl) {
    margin: 0 0 12px;
  }

  .doc-markdown :global(dt) {
    font-weight: 600;
    margin-top: 8px;
  }

  .doc-markdown :global(dd) {
    margin: 2px 0 8px 20px;
  }

  .doc-markdown :global(sup),
  .doc-markdown :global(sub) {
    font-size: var(--font-size-xs);
    line-height: 0;
    position: relative;
    vertical-align: baseline;
  }

  .doc-markdown :global(sup) {
    top: -0.45em;
  }

  .doc-markdown :global(sub) {
    bottom: -0.25em;
  }

  .doc-markdown :global(hr) {
    border: none;
    border-top: 1px solid var(--border-muted);
    margin: 22px 0;
  }

  .doc-markdown :global(del) {
    color: var(--text-muted);
  }

  .picker-hint {
    color: var(--text-secondary);
    font-size: var(--font-size-sm);
    margin-bottom: 10px;
  }

  .picker-list {
    list-style: none;
    display: flex;
    flex-direction: column;
    gap: 4px;
  }

  .picker-row {
    width: 100%;
    text-align: left;
    padding: 8px 10px;
    border-radius: var(--radius-sm);
    background: var(--bg-inset);
    color: var(--text-primary);
    font-size: var(--font-size-sm);
    font-family: var(--font-mono);
    border: 1px solid var(--border-default);
    transition:
      background 0.1s,
      border-color 0.1s;
  }

  .picker-row:hover {
    background: var(--accent-blue-soft);
    border-color: var(--accent-blue);
    color: var(--accent-blue);
  }
</style>
