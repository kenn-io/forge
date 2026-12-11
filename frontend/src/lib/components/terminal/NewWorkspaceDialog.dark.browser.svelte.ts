import { Effect } from "effect";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { render } from "vitest-browser-svelte";

import "../../../app.css";
import { makeAppRuntime, type OwnedAppRuntime } from "../../app/runtime.js";
import { STORES_KEY } from "../../context.js";
import { cleanupTheme, initTheme } from "../../stores/theme.svelte.js";
import { backgroundLuminance, textLuminance } from "../../testing/test/painted-color.js";
import NewWorkspaceDialog from "./NewWorkspaceDialog.svelte";

const runtimeCapture = vi.hoisted(() => ({ current: undefined as OwnedAppRuntime | undefined }));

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
              health: "unreachable",
              hint: "local daemon not running",
            },
          ],
        }),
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

describe("NewWorkspaceDialog in dark mode", () => {
  beforeEach(() => {
    localStorage.setItem("kenn-forge-theme", "dark");
    initTheme();
    runtimeCapture.current = makeAppRuntime();
  });

  afterEach(async () => {
    localStorage.removeItem("kenn-forge-theme");
    initTheme();
    cleanupTheme();
    if (runtimeCapture.current) await Effect.runPromise(runtimeCapture.current.disposeEffect);
    runtimeCapture.current = undefined;
  });

  it("paints its error box on a dark surface", async () => {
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
    const alert = await vi.waitFor(() => {
      const node = document.querySelector('[role="alert"]');
      expect(node?.textContent).toContain("local daemon not running");
      return node!;
    });

    expect(backgroundLuminance(alert)).toBeLessThan(0.3);
    expect(textLuminance(alert)).toBeGreaterThan(0.4);
  });
});
