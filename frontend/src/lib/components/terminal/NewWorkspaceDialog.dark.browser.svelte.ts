import { Effect } from "effect";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { render } from "vitest-browser-svelte";

import "../../../app.css";
import { makeAppRuntime, type OwnedAppRuntime } from "../../app/runtime.js";
import { STORES_KEY } from "../../context.js";
import { cleanupTheme, initTheme } from "../../stores/theme.svelte.js";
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

type RGBA = [number, number, number, number];

// Chrome reports rgb() and, for color-mix(), color(srgb 0-1 values / alpha).
function parseColor(color: string): RGBA {
  const n = (color.match(/[\d.]+/g) ?? []).map(Number);
  const scale = color.startsWith("color(") ? 255 : 1;
  return [n[0]! * scale, n[1]! * scale, n[2]! * scale, n[3] ?? 1];
}

// The color a box shows: its background composited over its ancestors'.
function paintedBackground(node: Element | null): RGBA {
  if (!node) return parseColor(getComputedStyle(document.documentElement).backgroundColor);
  const [r, g, b, a] = parseColor(getComputedStyle(node).backgroundColor);
  if (a >= 1) return [r, g, b, 1];
  const [br, bg, bb] = paintedBackground(node.parentElement);
  return [r * a + br * (1 - a), g * a + bg * (1 - a), b * a + bb * (1 - a), 1];
}

function luminance([r, g, b]: RGBA): number {
  return (0.2126 * r + 0.7152 * g + 0.0722 * b) / 255;
}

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

    expect(luminance(paintedBackground(alert))).toBeLessThan(0.3);
    expect(luminance(parseColor(getComputedStyle(alert).color))).toBeGreaterThan(0.4);
  });
});
