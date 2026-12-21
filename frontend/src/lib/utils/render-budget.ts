import type { Attachment } from "svelte/attachments";

/** Rows mounted before the user scrolls; comfortably more than one screen. */
export const INITIAL_RENDER_BUDGET = 100;
/** Rows added each time the user scrolls near the end of the mounted rows. */
export const RENDER_BUDGET_STEP = 200;

/**
 * Returns the number of rows to mount: the scroll-driven budget, extended so
 * the selected row (and a little context after it) is always mounted.
 */
export function effectiveRenderBudget(budget: number, selectedIndex: number): number {
  return selectedIndex < 0 ? budget : Math.max(budget, selectedIndex + 1 + RENDER_BUDGET_STEP / 4);
}

export interface BudgetedGroup<T> {
  items: T[];
  collapsed: boolean;
}

/**
 * Slices grouped rows so that at most `budget` rows are mounted in display
 * order. Collapsed groups mount no rows and so consume none of the budget;
 * groups after the budget runs out are dropped entirely.
 */
export function applyGroupRenderBudget<G extends BudgetedGroup<T>, T>(
  groups: readonly G[],
  budget: number,
): { groups: G[]; truncated: boolean; unmountedCount: number; unmountedGroupCount: number } {
  const out: G[] = [];
  let remaining = budget;
  let unmountedCount = 0;
  let unmountedGroupCount = 0;
  for (const group of groups) {
    if (group.collapsed) {
      if (unmountedCount === 0) out.push(group);
      else unmountedGroupCount++;
      continue;
    }
    if (remaining <= 0) {
      unmountedCount += group.items.length;
      unmountedGroupCount++;
      continue;
    }
    if (group.items.length <= remaining) {
      out.push(group);
      remaining -= group.items.length;
      continue;
    }
    out.push({ ...group, items: group.items.slice(0, remaining) });
    unmountedCount += group.items.length - remaining;
    remaining = 0;
  }
  return { groups: out, truncated: unmountedCount > 0, unmountedCount, unmountedGroupCount };
}

/**
 * Measures the rendered height of a representative element inside `container`
 * so the trailing unmounted spacer matches real row/header heights (keeping the
 * scrollbar thumb proportional without jumping as more rows mount).
 */
export function measureRowHeight(container: Element | null | undefined, selector: string, fallbackPx: number): number {
  if (!container) return fallbackPx;
  const row = container.querySelector<HTMLElement>(selector);
  if (!row) return fallbackPx;
  const height = row.getBoundingClientRect().height;
  return Number.isFinite(height) && height >= 16 ? Math.round(height) : fallbackPx;
}

/**
 * Measures the first element matching `selector` inside `container` and
 * re-measures whenever the container or that element resizes (for example when
 * crossing a responsive `@container` breakpoint between one- and two-line rows).
 */
export function observeElementHeight(
  container: Element | null | undefined,
  selector: string,
  fallbackPx: number,
  onChange: (heightPx: number) => void,
): (() => void) | undefined {
  if (!container) return undefined;
  let last = measureRowHeight(container, selector, fallbackPx);
  onChange(last);
  if (typeof ResizeObserver === "undefined") return undefined;

  let observedTarget: Element | null = container.querySelector<HTMLElement>(selector);
  const observer = new ResizeObserver(() => {
    const current = container.querySelector<HTMLElement>(selector);
    if (current !== observedTarget) {
      if (observedTarget) observer.unobserve(observedTarget);
      observedTarget = current;
      if (observedTarget) observer.observe(observedTarget);
    }
    const next = measureRowHeight(container, selector, fallbackPx);
    if (next !== last) {
      last = next;
      onChange(next);
    }
  });
  observer.observe(container);
  if (observedTarget) observer.observe(observedTarget);
  return () => observer.disconnect();
}

/**
 * Computes the next render budget when the sentinel nears or enters the
 * viewport. Always advances by at least `step`, and jumps directly to cover
 * `viewport.scrollTop + viewport.clientHeight` when the user drags the
 * scrollbar thumb deep into the unmounted spacer.
 */
export function targetBudgetForScroll(
  viewport: Pick<HTMLElement, "scrollTop" | "clientHeight"> | null | undefined,
  currentBudget: number,
  rowHeight: number,
  step = RENDER_BUDGET_STEP,
): number {
  const stepped = currentBudget + step;
  if (!viewport || rowHeight <= 0) return stepped;
  const bottomPx = viewport.scrollTop + viewport.clientHeight;
  if (bottomPx <= 0) return stepped;
  const needed = Math.ceil(bottomPx / rowHeight) + Math.ceil(step / 2);
  return Math.max(stepped, needed);
}

export interface RevealWhenNearOptions {
  margin?: string;
  enabled?: boolean;
}

function scrollParent(node: Element): Element | null {
  for (let el = node.parentElement; el !== null; el = el.parentElement) {
    const overflowY = getComputedStyle(el).overflowY;
    if (overflowY === "auto" || overflowY === "scroll") return el;
  }
  return null;
}

/**
 * Attach to a sentinel placed after the mounted rows. Calls `onReveal` when
 * the sentinel comes within `margin` of the scroll container's visible area
 * while `enabled` is true. Re-create the attachment whenever the budget grows
 * (read the budget inside the attachment factory) so a sentinel that stays
 * visible fires again.
 */
export function revealWhenNear(
  onReveal: () => void,
  marginOrOptions: string | RevealWhenNearOptions = "800px",
): Attachment<Element> {
  const options: RevealWhenNearOptions =
    typeof marginOrOptions === "string" ? { margin: marginOrOptions } : marginOrOptions;
  const margin = options.margin ?? "800px";
  const enabled = options.enabled ?? true;
  return (node) => {
    if (!enabled || typeof IntersectionObserver === "undefined") return;
    const observer = new IntersectionObserver(
      (entries) => {
        if (entries.some((entry) => entry.isIntersecting)) onReveal();
      },
      { root: scrollParent(node), rootMargin: `0px 0px ${margin} 0px` },
    );
    observer.observe(node);
    return () => observer.disconnect();
  };
}
