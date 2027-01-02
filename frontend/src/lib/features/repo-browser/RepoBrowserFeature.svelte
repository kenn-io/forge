<script lang="ts">
  import { overlayScrollbars, SearchInput, Tabs, Typeahead, type TypeaheadOption, foldText } from "@kenn-io/kit-ui";
  import { Effect, Exit } from "effect";
  import { onDestroy, untrack } from "svelte";
  import { SvelteMap } from "svelte/reactivity";
  import { buildRepoBrowserRoute, type RepoBrowserRouteRef, type RepoBrowserViewMode } from "../../routes.js";
  import type { RepoBrowserStore } from "../../stores/repo-browser.svelte.js";
  import { diffFileCategoryOptions, type DiffFileCategoryFilter } from "../../utils/diff-categories.js";
  import PierreFileTree from "../../components/diff/PierreFileTree.svelte";
  import { SplitResizeHandle, type SplitResizeEvent } from "@kenn-io/kit-ui";
  import type { FileTreeEntry, FileTreeRowTextDecoration } from "../../components/diff/file-tree-entry.js";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import type { SourceBrowserFileEntry } from "../../utils/source-browser-files.js";
  import type { RepoBrowserCommit, RepoBrowserRef } from "../../api/types.js";
  import DocMarkdownView from "../../components/docs/DocMarkdownView.svelte";
  import { RefreshIcon, ExternalLinkIcon, SpinnerIcon } from "../../icons";
  import {
    buildForgeHref,
    formatRepoBrowserCommitAge,
    formatRepoBrowserCommitDate,
    formatRepoBrowserFileSize,
    isRepoBrowserMarkdownPath,
  } from "./repoBrowserViewState.js";
  import PierreFileContents from "./PierreFileContents.svelte";
  import { apiBaseURL } from "../../api/runtime.js";
  import {
    getGetRepoBrowserAssetOnHostUrl,
    getGetRepoBrowserAssetUrl,
  } from "../../api/generated/repositories/repositories.js";
  import { buildImageIndex, isAssetRef, type FolderIndex } from "../../api/docs/folderLinks";
  import { observeResizes } from "../../browser/observers.js";
  import { SPLIT_HANDLE_SIZE } from "../../utils/split-handle.js";
  import { chooseRepoBrowserInitialPath } from "../../utils/repo-browser-path.js";

  type RepoBrowserFeatureRoute = {
    page: "repo-browser";
    provider: string;
    platformHost?: string | undefined;
    repoPath: string;
    owner: string;
    name: string;
    refType?: string | undefined;
    refName?: string | undefined;
    refSHA?: string | undefined;
    path?: string | undefined;
    mode?: RepoBrowserViewMode | undefined;
    anchor?: string | undefined;
  };

  interface Props {
    store: RepoBrowserStore;
    route: RepoBrowserFeatureRoute;
    onRouteChange: (route: RepoBrowserRouteRef, options?: { replace?: boolean }) => void;
  }

  type RepoBrowserRouteUpdate = Partial<Pick<RepoBrowserFeatureRoute, "path" | "mode">> & {
    anchor?: string | null;
  };
  type RefPickerType = "branch" | "tag";

  const DEFAULT_FILES_WIDTH = 340;
  const DEFAULT_HISTORY_WIDTH = 320;
  const MIN_RAIL_WIDTH = 260;
  const MIN_VIEWER_WIDTH = 360;
  const RESIZE_HANDLE_WIDTH = SPLIT_HANDLE_SIZE;

  let { store, route, onRouteChange }: Props = $props();
  const runtime = getAppRuntime();
  const mounted = untrack(() => store.mount());

  onDestroy(() => {
    runtime.runCommand(mounted.stop(), {
      operation: "stop repository browser route",
      safeContext: {},
      onFailure: () => {},
    });
  });

  let repoLoadKey = "";
  let repoLoadAliasKey = "";
  let routeAnchorKey = "";
  let pathFilter = $state("");
  let selectedPathRevealKey = $state(0);
  let pendingMarkdownAnchor = $state(initialMarkdownAnchor());
  let refPickerType = $state<RefPickerType>("branch");
  let refPickerQuery = $state("");
  let refPickerError = $state("");
  let refPickerSelectionInFlight = $state(false);
  const refPickerRenderLimit = 100;
  let contentEl = $state<HTMLElement | null>(null);
  let sidebarEl = $state<HTMLElement | null>(null);
  let contentWidth = $state(0);
  let filesWidth = $state(DEFAULT_FILES_WIDTH);
  let filesResizeStartWidth = DEFAULT_FILES_WIDTH;
  let historyWidth = $state(DEFAULT_HISTORY_WIDTH);
  let historyResizeStartWidth = DEFAULT_HISTORY_WIDTH;
  let historyRailVisible = $state(true);
  let visibleTreePaths = $state.raw<readonly string[]>([]);
  const commitDecorationCache = new WeakMap<RepoBrowserCommit, FileTreeRowTextDecoration>();

  const selectedPath = $derived(store.getSelectedPath());
  const selectedRef = $derived(store.getSelectedRef());
  const lastChanged = $derived(store.getLastChanged());
  const selectedBlob = $derived(store.getBlob());
  const selectedCommitDetail = $derived(store.getSelectedCommit());
  const selectedFile = $derived(findSelectedFile(store.getFileEntries(), selectedPath));
  const selectedFileSize = $derived(selectedFile?.size ?? selectedBlob?.size ?? null);
  const selectedIsMarkdown = $derived(isRepoBrowserMarkdownPath(selectedPath));
  const viewMode = $derived(store.getViewMode());
  const canPreview = $derived(
    selectedIsMarkdown &&
      selectedBlob !== null &&
      !selectedBlob.binary &&
      !selectedBlob.too_large &&
      !selectedBlob.git_lfs,
  );
  const shownFiles = $derived.by(() => {
    const query = foldText(pathFilter.trim());
    const files = store.getVisibleFileEntries();
    if (!query) return files;
    return files.filter((entry) => foldText(entry.path).includes(query));
  });
  const treeEntries = $derived(shownFiles.map((file): FileTreeEntry => ({ path: file.path })));
  const categoryCounts = $derived(store.getFileCategoryCounts());
  const visibleCategoryOptions = $derived(
    diffFileCategoryOptions.filter((option) => option.value === "all" || categoryCounts[option.value] > 0),
  );
  const markdownIndex = $derived(buildMarkdownIndex(store.getFileEntries()));
  const forgeHref = $derived(buildForgeHref(route, store.getWebURL(), selectedRef, selectedPath));
  const branchRefs = $derived(store.getRefs().filter((ref) => refPickerRefType(ref) === "branch"));
  const tagRefs = $derived(store.getRefs().filter((ref) => refPickerRefType(ref) === "tag"));
  const refPickerFilteredRefs = $derived.by(() => {
    const query = foldText(refPickerQuery.trim());
    const refs = refPickerType === "branch" ? branchRefs : tagRefs;
    if (!query) return refs;
    return refs.filter((ref) => [ref.type, ref.name, ref.sha].some((part) => foldText(part).includes(query)));
  });
  const refPickerOptions = $derived<TypeaheadOption[]>(
    refPickerFilteredRefs.slice(0, refPickerRenderLimit).map((ref) => ({
      name: refKey(ref),
      label: ref.name || ref.sha.slice(0, 12),
      displayLabel: refOptionLabel(ref),
      meta: ref.sha.slice(0, 8),
    })),
  );
  const refPickerTruncated = $derived(refPickerFilteredRefs.length > refPickerRenderLimit);
  const refsLoadError = $derived.by(() => {
    const message = store.getRefsError();
    if (!message) return "";
    return `${message}. Refresh to retry.`;
  });
  const visibleRefPickerError = $derived(refPickerError || refsLoadError);

  $effect(() => {
    if (refPickerSelectionInFlight || refPickerError) return;
    const type = selectedRef ? refPickerRefType(selectedRef) : null;
    if (type) {
      refPickerType = type;
    } else if (branchRefs.length === 0 && tagRefs.length > 0) {
      refPickerType = "tag";
    }
  });

  $effect(() => {
    if (!contentEl || !sidebarEl) return;
    const contentTarget = contentEl;
    const sidebarTarget = sidebarEl;

    updateSplitMeasurements();

    const execution =
      typeof ResizeObserver === "undefined"
        ? undefined
        : untrack(() =>
            runtime.runCommand(
              Effect.scoped(
                observeResizes([contentTarget, sidebarTarget], updateSplitMeasurements).pipe(
                  Effect.andThen(Effect.never),
                ),
              ),
              { operation: "observe repository browser split", safeContext: {}, onFailure: () => {} },
            ),
          );

    window.addEventListener("resize", updateSplitMeasurements);
    return () => {
      window.removeEventListener("resize", updateSplitMeasurements);
      execution?.interrupt();
    };
  });

  $effect(() => {
    const nextRepoLoadKey = routeKey(route);
    applyRouteAnchor(route);
    if (nextRepoLoadKey !== repoLoadKey && nextRepoLoadKey !== repoLoadAliasKey) {
      repoLoadKey = nextRepoLoadKey;
      repoLoadAliasKey = "";
      untrack(() => loadRoute(route));
      return;
    }
    const currentPath = untrack(() => store.getSelectedPath());
    if (route.path && route.path !== currentPath) {
      const nextPath = route.path;
      untrack(() => syncRoutePath(nextPath));
    }
    const nextMode = routeViewMode(route);
    const currentMode = untrack(() => store.getViewMode());
    if (nextMode !== currentMode) {
      store.setViewMode(nextMode);
    }
  });

  $effect(() => {
    const currentTree = store.getTree();
    const ref = selectedRef;
    const paths = visibleTreePaths;
    if (currentTree.length === 0 || !ref || paths.length === 0) return;
    void ref.type;
    void ref.name;
    void ref.sha;
    untrack(() => {
      runtime.runCommand(mounted.loadLastChanged(paths), {
        operation: "load visible repository last-changed metadata",
        safeContext: { count: paths.length },
        onFailure: () => {},
      });
    });
  });

  function routeKey(value: RepoBrowserFeatureRoute): string {
    const refSHA = value.refSHA ?? (value.refType === "commit" ? (value.refName ?? "") : "");
    return [
      value.provider,
      value.platformHost ?? "",
      value.repoPath,
      value.refType ?? "",
      value.refName ?? "",
      refSHA,
    ].join("\0");
  }

  function loadRoute(value: RepoBrowserFeatureRoute): void {
    const requestedLoadKey = routeKey(value);
    store.setViewMode(routeViewMode(value));
    const requestedRef = routeRef(value);
    const program = mounted
      .loadRepo(repoRef(value), {
        ...(requestedRef ? { ref: requestedRef } : {}),
        path: value.path ?? null,
      })
      .pipe(
        Effect.tap(() =>
          Effect.sync(() => {
            repoLoadKey = requestedLoadKey;
            repoLoadAliasKey = routeKeyWithSelectedRef(value);
            if (!value.path) {
              const selectedPath = store.getSelectedPath();
              if (selectedPath) pushRoute({ path: selectedPath }, { replace: true });
            }
            selectedPathRevealKey += 1;
          }),
        ),
      );
    runtime.runCommand(program, {
      operation: "load repository browser route",
      safeContext: {
        provider: value.provider,
        platformHost: value.platformHost ?? "",
        owner: value.owner,
        name: value.name,
        repoPath: value.repoPath,
      },
      onFailure: () => {},
    });
  }

  function repoRef(value: RepoBrowserFeatureRoute) {
    return {
      provider: value.provider,
      ...(value.platformHost ? { platformHost: value.platformHost } : {}),
      owner: value.owner,
      name: value.name,
      repoPath: value.repoPath,
    };
  }

  function routeRef(value: RepoBrowserFeatureRoute): RepoBrowserRef | undefined {
    if (!value.refType && !value.refName && !value.refSHA) return undefined;
    const type = value.refType ?? "branch";
    return {
      type,
      name: value.refName ?? value.refSHA ?? "",
      sha: value.refSHA ?? (type === "commit" ? (value.refName ?? "") : ""),
      stale: false,
    };
  }

  function routeViewMode(value: RepoBrowserFeatureRoute): RepoBrowserViewMode {
    return value.mode ?? "source";
  }

  function routeKeyWithSelectedRef(value: RepoBrowserFeatureRoute): string {
    const ref = store.getSelectedRef();
    return routeKey({
      ...value,
      ...(ref
        ? {
            refType: ref.type,
            refName: ref.name,
            refSHA: ref.sha,
          }
        : {}),
    });
  }

  function pushRoute(update: RepoBrowserRouteUpdate = {}, options?: { replace?: boolean }): void {
    const ref = store.getSelectedRef();
    const path = update.path ?? store.getSelectedPath() ?? undefined;
    const mode = update.mode ?? store.getViewMode();
    onRouteChange(
      {
        provider: route.provider,
        ...(route.platformHost ? { platformHost: route.platformHost } : {}),
        owner: route.owner,
        name: route.name,
        repoPath: route.repoPath,
        ...(ref
          ? {
              refType: ref.type,
              refName: ref.name,
              refSHA: ref.sha,
            }
          : {}),
        ...(path ? { path } : {}),
        viewMode: mode,
        ...(update.anchor ? { anchor: update.anchor } : {}),
      },
      options,
    );
  }

  function selectPath(path: string, options?: { replace?: boolean }): void {
    runtime.runCommand(
      mounted.selectPath(path).pipe(
        Effect.tap(() =>
          Effect.sync(() => {
            // No reveal: the path was picked in the tree, and a reveal would reopen a folder just closed there.
            pushRoute({ path }, options);
          }),
        ),
      ),
      {
        operation: "select repository browser path",
        safeContext: { path },
        onFailure: () => {},
      },
    );
  }

  function syncRoutePath(path: string): void {
    runtime.runCommand(
      mounted.selectPath(path).pipe(Effect.tap(() => Effect.sync(() => (selectedPathRevealKey += 1)))),
      {
        operation: "synchronize repository browser path",
        safeContext: { path },
        onFailure: () => {},
      },
    );
  }

  function selectRefByKey(key: string) {
    const ref = store.getRefs().find((candidate) => refKey(candidate) === key);
    if (!ref) return Effect.succeed(false);
    return mounted.selectRef(ref).pipe(
      Effect.tap((selected) =>
        selected
          ? Effect.sync(() => {
              selectedPathRevealKey += 1;
              repoLoadKey = routeKeyWithSelectedRef(route);
              repoLoadAliasKey = "";
              pushRoute({ path: store.getSelectedPath() ?? undefined });
            })
          : Effect.void,
      ),
    );
  }

  async function selectRefFromPicker(key: string): Promise<boolean | void> {
    refPickerError = "";
    if (selectedRef !== null && refKey(selectedRef) === key) return;
    if (refPickerSelectionInFlight) return false;
    refPickerSelectionInFlight = true;
    const execution = runtime.runCommand(selectRefByKey(key), {
      operation: "select repository browser ref",
      safeContext: { key },
      onFailure: () => {},
    });
    // Typeahead keeps its popup open when this Promise resolves false. The
    // request itself stays in the app runtime; this boundary only observes it.
    const exit = await execution.exit;
    refPickerSelectionInFlight = false;
    if (Exit.isFailure(exit) || !exit.value) {
      refPickerError = "Couldn't load repository ref";
      return false;
    }
    refPickerQuery = "";
    return true;
  }

  // Opening the picker moves focus into its search field.
  function reloadRefsOnOpen(event: FocusEvent): void {
    if (!(event.target instanceof HTMLInputElement)) return;
    runtime.runCommand(mounted.reloadRefs(), {
      operation: "reload repository browser refs",
      safeContext: {},
      onFailure: () => {},
    });
  }

  function setRefPickerType(type: RefPickerType): void {
    refPickerType = type;
    refPickerError = "";
  }

  function setCategoryFilter(filter: DiffFileCategoryFilter): void {
    store.setFileCategoryFilter(filter);
  }

  function setViewMode(mode: RepoBrowserViewMode): void {
    store.setViewMode(mode);
    pushRoute({ mode }, { replace: true });
  }

  function refreshRepo(): void {
    repoLoadKey = "";
    loadRoute(route);
  }

  function selectHistoryCommit(commit: RepoBrowserCommit): void {
    runtime.runCommand(mounted.selectCommit(commit.sha), {
      operation: "select repository browser commit",
      safeContext: { sha: commit.sha },
      onFailure: () => {},
    });
  }

  function loadMoreHistory(): void {
    runtime.runCommand(mounted.loadMoreHistory(), {
      operation: "load more repository file history",
      safeContext: {},
      onFailure: () => {},
    });
  }

  function handleMarkdownImageError(img: HTMLImageElement): void {
    if (img.dataset.lfsChecked === "1") return;
    img.dataset.lfsChecked = "1";
    const assetPath = assetPathFromImageSrc(img.getAttribute("src"));
    if (!assetPath) return;
    const targetRef = selectedRef;
    const targetWebURL = store.getWebURL();
    runtime.runCommand(
      mounted.isPathGitLFS(assetPath).pipe(
        Effect.tap((isLFS) =>
          Effect.sync(() => {
            if (!isLFS || !img.isConnected) return;
            img.hidden = true;
            const notice = document.createElement("span");
            notice.className = "repo-browser__lfs-inline";
            const label = document.createElement("span");
            const alt = img.alt.trim();
            label.textContent = alt ? `${alt} — stored in Git LFS` : "Image stored in Git LFS";
            notice.append(label);
            const href = buildForgeHref(route, targetWebURL, targetRef, assetPath);
            if (href) {
              const link = document.createElement("a");
              link.href = href;
              link.target = "_blank";
              link.rel = "noreferrer";
              link.textContent = "Open on forge";
              notice.append(" · ", link);
            }
            img.insertAdjacentElement("afterend", notice);
          }),
        ),
      ),
      {
        operation: "check markdown image git lfs status",
        safeContext: { path: assetPath },
        onFailure: () => {},
      },
    );
  }

  function assetPathFromImageSrc(src: string | null): string | null {
    if (!src) return null;
    try {
      const parsed = new URL(src, typeof window !== "undefined" ? window.location.origin : "http://localhost");
      if (!parsed.pathname.endsWith("/browser/asset")) return null;
      return parsed.searchParams.get("path");
    } catch {
      return null;
    }
  }

  function updateSplitMeasurements(): void {
    const nextContentWidth = contentEl?.clientWidth ?? 0;
    historyRailVisible =
      typeof window === "undefined" || typeof window.matchMedia !== "function"
        ? true
        : window.matchMedia("(min-width: 901px)").matches;
    contentWidth = nextContentWidth;
    if (nextContentWidth <= 0) return;
    const nextFilesWidth = clampFilesWidth(filesWidth, nextContentWidth, historyWidth, historyRailVisible);
    if (nextFilesWidth !== filesWidth) {
      filesWidth = nextFilesWidth;
    }
    const nextHistoryWidth = clampHistoryWidth(historyWidth, nextContentWidth, nextFilesWidth, historyRailVisible);
    if (nextHistoryWidth !== historyWidth) {
      historyWidth = nextHistoryWidth;
    }
  }

  function railHandleCount(nextHistoryRailVisible = historyRailVisible): number {
    return nextHistoryRailVisible ? 2 : 1;
  }

  function maxFilesWidth(
    nextContentWidth = contentWidth,
    nextHistoryWidth = historyWidth,
    nextHistoryRailVisible = historyRailVisible,
  ): number {
    if (nextContentWidth <= 0) return Math.max(DEFAULT_FILES_WIDTH, MIN_RAIL_WIDTH);
    const visibleHistoryWidth = nextHistoryRailVisible ? nextHistoryWidth : 0;
    const availableForFiles =
      nextContentWidth - visibleHistoryWidth - railHandleCount(nextHistoryRailVisible) * RESIZE_HANDLE_WIDTH;
    if (availableForFiles <= 0) return MIN_RAIL_WIDTH;
    return Math.max(MIN_RAIL_WIDTH, availableForFiles - MIN_VIEWER_WIDTH);
  }

  function maxHistoryWidth(
    nextContentWidth = contentWidth,
    nextFilesWidth = filesWidth,
    nextHistoryRailVisible = historyRailVisible,
  ): number {
    if (!nextHistoryRailVisible) return Math.max(DEFAULT_HISTORY_WIDTH, MIN_RAIL_WIDTH);
    if (nextContentWidth <= 0) return Math.max(DEFAULT_HISTORY_WIDTH, MIN_RAIL_WIDTH);
    const availableForHistory =
      nextContentWidth - nextFilesWidth - railHandleCount(nextHistoryRailVisible) * RESIZE_HANDLE_WIDTH;
    if (availableForHistory <= 0) return MIN_RAIL_WIDTH;
    return Math.max(MIN_RAIL_WIDTH, availableForHistory - MIN_VIEWER_WIDTH);
  }

  function clampFilesWidth(
    width: number,
    nextContentWidth = contentWidth,
    nextHistoryWidth = historyWidth,
    nextHistoryRailVisible = historyRailVisible,
  ): number {
    const maxWidth = maxFilesWidth(nextContentWidth, nextHistoryWidth, nextHistoryRailVisible);
    const minWidth = Math.min(MIN_RAIL_WIDTH, maxWidth);
    return Math.max(minWidth, Math.min(maxWidth, width));
  }

  function clampHistoryWidth(
    width: number,
    nextContentWidth = contentWidth,
    nextFilesWidth = filesWidth,
    nextHistoryRailVisible = historyRailVisible,
  ): number {
    const maxWidth = maxHistoryWidth(nextContentWidth, nextFilesWidth, nextHistoryRailVisible);
    const minWidth = Math.min(MIN_RAIL_WIDTH, maxWidth);
    return Math.max(minWidth, Math.min(maxWidth, width));
  }

  function startFilesResize(): void {
    updateSplitMeasurements();
    filesWidth = clampFilesWidth(filesWidth);
    filesResizeStartWidth = filesWidth;
  }

  function resizeFiles(event: SplitResizeEvent): void {
    filesWidth = clampFilesWidth(filesResizeStartWidth + event.delta);
  }

  function startHistoryResize(): void {
    updateSplitMeasurements();
    historyWidth = clampHistoryWidth(historyWidth);
    historyResizeStartWidth = historyWidth;
  }

  function resizeHistory(event: SplitResizeEvent): void {
    historyWidth = clampHistoryWidth(historyResizeStartWidth - event.delta);
  }

  function rowDecorationForPath(path: string): FileTreeRowTextDecoration | null {
    const commit = store.getLastChanged()[path];
    if (!commit) return null;
    let cached = commitDecorationCache.get(commit);
    if (!cached) {
      cached = {
        text: formatRepoBrowserCommitAge(commit.authored_at),
        title: `${formatRepoBrowserCommitDate(commit.authored_at)} · ${commit.subject} (${commit.sha.slice(0, 12)})`,
      };
      commitDecorationCache.set(commit, cached);
    }
    return cached;
  }

  function handleVisibleTreePathsChange(paths: readonly string[]): void {
    visibleTreePaths = paths;
  }

  function findSelectedFile(
    files: readonly SourceBrowserFileEntry[],
    path: string | null,
  ): SourceBrowserFileEntry | null {
    if (!path) return null;
    return files.find((entry) => entry.path === path) ?? null;
  }

  function refLabel(ref: RepoBrowserRef | null): string {
    if (!ref) return "No ref";
    if (ref.type === "commit") return ref.sha.slice(0, 12);
    return ref.name || ref.sha.slice(0, 12);
  }

  function refKey(ref: RepoBrowserRef): string {
    return `${ref.type}\0${ref.name}\0${ref.sha}`;
  }

  function refOptionLabel(ref: RepoBrowserRef): string {
    const suffix = ref.sha ? ` ${ref.sha.slice(0, 8)}` : "";
    return `${ref.type}: ${ref.name || ref.sha.slice(0, 12)}${suffix}`;
  }

  function refPickerRefType(ref: RepoBrowserRef): RefPickerType | null {
    if (ref.type === "branch" || ref.type === "tag") return ref.type;
    return null;
  }

  function buildMarkdownIndex(files: readonly SourceBrowserFileEntry[]): FolderIndex {
    const byPath = new SvelteMap<string, string>();
    const byBasename = new SvelteMap<string, string[]>();
    for (const file of files) {
      // HTML attributes turn the NUL of an unavailable path into U+FFFD, which can
      // name another file, so no rendered link may carry one.
      if (file.path.includes("\0") || !isRepoBrowserMarkdownPath(file.path)) continue;
      const lowerPath = file.path.toLowerCase();
      byPath.set(lowerPath, file.path);
      byPath.set(lowerPath.replace(/\.(md|mdx)$/i, ""), file.path);
      const base =
        lowerPath
          .split("/")
          .at(-1)
          ?.replace(/\.(md|mdx)$/i, "") ?? lowerPath;
      byBasename.set(base, [...(byBasename.get(base) ?? []), file.path]);
    }
    const images = files.map((file) => file.path).filter((path) => !path.includes("\0") && isAssetRef(path));
    return { byPath, byBasename, images: buildImageIndex(images) };
  }

  function markdownOptions(path: string) {
    return {
      folderID: route.repoPath,
      currentDocPath: path,
      index: markdownIndex,
      buildDocURL: (_folderID: string, relPath: string, anchor?: string) =>
        buildRepoBrowserRoute({
          ...repoRef(route),
          ...(selectedRef
            ? {
                refType: selectedRef.type,
                refName: selectedRef.name,
                refSHA: selectedRef.sha,
              }
            : {}),
          path: relPath,
          viewMode: "preview",
          ...(anchor ? { anchor } : {}),
        }),
      buildBlobURL: (_folderID: string, relPath: string) => assetURL(relPath),
      allowExternalImages: false,
      repoContext: repoRef(route),
      documentURL: buildForgeHref(route, store.getWebURL(), selectedRef, path),
    };
  }

  function assetURL(path: string): string {
    const params = {
      repo_path: route.repoPath,
      path,
      ...(selectedRef?.sha ? { ref_type: "commit", ref_sha: selectedRef.sha } : {}),
    };
    const repo = { provider: route.provider, owner: route.owner, name: route.name };
    const endpointPath = route.platformHost
      ? getGetRepoBrowserAssetOnHostUrl({ ...repo, platformHost: route.platformHost }, params)
      : getGetRepoBrowserAssetUrl(repo, params);
    return new URL(endpointPath.replace(/^\//, ""), withTrailingSlash(apiBaseURL)).toString();
  }

  function withTrailingSlash(value: string): string {
    return value.endsWith("/") ? value : `${value}/`;
  }

  function initialMarkdownAnchor(): string | null {
    if (typeof window === "undefined") return null;
    const raw = window.location.hash.replace(/^#/, "");
    if (!raw) return null;
    try {
      return decodeURIComponent(raw);
    } catch {
      return raw;
    }
  }

  function openMarkdownDoc(linkedPath: string, anchor?: string): void {
    // A link to the repository root opens the file Source starts on.
    const path = linkedPath || (chooseRepoBrowserInitialPath(store.getTree()) ?? "");
    // The linked file or folder has to be in the tree to be shown there.
    if (!shownFiles.some((file) => file.path === path || file.path.startsWith(`${path}/`))) {
      pathFilter = "";
      store.setFileCategoryFilter("all");
    }
    const load = path === store.getSelectedPath() ? Effect.void : mounted.selectPath(path);
    runtime.runCommand(
      load.pipe(
        Effect.tap(() =>
          Effect.sync(() => {
            selectedPathRevealKey += 1;
            routeAnchorKey = routeAnchorStateKey(path, anchor ?? null);
            pendingMarkdownAnchor = anchor ?? null;
            store.setViewMode("preview");
            pushRoute({ path, mode: "preview", anchor: anchor ?? null });
          }),
        ),
      ),
      {
        operation: "open repository markdown document",
        safeContext: { path },
        onFailure: () => {},
      },
    );
  }

  function applyRouteAnchor(value: RepoBrowserFeatureRoute): void {
    const key = routeAnchorStateKey(value.path ?? null, value.anchor ?? null);
    if (key === routeAnchorKey) return;
    routeAnchorKey = key;
    pendingMarkdownAnchor = value.anchor ?? null;
  }

  function routeAnchorStateKey(path: string | null, anchor: string | null): string {
    return `${path ?? ""}\0${anchor ?? ""}`;
  }
</script>

{#snippet refPickerHeader()}
  <Tabs
    tabs={[
      { id: "branch", label: "Branches", count: branchRefs.length },
      { id: "tag", label: "Tags", count: tagRefs.length },
    ]}
    value={refPickerType}
    ariaLabel="Repository ref types"
    onchange={(id) => setRefPickerType(id === "tag" ? "tag" : "branch")}
  />
  {#if store.isRefsTruncated()}
    <div class="repo-browser__ref-more">List truncated at {store.getRefs().length.toLocaleString()} refs</div>
  {/if}
  {#if refPickerTruncated}
    <div class="repo-browser__ref-more">Showing first {refPickerOptions.length} of {refPickerFilteredRefs.length}</div>
  {/if}
{/snippet}

<section class="repo-browser" aria-label="Repository source browser">
  <header class="repo-browser__toolbar">
    <div class="repo-browser__identity">
      <span class="repo-browser__provider">{route.provider}</span>
      <span class="repo-browser__repo">{route.repoPath}</span>
      <span class="repo-browser__ref">{refLabel(selectedRef)}</span>
    </div>
    <div class="repo-browser__actions">
      <div class="repo-browser__ref-picker" onfocusin={reloadRefsOnOpen}>
        <Typeahead
          options={refPickerOptions}
          value={selectedRef && refPickerRefType(selectedRef) ? refKey(selectedRef) : ""}
          fallbackLabel="No ref"
          placeholder="Search repository refs"
          triggerPrefix="Select repository ref:"
          emptyLabel={
            refsLoadError ? "Refs unavailable" : `No ${refPickerType === "branch" ? "branches" : "tags"} match`
          }
          loading={refPickerSelectionInFlight || store.isRefsLoading()}
          loadingLabel="Loading repository ref…"
          error={visibleRefPickerError}
          header={refPickerHeader}
          remote
          onquery={(query) => (refPickerQuery = query)}
          onselect={selectRefFromPicker}
        />
      </div>
      <button class="repo-browser__icon-button" type="button" title="Refresh repository" onclick={refreshRepo}>
        <RefreshIcon size="15" strokeWidth="1.75" aria-hidden="true" />
      </button>
      {#if forgeHref}
        <a class="repo-browser__icon-button" href={forgeHref} target="_blank" rel="noreferrer" title="Open on forge">
          <ExternalLinkIcon size="15" strokeWidth="1.75" aria-hidden="true" />
        </a>
      {/if}
    </div>
  </header>

  <div class="repo-browser__content" bind:this={contentEl}>
    <aside
      class="repo-browser__sidebar"
      aria-label="Files"
      bind:this={sidebarEl}
      style:width={`${Math.round(filesWidth)}px`}
    >
      <div class="repo-browser__filter">
        <SearchInput bind:value={pathFilter} size="sm" block placeholder="Filter files" ariaLabel="Filter files" />
      </div>
      <div class="repo-browser__categories" aria-label="File category filters">
        {#each visibleCategoryOptions as option (option.value)}
          <button
            type="button"
            aria-pressed={store.getFileCategoryFilter() === option.value}
            class:repo-browser__category--active={store.getFileCategoryFilter() === option.value}
            onclick={() => setCategoryFilter(option.value)}
          >
            <span>{option.label}</span>
            <span>{categoryCounts[option.value]}</span>
          </button>
        {/each}
      </div>
      {#if store.isTreeTruncated()}
        <div class="repo-browser__tree-notice" role="status">
          Showing first {store.getTree().length.toLocaleString()} files — later folders are omitted.
        </div>
      {/if}
      <div class="repo-browser__tree">
        <PierreFileTree
          files={null}
          entries={treeEntries}
          {selectedPath}
          {selectedPathRevealKey}
          virtualized
          decorationKey={lastChanged}
          getRowDecoration={rowDecorationForPath}
          ariaLabel="Repository files"
          onSelect={selectPath}
          onVisiblePathsChange={handleVisibleTreePathsChange}
        />
      </div>
    </aside>

    <SplitResizeHandle
      ariaLabel="Resize file tree"
      orientation="horizontal"
      ariaValueMin={Math.min(MIN_RAIL_WIDTH, maxFilesWidth())}
      ariaValueMax={maxFilesWidth()}
      ariaValueNow={filesWidth}
      onResizeStart={startFilesResize}
      onResize={resizeFiles}
    />

    <main class="repo-browser__viewer" aria-label="Selected file">
      <div class="repo-browser__filebar">
        <div class="repo-browser__path">
          {#if selectedPath}
            {selectedPath}
          {:else}
            No file selected
          {/if}
        </div>
        <div class="repo-browser__filemeta">
          {#if selectedFileSize !== null}
            <span>{formatRepoBrowserFileSize(selectedFileSize)}</span>
          {/if}
          {#if
            selectedBlob &&
            !selectedBlob.binary &&
            !selectedBlob.git_lfs &&
            selectedBlob.encoding &&
            selectedBlob.encoding !== "utf-8"
          }
            <span class="repo-browser__encoding">{selectedBlob.encoding}</span>
          {/if}
          {#if selectedIsMarkdown}
            <div class="repo-browser__segmented" aria-label="View mode">
              <button
                type="button"
                class:repo-browser__segment--active={viewMode === "source"}
                onclick={() => setViewMode("source")}
              >
                Source
              </button>
              <button
                type="button"
                class:repo-browser__segment--active={viewMode === "preview"}
                disabled={!canPreview}
                onclick={() => setViewMode("preview")}
              >
                Preview
              </button>
            </div>
          {/if}
        </div>
      </div>

      {#if store.isLoading() || store.isBlobLoading()}
        <div class="repo-browser__state">
          <SpinnerIcon size="18" strokeWidth="2" aria-hidden="true" />
          Loading
        </div>
      {:else if store.getError()}
        <div class="repo-browser__state repo-browser__state--error">{store.getError()}</div>
      {:else if !selectedBlob}
        <div class="repo-browser__state">Select a file</div>
      {:else if selectedBlob.too_large}
        <div class="repo-browser__state">File is too large to display</div>
      {:else if selectedBlob.git_lfs}
        <div class="repo-browser__state repo-browser__state--stack">
          <span>Stored in Git LFS — file content is not in this clone.</span>
          {#if forgeHref}
            <a class="repo-browser__state-link" href={forgeHref} target="_blank" rel="noreferrer">Open on forge</a>
          {/if}
        </div>
      {:else if selectedBlob.binary}
        <div class="repo-browser__state">Binary file cannot be previewed</div>
      {:else if viewMode === "preview" && selectedIsMarkdown}
        <article class="repo-browser__markdown" {@attach overlayScrollbars({ axis: "both" })}>
          <DocMarkdownView
            source={selectedBlob.content}
            options={markdownOptions(selectedBlob.path)}
            onSelectDoc={(path, anchor) => openMarkdownDoc(path, anchor)}
            onImageError={handleMarkdownImageError}
            scrollToAnchor={pendingMarkdownAnchor}
            onAnchorConsumed={() => (pendingMarkdownAnchor = null)}
          />
        </article>
      {:else}
        <div class="repo-browser__source repo-browser__source--pierre" {@attach overlayScrollbars({ axis: "both" })}>
          <PierreFileContents path={selectedBlob.path} contents={selectedBlob.content} />
        </div>
      {/if}
    </main>

    <SplitResizeHandle
      ariaLabel="Resize file history"
      orientation="horizontal"
      ariaValueMin={Math.min(MIN_RAIL_WIDTH, maxHistoryWidth())}
      ariaValueMax={maxHistoryWidth()}
      ariaValueNow={historyWidth}
      onResizeStart={startHistoryResize}
      onResize={resizeHistory}
    />

    <aside class="repo-browser__history" aria-label="File history" style:width={`${Math.round(historyWidth)}px`}>
      <header class="repo-browser__history-header">
        <span>History</span>
        <span>{store.getFileHistory().length}{store.hasMoreFileHistory() ? "+" : ""}</span>
      </header>
      <div class="repo-browser__history-list" {@attach overlayScrollbars({ axis: "both" })}>
        {#each store.getFileHistory() as commit (commit.sha)}
          <button
            type="button"
            class:repo-browser__history-row--active={store.getSelectedCommit()?.sha === commit.sha}
            onclick={() => selectHistoryCommit(commit)}
          >
            <span>{commit.subject}</span>
            <span>{commit.author_name} · {formatRepoBrowserCommitDate(commit.authored_at)}</span>
          </button>
        {/each}
        {#if store.getFileHistoryError()}
          <div class="repo-browser__history-error" role="alert">{store.getFileHistoryError()}</div>
        {/if}
        {#if store.hasMoreFileHistory()}
          <button
            type="button"
            class="repo-browser__history-more"
            disabled={store.isFileHistoryLoadingMore()}
            onclick={loadMoreHistory}
          >
            {store.isFileHistoryLoadingMore() ? "Loading…" : "Load more"}
          </button>
        {/if}
      </div>
      {#if selectedCommitDetail}
        <section
          class="repo-browser__commit-detail"
          aria-label="Selected commit"
          {@attach overlayScrollbars({ axis: "both" })}
        >
          <div class="repo-browser__commit-sha">{selectedCommitDetail.sha.slice(0, 12)}</div>
          <h2>{selectedCommitDetail.subject}</h2>
          <p>{selectedCommitDetail.author_name} · {formatRepoBrowserCommitDate(selectedCommitDetail.authored_at)}</p>
          {#if selectedCommitDetail.body}
            <pre>{selectedCommitDetail.body}</pre>
          {/if}
        </section>
      {/if}
    </aside>
  </div>
</section>

<style>
  .repo-browser {
    flex: 1 1 auto;
    min-height: 0;
    display: flex;
    flex-direction: column;
    overflow: hidden;
    background: var(--bg-primary);
  }

  .repo-browser__toolbar {
    min-height: 46px;
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    padding: 8px 12px;
    border-bottom: thin solid var(--border-default);
    background: var(--bg-surface);
  }

  .repo-browser__identity,
  .repo-browser__actions,
  .repo-browser__filemeta,
  .repo-browser__history-header {
    display: flex;
    align-items: center;
    min-width: 0;
  }

  .repo-browser__identity {
    gap: 8px;
    font-size: var(--font-size-sm);
  }

  .repo-browser__provider {
    color: var(--text-muted);
    text-transform: var(--label-transform, uppercase);
    font-size: var(--font-size-2xs);
    font-weight: 700;
  }

  .repo-browser__repo {
    color: var(--text-primary);
    font-weight: 650;
  }

  .repo-browser__ref,
  .repo-browser__filemeta {
    color: var(--text-secondary);
    font-size: var(--font-size-xs);
  }

  .repo-browser__actions {
    gap: 8px;
    flex: 0 0 auto;
  }

  .repo-browser__icon-button {
    width: 30px;
    height: 30px;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    border: thin solid var(--border-default);
    border-radius: var(--radius-sm);
    color: var(--text-secondary);
    background: var(--bg-surface);
    text-decoration: none;
  }

  .repo-browser__icon-button:hover {
    color: var(--text-primary);
    background: var(--bg-surface-hover);
  }

  .repo-browser__ref-picker {
    width: min(280px, 38vw);
    min-width: 210px;
    --typeahead-min-width: 210px;
    --typeahead-max-width: min(280px, 38vw);
    --typeahead-control-height: 30px;
    --typeahead-control-font-size: var(--font-size-sm);
  }

  .repo-browser__ref-more {
    padding: 5px 8px 3px;
    color: var(--text-muted);
    font-size: var(--font-size-xs);
  }

  .repo-browser__content {
    flex: 1 1 auto;
    min-height: 0;
    display: flex;
    overflow: hidden;
  }

  .repo-browser__sidebar,
  .repo-browser__history {
    min-width: 0;
    min-height: 0;
    display: flex;
    flex-direction: column;
    overflow: hidden;
    background: var(--bg-surface);
  }

  /* The resize handles are the dividers; the rails draw no border beside them. */
  .repo-browser__sidebar,
  .repo-browser__history {
    flex: 0 0 auto;
  }

  .repo-browser__filter {
    padding: 10px 10px 6px;
  }

  .repo-browser__categories {
    display: flex;
    flex-wrap: wrap;
    gap: 6px;
    padding: 0 10px 10px;
  }

  .repo-browser__categories button {
    display: inline-flex;
    align-items: center;
    gap: var(--space-2);
    min-height: 24px;
    padding: 0 7px;
    border: thin solid var(--border-default);
    border-radius: var(--radius-sm);
    color: var(--text-secondary);
    background: var(--bg-surface);
    font-size: var(--font-size-xs);
  }

  .repo-browser__categories button:hover {
    color: var(--text-primary);
    background: var(--bg-surface-hover);
  }

  .repo-browser__categories button.repo-browser__category--active {
    border-color: var(--accent-blue);
    color: var(--accent-blue);
    background: var(--bg-surface-hover);
    box-shadow:
      inset 0 0 0 1px color-mix(in srgb, var(--accent-blue) 55%, transparent),
      0 0 0 1px color-mix(in srgb, var(--accent-blue) 18%, transparent);
  }

  .repo-browser__tree-notice {
    margin: 0 10px 8px;
    padding: 6px 8px;
    border: thin solid var(--border-default);
    border-radius: var(--radius-sm);
    color: var(--text-secondary);
    background: var(--bg-inset);
    font-size: var(--font-size-xs);
    line-height: 1.4;
  }

  .repo-browser__tree {
    display: flex;
    flex: 1 1 auto;
    flex-direction: column;
    min-height: 0;
    overflow: hidden;
    padding: 0 4px 8px;
  }

  .repo-browser__viewer {
    flex: 1 1 0;
    min-width: 0;
    min-height: 0;
    display: flex;
    flex-direction: column;
    overflow: hidden;
    background: var(--bg-primary);
  }

  .repo-browser__filebar {
    min-height: 42px;
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    padding: 7px 12px;
    border-bottom: thin solid var(--border-default);
    background: var(--bg-surface);
  }

  .repo-browser__path {
    min-width: 0;
    overflow: hidden;
    color: var(--text-primary);
    font-family: var(--font-mono);
    font-size: var(--font-size-sm);
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .repo-browser__filemeta {
    flex: 0 0 auto;
    gap: var(--space-4);
  }

  .repo-browser__segmented {
    display: inline-flex;
    padding: 2px;
    border: thin solid var(--border-default);
    border-radius: var(--radius-sm);
    background: var(--bg-inset);
  }

  .repo-browser__segmented button {
    min-height: 24px;
    padding: 0 8px;
    border: 0;
    border-radius: calc(var(--radius-sm) - 1px);
    color: var(--text-secondary);
    background: transparent;
    font-size: var(--font-size-xs);
  }

  .repo-browser__segmented button:disabled {
    color: var(--text-muted);
  }

  .repo-browser__segment--active {
    color: var(--text-primary) !important;
    background: var(--bg-surface) !important;
  }

  .repo-browser__source,
  .repo-browser__markdown {
    flex: 1 1 auto;
    min-height: 0;
    margin: 0;
    overflow: auto;
  }

  .repo-browser__source {
    padding: 14px 16px;
    color: var(--text-primary);
    background: var(--bg-primary);
    font-family: var(--font-mono);
    font-size: var(--font-size-sm);
    line-height: 1.55;
    tab-size: 2;
  }

  .repo-browser__source--pierre {
    padding: 0;
  }

  .repo-browser__source--pierre :global(.pierre-file-contents) {
    padding: 14px 16px;
  }

  .repo-browser__markdown {
    padding: 18px 24px 40px;
  }

  .repo-browser__state {
    flex: 1 1 auto;
    display: flex;
    align-items: center;
    justify-content: center;
    gap: 8px;
    color: var(--text-secondary);
    font-size: var(--font-size-sm);
  }

  .repo-browser__state--stack {
    flex-direction: column;
    gap: 6px;
  }

  .repo-browser__state-link {
    color: var(--accent-blue);
    text-decoration: underline;
  }

  .repo-browser__markdown :global(.repo-browser__lfs-inline) {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    padding: 6px 10px;
    border: thin solid var(--border-default);
    border-radius: var(--radius-sm);
    color: var(--text-secondary);
    background: var(--bg-surface);
    font-size: var(--font-size-xs);
  }

  .repo-browser__markdown :global(.repo-browser__lfs-inline a) {
    color: var(--accent-blue);
    text-decoration: underline;
  }

  .repo-browser__encoding {
    padding: 1px 6px;
    border: thin solid var(--border-default);
    border-radius: var(--radius-sm);
    color: var(--text-secondary);
    background: var(--bg-inset);
    font-family: var(--font-mono);
    font-size: var(--font-size-2xs);
  }

  .repo-browser__state--error {
    color: var(--accent-red);
  }

  .repo-browser__history-header {
    justify-content: space-between;
    min-height: 38px;
    padding: 0 12px;
    border-bottom: thin solid var(--border-default);
    color: var(--text-secondary);
    font-size: var(--font-size-xs);
    font-weight: 650;
  }

  .repo-browser__history-list {
    flex: 0 0 auto;
    max-height: 48%;
    overflow: auto;
    border-bottom: thin solid var(--border-default);
  }

  .repo-browser__history-list button {
    width: 100%;
    display: grid;
    gap: var(--space-1);
    padding: 9px 12px;
    border: 0;
    border-bottom: thin solid var(--border-muted);
    color: var(--text-primary);
    background: transparent;
    text-align: left;
  }

  .repo-browser__history-list button:hover,
  .repo-browser__history-row--active {
    background: var(--bg-surface-hover) !important;
  }

  .repo-browser__history-list button span:first-child {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    font-size: var(--font-size-sm);
    font-weight: 600;
  }

  .repo-browser__history-list button span:last-child,
  .repo-browser__commit-detail p {
    color: var(--text-secondary);
    font-size: var(--font-size-xs);
  }

  .repo-browser__history-list button.repo-browser__history-more {
    display: flex;
    align-items: center;
    justify-content: center;
    padding: 8px 12px;
    color: var(--accent-blue);
    font-size: var(--font-size-xs);
    font-weight: 600;
    text-align: center;
  }

  .repo-browser__history-list button.repo-browser__history-more:disabled {
    color: var(--text-muted);
  }

  .repo-browser__history-error {
    padding: 6px 12px;
    color: var(--accent-red);
    font-size: var(--font-size-xs);
  }

  .repo-browser__commit-detail {
    flex: 1 1 auto;
    min-height: 0;
    padding: 12px;
    overflow: auto;
  }

  .repo-browser__commit-detail h2 {
    margin: 5px 0 5px;
    color: var(--text-primary);
    font-size: var(--font-size-md);
    line-height: 1.35;
  }

  .repo-browser__commit-detail p {
    margin: 0 0 10px;
  }

  .repo-browser__commit-detail pre {
    margin: 0;
    color: var(--text-secondary);
    font-family: var(--font-mono);
    font-size: var(--font-size-xs);
    line-height: 1.45;
    white-space: pre-wrap;
  }

  .repo-browser__commit-sha {
    color: var(--text-muted);
    font-family: var(--font-mono);
    font-size: var(--font-size-xs);
  }

  @media (max-width: 900px) {
    .repo-browser__viewer + :global(.kit-split-resize-handle),
    .repo-browser__history {
      display: none;
    }
  }

  @media (max-width: 760px) {
    .repo-browser__sidebar + :global(.kit-split-resize-handle),
    .repo-browser__sidebar {
      display: none;
    }
  }
</style>
