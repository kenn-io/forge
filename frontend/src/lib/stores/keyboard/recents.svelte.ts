import { visitSetting } from "../visit-setting.js";

import { repositoryKeyFromWire, sameRepositoryKey } from "../../api/repository-key.js";
import type { Issue, PullRequest } from "../../api/types.js";
import type { PaletteItemMatches } from "./palette-items.js";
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
  const keys = items.map(({ kind, ref }) => dedupeKey(kind, ref));
  return items.filter((_, i) => keys.indexOf(keys[i]!) === i);
}

export function readRecents(): RecentsState {
  invalidRecents = false;
  const state = recents.value;
  if (invalidRecents) safeSet(emptyState());
  return state ? { version: 1, items: normalizeItems(state.items) } : emptyState();
}

export function refMatchesItem(ref: RoutedItemRef, item: PullRequest | Issue): boolean {
  return (
    ref.number === item.Number &&
    ref.provider === item.repo.provider &&
    (ref.platformHost ?? "") === (item.repo.platform_host ?? "") &&
    (ref.repositoryKey
      ? sameRepositoryKey(ref.repositoryKey, repositoryKeyFromWire(item.repo))
      : ref.repoPath === item.repo.repo_path)
  );
}

export function recentItemState(item: PullRequest | Issue): string {
  return item.State === "open" && "IsDraft" in item && item.IsDraft ? "draft" : item.State.toLowerCase();
}

export function refreshRecents(matches: PaletteItemMatches): RecentsState {
  const state = readRecents();
  for (const recent of state.items) {
    const rows = recent.kind === "pr" ? matches.pulls : matches.issues;
    const item = rows.find((row) => refMatchesItem(recent.ref, row));
    if (!item) continue;
    const { owner, name, repo_path: repoPath } = item.repo;
    recent.ref = { ...recent.ref, owner, name, repoPath, repositoryKey: repositoryKeyFromWire(item.repo) };
    recent.title = item.Title;
    recent.state = recentItemState(item);
  }
  state.items = uniqueRecents(state.items);
  safeSet(state);
  return state;
}

function dedupeKey(kind: "pr" | "issue", ref: RoutedItemRef): string {
  return `${kind}|${ref.provider}|${ref.platformHost ?? ""}|${ref.repoPath}|${ref.number}`;
}

export interface RecentItemMeta {
  title?: string | undefined;
  state?: string | undefined;
}

export function writeRecent(kind: "pr" | "issue", ref: RoutedItemRef, meta?: RecentItemMeta): void {
  const state = readRecents();
  const key = dedupeKey(kind, ref);
  const existing = state.items.find((item) => dedupeKey(item.kind, item.ref) === key);
  const filtered = state.items.filter((item) => dedupeKey(item.kind, item.ref) !== key);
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
