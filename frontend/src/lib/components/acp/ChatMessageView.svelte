<!-- Copied from the shared console chat; imports and touch sizing adapted for Forge. -->
<script module lang="ts">
  import { createMarkdownRenderer, escapeHtml, type MarkdownRenderer } from "@kenn-io/kit-ui/utils/markdown";
  import { isImageContent, isVideoContent, mediaDataURL } from "./chat-content.js";
  import type { ChatContent } from "./chat-types.js";
  import {
    buildItemReferenceLink,
    parseKnownProviderItemURL,
    type ProviderContext,
  } from "../../utils/item-reference.js";

  type InlineMediaMap = Readonly<Record<string, ChatContent>>;

  const LOCAL_MEDIA_ATTR = "data-local-media";

  function isLocalMediaHref(href: string): boolean {
    if (!href || href.startsWith("//")) return false;
    if (href.startsWith("/")) return true;
    if (/^file:\/\//i.test(href)) return true;
    return /^[A-Za-z]:[/\\]/.test(href);
  }

  // Tag local Markdown image destinations so DOMPurify keeps their lookup key
  // (even for file:// and Windows drive paths) and decorate() can swap in the
  // execution-host-resolved data URL without mutating message.text.
  const markdown = createMarkdownRenderer({
    allowedAttributes: [LOCAL_MEDIA_ATTR],
    extensions: [
      {
        name: "image",
        renderer(token) {
          const href = typeof token["href"] === "string" ? token["href"] : "";
          if (!isLocalMediaHref(href)) return false;
          const alt = Array.isArray(token["tokens"])
            ? this.parser.parseInline(token["tokens"], this.parser.textRenderer)
            : typeof token["text"] === "string"
              ? token["text"]
              : "";
          const title =
            typeof token["title"] === "string" && token["title"] ? ` title="${escapeHtml(token["title"])}"` : "";
          const src = href.startsWith("/") ? ` src="${escapeHtml(href)}"` : "";
          return `<img${src} ${LOCAL_MEDIA_ATTR}="${escapeHtml(href)}" alt="${escapeHtml(alt)}"${title}>`;
        },
      },
    ],
  });
  function chatRenderers(
    contexts: readonly ProviderContext[],
    inlineMedia?: InlineMediaMap,
  ): {
    complete: MarkdownRenderer;
    streaming: MarkdownRenderer;
  } {
    const complete: MarkdownRenderer = {
      render: async (source) => decorate(await markdown.render(source), contexts, inlineMedia),
      renderSync: (source) => decorate(markdown.renderSync(source), contexts, inlineMedia),
    };
    return {
      complete,
      streaming: {
        render: async (source) => complete.renderSync(source),
        renderSync: (source) => complete.renderSync(source),
      },
    };
  }
  // Kit owns parsing, sanitization and prose styling. Add link destinations
  // on hover and focusable table scrolling for narrow layouts. Pull request
  // and issue links become item references that open in Forge; other links
  // open a browser tab. Local Markdown media destinations are replaced with
  // host-resolved payloads.
  function decorate(html: string, contexts: readonly ProviderContext[], inlineMedia?: InlineMediaMap): string {
    const container = document.createElement("template");
    container.innerHTML = html;
    const fragment = container.content;
    for (const image of fragment.querySelectorAll(`img[${LOCAL_MEDIA_ATTR}]`)) {
      const key = image.getAttribute(LOCAL_MEDIA_ATTR) ?? "";
      image.removeAttribute(LOCAL_MEDIA_ATTR);
      const media = inlineMedia && Object.hasOwn(inlineMedia, key) ? inlineMedia[key] : undefined;
      if (!media) continue;
      if (isImageContent(media)) {
        const src = mediaDataURL(media, "image");
        if (src) image.setAttribute("src", src);
        continue;
      }
      if (isVideoContent(media)) {
        const src = mediaDataURL(media, "video");
        if (!src) continue;
        const label = image.getAttribute("alt")?.trim() || media.name || "Video from agent";
        const frame = document.createElement("span");
        frame.className = "markdown-video-frame";
        const video = document.createElement("video");
        video.className = "markdown-video";
        video.setAttribute("controls", "");
        video.setAttribute("src", src);
        video.setAttribute("aria-label", label);
        video.setAttribute("data-file-name", label);
        frame.append(video);
        image.replaceWith(frame);
        continue;
      }
      if (media.type === "audio") {
        const src = mediaDataURL(media, "audio");
        if (!src) continue;
        const label = image.getAttribute("alt")?.trim() || media.name || "Audio from agent";
        const audio = document.createElement("audio");
        audio.className = "chat-inline-audio";
        audio.setAttribute("controls", "");
        audio.setAttribute("src", src);
        audio.setAttribute("aria-label", label);
        image.replaceWith(audio);
      }
    }
    for (const table of fragment.querySelectorAll("table")) {
      const scroll = document.createElement("div");
      scroll.className = "table-scroll";
      scroll.tabIndex = 0;
      scroll.setAttribute("role", "region");
      scroll.setAttribute("aria-label", "Scrollable table");
      table.replaceWith(scroll);
      scroll.append(table);
    }
    for (const link of fragment.querySelectorAll("a[href]")) {
      const destination = link.getAttribute("href") ?? "";
      link.setAttribute("title", destination);
      const ref = parseKnownProviderItemURL(destination, contexts);
      if (ref) {
        const { href, dataAttributes } = buildItemReferenceLink(ref);
        link.classList.add("item-ref");
        link.setAttribute("href", href);
        for (const [name, value] of Object.entries(dataAttributes)) {
          if (value !== undefined) link.setAttribute(name, value);
        }
        continue;
      }
      link.setAttribute("target", "_blank");
      link.setAttribute("rel", "noopener noreferrer");
    }
    return container.innerHTML;
  }
</script>

<script lang="ts">
  import { copyToClipboard } from "@kenn-io/kit-ui/utils/clipboard";
  import { onDestroy } from "svelte";
  import { CopyButton } from "@kenn-io/kit-ui";
  import { Markdown } from "@kenn-io/kit-ui";
  import Brain from "@lucide/svelte/icons/brain";
  import ChevronDown from "@lucide/svelte/icons/chevron-down";
  import ChatContentBlock from "./ChatContentBlock.svelte";
  import { senderLabel, type ChatMessage } from "./chat-types.js";
  import { getStores } from "../../context.js";
  import { localChatTimestamp } from "../../utils/time.js";

  // A person's prompt not in the transcript yet: on its way to the host,
  // accepted to steer the reply, or refused before the host took it.
  type Delivery = "sending" | "steering" | "refused";
  let {
    message,
    thoughtOpen,
    onThoughtToggle,
    streaming = false,
    delivery,
  }: {
    message: ChatMessage;
    thoughtOpen: boolean;
    onThoughtToggle: () => void;
    streaming?: boolean;
    delivery?: Delivery;
  } = $props();
  const deliveryLabel: Record<Delivery, string> = {
    sending: "Sending…",
    steering: "Steering the reply…",
    refused: "Not sent",
  };
  const user = $derived(message.role === "user");
  // A coordinator's prompt reads as the coordinator's, not the person's.
  const coordinator = $derived(user && message.sender?.kind === "coordinator");
  const thought = $derived(message.role === "thought");
  const id = $props.id();
  const { settings } = getStores();
  const renderers = $derived(
    chatRenderers(
      settings.getConfiguredRepos().map((repo) => ({
        provider: repo.provider,
        platformHost: repo.platform_host,
      })),
      message.inlineMedia ?? undefined,
    ),
  );
  let copied = $state(false);
  let copyError = $state("");
  let resetCopy: ReturnType<typeof setTimeout> | undefined;
  const timestamp = $derived(message.createdAt ? new Date(message.createdAt) : null);
  const stamp = $derived(timestamp ? localChatTimestamp(timestamp) : null);
  onDestroy(() => clearTimeout(resetCopy));
  async function copy(): Promise<void> {
    copyError = "";
    if (await copyToClipboard(message.text)) {
      copied = true;
      clearTimeout(resetCopy);
      resetCopy = setTimeout(() => (copied = false), 1800);
    } else {
      copyError = "Could not copy message.";
    }
  }
</script>

{#snippet body()}
  {#if message.text}
    <Markdown source={message.text} renderer={streaming ? renderers.streaming : renderers.complete} class="markdown" />
  {/if}
  {#if message.content}<ChatContentBlock content={message.content} />{/if}
{/snippet}

{#snippet copyAction()}
  <CopyButton
    {copied}
    onclick={() => copy()}
    ariaLabel="Copy message"
    copiedAriaLabel="Copy message"
    title="Copy message"
  />
  <span class="kit-sr-only" role="status">{copied ? "Copied" : ""}</span>
  {#if copyError}<span class="copy-error" role="alert">{copyError}</span>{/if}
{/snippet}

<article
  data-message-id={message.id}
  class:user
  aria-label={user ? senderLabel(message.sender) : thought ? "Assistant thinking" : "Assistant"}
>
  <div class="cell">
    {#if user}
      {#if coordinator}<span class="sender">{senderLabel(message.sender)}</span>{/if}
      {#if message.text}
        <p class="message-body bubble" class:coordinator class:pending={!!delivery} data-kit-tone="info">
          {message.text}
        </p>
      {/if}
      {#each message.images ?? [] as image}
        <ChatContentBlock content={image} />
      {/each}
      {#if delivery}<span class="delivery" class:refused={delivery === "refused"}>{deliveryLabel[delivery]}</span>{/if}
    {:else if thought}
      <div class="thought">
        <button
          type="button"
          class="thought-toggle"
          aria-expanded={thoughtOpen}
          aria-controls={`${id}-thought`}
          onclick={onThoughtToggle}
        >
          <Brain size={13} aria-hidden="true" />Thinking<ChevronDown size={12} class="chevron" aria-hidden="true" />
        </button>
        {#if thoughtOpen}
          <div class="thought-body" id={`${id}-thought`}>
            {#if !streaming && message.text}
              <div class="thought-copy">{@render copyAction()}</div>
            {/if}
            <div class="message-body">{@render body()}</div>
          </div>
        {/if}
      </div>
    {:else}
      <div class="message-body">{@render body()}</div>
    {/if}
    <!-- Time and copy. Wide panes reveal them on hover or focus in a gutter
         left of the cell, laid over reserved space so nothing reflows; panes
         too narrow for the gutter show them as a quiet line below the message. -->
    {#if timestamp || (!thought && ((!streaming && message.text) || copyError))}
      <div class="gutter" class:pinned={!!copyError || copied}>
        {#if timestamp && stamp}
          <time datetime={message.createdAt} title={timestamp.toLocaleString()}>
            {#if stamp.date}<span class="date">{stamp.date}</span>{" "}{/if}<span>{stamp.time}</span>
          </time>
        {/if}
        {#if !thought && !streaming && message.text}{@render copyAction()}{/if}
      </div>
    {/if}
  </div>
</article>

<style>
  article {
    display: flex;
    flex-direction: column;
    min-width: 0;
  }
  article.user {
    align-items: flex-end;
  }
  .cell {
    position: relative;
    min-width: 0;
  }
  .user .cell {
    max-width: 85%;
  }
  /* The Kit info tone: 9% tint, 30% border, 72% ink. The squared corner
     points at the composer the message came from. */
  .bubble {
    margin: 0;
    padding: var(--space-4) var(--space-5);
    background: var(--kit-tone-band-bg);
    border: 1px solid var(--kit-tone-border);
    border-radius: var(--radius-md) var(--radius-md) var(--radius-sm) var(--radius-md);
    color: var(--kit-tone-ink);
    line-height: 1.55;
    white-space: pre-wrap;
    overflow-wrap: anywhere;
  }
  /* A coordinator's prompt sits on a neutral surface so it never reads as
     something the person typed. */
  .bubble.coordinator {
    background: var(--bg-inset);
    border-color: var(--border-default);
    color: var(--text-primary);
  }
  /* Not in the transcript yet: the dashed edge marks text the agent has not
     received, without hiding it. */
  .bubble.pending {
    border-style: dashed;
  }
  .delivery {
    display: block;
    margin-block-start: var(--space-1);
    font-size: var(--font-size-xs);
    color: var(--text-muted);
    text-align: end;
  }
  .delivery.refused {
    color: var(--accent-red);
  }
  .sender {
    display: block;
    margin-block-end: var(--space-1);
    font-size: var(--font-size-xs);
    color: var(--text-secondary);
    text-align: end;
  }
  .message-body:not(.bubble) {
    min-width: 0;
    line-height: 1.6;
  }
  .message-body {
    display: flex;
    flex-direction: column;
    gap: var(--space-3);
  }
  .thought-toggle {
    display: inline-flex;
    align-items: center;
    gap: var(--space-2);
    min-height: 24px;
    padding: 0 var(--space-2);
    border: 0;
    border-radius: var(--radius-sm);
    background: transparent;
    color: var(--text-muted);
    font: inherit;
    font-size: var(--font-size-xs);
    cursor: pointer;
  }
  .thought-toggle:hover {
    color: var(--text-secondary);
  }
  .thought-toggle:focus-visible {
    outline: var(--focus-ring);
    outline-offset: 1px;
  }
  .thought-toggle :global(.chevron) {
    transition: transform var(--transition-fast) ease-out;
  }
  .thought-toggle[aria-expanded="true"] :global(.chevron) {
    transform: rotate(180deg);
  }
  .thought-body {
    display: flex;
    align-items: flex-start;
    gap: var(--space-2);
    margin-top: var(--space-2);
    padding-left: var(--space-5);
    color: var(--text-secondary);
    font-size: var(--font-size-xs);
  }
  .thought-copy {
    flex: 0 0 auto;
  }
  .message-body :global(.markdown > :first-child) {
    margin-top: 0;
  }
  .message-body :global(.markdown > :last-child) {
    margin-bottom: 0;
  }
  /* Narrow panes: one always-visible muted line under the message, on the
     message's own text edge. */
  .gutter {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--space-1) var(--space-2);
    margin-top: var(--space-1);
    color: var(--text-muted);
    font-size: var(--font-size-xs);
    font-variant-numeric: tabular-nums;
  }
  .user .gutter {
    justify-content: flex-end;
  }
  .gutter time {
    display: inline-flex;
    flex-wrap: wrap;
    column-gap: 0.35em;
  }
  /* Wide panes: the conversation reserves --acp-gutter to the left of every
     cell (ACPWorkspace.svelte .messages) and the gutter sits there, revealed on
     hover or focus. */
  @container acp-conversation (min-width: 40rem) {
    .gutter {
      position: absolute;
      top: 0;
      right: calc(100% + var(--space-3));
      width: var(--acp-gutter);
      margin-top: 0;
      justify-content: flex-end;
      color: var(--text-secondary);
      opacity: 0;
      transition: opacity var(--transition-fast) ease-out;
    }
    /* A past-day date takes its own row so the time and copy keep theirs. */
    .gutter time {
      display: contents;
    }
    .gutter .date {
      flex-basis: 100%;
      text-align: right;
    }
    /* A dated gutter can reach into the next message's gutter; the revealed
       one stays on top so its copy button gets the click, and the hovered one
       beats one left open by focus. */
    .cell:hover .gutter,
    .cell:focus-within .gutter,
    .gutter.pinned {
      z-index: 1;
      opacity: 1;
    }
    .cell:hover .gutter {
      z-index: 2;
    }
  }
  .copy-error {
    color: var(--accent-red);
    text-align: right;
  }
  .message-body :global(.markdown .table-scroll) {
    max-width: 100%;
    overflow-x: auto;
    margin-block: var(--space-4);
  }
  .message-body :global(.markdown .markdown-video-frame) {
    display: block;
    width: min(48rem, 100%);
    margin-block: var(--space-3);
  }
  .message-body :global(.markdown video.markdown-video),
  .message-body :global(.markdown .chat-inline-audio) {
    display: block;
    max-width: 100%;
  }
  .message-body :global(.markdown table) {
    display: table;
    width: 100%;
    overflow-wrap: normal;
    word-break: normal;
    font-size: var(--font-size-sm);
  }
  .thought-body :global(.kit-markdown),
  .thought-body :global(.kit-markdown :is(h1, h2, h3, h4, h5, h6, pre, code, table)) {
    font-size: var(--font-size-xs);
  }
  .message-body :global(.markdown th) {
    white-space: nowrap;
  }
  .message-body :global(.markdown a:focus-visible),
  .message-body :global(.markdown .table-scroll:focus-visible) {
    outline: var(--focus-ring);
    outline-offset: 2px;
  }

  @media (pointer: coarse) {
    .thought-toggle {
      min-height: var(--mobile-chrome-hit-target);
    }
    .gutter :global(button),
    .thought-copy :global(button) {
      min-width: var(--mobile-chrome-hit-target);
      min-height: var(--mobile-chrome-hit-target);
    }
  }
  @media (prefers-reduced-motion: reduce) {
    .thought-toggle :global(.chevron),
    .gutter {
      transition: none;
    }
  }
</style>
