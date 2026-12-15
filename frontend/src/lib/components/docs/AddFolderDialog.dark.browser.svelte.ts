import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { render } from "vitest-browser-svelte";

import "../../../app.css";
import { DocsRequestError } from "../../api/docs/api.js";
import { cleanupTheme, initTheme } from "../../stores/theme.svelte.js";
import { backgroundLuminance, textLuminance } from "../../testing/test/painted-color.js";
import AddFolderDialogTestHarness from "./AddFolderDialogTestHarness.svelte";
import { createMockDocsBackend } from "./docsTestBackend";

describe("AddFolderDialog in dark mode", () => {
  beforeEach(() => {
    localStorage.setItem("kenn-forge-theme", "dark");
    initTheme();
  });

  afterEach(() => {
    localStorage.removeItem("kenn-forge-theme");
    initTheme();
    cleanupTheme();
  });

  it("paints its folder listing and submit errors on a dark surface", async () => {
    const api = createMockDocsBackend();
    vi.spyOn(api, "browseDirectories").mockRejectedValue(new Error("folder listing unavailable"));
    vi.spyOn(api, "addFolder").mockRejectedValue(
      new DocsRequestError({
        operation: "add folder",
        message: "A folder with this ID already exists.",
        status: 409,
        code: "duplicate_folder_id",
        cause: undefined,
      }),
    );
    await render(AddFolderDialogTestHarness, { props: { open: true, api, onClose: vi.fn(), onAdded: vi.fn() } });

    const listing = await vi.waitFor(() => {
      const node = document.querySelector(".kit-folder-browser__error p");
      expect(node?.textContent).toContain("folder listing unavailable");
      return node!;
    });
    expect(textLuminance(listing)).toBeGreaterThan(0.4);

    await page.getByPlaceholder("~/Notes").fill("/mock/notes");
    await page.getByRole("button", { name: "Add folder" }).click();
    const alert = await vi.waitFor(() => {
      const node = document.querySelector(".modal-error");
      expect(node?.textContent).toContain("already exists");
      return node!;
    });
    expect(backgroundLuminance(alert)).toBeLessThan(0.3);
    expect(textLuminance(alert)).toBeGreaterThan(0.4);
  });

  it("shows a listing error and Retry inside the folder list with the dialog's actions in view", async () => {
    await page.viewport(390, 664);
    const api = createMockDocsBackend();
    vi.spyOn(api, "browseDirectories").mockRejectedValue(new Error("folder listing unavailable"));
    await render(AddFolderDialogTestHarness, { props: { open: true, api, onClose: vi.fn(), onAdded: vi.fn() } });

    await vi.waitFor(() => expect(document.querySelector(".kit-folder-browser__error")).not.toBeNull());

    const list = document.querySelector(".kit-folder-browser__scroll")!;
    expect(list.textContent).toContain("folder listing unavailable");
    expect(list.textContent).toContain("Retry");
    const cancel = [...document.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Cancel")!;
    expect(cancel.getBoundingClientRect().bottom).toBeLessThanOrEqual(window.innerHeight);
  });

  it.each([390, 600])("fits a loaded folder list and the dialog's actions on a %ipx-wide screen", async (width) => {
    await page.viewport(width, 664);
    const api = createMockDocsBackend();
    await render(AddFolderDialogTestHarness, {
      props: { open: true, api, onClose: vi.fn(), onAdded: vi.fn(), daemonRoster: ["home", "work"] },
    });

    await vi.waitFor(() => expect(document.body.textContent).toContain("Documents"));

    const cancel = [...document.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Cancel")!;
    const dialog = document.querySelector('[role="dialog"]')!;
    expect(cancel.getBoundingClientRect().bottom).toBeLessThanOrEqual(dialog.getBoundingClientRect().bottom);
  });
});
