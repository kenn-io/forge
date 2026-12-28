import type { getPage } from "../router.svelte.js";
import type { PaneLayoutStore } from "../paneLayout.svelte.js";
import type { Action, Context, ScopeTag } from "./types.js";

const VIEWPORT = ".kit-scrollbox__viewport";

/** The scrolling rows of the PR or issue sidebar, which hold the keyboard while stepping. */
export function sidebarListViewport(list: "pull-list" | "issue-list"): HTMLElement | null {
  return document.querySelector<HTMLElement>(`.${list} .list-body ${VIEWPORT}`);
}

interface ListDetailNavigation {
  /** Prefix for the action ids. */
  id: string;
  page: ReturnType<typeof getPage>;
  scope: ScopeTag;
  /** Names the list in commands, such as "issue". */
  name: string;
  layout: () => PaneLayoutStore | null;
  /** The element holding the detail panes, or undefined while nothing is open. */
  detail: () => HTMLElement | undefined;
  /** The detail pane that l enters. */
  pane: () => string;
  /** The rows' scroll viewport. */
  list: () => HTMLElement | null;
  /** Whether focus is somewhere that leaves the arrows to the list. */
  listOwnsArrowKeys: (focused: Element) => boolean;
  /** Whether j and k step the list now. */
  canStep: (ctx: Context) => boolean;
  step: (delta: 1 | -1) => void;
  canFocusList?: () => boolean;
  focusList: () => Promise<void>;
}

/**
 * Keys for a list beside a detail: h and l pick a side, j and k move within it,
 * and c copies a comment. This covers everything but the list's own j and k,
 * which each view names.
 */
export function listDetailActions(nav: ListDetailNavigation): Action[] {
  // The comment the keyboard was last on, for coming back from the list.
  let commentCursor: HTMLElement | undefined;

  /** Where the keyboard goes in the detail, or nothing while it is still loading. */
  function detailTarget(): HTMLElement | null {
    const onScreen = nav.layout()?.paneRender()?.onScreenTabs ?? [];
    const pane = [nav.pane(), "conversation"].find((key) => onScreen.includes(key));
    const body = pane ? nav.detail()?.querySelector(`[data-pane-key="${pane}"]`) : null;
    if (!body) return null;
    if (commentCursor && body.contains(commentCursor)) return commentCursor;
    return body.querySelector<HTMLElement>(`.diff-area ${VIEWPORT}`) ?? body.querySelector<HTMLElement>(VIEWPORT);
  }

  function focusDetail(): void {
    const target = detailTarget();
    if (target) {
      target.focus({ preventScroll: true });
      if (target === commentCursor) target.scrollIntoView({ block: "nearest" });
      return;
    }
    // Hold the pane's tab until the detail loads, unless the user moves on first.
    const detail = nav.detail();
    const tab = detail?.querySelector<HTMLElement>("[role='tab'][aria-selected='true']");
    if (!detail || !tab) return;
    tab.focus({ preventScroll: true });
    const observer = new MutationObserver(() => {
      const loaded = document.activeElement === tab ? detailTarget() : null;
      if (document.activeElement === tab && !loaded) return;
      observer.disconnect();
      loaded?.focus({ preventScroll: true });
    });
    observer.observe(detail, { subtree: true, childList: true });
  }

  /** Moves the keyboard to the next or previous comment, or from the first one back up to the description. */
  function stepComment(delta: 1 | -1): void {
    const scroller = nav.detail()?.querySelector<HTMLElement>(`[data-pane-key="conversation"] ${VIEWPORT}`);
    if (!scroller) return;
    const comments = [...scroller.querySelectorAll<HTMLElement>("[data-comment]")];
    const focused = document.activeElement?.closest<HTMLElement>("[data-comment]");
    let next = focused ? comments.indexOf(focused) + delta : -1;
    if (!focused) {
      // No comment has the keyboard yet, so start from what is on screen.
      const top = scroller.getBoundingClientRect().top;
      const below = comments.findIndex((comment) => comment.getBoundingClientRect().top >= top);
      const firstBelow = below === -1 ? comments.length : below;
      next = delta === 1 ? firstBelow : firstBelow - 1;
    }
    if (next < 0) {
      commentCursor = undefined;
      scroller.focus({ preventScroll: true });
      scroller.scrollTop = 0;
      return;
    }
    // Long discussions mount in parts; ask for the rest before the cursor needs it.
    if (next >= comments.length - 1) scroller.querySelector<HTMLElement>(".timeline-load-more button")?.click();
    const comment = comments[next];
    if (!comment) return;
    commentCursor = comment;
    comment.focus({ preventScroll: true });
    comment.scrollIntoView({ block: "start" });
  }

  /** The copy button of a comment itself, not of a reply inside it. A comment without text has none. */
  function copyButton(comment: HTMLElement | null | undefined): HTMLElement | undefined {
    const button = comment?.querySelector<HTMLElement>(".copy-comment");
    return button?.closest("[data-comment]") === comment ? (button ?? undefined) : undefined;
  }

  const focusedComment = () => document.activeElement?.closest<HTMLElement>("[data-comment]");
  // The command palette and shortcut list hold focus, so they go by the last comment.
  const cursorComment = () => focusedComment() ?? (commentCursor?.isConnected ? commentCursor : undefined);

  function arrowsStep(ctx: Context): boolean {
    const focused = document.activeElement;
    return nav.canStep(ctx) && (focused === null || focused === document.body || nav.listOwnsArrowKeys(focused));
  }

  const onPage = (ctx: Context): boolean => ctx.page === nav.page;
  const detailOpen = (ctx: Context): boolean => onPage(ctx) && nav.detail() !== undefined;
  const inConversation = (ctx: Context): boolean =>
    onPage(ctx) && nav.layout()?.paneRender()?.activeInputTabKey === "conversation";
  const hidden = (): boolean => false;
  const shared = { scope: nav.scope, priority: 0, navigation: true } as const;

  return [
    {
      ...shared,
      id: `${nav.id}.comment.next`,
      label: "Next comment in detail",
      binding: { key: "j" },
      priority: 1,
      when: inConversation,
      visible: detailOpen,
      handler: () => stepComment(1),
    },
    {
      ...shared,
      id: `${nav.id}.comment.prev`,
      label: "Previous comment in detail",
      binding: { key: "k" },
      priority: 1,
      when: inConversation,
      visible: detailOpen,
      handler: () => stepComment(-1),
    },
    {
      ...shared,
      id: `${nav.id}.comment.copy`,
      label: "Copy comment",
      binding: { key: "c" },
      when: (ctx) => inConversation(ctx) && copyButton(focusedComment()) !== undefined,
      visible: (ctx) => detailOpen(ctx) && copyButton(cursorComment()) !== undefined,
      handler: () => copyButton(cursorComment())?.click(),
    },
    {
      ...shared,
      id: `${nav.id}.next.arrow`,
      label: `Next ${nav.name}`,
      binding: { key: "ArrowDown" },
      when: arrowsStep,
      visible: hidden,
      handler: () => nav.step(1),
    },
    {
      ...shared,
      id: `${nav.id}.prev.arrow`,
      label: `Previous ${nav.name}`,
      binding: { key: "ArrowUp" },
      when: arrowsStep,
      visible: hidden,
      handler: () => nav.step(-1),
    },
    {
      ...shared,
      id: `${nav.id}.focus-detail`,
      label: `Focus ${nav.name} detail`,
      binding: { key: "l" },
      when: detailOpen,
      handler: focusDetail,
    },
    {
      ...shared,
      id: `${nav.id}.focus-detail.enter`,
      label: `Focus ${nav.name} detail`,
      binding: { key: "Enter" },
      // Enter still presses a focused button, in the list or anywhere else.
      when: (ctx) => detailOpen(ctx) && document.activeElement === nav.list(),
      visible: hidden,
      handler: focusDetail,
    },
    {
      ...shared,
      id: `${nav.id}.focus-list`,
      label: `Focus ${nav.name} list`,
      binding: { key: "h" },
      when: (ctx) => onPage(ctx) && (nav.canFocusList?.() ?? true),
      handler: () => void nav.focusList(),
    },
  ];
}
