// A refused provider action says why in one sentence and keeps the raw error behind Copy details.

import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";

import { mountBrowserApp, type MountedBrowserApp } from "./test/browserAppHarness.js";
import { jsonResponse } from "./test/mockApiFetch.js";

const WAIT = 10_000;
const sentence = "GitHub refused the comment: Resource protected by organization SAML enforcement.";
const providerError = "POST https://api.github.com/repos/acme/widgets/issues/42/comments: 403 Resource protected";

describe("refused provider action", () => {
  let mounted: MountedBrowserApp | null = null;

  beforeEach(async () => {
    const { getFlashes, dismissFlash } = await import("./lib/stores/flash.svelte.js");
    for (const flash of getFlashes()) dismissFlash(flash.id);
  });

  afterEach(() => {
    mounted?.unmount();
    mounted = null;
    vi.restoreAllMocks();
  });

  it("shows the reason and copies the status code and original error", async () => {
    const copied = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
    await page.viewport(1280, 900);
    mounted = await mountBrowserApp("/pulls/github/acme/widgets/42", {
      overrides: [
        (req) =>
          req.method === "POST" && req.url.pathname.endsWith("/pulls/github/acme/widgets/42/comments")
            ? jsonResponse(
                {
                  type: "about:blank",
                  title: "Forbidden",
                  status: 403,
                  code: "forbidden",
                  detail: sentence,
                  details: { providerError },
                },
                403,
              )
            : null,
      ],
    });
    const editor = await vi.waitFor(() => {
      const element = document.querySelector<HTMLElement>('.comment-box [contenteditable="true"]');
      expect(element).not.toBeNull();
      return element!;
    }, WAIT);

    await userEvent.fill(editor, "Looks good");
    await page.getByRole("button", { name: "Comment", exact: true }).click();
    const stack = await vi.waitFor(() => {
      const element = document.querySelector<HTMLElement>(".kit-flash-stack");
      expect(element?.textContent).toContain(sentence);
      return element!;
    }, WAIT);
    expect(stack.textContent).not.toContain("https://");
    expect(stack.textContent).not.toContain("403");

    // On a phone the button sits under the message instead of squeezing it.
    await page.viewport(390, 844);
    const text = stack.querySelector(".kit-flash-banner__text")!.getBoundingClientRect();
    const action = stack.querySelector(".kit-flash-banner__action")!.getBoundingClientRect();
    expect(action.top).toBeGreaterThanOrEqual(text.bottom);

    await page.getByRole("button", { name: "Copy details" }).click();
    await vi.waitFor(() => expect(copied).toHaveBeenCalledWith(`${sentence}\nError code: 403\n${providerError}`), WAIT);
  });
});
