/**
 * Reports whether this page may offer kenn:// links. An app that embeds
 * Forge and opens those links sets the flag before page scripts run; a
 * plain browser tab never offers them.
 */
export function kennLinksEnabled(): boolean {
  return window.__KENN_EMBEDDED_KENN_LINKS__ === true;
}

/**
 * Opens a Kata task in the embedding app. Call only when kennLinksEnabled().
 * The app routes the link and denies the popup, so window.open returns null
 * even on success.
 */
export function openKataTaskLink(projectUID: string, issueUID: string): void {
  const query = new URLSearchParams({ scope: projectUID, issue: issueUID });
  window.open(`kenn://kata?${query}`, "_blank", "noopener");
}
