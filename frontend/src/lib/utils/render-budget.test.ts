import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import {
  applyGroupRenderBudget,
  effectiveRenderBudget,
  measureRowHeight,
  observeElementHeight,
  revealWhenNear,
  targetBudgetForScroll,
} from "./render-budget.js";

const group = (key: string, size: number, collapsed = false) => ({
  key,
  collapsed,
  items: Array.from({ length: size }, (_, index) => `${key}${index}`),
});

describe("applyGroupRenderBudget", () => {
  it("mounts rows across groups in display order up to the budget and counts unmounted rows and groups", () => {
    const result = applyGroupRenderBudget([group("a", 3), group("b", 4), group("c", 2), group("d", 3, true)], 5);

    expect(result.truncated).toBe(true);
    expect(result.unmountedCount).toBe(4);
    expect(result.unmountedGroupCount).toBe(2);
    expect(result.groups.map((g) => [g.key, g.items])).toEqual([
      ["a", ["a0", "a1", "a2"]],
      ["b", ["b0", "b1"]],
    ]);
  });

  it("does not charge collapsed groups against the budget or unmounted count", () => {
    const result = applyGroupRenderBudget([group("a", 50, true), group("b", 2), group("c", 10, true)], 2);

    expect(result.truncated).toBe(false);
    expect(result.unmountedCount).toBe(0);
    expect(result.unmountedGroupCount).toBe(0);
    expect(result.groups.map((g) => [g.key, g.items.length])).toEqual([
      ["a", 50],
      ["b", 2],
      ["c", 10],
    ]);
  });

  it("reports no truncation when everything fits", () => {
    const result = applyGroupRenderBudget([group("a", 2)], 2);
    expect(result.truncated).toBe(false);
    expect(result.unmountedCount).toBe(0);
  });
});

describe("effectiveRenderBudget", () => {
  it("extends the budget to mount a selected row beyond it", () => {
    expect(effectiveRenderBudget(100, -1)).toBe(100);
    expect(effectiveRenderBudget(100, 10)).toBe(100);
    expect(effectiveRenderBudget(100, 500)).toBeGreaterThan(500);
  });
});

describe("targetBudgetForScroll", () => {
  it("advances by step when viewport is unavailable or at zero offset", () => {
    expect(targetBudgetForScroll(null, 100, 34, 200)).toBe(300);
    expect(targetBudgetForScroll({ scrollTop: 0, clientHeight: 0 }, 100, 34, 200)).toBe(300);
  });

  it("jumps directly to cover deep scrollbar thumb drags", () => {
    // 25,000px scrollTop + 800px viewport at 34px/row = ~759 rows + 100 lookahead = 859.
    expect(targetBudgetForScroll({ scrollTop: 25_000, clientHeight: 800 }, 100, 34, 200)).toBe(859);
  });
});

describe("measureRowHeight", () => {
  it("falls back when container or row is missing or unmeasured", () => {
    expect(measureRowHeight(null, ".row", 34)).toBe(34);
    const container = document.createElement("div");
    const row = document.createElement("div");
    row.className = "row";
    container.append(row);
    expect(measureRowHeight(container, ".row", 34)).toBe(34);
  });

  it("returns rounded rendered height when measured", () => {
    const container = document.createElement("div");
    const row = document.createElement("div");
    row.className = "row";
    vi.spyOn(row, "getBoundingClientRect").mockReturnValue({ height: 35.6 } as DOMRect);
    container.append(row);
    expect(measureRowHeight(container, ".row", 34)).toBe(36);
  });
});

describe("observeElementHeight", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("re-measures when ResizeObserver fires after layout changes", () => {
    let callback: ResizeObserverCallback | undefined;
    vi.stubGlobal(
      "ResizeObserver",
      class {
        constructor(cb: ResizeObserverCallback) {
          callback = cb;
        }
        observe() {}
        unobserve() {}
        disconnect() {}
      },
    );
    const container = document.createElement("div");
    const row = document.createElement("div");
    row.className = "row";
    let height = 34;
    vi.spyOn(row, "getBoundingClientRect").mockImplementation(() => ({ height }) as DOMRect);
    container.append(row);

    const seen: number[] = [];
    const cleanup = observeElementHeight(container, ".row", 34, (px) => seen.push(px));
    expect(seen).toEqual([34]);

    height = 56;
    callback!([], {} as ResizeObserver);
    expect(seen).toEqual([34, 56]);
    cleanup?.();
  });
});

describe("revealWhenNear", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("does not observe or fire when disabled", () => {
    const observe = vi.fn();
    vi.stubGlobal(
      "IntersectionObserver",
      class {
        observe = observe;
        disconnect() {}
      },
    );
    const onReveal = vi.fn();
    const attach = revealWhenNear(onReveal, { enabled: false });
    const el = document.createElement("div");
    const cleanup = attach(el);
    expect(observe).not.toHaveBeenCalled();
    expect(onReveal).not.toHaveBeenCalled();
    cleanup?.();
  });
});
