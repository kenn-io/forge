---
type: Reference
title: "UI Design System"
description: "Guidance for visual design intent, tokens, and shared component conventions in kenn-forge."
generated: { by: claude-code/claude-opus-5-5, at: "2026-12-09T05:19:34Z" }
---

# UI Design System

Use this document for visual design intent, tokens, and shared component
conventions in `kenn-forge`. Desktop and mobile are supported; external host
embeds are retired. See [`ui-interaction-contracts.md`](./ui-interaction-contracts.md)
for behavior, [`mobile-ux.md`](./mobile-ux.md) for phone UX, and
[`frontend-effect.md`](./frontend-effect.md) for async ownership.

## Design Intent And Tokens

`kenn-forge` is a dense maintainer tool, not a marketing surface. Layouts are
compact and information-rich; emphasis comes from hierarchy and semantic color,
not oversized controls or decorative chrome.

- **Sources of truth:** `@kenn-io/kit-ui` (`theme.css`, `mermaid.css`,
  `markdown-images.css`) plus `frontend/src/app.css` overrides. Shared app
  compositions live in `frontend/src/lib/components/shared/`; route URLs in
  `frontend/src/lib/routes.ts`.
- **Themes:** quiet (default) and e-reader modes (always light, pure white/black,
  strong edges, `frontend/src/e-reader.css`). When a host page names a theme,
  Forge leaves its theme name unset so kit-ui draws the host's, unless an
  e-reader mode is selected. Forge's warm light quiet palette applies outside a
  host page; Forge's dark quiet ladder also applies outside a host page, while
  host quiet uses kit-ui's palette. Dark host quiet and kenn use the theme
  canvas for panes and the theme surface for relief. Forge lifts `--bg-inset` above
  `--bg-surface` (with `--terminal-bg` deepest) across dark workspace themes
  (`quiet`, `slate`, `manila`, `evergreen`) so relief surfaces never render as
  darker cutouts. Host kenn uses its surface color for `--terminal-bg`. Labels
  stay sentence case under every theme: `app.css` sets Quiet's label tokens in
  `kit.app`, so a host token theme keeps them unless it sets its own. Muted
  and accent text must pass AA on every surface step (and on accent `color-mix`
  tints up to 16%). Diff text
  uses `--text-primary`; terminals follow `--terminal-bg` with light-mode ANSI
  contrast floor (`terminal-appearance.ts`).
- **Fonts:** bundled Inter (`--font-sans`) and MesloLGS NF (`--font-mono`, core
  ranges inlined with `hold-first-paint.js`; extended Nerd Font glyphs lazy-loaded
  in `terminal-fonts.css`).
- **Semantic colors (meaning, not decoration):** green = success/open/ready,
  amber = pending/draft/warning, purple = merged/waiting, red = failure/conflict/
  destructive, blue = focus/active/info, teal = workspace-linked.
- **CSS token rules:**
  - Never pin `html { font-size }`; use `px` for media-query breakpoints.
  - Use `var(--opacity-disabled)` for disabled controls, `--space-*` for gaps,
    and `var(--label-transform, uppercase)` / `var(--letter-spacing-label)` for
    section labels.
  - **No side stripes:** never use colored left/right borders or inset edge
    shadows for selection or emphasis (use background tint; `kit-ui-check`
    enforces `rounded-side-stripe`).
  - Use `formatRelativeTime` from kit; never render raw serialized payload
    strings as UI text (`roborev-usage.ts`).

## kit-ui Contract

- Pin `@kenn-io/kit-ui` by commit SHA in `frontend/package.json` (never `file:`),
  keep it in `optimizeDeps.exclude` with transitive `"@kenn-io/kit-ui > <dep>"`
  includes, allow its resolved source root in `server.fs.allow`, and alias its
  specifiers for `kata-ui` (`frontend/vite.config.ts`). Pin `mermaid` to kit's
  exact peer version.
- Fix kit-ui defects upstream and bump the pin; do not patch per call site with
  CSS overrides. Prefer props, CSS custom properties, and root classes; inner
  kit BEM selectors require a pinned dep, scoped parent class, and browser test.
- `kit-ui-check` gates at zero findings. Hand-styled legacy controls are not
  precedent; use kit controls (`SegmentedControl`, `Checkbox`, `Modal`,
  `ConfirmDialog`, `SelectDropdown`, `Table`, `ScrollBox`, `VirtualList`,
  `SplitResizeHandle`, `BottomDock`, `MediaViewer`).
- Never use native `<select>` (`no-native-select.test.ts`); use `SelectDropdown`
  for fixed choices and flat `Typeahead` for long lists like models.

## Shared Primitives And Layout Rules

- **Chips and labels:** use kit `Chip` (`ItemKindChip`, `ItemStateChip`) instead
  of local `.badge`/`.pill`/`.tag` styles; use `GitHubLabels` for provider
  labels and `DiffStats` for line counts.
- **Tables and item lists:** use kit `Table`/`TableHeaderCell` with sortable
  columns (`<Table unsorted>` only for short settings/status tables). Activity
  and the PR table share one column/cell implementation
  (`ItemTableHeaders.svelte::itemTableColumns`); Activity is the reference
  layout, status sits at the end of the Item cell, and host names never displace
  repo names. Tree rows keep IDs in their column and put chevrons/indent inside
  the content cell (no TUI box-drawing glyphs).
- **Dialogs and notices:** sentence case for titles and buttons; cut body prose
  that repeats the title/buttons; open confirmation dialogs only when there is a
  choice (`ConfirmDialog`). Mount `FlashBanner` once per shell. Never reserve
  empty layout space for conditional notices; PR background refresh uses a
  delayed out-of-flow corner spinner (never a full-width bar).
- **Action rows:** `FitStages` owns desktop action-row pressure degradation
  (never media queries or wrapping); `AdaptiveActionGrid` hosts issue actions
  and phone PR actions. Every button in PR lifecycle and utility rows is a kit
  `Button` at the row's `size`.
- **Sidebars, panes, and handles:**
  - Use kit `SplitResizeHandle` for every pane divider (app CSS may only place
    or hide it; `split-handle-override` lint); adjacent panes draw no edge border
    and set no z-index that traps popovers.
  - Use `TabbedPanelTree` for multi-tab split workspaces (gate heavy tab bodies
    on `visible`; healthy running workspace tabs show no status dot; drop zoom
    when zoomed pane unmounts or splits).
  - Use `CollapsibleSidebar` (`overlay` from container width), `SidebarToggle`,
    `GroupedSidebarSection`, and `SidebarTitlePopover` (beside the row, never
    covering the list).
- **Menus and overlays:** right-click menus use kit `Menu` with pointer `anchor`
  and `returnFocus`, separators instead of headings, `tone="danger"` for
  destructive items, and shortcut hints only for real bindings. Overlays must
  escape modal scroll bodies while staying inside the modal focus trap; use
  `kit-popover-card` chrome (there is no `--bg-elevated` token). Expanded media
  uses kit `MediaViewer` (`hand-rolled-lightbox` lint).
- **Wrappers and boundaries:**
  - Changed-file UI goes through `PierreFileDiff.svelte` / `PierreFileTree.svelte`
    (never import `@pierre/diffs` or `@pierre/trees` directly).
  - `KataLinksPanel` keeps Forge link/unlink controls outside `@kenn-io/kata-ui`'s
    error boundary.
  - Comment composers inset the submit button bottom-right inside the input
    (extract a shared component rather than copying a fourth time).

## Svelte, TypeScript, And Markdown

- **Contributor setup:** Find the checkout root with `git rev-parse
  --show-toplevel`. From there, use `bun install` for dependencies. The root
  `package.json` records the package manager and `frontend/package.json` records
  the Svelte version. Run frontend tools through `./node_modules/.bin/vp`.
- **Svelte documentation:** Use the checkout's `skills/svelte-core-bestpractices`
  and `skills/svelte-code-writer`. Do not install another skill with the same
  name alongside them. The writer skill's CLI Tools section covers section
  discovery, documentation retrieval, and the autofixer. In its examples, run
  `./node_modules/.bin/vp` in place of bare `vp` from the checkout root. If the
  tool is unavailable, the best-practices skill and its `references/` bundle
  cover a subset of Svelte, including attachments and reactivity. For more detail,
  consult [Svelte documentation](https://svelte.dev/docs/svelte/overview) for
  topics outside that subset or links that require the website as their base.
- **Ownership:** For controls provided by `@kenn-io/kit-ui`, follow the kit-ui
  contract above. For Forge-owned behavior, including shared compositions, edit
  the responsible Forge component.
- Mutate keys on `$state` records (`x[k] = v`) rather than spreading whole
  objects inside `$effect` / `{@attach}` (which loops forever).
- Keep types precise at the owning module (`frontend/src/lib/routes.ts`); avoid
  `as any` / `as unknown as` outside real I/O or DOM boundaries. Fix broken API
  schemas in Go/Huma and regenerate.
- **Markdown:** `renderMarkdown` (app-side `utils/markdown.ts` and
  `api/docs/markdown.ts`) bounds Shiki highlighting per render, strips raw HTML
  `style` attributes, and imports kit fence primitives (`escapeHtml` double-quote
  escaping is load-bearing). Keep responsive presentation (compact focus)
  separate from phone sizing (coarse pointer / mobile UA).
- Promote a shared component only when geometry recurs across surfaces, and add
  regression coverage at the user-visible flow.
