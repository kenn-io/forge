import { visitSetting } from "../visit-setting.js";

import { repositoryKeyFromWire, sameRepositoryKey } from "../../api/repository-key.js";
import type { Issue, PullRequest } from "../../api/types.js";
import type { RoutedItemRef } from "../../routes.js";

import type { RecentsState } from "./types.js";

export const RECENTS_KEY = "kenn-forge-palette-recents";
export const MAX_ITEMS = 8;
const STALE_MS = 30 * 24 * 60 * 60 * 1000;

type RecentItem = RecentsState["items"][number];

const EPOCH = new Date(0).toISOString();

function emptyState(): RecentsState {
  return { version: 1, items: [] };
}

let invalidRecents = false;
const recents = visitSetting<RecentsState | null>(RECENTS_KEY, null, {
  parse(text) {
    try {
      const parsed: unknown = JSON.parse(text);
      if (
        parsed &&
        typeof parsed === "object" &&
        (parsed as { version?: unknown }).version === 1 &&
        Array.isArray((parsed as { items?: unknown }).items)
      ) {
        return { version: 1, items: normalizeItems((parsed as { items: unknown[] }).items) };
      }
    } catch {
      // Replace corrupt data with an empty state, as before.
    }
    invalidRecents = true;
    return undefined;
  },
  format: (value) => JSON.stringify(value),
});

function safeSet(value: RecentsState): void {
  recents.set(value);
}

function isPersistedItem(
  value: unknown,
): value is { kind: unknown; ref: unknown; lastSelectedAt: unknown; title?: unknown; state?: unknown } {
  return typeof value === "object" && value !== null;
}

function normalizeTimestamp(value: unknown): string {
  if (typeof value !== "string") return EPOCH;
  // Reject strings that don't parse as a real date so consumers that sort or
  // diff by lastSelectedAt never see NaN. pruneStale also needs this — it
  // filters by Number.isNaN but only after the value has already round-tripped
  // through a write call.
  return Number.isNaN(Date.parse(value)) ? EPOCH : value;
}

function isValidRoutedItemRef(kind: "pr" | "issue", value: unknown): value is RoutedItemRef {
  if (typeof value !== "object" || value === null) return false;
  const r = value as Record<string, unknown>;
  if (r.itemType !== kind) return false;
  if (typeof r.provider !== "string") return false;
  if (typeof r.owner !== "string") return false;
  if (typeof r.name !== "string") return false;
  if (typeof r.repoPath !== "string") return false;
  if (typeof r.number !== "number" || !Number.isFinite(r.number)) return false;
  if (r.platformHost !== undefined && typeof r.platformHost !== "string") {
    return false;
  }
  return true;
}

function normalizeItems(rawItems: unknown[]): RecentItem[] {
  const normalized: RecentItem[] = [];
  for (const raw of rawItems) {
    if (!isPersistedItem(raw)) continue;
    if (raw.kind !== "pr" && raw.kind !== "issue") continue;
    // Validate the ref shape before keeping the item — a corrupt or
    // hand-edited entry like { kind: "pr", ref: null, ... } would
    // otherwise crash the palette every time it opens.
    if (!isValidRoutedItemRef(raw.kind, raw.ref)) continue;
    const title = typeof raw.title === "string" && raw.title.trim() !== "" ? raw.title : undefined;
    const state = typeof raw.state === "string" && raw.state.trim() !== "" ? raw.state : undefined;
    normalized.push({
      kind: raw.kind,
      ref: raw.ref,
      lastSelectedAt: normalizeTimestamp(raw.lastSelectedAt),
      ...(title !== undefined ? { title } : {}),
      ...(state !== undefined ? { state } : {}),
    });
  }
  return uniqueRecents(normalized);
}

function uniqueRecents(items: RecentItem[]): RecentItem[] {
  // Selections are newest first. After a rename two paths can resolve to the same row.
  return items.filter(({ ref }, i) => items.findIndex((item) => sameRecent(item.ref, ref)) === i);
}

export function readRecents(): RecentsState {
  invalidRecents = false;
  const state = recents.value;
  if (invalidRecents) safeSet(emptyState());
  return state ? { version: 1, items: normalizeItems(state.items) } : emptyState();
}

export function recentRef(ref: RoutedItemRef, item?: PullRequest | Issue): RoutedItemRef {
  if (!item) return ref;
  const { owner, name, repo_path: repoPath } = item.repo;
  return { ...ref, owner, name, repoPath, repositoryKey: repositoryKeyFromWire(item.repo) };
}

export function recentItemState(item: PullRequest | Issue): string {
  return item.State === "open" && "IsDraft" in item && item.IsDraft ? "draft" : item.State.toLowerCase();
}

export function refreshRecents(find: (recent: RecentItem) => PullRequest | Issue | undefined): RecentsState {
  const state = readRecents();
  for (const recent of state.items) {
    const item = find(recent);
    if (!item) continue;
    recent.ref = recentRef(recent.ref, item);
    recent.title = item.Title;
    recent.state = recentItemState(item);
  }
  state.items = uniqueRecents(state.items);
  safeSet(state);
  return state;
}

export function sameRecent(a: RoutedItemRef, b: RoutedItemRef): boolean {
  if (a.itemType !== b.itemType || a.number !== b.number || a.provider !== b.provider) return false;
  if ((a.platformHost ?? "") !== (b.platformHost ?? "")) return false;
  return a.repositoryKey && b.repositoryKey
    ? sameRepositoryKey(a.repositoryKey, b.repositoryKey)
    : a.repoPath === b.repoPath;
}

export interface RecentItemMeta {
  title?: string | undefined;
  state?: string | undefined;
}

export function writeRecent(kind: "pr" | "issue", ref: RoutedItemRef, meta?: RecentItemMeta): void {
  const state = readRecents();
  const existing = state.items.find((item) => sameRecent(item.ref, ref));
  const filtered = state.items.filter((item) => !sameRecent(item.ref, ref));
  const title = meta?.title?.trim() || existing?.title || undefined;
  const itemState = meta?.state?.trim() || existing?.state || undefined;
  filtered.unshift({
    kind,
    ref,
    lastSelectedAt: new Date().toISOString(),
    ...(title !== undefined ? { title } : {}),
    ...(itemState !== undefined ? { state: itemState } : {}),
  });
  if (filtered.length > MAX_ITEMS) filtered.length = MAX_ITEMS;
  safeSet({ version: 1, items: filtered });
}

export function pruneRecents(filter: (item: RecentItem) => boolean): void {
  const state = readRecents();
  safeSet({ version: 1, items: state.items.filter(filter) });
}

export function pruneStale(now: Date = new Date()): void {
  const cutoff = now.getTime() - STALE_MS;
  pruneRecents((item) => {
    const at = new Date(item.lastSelectedAt).getTime();
    if (Number.isNaN(at)) return false;
    return at >= cutoff;
  });
}
