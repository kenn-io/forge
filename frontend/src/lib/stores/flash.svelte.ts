import { copyToClipboard, showFlash, type FlashTone } from "@kenn-io/kit-ui";

// The flash store is kit-ui's: one module instance shared by every consumer
// that imports this module, so keyboard, detail, and app-shell
// flashes all land in the single mounted kit FlashBanner. kit's store stacks
// (up to 5) and supports per-flash dismissal by id and semantic tones.
//
// Stacking is an intentional semantics change from the replaced local stores,
// which were single-message latest-wins: bursts of errors now stay visible
// together and each dismisses independently (or on its own timeout). Do not
// write callers or tests that assume a new flash replaces the previous one.
export { showFlash, dismissFlash, getFlash, getFlashes } from "@kenn-io/kit-ui";

async function copyDetails(details: string): Promise<void> {
  if (await copyToClipboard(details)) showFlash("Copied details.", { tone: "success" });
  else showFlash("Could not copy to the clipboard.", { tone: "danger" });
}

// A failed action keeps the provider's raw error off screen, behind Copy details.
export function showFailure(message: string, details?: string, tone: FlashTone = "danger"): void {
  if (details === undefined) {
    showFlash(message, { tone });
    return;
  }
  // Longer than the default so there is time to read it and click.
  showFlash(message, {
    tone,
    durationMs: 8000,
    action: { label: "Copy details", onclick: () => void copyDetails(details) },
  });
}
