import type { Attachment } from "svelte/attachments";
import { vi, type Mock } from "vite-plus/test";
import type { InlineDockMode, InlineWorkspaceController, InlineWorkspaceSurface } from "../../workspace-inline.js";

/**
 * Minimal `InlineWorkspaceController` test double for the detail components that
 * merely thread a controller through (their workspace buttons, focus requests,
 * create/delete plumbing). `getDockMode`/`setDockMode` are backed by a real
 * `$state` cell — this module is a `.svelte.ts` file, so runes compile here — so
 * a consumer's own `$derived`/`$effect` blocks react to `setDockMode` the same
 * way they do against the real workspace-host store, with no `rerender()` needed
 * between interactions in one test.
 *
 * Prefer `views/viewWorkspaceTestDoubles.svelte.ts` when a spec needs claims to
 * be reactive as well.
 */
type Controller = InlineWorkspaceController;
type MockedMember =
  | "claim"
  | "release"
  | "recordCreated"
  | "recordDeleted"
  | "reconcile"
  | "setDockMode"
  | "notePaneFocused"
  | "revealWorkspace"
  | "launchSession"
  | "focusTerminal"
  | "openInWorkspaces"
  | "slotAttachment";

export type TestInlineWorkspaceController = Controller & { [Member in MockedMember]: Mock<Controller[Member]> };

export function createTestController(
  initialMode: InlineDockMode,
  surface: InlineWorkspaceSurface = "prs",
): TestInlineWorkspaceController {
  let mode = $state<InlineDockMode>(initialMode);

  return {
    surface,
    effectiveWorkspaceRef: () => null,
    claim: vi.fn<Controller["claim"]>(),
    release: vi.fn<Controller["release"]>(),
    isClaimedFor: () => false,
    recordCreated: vi.fn<Controller["recordCreated"]>(),
    recordDeleted: vi.fn<Controller["recordDeleted"]>(),
    reconcile: vi.fn<Controller["reconcile"]>(),
    getDockMode: () => mode,
    setDockMode: vi.fn<Controller["setDockMode"]>((next) => {
      mode = next;
    }),
    notePaneFocused: vi.fn<Controller["notePaneFocused"]>(),
    revealWorkspace: vi.fn<Controller["revealWorkspace"]>(),
    launchSession: vi.fn<Controller["launchSession"]>(),
    sessionLaunching: () => false,
    launchTargets: () => null,
    focusTerminal: vi.fn<Controller["focusTerminal"]>(),
    openInWorkspaces: vi.fn<Controller["openInWorkspaces"]>(),
    onIdentityInvalidated: () => () => {},
    slotAttachment: vi.fn<Attachment<HTMLElement>>(() => {}),
    // These components thread the controller through without rendering panes.
    promotableSessions: () => [],
    workspacePaneLabel: () => "Workspace",
    workspacePaneEmpty: () => false,
    workspacePaneRowOnly: () => false,
    dockRow: () => null,
    sessionPane: () => null,
  };
}
