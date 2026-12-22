---
type: Reference
title: "Mobile UX Principles"
description: "Guidance for phone routes (/m), narrow viewports, touch layouts, and the native mobile app shell."
generated: { by: antigravity/gemini-4-neon-high, at: "2026-11-29T23:39:42Z" }
---

# Mobile UX Principles

Use this document for phone routes (`/m`), narrow viewports, touch layouts, and
the native mobile app shell. Kata and Docs remain desktop-first modes (no `/m`
routes until designed); Queues (`/queues/...`) is desktop-only.

## Core Stance And Native Shell

Mobile is a dedicated phone-first workflow for scanning, triaging, and safe
lightweight actions, not the desktop UI squeezed narrow. Prefer card lists,
single-column flows, `PhoneModal`, and labeled controls; avoid sidebars, split
panes, desktop tables, and multi-row toolbars.

- **Native app shell:** bundles the shared web UI as files served under
  `/__forge_app__/` on the server origin (never inline into HTML; Android
  WebView blanks around 15 MB, enforced by `mobile/scripts/build-web.mjs`).
  Never duplicate ACP or terminal UI in React Native; never import from
  `mobile/` in `frontend/` tests (`expo/tsconfig.base` is not installed in
  frontend CI).
- **Safe areas and history:** Android WebView passes zero for top/cutout CSS
  safe-area insets while keeping keyboard insets
  (`mobile/patches/react-native-webview@14.0.1.patch`). Native history entries
  store their URL in `history.state` (`router.svelte.ts::nativeHistoryState`)
  so Android Back preserves changed routes. Top-frame links on the server origin
  and base path stay in the SPA; other same-host paths open externally.

## Responsive Presentation Vs Route Identity

- **Never rewrite canonical URLs on resize:** `/pulls/...`, `/issues/...`, and
  `/host/{platform_host}/...` stay canonical across desktop and narrow focus
  presentation. `/m` is the phone-first route family, not an automatic redirect
  for narrow desktop windows.
- **Separate compact desktop from phone-like sizing:** compact/focus desktop
  keeps desktop typography and action geometry; phone-like sizing (coarse
  pointer / mobile UA / handheld landscape bound via `isPhoneLikeViewport`)
  applies phone tokens, hit targets, and phone layouts.

## Phone Shell, Typography, And Controls

- The phone shell has no top bar; every screen's first row ends with the Menu
  button (`MobileNavMenu.svelte`). Forms, pickers, and action lists open in
  `PhoneModal` (mounted inside the phone layout so touch tokens apply, closing
  on route change), never trigger-anchored popovers.
- **Typography and hit targets:** phone uses a denser scale than kit touch
  (15px body, 13px metadata, 17px titles, 14px detail prose) in `rem`-based
  phone tokens scoped to mobile shells (keep `html` root small for desktop).
  Keep inputs/textareas/selects at `>= 1rem` (16px) so iOS never auto-zooms.
  Target heights: 40px chrome/list controls, 38px detail buttons, 32px header
  chips; size list rows to content.
- **Back navigation:** phone detail returns to the originating list and scroll
  position (pass origin via `navigate`'s `state` option; header Back pops to
  the list while browser Back steps through detail tabs via
  `carryMobileListOrigin`). Focus/phone detail shows loading while switching
  items, never the previous item.
- **Lists and filters:** phone Activity, PR, and issue lists load 30 items and
  autoload on scroll, deferring loads and refreshes to the active view. Lists
  and Worklists reuse the shared filter definitions (`list-filter-menus.ts`,
  `worklist-filter-menu.ts`); three-state filters render as Any/Yes/No. Omit
  unavailable agents/shells from phone launch menus.

## Mobile Workspaces And Verification

- `/m/workspaces` is a dedicated card list that shares data/runtime primitives
  with desktop without depending on its pane tree, dock, or resize hub. Rows
  show visible agent-state badges (not color-only dots) and one linked-item slot
  (associated PR wins over source issue/branch; update both
  `mobileWorkspaceLinkedItem` sites together).
- Opening or creating a workspace from phone detail lands in `/m/workspaces`,
  never `/terminal/{id}` (`App.svelte::phoneDetailProps`).
- **Phone terminal:** shows one terminal with a context row; launch, Stop (with
  confirmation), and Delete live in the Terminal options tray. Touching xterm
  does not open the software keyboard (the optional composer owns touch input,
  and special keys claim resize authority first). Use xterm's DOM renderer on
  Android/Firefox (Android WebGL can blank), and resize Android's layout
  viewport with the keyboard (`frontend/index.html`). ACP sessions use their
  own chat composer, never terminal overlays.
- **Verification:** test mobile changes with a Playwright phone profile (plus a
  desktop-narrow regression ensuring canonical URLs stay desktop-scaled and
  return cleanly on widen), assert zero horizontal overflow and no clipped
  controls, and verify keyboard resizing on real Android/iOS when touching
  terminal input.
