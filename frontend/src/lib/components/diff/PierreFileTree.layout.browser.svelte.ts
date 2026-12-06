import { expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { render } from "vitest-browser-svelte";
import "../../../app.css";
import type { FileTreeRowTextDecoration } from "./file-tree-entry.js";
import PierreFileTree from "./PierreFileTreeRuntimeHarness.svelte";

it.each([1, 1.1, 1.25])("only truncates overflowing filenames at %s scaling", async (zoom) => {
  await page.viewport(640, 500);
  const shortPaths = ["docs/guide/SKILL.md", "docs/guide/agents/config.yaml", "docs/guide/references/patterns.md"];
  const longPath = `docs/guide/${"long-filename-".repeat(10)}.md`;
  await render(PierreFileTree, {
    props: {
      files: [],
      entries: [...shortPaths, longPath].map((path) => ({ path, decoration: "2w" })),
    },
  });
  const host = document.querySelector<HTMLElement>(".diff-file-tree");
  if (!host) throw new Error("missing tree host");
  host.style.height = "400px";
  host.style.width = "480px";
  host.style.zoom = String(zoom);
  await document.fonts.ready;
  await vi.waitFor(() => {
    expect(host.shadowRoot?.querySelectorAll("[data-item-type='file']").length).toBe(4);
  });
  const root = host.shadowRoot;
  if (!root) throw new Error("missing tree shadow root");
  // Disable marker transitions so the assertion measures settled overflow.
  const style = document.createElement("style");
  style.textContent = "[data-truncate-marker] { transition: none; }";
  root.append(style);
  await new Promise(requestAnimationFrame);
  await new Promise(requestAnimationFrame);

  for (const path of [...shortPaths, longPath]) {
    const row = root.querySelector<HTMLElement>(`[data-item-path="${path}"]`);
    if (!row) throw new Error(`missing row ${path}`);
    const markers = [...row.querySelectorAll<HTMLElement>("[data-truncate-marker]")];
    expect(markers.length).toBeGreaterThan(0);
    const showsEllipsis = markers.some((marker) => Number(getComputedStyle(marker).opacity) > 0);
    expect(showsEllipsis, path).toBe(path === longPath);
    if (path === longPath) continue;
    const age = row.querySelector<HTMLElement>("[data-item-section='decoration']");
    if (!age) throw new Error(`missing age ${path}`);
    expect(age.getBoundingClientRect().right).toBeLessThanOrEqual(row.getBoundingClientRect().right);
    expect(age.clientWidth).toBeGreaterThan(0);
  }
});

it("virtualizes large trees, reports only visible rows, and updates decorations in place", async () => {
  await page.viewport(640, 500);
  const paths = [
    ...Array.from({ length: 40 }, (_, i) => `dir-a/file-${String(i).padStart(2, "0")}.ts`),
    ...Array.from({ length: 40 }, (_, i) => `dir-b/file-${String(i).padStart(2, "0")}.ts`),
  ];
  const entries = paths.map((path) => ({ path }));
  const decorations = new Map<string, FileTreeRowTextDecoration>();
  const visibleBatches: string[][] = [];

  const container = document.createElement("div");
  container.style.display = "flex";
  container.style.flexDirection = "column";
  container.style.height = "180px";
  container.style.width = "340px";
  container.style.overflow = "hidden";
  document.body.append(container);

  try {
    const screen = await render(PierreFileTree, {
      target: container,
      props: {
        files: null,
        entries,
        virtualized: true,
        decorationKey: 0,
        getRowDecoration: (path: string) => decorations.get(path) ?? null,
        onVisiblePathsChange: (visible: readonly string[]) => {
          visibleBatches.push([...visible]);
        },
      },
    });

    const host = container.querySelector<HTMLElement>(".diff-file-tree");
    if (!host) throw new Error("missing tree host");
    const root = host.shadowRoot;
    if (!root) throw new Error("missing tree shadow root");

    await vi.waitFor(() => {
      const mountedFiles = root.querySelectorAll("[data-item-type='file']").length;
      expect(mountedFiles).toBeGreaterThan(0);
      expect(mountedFiles).toBeLessThan(paths.length);
    });

    await vi.waitFor(() => {
      const latest = visibleBatches.at(-1) ?? [];
      expect(latest.length).toBeGreaterThan(0);
      expect(latest.length).toBeLessThan(paths.length);
      expect(latest).toContain("dir-a/file-00.ts");
      expect(latest).not.toContain("dir-b/file-39.ts");
    });

    const scrollEl = root.querySelector<HTMLElement>("[data-file-tree-virtualized-scroll='true']");
    if (!scrollEl) throw new Error("missing scroll container");

    // Scroll down slightly and capture an existing mounted row node + scrollTop.
    scrollEl.scrollTop = 120;
    scrollEl.dispatchEvent(new Event("scroll"));
    await vi.waitFor(() => {
      expect(scrollEl.scrollTop).toBe(120);
    });
    const rowBefore = root.querySelector<HTMLElement>('[data-item-path="dir-a/file-06.ts"]');
    if (!rowBefore) throw new Error("missing row dir-a/file-06.ts");

    // Apply decorations for visible rows and verify in-place update without recreating DOM or resetting scroll.
    decorations.set("dir-a/file-06.ts", { text: "3d", title: "May 1, 2026 · update file 6" });
    await screen.rerender({
      files: null,
      entries,
      virtualized: true,
      decorationKey: 1,
      getRowDecoration: (path: string) => decorations.get(path) ?? null,
      onVisiblePathsChange: (visible: readonly string[]) => {
        visibleBatches.push([...visible]);
      },
    });

    await vi.waitFor(() => {
      const age = root.querySelector<HTMLElement>(
        '[data-item-path="dir-a/file-06.ts"] [data-item-section="decoration"] > span',
      );
      expect(age?.textContent).toBe("3d");
      expect(age?.getAttribute("title")).toBe("May 1, 2026 · update file 6");
    });
    expect(root.querySelector('[data-item-path="dir-a/file-06.ts"]')).toBe(rowBefore);
    expect(scrollEl.scrollTop).toBe(120);

    // Collapse a folder and verify decoration updates keep it collapsed instead of rebuilding the tree.
    scrollEl.scrollTop = 0;
    scrollEl.dispatchEvent(new Event("scroll"));
    await vi.waitFor(() => {
      expect(root.querySelector('[data-item-path="dir-a/"]')).toBeTruthy();
    });
    root.querySelector<HTMLElement>('[data-item-path="dir-a/"]')?.click();
    await vi.waitFor(() => {
      expect(root.querySelector('[data-item-path="dir-a/"]')?.getAttribute("aria-expanded")).toBe("false");
    });

    decorations.set("dir-b/file-00.ts", { text: "5d", title: "Apr 29, 2026 · update dir-b" });
    await screen.rerender({
      files: null,
      entries,
      virtualized: true,
      decorationKey: 2,
      getRowDecoration: (path: string) => decorations.get(path) ?? null,
      onVisiblePathsChange: (visible: readonly string[]) => {
        visibleBatches.push([...visible]);
      },
    });

    await vi.waitFor(() => {
      const age = root.querySelector<HTMLElement>(
        '[data-item-path="dir-b/file-00.ts"] [data-item-section="decoration"] > span',
      );
      expect(age?.textContent).toBe("5d");
    });
    expect(root.querySelector('[data-item-path="dir-a/"]')?.getAttribute("aria-expanded")).toBe("false");

    // Re-expand dir-a, scroll to the bottom section, and verify newly visible rows are emitted and decorated.
    root.querySelector<HTMLElement>('[data-item-path="dir-a/"]')?.click();
    await vi.waitFor(() => {
      expect(root.querySelector('[data-item-path="dir-a/"]')?.getAttribute("aria-expanded")).toBe("true");
    });

    const batchesBeforeBottomScroll = visibleBatches.length;
    scrollEl.scrollTop = scrollEl.scrollHeight;
    scrollEl.dispatchEvent(new Event("scroll"));

    await vi.waitFor(() => {
      expect(visibleBatches.length).toBeGreaterThan(batchesBeforeBottomScroll);
      expect(visibleBatches.at(-1)).toContain("dir-b/file-39.ts");
    });

    decorations.set("dir-b/file-39.ts", { text: "1w", title: "Apr 24, 2026 · tail file" });
    await screen.rerender({
      files: null,
      entries,
      virtualized: true,
      decorationKey: 3,
      getRowDecoration: (path: string) => decorations.get(path) ?? null,
      onVisiblePathsChange: (visible: readonly string[]) => {
        visibleBatches.push([...visible]);
      },
    });

    await vi.waitFor(() => {
      const tailAge = root.querySelector<HTMLElement>(
        '[data-item-path="dir-b/file-39.ts"] [data-item-section="decoration"] > span',
      );
      expect(tailAge?.textContent).toBe("1w");
    });

    // Revealing an offscreen selected path scrolls the virtualized tree back to it.
    await screen.rerender({
      files: null,
      entries,
      selectedPath: "dir-a/file-00.ts",
      selectedPathRevealKey: 1,
      virtualized: true,
      decorationKey: 3,
      getRowDecoration: (path: string) => decorations.get(path) ?? null,
      onVisiblePathsChange: (visible: readonly string[]) => {
        visibleBatches.push([...visible]);
      },
    });

    await vi.waitFor(() => {
      expect(root.querySelector('[data-item-path="dir-a/file-00.ts"]')?.getAttribute("aria-selected")).toBe("true");
      expect(visibleBatches.at(-1)).toContain("dir-a/file-00.ts");
    });
  } finally {
    container.remove();
  }
});
