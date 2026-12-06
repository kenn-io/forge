import { Schema } from "effect";
import type { WorkspaceListItem } from "./workspace-list-schema.js";

export type WorkspaceListSort = "repo" | "created" | "activity" | "item-activity" | "agent-status";

export interface WorkspaceListDisplayOptions {
  showOrgNames: boolean;
  showDiffStats: boolean;
}

export const workspaceListSortOptions: {
  value: WorkspaceListSort;
  label: string;
  description: string;
}[] = [
  {
    value: "repo",
    label: "Org / repo",
    description: "Group by repository, newest first. Drag workspaces to reorder them.",
  },
  {
    value: "created",
    label: "Created",
    description: "Sort all workspaces by when the workspace was created.",
  },
  {
    value: "activity",
    label: "Activity",
    description: "Sort by latest terminal output, falling back to workspace creation.",
  },
  {
    value: "item-activity",
    label: "Item activity",
    description: "Sort by latest linked PR or issue activity, falling back to workspace creation.",
  },
  {
    value: "agent-status",
    label: "Agent status",
    description: "Group by agent status, with workspaces needing attention first.",
  },
];

export const defaultWorkspaceListSort: WorkspaceListSort = "repo";

export const defaultWorkspaceListDisplayOptions: WorkspaceListDisplayOptions = {
  showOrgNames: true,
  showDiffStats: true,
};

const sortStorageKey = "kenn-forge:workspaceListSort";
const displayStorageKey = "kenn-forge:workspaceListDisplayOptions";
const pinsStorageKey = "kenn-forge:pinnedWorkspaces";
const orderStorageKey = "kenn-forge:workspaceOrder";

const validSorts = new Set<WorkspaceListSort>(workspaceListSortOptions.map((option) => option.value));

// Workspaces waiting on the user come first, then finished ones ready for
// review, then agents still running, then agents waiting on their own
// background work.
export function workspaceAgentStatePriority(state: WorkspaceListItem["agent_state"]): number {
  switch (state) {
    case "approval":
      return 6;
    case "input":
      return 5;
    case "done":
      return 4;
    case "working":
      return 3;
    case "waiting":
      return 2;
    case "idle":
      return 1;
    default:
      return 0;
  }
}

function workspaceAgentStateTimestamp(workspace: WorkspaceListItem): { at: string; label: string } {
  const hookTimestamp = workspace.agent_state_updated_at?.trim();
  if (hookTimestamp) return { at: hookTimestamp, label: "Agent hook" };

  const itemTimestamp = workspace.item_last_activity_at?.trim();
  return itemTimestamp ? { at: itemTimestamp, label: "Item activity" } : { at: workspace.created_at, label: "Created" };
}

export function workspaceListSortTimestamp(
  workspace: WorkspaceListItem,
  sort: WorkspaceListSort,
): { at: string; label: string } | null {
  switch (sort) {
    case "created":
      return { at: workspace.created_at, label: "Created" };
    case "activity":
      return workspace.tmux_last_output_at
        ? { at: workspace.tmux_last_output_at, label: "Terminal activity" }
        : { at: workspace.created_at, label: "Created" };
    case "item-activity":
      return workspace.item_last_activity_at
        ? { at: workspace.item_last_activity_at, label: "Item activity" }
        : { at: workspace.created_at, label: "Created" };
    case "agent-status":
      return workspaceAgentStateTimestamp(workspace);
    default:
      return null;
  }
}

export function workspaceAgentStateSortTime(workspace: WorkspaceListItem): string {
  return workspaceAgentStateTimestamp(workspace).at;
}

function getStorage(): Storage | null {
  try {
    return typeof localStorage === "undefined" ? null : localStorage;
  } catch {
    return null;
  }
}

export function loadPinnedWorkspaces(): readonly string[] {
  try {
    const raw = getStorage()?.getItem(pinsStorageKey);
    return raw ? Schema.decodeUnknownSync(Schema.Array(Schema.String))(JSON.parse(raw)) : [];
  } catch {
    return [];
  }
}

export function savePinnedWorkspaces(keys: readonly string[]): void {
  try {
    getStorage()?.setItem(pinsStorageKey, JSON.stringify(keys));
  } catch {
    // Storage blocked - pins still apply for the current page instance.
  }
}

// Repo groups keep their manual order as one list of workspace row keys:
// only the relative order of a group's members matters, so groups never
// need their own (mutable owner/name) storage key.
export function loadWorkspaceOrder(): readonly string[] {
  try {
    const raw = getStorage()?.getItem(orderStorageKey);
    return raw ? Schema.decodeUnknownSync(Schema.Array(Schema.String))(JSON.parse(raw)) : [];
  } catch {
    return [];
  }
}

export function saveWorkspaceOrder(keys: readonly string[]): void {
  try {
    getStorage()?.setItem(orderStorageKey, JSON.stringify(keys));
  } catch {
    // Storage blocked - the order still applies for the current page instance.
  }
}

/**
 * Orders items by their position in `order`. Items without a position keep
 * their incoming order ahead of placed ones, so new workspaces still appear
 * at the top of a group the user has rearranged.
 */
export function applyManualOrder<T>(items: readonly T[], keyOf: (item: T) => string, order: readonly string[]): T[] {
  if (order.length === 0) return [...items];
  const rank = new Map(order.map((key, index) => [key, index]));
  const unplaced = items.filter((item) => !rank.has(keyOf(item)));
  const placed = items
    .filter((item) => rank.has(keyOf(item)))
    .sort((a, b) => rank.get(keyOf(a))! - rank.get(keyOf(b))!);
  return [...unplaced, ...placed];
}

/**
 * Moves `source` next to `target` in `keys`. Keys for rows a filter hides
 * keep their positions, because the move is relative to a visible neighbor.
 */
export function moveOrderKey(
  keys: readonly string[],
  source: string,
  target: string,
  side: "before" | "after",
): string[] {
  if (source === target) return [...keys];
  const next = keys.filter((key) => key !== source);
  const index = next.indexOf(target);
  if (index < 0) return [...keys];
  next.splice(side === "before" ? index : index + 1, 0, source);
  return next;
}

export function loadWorkspaceListSort(): WorkspaceListSort {
  const storage = getStorage();
  if (!storage) return defaultWorkspaceListSort;

  try {
    const value = storage.getItem(sortStorageKey) as WorkspaceListSort | null;
    return value && validSorts.has(value) ? value : defaultWorkspaceListSort;
  } catch {
    return defaultWorkspaceListSort;
  }
}

export function saveWorkspaceListSort(sort: WorkspaceListSort): void {
  const storage = getStorage();
  if (!storage) return;

  try {
    storage.setItem(sortStorageKey, sort);
  } catch {
    // Storage blocked - the sort still applies for the current page instance.
  }
}

export function loadWorkspaceListDisplayOptions(): WorkspaceListDisplayOptions {
  const storage = getStorage();
  if (!storage) return { ...defaultWorkspaceListDisplayOptions };

  try {
    const raw = storage.getItem(displayStorageKey);
    if (!raw) return { ...defaultWorkspaceListDisplayOptions };

    const value = JSON.parse(raw) as Partial<WorkspaceListDisplayOptions>;
    return {
      showOrgNames:
        typeof value.showOrgNames === "boolean" ? value.showOrgNames : defaultWorkspaceListDisplayOptions.showOrgNames,
      showDiffStats:
        typeof value.showDiffStats === "boolean"
          ? value.showDiffStats
          : defaultWorkspaceListDisplayOptions.showDiffStats,
    };
  } catch {
    return { ...defaultWorkspaceListDisplayOptions };
  }
}

export function saveWorkspaceListDisplayOptions(options: WorkspaceListDisplayOptions): void {
  const storage = getStorage();
  if (!storage) return;

  try {
    storage.setItem(displayStorageKey, JSON.stringify(options));
  } catch {
    // Storage blocked - the display options still apply for this page instance.
  }
}
