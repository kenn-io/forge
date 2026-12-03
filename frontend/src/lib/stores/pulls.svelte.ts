import { createListPaging } from "./list-paging.svelte.js";
import { untrack } from "svelte";
import { Effect } from "effect";
import { reuseUnchanged } from "../utils/reuse-unchanged.js";
import { executeGeneratedApiRequest, GeneratedApi } from "../api/generated-api.js";
import { TransientTransportError, type ApiProblemError } from "../api/effect-errors.js";
import { retryIdempotentRead } from "../api/retry-policy.js";
import { GeneratedProblemResponse } from "../api/runtime.js";
import type { PullRequest, PullsParams, UnsetStarredParams } from "../api/types.js";
import type { VisiblePullRef } from "../api/generated/models/visiblePullRef.js";
import type { AppRuntime } from "../app/runtime.js";
import { searchEmptyReporter } from "../app/telemetry.js";
import {
  providerDefaultHost,
  providerRouteParams,
  type ProviderRouteRef,
  providerHostRouteParams,
  providerUsesHostRoute,
} from "../api/provider-routes.js";
import {
  cycleFilterInSections,
  PULL_ATTRIBUTE_SECTIONS,
  pullMatchesAttributeFilters,
  toggleFilterInSections,
  type PullAttributeFilter,
} from "../utils/pull-attributes.js";
import { PULL_MENU_ATTRIBUTES } from "../components/shared/list-filter-menus.js";
import {
  cycleLabelFilter as cycleLabel,
  labelFilterKey,
  labelFilterParams,
  type LabelFilterEntry,
  type LabelFilters,
} from "../utils/label-filter.js";
import { showFlash } from "./flash.svelte.js";
import { PullsWorkflow, type FetchPullResult } from "./pulls-workflow.js";
import { ProviderMutations, providerMutationFailureMessage } from "./ordered-mutations.js";
import { providerItemKey, providerMutationKey } from "./provider-key.js";
import { nextWorkspaceLifecycleTick } from "./workspace-create-pending.svelte.js";
import type { TriFilter } from "../utils/tri-filter.js";
import { readInvolvesMeFilter, writeInvolvesMeFilter } from "./involves-me-filter.js";
import { readUnassignedFilter, writeUnassignedFilter } from "./unassigned-filter.js";
import { repoIdentityKey } from "../utils/repo-label.js";

import { groupPullStacks, type PullSidebarRow } from "../utils/pull-stack-tree.js";
import { repositoryKeyFromWire } from "../api/repository-key.js";

export type { FetchPullResult } from "./pulls-workflow.js";

export interface PullSelection {
  provider: string;
  platformHost?: string | undefined;
  owner: string;
  name: string;
  repoPath: string;
  number: number;
}

type PullIdentityRef = ProviderRouteRef;

export interface PullsStoreOptions {
  runtime: AppRuntime;
  getGlobalRepo?: () => string | undefined;
  getGroupByRepo?: () => boolean;
  optimisticDetailStarUpdate?: (ref: ProviderRouteRef, number: number, starred: boolean, envelopeTick: number) => void;
}

/** Rows of one repository added by each read at the edge of its group. */
const REPO_GROUP_PAGE_SIZE = 200;
/** Rows on each side of the opened pull request that a visible-set refresh covers. */
const VISIBLE_REFRESH_RADIUS = 50;
function visiblePullRef(ref: ProviderRouteRef, number: number): VisiblePullRef {
  return {
    provider: ref.provider,
    ...(ref.platformHost && { platform_host: ref.platformHost }),
    owner: ref.owner,
    name: ref.name,
    number,
  };
}

function apiErrorMessage(error: { detail?: string; title?: string }, fallback: string): string {
  return error.detail ?? error.title ?? fallback;
}

function readErrorMessage(error: ApiProblemError | TransientTransportError): string {
  if (error._tag === "ApiProblemError") {
    return apiErrorMessage(error.problem, "failed to load pulls");
  }
  return "Could not reach Kenn Forge";
}

/** How the PR list shows each pull request: two-line rows, or one-line table rows like Activity's. */
export type PullListLayout = "rows" | "table";

/** The parts of a PR table row a person can hide. The title, number, and merge state always show. */
export const PULL_TABLE_PARTS = ["repo", "author", "labels", "ci", "review", "stack", "star", "when"] as const;
export type PullTablePart = (typeof PULL_TABLE_PARTS)[number];

export const PULL_FILTERS_STORAGE_KEY = "kenn-forge:filters:pulls";

const VALID_PULL_STATES = new Set(["open", "closed", "all"]);
const VALID_PULL_ATTRIBUTES = new Set<string>(PULL_MENU_ATTRIBUTES);

interface PersistedPullFilters {
  readonly state: string;
  readonly starred: boolean;
  readonly attributes: PullAttributeFilter[];
  readonly labels: LabelFilters;
}

function normalizePersistedAttributes(value: unknown): PullAttributeFilter[] {
  if (!Array.isArray(value)) return [];
  let result: PullAttributeFilter[] = [];
  for (const item of value) {
    if (typeof item !== "string" || !VALID_PULL_ATTRIBUTES.has(item)) continue;
    const filter = item as PullAttributeFilter;
    const siblings = PULL_ATTRIBUTE_SECTIONS.find((section) => section.includes(filter)) ?? [];
    result = [...result.filter((existing) => !siblings.includes(existing)), filter];
  }
  return result;
}

function normalizePersistedLabels(value: unknown): LabelFilters {
  const filters = new Map<string, LabelFilterEntry>();
  if (!Array.isArray(value)) return filters;
  for (const item of value) {
    if (typeof item !== "object" || item === null) continue;
    const { name, mode } = item as Record<string, unknown>;
    if (typeof name === "string" && name.trim() !== "" && (mode === "require" || mode === "exclude")) {
      filters.set(labelFilterKey(name), { name, mode });
    }
  }
  return filters;
}

function readPullFilters(): PersistedPullFilters {
  const defaults: PersistedPullFilters = {
    state: "open",
    starred: false,
    attributes: [],
    labels: new Map(),
  };
  try {
    const raw: unknown = JSON.parse(localStorage.getItem(PULL_FILTERS_STORAGE_KEY) ?? "null");
    if (typeof raw !== "object" || raw === null) return defaults;
    const candidate = raw as Record<string, unknown>;
    return {
      state:
        typeof candidate.state === "string" && VALID_PULL_STATES.has(candidate.state)
          ? candidate.state
          : defaults.state,
      starred: candidate.starred === true,
      attributes: normalizePersistedAttributes(candidate.attributes),
      labels: normalizePersistedLabels(candidate.labels),
    };
  } catch {
    return defaults;
  }
}

function writePullFilters(filters: PersistedPullFilters): void {
  try {
    const hasCustomState = filters.state !== "open" && VALID_PULL_STATES.has(filters.state);
    if (!hasCustomState && !filters.starred && filters.attributes.length === 0 && filters.labels.size === 0) {
      localStorage.removeItem(PULL_FILTERS_STORAGE_KEY);
      return;
    }
    localStorage.setItem(
      PULL_FILTERS_STORAGE_KEY,
      JSON.stringify({
        ...(hasCustomState && { state: filters.state }),
        ...(filters.starred && { starred: true }),
        ...(filters.attributes.length > 0 && { attributes: filters.attributes }),
        ...(filters.labels.size > 0 && { labels: [...filters.labels.values()] }),
      }),
    );
  } catch {
    // Keep the view usable when browser storage is unavailable.
  }
}

export function createPullsStore(opts: PullsStoreOptions) {
  const runtime = opts.runtime;
  const getGlobalRepo = opts.getGlobalRepo ?? (() => undefined);
  const getGroupByRepo = opts.getGroupByRepo ?? (() => false);

  const STACK_TREE_KEY = "kenn-forge:pullStackTree";
  let stackTree = $state(readStackTree());
  let selectionVersion = $state(0);
  let stackExpansion = $state<Record<string, { expanded: boolean; selectionVersion: number }>>({});

  function readStackTree(): boolean {
    try {
      return localStorage.getItem(STACK_TREE_KEY) === "1";
    } catch {
      return false;
    }
  }

  function getStackTree(): boolean {
    return stackTree;
  }

  function setStackTree(value: boolean): void {
    stackTree = value;
    try {
      localStorage.setItem(STACK_TREE_KEY, value ? "1" : "0");
    } catch {
      // Keep the view usable when browser storage is unavailable.
    }
  }

  // A per-browser display choice, like the theme: Settings > Appearance sets it.
  const LIST_LAYOUT_KEY = "kenn-forge:pullListLayout";
  let listLayout = $state<PullListLayout>(readListLayout());

  function readListLayout(): PullListLayout {
    try {
      return localStorage.getItem(LIST_LAYOUT_KEY) === "table" ? "table" : "rows";
    } catch {
      return "rows";
    }
  }

  function getListLayout(): PullListLayout {
    return listLayout;
  }

  function setListLayout(value: PullListLayout): void {
    listLayout = value;
    try {
      localStorage.setItem(LIST_LAYOUT_KEY, value);
    } catch {
      // Keep the view usable when browser storage is unavailable.
    }
  }

  // The hidden parts are stored, so a part added later shows until someone hides it.
  const TABLE_HIDDEN_PARTS_KEY = "kenn-forge:pullTableHiddenParts";
  let tableHiddenParts = $state<PullTablePart[]>(readTableHiddenParts());

  function readTableHiddenParts(): PullTablePart[] {
    try {
      const stored: unknown = JSON.parse(localStorage.getItem(TABLE_HIDDEN_PARTS_KEY) ?? "[]");
      return Array.isArray(stored) ? PULL_TABLE_PARTS.filter((part) => stored.includes(part)) : [];
    } catch {
      return [];
    }
  }

  function isTablePartShown(part: PullTablePart): boolean {
    return !tableHiddenParts.includes(part);
  }

  function setTablePartShown(part: PullTablePart, shown: boolean): void {
    tableHiddenParts = PULL_TABLE_PARTS.filter((candidate) =>
      candidate === part ? !shown : tableHiddenParts.includes(candidate),
    );
    try {
      localStorage.setItem(TABLE_HIDDEN_PARTS_KEY, JSON.stringify(tableHiddenParts));
    } catch {
      // Keep the view usable when browser storage is unavailable.
    }
  }

  function toggleStack(key: string, expanded: boolean): void {
    stackExpansion[key] = { expanded: !expanded, selectionVersion };
  }

  function getSidebarRows(items: PullRequest[]): PullSidebarRow[] {
    if (!stackTree) return items.map((pr) => ({ pr, depth: 0, stackKey: "", memberCount: 0, expanded: false }));
    return groupPullStacks(items).flatMap(({ key, members }) => {
      const override = stackExpansion[key];
      const selection = selectedPR;
      const selectedChild = selection !== null && members.slice(1).some((pr) => pullMatchesSelection(pr, selection));
      const expanded =
        override?.expanded === true || (selectedChild && override?.selectionVersion !== selectionVersion);
      return (expanded ? members : members.slice(0, 1)).map((pr, index) => ({
        pr,
        depth: index,
        stackKey: key,
        memberCount: index === 0 && pr.stack ? members.length : 0,
        expanded,
      }));
    });
  }

  // --- state ---

  const persistedFilters = readPullFilters();

  // List responses are only ever replaced, never mutated, so skip deep proxies.
  let listRows = $state.raw<PullRequest[]>([]);
  // Repository groups that navigation read past the list page. Each holds the
  // first rows of one repository under the list's filters.
  type RepoRead = { rows: PullRequest[]; complete: boolean };
  let repoReads = $state.raw<ReadonlyMap<string, RepoRead>>(new Map());
  let listFilters: string | undefined;
  // The flat list can't place these rows: unread rows of other repositories sit before them.
  const pulls = $derived.by(() => {
    if (repoReads.size === 0 || !getGroupByRepo()) return listRows;
    const listed = new Set(listRows.map((pr) => pr.ID));
    return [...listRows, ...[...repoReads.values()].flatMap(({ rows }) => rows.filter((pr) => !listed.has(pr.ID)))];
  });
  let loading = $state(false);
  let listCapped = $state(false);
  let storeError = $state<string | null>(null);
  let attributeFilters = $state<PullAttributeFilter[]>(persistedFilters.attributes);
  let labelFilters = $state.raw<LabelFilters>(persistedFilters.labels);
  let filterStarred = $state(persistedFilters.starred);
  let involvesMe = $state(readInvolvesMeFilter("pulls"));
  let unassigned = $state(readUnassignedFilter("pulls"));
  let filterState = $state<string>(persistedFilters.state);
  let searchQuery = $state<string | undefined>(undefined);
  let selectedPR = $state<PullSelection | null>(null);
  type NavigationPress = { step: 1 | -1; done: (() => void) | undefined };
  type PendingNavigation = { version: number; filters: string; presses: NavigationPress[] };
  let pendingNavigation: PendingNavigation | undefined;
  let listedVersion: number | undefined; // The selection that a later page may have dropped.
  let activeListParams: PullsParams | undefined;
  let titleSearchNeeded = $state(false);
  const paging = createListPaging(true);

  function persistFilters(): void {
    writePullFilters({
      state: filterState,
      starred: filterStarred,
      attributes: attributeFilters,
      labels: labelFilters,
    });
  }

  // --- reads ---

  function getPulls(): PullRequest[] {
    return pulls;
  }

  // The server applies every filter before its limit, so each page it returns
  // already matches. The browser checks loaded rows against the PR conditions
  // again only so rows from an earlier query never show while a refresh for new
  // filters fails. Labels are left to the server, which matches them with full
  // Unicode case folding.
  const filteredPulls = $derived(
    attributeFilters.length === 0 ? pulls : pulls.filter((pr) => pullMatchesAttributeFilters(pr, attributeFilters)),
  );

  function getFilteredPulls(): PullRequest[] {
    return filteredPulls;
  }

  function isLoading(): boolean {
    return loading;
  }

  function isListCapped(): boolean {
    return listCapped;
  }

  function getError(): string | null {
    return storeError;
  }

  function getSelectedPR(): PullSelection | null {
    return selectedPR;
  }

  function pullRepoKey(pr: PullRequest): string {
    return repoIdentityKey({
      provider: pr.repo.provider,
      platformHost: pr.repo.platform_host,
      repositoryKey: repositoryKeyFromWire(pr.repo),
      owner: pr.repo.owner,
      name: pr.repo.name,
      repoPath: pr.repo.repo_path,
    });
  }

  function pullRef(pr: PullRequest): PullIdentityRef {
    return {
      provider: pr.repo.provider,
      platformHost: pr.repo.platform_host,
      owner: pr.repo.owner,
      name: pr.repo.name,
      repoPath: pr.repo.repo_path,
    };
  }

  function pullMatchesRef(pr: PullRequest, ref: PullIdentityRef, number: number): boolean {
    return (
      pr.Number === number &&
      pr.repo.provider === ref.provider &&
      pr.repo.platform_host === ref.platformHost &&
      pr.repo.repo_path === ref.repoPath &&
      pr.repo.owner === ref.owner &&
      pr.repo.name === ref.name
    );
  }

  function pullMatchesSelection(pr: PullRequest, sel: PullSelection): boolean {
    return pullMatchesRef(pr, sel, sel.number);
  }

  function concretePlatformHost(ref: Pick<PullIdentityRef, "provider" | "platformHost">): string {
    const host = ref.platformHost ?? providerDefaultHost(ref.provider);
    if (!host) throw new Error("pull request missing platform host");
    return host;
  }

  const filteredPullsByRepo = $derived.by(() => {
    const map = new Map<string, PullRequest[]>();
    for (const pr of filteredPulls) {
      const key = pullRepoKey(pr);
      const existing = map.get(key);
      if (existing !== undefined) {
        existing.push(pr);
      } else {
        map.set(key, [pr]);
      }
    }
    return map;
  });

  /** Groups pulls by full provider identity into a Map. */
  function pullsByRepo(): Map<string, PullRequest[]> {
    return filteredPullsByRepo;
  }

  function getAttributeFilters(): PullAttributeFilter[] {
    return attributeFilters;
  }

  function getLabelFilters(): LabelFilters {
    return labelFilters;
  }

  function getFilterStarred(): boolean {
    return filterStarred;
  }

  function setFilterStarred(v: boolean): void {
    filterStarred = v;
    persistFilters();
  }

  function getInvolvesMe(): TriFilter {
    return involvesMe;
  }

  function setInvolvesMe(value: TriFilter): void {
    involvesMe = value;
    writeInvolvesMeFilter("pulls", value);
  }

  function getUnassigned(): TriFilter {
    return unassigned;
  }

  function setUnassigned(value: TriFilter): void {
    unassigned = value;
    writeUnassignedFilter("pulls", value);
  }

  function getFilterState(): string {
    return filterState;
  }

  function setFilterState(s: string): void {
    filterState = s;
    persistFilters();
  }

  /** Returns PRs in display order: grouped by repo or flat chronological. */
  const displayOrderPulls = $derived(getDisplayGroups().flatMap((items) => getSidebarRows(items).map((row) => row.pr)));

  function getDisplayOrderPRs(): PullRequest[] {
    return displayOrderPulls;
  }

  function getDisplayGroups(): PullRequest[][] {
    return getGroupByRepo() ? [...pullsByRepo().values()] : [getFilteredPulls()];
  }

  function getNavigationIndex(list: PullRequest[], selection: PullSelection): number {
    const index = list.findIndex((pr) => pullMatchesSelection(pr, selection));
    if (index >= 0 || !stackTree) return index;
    // A manually hidden child keeps its detail open; use its visible root as the cursor.
    const group = getDisplayGroups().find((items) => items.some((pr) => pullMatchesSelection(pr, selection)));
    const stack =
      group && groupPullStacks(group).find(({ members }) => members.some((pr) => pullMatchesSelection(pr, selection)));
    return stack ? list.findIndex((pr) => pr.ID === stack.members[0]?.ID) : -1;
  }

  /**
   * What to read before the next move: nothing, more of one repository's group
   * (named by a loaded member), or more of the whole list.
   */
  function neededNavigationRead(step: 1 | -1): { member?: PullRequest } | undefined {
    const sel = selectedPR;
    if (!listCapped || sel === null) return undefined;
    const grouped = getGroupByRepo();
    const isRead = (pr: PullRequest) => repoReads.get(pullRepoKey(pr))?.complete === true;
    const list = getDisplayOrderPRs();
    const idx = getNavigationIndex(list, sel);
    const current = list[idx];
    if (current === undefined) {
      if (getPulls().some((pull) => pullMatchesSelection(pull, sel))) return undefined;
      // Only a repository already on the list page has a known place among the groups.
      const member = grouped ? getPulls().find((pr) => pullMatchesRef(pr, sel, pr.Number)) : undefined;
      return member && !isRead(member) ? { member } : {};
    }
    if (idx + step < 0) return undefined;
    const adjacent = list[idx + step];
    const sameGroup = adjacent !== undefined && (!grouped || pullRepoKey(current) === pullRepoKey(adjacent));
    if (sameGroup) return undefined;
    if (!grouped) return {};
    // A group off the list page has unknown groups before it.
    if ((step === -1 || isRead(current)) && !listRows.some((pr) => pullRepoKey(pr) === pullRepoKey(current))) return {};
    // At a group edge, the group that comes first decides the move.
    const member = step === -1 && adjacent !== undefined ? adjacent : current;
    if (!isRead(member)) return { member };
    return adjacent === undefined ? {} : undefined;
  }

  function moveLoadedSelection(step: 1 | -1): void {
    const sel = selectedPR;
    const list = getDisplayOrderPRs();
    const idx = sel === null ? (step === 1 ? 0 : list.length - 1) : getNavigationIndex(list, sel) + step;
    const next = sel !== null && step === -1 && idx < 0 ? undefined : list[idx];
    if (next !== undefined) selectPRFromPull(next);
  }

  function moveForPending(pending: PendingNavigation, step: 1 | -1, move = true): void {
    if (move) moveLoadedSelection(step);
    pending.version = selectionVersion;
  }

  /** False once the selection or the list filters change under a pending move. */
  function navigationGuard(pending: PendingNavigation): () => boolean {
    const key = () => filtersKey(listQuery(activeListParams));
    return () => selectedPR !== null && selectionVersion === pending.version && key() === pending.filters;
  }

  function filtersKey({ limit: _limit, offset: _offset, ...filters }: PullsParams): string {
    return JSON.stringify(filters);
  }

  function readForNavigation(query: PullsParams) {
    return executeGeneratedApiRequest("GET /pulls for navigation", (client, signal) =>
      client.PullRequestsService.listPulls(query, { signal }),
    ).pipe(
      retryIdempotentRead,
      Effect.map((result) => result ?? []),
      Effect.tapError((failure) =>
        Effect.sync(() => {
          storeError = readErrorMessage(failure);
        }),
      ),
    );
  }

  function navigationSelectionMatches(selection: PullSelection) {
    const { limit: _limit, offset: _offset, ...query } = listQuery(activeListParams);
    if (query.numbers && !query.numbers.includes(selection.number)) return Effect.succeed(undefined);
    return readForNavigation({ ...query, numbers: [selection.number] }).pipe(
      Effect.map((result) => result.find((pull) => pullMatchesSelection(pull, selection))),
    );
  }

  function readRepoGroup(member: PullRequest, extra = REPO_GROUP_PAGE_SIZE) {
    return Effect.suspend(() => {
      const key = pullRepoKey(member);
      const base = listRows;
      const { offset: _offset, limit: _limit, ...query } = listQuery(activeListParams);
      const limit = getPulls().filter((pr) => pullRepoKey(pr) === key).length + extra;
      const repo = `${member.repo.provider}|${member.repo.platform_host}/${member.repo.repo_path}`;
      const workspaceFilter = query.attributes
        ?.split(",")
        .some((attribute) => attribute === "has_workspace" || attribute === "no_workspace");
      return readForNavigation({ ...query, repo, ...(!workspaceFilter && { limit }) }).pipe(
        Effect.map((rows) => {
          // A list that changed during the read makes these rows stale.
          if (listRows !== base || filtersKey(listQuery(activeListParams)) !== filtersKey(query)) return;
          repoReads = new Map(repoReads).set(key, {
            rows: [...rows],
            complete: workspaceFilter === true || rows.length < limit,
          });
        }),
      );
    });
  }

  /** Rereads shown repository groups at their loaded length after a new list page. */
  function refreshRepoGroups() {
    return Effect.suspend(() => {
      const groups = getGroupByRepo() ? [...repoReads.values()] : [];
      return Effect.forEach(
        groups,
        ({ rows }) =>
          Effect.gen(function* () {
            const member = rows[0];
            if (!member) return;
            const selection = selectedPR;
            const keepSelected = selection !== null && rows.some((row) => pullMatchesSelection(row, selection));
            yield* readRepoGroup(member, 0);
            let group = repoReads.get(pullRepoKey(member));
            while (
              keepSelected &&
              selectedPR === selection &&
              group &&
              !group.complete &&
              !group.rows.some((row) => pullMatchesSelection(row, selection))
            ) {
              const previous = group;
              yield* readRepoGroup(member);
              group = repoReads.get(pullRepoKey(member));
              if (group === previous) break;
            }
          }),
        { discard: true },
      );
    });
  }

  function loadMoreForNavigation() {
    return Effect.gen(function* () {
      if (activeListParams?.limit !== undefined) {
        const { limit: _limit, ...params } = activeListParams;
        activeListParams = params;
      }
      // Doubling keeps the rows reread for a deep pull proportional to its position.
      paging.loadMore(listCapped, paging.getLimit());
      yield* loadPullsEffect();
    });
  }

  function drainNavigation(pending: PendingNavigation) {
    const current = navigationGuard(pending);
    return Effect.gen(function* () {
      // Presses made while rows load join this array and are handled here in order.
      for (const { step, done } of pending.presses) {
        const selection = selectedPR;
        if (selection !== null && !getPulls().some((pull) => pullMatchesSelection(pull, selection))) {
          const matches = yield* navigationSelectionMatches(selection);
          if (!current()) return;
          if (!matches) {
            moveForPending(pending, step, listedVersion === pending.version);
            done?.();
            continue;
          }
          if (
            getGroupByRepo() &&
            !listRows.some((pull) => pullMatchesRef(pull, selection, pull.Number)) &&
            filtersKey(listQuery(activeListParams)) === listFilters
          )
            yield* readRepoGroup(matches);
        }
        while (current()) {
          const needed = neededNavigationRead(step);
          if (needed === undefined) break;
          // A group read needs the list page for the same filters under it.
          if (needed.member && filtersKey(listQuery(activeListParams)) === listFilters) {
            yield* readRepoGroup(needed.member);
          } else {
            yield* loadMoreForNavigation();
          }
        }
        if (!current()) return;
        moveForPending(pending, step);
        done?.();
      }
    }).pipe(
      Effect.ensuring(
        Effect.sync(() => {
          if (pendingNavigation === pending) pendingNavigation = undefined;
        }),
      ),
    );
  }

  function moveSelection(step: 1 | -1, done?: () => void): void {
    const filters = filtersKey(listQuery(activeListParams));
    if (
      pendingNavigation?.version === selectionVersion &&
      pendingNavigation.filters === filters &&
      selectedPR !== null
    ) {
      pendingNavigation.presses.push({ step, done });
      return;
    }
    if (neededNavigationRead(step) === undefined) {
      moveLoadedSelection(step);
      done?.();
      return;
    }
    pendingNavigation = { version: selectionVersion, filters, presses: [{ step, done }] };
    runtime.runCommand(drainNavigation(pendingNavigation), {
      operation: "load pull requests for navigation",
      safeContext: {},
      onFailure: (failure) => showFlash(readErrorMessage(failure), { tone: "danger" }),
    });
  }

  function selectNextPR(done?: () => void): void {
    moveSelection(1, done);
  }

  function selectPrevPR(done?: () => void): void {
    moveSelection(-1, done);
  }

  // --- writes ---

  function applyAttributeFilters(next: PullAttributeFilter[]): void {
    attributeFilters = next;
    persistFilters();
    loadPulls(activeListParams);
  }

  function toggleAttributeFilter(filter: PullAttributeFilter): void {
    applyAttributeFilters(toggleFilterInSections(PULL_ATTRIBUTE_SECTIONS, attributeFilters, filter));
  }

  /** Cycles an attribute through off, required, and its opposite. */
  function cycleAttributeFilter(filter: PullAttributeFilter, opposite: PullAttributeFilter): void {
    applyAttributeFilters(cycleFilterInSections(PULL_ATTRIBUTE_SECTIONS, attributeFilters, filter, opposite));
  }

  function cycleLabelFilter(name: string): void {
    labelFilters = cycleLabel(labelFilters, name);
    persistFilters();
    loadPulls(activeListParams);
  }

  function clearLabelFilters(): void {
    if (labelFilters.size === 0) return;
    labelFilters = new Map();
    persistFilters();
    loadPulls(activeListParams);
  }

  function setAttributeFilters(next: PullAttributeFilter[]): void {
    applyAttributeFilters(next);
  }

  function clearAttributeFilters(): void {
    if (attributeFilters.length > 0) applyAttributeFilters([]);
  }

  function getSearchQuery(): string | undefined {
    return searchQuery;
  }

  const emptySearch = searchEmptyReporter(runtime);
  function setSearchQuery(q: string | undefined): void {
    searchQuery = q;
  }

  function selectPR(
    owner: string,
    name: string,
    number: number,
    provider: string,
    platformHost: string | undefined,
    repoPath: string,
  ): void {
    const selection = {
      provider,
      ...(platformHost && { platformHost }),
      owner,
      name,
      repoPath,
      number,
    };
    const changed = untrack(() => JSON.stringify(selectedPR) !== JSON.stringify(selection));
    // A manual collapse lasts for this visit, not a later navigation back to the same PR.
    if (changed) untrack(() => (selectionVersion += 1));
    selectedPR = selection;
    // After the selection lands, so a stack it expands is in the window.
    if (changed) untrack(() => refreshVisibleAround(selection));
  }

  /**
   * Asks the server to refresh what the user is probably looking at: the
   * opened pull request and the rows around it. The server adds the opened
   * pull request's stack and worktree-linked pull requests, checks them all
   * in batched reads, and syncs only the stale ones.
   */
  // A selection made before the list loads is refreshed again with its rows
  // once they arrive.
  let visibleRefreshAwaitsRows: PullSelection | null = null;

  function refreshVisibleAround(selection: PullSelection): void {
    const rows = displayOrderPulls;
    visibleRefreshAwaitsRows = rows.length === 0 ? selection : null;
    const index = rows.findIndex((pr) => pullMatchesSelection(pr, selection));
    const start = Math.max(0, index - VISIBLE_REFRESH_RADIUS);
    const nearby = rows.slice(start, start + 2 * VISIBLE_REFRESH_RADIUS + 1);
    const body = {
      focus: visiblePullRef(selection, selection.number),
      visible: nearby.map((pr) => visiblePullRef(pullRef(pr), pr.Number)),
    };
    runtime.runCommand(
      executeGeneratedApiRequest("POST visible pull request refresh", (client, signal) =>
        client.PullRequestsService.refreshVisiblePulls(body, { signal }),
      ),
      {
        operation: "refresh visible pull requests",
        safeContext: { visible: body.visible.length },
        onFailure: () => {},
      },
    );
  }

  function selectPRFromPull(pr: PullRequest): void {
    const ref = pullRef(pr);
    selectPR(ref.owner, ref.name, pr.Number, ref.provider, ref.platformHost, ref.repoPath);
  }

  function clearSelection(): void {
    selectedPR = null;
  }

  function optimisticStarUpdate(ref: PullIdentityRef, number: number, starred: boolean): void {
    const apply = (rows: PullRequest[]) =>
      rows.map((pr) => (pullMatchesRef(pr, ref, number) ? { ...pr, Starred: starred } : pr));
    listRows = apply(listRows);
    repoReads = new Map([...repoReads].map(([key, read]) => [key, { ...read, rows: apply(read.rows) }]));
  }

  function togglePRStar(ref: PullIdentityRef, number: number, currentlyStarred: boolean): void {
    const platformHost = concretePlatformHost(ref);
    const starredItem: UnsetStarredParams = {
      item_type: "pr",
      provider: ref.provider,
      platform_host: platformHost,
      owner: ref.owner,
      name: ref.name,
      number,
    };
    const nextStarred = !currentlyStarred;
    const mutationTick = nextWorkspaceLifecycleTick();
    let mutationSettled = false;
    const program = Effect.gen(function* () {
      const mutations = yield* ProviderMutations;
      const commit = (
        currentlyStarred
          ? executeGeneratedApiRequest<void>("DELETE pull request star", (client, signal) =>
              client.SettingsService.unsetStarred(starredItem, { signal }),
            )
          : executeGeneratedApiRequest<void>("PUT pull request star", (client, signal) =>
              client.SettingsService.setStarred(starredItem, { signal }),
            )
      ).pipe(Effect.as(nextStarred));
      const refreshOnStale = executeGeneratedApiRequest(
        "GET pull request after stale list star mutation",
        (client, signal) =>
          providerUsesHostRoute(ref)
            ? client.PullRequestsService.getPullOnHost({ ...providerHostRouteParams(ref), number: number }, { signal })
            : client.PullRequestsService.getPull({ ...providerRouteParams(ref), number: number }, { signal }),
      ).pipe(Effect.map((response) => Boolean(response.merge_request.Starred)));
      yield* mutations.submit({
        key: providerMutationKey(
          "pull",
          { provider: ref.provider, platformHost, owner: ref.owner, name: ref.name, number },
          "star",
        ),
        baseline: currentlyStarred,
        optimistic: nextStarred,
        apply: (starred) =>
          Effect.sync(() => {
            optimisticStarUpdate(ref, number, starred);
            opts.optimisticDetailStarUpdate?.(ref, number, starred, mutationTick);
          }),
        commit,
        refreshOnStale,
      });
      mutationSettled = true;
      const workflow = yield* PullsWorkflow;
      yield* workflow.invalidate(
        providerItemKey({ provider: ref.provider, platformHost, owner: ref.owner, name: ref.name, number }),
      );
      yield* loadPullsEffect();
    });
    runtime.runCommand(program, {
      operation: currentlyStarred ? "unstar pull request from list" : "star pull request from list",
      safeContext: { provider: ref.provider, platformHost, owner: ref.owner, name: ref.name, number },
      onFailure: (failure) => {
        if (mutationSettled) {
          storeError = providerMutationFailureMessage(failure, "failed to refresh pull requests");
          return;
        }
        showFlash(
          providerMutationFailureMessage(failure, currentlyStarred ? "failed to unstar PR" : "failed to star PR"),
          { tone: "danger" },
        );
      },
    });
  }

  function fetchSinglePull(
    owner: string,
    name: string,
    number: number,
    identity: ProviderRouteRef,
    onResult: (result: FetchPullResult) => void,
  ): void {
    const ref = identity;
    const key = providerItemKey({
      provider: ref.provider,
      platformHost: concretePlatformHost(ref),
      owner,
      name,
      number,
    });
    const program = Effect.gen(function* () {
      const api = yield* GeneratedApi;
      const request = Effect.tryPromise({
        try: async (signal): Promise<FetchPullResult> => {
          try {
            const data = providerUsesHostRoute(ref)
              ? await api.client.PullRequestsService.getPullOnHost(
                  { ...providerHostRouteParams(ref), number },
                  { signal },
                )
              : await api.client.PullRequestsService.getPull({ ...providerRouteParams(ref), number }, { signal });
            const pull: PullRequest = {
              ...data.merge_request,
              repo: data.repo,
              platform_host: data.platform_host,
              repo_owner: data.repo_owner,
              repo_name: data.repo_name,
              head_repo_kind: data.head_repo_kind,
              detail_loaded: data.detail_loaded,
              ...(data.detail_fetched_at !== undefined && { detail_fetched_at: data.detail_fetched_at }),
              worktree_links: data.worktree_links,
            };
            return { status: "found", pull };
          } catch (cause) {
            if (cause instanceof GeneratedProblemResponse && cause.problem.status === 404) {
              return { status: "not-found" };
            }
            throw cause;
          }
        },
        catch: (cause) => TransientTransportError.make({ operation: "GET pull request", cause }),
      }).pipe(
        Effect.catch((failure) => {
          const result: FetchPullResult = { status: "error", message: readErrorMessage(failure) };
          return Effect.succeed(result);
        }),
      );
      const workflow = yield* PullsWorkflow;
      const result = yield* workflow.refresh(key, request);
      yield* Effect.sync(() => onResult(result));
    });
    runtime.runCommand(program, {
      operation: "refresh pull request",
      safeContext: { provider: ref.provider, platformHost: concretePlatformHost(ref), owner, name, number },
      onFailure: () => {},
    });
  }

  function invalidatePullRefresh(ref: PullIdentityRef, number: number): void {
    const key = providerItemKey({
      provider: ref.provider,
      platformHost: concretePlatformHost(ref),
      owner: ref.owner,
      name: ref.name,
      number,
    });
    const program = Effect.gen(function* () {
      const workflow = yield* PullsWorkflow;
      yield* workflow.invalidate(key);
    });
    runtime.runCommand(program, {
      operation: "invalidate pull request refresh",
      safeContext: { provider: ref.provider, platformHost: concretePlatformHost(ref), number },
      onFailure: () => {},
    });
  }

  function listQuery(params?: PullsParams): PullsParams {
    const globalRepo = getGlobalRepo();
    const query: PullsParams = {
      state: filterState,
      ...(globalRepo !== undefined && { repo: globalRepo }),
      ...(filterStarred && { starred: true }),
      ...(involvesMe === "require" && { involves_me: true }),
      ...(involvesMe === "exclude" && { not_involves_me: true }),
      ...(unassigned === "require" && { unassigned: true }),
      ...(unassigned === "exclude" && { assigned: true }),
      ...(attributeFilters.length > 0 && { attributes: attributeFilters.join(",") }),
      ...labelFilterParams(labelFilters),
      ...(searchQuery !== undefined && { q: searchQuery }),
      ...params,
    };
    return paging.withLimit(query);
  }

  function applyPage(query: PullsParams, result: readonly PullRequest[], params?: PullsParams): void {
    const selection = selectedPR;
    if (selection !== null && pulls.some((pr) => pullMatchesSelection(pr, selection))) listedVersion = selectionVersion;
    listRows = reuseUnchanged(listRows, result, (item) => item.ID);
    // Groups of the same capped list stay shown until they are reread.
    if (listFilters !== filtersKey(query) || result.length !== query.limit) repoReads = new Map();
    listFilters = filtersKey(query);
    listCapped = query.limit !== undefined && result.length === query.limit;
    titleSearchNeeded =
      listCapped ||
      (query.limit !== undefined &&
        (query.attributes
          ?.split(",")
          .some((attribute) => attribute === "has_workspace" || attribute === "no_workspace") ??
          false));
    paging.apply(query, params);
  }

  function isLoadingMore(): boolean {
    return paging.isLoadingMore();
  }

  function searchTitlesEffect(title: string) {
    const { limit: _limit, offset: _offset, ...query } = listQuery(activeListParams);
    return executeGeneratedApiRequest("GET /pulls title search", (client, signal) =>
      client.PullRequestsService.listPulls({ ...query, title_contains: title, limit: 10 }, { signal }),
    ).pipe(
      retryIdempotentRead,
      Effect.map((result) => result ?? []),
    );
  }

  function loadPullsEffect(params: PullsParams | undefined = activeListParams, options?: { submitted?: boolean }) {
    const query = listQuery(params);
    const reportEmpty = options?.submitted ? emptySearch.submission(query.q) : undefined;
    const read = executeGeneratedApiRequest("GET /pulls", (client, signal) =>
      client.PullRequestsService.listPulls(query, { signal }),
    ).pipe(
      retryIdempotentRead,
      Effect.map((result) => result ?? []),
    );
    return Effect.sync(() => {
      loading = true;
      storeError = null;
    }).pipe(
      Effect.andThen(
        Effect.gen(function* () {
          const workflow = yield* PullsWorkflow;
          return yield* workflow.list(JSON.stringify(query), read);
        }),
      ),
      Effect.tap((result) =>
        Effect.sync(() => {
          applyPage(query, result, params);
          if (result.length === 0) reportEmpty?.();
          loading = false;
          const awaiting = visibleRefreshAwaitsRows;
          if (awaiting !== null && JSON.stringify(awaiting) === untrack(() => JSON.stringify(selectedPR)))
            untrack(() => refreshVisibleAround(awaiting));
        }),
      ),
      Effect.tapError((failure) =>
        Effect.sync(() => {
          storeError = readErrorMessage(failure);
          loading = false;
          paging.rollback(query, params, { detail: storeError, retryable: true });
        }),
      ),
      Effect.tap(refreshRepoGroups),
    );
  }

  function reconcilePullsEffect(params: PullsParams | undefined = activeListParams) {
    return Effect.suspend(() => {
      const query = listQuery(params);
      const read = executeGeneratedApiRequest("GET /pulls after provider event", (client, signal) =>
        client.PullRequestsService.listPulls(query, { signal }),
      ).pipe(
        retryIdempotentRead,
        Effect.map((result) => result ?? []),
      );
      return Effect.gen(function* () {
        const workflow = yield* PullsWorkflow;
        yield* workflow.reconcile(read, (result) => Effect.sync(() => applyPage(query, result, params)));
        yield* refreshRepoGroups();
      });
    });
  }

  function loadPulls(params?: PullsParams, options?: { submitted?: boolean }): void {
    activeListParams = params;
    runtime.runCommand(loadPullsEffect(params, options), {
      operation: "load pull requests",
      safeContext: {},
      onFailure: (failure) => {
        storeError = readErrorMessage(failure);
        loading = false;
      },
    });
  }

  function loadMorePulls(): void {
    if (!paging.loadMore(listCapped)) return;
    loadPulls(activeListParams);
  }

  return {
    getPulls,
    getFilteredPulls,
    isLoading,
    isListCapped,
    needsTitleSearch: () => titleSearchNeeded,
    isLoadingMore,
    getMoreRows: () => paging,
    getError,
    getSelectedPR,
    pullsByRepo,
    getAttributeFilters,
    getLabelFilters,
    getFilterStarred,
    setFilterStarred,
    getInvolvesMe,
    setInvolvesMe,
    getUnassigned,
    setUnassigned,
    getFilterState,
    setFilterState,
    getDisplayOrderPRs,
    getSidebarRows,
    getStackTree,
    setStackTree,
    getListLayout,
    setListLayout,
    isTablePartShown,
    setTablePartShown,
    toggleStack,
    selectNextPR,
    selectPrevPR,
    toggleAttributeFilter,
    cycleAttributeFilter,
    cycleLabelFilter,
    clearLabelFilters,
    clearAttributeFilters,
    setAttributeFilters,
    getSearchQuery,
    setSearchQuery,
    searchTextChanged: emptySearch.textChanged,
    selectPR,
    clearSelection,
    optimisticStarUpdate,
    togglePRStar,
    loadPulls,
    loadMorePulls,
    loadPullsEffect,
    reconcilePullsEffect,
    searchTitlesEffect,
    fetchSinglePull,
    invalidatePullRefresh,
  };
}

export type PullsStore = ReturnType<typeof createPullsStore>;
