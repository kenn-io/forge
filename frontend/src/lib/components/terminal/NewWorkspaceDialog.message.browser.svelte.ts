import { Effect } from "effect";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { render } from "vitest-browser-svelte";

import "../../../app.css";
import { makeAppRuntime, type OwnedAppRuntime } from "../../app/runtime.js";
import { STORES_KEY } from "../../context.js";
import NewWorkspaceDialog from "./NewWorkspaceDialog.svelte";

const runtimeCapture = vi.hoisted(() => ({ current: undefined as OwnedAppRuntime | undefined }));
const message =
  "Link Widget to a repository in Settings, Kata mappings, or run kata init --project Widget in its local folder added to Forge.";

vi.mock("../../api/generated/index.js", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../api/generated/index.js")>();
  return {
    ...actual,
    KataService: {
      ...actual.KataService,
      listKataDaemons: () =>
        Promise.resolve({
          daemons: [
            {
              id: "local",
              url: "http://local",
              auth: "none" as const,
              default: true,
              api_schema_version: "0.13.0",
              health: "connected",
            },
          ],
        }),
      listKataReferences: () => Promise.reject(new Error(message)),
    },
  };
});

vi.mock("../../app/runtime.js", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../app/runtime.js")>();
  const { makeGeneratedClientFromRouteMocks } = await import("../../testing/test/route-mock-client.js");
  return {
    ...actual,
    makeAppRuntime: () =>
      actual.makeAppRuntime(
        makeGeneratedClientFromRouteMocks({ GET: () => Promise.resolve({ data: [] }), POST: vi.fn() }),
      ),
  };
});

vi.mock("../../app/runtime-context.js", () => ({
  getAppRuntime: () => {
    const runtime = runtimeCapture.current;
    if (runtime === undefined) throw new Error("new workspace dialog test runtime is not initialized");
    return runtime;
  },
}));

// Number of lines the text "--project" is painted on inside the alert.
function flagLines(alert: Element): number {
  const walker = document.createTreeWalker(alert, NodeFilter.SHOW_TEXT);
  for (let node = walker.nextNode(); node; node = walker.nextNode()) {
    const start = node.textContent!.indexOf("--project");
    if (start < 0) continue;
    const range = document.createRange();
    range.setStart(node, start);
    range.setEnd(node, start + "--project".length);
    return new Set([...range.getClientRects()].map((rect) => Math.round(rect.top))).size;
  }
  throw new Error("alert does not show --project");
}

describe("NewWorkspaceDialog command message", () => {
  afterEach(async () => {
    if (runtimeCapture.current) await Effect.runPromise(runtimeCapture.current.disposeEffect);
    runtimeCapture.current = undefined;
  });

  it("keeps --project on one line at any width", async () => {
    runtimeCapture.current = makeAppRuntime();
    await render(NewWorkspaceDialog, {
      props: { open: true, onClose: vi.fn() },
      context: new Map([
        [
          STORES_KEY,
          {
            settings: { getWorkspaceSettings: () => ({ default_execution_target: "" }), getLaunchTargets: () => [] },
          },
        ],
      ]),
    });
    await page.getByRole("button", { name: "Kata issue" }).click();
    await page.getByRole("searchbox", { name: "Search Kata issues" }).fill("widget");
    const alert = await vi.waitFor(() => {
      const node = document.querySelector<HTMLElement>('[role="alert"]');
      expect(node?.textContent).toContain("--project");
      return node!;
    });
    expect(alert.textContent?.trim()).toBe(message);

    const split: number[] = [];
    for (let width = 100; width <= 500; width += 2) {
      alert.style.width = `${width}px`;
      if (flagLines(alert) !== 1) split.push(width);
    }
    expect(split).toEqual([]);
  });
});
