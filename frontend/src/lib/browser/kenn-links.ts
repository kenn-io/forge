/**
 * Reports whether this page may offer kenn:// links. An app that embeds
 * Forge and opens those links sets the flag before page scripts run; a
 * plain browser tab never offers them.
 */
export function kennLinksEnabled(): boolean {
  return window.__KENN_EMBEDDED_KENN_LINKS__ === true;
}

/**
 * Reports whether Kata tasks open by link. The Android app sets the kenn://
 * flag but cannot open Kata links, so tasks keep their browser address there.
 */
export function kataTaskLinksEnabled(): boolean {
  return kennLinksEnabled() && !window.ReactNativeWebView;
}

/**
 * Opens a Kata task in the embedding app. Call only when kataTaskLinksEnabled().
 * The app routes the link and denies the popup, so window.open returns null
 * even on success.
 */
export function openKataTaskLink(issueUID: string): void {
  const query = new URLSearchParams({ issue: issueUID });
  window.open(`kenn://kata?${query}`, "_blank", "noopener");
}
