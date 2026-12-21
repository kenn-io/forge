<script lang="ts">
  import RepoPrivateIcon from "../shared/RepoPrivateIcon.svelte";
  import { Effect } from "effect";
  import { tick, untrack } from "svelte";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import type { AppServices } from "../../app/runtime.js";

  import type { ModalFrameAction } from "../../stores/keyboard/keyspec.js";
  import { getStores } from "../../context.js";
  import ItemStateChip from "../shared/ItemStateChip.svelte";
  import { formatRelativeTime, overlayScrollbars, SearchByMeaningHint, SegmentedControl, TextInput } from "@kenn-io/kit-ui";
  import Modal from "../shared/Modal.svelte";
  import type { Issue, PullRequest } from "../../api/types.js";
  import {
    buildIssueRoute,
    buildPullRequestRoute,
    type RoutedItemRef,
  } from "../../routes.js";
  import { repositoryKeyFromWire } from "../../api/repository-key.js";
  import type { DocsAPI } from "../../api/docs/api.js";
  import type { BodySnippet } from "../../api/docs/types.js";
  import { docsHref } from "../../api/docs/route.js";
  import {
    closePalette,
    isPaletteOpen,
  } from "../../stores/keyboard/palette-state.svelte.js";
  import { buildContext } from "../../stores/keyboard/context.svelte.js";
  import { getAllActions } from "../../stores/keyboard/registry.svelte.js";
  import { isActionVisible } from "../../stores/keyboard/visibility.js";
  import {
    groupResults,
    paletteItemKey,
    parsePaletteQuery,
  } from "../../stores/keyboard/palette-search.svelte.js";
  import {
    itemSearchQueryFor,
    searchPaletteItems,
    type PaletteItemMatches,
  } from "../../stores/keyboard/palette-items.js";
  import {
    pruneStale,
    readRecents,
    writeRecent,
  } from "../../stores/keyboard/recents.svelte.js";
  import {
    rankByMeaning,
    readSearchMode,
    SEARCH_BY_MEANING_SETTINGS,
    semanticFailureMessage,
    semanticQueryFor,
    semanticSearchOff,
    writeSearchMode,
    type PaletteSearchMode,
    type SemanticMatches,
  } from "../../stores/keyboard/palette-semantic.js";
  import { navigate } from "../../stores/router.svelte.js";
  import type { Action, RecentsState } from "../../stores/keyboard/types.js";

  const RECENT_CAP = 8;
  const DOC_SEARCH_DISPLAY_LIMIT = 10;
  const ITEM_SEARCH_DEBOUNCE_MS = 75;
  const MODE_SEARCH_DEBOUNCE_MS = 150;
  // Each semantic query embeds the text on the server, so wait for a pause
  // in typing.
  const SEMANTIC_SEARCH_DEBOUNCE_MS = 300;
  const SEARCH_MODE_OPTIONS = [
    { value: "text", label: "Title" },
    { value: "meaning", label: "Meaning", title: "Rank titles, descriptions, and comments by meaning" },
  ];

  interface DocResult {
    kind: "doc";
    folder: string;
    folder_name: string;
    rel_path: string;
    hit_type: "filename" | "body";
    line?: number | undefined;
    snippet?: BodySnippet | undefined;
  }

  type SemanticSearchResult =
    | ({ ok: true } & SemanticMatches)
    | { ok: false; error: string; off: boolean };

  type ItemSearchResult =
    | ({ ok: true } & PaletteItemMatches)
    | { ok: false; error: string };

  type DocsSearchResult =
    | { ok: true; rows: DocResult[]; truncated: boolean; warnings?: string[] | undefined }
    | { ok: false; error: string };

  interface Props {
    docsSearch?: DocsAPI["searchAll"] | undefined;
    onOpenDoc?: ((folder: string, relPath: string) => void) | undefined;
    onOpenItem?: ((ref: RoutedItemRef) => void) | undefined;
  }

  let {
    docsSearch = undefined,
    onOpenDoc = undefined,
    onOpenItem = undefined,
  }: Props = $props();

  // getStores() returns undefined when the palette is mounted outside the
  // <Provider> context (notably the unit-test fixture in
  // Palette.svelte.test.ts). In that case the search inputs collapse to empty
  // arrays and the palette still renders so downstream tests can drive the
  // shell without setting up a full app context.
  const stores = getStores() as
    | ReturnType<typeof getStores>
    | undefined;

  let paletteEl: HTMLDivElement | undefined = $state();
  let query = $state("");
  let highlightIndex = $state(0);
  let highlightMoved = false;
  let recents = $state<RecentsState>({ version: 1, items: [] });
  let docsResult = $state<DocsSearchResult | null>(null);
  let modeLoading = $state(false);
  let searchMode = $state<PaletteSearchMode>(readSearchMode());
  let semanticResult = $state<SemanticSearchResult | null>(null);
  let semanticLoading = $state(false);
  let itemSearchResult = $state<ItemSearchResult | null>(null);
  let itemSearchLoading = $state(false);
  let inputEl = $state<HTMLInputElement | undefined>();
  const runtime = getAppRuntime();

  const parsed = $derived(parsePaletteQuery(query));
  const semanticQuery = $derived(semanticQueryFor(searchMode, parsed));
  const itemSearchQuery = $derived(
    isPaletteOpen() ? itemSearchQueryFor(semanticQuery !== null, parsed) : null,
  );

  // Hydrate recents on open and reset query on close so reopening starts fresh.
  $effect(() => {
    if (!isPaletteOpen()) {
      untrack(() => {
        query = "";
      });
      return;
    }
    untrack(() => {
      pruneStale();
      recents = readRecents();
    });
  });
  const visibleCommands = $derived.by(() => {
    if (!stores) {
      // Test-fixture path: with no Provider there is no Context to evaluate
      // `when` predicates against, so surface every registered action so the
      // unit tests can drive preview/highlight behavior without standing up
      // the full app context. Production callers always provide stores.
      return getAllActions();
    }
    const ctx = buildContext(stores);
    return getAllActions().filter((a) => isActionVisible(a, ctx));
  });
  const grouped = $derived(
    groupResults({
      commands: visibleCommands,
      pulls: stores ? stores.pulls.getPulls() : [],
      issues: stores ? stores.issues.getIssues() : [],
      parsed,
    }),
  );
  const modeDocRows = $derived<DocResult[]>(
    docsResult?.ok ? docsResult.rows : [],
  );
  const modeFeedbackCount = $derived(
    (modeLoading ? 1 : 0) +
      (docsResult?.ok === false ? 1 : 0) +
      (semanticLoading || semanticResult?.ok === false ? 1 : 0) +
      (itemSearchLoading || itemSearchResult?.ok === false ? 1 : 0),
  );
  // Meaning mode replaces matches with the server's semantic ranking; Title
  // mode shows instant local matches while the server search runs across all
  // PRs and issues (open, closed, and merged), then adopts the server response.
  const shownPulls = $derived<PullRequest[]>(
    semanticQuery !== null
      ? semanticResult?.ok ? semanticResult.pulls : []
      : itemSearchQuery !== null && itemSearchResult?.ok
        ? itemSearchResult.pulls
        : grouped.pulls,
  );
  const shownIssues = $derived<Issue[]>(
    semanticQuery !== null
      ? semanticResult?.ok ? semanticResult.issues : []
      : itemSearchQuery !== null && itemSearchResult?.ok
        ? itemSearchResult.issues
        : grouped.issues,
  );

  function setSearchMode(value: string): void {
    searchMode = value === "meaning" ? "meaning" : "text";
    writeSearchMode(searchMode);
    inputEl?.focus();
  }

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
    const execution = untrack(() => runtime.runCommand(
      Effect.sleep(`${SEMANTIC_SEARCH_DEBOUNCE_MS} millis`).pipe(
        Effect.andThen(rankByMeaning(semantic)),
        Effect.tap((matches) => Effect.sync(() => {
          semanticResult = { ok: true, ...matches };
        })),
        Effect.ensuring(Effect.sync(() => {
          semanticLoading = false;
        })),
      ),
      {
        operation: "rank command palette items by meaning",
        safeContext: { queryLength: semantic.query.length, scope: semantic.scope },
        onFailure: (failure) => {
          semanticResult = { ok: false, error: semanticFailureMessage(failure), off: semanticSearchOff(failure) };
        },
      },
    ));
    return execution.interrupt;
  });

  $effect(() => {
    const search = itemSearchQuery;
    if (search === null) {
      itemSearchResult = null;
      itemSearchLoading = false;
      return;
    }

    itemSearchResult = null;
    itemSearchLoading = true;
    const execution = untrack(() => runtime.runCommand(
      Effect.sleep(`${ITEM_SEARCH_DEBOUNCE_MS} millis`).pipe(
        Effect.andThen(searchPaletteItems(search)),
        Effect.tap((matches) => Effect.sync(() => {
          showItemSearchResult({ ok: true, ...matches });
        })),
        Effect.ensuring(Effect.sync(() => {
          itemSearchLoading = false;
        })),
      ),
      {
        operation: "search command palette items",
        safeContext: { queryLength: search.query.length, scope: search.scope },
        onFailure: (failure) => {
          showItemSearchResult({
            ok: false,
            error: semanticFailureMessage(failure, "Search failed"),
          });
        },
      },
    ));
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
    const execution = untrack(() => runtime.runCommand(
      Effect.sleep(`${MODE_SEARCH_DEBOUNCE_MS} millis`).pipe(
        Effect.andThen(
          Effect.tryPromise({
            try: (signal) => search(q, DOC_SEARCH_DISPLAY_LIMIT + 1, signal),
            catch: (cause) => cause,
          }),
        ),
        Effect.tap((response) => Effect.sync(() => {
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
          docsResult = {
            ok: true,
            rows: truncated ? rows.slice(0, DOC_SEARCH_DISPLAY_LIMIT) : rows,
            truncated,
            ...(response.warnings !== undefined ? { warnings: response.warnings } : {}),
          };
        })),
        Effect.ensuring(Effect.sync(() => {
          modeLoading = false;
        })),
      ),
      {
        operation: "search command palette modes",
        safeContext: { queryLength: q.length },
        onFailure: (failure) => {
          docsResult = { ok: false, error: failure instanceof Error ? failure.message : String(failure) };
        },
      },
    ));
    return execution.interrupt;
  });

  type RecentResult =
    | { kind: "recent-pr"; ref: RoutedItemRef; lastSelectedAt: string }
    | { kind: "recent-issue"; ref: RoutedItemRef; lastSelectedAt: string };

  type FlatResult =
    | { kind: "command"; item: Action }
    | { kind: "pull"; item: PullRequest }
    | { kind: "issue"; item: Issue }
    | { kind: "doc"; item: DocResult }
    | RecentResult;

  // Recents only appear in the empty-state view (no query, default scope).
  // Reserved prefixes (`repo:`, `ws:`) and any active filter/scope take over
  // and hide the recents section so the user's typed intent dominates.
  const recentResults = $derived<RecentResult[]>(
    parsed.scope === "all" && parsed.query === ""
      ? recents.items.slice(0, RECENT_CAP).map<RecentResult>((item) =>
          item.kind === "pr"
            ? {
                kind: "recent-pr",
                ref: item.ref,
                lastSelectedAt: item.lastSelectedAt,
              }
            : {
                kind: "recent-issue",
                ref: item.ref,
                lastSelectedAt: item.lastSelectedAt,
              },
        )
      : [],
  );

  const hasResults = $derived(
    grouped.commands.length +
      shownPulls.length +
      shownIssues.length +
      modeDocRows.length +
      modeFeedbackCount +
      recentResults.length >
      0,
  );

  const flatResults = $derived<FlatResult[]>([
    ...recentResults,
    ...grouped.commands.map<FlatResult>((c) => ({ kind: "command", item: c })),
    ...shownPulls.map<FlatResult>((p) => ({ kind: "pull", item: p })),
    ...shownIssues.map<FlatResult>((i) => ({ kind: "issue", item: i })),
    ...modeDocRows.map<FlatResult>((item) => ({ kind: "doc", item })),
  ]);

  // Reset the highlight when the palette, query, or search mode changes.
  // The first match is the assumed pick, and keeping a stale offset across
  // keystrokes makes the preview jump around as the result list rebuilds.
  $effect(() => {
    void [query, searchMode, isPaletteOpen()];
    untrack(() => {
      [highlightIndex, highlightMoved] = [0, false];
    });
  });

  // Clamp highlightIndex back into range when the result list shrinks. When
  // empty, leave it at 0 — `highlighted` will still be null.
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

  const highlighted = $derived<FlatResult | null>(
    flatResults[highlightIndex] ?? null,
  );

  function isSameResult(a: FlatResult, b: FlatResult): boolean {
    if (a.kind === "pull" && b.kind === "pull") return paletteItemKey(a.item) === paletteItemKey(b.item);
    if (a.kind === "issue" && b.kind === "issue") return paletteItemKey(a.item) === paletteItemKey(b.item);
    return "item" in a && "item" in b && a.item === b.item;
  }

  // The server's rows replace the loaded matches, so the same index can name a
  // different item. Follow the highlighted item, or go back to the first result
  // when it is gone.
  function showItemSearchResult(result: ItemSearchResult): void {
    const previous = highlightMoved ? highlighted : null;
    itemSearchResult = result;
    highlightIndex = previous === null
      ? 0
      : Math.max(0, flatResults.findIndex((row) => isSameResult(row, previous)));
  }

  // Scroll the highlighted row into view when arrow keys move past the
  // visible window. Without this, the highlight class moves but the
  // .palette-list scroll position doesn't follow, leaving the user staring
  // at a list where the "selected" row is offscreen. jsdom (used by the
  // unit tests) doesn't implement scrollIntoView, so guard the call.
  $effect(() => {
    void highlightIndex;
    if (!paletteEl) return;
    const row = paletteEl.querySelector<HTMLElement>(".palette-row-highlight");
    if (row && typeof row.scrollIntoView === "function") {
      row.scrollIntoView({ block: "nearest" });
    }
  });

  // Owner, name, and number repeat across providers and hosts, and Meaning
  // mode searches every repository, so row keys name the provider and host.
  function itemKey(provider: string, platformHost: string | undefined, repoPath: string, num: number): string {
    return `${provider}|${platformHost ?? ""}|${repoPath}#${num}`;
  }

  function pullKey(pr: PullRequest): string {
    return itemKey(pr.repo.provider, pr.repo.platform_host, pr.repo.repo_path, pr.Number);
  }

  function refMatchesPull(ref: RoutedItemRef, pr: PullRequest): boolean {
    return (
      ref.repoPath === pr.repo.repo_path &&
      ref.number === pr.Number &&
      ref.provider === pr.repo.provider &&
      (ref.platformHost ?? "") === (pr.repo.platform_host ?? "")
    );
  }

  function refMatchesIssue(ref: RoutedItemRef, issue: Issue): boolean {
    return (
      ref.repoPath === issue.repo.repo_path &&
      ref.number === issue.Number &&
      ref.provider === issue.repo.provider &&
      (ref.platformHost ?? "") === (issue.repo.platform_host ?? "")
    );
  }

  function loadedPullFor(ref: RoutedItemRef): PullRequest | undefined {
    if (!stores) return undefined;
    return stores.pulls.getPulls().find((pr) => refMatchesPull(ref, pr));
  }

  function loadedIssueFor(ref: RoutedItemRef): Issue | undefined {
    if (!stores) return undefined;
    return stores.issues.getIssues().find((issue) => refMatchesIssue(ref, issue));
  }

  function openItem(ref: RoutedItemRef): void {
    if (onOpenItem) {
      onOpenItem(ref);
      return;
    }
    navigate(ref.itemType === "pr" ? buildPullRequestRoute(ref) : buildIssueRoute(ref));
  }

  function runHighlighted(): void {
    const result = highlighted;
    if (result === null) return;
    if (result.kind === "command") {
      // Close before invoking the handler so navigation-style commands
      // (e.g. nav.settings) don't race the modal teardown — the route
      // change can unmount the palette host while the handler runs.
      const action = result.item;
      const ctxStores = stores;
      closePalette();
      // The unit-test fixture mounts the palette without a Provider, so
      // `stores` is undefined and `buildContext` cannot run. Hand the
      // handler an empty context object in that case — production
      // actions all read `stores()` via their own getter, so the only
      // handlers that actually invoke through the test fixture are the
      // simple ones the unit tests register.
      const ctx = ctxStores
        ? buildContext(ctxStores)
        : ({} as ReturnType<typeof buildContext>);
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
      // Persist before navigating so the recents store reflects the pick
      // even if the route change tears the palette down before any
      // post-navigate hooks would run.
      writeRecent("pr", ref);
      closePalette();
      openItem(ref);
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
      writeRecent("issue", ref);
      closePalette();
      openItem(ref);
      return;
    }
    if (result.kind === "doc") {
      closePalette();
      if (onOpenDoc) onOpenDoc(result.item.folder, result.item.rel_path);
      else navigate(docsHref({ mode: "docs", folder: result.item.folder, doc: result.item.rel_path }));
      return;
    }
    if (result.kind === "recent-pr") {
      // Refresh the timestamp + bump to the front. The destination view
      // tolerates a missing record itself, so we don't pre-filter recents
      // against the currently-loaded pulls.
      writeRecent("pr", result.ref);
      closePalette();
      openItem(result.ref);
      return;
    }
    // recent-issue
    writeRecent("issue", result.ref);
    closePalette();
    openItem(result.ref);
  }

  function openSearchByMeaningSettings(): void {
    closePalette();
    navigate(SEARCH_BY_MEANING_SETTINGS);
  }

  function runCommandAfterClose(
    action: Action,
    ctx: ReturnType<typeof buildContext>,
  ): void {
    runtime.runCommand(
      Effect.promise(() => tick()).pipe(
        Effect.andThen(
          Effect.try({
            try: () => untrack(() => action.handler(ctx)),
            catch: (cause) => cause,
          }).pipe(
            Effect.flatMap(
              (result): Effect.Effect<void, unknown, AppServices> =>
                result === undefined ? Effect.void : result,
            ),
          ),
        ),
        Effect.catch((error) =>
          Effect.sync(() => {
            // Mirror dispatch.svelte.ts/runHandler: log and keep the palette
            // host alive so a throwing handler doesn't crash the app.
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

  function selectRowAt(index: number): void {
    highlightIndex = index;
    runHighlighted();
  }

  function bodyExcerpt(body: string | undefined): string {
    if (!body) return "";
    return body.slice(0, 200);
  }

  function onPaletteKeyDown(e: KeyboardEvent): void {
    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      const last = flatResults.length - 1;
      if (last < 0) return;
      const next = Math.max(0, Math.min(last, highlightIndex + (e.key === "ArrowDown" ? 1 : -1)));
      highlightMoved ||= next !== highlightIndex;
      highlightIndex = next;
    } else if (e.key === "Enter") {
      e.preventDefault();
      runHighlighted();
    }
  }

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
  <Modal
    open
    ariaLabel="Command palette"
    width={920}
    frameId="palette"
    actions={modalActions}
    onClose={closePalette}
  >
    <div bind:this={paletteEl} class="palette">
      <TextInput
        class="palette-input"
        block
        size="md"
        value={query}
        placeholder={searchMode === "meaning"
          ? "Describe the work to find, or search commands and docs..."
          : "Search PRs, issues, commands, docs..."}
        ariaLabel="Search command palette"
        autofocus
        bind:inputEl
        oninput={(value) => (query = value)}
        onkeydown={onPaletteKeyDown}
      >
        {#snippet suffix()}
          <SegmentedControl
            ariaLabel="Match pull requests and issues by"
            options={SEARCH_MODE_OPTIONS}
            value={searchMode}
            onchange={setSearchMode}
          />
        {/snippet}
      </TextInput>
    <div class="palette-body">
      <div class="palette-list" {@attach overlayScrollbars({ axis: "y" })}>
        {#if parsed.scope === "reserved"}
          <div class="palette-row palette-row-disabled">
            Repo and workspace search land in v2. Try
            <code>pr:</code>
            or
            <code>issue:</code>
            instead.
          </div>
        {:else if !hasResults}
          <div class="palette-row palette-row-disabled">No results</div>
        {:else}
          {#if recentResults.length > 0}
            <div class="palette-group">
              <div class="palette-group-header">Recently used</div>
              {#each recentResults as recent, ri (recent.kind + "|" + itemKey(recent.ref.provider, recent.ref.platformHost, recent.ref.repoPath, recent.ref.number))}
                {@const flatIdx = ri}
                <button
                  class="palette-row {flatIdx === highlightIndex
                    ? 'palette-row-highlight'
                    : ''}"
                  type="button"
                  onclick={() => selectRowAt(flatIdx)}
                >
                  <span class="palette-row-tag">
                    {recent.ref.owner}/{recent.ref.name} #{recent.ref.number}
                  </span>
                  <span class="palette-row-label">
                    {recent.kind === "recent-pr" ? "PR" : "Issue"}
                  </span>
                </button>
              {/each}
            </div>
          {/if}
          {#if grouped.commands.length > 0}
            <div class="palette-group">
              <div class="palette-group-header">Commands</div>
              {#each grouped.commands as command, ci (command.id)}
                {@const flatIdx = recentResults.length + ci}
                <button
                  class="palette-row {flatIdx === highlightIndex
                    ? 'palette-row-highlight'
                    : ''}"
                  type="button"
                  onclick={() => selectRowAt(flatIdx)}
                >
                  <span class="palette-row-label">{command.label}</span>
                  <span class="palette-row-tag">{command.id}</span>
                </button>
              {/each}
            </div>
          {/if}
          {#if semanticLoading}
            <div class="palette-group">
              <div class="palette-group-header">Pull requests and issues</div>
              <div class="palette-row palette-row-disabled">Ranking by meaning...</div>
            </div>
          {:else if semanticResult?.ok === false}
            <div class="palette-group">
              <div class="palette-group-header">Pull requests and issues</div>
              {#if semanticResult.off}
                <div class="palette-row palette-row-disabled">
                  <SearchByMeaningHint labels={{ turnOn: "Set up" }} onturnon={openSearchByMeaningSettings} />
                </div>
              {:else}
                <div class="palette-row palette-row-disabled palette-row-wrap">{semanticResult.error}</div>
              {/if}
            </div>
          {/if}
          {#if itemSearchLoading && shownPulls.length === 0 && shownIssues.length === 0}
            <div class="palette-group">
              <div class="palette-group-header">Pull requests and issues</div>
              <div class="palette-row palette-row-disabled">Searching...</div>
            </div>
          {:else if itemSearchResult?.ok === false && shownPulls.length === 0 && shownIssues.length === 0}
            <div class="palette-group">
              <div class="palette-group-header">Pull requests and issues</div>
              <div class="palette-row palette-row-disabled palette-row-wrap">{itemSearchResult.error}</div>
            </div>
          {/if}
          {#if shownPulls.length > 0 || (itemSearchLoading && (parsed.scope === "all" || parsed.scope === "pr") && shownPulls.length > 0) || (itemSearchResult?.ok === false && shownPulls.length > 0)}
            <div class="palette-group">
              <div class="palette-group-header">Pull requests</div>
              {#if itemSearchLoading}
                <div class="palette-row palette-row-disabled">Searching...</div>
              {:else if itemSearchResult?.ok === false}
                <div class="palette-row palette-row-disabled palette-row-wrap">{itemSearchResult.error}</div>
              {/if}
              {#each shownPulls as pr, pi (pullKey(pr))}
                {@const flatIdx =
                  recentResults.length + grouped.commands.length + pi}
                <button
                  class="palette-row {flatIdx === highlightIndex
                    ? 'palette-row-highlight'
                    : ''}"
                  type="button"
                  onclick={() => selectRowAt(flatIdx)}
                >
                  <span class="palette-row-tag">
                    {pr.repo_owner}/{pr.repo_name} #{pr.Number}<RepoPrivateIcon isPrivate={pr.repo.private} />
                  </span>
                  <span class="palette-row-label">{pr.Title}</span>
                  <ItemStateChip state={(pr.IsDraft ? "draft" : pr.State).toLowerCase()} class="palette-row-state" />
                </button>
              {/each}
            </div>
          {/if}
          {#if shownIssues.length > 0}
            <div class="palette-group">
              <div class="palette-group-header">Issues</div>
              {#each shownIssues as issue, ii (itemKey(issue.repo.provider, issue.repo.platform_host, issue.repo.repo_path, issue.Number))}
                {@const flatIdx =
                  recentResults.length +
                  grouped.commands.length +
                  shownPulls.length +
                  ii}
                <button
                  class="palette-row {flatIdx === highlightIndex
                    ? 'palette-row-highlight'
                    : ''}"
                  type="button"
                  onclick={() => selectRowAt(flatIdx)}
                >
                  <span class="palette-row-tag">
                    {issue.repo_owner}/{issue.repo_name} #{issue.Number}<RepoPrivateIcon isPrivate={issue.repo.private} />
                  </span>
                  <span class="palette-row-label">{issue.Title}</span>
                  <ItemStateChip state={issue.State.toLowerCase()} class="palette-row-state" />
                </button>
              {/each}
            </div>
          {/if}
          {#if modeLoading}
            <div class="palette-group">
              <div class="palette-group-header">Docs</div>
              <div class="palette-row palette-row-disabled">Searching docs...</div>
            </div>
          {/if}
          {#if docsResult?.ok === false}
            <div class="palette-group">
              <div class="palette-group-header">Docs</div>
              <div class="palette-row palette-row-disabled">Docs search failed: {docsResult.error}</div>
            </div>
          {:else if modeDocRows.length > 0}
            <div class="palette-group">
              <div class="palette-group-header">Docs</div>
              {#each modeDocRows as doc, di (doc.folder + "/" + doc.rel_path)}
                {@const flatIdx =
                  recentResults.length +
                  grouped.commands.length +
                  shownPulls.length +
                  shownIssues.length +
                  di}
                <button
                  class="palette-row {flatIdx === highlightIndex
                    ? 'palette-row-highlight'
                    : ''}"
                  type="button"
                  onclick={() => selectRowAt(flatIdx)}
                >
                  <span class="palette-row-tag">{doc.folder_name}</span>
                  <span class="palette-row-label">{doc.rel_path}</span>
                </button>
              {/each}
            </div>
          {/if}
        {/if}
      </div>
      <div class="palette-preview" {@attach overlayScrollbars({ axis: "y" })}>
        {#if highlighted === null}
          <div class="preview-empty">Highlight a result to preview it</div>
        {:else if highlighted.kind === "command"}
          {@const action = highlighted.item}
          <div class="preview-title">{action.label}</div>
          <div class="preview-subtitle">Scope: {action.scope}</div>
          <div class="preview-meta">Available when: context-conditional</div>
        {:else if highlighted.kind === "pull"}
          {@const pr = highlighted.item}
          <div class="preview-header">
            <div class="preview-title">{pr.Title}</div>
            <ItemStateChip
              state={(pr.IsDraft ? "draft" : pr.State).toLowerCase()}
              class="preview-badge"
            />
          </div>
          <div class="preview-subtitle">
            {pr.repo_owner}/{pr.repo_name} #{pr.Number}
          </div>
          {#if pr.UpdatedAt}
            <div class="preview-meta">Updated {formatRelativeTime(pr.UpdatedAt)}</div>
          {/if}
          {#if pr.Body}
            <div class="preview-body">{bodyExcerpt(pr.Body)}</div>
          {/if}
        {:else if highlighted.kind === "issue"}
          {@const issue = highlighted.item}
          <div class="preview-header">
            <div class="preview-title">{issue.Title}</div>
            <ItemStateChip
              state={issue.State.toLowerCase()}
              class="preview-badge"
            />
          </div>
          <div class="preview-subtitle">
            {issue.repo_owner}/{issue.repo_name} #{issue.Number}
          </div>
          {#if issue.UpdatedAt}
            <div class="preview-meta">Updated {formatRelativeTime(issue.UpdatedAt)}</div>
          {/if}
          {#if issue.Body}
            <div class="preview-body">{bodyExcerpt(issue.Body)}</div>
          {/if}
        {:else if highlighted.kind === "doc"}
          {@const doc = highlighted.item}
          <div class="preview-title">{doc.rel_path}</div>
          <div class="preview-subtitle">{doc.folder_name}</div>
          <div class="preview-meta">
            {doc.hit_type === "body" && doc.line ? `Line ${doc.line}` : "Filename match"}
          </div>
          {#if doc.snippet}
            <div class="preview-body">{doc.snippet.text}</div>
          {/if}
        {:else if highlighted.kind === "recent-pr"}
          {@const ref = highlighted.ref}
          {@const loaded = loadedPullFor(ref)}
          <div class="preview-title">
            {loaded ? loaded.Title : `${ref.owner}/${ref.name} #${ref.number}`}
          </div>
          <div class="preview-subtitle">
            {ref.provider}{ref.platformHost ? ` · ${ref.platformHost}` : ""}
          </div>
          <div class="preview-meta">
            Last used {formatRelativeTime(highlighted.lastSelectedAt)}
          </div>
          {#if loaded?.Body}
            <div class="preview-body">{bodyExcerpt(loaded.Body)}</div>
          {/if}
        {:else}
          {@const ref = highlighted.ref}
          {@const loaded = loadedIssueFor(ref)}
          <div class="preview-title">
            {loaded ? loaded.Title : `${ref.owner}/${ref.name} #${ref.number}`}
          </div>
          <div class="preview-subtitle">
            {ref.provider}{ref.platformHost ? ` · ${ref.platformHost}` : ""}
          </div>
          <div class="preview-meta">
            Last used {formatRelativeTime(highlighted.lastSelectedAt)}
          </div>
          {#if loaded?.Body}
            <div class="preview-body">{bodyExcerpt(loaded.Body)}</div>
          {/if}
        {/if}
      </div>
    </div>
      <div class="palette-footer">
        <span>up/down navigate</span>
        <span>enter run</span>
        <span>esc close</span>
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
    grid-template-rows: auto minmax(0, 1fr) auto;
  }

  :global(.palette-input.kit-text-input) {
    height: 48px;
    padding: 0 16px;
    border: none;
    border-bottom: 1px solid var(--border-muted);
    border-radius: 0;
    background: transparent;
    font-size: var(--font-size-lg);
  }

  .palette-body {
    display: grid;
    grid-template-columns: 420px 1fr;
    overflow: hidden;
  }

  .palette-list {
    border-right: 1px solid var(--border-muted);
    overflow-y: auto;
  }

  .palette-group {
    padding: 4px 0;
  }

  .palette-group-header {
    padding: 6px 16px 4px;
    font-size: var(--font-size-2xs);
    font-weight: 600;
    letter-spacing: var(--letter-spacing-label, 0.06em);
    text-transform: var(--label-transform, uppercase);
    color: var(--text-secondary);
  }

  .palette-row {
    width: 100%;
    display: flex;
    align-items: center;
    gap: var(--space-3);
    padding: 6px 16px;
    background: transparent;
    border: none;
    color: var(--text-primary);
    font-size: var(--font-size-md);
    text-align: left;
    cursor: pointer;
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

  .palette-row-label {
    flex: 1 1 auto;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .palette-row-tag {
    color: var(--text-secondary);
    font-size: var(--font-size-xs);
    flex: 0 0 auto;
  }

  :global(.palette-row-state) {
    flex: 0 0 auto;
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

  .palette-row-disabled code {
    font-family: var(--font-mono, monospace);
    font-size: var(--font-size-xs);
    padding: 1px 4px;
    border-radius: 3px;
    background: var(--bg-surface-hover);
    margin: 0 2px;
  }

  .palette-preview {
    padding: 16px;
    overflow-y: auto;
    display: flex;
    flex-direction: column;
    gap: 8px;
  }

  .preview-empty {
    color: var(--text-muted);
    font-size: var(--font-size-sm);
    font-style: italic;
  }

  .preview-header {
    display: flex;
    align-items: center;
    gap: 8px;
  }

  .preview-title {
    color: var(--text-primary);
    font-size: var(--font-size-lg);
    font-weight: 600;
    flex: 1 1 auto;
  }

  .preview-subtitle {
    color: var(--text-secondary);
    font-size: var(--font-size-sm);
  }

  .preview-meta {
    color: var(--text-muted);
    font-size: var(--font-size-xs);
  }

  .preview-body {
    color: var(--text-primary);
    font-size: var(--font-size-sm);
    line-height: 1.5;
    white-space: pre-wrap;
    margin-top: 4px;
  }

  .palette-footer {
    padding: 6px 12px;
    border-top: 1px solid var(--border-muted);
    font-size: var(--font-size-xs);
    color: var(--text-secondary);
    display: flex;
    gap: 16px;
  }
</style>
