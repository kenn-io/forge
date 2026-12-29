import type { Route, DetailTab, getPage } from "../router.svelte.js";
import type { PullSelection } from "../pulls.svelte.js";
import type { IssueSelection } from "../issues.svelte.js";
import type { RoutedItemRef } from "../../routes.js";
import type { KeyboardHandlerResult, KeySpec } from "./keyspec.js";
import type { StoreInstances } from "../../types.js";

export type { KeySpec, StoreInstances };

export type ScopeTag =
  | "global"
  | "view-pulls"
  | "view-issues"
  | "view-worklists"
  | "view-activity"
  | "detail"
  | "detail-pr"
  | "detail-issue";

export interface Context {
  page: ReturnType<typeof getPage>;
  route: Route;
  selectedPR: PullSelection | null;
  selectedIssue: IssueSelection | null;
  isDiffView: boolean;
  detailTab: DetailTab;
  sidebarTargetAvailable: boolean;
}

export interface PreviewBlock {
  title: string;
  subtitle?: string;
  body?: string;
  badge?: string;
}

export interface Action {
  id: string;
  label: string;
  scope: ScopeTag;
  binding: KeySpec | KeySpec[] | null;
  priority: number;
  /** A browse, copy, or merge key, which Settings can turn off. The command stays in the palette. */
  navigation?: true;
  when: (ctx: Context) => boolean;
  visible?: (ctx: Context) => boolean;
  handler: (ctx: Context) => KeyboardHandlerResult;
  preview?: (ctx: Context) => PreviewBlock;
}

export interface CheatsheetEntry {
  id: string;
  label: string;
  binding: KeySpec | KeySpec[];
  scope: ScopeTag;
  conditionBadge?: string;
}

export interface RecentsState {
  version: 1;
  items: Array<{
    kind: "pr" | "issue";
    ref: RoutedItemRef;
    lastSelectedAt: string;
    title?: string;
    state?: string;
  }>;
}
