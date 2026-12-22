import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import {
  applyGroupRenderBudget,
  effectiveRenderBudget,
  measureRowHeight,
  observeElementHeight,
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
  it("advances by step when viewport is unavailable, unlaid-out, or above the unmounted spacer", () => {
    expect(
      targetBudgetForScroll({ viewport: null, currentBudget: 100, unmountedRows: 1900, spacerHeightPx: 64_600 }),
    ).toBe(300);
    expect(
      targetBudgetForScroll({
        viewport: { scrollTop: 0, clientHeight: 0, scrollHeight: 0 },
        currentBudget: 100,
        unmountedRows: 1900,
        spacerHeightPx: 64_600,
      }),
    ).toBe(300);
    // 100 mounted PRs with 4 events each take ~14,000px; scrolling near the bottom of
    // those mounted rows (depthIntoSpacer <= 0) must advance by one step, not explode.
    expect(
      targetBudgetForScroll({
        viewport: { scrollTop: 12_800, clientHeight: 800, scrollHeight: 280_000 },
        currentBudget: 100,
        unmountedRows: 1900,
        spacerHeightPx: 266_000,
        step: 200,
      }),
    ).toBe(300);
  });

  it("jumps proportionally into the spacer on deep drags without overshooting expanded threads", () => {
    // 2,000 PRs with 4 events each (~140px/thread): 100 mounted (14,000px) + 1,900 unmounted (266,000px).
    // Dragging to 50% (bottom = 140,000px -> 126,000px into spacer) needs ~900 more rows + 100 lookahead = 1,100.
    expect(
      targetBudgetForScroll({
        viewport: { scrollTop: 139_200, clientHeight: 800, scrollHeight: 280_000 },
        currentBudget: 100,
        unmountedRows: 1900,
        spacerHeightPx: 266_000,
        step: 200,
      }),
    ).toBe(1100);
  });

  it("caps deep drags at the remaining unmounted row count", () => {
    expect(
      targetBudgetForScroll({
        viewport: { scrollTop: 279_200, clientHeight: 800, scrollHeight: 280_000 },
        currentBudget: 100,
        unmountedRows: 1900,
        spacerHeightPx: 266_000,
        step: 200,
      }),
    ).toBe(2000);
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

  it("returns rendered height including vertical margins without truncating sub-pixels", () => {
    const container = document.createElement("div");
    const row = document.createElement("div");
    row.className = "row";
    row.style.marginTop = "4px";
    row.style.marginBottom = "2px";
    vi.spyOn(row, "getBoundingClientRect").mockReturnValue({ height: 35.5 } as DOMRect);
    container.append(row);
    document.body.append(container);
    try {
      expect(measureRowHeight(container, ".row", 34)).toBe(41.5);
    } finally {
      container.remove();
    }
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
