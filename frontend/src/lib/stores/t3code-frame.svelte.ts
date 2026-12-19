import type { SessionHostKey } from "./session-host.svelte.ts";

/**
 * The page's one T3 Code frame, shared by every local T3 Code session.
 *
 * Moving an iframe in the DOM reloads it, and the session pool reparents each
 * session's subtree between slots. So the frame lives in `T3CodeFrameHost`,
 * outside the reparented subtrees, sits over the slot of the session that owns
 * it, and switches threads in place instead of booting T3 Code once per thread.
 */

export type T3CodeFrameStatus =
  | "loading"
  | "loaded"
  | {
      error: string;
      frameNavigation?: boolean;
      runtime?: string | undefined;
      origin?: string | undefined;
      cli?: string | undefined;
      searched?: string | undefined;
    };

let status = $state<T3CodeFrameStatus>("loading");
// Sessions on screen, most recently shown last. The last one owns the frame:
// two T3 Code panes can be visible at once, but there is only one frame.
let claims = $state<readonly SessionHostKey[]>([]);

interface T3CodeFrameController {
  focus: (key: SessionHostKey) => boolean;
  draft: (key: SessionHostKey, prompt: string) => boolean;
  retry: () => void;
}
let controller: T3CodeFrameController | null = null;

export function t3CodeFrameStatus(): T3CodeFrameStatus {
  return status;
}

export function setT3CodeFrameStatus(next: T3CodeFrameStatus): void {
  status = next;
}

export function t3CodeFrameOwner(): SessionHostKey | null {
  return claims.at(-1) ?? null;
}

/** Put the frame over this session's slot, taking it from any other. */
export function claimT3CodeFrame(key: SessionHostKey): void {
  if (claims.at(-1) === key) return;
  claims = [...claims.filter((candidate) => candidate !== key), key];
}

export function releaseT3CodeFrame(key: SessionHostKey): void {
  if (!claims.includes(key)) return;
  claims = claims.filter((candidate) => candidate !== key);
}

export function registerT3CodeFrame(next: T3CodeFrameController): () => void {
  controller = next;
  return () => {
    if (controller === next) controller = null;
  };
}

/**
 * Focus the frame for this session. False when it cannot take focus yet; the
 * frame then takes it once it shows, unless focus has moved elsewhere by then.
 */
export function focusT3CodeFrame(key: SessionHostKey): boolean {
  return controller?.focus(key) ?? false;
}

/**
 * Put a prompt in this session's T3 Code composer for the user to edit and
 * send. False when the frame is not showing this session's thread.
 */
export function draftT3CodeFramePrompt(key: SessionHostKey, prompt: string): boolean {
  return controller?.draft(key, prompt) ?? false;
}

export function retryT3CodeFrame(): void {
  controller?.retry();
}

export function resetT3CodeFrameForTest(): void {
  status = "loading";
  claims = [];
  controller = null;
}
