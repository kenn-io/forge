import { VideoPlayer } from "@kenn-io/kit-ui";
import { mount, unmount } from "svelte";

import { MarkdownVideoLengthEvent } from "./markdown-video-preview.js";

// Rendered markdown players (markdown.ts::normalizePlayer) become kit-ui
// VideoPlayers. The player's own control bar has an expand control beside
// full screen, which opens kit-ui's expanded view on the video and pages
// through the page's images, diagrams, and other videos. Rendered markdown
// is plain HTML that re-renders at any time, so an observer upgrades each
// new player and unmounts players whose markup went away.

const PLAYER_SELECTOR = ".markdown-video-frame > video.markdown-video";
const EXPAND_LABEL = "Open video in expanded view";

export interface MarkdownVideoPlayerOptions {
  /** Suspends app keyboard handling while the expanded view is open;
   * returns the restore function (MediaViewer's `onViewerOpen`). */
  onViewerOpen: () => () => void;
}

export interface MarkdownVideoPlayerController {
  /** Stop watching and unmount every player this controller mounted. */
  disconnect: () => void;
}

export function initMarkdownVideoPlayers(
  root: HTMLElement,
  options: MarkdownVideoPlayerOptions,
): MarkdownVideoPlayerController {
  const players = new Map<Element, ReturnType<typeof mount>>();
  let disconnected = false;
  let scheduled = false;

  const upgrade = (video: HTMLVideoElement) => {
    const frame = video.parentElement!;
    // Set when the source has a file name (markdown.ts::normalizePlayer).
    const fileName = video.dataset["fileName"];
    // The author's poster, muted, loop, and dimension settings carry over.
    // VideoPlayer has no props for muted, loop, or dimensions, so they go on
    // the frame and its own <video>.
    const muted = video.hasAttribute("muted");
    const loop = video.loop;
    const poster = video.getAttribute("poster");
    const widthAttr = video.getAttribute("width")?.trim() || null;
    const heightAttr = video.getAttribute("height")?.trim() || null;
    const numericWidth = widthAttr && /^\d+(?:\.\d+)?(?:px)?$/i.test(widthAttr) ? parseFloat(widthAttr) : null;
    const numericHeight = heightAttr && /^\d+(?:\.\d+)?(?:px)?$/i.test(heightAttr) ? parseFloat(heightAttr) : null;
    if (widthAttr) {
      if (/^\d+(?:\.\d+)?%$/.test(widthAttr)) {
        frame.style.width = widthAttr;
        frame.style.maxWidth = "100%";
      } else if (numericWidth !== null && numericWidth > 0) {
        frame.style.maxWidth = `${numericWidth}px`;
      }
    }
    let duration = $state<number | undefined>();
    const instance = mount(VideoPlayer, {
      target: frame,
      anchor: video,
      props: {
        sources: playerSources(video),
        ...(poster ? { poster } : {}),
        label: fileName ?? "Video",
        // An idle player must not fetch (see normalizePlayer).
        preload: "none",
        get duration() {
          return duration;
        },
        expandLabel: fileName ? `${EXPAND_LABEL}: ${fileName}` : EXPAND_LABEL,
        onViewerOpen: options.onViewerOpen,
        videoAttachment: (player: HTMLVideoElement) => {
          player.defaultMuted = player.muted = muted;
          player.loop = loop;
          if (widthAttr) player.setAttribute("width", widthAttr);
          if (heightAttr) player.setAttribute("height", heightAttr);
          if (numericWidth !== null && numericWidth > 0 && numericHeight !== null && numericHeight > 0) {
            player.style.aspectRatio = `${numericWidth} / ${numericHeight}`;
          }
          if (numericHeight !== null && numericHeight > 0) {
            player.style.maxHeight = `${numericHeight}px`;
          }
        },
        class: "markdown-video-player",
      },
    });
    video.remove();
    const player = frame.querySelector(":scope > .kit-video-player");
    if (!player) return;
    players.set(player, instance);
    player.addEventListener(MarkdownVideoLengthEvent.type, (event) => {
      if (event instanceof MarkdownVideoLengthEvent) duration = event.seconds;
    });
  };

  const sync = () => {
    // A re-render or the load-failure notice removed these players.
    for (const [player, instance] of players) {
      if (player.isConnected) continue;
      players.delete(player);
      void unmount(instance);
    }
    for (const video of root.querySelectorAll<HTMLVideoElement>(PLAYER_SELECTOR)) upgrade(video);
  };

  const schedule = () => {
    if (disconnected || scheduled) return;
    scheduled = true;
    queueMicrotask(() => {
      scheduled = false;
      if (!disconnected) sync();
    });
  };

  const observer = new MutationObserver(schedule);
  observer.observe(root, { childList: true, subtree: true });
  sync();

  return {
    disconnect() {
      disconnected = true;
      observer.disconnect();
      for (const instance of players.values()) void unmount(instance);
      players.clear();
    },
  };
}

// The <video>'s own src, then its <source> elements, in the order the
// browser would try them.
function playerSources(video: HTMLVideoElement): { src: string; type?: string }[] {
  const sources: { src: string; type?: string }[] = [];
  const own = video.getAttribute("src");
  if (own) sources.push({ src: own });
  for (const source of video.querySelectorAll("source[src]")) {
    const type = source.getAttribute("type");
    sources.push(type ? { src: source.getAttribute("src")!, type } : { src: source.getAttribute("src")! });
  }
  return sources;
}
