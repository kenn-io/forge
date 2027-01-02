<script lang="ts">
  import RepoPrivateIcon from "../shared/RepoPrivateIcon.svelte";
  import ItemKindChip from "../shared/ItemKindChip.svelte";
  import ItemStateChip from "../shared/ItemStateChip.svelte";
  import WorkspaceIndicator from "../shared/WorkspaceIndicator.svelte";
  import KbdBadge from "./KbdBadge.svelte";
  import { kbdGlyph } from "./useKbdLabel.js";
  import { Effect } from "effect";
  import { tick, untrack } from "svelte";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import type { AppServices } from "../../app/runtime.js";

  import { matchesEventKey } from "../../utils/keyboardShortcuts.js";
  import type { KeySpec, ModalFrameAction } from "../../stores/keyboard/keyspec.js";
  import { getStores } from "../../context.js";
  import {
    Chip,
    copyToClipboard,
    formatRelativeTime,
    overlayScrollbars,
    SearchByMeaningHint,
    SegmentedControl,
    TextInput,
    isComposingKey,
  } from "@kenn-io/kit-ui";
  import Modal from "../shared/Modal.svelte";
  import type { Issue, PullRequest, RepoCatalog } from "../../api/types.js";
  import { buildIssueRoute, buildPullRequestRoute, buildRepoBrowserRoute, type RoutedItemRef } from "../../routes.js";
  import { canonicalProvider } from "../../api/provider-routes.js";
  import {
    repositoryKeyFromCatalog,
    repositoryKeyFromWire,
    repositoryKeyString,
    sameRepositoryKey,
  } from "../../api/repository-key.js";
  import { RepositoryReads } from "../../api/repository-reads.js";
  import type { DocsAPI } from "../../api/docs/api.js";
  import type { BodySnippet } from "../../api/docs/types.js";
  import { docsHref } from "../../api/docs/route.js";
  import { closePalette, getPaletteInitialQuery, isPaletteOpen } from "../../stores/keyboard/palette-state.svelte.js";
  import { buildContext } from "../../stores/keyboard/context.svelte.js";
  import { getAllActions } from "../../stores/keyboard/registry.svelte.js";
  import { isActionVisible } from "../../stores/keyboard/visibility.js";
  import {
    collectLocalPaletteItems,
    groupResults,
    matchingRepoFilterValues,
    paletteItemKey,
    parseItemNumberQuery,
    parsePaletteQuery,
    rankMixedPaletteItems,
    rankPaletteItems,
    type PaletteRepoEntry,
    type PaletteWorkspaceEntry,
  } from "../../stores/keyboard/palette-search.svelte.js";
  import {
    itemSearchQueryFor,
    loadPaletteWorkspaces,
    loadRecentItems,
    searchPaletteItems,
    type PaletteItemMatches,
  } from "../../stores/keyboard/palette-items.js";
  import {
    pruneStale,
    readRecents,
    recentItemState,
    refreshRecents,
    sameRecent,
    writeRecent,
  } from "../../stores/keyboard/recents.svelte.js";
  import {
    rankByMeaning,
    readSearchMode,
    SEARCH_BY_MEANING_SETTINGS,
    semanticFailureMessage,
    semanticQueryFor,
    writeSearchMode,
    type PaletteSearchMode,
    type SemanticMatches,
  } from "../../stores/keyboard/palette-semantic.js";
  import { getGlobalRepo, setGlobalRepo } from "../../stores/filter.svelte.js";
  import { getWorkspaceRepoCatalog } from "../../stores/workspace-repo-catalog.svelte.js";
  import { providerQualifiedRepoFilterValue } from "../../utils/repo-filter-values.js";
  import { createRecentDetails } from "../../stores/recent-details.js";
  import { showFlash } from "../../stores/flash.svelte.js";
  import { navigate, withBasePath } from "../../stores/router.svelte.js";
  import type { Action, RecentsState } from "../../stores/keyboard/types.js";

  const RECENT_CAP = 8;
  const DOC_SEARCH_DISPLAY_LIMIT = 10;
  // Direct `#number` / numeric lookups hit indexed SQLite paths (<1 ms), so
  // dispatch almost immediately; wait slightly longer on free text to coalesce
  // typing bursts.
  const NUMBER_SEARCH_DEBOUNCE_MS = 20;
  const TEXT_SEARCH_DEBOUNCE_MS = 60;
  const MODE_SEARCH_DEBOUNCE_MS = 150;
  const PULL_PREVIEW_DELAY_MS = 100;
  // Each semantic query embeds the text on the server, so wait for a pause
  // in typing.
  const SEMANTIC_SEARCH_DEBOUNCE_MS = 300;
  const SEARCH_MODE_OPTIONS = [
    { value: "text", label: "Title" },
    { value: "meaning", label: "Meaning", title: "Rank titles, descriptions, and comments by meaning" },
  ];
  const LISTBOX_ID = "palette-results-list";

  interface DocResult {
    kind: "doc";
    folder: string;
    folder_name: string;
    rel_path: string;
    hit_type: "filename" | "body";
    line?: number | undefined;
    snippet?: BodySnippet | undefined;
  }

  type SemanticSearchResult = ({ ok: true } & SemanticMatches) | { ok: false; error: string };

  type DocsSearchResult =
    | { ok: true; rows: DocResult[]; truncated: boolean; warnings?: string[] | undefined }
    | { ok: false; error: string };

  interface Props {
    docsSearch?: DocsAPI["searchAll"] | undefined;
    onOpenDoc?: ((folder: string, relPath: string) => void) | undefined;
    onOpenItem?: ((ref: RoutedItemRef) => void) | undefined;
  }

  let { docsSearch = undefined, onOpenDoc = undefined, onOpenItem = undefined }: Props = $props();

  // getStores() returns undefined when the palette is mounted outside the
  // <Provider> context (notably the unit-test fixture in
  // Palette.svelte.test.ts). In that case the search inputs collapse to empty
  // arrays and the palette still renders so downstream tests can drive the
  // shell without setting up a full app context.
  const stores = getStores() as ReturnType<typeof getStores> | undefined;

  let paletteEl: HTMLDivElement | undefined = $state();
  let query = $state("");
  let highlightIndex = $state(0);
  let highlightMoved = false;
  let refreshed = $state<PaletteItemMatches>({ pulls: [], issues: [] });
  let recents = $state<RecentsState>({ version: 1, items: [] });
  let docsResult = $state<DocsSearchResult | null>(null);
  let modeLoading = $state(false);
  let searchMode = $state<PaletteSearchMode>(readSearchMode());
  let semanticResult = $state<SemanticSearchResult | null>(null);
  let semanticLoading = $state(false);
  let itemSearchMatches = $state.raw<PaletteItemMatches | null>(null);
  let itemSearchError = $state<string | null>(null);
  let itemSearchLoading = $state(false);
  let fetchedWorkspaces = $state<PaletteWorkspaceEntry[]>([]);
  let fetchedRepos = $state.raw<RepoCatalog[]>([]);
  let workspacesLoading = $state(false);
  let workspacesFetchedForOpen = $state(false);
  let workspacesBackgroundFailed = $state(false);
  let workspacesError = $state<string | null>(null);
  let inputEl = $state<HTMLInputElement | undefined>();
  const runtime = getAppRuntime();
  // Outlives each opening, so repeating a search shows its last results while
  // the server answers again.
  const recentSearches = createRecentDetails<PaletteItemMatches>(50);

  const activeRepoFilter = $derived(getGlobalRepo());
  const parsed = $derived(parsePaletteQuery(query));
  const parsedNumber = $derived(parsed.query !== "" ? parseItemNumberQuery(parsed.query) : null);
  const isNumericQuery = $derived(parsedNumber !== null);
  const showSearchModeToggle = $derived(
    parsed.scope === "all" || parsed.scope === "items" || parsed.scope === "pr" || parsed.scope === "issue",
  );
  const scopeBadge = $derived.by(() => {
    switch (parsed.scope) {
      case "command":
        return "Commands";
      case "items":
        return "PRs & Issues";
      case "pr":
        return "PRs";
      case "issue":
        return "Issues";
      case "repo":
        return "Repos";
      case "workspace":
        return "Workspaces";
      default:
        return null;
    }
  });
  const semanticQuery = $derived(semanticQueryFor(searchMode, parsed));

  // Hydrate recents + initial prefix on open and reset state on close.
  $effect(() => {
    if (!isPaletteOpen()) {
      untrack(() => {
        query = "";
        fetchedWorkspaces = [];
        workspacesLoading = false;
        workspacesFetchedForOpen = false;
        workspacesBackgroundFailed = false;
        workspacesError = null;
      });
      return;
    }
    return untrack(() => {
      pruneStale();
      recents = readRecents();
      query = getPaletteInitialQuery();
      refreshed = { pulls: [], issues: [] };
      if (!recents.items.length) return;
      return runtime.runCommand(
        loadRecentItems(recents.items).pipe(
          Effect.tap((matches) =>
            Effect.sync(() =>
              preserveHighlightAround(() => {
                refreshed = matches;
                recents = refreshRecents(({ ref }) => findRecentItem(ref, matches));
              }),
            ),
          ),
        ),
        { operation: "refresh command palette recents", safeContext: {}, onFailure: () => {} },
      ).interrupt;
    });
  });

  const visibleCommands = $derived.by(() => {
    if (!stores) {
      return getAllActions();
    }
    const ctx = buildContext(stores);
    return getAllActions().filter((a) => isActionVisible(a, ctx));
  });

  // Combine loaded pulls/issues with items already present in the Activity
  // store so `Cmd-K` matches visible Activity items in 0 ms before the server
  // search answers.
  const localItems = $derived.by(() => {
    if (!stores) return { pulls: [] as PullRequest[], issues: [] as Issue[] };
    return collectLocalPaletteItems({
      loadedPulls: stores.pulls?.getPulls?.() ?? [],
      loadedIssues: stores.issues?.getIssues?.() ?? [],
      activityItems: stores.activity?.getActivityItems?.() ?? [],
      itemActivity: stores.activity?.getItemActivity?.() ?? [],
      workspaceActivity: stores.activity?.getWorkspaceActivity?.() ?? [],
    });
  });

  // Subscribe to the shared repository catalog on open so wildcard-tracked and
  // renamed repositories appear in `@` / `repo:` and `repo#number` resolution.
  $effect(() => {
    if (!isPaletteOpen()) return;
    const execution = untrack(() =>
      runtime.runCommand(
        Effect.gen(function* () {
          const reads = yield* RepositoryReads;
          yield* Effect.sync(() => {
            if (reads.snapshot !== undefined) fetchedRepos = reads.snapshot;
          });
          const refreshed = yield* reads.refresh;
          yield* Effect.sync(() => {
            preserveHighlightAround(() => {
              fetchedRepos = refreshed ?? [];
            });
          });
        }),
        {
          operation: "load command palette repository catalog",
          safeContext: {},
          onFailure: () => {},
        },
      ),
    );
    return execution.interrupt;
  });

  function splitOwnerAndName(repoPath: string, fallbackOwner = "", fallbackName = ""): { owner: string; name: string } {
    const parts = repoPath.split("/").filter(Boolean);
    if (parts.length >= 2) {
      return { owner: parts.slice(0, -1).join("/"), name: parts[parts.length - 1]! };
    }
    return { owner: fallbackOwner, name: fallbackName };
  }

  const repoEntries = $derived.by<PaletteRepoEntry[]>(() => {
    const entries: PaletteRepoEntry[] = [];
    const configured = stores?.settings?.getConfiguredRepos?.() ?? [];
    const hiddenRepos = configured.filter((repo) => !repo.is_glob && repo.hidden_from_ui);
    const isHidden = (candidate: PaletteRepoEntry): boolean =>
      hiddenRepos.some((hidden) => {
        if (
          canonicalProvider(hidden.provider) !== canonicalProvider(candidate.provider) ||
          hidden.platform_host !== (candidate.platformHost ?? "")
        ) {
          return false;
        }
        const hiddenKey = repositoryKeyFromWire(hidden);
        if (hiddenKey && candidate.repositoryKey) {
          return sameRepositoryKey(hiddenKey, candidate.repositoryKey);
        }
        return [hidden.tracked_repo_path, hidden.repo_path, `${hidden.owner}/${hidden.name}`].some(
          (path) => path === candidate.repoPath,
        );
      });

    const addEntry = (candidate: PaletteRepoEntry): void => {
      if (!candidate.filterValue || isHidden(candidate)) return;
      const existingIdx = entries.findIndex((existing) => existing.filterValue === candidate.filterValue);
      if (existingIdx >= 0) {
        const existing = entries[existingIdx]!;
        if (!existing.repositoryKey && candidate.repositoryKey) entries[existingIdx] = candidate;
        else if (existing.isPrivate === undefined && candidate.isPrivate !== undefined) {
          entries[existingIdx] = { ...existing, isPrivate: candidate.isPrivate };
        }
        return;
      }
      entries.push(candidate);
    };

    for (const repo of configured) {
      if (repo.hidden_from_ui || repo.is_glob) continue;
      // Prefer the provider-verified current path over the configured route so
      // renamed repositories filter and open cleanly.
      const repoPath = repo.tracked_repo_path || repo.repo_path || `${repo.owner}/${repo.name}`;
      const provider = canonicalProvider(repo.provider);
      const filterValue = providerQualifiedRepoFilterValue({
        provider,
        platformHost: repo.platform_host,
        repoPath,
        isGlob: false,
      });
      if (!filterValue) continue;
      const { owner, name } = splitOwnerAndName(repoPath, repo.owner, repo.name);
      addEntry({
        filterValue,
        provider,
        platformHost: repo.platform_host,
        repositoryKey: repositoryKeyFromWire(repo),
        owner,
        name,
        repoPath,
        label: repoPath,
        isPrivate: repo.private,
      });
    }

    for (const repo of fetchedRepos) {
      const repoPath = `${repo.Owner}/${repo.Name}`;
      const provider = canonicalProvider(repo.Platform);
      const filterValue = providerQualifiedRepoFilterValue({
        provider,
        platformHost: repo.PlatformHost,
        repoPath,
        isGlob: false,
      });
      if (!filterValue) continue;
      addEntry({
        filterValue,
        provider,
        platformHost: repo.PlatformHost,
        repositoryKey: repositoryKeyFromCatalog(repo),
        owner: repo.Owner,
        name: repo.Name,
        repoPath,
        label: repoPath,
        isPrivate: repo.Private,
      });
    }

    for (const catalogEntry of getWorkspaceRepoCatalog()) {
      if (!catalogEntry.value) continue;
      const { owner, name } = splitOwnerAndName(catalogEntry.repo_path);
      if (!owner || !name) continue;
      addEntry({
        filterValue: catalogEntry.value,
        provider: canonicalProvider(catalogEntry.provider),
        platformHost: catalogEntry.platform_host,
        repositoryKey: catalogEntry.repositoryKey,
        owner,
        name,
        repoPath: catalogEntry.repo_path,
        label: catalogEntry.repo_path,
        isPrivate: catalogEntry.private,
      });
    }

    if (activeRepoFilter && entries.length > 0) {
      entries.unshift({
        filterValue: "",
        provider: "",
        owner: "",
        name: "",
        repoPath: "All repositories",
        label: "All repositories",
        isAll: true,
      });
    }
    return entries;
  });

  const resolvedHintRepoFilters = $derived(
    parsedNumber?.repoHint ? matchingRepoFilterValues(repoEntries, parsedNumber.repoHint) : undefined,
  );
  const itemSearchQuery = $derived(
    isPaletteOpen()
      ? itemSearchQueryFor(semanticQuery !== null, parsed, activeRepoFilter, resolvedHintRepoFilters)
      : null,
  );

  // Merge workspaces attached to already-loaded Activity subjects (0 ms) with
  // the full workspace list fetched on demand for `ws:` or unified text search.
  const allWorkspaces = $derived.by<PaletteWorkspaceEntry[]>(() => {
    if (stores?.settings?.workspacesDisabled) return [];
    const byId = new Map<string, PaletteWorkspaceEntry>();
    for (const ws of fetchedWorkspaces) {
      byId.set(ws.id, ws);
    }
    const workspaceSubjects = stores?.activity?.getWorkspaceActivity?.() ?? [];
    for (const subject of workspaceSubjects) {
      const ws = subject.workspace;
      if (!ws?.id) continue;
      if (byId.has(ws.id)) continue;
      byId.set(ws.id, {
        id: ws.id,
        repoPath: subject.repo.repo_path,
        itemType: subject.item_type,
        itemNumber: subject.item_number,
        title: subject.item_title || `#${subject.item_number}`,
        status: ws.status || "ready",
        ...(ws.agent_state ? { agentState: ws.agent_state } : {}),
        updatedAt: subject.activity_at,
      });
    }
    return [...byId.values()];
  });

  const grouped = $derived(
    groupResults({
      commands: visibleCommands,
      pulls: localItems.pulls,
      issues: localItems.issues,
      repos: repoEntries,
      workspaces: allWorkspaces,
      activeRepoFilter,
      parsed,
    }),
  );

  const modeDocRows = $derived<DocResult[]>(docsResult?.ok ? docsResult.rows : []);

  // Meaning mode replaces matches with the server's semantic ranking; Title
  // mode shows the query's last results, or instant local matches, while the
  // server search runs across all PRs and issues (open, closed, and merged),
  // then adopts the server response.
  const shownPulls = $derived<PullRequest[]>(
    semanticQuery !== null
      ? semanticResult?.ok
        ? semanticResult.pulls
        : []
      : itemSearchQuery !== null && itemSearchMatches !== null
        ? itemSearchMatches.pulls
        : grouped.pulls,
  );
  const shownIssues = $derived<Issue[]>(
    semanticQuery !== null
      ? semanticResult?.ok
        ? semanticResult.issues
        : []
      : itemSearchQuery !== null && itemSearchMatches !== null
        ? itemSearchMatches.issues
        : grouped.issues,
  );

  function setSearchMode(value: string): void {
    searchMode = value === "meaning" ? "meaning" : "text";
    writeSearchMode(searchMode);
    inputEl?.focus();
  }

  function applyPrefix(prefix: string): void {
    query = prefix;
    inputEl?.focus();
  }

  // Discrete trigger so typing within a scope never restarts or aborts an
  // in-flight workspace fetch on each keystroke.
  const workspaceLoadTrigger = $derived<"none" | "background" | "explicit">(
    !isPaletteOpen() || stores?.settings?.workspacesDisabled
      ? "none"
      : parsed.scope === "workspace"
        ? "explicit"
        : Boolean(stores) && parsed.scope === "all" && parsed.query.length >= 2 && !isNumericQuery
          ? "background"
          : "none",
  );

  // Load workspaces lazily when `ws:` is active (or on multi-char unified text
  // search when mounted inside the app) and cache for this palette open session.
  $effect(() => {
    const trigger = workspaceLoadTrigger;
    if (trigger === "none" || workspacesFetchedForOpen) {
      return;
    }
    if (trigger === "background" && workspacesBackgroundFailed) {
      return;
    }

    workspacesLoading = true;
    workspacesError = null;
    const execution = untrack(() =>
      runtime.runCommand(
        loadPaletteWorkspaces().pipe(
          Effect.tap((rows) =>
            Effect.sync(() => {
              preserveHighlightAround(() => {
                fetchedWorkspaces = rows;
              });
              workspacesFetchedForOpen = true;
              workspacesBackgroundFailed = false;
              workspacesError = null;
            }),
          ),
          Effect.ensuring(
            Effect.sync(() => {
              workspacesLoading = false;
            }),
          ),
        ),
        {
          operation: "list command palette workspaces",
          safeContext: { trigger },
          onFailure: (failure) => {
            workspacesError = semanticFailureMessage(failure, "Could not load workspaces");
            if (trigger === "explicit") {
              workspacesFetchedForOpen = true;
            } else {
              workspacesBackgroundFailed = true;
            }
          },
        },
      ),
    );
    return execution.interrupt;
  });

  $effect(() => {
    const open = isPaletteOpen();
    const semantic = semanticQuery;
    if (!open || semantic === null) {
      semanticResult = null;
      semanticLoading = false;
      return;
    }

    semanticResult = null;
    semanticLoading = true;
    const execution = untrack(() =>
      runtime.runCommand(
        Effect.sleep(`${SEMANTIC_SEARCH_DEBOUNCE_MS} millis`).pipe(
          Effect.andThen(rankByMeaning(semantic)),
          Effect.tap((matches) =>
            Effect.sync(() => {
              preserveHighlightAround(() => {
                semanticResult = { ok: true, ...matches };
              });
            }),
          ),
          Effect.ensuring(
            Effect.sync(() => {
              semanticLoading = false;
            }),
          ),
        ),
        {
          operation: "rank command palette items by meaning",
          safeContext: { queryLength: semantic.query.length, scope: semantic.scope },
          onFailure: (failure) => {
            preserveHighlightAround(() => {
              semanticResult = { ok: false, error: semanticFailureMessage(failure) };
            });
          },
        },
      ),
    );
    return execution.interrupt;
  });

  $effect(() => {
    const search = itemSearchQuery;
    if (search === null) {
      itemSearchMatches = null;
      itemSearchError = null;
      itemSearchLoading = false;
      return;
    }

    const delayMs = parseItemNumberQuery(search.query) !== null ? NUMBER_SEARCH_DEBOUNCE_MS : TEXT_SEARCH_DEBOUNCE_MS;
    const searchKey = JSON.stringify(search);
    itemSearchMatches = recentSearches.get(searchKey) ?? null;
    itemSearchError = null;
    itemSearchLoading = true;
    const execution = untrack(() =>
      runtime.runCommand(
        Effect.sleep(`${delayMs} millis`).pipe(
          Effect.andThen(
            searchPaletteItems(search, (exact) =>
              showItemMatches(searchKey, {
                pulls: rankPaletteItems(
                  [...exact.pulls, ...shownPulls],
                  search.query,
                  undefined,
                  search.activeRepoFilter,
                ),
                issues: rankPaletteItems(
                  [...exact.issues, ...shownIssues],
                  search.query,
                  undefined,
                  search.activeRepoFilter,
                ),
              }),
            ),
          ),
          Effect.tap((matches) => Effect.sync(() => showItemMatches(searchKey, matches))),
          Effect.ensuring(
            Effect.sync(() => {
              itemSearchLoading = false;
            }),
          ),
        ),
        {
          operation: "search command palette items",
          safeContext: { queryLength: search.query.length, scope: search.scope },
          onFailure: (failure) => {
            itemSearchError = semanticFailureMessage(failure, "Search failed");
          },
        },
      ),
    );
    return execution.interrupt;
  });

  $effect(() => {
    const open = isPaletteOpen();
    const search = docsSearch;
    const scope = parsed.scope;
    const q = parsed.query;
    if (!open || !search || scope !== "all" || q === "") {
      docsResult = null;
      modeLoading = false;
      return;
    }

    docsResult = null;
    modeLoading = true;
    const execution = untrack(() =>
      runtime.runCommand(
        Effect.sleep(`${MODE_SEARCH_DEBOUNCE_MS} millis`).pipe(
          Effect.andThen(
            Effect.tryPromise({
              try: (signal) => search(q, DOC_SEARCH_DISPLAY_LIMIT + 1, signal),
              catch: (cause) => cause,
            }),
          ),
          Effect.tap((response) =>
            Effect.sync(() => {
              const rows = response.hits.map<DocResult>((hit) => ({
                kind: "doc",
                folder: hit.folder,
                folder_name: hit.folder_name,
                rel_path: hit.rel_path,
                hit_type: hit.hit_type,
                ...(hit.line !== undefined ? { line: hit.line } : {}),
                ...(hit.snippet !== undefined ? { snippet: hit.snippet } : {}),
              }));
              const truncated = response.truncated || rows.length > DOC_SEARCH_DISPLAY_LIMIT;
              preserveHighlightAround(() => {
                docsResult = {
                  ok: true,
                  rows: truncated ? rows.slice(0, DOC_SEARCH_DISPLAY_LIMIT) : rows,
                  truncated,
                  ...(response.warnings !== undefined ? { warnings: response.warnings } : {}),
                };
              });
            }),
          ),
          Effect.ensuring(
            Effect.sync(() => {
              modeLoading = false;
            }),
          ),
        ),
        {
          operation: "search command palette modes",
          safeContext: { queryLength: q.length },
          onFailure: (failure) => {
            preserveHighlightAround(() => {
              docsResult = { ok: false, error: failure instanceof Error ? failure.message : String(failure) };
            });
          },
        },
      ),
    );
    return execution.interrupt;
  });

  type RecentResult =
    | { kind: "recent-pr"; ref: RoutedItemRef; lastSelectedAt: string; title?: string; state?: string }
    | { kind: "recent-issue"; ref: RoutedItemRef; lastSelectedAt: string; title?: string; state?: string };

  type FlatResult =
    | { kind: "command"; item: Action }
    | { kind: "pull"; item: PullRequest }
    | { kind: "issue"; item: Issue }
    | { kind: "repo"; item: PaletteRepoEntry }
    | { kind: "workspace"; item: PaletteWorkspaceEntry }
    | { kind: "doc"; item: DocResult }
    | RecentResult;

  interface IndexedRow {
    key: string;
    flatIdx: number;
    result: FlatResult;
  }

  interface PaletteSection {
    id: string;
    title: string;
    status?: string | undefined;
    statusError?: boolean | undefined;
    rows: IndexedRow[];
  }

  // Recents only appear in the empty-state view (no query, default scope).
  const recentResults = $derived<RecentResult[]>(
    parsed.scope === "all" && parsed.query === ""
      ? recents.items.slice(0, RECENT_CAP).map<RecentResult>((item) =>
          item.kind === "pr"
            ? {
                kind: "recent-pr",
                ref: item.ref,
                lastSelectedAt: item.lastSelectedAt,
                ...(item.title !== undefined ? { title: item.title } : {}),
                ...(item.state !== undefined ? { state: item.state } : {}),
              }
            : {
                kind: "recent-issue",
                ref: item.ref,
                lastSelectedAt: item.lastSelectedAt,
                ...(item.title !== undefined ? { title: item.title } : {}),
                ...(item.state !== undefined ? { state: item.state } : {}),
              },
        )
      : [],
  );

  // Detect owner/repo#number entries that appear on more than one provider or
  // host so mirrored recents and search hits include provider and host in
  // their visible label and accessible option name.
  const duplicateRecentShortRefs = $derived.by(() => {
    const hostsByShort = new Map<string, Set<string>>();
    for (const item of recentResults) {
      const short = `${item.ref.owner}/${item.ref.name}#${item.ref.number}`;
      const hosts = hostsByShort.get(short) ?? new Set<string>();
      hosts.add(`${item.ref.provider}|${item.ref.platformHost}`);
      hostsByShort.set(short, hosts);
    }
    return new Set([...hostsByShort.entries()].filter(([, hosts]) => hosts.size > 1).map(([key]) => key));
  });

  const duplicateItemShortRefs = $derived.by(() => {
    const hostsByShort = new Map<string, Set<string>>();
    const record = (owner: string, name: string, number: number, provider: string, host: string) => {
      const short = `${owner}/${name}#${number}`;
      const hosts = hostsByShort.get(short) ?? new Set<string>();
      hosts.add(`${provider}|${host}`);
      hostsByShort.set(short, hosts);
    };
    for (const pr of shownPulls)
      record(pr.repo_owner, pr.repo_name, pr.Number, pr.repo.provider, pr.repo.platform_host);
    for (const issue of shownIssues) {
      record(issue.repo_owner, issue.repo_name, issue.Number, issue.repo.provider, issue.repo.platform_host);
    }
    return new Set([...hostsByShort.entries()].filter(([, hosts]) => hosts.size > 1).map(([key]) => key));
  });

  function formatItemRefLabel(
    owner: string,
    name: string,
    number: number,
    provider: string | undefined,
    platformHost: string | undefined,
    ambiguous: boolean,
  ): string {
    const base = `${owner}/${name} #${number}`;
    if (!ambiguous) return base;
    const hostPrefix = [provider, platformHost].filter(Boolean).join(" · ");
    return hostPrefix ? `${hostPrefix}/${base}` : base;
  }

  // Build ordered display sections and flat index table together so highlight
  // indices are always exact regardless of section ordering.
  const sectionModel = $derived.by(() => {
    const sections: PaletteSection[] = [];
    const flat: FlatResult[] = [];

    const pushSection = (
      id: string,
      title: string,
      items: Array<{ key: string; result: FlatResult }>,
      options?: { status?: string | undefined; statusError?: boolean | undefined },
    ): void => {
      if (items.length === 0) return;
      const rows: IndexedRow[] = items.map((entry) => {
        const flatIdx = flat.length;
        flat.push(entry.result);
        return { key: entry.key, flatIdx, result: entry.result };
      });
      sections.push({
        id,
        title,
        ...(options?.status ? { status: options.status } : {}),
        ...(options?.statusError ? { statusError: true } : {}),
        rows,
      });
    };

    const pullRows = shownPulls.map((pr) => ({
      key: `pr|${pullKey(pr)}`,
      result: { kind: "pull", item: pr } satisfies FlatResult,
    }));
    const issueRows = shownIssues.map((issue) => ({
      key: `issue|${itemKey(issue.repo.provider, issue.repo.platform_host, issue.repo.repo_path, issue.Number)}`,
      result: { kind: "issue", item: issue } satisfies FlatResult,
    }));
    const commandRows = grouped.commands.map((command) => ({
      key: `cmd|${command.id}`,
      result: { kind: "command", item: command } satisfies FlatResult,
    }));
    const repoRows = grouped.repos.map((repo) => ({
      key: `repo|${repo.filterValue || "all"}`,
      result: { kind: "repo", item: repo } satisfies FlatResult,
    }));
    const workspaceRows = grouped.workspaces.map((ws) => ({
      key: `ws|${ws.id}`,
      result: { kind: "workspace", item: ws } satisfies FlatResult,
    }));
    const docRows = modeDocRows.map((doc) => ({
      key: `doc|${doc.folder}/${doc.rel_path}`,
      result: { kind: "doc", item: doc } satisfies FlatResult,
    }));
    const recentEntries = recentResults.map((recent) => ({
      key: `${recent.kind}|${itemKey(recent.ref.provider, recent.ref.platformHost, recent.ref.repositoryKey ? repositoryKeyString(recent.ref.repositoryKey) : recent.ref.repoPath, recent.ref.number)}`,
      result: recent satisfies FlatResult,
    }));

    const itemStatus = itemSearchLoading ? "Searching..." : (itemSearchError ?? undefined);
    const itemStatusError = !itemSearchLoading && itemSearchError !== null;

    if (isNumericQuery) {
      // Rank PRs and issues together on numeric lookups so an open exact-number
      // issue beats a closed/merged PR or title-only substring PR match.
      const mixedRows = rankMixedPaletteItems(
        shownPulls,
        shownIssues,
        parsed.query,
        shownPulls.length + shownIssues.length,
        activeRepoFilter,
      ).map((entry) =>
        entry.kind === "pull"
          ? { key: `pr|${pullKey(entry.item)}`, result: entry satisfies FlatResult }
          : {
              key: `issue|${itemKey(entry.item.repo.provider, entry.item.repo.platform_host, entry.item.repo.repo_path, entry.item.Number)}`,
              result: entry satisfies FlatResult,
            },
      );
      const numericTitle =
        parsed.scope === "pr" ? "Pull requests" : parsed.scope === "issue" ? "Issues" : "Pull requests and issues";
      pushSection("items", numericTitle, mixedRows, {
        status: itemStatus,
        statusError: itemStatusError,
      });
      pushSection("workspaces", "Workspaces", workspaceRows);
      pushSection("commands", "Commands", commandRows);
      pushSection("repos", "Repositories", repoRows);
      pushSection("docs", "Docs", docRows);
    } else {
      pushSection("recents", "Recently used", recentEntries);
      pushSection("commands", "Commands", commandRows);
      pushSection("pulls", "Pull requests", pullRows, {
        status: itemStatus,
        statusError: itemStatusError,
      });
      pushSection("issues", "Issues", issueRows, {
        status: pullRows.length === 0 ? itemStatus : undefined,
        statusError: pullRows.length === 0 ? itemStatusError : false,
      });
      pushSection("repos", "Repositories", repoRows);
      pushSection("workspaces", "Workspaces", workspaceRows, {
        status: workspacesLoading ? "Loading..." : undefined,
      });
      pushSection("docs", "Docs", docRows);
    }

    return { sections, flat };
  });

  const sections = $derived(sectionModel.sections);
  const flatResults = $derived(sectionModel.flat);

  const semanticNotice = $derived(semanticResult?.ok ? semanticResult.notice : undefined);
  const searchByMeaningOff = $derived(semanticResult?.ok === true && semanticResult.off === true);
  const keywordOutcome = $derived.by(() => {
    if (shownPulls.length > 0 || shownIssues.length > 0) return "Showing keyword results.";
    const items =
      parsed.scope === "pr" ? "pull requests" : parsed.scope === "issue" ? "issues" : "pull requests or issues";
    return `No ${items} match these keywords.`;
  });

  const hasFeedback = $derived(
    semanticNotice !== undefined ||
      modeLoading ||
      docsResult?.ok === false ||
      semanticLoading ||
      semanticResult?.ok === false ||
      (itemSearchLoading && shownPulls.length === 0 && shownIssues.length === 0) ||
      (itemSearchError !== null && shownPulls.length === 0 && shownIssues.length === 0) ||
      (parsed.scope === "workspace" && (workspacesLoading || workspacesError !== null)),
  );
  const hasResults = $derived(flatResults.length > 0 || hasFeedback);

  // Reset the highlight when the palette, query, or search mode changes.
  $effect(() => {
    void [query, searchMode, isPaletteOpen()];
    untrack(() => {
      [highlightIndex, highlightMoved] = [0, false];
    });
  });

  // Clamp highlightIndex back into range when the result list shrinks.
  $effect(() => {
    const n = flatResults.length;
    if (n === 0) return;
    if (highlightIndex >= n) {
      untrack(() => {
        highlightIndex = n - 1;
      });
    } else if (highlightIndex < 0) {
      untrack(() => {
        highlightIndex = 0;
      });
    }
  });

  const highlighted = $derived<FlatResult | null>(flatResults[highlightIndex] ?? null);
  const activeOptionId = $derived(highlighted !== null ? `palette-option-${highlightIndex}` : undefined);

  const highlightedPull = $derived(pullOf(highlighted));

  function pullOf(result: FlatResult | null): PullRequest | undefined {
    if (result?.kind === "pull") return result.item;
    return result?.kind === "recent-pr" ? (loadedItemFor(result) as PullRequest | undefined) : undefined;
  }

  // Read the highlighted pull request ahead, so it is often here by Enter.
  $effect(() => {
    const pull = highlightedPull;
    if (!isPaletteOpen() || !pull) return;
    const execution = untrack(() =>
      runtime.runCommand(
        Effect.sleep(`${PULL_PREVIEW_DELAY_MS} millis`).pipe(
          Effect.andThen(Effect.sync(() => stores?.detail?.previewPull(pull))),
        ),
        { operation: "preview highlighted pull request", safeContext: {}, onFailure: () => {} },
      ),
    );
    return execution.interrupt;
  });

  function isSameResult(a: FlatResult, b: FlatResult): boolean {
    if (a.kind !== b.kind) return false;
    if (a.kind === "pull" && b.kind === "pull") return paletteItemKey(a.item) === paletteItemKey(b.item);
    if (a.kind === "issue" && b.kind === "issue") return paletteItemKey(a.item) === paletteItemKey(b.item);
    if (a.kind === "command" && b.kind === "command") return a.item.id === b.item.id;
    if (a.kind === "repo" && b.kind === "repo") return a.item.filterValue === b.item.filterValue;
    if (a.kind === "workspace" && b.kind === "workspace") {
      return a.item.id === b.item.id;
    }
    if (a.kind === "doc" && b.kind === "doc") {
      return a.item.folder === b.item.folder && a.item.rel_path === b.item.rel_path;
    }
    if (
      (a.kind === "recent-pr" && b.kind === "recent-pr") ||
      (a.kind === "recent-issue" && b.kind === "recent-issue")
    ) {
      return sameRecent(a.ref, b.ref);
    }
    return false;
  }

  // Late async results (server search, semantic ranking, catalog/workspace/docs
  // loads) can insert or reorder rows above the current index. Preserve the
  // user's highlighted row when they moved selection; otherwise keep index 0.
  function preserveHighlightAround(update: () => void): void {
    const previous = highlightMoved ? highlighted : null;
    update();
    highlightIndex =
      previous === null
        ? 0
        : Math.max(
            0,
            flatResults.findIndex((row) => isSameResult(row, previous)),
          );
  }

  function showItemMatches(searchKey: string, matches: PaletteItemMatches): void {
    recentSearches.remember(searchKey, matches);
    preserveHighlightAround(() => {
      itemSearchMatches = matches;
    });
  }

  // Scroll the highlighted row into view when keyboard navigation moves past
  // the visible window.
  $effect(() => {
    void highlightIndex;
    if (!paletteEl) return;
    const row = paletteEl.querySelector<HTMLElement>(".palette-row-highlight");
    if (row && typeof row.scrollIntoView === "function") {
      row.scrollIntoView({ block: "nearest" });
    }
  });

  function itemKey(provider: string, platformHost: string | undefined, repoPath: string, num: number): string {
    return `${provider}|${platformHost ?? ""}|${repoPath}#${num}`;
  }

  function pullKey(pr: PullRequest): string {
    return itemKey(pr.repo.provider, pr.repo.platform_host, pr.repo.repo_path, pr.Number);
  }

  function refMatchesItem(ref: RoutedItemRef, item: PullRequest | Issue): boolean {
    return (
      (ref.repositoryKey
        ? sameRepositoryKey(ref.repositoryKey, repositoryKeyFromWire(item.repo))
        : ref.repoPath === item.repo.repo_path) &&
      ref.number === item.Number &&
      ref.provider === item.repo.provider &&
      (ref.platformHost ?? "") === (item.repo.platform_host ?? "")
    );
  }

  function findRecentItem(ref: RoutedItemRef, matches: PaletteItemMatches) {
    const rows = ref.itemType === "pr" ? matches.pulls : matches.issues;
    return rows.find((item) => refMatchesItem(ref, item));
  }

  function loadedItemFor(recent: { ref: RoutedItemRef }): PullRequest | Issue | undefined {
    return findRecentItem(recent.ref, refreshed) ?? findRecentItem(recent.ref, localItems);
  }

  function recentTitle(recent: RecentResult): string {
    const loaded = loadedItemFor(recent);
    if (loaded?.Title) return loaded.Title;
    if (recent.title) return recent.title;
    return recent.kind === "recent-pr" ? "Pull request" : "Issue";
  }

  function recentState(recent: RecentResult): string | undefined {
    const loaded = loadedItemFor(recent);
    return loaded?.State ? recentItemState(loaded) : recent.state?.toLowerCase();
  }

  function primaryBinding(action: Action): KeySpec | null {
    if (!action.binding) return null;
    return Array.isArray(action.binding) ? (action.binding[0] ?? null) : action.binding;
  }

  function isRepoActive(repo: PaletteRepoEntry): boolean {
    if (repo.isAll) return !activeRepoFilter;
    if (!activeRepoFilter) return false;
    return activeRepoFilter
      .split(",")
      .map((part) => part.trim().toLowerCase())
      .includes(repo.filterValue.toLowerCase());
  }

  function workspaceRouteFor(ws: PaletteWorkspaceEntry): string {
    return `/terminal/${encodeURIComponent(ws.id)}`;
  }

  function routeForItem(ref: RoutedItemRef): string {
    return ref.itemType === "pr" ? buildPullRequestRoute(ref) : buildIssueRoute(ref);
  }

  function openItem(ref: RoutedItemRef, newTab = false, pull?: PullRequest): void {
    if (newTab) {
      window.open(withBasePath(routeForItem(ref)), "_blank", "noopener");
      return;
    }
    if (pull) stores?.detail?.previewPull(pull);
    if (onOpenItem) {
      onOpenItem(ref);
      return;
    }
    navigate(routeForItem(ref));
  }

  function copyableTextFor(result: FlatResult): string | null {
    switch (result.kind) {
      case "pull":
      case "issue":
        return (
          result.item.URL ||
          (typeof window !== "undefined"
            ? new URL(
                withBasePath(
                  routeForItem({
                    itemType: result.kind === "pull" ? "pr" : "issue",
                    provider: result.item.repo.provider,
                    platformHost: result.item.repo.platform_host,
                    owner: result.item.repo.owner,
                    name: result.item.repo.name,
                    repoPath: result.item.repo.repo_path,
                    number: result.item.Number,
                  }),
                ),
                window.location.origin,
              ).toString()
            : null)
        );
      case "recent-pr":
      case "recent-issue": {
        const loaded = loadedItemFor(result);
        if (loaded?.URL) return loaded.URL;
        return typeof window !== "undefined"
          ? new URL(withBasePath(routeForItem(result.ref)), window.location.origin).toString()
          : null;
      }
      case "repo":
        return result.item.isAll ? null : result.item.repoPath;
      case "workspace":
        return typeof window !== "undefined"
          ? new URL(withBasePath(workspaceRouteFor(result.item)), window.location.origin).toString()
          : null;
      case "doc":
        return result.item.rel_path;
      default:
        return null;
    }
  }

  function copyHighlighted(): boolean {
    const result = highlighted;
    if (result === null) return false;
    const text = copyableTextFor(result);
    if (!text) return false;
    void copyToClipboard(text).then((copied) => {
      if (copied) showFlash("Copied link");
    });
    return true;
  }

  function runHighlighted(secondary = false): void {
    const result = highlighted;
    if (result === null) return;
    if (result.kind === "command") {
      const action = result.item;
      const ctxStores = stores;
      closePalette();
      const ctx = ctxStores ? buildContext(ctxStores) : ({} as ReturnType<typeof buildContext>);
      runCommandAfterClose(action, ctx);
      return;
    }
    if (result.kind === "pull") {
      const pr = result.item;
      const ref: RoutedItemRef = {
        itemType: "pr",
        provider: pr.repo.provider,
        platformHost: pr.repo.platform_host,
        repositoryKey: repositoryKeyFromWire(pr.repo),
        owner: pr.repo.owner,
        name: pr.repo.name,
        repoPath: pr.repo.repo_path,
        number: pr.Number,
      };
      writeRecent("pr", ref, {
        title: pr.Title,
        state: recentItemState(pr),
      });
      closePalette();
      openItem(ref, secondary, pr);
      return;
    }
    if (result.kind === "issue") {
      const issue = result.item;
      const ref: RoutedItemRef = {
        itemType: "issue",
        provider: issue.repo.provider,
        platformHost: issue.repo.platform_host,
        repositoryKey: repositoryKeyFromWire(issue.repo),
        owner: issue.repo.owner,
        name: issue.repo.name,
        repoPath: issue.repo.repo_path,
        number: issue.Number,
      };
      writeRecent("issue", ref, {
        title: issue.Title,
        state: issue.State.toLowerCase(),
      });
      closePalette();
      openItem(ref, secondary);
      return;
    }
    if (result.kind === "repo") {
      const repo = result.item;
      closePalette();
      if (secondary && !repo.isAll) {
        navigate(
          buildRepoBrowserRoute({
            provider: repo.provider,
            platformHost: repo.platformHost,
            repositoryKey: repo.repositoryKey,
            owner: repo.owner,
            name: repo.name,
            repoPath: repo.repoPath,
          }),
        );
      } else {
        setGlobalRepo(repo.isAll ? undefined : repo.filterValue);
      }
      return;
    }
    if (result.kind === "workspace") {
      const route = workspaceRouteFor(result.item);
      closePalette();
      if (secondary) window.open(withBasePath(route), "_blank", "noopener");
      else navigate(route);
      return;
    }
    if (result.kind === "doc") {
      const href = docsHref({ mode: "docs", folder: result.item.folder, doc: result.item.rel_path });
      closePalette();
      if (secondary) window.open(withBasePath(href), "_blank", "noopener");
      else if (onOpenDoc) onOpenDoc(result.item.folder, result.item.rel_path);
      else navigate(href);
      return;
    }
    const pull = pullOf(result);
    writeRecent(result.ref.itemType, result.ref, {
      title: recentTitle(result),
      state: recentState(result),
    });
    closePalette();
    openItem(result.ref, secondary, pull);
  }

  function openSearchByMeaningSettings(): void {
    closePalette();
    navigate(SEARCH_BY_MEANING_SETTINGS);
  }

  function runCommandAfterClose(action: Action, ctx: ReturnType<typeof buildContext>): void {
    runtime.runCommand(
      Effect.promise(() => tick()).pipe(
        Effect.andThen(
          Effect.try({
            try: () => untrack(() => action.handler(ctx)),
            catch: (cause) => cause,
          }).pipe(
            Effect.flatMap((result): Effect.Effect<void, unknown, AppServices> =>
              result === undefined ? Effect.void : result,
            ),
          ),
        ),
        Effect.catch((error) =>
          Effect.sync(() => {
            console.error(`palette action ${action.id} failed`, error);
          }),
        ),
      ),
      {
        operation: "run command palette action",
        safeContext: { actionId: action.id },
        onFailure: () => {},
      },
    );
  }

  function selectRowAt(index: number, secondary = false): void {
    highlightIndex = index;
    runHighlighted(secondary);
  }

  function moveHighlight(delta: number): void {
    const last = flatResults.length - 1;
    if (last < 0) return;
    const next = Math.max(0, Math.min(last, highlightIndex + delta));
    highlightMoved ||= next !== highlightIndex;
    highlightIndex = next;
  }

  function onPaletteKeyDown(e: KeyboardEvent): void {
    if (isComposingKey(e)) return;
    if (e.key === "ArrowDown" || (e.ctrlKey && !e.metaKey && !e.altKey && matchesEventKey("n", e))) {
      e.preventDefault();
      moveHighlight(1);
    } else if (e.key === "ArrowUp" || (e.ctrlKey && !e.metaKey && !e.altKey && matchesEventKey("p", e))) {
      e.preventDefault();
      moveHighlight(-1);
    } else if (e.key === "Enter") {
      e.preventDefault();
      runHighlighted(e.metaKey || e.ctrlKey);
    } else if (
      (e.metaKey || e.ctrlKey) &&
      !e.shiftKey &&
      !e.altKey &&
      matchesEventKey("c", e) &&
      inputEl &&
      inputEl.selectionStart === inputEl.selectionEnd
    ) {
      if (copyHighlighted()) {
        e.preventDefault();
      }
    }
  }

  const primaryActionLabel = $derived.by(() => {
    if (!highlighted) return "open";
    if (highlighted.kind === "command") return "run";
    if (highlighted.kind === "repo") return "filter";
    return "open";
  });

  const secondaryActionLabel = $derived.by(() => {
    if (!highlighted || highlighted.kind === "command") return null;
    if (highlighted.kind === "repo") return highlighted.item.isAll ? null : "source";
    return "new tab";
  });

  const canCopyHighlighted = $derived(highlighted !== null && copyableTextFor(highlighted) !== null);

  const modalActions: ModalFrameAction[] = [
    {
      id: "palette.close",
      label: "Close palette",
      binding: [
        { key: "k", ctrlOrMeta: true, shift: true },
        { key: "k", ctrlOrMeta: true },
        { key: "p", ctrlOrMeta: true },
        { key: "p", ctrlOrMeta: true, shift: true },
      ],
      priority: 100,
      when: () => true,
      handler: () => closePalette(),
    },
  ];
</script>

{#if isPaletteOpen()}
  <Modal open ariaLabel="Command palette" width={680} frameId="palette" actions={modalActions} onClose={closePalette}>
    <div bind:this={paletteEl} class="palette">
      <TextInput
        class="palette-input"
        block
        size="md"
        value={query}
        placeholder={
          searchMode === "meaning" && showSearchModeToggle
            ? "Describe work by meaning, or #number, >cmd, @repo, ws:..."
            : "Jump to #number, PR, issue, @repo, ws:, or >command..."
        }
        ariaLabel="Search command palette"
        ariaControls={LISTBOX_ID}
        {...activeOptionId ? { ariaActivedescendant: activeOptionId } : {}}
        ariaAutocomplete="list"
        autofocus
        bind:inputEl
        oninput={(value) => (query = value)}
        onkeydown={onPaletteKeyDown}
      >
        {#snippet prefix()}
          {#if scopeBadge}
            <Chip size="xs" tone="info" class="palette-scope-badge">{scopeBadge}</Chip>
          {/if}
        {/snippet}
        {#snippet suffix()}
          {#if showSearchModeToggle}
            <SegmentedControl
              ariaLabel="Match pull requests and issues by"
              options={SEARCH_MODE_OPTIONS}
              value={searchMode}
              onchange={setSearchMode}
            />
          {/if}
        {/snippet}
      </TextInput>
      <!-- Always mounted, so screen readers announce the text when it arrives. -->
      <div class="kit-sr-only" role="status">{semanticNotice ? `${semanticNotice} ${keywordOutcome}` : ""}</div>
      <div
        id={LISTBOX_ID}
        /* kit-ui-check-ignore: command palette picker renders heterogeneous command/item/repo/workspace/doc sections with modal keyboard handling */
        role="listbox"
        aria-label="Search results"
        class="palette-list"
        {@attach overlayScrollbars({ axis: "y" })}
      >
        {#if !hasResults}
          <div class="palette-row palette-row-disabled">No results</div>
        {:else}
          {#if semanticNotice}
            <div class="palette-group">
              <div
                class="palette-row palette-row-disabled palette-row-wrap"
                class:palette-row-stacked={searchByMeaningOff}
              >
                {#if searchByMeaningOff}
                  <SearchByMeaningHint labels={{ turnOn: "Set up" }} onturnon={openSearchByMeaningSettings} />
                  <span>{keywordOutcome}</span>
                {:else}
                  {semanticNotice} {keywordOutcome}
                {/if}
              </div>
            </div>
          {/if}
          {#each sections as section (section.id)}
            <div class="palette-group" role="group" aria-labelledby={`palette-group-${section.id}`}>
              <div id={`palette-group-${section.id}`} class="palette-group-header">
                <span>{section.title}</span>{#if section.status}
                  <span class="palette-group-status" class:palette-group-status--error={section.statusError}>
                    {section.status}
                  </span>
                {/if}
              </div>
              {#each section.rows as entry (entry.key)}
                {@const row = entry.result}
                {@const isHighlighted = entry.flatIdx === highlightIndex}
                <button
                  id={`palette-option-${entry.flatIdx}`}
                  role="option"
                  aria-selected={isHighlighted ? "true" : "false"}
                  class="palette-row"
                  class:palette-row-highlight={isHighlighted}
                  type="button"
                  onclick={(event) => selectRowAt(entry.flatIdx, event.metaKey || event.ctrlKey)}
                >
                  {#if row.kind === "recent-pr" || row.kind === "recent-issue"}
                    {@const state = recentState(row)}
                    {@const shortRef = `${row.ref.owner}/${row.ref.name}#${row.ref.number}`}
                    <ItemKindChip kind={row.kind === "recent-pr" ? "pr" : "issue"} size="xs" class="palette-row-kind" />
                    <span class="palette-row-tag palette-row-ref">
                      {formatItemRefLabel(
                        row.ref.owner,
                        row.ref.name,
                        row.ref.number,
                        row.ref.provider,
                        row.ref.platformHost,
                        duplicateRecentShortRefs.has(shortRef),
                      )}
                    </span>
                    <span class="palette-row-label">{recentTitle(row)}</span>
                    {#if state}
                      <ItemStateChip {state} class="palette-row-state" />
                    {/if}
                    <span class="palette-row-meta">{formatRelativeTime(row.lastSelectedAt)}</span>
                  {:else if row.kind === "pull"}
                    {@const pr = row.item}
                    {@const shortRef = `${pr.repo_owner}/${pr.repo_name}#${pr.Number}`}
                    <ItemKindChip kind="pr" size="xs" class="palette-row-kind" />
                    <span class="palette-row-tag palette-row-ref">
                      {formatItemRefLabel(
                        pr.repo_owner,
                        pr.repo_name,
                        pr.Number,
                        pr.repo.provider,
                        pr.repo.platform_host,
                        duplicateItemShortRefs.has(shortRef),
                      )}<RepoPrivateIcon isPrivate={pr.repo.private} />
                    </span>
                    <span class="palette-row-label">{pr.Title}</span>
                    <ItemStateChip state={recentItemState(pr)} class="palette-row-state" />
                    {#if pr.LastActivityAt || pr.UpdatedAt}
                      <span class="palette-row-meta">{formatRelativeTime(pr.LastActivityAt || pr.UpdatedAt)}</span>
                    {/if}
                  {:else if row.kind === "issue"}
                    {@const issue = row.item}
                    {@const shortRef = `${issue.repo_owner}/${issue.repo_name}#${issue.Number}`}
                    <ItemKindChip kind="issue" size="xs" class="palette-row-kind" />
                    <span class="palette-row-tag palette-row-ref">
                      {formatItemRefLabel(
                        issue.repo_owner,
                        issue.repo_name,
                        issue.Number,
                        issue.repo.provider,
                        issue.repo.platform_host,
                        duplicateItemShortRefs.has(shortRef),
                      )}<RepoPrivateIcon isPrivate={issue.repo.private} />
                    </span>
                    <span class="palette-row-label">{issue.Title}</span>
                    <ItemStateChip state={issue.State.toLowerCase()} class="palette-row-state" />
                    {#if issue.LastActivityAt || issue.UpdatedAt}
                      <span class="palette-row-meta">
                        {formatRelativeTime(issue.LastActivityAt || issue.UpdatedAt)}
                      </span>
                    {/if}
                  {:else if row.kind === "command"}
                    {@const command = row.item}
                    {@const binding = primaryBinding(command)}
                    <span class="palette-row-label">{command.label}</span>
                    {#if binding}
                      <KbdBadge {binding} />
                    {:else}
                      <span class="palette-row-tag">{command.id}</span>
                    {/if}
                  {:else if row.kind === "repo"}
                    {@const repo = row.item}
                    <span class="palette-row-label">
                      {repo.label}{#if !repo.isAll}<RepoPrivateIcon isPrivate={repo.isPrivate} />{/if}
                    </span>
                    {#if !repo.isAll && repo.platformHost}
                      <span class="palette-row-meta">{repo.platformHost}</span>
                    {/if}
                    {#if isRepoActive(repo)}
                      <Chip size="xs" tone="info" class="palette-row-state">Active</Chip>
                    {/if}
                  {:else if row.kind === "workspace"}
                    {@const ws = row.item}
                    <WorkspaceIndicator status={ws.status} size={13} />
                    {#if ws.repoPath || ws.itemNumber}
                      <span class="palette-row-tag palette-row-ref">
                        {ws.repoPath}{ws.itemNumber ? ` #${ws.itemNumber}` : ""}
                      </span>
                    {/if}
                    <span class="palette-row-label">{ws.title}</span>
                    {#if ws.branch && ws.branch !== ws.title}
                      <span class="palette-row-meta palette-row-branch">{ws.branch}</span>
                    {/if}
                  {:else}
                    {@const doc = row.item}
                    <span class="palette-row-tag">{doc.folder_name}</span>
                    <span class="palette-row-label">{doc.rel_path}</span>
                    {#if doc.hit_type === "body" && doc.line}
                      <span class="palette-row-meta">:{doc.line}</span>
                    {/if}
                  {/if}
                </button>
              {/each}
            </div>
          {/each}

          {#if semanticLoading}
            <div class="palette-group">
              <div class="palette-group-header"><span>Pull requests and issues</span></div>
              <div class="palette-row palette-row-disabled">Ranking by meaning...</div>
            </div>
          {:else if semanticResult?.ok === false}
            <div class="palette-group">
              <div class="palette-group-header"><span>Pull requests and issues</span></div>
              <div class="palette-row palette-row-disabled palette-row-wrap">{semanticResult.error}</div>
            </div>
          {/if}

          {#if itemSearchLoading && shownPulls.length === 0 && shownIssues.length === 0}
            <div class="palette-group">
              <div class="palette-group-header"><span>Pull requests and issues</span></div>
              <div class="palette-row palette-row-disabled">Searching...</div>
            </div>
          {:else if itemSearchError !== null && shownPulls.length === 0 && shownIssues.length === 0}
            <div class="palette-group">
              <div class="palette-group-header"><span>Pull requests and issues</span></div>
              <div class="palette-row palette-row-disabled palette-row-wrap">{itemSearchError}</div>
            </div>
          {/if}

          {#if parsed.scope === "workspace" && workspacesLoading && grouped.workspaces.length === 0}
            <div class="palette-group">
              <div class="palette-group-header"><span>Workspaces</span></div>
              <div class="palette-row palette-row-disabled">Loading workspaces...</div>
            </div>
          {:else if parsed.scope === "workspace" && workspacesError && grouped.workspaces.length === 0}
            <div class="palette-group">
              <div class="palette-group-header"><span>Workspaces</span></div>
              <div class="palette-row palette-row-disabled palette-row-wrap">{workspacesError}</div>
            </div>
          {/if}

          {#if modeLoading}
            <div class="palette-group">
              <div class="palette-group-header"><span>Docs</span></div>
              <div class="palette-row palette-row-disabled">Searching docs...</div>
            </div>
          {/if}
          {#if docsResult?.ok === false}
            <div class="palette-group">
              <div class="palette-group-header"><span>Docs</span></div>
              <div class="palette-row palette-row-disabled">Docs search failed: {docsResult.error}</div>
            </div>
          {/if}
        {/if}
      </div>
      <div class="palette-footer">
        <div class="palette-footer-hints">
          <span>↑↓ navigate</span>
          <span>↵ {primaryActionLabel}</span>
          {#if secondaryActionLabel}
            <span>{kbdGlyph({ key: "↵", ctrlOrMeta: true })} {secondaryActionLabel}</span>
          {/if}
          {#if canCopyHighlighted}
            <span>{kbdGlyph({ key: "c", ctrlOrMeta: true })} copy</span>
          {/if}
        </div>
        <div class="palette-footer-prefixes">
          <button type="button" class="palette-prefix-chip" tabindex="-1" onclick={() => applyPrefix("#")}>
            <code>#</code> item
          </button>
          <button type="button" class="palette-prefix-chip" tabindex="-1" onclick={() => applyPrefix("@")}>
            <code>@</code> repo
          </button>
          <button type="button" class="palette-prefix-chip" tabindex="-1" onclick={() => applyPrefix("ws:")}>
            <code>ws:</code> ws
          </button>
          <button type="button" class="palette-prefix-chip" tabindex="-1" onclick={() => applyPrefix(">")}>
            <code>&gt;</code> cmd
          </button>
        </div>
      </div>
    </div>
  </Modal>
{/if}

<style>
  :global(.kit-modal-body:has(> .modal-scope > .palette)) {
    padding: 0;
    overflow: hidden;
  }

  .palette {
    height: min(480px, calc(100vh - 64px));
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    grid-template-rows: auto minmax(0, 1fr) auto;
  }

  :global(.palette-input.kit-text-input) {
    height: 48px;
    padding: 0 14px;
    border: none;
    border-bottom: 1px solid var(--border-muted);
    border-radius: 0;
    background: transparent;
    font-size: var(--font-size-lg);
  }

  :global(.palette-scope-badge) {
    flex: 0 0 auto;
  }

  .palette-list {
    overflow-y: auto;
    padding: 4px 0;
  }

  .palette-group {
    padding: 4px 0;
  }

  .palette-group + .palette-group {
    border-top: 1px solid var(--border-muted);
  }

  .palette-group-header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    padding: 6px 14px 4px;
    font-size: var(--font-size-2xs);
    font-weight: 600;
    letter-spacing: var(--letter-spacing-label, 0.06em);
    text-transform: var(--label-transform, uppercase);
    color: var(--text-secondary);
  }

  .palette-group-status {
    font-weight: 500;
    letter-spacing: normal;
    text-transform: none;
    color: var(--text-muted);
  }

  .palette-group-status--error {
    color: var(--accent-red);
  }

  .palette-row {
    width: 100%;
    min-height: 36px;
    display: flex;
    align-items: center;
    gap: var(--space-2);
    padding: 6px 14px;
    background: transparent;
    border: none;
    color: var(--text-primary);
    font-size: var(--font-size-md);
    text-align: left;
    cursor: pointer;
  }

  /* The Set up hint ends without punctuation, so the outcome starts its own line. */
  .palette-row-stacked {
    flex-direction: column;
    align-items: flex-start;
    justify-content: center;
    gap: var(--space-1);
    font-size: var(--font-size-sm);
  }

  .palette-row:hover,
  .palette-row:focus-visible {
    background: var(--bg-surface-hover);
    outline: none;
  }

  .palette-row-highlight {
    background: var(--bg-surface-hover);
    border-start-start-radius: 0;
    border-end-start-radius: 0;
    box-shadow: inset 2px 0 0 0 var(--accent-blue, var(--text-primary));
  }

  :global(.palette-row-kind),
  :global(.palette-row-state) {
    flex: 0 0 auto;
  }

  .palette-row-label {
    flex: 1 1 auto;
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .palette-row-tag {
    color: var(--text-secondary);
    font-size: var(--font-size-xs);
    flex: 0 0 auto;
  }

  .palette-row-ref {
    font-family: var(--font-mono, monospace);
    font-variant-numeric: tabular-nums;
    display: inline-flex;
    align-items: center;
    gap: 4px;
  }

  .palette-row-meta {
    color: var(--text-muted);
    font-size: var(--font-size-xs);
    flex: 0 0 auto;
    font-variant-numeric: tabular-nums;
  }

  .palette-row-branch {
    max-width: 150px;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    font-family: var(--font-mono, monospace);
  }

  .palette-row-disabled {
    color: var(--text-muted);
    cursor: default;
  }

  .palette-row-disabled:hover,
  .palette-row-disabled:focus-visible {
    background: transparent;
  }

  .palette-row-wrap {
    white-space: normal;
  }

  .palette-footer {
    padding: 6px 14px;
    border-top: 1px solid var(--border-muted);
    font-size: var(--font-size-xs);
    color: var(--text-secondary);
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    flex-wrap: wrap;
  }

  .palette-footer-hints,
  .palette-footer-prefixes {
    display: flex;
    align-items: center;
    gap: 12px;
  }

  .palette-footer-prefixes {
    gap: 6px;
  }

  .palette-prefix-chip {
    display: inline-flex;
    align-items: center;
    gap: var(--space-1);
    padding: 1px 6px;
    border: 1px solid var(--border-muted);
    border-radius: var(--radius-sm, 4px);
    background: transparent;
    color: var(--text-secondary);
    font-size: var(--font-size-2xs);
    cursor: pointer;
  }

  .palette-prefix-chip:hover {
    color: var(--text-primary);
    background: var(--bg-surface-hover);
  }

  .palette-prefix-chip code {
    font-family: var(--font-mono, monospace);
    color: var(--text-primary);
  }
</style>
