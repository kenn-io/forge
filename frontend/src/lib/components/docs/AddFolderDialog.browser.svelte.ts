import { describe, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import { render } from "vitest-browser-svelte";

import "../../../app.css";
import AddFolderDialogTestHarness from "./AddFolderDialogTestHarness.svelte";
import { createMockDocsBackend } from "./docsTestBackend";

describe("AddFolderDialog browser path field", () => {
  it("browses the typed folder on Enter without submitting a filled Folder path", async () => {
    const api = createMockDocsBackend();
    const browse = vi.spyOn(api, "browseDirectories");
    const addFolder = vi.spyOn(api, "addFolder");
    await render(AddFolderDialogTestHarness, { props: { open: true, api, onClose: vi.fn(), onAdded: vi.fn() } });
    await vi.waitFor(() => expect(document.body.textContent).toContain("Documents"));

    await page.getByPlaceholder("~/Notes").fill("/mock/typed-folder");
    const field = page.getByLabelText("Folder to browse");
    await field.fill("/Users/mock/Documents");
    await userEvent.keyboard("{Enter}");

    await vi.waitFor(() =>
      expect(browse).toHaveBeenLastCalledWith("/Users/mock/Documents", expect.any(AbortSignal)),
    );
    expect(addFolder).not.toHaveBeenCalled();
  });
});
