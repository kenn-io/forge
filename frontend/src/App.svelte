<script lang="ts">
  import type { TabbedPanelLeaf } from "./lib/components/shared/tabbed-panel-layout.js";
  import { onDestroy, setContext, untrack } from "svelte";
  import { Effect } from "effect";
  import { reportScreen, visibleScreen } from "./lib/app/telemetry.js";
  import type { AppExecution, AppRuntime } from "./lib/app/runtime.js";
  import { setAppRuntime } from "./lib/app/runtime-context.js";
  import { createAppStores } from "./lib/app-stores.svelte.js";
  import PRListView from "./lib/views/PRListView.svelte";
  import IssueListView from "./lib/views/IssueListView.svelte";
  import ActivityFeedView from "./lib/views/ActivityFeedView.svelte";
  import MobileActivityView from "./lib/views/MobileActivityView.svelte";
  import MobileNavScope from "./lib/components/mobile/MobileNavScope.svelte";
  import type { MobileNavMenuContext } from "./lib/components/mobile/mobile-nav-menu.js";
  import MobileWorkspaceList from "./lib/components/mobile/MobileWorkspaceList.svelte";
  import MobileWorkspaceTerminal from "./lib/components/mobile/MobileWorkspaceTerminal.svelte";
  import MobileWorkspaceItem from "./lib/components/mobile/MobileWorkspaceItem.svelte";
  import MobileDetailHeader from "./lib/components/mobile/MobileDetailHeader.svelte";
  import FocusListView from "./lib/views/FocusListView.svelte";
  import { normalizeInteractiveRepoFilterSelection } from "./lib/utils/repo-filter-values.js";
  import type { NavigateCallback, StoreInstances } from "./lib/types.js";
  import type { ActivityItem, ModeVisibility } from "./lib/api/types.js";
  import {
    buildFocusPullRequestFilesRoute,
    buildFocusPullRequestRoute,
    buildIssueRoute,
    buildPullRequestFilesRoute,
    buildPullRequestRoute,
    buildRepoBrowserRoute,
    buildRoutedItemRoute,
    buildWorklistRoute,
    buildWorklistsRoute,
    type PullRequestRouteRef,
    type RepoBrowserRouteRef,
    type RoutedItemRef,
    type WorklistItemSelection,
  } from "./lib/routes.js";
  import {
    HOST_STATE_KEY,
    NAVIGATE_KEY,
    ROBOREV_CLIENT_KEY,
    SIDEBAR_KEY,
    STORES_KEY,
    UI_CONFIG_KEY,
  } from "./lib/context.js";

  import AppHeader from "./lib/components/layout/AppHeader.svelte";
  import PromoNotice from "./lib/components/layout/PromoNotice.svelte";
  import StatusBar from "./lib/components/layout/StatusBar.svelte";
  import Palette from "./lib/components/keyboard/Palette.svelte";
  import Cheatsheet from "./lib/components/keyboard/Cheatsheet.svelte";
  import NewWorkspaceDialog from "./lib/components/terminal/NewWorkspaceDialog.svelte";
  import {
    closeNewWorkspaceDialog,
    getNewWorkspaceSource,
    getNewWorkspaceSeedRepo,
    isNewWorkspaceDialogOpen,
  } from "./lib/stores/new-workspace.svelte.js";
  import RepoSummaryPage from "./lib/components/repositories/RepoSummaryPage.svelte";
  import WorkspaceHost from "./lib/components/terminal/WorkspaceHost.svelte";
  import SessionTerminalPool from "./lib/components/terminal/SessionTerminalPool.svelte";
  import WorkspacePaneControls from "./lib/components/terminal/WorkspacePaneControls.svelte";
  import WorkspaceFirstRunPanel from "./lib/components/terminal/WorkspaceFirstRunPanel.svelte";
  import OnboardingFlow from "./lib/components/onboarding/OnboardingFlow.svelte";
  import RepoBrowserFeature from "./lib/features/repo-browser/RepoBrowserFeature.svelte";
  import {
    resolveKataIssueReference,
    resolveKataLaunchTarget,
    resolveKataTextReference,
    searchKataReferences,
  } from "./lib/api/kata/integration.js";
  import { createDocsAPI } from "./lib/api/docs/api.js";
  import { listProjects } from "./lib/api/project-intake.js";
  import { Button, FlashBanner, overlayScrollbars, Spinner } from "@kenn-io/kit-ui";
  import { showFlash } from "./lib/stores/flash.svelte.js";
  import { kataTaskLinksEnabled, openKataTaskLink } from "./lib/browser/kenn-links.js";
  import { isSafeExternalHTTPURL } from "./lib/utils/safe-external-url.js";
  import { initItemRefHandler, settleUntypedItemRoute } from "./lib/utils/itemRefHandler.js";
  import ItemReferencePopover from "./lib/components/shared/ItemReferencePopover.svelte";
  import AddRepositoryDialog, { offerAddRepository } from "./lib/components/detail/AddRepositoryDialog.svelte";
  import { initMarkdownVideoFallback } from "./lib/utils/markdown-video-fallback.js";
  import { initMarkdownVideoToggle } from "./lib/utils/markdown-video-toggle.js";
  import { isPhoneLikeViewport as isPhoneLikePresentation } from "./lib/utils/phone-presentation.js";
  import { globalRepoForSelectedRoute } from "./lib/utils/repoSelectionSync.js";
  import { runAppStartup } from "./lib/utils/appStartup.js";
  import { initTheme, cleanupTheme, hasHostTheme } from "./lib/stores/theme.svelte.js";
  import {
    isSidebarCollapsed,
    getSidebarWidth,
    setSidebarWidth,
    toggleSidebar,
    initSidebar,
    setNarrowOverride,
  } from "./lib/stores/sidebar.svelte.js";
  import { initContainerObserver, isNarrow } from "./lib/stores/container.svelte.js";
  import {
    getRoute,
    getPage,
    navigate,
    getLastActivityRoute,
    replaceUrl,
    getBasePath,
    isMobilePage,
    isWorkspacePage,
    getDetailTab,
    getSelectedPRFromRoute,
    buildItemRoute,
    buildMobileWorkspaceRoute,
    buildMobileWorkspaceItemRoute,
    type Page,
    type Route,
    type RoutableItemRef,
  } from "./lib/stores/router.svelte.ts";
  import {
    carryMobileListOrigin,
    mobileListBackLabel,
    mobileListOriginState,
    mobileListRoute,
    readMobileListBackDepth,
    readMobileListOrigin,
    type MobileListOrigin,
  } from "./lib/stores/mobile-list-return.js";
  import { getInlineWorkspaceController, tabSlotAttachment } from "./lib/stores/workspace-host.svelte.ts";
  import {
    buildActivitySelectionSearch,
    parseActivitySelection,
    type ActivityCommitSelection,
    type ActivityDetailTab,
    type ActivitySelection,
  } from "./lib/utils/activitySelection.js";
  import { docsHref } from "./lib/api/docs/route.js";
  import { getGlobalRepo, setGlobalRepo, parseRepoFilterValue } from "./lib/stores/filter.svelte.js";
  import {
    readOnboardingState,
    shouldStartOnboarding,
    writeOnboardingState,
    type OnboardingState,
  } from "./lib/onboarding/onboarding-state.js";
  import { registerScopedActions } from "./lib/stores/keyboard/registry.svelte.js";
  import { defaultActions, setStoreInstances } from "./lib/stores/keyboard/actions.js";
  import { dispatchKeydown } from "./lib/stores/keyboard/dispatch.svelte.js";
  import { buildContext } from "./lib/stores/keyboard/context.svelte.js";
  import { registerPRDetailActions } from "./lib/stores/keyboard/pr-detail-actions.js";
  import type { PRDetailActionInput } from "./lib/components/detail/keyboard-actions.js";
  import type { Context } from "./lib/stores/keyboard/types.js";
  import { routeTabTitle, type WorkspaceTab } from "./lib/app/tab-title.svelte.js";
  import { repositoryKeyFromWire } from "./lib/api/repository-key.js";

  type DocsRouteState = {
    mode: "docs";
    folder: string | null;
    doc: string | null;
  };

  let { runtime }: { runtime: AppRuntime } = $props();
  setAppRuntime(untrack(() => runtime));

  type DocsFeatureComponent = typeof import("./lib/features/docs/DocsFeature.svelte").default;

  let stores = $state.raw<StoreInstances | undefined>();
  let workflowActionsEnabled = false;
  const appRuntime = untrack(() => runtime);
  const getActiveWorktreeKey = () => window.__kenn_forge_active_worktree_key;
  const appNavigate: NavigateCallback = (event, options) => {
    const path = typeof event === "string" ? event : event.path;
    if (options?.replace) replaceUrl(path, options.state);
    else navigate(path, options?.state);
  };
  const appComposition = createAppStores({
    runtime: appRuntime,
    roborevBaseUrl: "/api/roborev",
    onError: (message, pullRequest) =>
      showFlash(message, {
        tone: "danger",
        ...(pullRequest && {
          action: {
            label: "Open pull request",
            onclick: () => navigate(buildItemRoute({ ...pullRequest, itemType: "pr" })),
          },
        }),
      }),
    onWarning: (message) => showFlash(message, { tone: "warning" }),
    onNotification: showFlash,
    hostState: {
      getGlobalRepo: getNormalizedGlobalRepo,
      getGroupByRepo: () => stores?.grouping.getGroupByRepo() ?? true,
      getActiveWorktreeKey,
    },
    getActivitySelection: () => drawerItem,
    config: {
      basePath: getBasePath(),
    },
    getPage,
  });
  untrack(() => appComposition.stores.workflowActions.setEnabled(false));
  stores = appComposition.stores;
  $effect(() => {
    // The first poll runs synchronously here. Untracked, so store state it
    // reads or writes cannot restart the poll and loop.
    const execution = untrack(() =>
      appRuntime.runCommand(appComposition.listAgentStatusPolling, {
        operation: "poll list agent status",
        safeContext: {},
        onFailure: () => {},
      }),
    );
    return () => execution.interrupt();
  });

  setContext(NAVIGATE_KEY, appNavigate);
  setContext(STORES_KEY, appComposition.stores);
  setContext(UI_CONFIG_KEY, { basePath: getBasePath() });
  setContext(SIDEBAR_KEY, { toggleSidebar });
  setContext(HOST_STATE_KEY, {
    getGlobalRepo: getNormalizedGlobalRepo,
    getGroupByRepo: appComposition.stores.grouping.getGroupByRepo,
    getActiveWorktreeKey,
  });
  if (appComposition.roborevClient !== undefined) {
    setContext(ROBOREV_CLIENT_KEY, appComposition.roborevClient);
  }
  let appReady = $state(false);
  let viewportWidth = $state(window.innerWidth);
  let renderedHeaderHeight = $state(0);
  let hasCoarsePointer = $state(window.matchMedia("(pointer: coarse)").matches);
  let DocsFeature = $state<DocsFeatureComponent | null>(null);
  let docsLoading = $state(false);
  let docsLoadError = $state<string | null>(null);
  let docsRetryFailures = 0;
  let onboardingState = $state<OnboardingState | null>(readOnboardingState());
  let onboardingHasLocalProjects = $state<boolean | null>(null);
  let docsFeatureLoadExecution: AppExecution<void, never> | undefined;
  let lastDocsRoute: DocsRouteState = { mode: "docs", folder: null, doc: null };
  // Keeps the last note while another page is open. Derived, so that it never
  // lags behind the page Docs is told it is on.
  const docsRoute = $derived.by(() => {
    const route = getRoute();
    if (route.page === "docs") lastDocsRoute = { mode: "docs", folder: route.folder, doc: route.doc };
    return lastDocsRoute;
  });
  let cleanupFullAppShell: (() => void) | undefined;
  const appIconSrc = __FORGE_APP_ICON__;

  const docsAPI = createDocsAPI();
  // Runs before render so a repository added elsewhere in the app is seen
  // before the next page can reopen setup.
  $effect.pre(() => {
    const page = getPage();
    if (!appReady || onboardingState !== "complete" || stores?.settings.hasConfiguredRepos()) return;
    if (!workspacesEnabled) {
      onboardingHasLocalProjects = false;
      return;
    }
    if (untrack(() => onboardingHasLocalProjects)) return;
    onboardingHasLocalProjects = null;
    const execution = untrack(() =>
      appRuntime.runCommand(
        listProjects().pipe(
          Effect.match({
            onSuccess: (result) => {
              onboardingHasLocalProjects = result.projects.some((project) => !project.is_stale);
            },
            onFailure: () => {},
          }),
        ),
        { operation: "list onboarding projects", safeContext: { page }, onFailure: () => {} },
      ),
    );
    return () => execution.interrupt();
  });
  const onboardingActive = $derived(
    appReady &&
      stores?.settings.isSettingsLoaded() === true &&
      (onboardingState !== "complete" || stores.settings.hasConfiguredRepos() || onboardingHasLocalProjects !== null) &&
      shouldStartOnboarding(
        getPage(),
        stores.settings.hasConfiguredRepos(),
        onboardingState,
        onboardingHasLocalProjects === true,
      ),
  );

  const telemetryScreen = $derived(visibleScreen(getRoute(), appReady, onboardingActive));
  function reportVisibleScreen(): void {
    if (telemetryScreen === null) return;
    reportScreen(appRuntime, telemetryScreen);
  }
  $effect(() => {
    if (telemetryScreen !== null) untrack(reportVisibleScreen);
  });

  function startOnboarding(): void {
    if (onboardingState === "active") return;
    onboardingState = "active";
    writeOnboardingState("active");
  }

  function dismissOnboarding(): void {
    onboardingState = "dismissed";
    writeOnboardingState("dismissed");
  }

  function completeOnboarding(): void {
    onboardingState = "complete";
    writeOnboardingState("complete");
  }

  function stopFullAppShell() {
    cleanupFullAppShell?.();
    cleanupFullAppShell = undefined;
    appReady = false;
  }

  function syncGlobalRepoWithRoute(routeStores: StoreInstances | undefined = stores): void {
    if (!routeStores) return;
    if (!routeStores.settings.hasConfiguredRepos()) return;
    const currentRepo = untrack(getGlobalRepo);
    if (currentRepo === undefined) return;
    if (parseRepoFilterValue(currentRepo).length !== 1) return;
    const next = globalRepoForSelectedRoute(getRoute());
    if (next === undefined) return;
    if (currentRepo === next) return;
    setGlobalRepo(next);
  }

  let kataLaunchToken = 0;

  function navigateKataPopup(popup: Window, url: string): void {
    const popupDocument = popup.document;
    if (!popupDocument?.body) {
      popup.location.replace(url);
      return;
    }
    const link = popupDocument.createElement("a");
    link.href = url;
    link.referrerPolicy = "no-referrer";
    link.rel = "noreferrer";
    popupDocument.body.append(link);
    link.click();
  }

  async function openKataReference(
    reference: string,
    project?: string,
    daemonID?: string,
    kind: "reference" | "uid" = "reference",
  ): Promise<void> {
    const token = ++kataLaunchToken;
    if (!daemonID) {
      showFlash("Connect this Docs folder to a Kata daemon before opening task links.", { tone: "danger" });
      return;
    }
    // An app that opens kenn:// links shows the task itself, so no popup is reserved.
    const hostLinks = kataTaskLinksEnabled();
    const pendingWindow = hostLinks ? null : window.open("about:blank", "_blank");
    if (!hostLinks && !pendingWindow) {
      showFlash("Allow pop-ups to open linked Kata issues.", { tone: "danger" });
      return;
    }
    if (pendingWindow) pendingWindow.opener = null;
    const popupDocument = pendingWindow?.document;
    if (popupDocument?.head) {
      const referrerPolicy = popupDocument.createElement("meta");
      referrerPolicy.name = "referrer";
      referrerPolicy.content = "no-referrer";
      popupDocument.head.append(referrerPolicy);
    }
    try {
      const match =
        kind === "uid"
          ? await resolveKataIssueReference(daemonID, reference)
          : await resolveKataTextReference(daemonID, project, reference);
      if (token !== kataLaunchToken) {
        pendingWindow?.close();
        return;
      }
      if (!match) {
        pendingWindow?.close();
        showFlash("Could not resolve this Kata issue.", { tone: "danger" });
        return;
      }
      if (!pendingWindow) {
        openKataTaskLink(match.uid);
        return;
      }
      const target = await resolveKataLaunchTarget(daemonID, match.uid);
      if (token !== kataLaunchToken) {
        pendingWindow.close();
        return;
      }
      if (!target.available || !target.url) {
        pendingWindow.close();
        showFlash("Kata cannot open this issue in a browser.", { tone: "danger" });
        return;
      }
      if (!isSafeExternalHTTPURL(target.url)) {
        pendingWindow.close();
        showFlash("Kata returned an unsafe browser URL.", { tone: "danger" });
        return;
      }
      navigateKataPopup(pendingWindow, target.url);
    } catch {
      pendingWindow?.close();
      if (token !== kataLaunchToken) return;
      showFlash("Could not open linked task", { tone: "danger" });
    }
  }

  function updateRepoBrowserRoute(route: RepoBrowserRouteRef, options?: { replace?: boolean }): void {
    const href = buildRepoBrowserRoute(route);
    if (options?.replace) replaceUrl(href);
    else navigate(href);
  }

  let docsSurface = $state<HTMLElement | null>(null);
  let docsParking = $state<HTMLElement | null>(null);

  function docsSlot(slot: HTMLElement): (() => void) | undefined {
    const surface = docsSurface;
    const parking = docsParking;
    if (!surface || !parking) return;
    slot.append(surface);
    return () => parking.append(surface);
  }

  function importDocsFeature(retryAttempt: number): Effect.Effect<DocsFeatureComponent, Error> {
    if (retryAttempt > 1) {
      return Effect.tryPromise({
        try: () => import("./lib/features/docs/DocsFeature.svelte?retry2"),
        catch: (cause) => (cause instanceof Error ? cause : new Error("Could not load Docs")),
      }).pipe(Effect.map((loaded) => loaded.default));
    }
    if (retryAttempt > 0) {
      return Effect.tryPromise({
        try: () => import("./lib/features/docs/DocsFeature.svelte?retry"),
        catch: (cause) => (cause instanceof Error ? cause : new Error("Could not load Docs")),
      }).pipe(Effect.map((loaded) => loaded.default));
    }
    return Effect.tryPromise({
      try: () => import("./lib/features/docs/DocsFeature.svelte"),
      catch: (cause) => (cause instanceof Error ? cause : new Error("Could not load Docs")),
    }).pipe(Effect.map((loaded) => loaded.default));
  }

  function featureLoadMessage(error: unknown): string {
    if (error instanceof Error && error.message) return error.message;
    return "Could not load feature";
  }

  function reloadAfterLazyFeatureRetryFailure(): void {
    const url = new URL(window.location.href);
    url.searchParams.set("_forge_feature_retry", String(Date.now()));
    window.location.assign(url.toString());
  }

  function loadDocsFeature(options: { retry?: boolean } = {}): void {
    if (DocsFeature || docsLoading || (docsLoadError && !options.retry)) return;
    if (options.retry && docsRetryFailures >= 2) {
      reloadAfterLazyFeatureRetryFailure();
      return;
    }
    const retry = options.retry === true;
    const retryAttempt = retry ? docsRetryFailures + 1 : 0;
    docsLoading = true;
    docsLoadError = null;
    let execution: AppExecution<void, never> | undefined;
    const isCurrent = () => execution !== undefined && docsFeatureLoadExecution === execution;
    execution = appRuntime.runCommand(
      importDocsFeature(retryAttempt).pipe(
        Effect.matchEffect({
          onFailure: (error) =>
            Effect.sync(() => {
              if (!isCurrent()) return;
              docsLoadError = featureLoadMessage(error);
              if (retry) docsRetryFailures += 1;
            }),
          onSuccess: (feature) =>
            Effect.sync(() => {
              if (!isCurrent()) return;
              DocsFeature = feature;
              docsRetryFailures = 0;
            }),
        }),
        Effect.ensuring(
          Effect.sync(() => {
            if (!isCurrent()) return;
            docsFeatureLoadExecution = undefined;
            docsLoading = false;
          }),
        ),
      ),
      { operation: "load Docs feature", safeContext: { retryAttempt }, onFailure: () => {} },
    );
    docsFeatureLoadExecution = execution;
  }

  function openDoc(folder: string, relPath: string): void {
    navigate(docsHref({ mode: "docs", folder, doc: relPath }));
  }

  function isModeVisible(mode: keyof ModeVisibility): boolean {
    return stores?.settings.isModeVisible(mode) ?? true;
  }

  function startFullAppShell(startupStores: StoreInstances) {
    if (cleanupFullAppShell) return;
    appReady = false;
    initTheme();
    initSidebar();
    const appEl = document.getElementById("app")!;
    const cleanupContainer = initContainerObserver(runtime, appEl);
    const cleanupItemRefs = initItemRefHandler(
      appRuntime,
      handleItemReference,
      document,
      () =>
        startupStores.settings.getConfiguredRepos().map((repo) => ({
          provider: repo.provider,
          platformHost: repo.platform_host,
        })),
      (ref) => offerAddRepository(ref, handleItemReference),
    );
    const cleanupVideoFallback = initMarkdownVideoFallback(document);
    const cleanupVideoToggle = initMarkdownVideoToggle(document);
    const cancelStartup = runAppStartup(runtime, {
      stores: startupStores,
      beforeInitialLoad: () => syncGlobalRepoWithRoute(startupStores),
      loadInitialLists: !shouldDeferInitialListsToActiveView(),
      onReady: () => {
        appReady = true;
      },
    });
    cleanupFullAppShell = () => {
      cancelStartup();
      cleanupTheme();
      cleanupContainer();
      cleanupItemRefs();
      cleanupVideoFallback();
      cleanupVideoToggle();
    };
  }

  $effect(() => {
    if (stores && cleanupFullAppShell === undefined) {
      stopFullAppShell();
      startFullAppShell(stores);
    }
  });

  function syncWorkflowActionsAvailability(): void {
    const appStores = stores;
    if (!appStores?.settings.isSettingsLoaded()) return;
    const enabled = appStores.settings.isModeVisible("actions");
    if (enabled !== workflowActionsEnabled) {
      workflowActionsEnabled = enabled;
      untrack(() => appStores.workflowActions.setEnabled(enabled));
    }
    if (!enabled && getPage() === "actions") {
      untrack(() => replaceUrl(getLastActivityRoute()));
    }
  }

  $effect(syncWorkflowActionsAvailability);

  const workspacesEnabled = $derived(!stores?.settings.workspacesDisabled);
  $effect.pre(() => {
    const page = getPage();
    if (!workspacesEnabled && (isWorkspacePage(page) || page === "project-intake")) {
      untrack(() => replaceUrl(isMobilePage(page) ? "/m/activity" : getLastActivityRoute()));
    }
  });

  $effect(() => {
    if (getRoute().page === "docs") loadDocsFeature();
  });

  let lastRepo: string | undefined;

  function searchWithDesktopOptOut(): string {
    const params = new URLSearchParams(window.location.search);
    params.set("desktop", "1");
    const text = params.toString();
    return text ? `?${text}` : "?desktop=1";
  }

  function updateViewportState(): void {
    viewportWidth = window.innerWidth;
    hasCoarsePointer = window.matchMedia("(pointer: coarse)").matches;
  }

  function hasMobileUserAgent(): boolean {
    return /\b(Android|iPhone|iPod|IEMobile|Mobile)\b/i.test(navigator.userAgent);
  }

  function isPhoneLikeViewport(): boolean {
    return isPhoneLikePresentation({
      viewportWidth,
      hasCoarsePointer,
      hasMobileUserAgent: hasMobileUserAgent(),
    });
  }

  function isCompactViewport(): boolean {
    const hasNarrowContainer = isNarrow();
    return viewportWidth <= 640 || hasNarrowContainer || isPhoneLikeViewport();
  }

  function shouldUseDesktopOnPhone(): boolean {
    return new URLSearchParams(window.location.search).get("desktop") === "1";
  }

  function shouldForceMobileRoutes(): boolean {
    return (
      window.__KENN_FORGE_FORCE_MOBILE_ROUTES__ === true ||
      import.meta.env.VITE_KENN_FORGE_FORCE_MOBILE_ROUTES === "1" ||
      import.meta.env.VITE_KENN_FORGE_FORCE_MOBILE_ROUTES === "true"
    );
  }

  function shouldUseResponsiveFocusPresentation(): boolean {
    const route = getRoute();
    if (shouldUseDesktopOnPhone()) return false;
    if (!isCompactViewport() && !shouldForceMobileRoutes()) return false;
    if (route.page === "pulls") return route.view === "list";
    return route.page === "issues" || route.page === "item-lookup";
  }

  function shouldUseFocusPresentation(): boolean {
    return getPage() === "focus" || shouldUseResponsiveFocusPresentation();
  }

  const providerPages = new Set([
    "activity",
    "focus",
    "issues",
    "mobile-activity",
    "mobile-issues",
    "mobile-pulls",
    "mobile-worklists",
    "pulls",
    "queues",
    "repos",
    "worklists",
  ]);

  function providerUnavailable(): boolean {
    return appReady && providerPages.has(getPage()) && stores?.sync.getProviderAvailable() === false;
  }

  function useFocusLayoutClass(): boolean {
    return isPhoneLikeViewport() || shouldForceMobileRoutes();
  }

  // Phone presentation gets the kit-ui touch type scale even when the
  // pointer is not coarse (forced-mobile flags, UA-only detection, browser
  // engines that don't emulate pointer media). Real handheld devices match
  // the (hover: none) and (pointer: coarse) query in theme.css regardless
  // of this class.
  const usesPhoneTypeScale = $derived(
    isMobilePage(getPage()) ||
      shouldUseResponsiveMobileActivityPresentation() ||
      (shouldUseFocusPresentation() && useFocusLayoutClass()),
  );

  $effect(() => {
    document.documentElement.classList.toggle("kit-type-touch", usesPhoneTypeScale);
    return () => {
      document.documentElement.classList.remove("kit-type-touch");
    };
  });

  function shouldUseResponsiveMobileActivityPresentation(): boolean {
    if (shouldUseDesktopOnPhone()) return false;
    if (getPage() !== "activity") return false;
    return isCompactViewport() || shouldForceMobileRoutes();
  }

  function shouldDeferInitialListsToActiveView(): boolean {
    return (
      isMobilePage(getPage()) ||
      shouldUseResponsiveMobileActivityPresentation() ||
      (shouldUseFocusPresentation() && useFocusLayoutClass())
    );
  }

  function flashTopOffset(): string {
    if (onboardingActive) return "0";
    if (shouldUseFocusPresentation() && !useFocusLayoutClass()) return "0";
    // The phone shell has no application header; each screen's first row
    // starts below the device safe area.
    if (isMobilePage(getPage()) || shouldUseResponsiveMobileActivityPresentation() || shouldUseFocusPresentation()) {
      return "env(safe-area-inset-top, 0px)";
    }
    return renderedHeaderHeight > 0 ? `${renderedHeaderHeight}px` : "var(--header-height)";
  }

  function navigatePhonePRDetailTab(
    ref: Parameters<typeof buildFocusPullRequestRoute>[0],
    tab: "conversation" | "files",
    options: { replace?: boolean } | undefined,
    family: "focus" | "canonical",
  ): void {
    const path =
      family === "focus"
        ? tab === "files"
          ? buildFocusPullRequestFilesRoute(ref)
          : buildFocusPullRequestRoute(ref)
        : tab === "files"
          ? buildPullRequestFilesRoute(ref)
          : buildPullRequestRoute(ref);
    // Replace when the view says this only records which of two simultaneously
    // visible panes the user is in, so moving between them does not fill the
    // Back stack. Either way the entry keeps the phone list origin, so Back
    // from the new tab still returns to the list that opened the item.
    if (options?.replace) replaceUrl(path, carryMobileListOrigin(history.state, "replace"));
    else navigate(path, carryMobileListOrigin(history.state, "push"));
  }

  // A stack member opened from a phone PR detail is one more entry above the
  // list, so it carries the origin forward the same way a tab switch does.
  function navigatePhoneStackMember(ref: PullRequestRouteRef): boolean {
    navigate(buildFocusPullRequestRoute(ref), carryMobileListOrigin(history.state, "push"));
    return true;
  }

  // Phone-like PR and issue detail routes live inside the phone shell. The
  // header names the item, and Back returns to the list that opened it: the
  // history entry recorded by that list when it navigated, or the matching
  // phone list for a deep link that has no such entry.
  function phoneDetailItem(): { itemType: "pr" | "issue"; number: number } | null {
    const route = getRoute();
    if (route.page === "focus" && route.itemType === "pr") return { itemType: "pr", number: route.number };
    if (route.page === "focus" && route.itemType === "issue") return { itemType: "issue", number: route.number };
    if (route.page === "pulls" && route.selected) return { itemType: "pr", number: route.selected.number };
    if (route.page === "issues" && route.selected) return { itemType: "issue", number: route.selected.number };
    return null;
  }

  function phoneDetailOrigin(): MobileListOrigin {
    const item = phoneDetailItem();
    return readMobileListOrigin(history.state) ?? (item?.itemType === "issue" ? "issues" : "pulls");
  }

  function leavePhoneDetail(): void {
    if (readMobileListOrigin(history.state)) history.go(-readMobileListBackDepth(history.state));
    else replaceUrl(mobileListRoute(phoneDetailOrigin()));
  }

  function mobileModePickerPage(): Page {
    const route = getRoute();
    if (route.page === "focus") {
      return route.itemType === "issue" || route.itemType === "issues" ? "mobile-issues" : "mobile-pulls";
    }
    if (route.page === "pulls") return "mobile-pulls";
    if (route.page === "issues") return "mobile-issues";
    return getPage();
  }

  function desktopPathForMobileRoute(): string {
    const page = getPage();
    if (page === "mobile-pulls") return "/pulls";
    if (page === "mobile-issues") return "/issues";
    if (page === "mobile-workspaces") return "/workspaces";
    const route = getRoute();
    if (route.page === "mobile-worklists") {
      return route.worklistId === null ? buildWorklistsRoute() : buildWorklistRoute(route.worklistId);
    }
    if (route.page === "focus" && route.itemType === "pr") return buildPullRequestRoute(route);
    if (route.page === "focus" && route.itemType === "issue") return buildIssueRoute(route);
    if (route.page === "focus") return route.itemType === "issues" ? "/issues" : "/pulls";
    if (route.page === "pulls" || route.page === "issues") return window.location.pathname;
    if (route.page === "mobile-workspace-terminal" || route.page === "mobile-workspace-item") {
      return route.hostKey
        ? `/terminal/fleet/${encodeURIComponent(route.hostKey)}/${encodeURIComponent(route.workspaceId)}`
        : `/terminal/${encodeURIComponent(route.workspaceId)}`;
    }
    return "/";
  }

  function navigateMobile(path: string): void {
    navigate(path === "/m/workspaces" || path === "/m/worklists" ? path : `${path}${window.location.search}`);
  }

  function mobileNav(page: () => Page): MobileNavMenuContext {
    return {
      page,
      isModeVisible,
      onNavigate: navigateMobile,
      onDesktopView: useDesktopView,
    };
  }

  type MobileWorkspaceOrigin = "list" | "terminal" | "direct";
  const mobileWorkspaceOriginKey = "kennForgeMobileWorkspaceOrigin";
  const mobileWorkspaceBackDepthKey = "kennForgeMobileWorkspaceBackDepth";

  function mobileWorkspaceHistory(): { origin: MobileWorkspaceOrigin; backDepth: number } | undefined {
    const state: unknown = history.state;
    if (typeof state !== "object" || state === null) return undefined;
    const origin = Reflect.get(state, mobileWorkspaceOriginKey);
    const backDepth = Reflect.get(state, mobileWorkspaceBackDepthKey);
    if (origin !== "list" && origin !== "terminal" && origin !== "direct") return undefined;
    return {
      origin,
      backDepth: origin === "direct" ? 0 : typeof backDepth === "number" && backDepth > 0 ? backDepth : 1,
    };
  }

  function mobileWorkspaceHistoryState(
    origin: MobileWorkspaceOrigin,
    backDepth = origin === "direct" ? 0 : 1,
  ): Record<string, unknown> {
    return {
      [mobileWorkspaceOriginKey]: origin,
      [mobileWorkspaceBackDepthKey]: backDepth,
    };
  }

  function openMobileWorkspaceFromList(workspaceId: string, hostKey?: string): void {
    navigate(buildMobileWorkspaceRoute(workspaceId, hostKey), mobileWorkspaceHistoryState("list"));
  }

  function openCreatedMobileWorkspace(workspaceId: string, hostKey?: string): void {
    navigate(buildMobileWorkspaceRoute(workspaceId, hostKey));
  }

  function openMobileWorkspaceItemFromList(workspaceId: string, hostKey?: string): void {
    navigate(buildMobileWorkspaceItemRoute(workspaceId, hostKey), mobileWorkspaceHistoryState("list"));
  }

  function openMobileWorkspaceItemFromTerminal(workspaceId: string, hostKey?: string): void {
    navigate(buildMobileWorkspaceItemRoute(workspaceId, hostKey), mobileWorkspaceHistoryState("terminal"));
  }

  function openMobileWorkspaceFromItem(workspaceId: string, hostKey?: string): void {
    const mobileHistory = mobileWorkspaceHistory() ?? { origin: "direct" as const, backDepth: 0 };
    replaceUrl(
      buildMobileWorkspaceRoute(workspaceId, hostKey),
      mobileWorkspaceHistoryState(mobileHistory.origin, mobileHistory.backDepth),
    );
  }

  function leaveMobileWorkspaceTerminal(): void {
    const mobileHistory = mobileWorkspaceHistory();
    if (mobileHistory?.origin === "list") history.go(-mobileHistory.backDepth);
    else replaceUrl("/m/workspaces");
  }

  function leaveMobileWorkspaceItem(workspaceId: string, hostKey?: string): void {
    const mobileHistory = mobileWorkspaceHistory();
    if (mobileHistory?.origin === "direct") replaceUrl(buildMobileWorkspaceRoute(workspaceId, hostKey));
    else if (mobileHistory) history.go(-mobileHistory.backDepth);
    else replaceUrl(buildMobileWorkspaceRoute(workspaceId, hostKey));
  }

  // Phone-like PR detail routes have no inline workspace controller, so a
  // created or opened workspace must land in the /m workspace shell rather
  // than the desktop /terminal route, and the PR actions render as one kit
  // action grid. Desktop-narrow focus presentation keeps the desktop
  // destinations and layout.
  function phoneDetailProps(): {
    onOpenWorkspace?: (workspaceId: string, hostKey?: string) => void;
    onViewWorkspaces?: () => void;
    phonePresentation?: boolean;
  } {
    if (!useFocusLayoutClass()) return {};
    return {
      onOpenWorkspace: (workspaceId, hostKey) => navigate(buildMobileWorkspaceRoute(workspaceId, hostKey)),
      onViewWorkspaces: () => navigate("/m/workspaces"),
      phonePresentation: true,
    };
  }

  // The issue list view takes the same workspace callbacks but has no
  // phone-presentation switch of its own.
  function phoneIssueDetailProps(): {
    onOpenWorkspace?: (workspaceId: string, hostKey?: string) => void;
    onViewWorkspaces?: () => void;
  } {
    const { onOpenWorkspace, onViewWorkspaces } = phoneDetailProps();
    return onOpenWorkspace && onViewWorkspaces ? { onOpenWorkspace, onViewWorkspaces } : {};
  }

  function useDesktopView(): void {
    replaceUrl(`${desktopPathForMobileRoute()}${searchWithDesktopOptOut()}`);
  }

  function getNormalizedGlobalRepo(repo: string | undefined = getGlobalRepo()): string | undefined {
    return normalizeInteractiveRepoFilterSelection(repo, stores?.settings.getConfiguredRepos?.() ?? []);
  }

  onDestroy(() => {
    stopFullAppShell();
  });

  $effect(() => {
    const repo = getNormalizedGlobalRepo();
    if (repo !== getGlobalRepo()) {
      setGlobalRepo(repo);
      return;
    }
    if (!appReady || !stores) {
      lastRepo = repo;
      return;
    }
    if (repo === lastRepo) return;
    lastRepo = repo;
    if (shouldDeferInitialListsToActiveView()) return;
    stores.pulls.loadPulls();
    stores.issues.loadIssues();
    stores.activity.loadActivity();
  });

  $effect(() => {
    setNarrowOverride(isNarrow());
  });

  // Sync route state: restore drawer, select items, clear stale.
  $effect(() => {
    if (!stores) return;
    const route = getRoute();
    const page = route.page;

    if (page !== "activity" || !stores.settings.hasConfiguredRepos()) {
      drawerItem = null;
      commitItem = null;
    } else {
      const nextSelection = parseActivitySelection(window.location.search);
      const nextDrawer = nextSelection && nextSelection.itemType !== "commit" ? nextSelection : null;
      const nextCommit = nextSelection && nextSelection.itemType === "commit" ? nextSelection : null;
      if (!sameActivitySelection(drawerItem, nextDrawer)) {
        drawerItem = nextDrawer;
      }
      if (!sameActivityCommitSelection(commitItem, nextCommit)) {
        commitItem = nextCommit;
      }
    }

    if (route.page !== "pulls") stores.pulls.clearSelection();

    if (route.page === "pulls") {
      if ("selected" in route && route.selected && stores.settings.hasConfiguredRepos()) {
        stores.pulls.selectPR(
          route.selected.owner,
          route.selected.name,
          route.selected.number,
          route.selected.provider,
          route.selected.platformHost,
          route.selected.repoPath,
        );
      } else {
        stores.pulls.clearSelection();
      }
    } else if (route.page === "issues") {
      if (route.selected && stores.settings.hasConfiguredRepos()) {
        stores.issues.selectIssue(
          route.selected.owner,
          route.selected.name,
          route.selected.number,
          route.selected.provider,
          route.selected.platformHost,
          route.selected.repoPath,
        );
      } else {
        stores.issues.clearIssueSelection();
      }
    }
  });

  let itemLookupError = $state<string | null>(null);
  $effect(() => {
    const route = getRoute();
    if (route.page !== "item-lookup") return;
    itemLookupError = null;
    const execution = settleUntypedItemRoute(appRuntime, route, (message) => {
      itemLookupError = message;
    });
    return () => execution.interrupt();
  });

  // Keep the repo dropdown and sidebar list aligned with the item in
  // the URL. Without this, navigating to a PR/issue link leaves the
  // dropdown and left list pinned to whichever repo was picked before,
  // even though the detail pane jumped to a different one.
  $effect(() => {
    syncGlobalRepoWithRoute();
  });

  type DrawerItem = RoutedItemRef & {
    detailTab: ActivityDetailTab;
  };

  let drawerItem = $state<DrawerItem | null>(null);
  let activitySelectionRevealKey = $state(0);
  let workspaceTabs = $state<Record<string, WorkspaceTab | null>>({});
  let worklistTitle = $state<{
    id: number | null;
    selected: WorklistItemSelection | undefined;
    target: WorklistItemSelection | undefined;
    hideSelection: boolean;
  } | null>(null);
  const tabTitle = $derived.by(() => {
    const route = getRoute();
    if (onboardingActive) return "Setup · Forge";
    if (shouldUseResponsiveMobileActivityPresentation()) return "Activity · Forge";
    if (!appReady) {
      const selection = route.page === "activity" ? parseActivitySelection(window.location.search) : null;
      return routeTabTitle(route, {
        activitySelection: selection && selection.itemType !== "commit" ? selection : null,
      });
    }
    const selectedIssue = stores?.issues.getSelectedIssue();
    let titleRoute: Route =
      route.page === "issues" && !shouldUseResponsiveFocusPresentation()
        ? { page: "issues" as const, ...(selectedIssue ? { selected: selectedIssue } : {}) }
        : route;
    if (
      route.page === "worklists" &&
      worklistTitle?.id === route.worklistId &&
      worklistTitle.selected === route.selected
    ) {
      titleRoute = { ...route };
      if (worklistTitle.hideSelection || !worklistTitle.target) delete titleRoute.selected;
      else titleRoute.selected = worklistTitle.target;
    }
    const workspace = workspaceTabs[route.page];
    return routeTabTitle(titleRoute, {
      pull: stores?.detail.getDetail(),
      issue: stores?.issues.getIssueDetail(),
      activitySelection: drawerItem,
      workspace:
        workspace && "workspaceId" in route && workspace.id === route.workspaceId && workspace.hostKey === route.hostKey
          ? workspace
          : undefined,
    });
  });
  // Owned here for the same reason drawerItem is: the Activity selection lives
  // in the page's query string, and only this component writes it.
  let commitItem = $state<ActivityCommitSelection | null>(null);

  function sameActivitySelection(left: DrawerItem | null, right: DrawerItem | null): boolean {
    if (left === right) return true;
    if (left === null || right === null) return false;
    return (
      left.itemType === right.itemType &&
      left.provider === right.provider &&
      left.platformHost === right.platformHost &&
      left.repoPath === right.repoPath &&
      left.owner === right.owner &&
      left.name === right.name &&
      left.number === right.number &&
      left.detailTab === right.detailTab
    );
  }

  function sameActivityCommitSelection(
    left: ActivityCommitSelection | null,
    right: ActivityCommitSelection | null,
  ): boolean {
    if (left === right) return true;
    if (left === null || right === null) return false;
    // `title` is display text the feed supplies and the URL does not carry, so
    // it is deliberately not part of identity: comparing it would let a
    // reparse downgrade a live commit subject to the short SHA.
    return (
      left.provider === right.provider &&
      left.platformHost === right.platformHost &&
      left.repoPath === right.repoPath &&
      left.owner === right.owner &&
      left.name === right.name &&
      left.branchName === right.branchName &&
      left.commitSha === right.commitSha
    );
  }

  function updateDrawerURL(item: ActivitySelection | null): void {
    if (getPage() !== "activity") return;
    const sp = buildActivitySelectionSearch(window.location.search, item);
    const qs = sp.toString();
    replaceUrl(qs ? `/?${qs}` : "/");
  }

  function handleActivitySelect(item: ActivityItem): void {
    if (!item.repo) {
      throw new Error("activity item missing provider repo identity");
    }
    const itemType = item.item_type === "issue" ? "issue" : "pr";
    const selectedItem = {
      itemType,
      provider: item.repo.provider,
      platformHost: item.repo.platform_host,
      repositoryKey: repositoryKeyFromWire(item.repo),
      repoPath: item.repo.repo_path,
      owner: item.repo.owner,
      name: item.repo.name,
      number: item.item_number,
    } satisfies RoutedItemRef;

    if (isMobilePage(getPage()) || shouldUseResponsiveMobileActivityPresentation()) {
      navigate(buildRoutedItemRoute(selectedItem, { focus: true }), mobileListOriginState("activity"));
      return;
    }

    drawerItem = {
      ...selectedItem,
      detailTab: "conversation",
    };
    commitItem = null;
    updateDrawerURL(drawerItem);
  }

  function handleItemReference(item: RoutableItemRef): void {
    if (getPage() !== "activity") {
      navigate(buildItemRoute(item));
      return;
    }

    if (shouldUseResponsiveMobileActivityPresentation()) {
      navigate(buildRoutedItemRoute(item, { focus: true }), mobileListOriginState("activity"));
      return;
    }

    const activity = appComposition.stores.activity;
    const enabledTypes = activity.getEnabledItemTypes();
    if (!enabledTypes.has(item.itemType)) {
      activity.setEnabledItemTypes(new Set([...enabledTypes, item.itemType]));
      activity.syncToURL();
      activity.loadActivity();
    }
    drawerItem = { ...item, detailTab: "conversation" };
    commitItem = null;
    activitySelectionRevealKey += 1;
    updateDrawerURL(drawerItem);
  }

  function handleActivityDetailTabChange(tab: "conversation" | "files"): void {
    if (!drawerItem || drawerItem.itemType !== "pr") return;
    drawerItem = { ...drawerItem, detailTab: tab };
    updateDrawerURL(drawerItem);
  }

  function handleActivityDrawerItemChange(item: DrawerItem): void {
    drawerItem = item;
    updateDrawerURL(drawerItem);
  }

  function handleActivityCommitSelect(item: ActivityCommitSelection): void {
    drawerItem = null;
    commitItem = item;
    updateDrawerURL(commitItem);
  }

  function handleResponsiveStackMemberNavigate(ref: PullRequestRouteRef): boolean | void {
    if (shouldUseResponsiveFocusPresentation()) {
      // Stay in the canonical route family the list opened, as the tab
      // switch does; the phone shell renders both families the same way.
      navigate(buildPullRequestRoute(ref), carryMobileListOrigin(history.state, "push"));
      return true;
    }
    return undefined;
  }

  function closeDrawer(): void {
    drawerItem = null;
    commitItem = null;
    updateDrawerURL(null);
  }

  function handleSidebarResize(width: number): void {
    setSidebarWidth(width);
  }

  $effect(() => {
    if (!stores) return;
    setStoreInstances(() => stores!);
    const cleanupDefaults = registerScopedActions("app:defaults", defaultActions);
    // Activity-page drawer close is owned by App.svelte because drawerItem and
    // closeDrawer are local to this component. Mirrors the pre-migration
    // behavior where Escape on the activity page closed the open PR drawer.
    const cleanupActivity = registerScopedActions("app:activity-drawer", [
      {
        // kit-ui-check-ignore: string action id, not drawer markup
        id: "activity.drawer.close",
        label: "Close activity drawer",
        scope: "global",
        binding: { key: "Escape" },
        priority: 50,
        when: (ctx) => ctx.page === "activity" && (drawerItem !== null || commitItem !== null),
        handler: () => closeDrawer(),
      },
    ]);
    const onKeydown = (e: KeyboardEvent) => dispatchKeydown(e, () => buildContext(stores!), appRuntime);
    window.addEventListener("keydown", onKeydown);
    return () => {
      window.removeEventListener("keydown", onKeydown);
      cleanupActivity();
      cleanupDefaults();
    };
  });

  // PR-detail palette commands (pr.approve, pr.ready, pr.approveWorkflows).
  // Lives here in the app shell because the keyboard registry can't be
  // imported from the detail workflow. The buildPRDetailInput closure
  // assembles the action input from the active PR detail, the loaded
  // capabilities, and the app stores; it returns null when nothing is
  // ready, in which case every action's `when` returns false. PullDetail
  // registers pr.merge itself (see pr-detail-actions.ts).
  function buildPRDetailInput(ctx: Context): PRDetailActionInput | null {
    if (!stores) return null;
    if (stores.detail.isDetailFromCache()) return null;
    if (ctx.selectedPR === null) return null;
    const detail = stores.detail.getDetail();
    if (detail === null) return null;
    const sel = ctx.selectedPR;
    // Palette actions only apply to the PR that is actually loaded in
    // the detail pane. If the route-derived selection is for a different
    // PR (mid-route-change, deep link not yet resolved), we treat the
    // input as not ready so `when` returns false.
    const stale =
      detail.repo_owner !== sel.owner ||
      detail.repo_name !== sel.name ||
      (detail.merge_request?.Number ?? -1) !== sel.number ||
      detail.repo?.provider !== sel.provider ||
      detail.repo?.platform_host !== sel.platformHost ||
      detail.repo?.repo_path !== sel.repoPath;
    if (stale) return null;
    const pr = detail.merge_request;
    const capabilities = detail.repo?.capabilities;
    if (!pr || !capabilities) return null;
    const wfa = detail.workflow_approval;
    const workflowApprovalReady = Boolean(capabilities.workflow_approval && wfa?.checked && wfa.required);
    // Merge remains tied to the verified reviewed_head_sha, but approval
    // should include the latest synced provider head when one is known.
    const renderedHeadSha = detail.reviewed_head_sha ?? "";
    const latestPlatformHeadSha = detail.platform_head_sha ?? "";
    // TS cannot carry the !stores narrowing into the closure below.
    const appStores = stores;
    // Per-operation availability from the detail payload (rate limits,
    // missing write credential on GitHub App split hosts). An absent
    // entry gates nothing so older payloads keep working.
    const operations = detail.repo?.operations;
    const operationAvailable = (op: { available?: boolean } | undefined): boolean =>
      op === undefined || op.available === true;
    return {
      pr: {
        State: pr.State,
        IsDraft: pr.IsDraft,
        MergeableState: pr.MergeableState,
        platform_head_sha: latestPlatformHeadSha,
      },
      ref: {
        provider: sel.provider,
        platformHost: sel.platformHost,
        owner: sel.owner,
        name: sel.name,
        repoPath: sel.repoPath,
      },
      number: sel.number,
      viewerCan: {
        approve: capabilities.review_mutation && operationAvailable(operations?.submit_review),
        merge: capabilities.merge_mutation && operationAvailable(operations?.merge_pr),
        markReady: capabilities.ready_for_review && operationAvailable(operations?.mark_ready_for_review),
        markDraft: capabilities.draft_mutation && operationAvailable(operations?.mark_draft),
        approveWorkflows: workflowApprovalReady && operationAvailable(operations?.approve_workflow),
      },
      // PullDetail registers pr.merge, so repoSettings is not consulted.
      repoSettings: null,
      // Same identity check feeds `stale`; reaching this return means
      // selection and detail agree, so the action is fresh.
      stale: false,
      stores: { detail: stores.detail },
      requireHeadPin: capabilities.mutation_head_binding,
      ...(renderedHeadSha !== "" && { expectedHeadSha: renderedHeadSha }),
      approveCommentBody: "",
      // A head-pin conflict means the rendered head moved or was never
      // synced; reload the detail (a sync-enabled load) so the user
      // re-reviews current state, mirroring PullDetail's own handler.
      // The flash from onError carries the explanation.
      onHeadConflict: () => {
        appStores.detail.loadDetail(sel.owner, sel.name, sel.number, {
          provider: sel.provider,
          platformHost: sel.platformHost,
          repositoryKey: repositoryKeyFromWire(detail.repo),
          repoPath: sel.repoPath,
        });
      },
      onError: (msg: string) => showFlash(msg, { tone: "danger" }),
    };
  }

  $effect(() => {
    if (!stores) return;
    return registerPRDetailActions(buildPRDetailInput);
  });
</script>

<svelte:head>
  <title>{tabTitle}</title>
</svelte:head>

<svelte:window onresize={updateViewportState} />

{#snippet focusPresentation(phone: boolean)}
  {@const r = getRoute()}
  <!-- The phone shell's mobile-main is the page's only main landmark, so the
       phone presentation renders as a plain container inside it. Each detail
       here is its own screen with no list beside it, so it never shows the
       previously opened item while the new one loads. -->
  <svelte:element
    this={phone ? "div" : "main"}
    class="focus-layout"
    class:focus-layout--phone={phone}
    {@attach phone ? undefined : overlayScrollbars({ axis: "y" })}
  >
    {#if providerUnavailable()}
      {@render providerUnavailableState()}
    {/if}
    {#if r.page === "focus" && r.itemType === "mrs"}
      <FocusListView
        listType="mrs"
        {...r.repo ? { repo: r.repo } : {}}
        phonePresentation={phone}
        chunked={useFocusLayoutClass()}
      />
    {:else if r.page === "focus" && r.itemType === "issues"}
      <FocusListView
        listType="issues"
        {...r.repo ? { repo: r.repo } : {}}
        phonePresentation={phone}
        chunked={useFocusLayoutClass()}
      />
    {:else if r.page === "focus" && r.itemType === "pr"}
      {@const selectedPR = {
        owner: r.owner,
        name: r.name,
        number: r.number,
        provider: r.provider,
        platformHost: r.platformHost,
        repoPath: r.repoPath,
        repositoryKey: r.repositoryKey,
      }}
      <PRListView
        {selectedPR}
        detailTab={r.tab === "files" ? "files" : "conversation"}
        onDetailTabChange={(tab, options) => navigatePhonePRDetailTab(selectedPR, tab, options, "focus")}
        onStackMemberNavigate={navigatePhoneStackMember}
        isSidebarCollapsed={true}
        hideStaleDetailWhileLoading={true}
        hideSidebar={true}
        routeFamily="focus"
        {...phoneDetailProps()}
      />
    {:else if r.page === "focus"}
      <IssueListView
        selectedIssue={{
          owner: r.owner,
          name: r.name,
          number: r.number,
          provider: r.provider,
          platformHost: r.platformHost,
          repoPath: r.repoPath,
          repositoryKey: r.repositoryKey,
        }}
        isSidebarCollapsed={true}
        hideStaleDetailWhileLoading={true}
        hideSidebar={true}
        {...phoneIssueDetailProps()}
      />
    {:else if r.page === "pulls" && r.selected}
      {@const canonicalPR = r.selected}
      <PRListView
        selectedPR={canonicalPR}
        detailTab={r.tab === "files" ? "files" : "conversation"}
        onDetailTabChange={(tab, options) => navigatePhonePRDetailTab(canonicalPR, tab, options, "canonical")}
        isSidebarCollapsed={true}
        hideStaleDetailWhileLoading={true}
        hideSidebar={true}
        onStackMemberNavigate={handleResponsiveStackMemberNavigate}
        {...phoneDetailProps()}
      />
    {:else if r.page === "pulls"}
      <FocusListView listType="mrs" routeFamily="canonical" phonePresentation={phone} chunked={useFocusLayoutClass()} />
    {:else if r.page === "issues" && r.selected}
      <IssueListView
        selectedIssue={r.selected}
        isSidebarCollapsed={true}
        hideStaleDetailWhileLoading={true}
        hideSidebar={true}
        {...phoneIssueDetailProps()}
      />
    {:else if r.page === "issues"}
      <FocusListView
        listType="issues"
        routeFamily="canonical"
        phonePresentation={phone}
        chunked={useFocusLayoutClass()}
      />
    {/if}
  </svelte:element>
{/snippet}

<!-- Mounted once above the focus/full-shell branching so flashes raised
       through the shared store stay visible in every presentation, not just
       the desktop shell. -->
<FlashBanner top={flashTopOffset()} />
{#if onboardingActive && stores}
  <OnboardingFlow
    {stores}
    iconSrc={appIconSrc}
    onStart={startOnboarding}
    onDismiss={dismissOnboarding}
    onComplete={completeOnboarding}
  />
{:else if getPage() === "item-lookup"}
  <main class="app-main">
    {#if itemLookupError}
      <div class="loading-state" role="alert">
        <span>{itemLookupError}</span>
        <Button size="sm" onclick={() => window.location.reload()}>Reload</Button>
      </div>
    {:else}
      <div class="loading-state"><Spinner label="Loading" /></div>
    {/if}
  </main>
{:else if shouldUseFocusPresentation() && useFocusLayoutClass()}
  {@const detailItem = phoneDetailItem()}
  <section class="mobile-shell" aria-label="Phone view">
    <MobileNavScope nav={mobileNav(mobileModePickerPage)}>
      <main class="mobile-main">
        {#if detailItem}
          <MobileDetailHeader
            itemType={detailItem.itemType}
            number={detailItem.number}
            backLabel={mobileListBackLabel(phoneDetailOrigin())}
            onBack={leavePhoneDetail}
          />
        {/if}
        {@render focusPresentation(true)}
      </main>
    </MobileNavScope>
  </section>
{:else if shouldUseFocusPresentation()}
  {@render focusPresentation(false)}
{:else if isMobilePage(getPage()) || shouldUseResponsiveMobileActivityPresentation()}
  <section class="mobile-shell" aria-label="Phone view">
    <MobileNavScope nav={mobileNav(getPage)}>
      <main class="mobile-main">
        {#if !appReady}
          <div class="loading-state">
            <Spinner label="Loading" />
          </div>
        {:else}
          {#if providerUnavailable()}
            {@render providerUnavailableState()}
          {/if}
          {#if getPage() === "mobile-workspaces"}
            <MobileWorkspaceList onOpen={openMobileWorkspaceFromList} onOpenItem={openMobileWorkspaceItemFromList} />
          {:else if getPage() === "mobile-workspace-terminal" || getPage() === "mobile-workspace-item"}
            {@const route = getRoute()}
            {#if route.page === "mobile-workspace-terminal" || route.page === "mobile-workspace-item"}
              <div class="mobile-workspace-route focus-layout--phone">
                {#if route.page === "mobile-workspace-terminal" || mobileWorkspaceHistory()?.origin === "terminal"}
                  <div class="mobile-workspace-route__terminal" hidden={route.page === "mobile-workspace-item"}>
                    <MobileWorkspaceTerminal
                      onWorkspaceTabChange={(workspace) => {
                        workspaceTabs["mobile-workspace-terminal"] = workspace;
                      }}
                      workspaceId={route.workspaceId}
                      hostKey={route.hostKey}
                      visible={route.page === "mobile-workspace-terminal"}
                      onBack={leaveMobileWorkspaceTerminal}
                      onMissing={() => replaceUrl("/m/workspaces")}
                      onOpenItem={() => openMobileWorkspaceItemFromTerminal(route.workspaceId, route.hostKey)}
                    />
                  </div>
                {/if}
                {#if route.page === "mobile-workspace-item"}
                  <MobileWorkspaceItem
                    onWorkspaceTabChange={(workspace) => {
                      workspaceTabs["mobile-workspace-item"] = workspace;
                    }}
                    workspaceId={route.workspaceId}
                    hostKey={route.hostKey}
                    tab={route.tab}
                    backDestination={mobileWorkspaceHistory()?.origin === "list" ? "list" : "terminal"}
                    onBack={() => leaveMobileWorkspaceItem(route.workspaceId, route.hostKey)}
                    onMissing={() => replaceUrl("/m/workspaces")}
                    onOpenWorkspace={(workspaceId, hostKey) => openMobileWorkspaceFromItem(workspaceId, hostKey)}
                    onViewWorkspaces={() => replaceUrl("/m/workspaces")}
                    onTabChange={(tab, options) => {
                      const path = buildMobileWorkspaceItemRoute(
                        route.workspaceId,
                        route.hostKey,
                        tab === "files" ? "files" : undefined,
                      );
                      const mobileHistory = mobileWorkspaceHistory() ?? { origin: "direct" as const, backDepth: 0 };
                      if (options?.replace || mobileHistory.origin === "direct") {
                        replaceUrl(path, mobileWorkspaceHistoryState(mobileHistory.origin, mobileHistory.backDepth));
                      } else {
                        navigate(path, mobileWorkspaceHistoryState(mobileHistory.origin, mobileHistory.backDepth + 1));
                      }
                    }}
                  />
                {/if}
              </div>
            {/if}
          {:else if getPage() === "mobile-pulls"}
            <FocusListView listType="mrs" showRepoSelector phonePresentation chunked />
          {:else if getPage() === "mobile-issues"}
            <FocusListView listType="issues" showRepoSelector phonePresentation chunked />
          {:else if getPage() === "mobile-worklists"}
            {@const route = getRoute()}
            {#await import("./lib/views/MobileWorklistView.svelte")}
              <div class="loading-state"><Spinner label="Loading worklists" /></div>
            {:then { default: MobileWorklistView }}
              {#if route.page === "mobile-worklists"}
                <MobileWorklistView worklistId={route.worklistId} />
              {/if}
            {:catch}
              <div class="loading-state" role="alert">
                <span>Could not load worklists.</span>
                <button type="button" onclick={() => window.location.reload()}>Reload</button>
              </div>
            {/await}
          {:else}
            <MobileActivityView
              selectedRepo={getNormalizedGlobalRepo()}
              onRepoChange={setGlobalRepo}
              onSelectItem={handleActivitySelect}
            />
          {/if}
        {/if}
      </main>
    </MobileNavScope>
    {#if workspacesEnabled}<SessionTerminalPool />{/if}
  </section>
{:else}
  <AppHeader onheightchange={(height) => (renderedHeaderHeight = height)} />

  <main class="app-main">
    {#if getPage() === "design-system"}
      {#await import("./lib/components/design-system/DesignSystemPage.svelte")}
        <div class="loading-state"><Spinner label="Loading design system" /></div>
      {:then { default: DesignSystemPage }}
        <DesignSystemPage />
      {:catch}
        <div class="loading-state" role="alert">
          <span>Could not load design system.</span>
          <button type="button" onclick={() => window.location.reload()}>Reload</button>
        </div>
      {/await}
    {:else if !appReady}
      <div class="loading-state">
        <Spinner label="Loading" />
      </div>
    {:else}
      {#if providerUnavailable()}
        {@render providerUnavailableState()}
      {/if}
      {#if getPage() === "settings"}
        {#await import("./lib/components/settings/SettingsPage.svelte")}
          <div class="loading-state"><Spinner label="Loading settings" /></div>
        {:then { default: SettingsPage }}
          <SettingsPage />
        {:catch}
          <div class="loading-state" role="alert">
            <span>Could not load settings.</span>
            <button type="button" onclick={() => window.location.reload()}>Reload</button>
          </div>
        {/await}
      {:else if getPage() === "activity"}
        <!-- Desktop shell only: focus-presentation and mobile branches of
             this view get no controller (structural eligibility). -->
        <ActivityFeedView
          {drawerItem}
          selectionRevealKey={activitySelectionRevealKey}
          onSelectItem={handleActivitySelect}
          onCloseDrawer={closeDrawer}
          detailTab={drawerItem?.detailTab ?? "conversation"}
          onDetailTabChange={handleActivityDetailTabChange}
          onDrawerItemChange={handleActivityDrawerItemChange}
          {commitItem}
          onSelectCommit={handleActivityCommitSelect}
          inlineWorkspace={getInlineWorkspaceController("activity")}
          {workspacePaneControls}
        />
      {:else if getPage() === "worklists"}
        {@const route = getRoute()}
        {#if route.page === "worklists" && route.importFragment !== undefined}
          {#await import("./lib/views/WorklistImportView.svelte")}
            <div class="loading-state"><Spinner label="Loading worklists" /></div>
          {:then { default: WorklistImportView }}
            <WorklistImportView
              fragment={route.importFragment}
              phone={useFocusLayoutClass() && !shouldUseDesktopOnPhone()}
            />
          {:catch}
            <div class="loading-state" role="alert">
              <span>Could not load worklists.</span>
              <button type="button" onclick={() => window.location.reload()}>Reload</button>
            </div>
          {/await}
        {:else if route.page === "worklists"}
          {#await import("./lib/views/WorklistView.svelte")}
            <div class="loading-state"><Spinner label="Loading worklists" /></div>
          {:then { default: WorklistView }}
            <WorklistView
              worklistId={route.worklistId}
              selected={route.selected}
              onTitleChange={(title) => {
                worklistTitle = title;
              }}
              isSidebarCollapsed={isSidebarCollapsed()}
              sidebarWidth={getSidebarWidth()}
              sidebarOverlay={isNarrow()}
              onSidebarResize={handleSidebarResize}
              inlineWorkspace={getInlineWorkspaceController("worklists")}
              {workspacePaneControls}
            />
          {:catch}
            <div class="loading-state" role="alert">
              <span>Could not load worklists.</span>
              <button type="button" onclick={() => window.location.reload()}>Reload</button>
            </div>
          {/await}
        {/if}
      {:else if getPage() === "repos"}
        <RepoSummaryPage />
      {:else if getPage() === "queues"}
        {@const queuesRoute = getRoute()}
        {#await import("./lib/components/merge-queues/MergeQueuesPage.svelte")}
          <div class="loading-state"><Spinner label="Loading merge queues" /></div>
        {:then { default: MergeQueuesPage }}
          <MergeQueuesPage
            selectedPR={queuesRoute.page === "queues" ? (queuesRoute.selected ?? null) : null}
            detailTab={queuesRoute.page === "queues" && queuesRoute.tab === "files" ? "files" : "conversation"}
            isSidebarCollapsed={isSidebarCollapsed()}
            sidebarWidth={getSidebarWidth()}
            sidebarOverlay={isNarrow()}
            onSidebarResize={handleSidebarResize}
            inlineWorkspace={getInlineWorkspaceController("prs")}
            {workspacePaneControls}
          />
        {:catch}
          <div class="loading-state" role="alert">
            <span>Could not load merge queues.</span>
            <button type="button" onclick={() => window.location.reload()}>Reload</button>
          </div>
        {/await}
      {:else if
        getPage() === "actions" && stores.settings.isSettingsLoaded() && stores.settings.isModeVisible("actions")
      }
        {#await import("./lib/components/actions/ActionsPage.svelte")}
          <div class="loading-state"><Spinner label="Loading Actions" /></div>
        {:then { default: ActionsPage }}
          <ActionsPage />
        {:catch}
          <div class="loading-state" role="alert">
            <span>Could not load Actions.</span>
            <button type="button" onclick={() => window.location.reload()}>Reload</button>
          </div>
        {/await}
      {:else if getPage() === "repo-browser"}
        {@const route = getRoute()}
        {#if route.page === "repo-browser"}
          <RepoBrowserFeature store={stores.repoBrowser} {route} onRouteChange={updateRepoBrowserRoute} />
        {/if}
      {:else if getPage() === "docs"}
        {#if docsLoadError}
          <div class="loading-state">
            <span>{docsLoadError}</span>
            <button type="button" onclick={() => loadDocsFeature({ retry: true })}>Retry loading Docs</button>
          </div>
        {:else if !DocsFeature}
          <div class="loading-state">
            <Spinner label="Loading Docs" />
          </div>
        {/if}
      {:else if getPage() === "pulls"}
        {@const selectedPR = getSelectedPRFromRoute() ?? stores?.pulls.getSelectedPR() ?? null}
        {@const detailTab = getDetailTab()}
        <!-- Desktop shell only: focus-presentation and mobile branches of
             this view get no controller (structural eligibility). -->
        <PRListView
          {selectedPR}
          {detailTab}
          isSidebarCollapsed={isSidebarCollapsed()}
          sidebarWidth={getSidebarWidth()}
          sidebarOverlay={isNarrow()}
          onSidebarResize={handleSidebarResize}
          inlineWorkspace={getInlineWorkspaceController("prs")}
          {workspacePaneControls}
        />
      {:else if getPage() === "issues"}
        {@const selectedIssue = stores?.issues.getSelectedIssue() ?? null}
        <!-- Desktop shell only: focus-presentation and mobile branches of
               this view get no controller (structural eligibility). -->
        <IssueListView
          {selectedIssue}
          isSidebarCollapsed={isSidebarCollapsed()}
          sidebarWidth={getSidebarWidth()}
          sidebarOverlay={isNarrow()}
          onSidebarResize={handleSidebarResize}
          inlineWorkspace={getInlineWorkspaceController("issues")}
          {workspacePaneControls}
        />
      {:else if getPage() === "project-intake"}
        {@const route = getRoute()}
        {#if route.page === "project-intake"}
          <WorkspaceFirstRunPanel firstRun={false} hostKey={route.hostKey} />
        {/if}
      {:else if getPage() === "workspaces" || getPage() === "terminal"}
        <!-- Slot for the App-owned WorkspaceHost (mounted below, outside
             this page-branch chain) to reparent its live WTV wrapper into.
             WorkspaceHost reacts to workspaceId/route changes internally so
             the page doesn't flash on navigation. -->
        <div class="workspace-tab-slot" {@attach tabSlotAttachment}></div>
      {/if}
    {/if}

    <div class="docs-surface" {@attach docsSlot}></div>

    <!-- Mounted once across every desktop-shell page (this element is
           never torn down by the page-branch {#if} chain above) so the
           live WTV wrapper it hosts survives page switches; it physically
           reparents into the tab slot, an inline dock slot, or a hidden
           parking node depending on the route and inline claims. Gated on
           appReady like the pages: a direct /terminal/{id} load must not
           start workspace/runtime requests before the backend readiness
           poll and settings initialization complete — early failures
           would sit in the error state until a manual retry.
           appReady only resets when the whole shell tears down, so this
           still never remounts across page switches. -->
    {#if appReady && workspacesEnabled}
      <WorkspaceHost
        onWorkspaceTabChange={(workspace) => {
          workspaceTabs.terminal = workspace;
        }}
        isSidebarCollapsed={isSidebarCollapsed()}
        sidebarWidth={getSidebarWidth()}
        onSidebarResize={handleSidebarResize}
        isSidebarToggleEnabled={true}
        onToggleSidebar={toggleSidebar}
      />
    {/if}
  </main>

  <StatusBar />
{/if}

<!-- One mount for every layout, because resizing swaps the shell and a second
     claim gets nothing. -->
{#if appReady && !onboardingActive && getPage() !== "item-lookup" && !hasHostTheme()}
  <PromoNotice />
{/if}

<!-- Docs outlives the shells: phone and focus layouts replace the desktop
       shell, and an unsaved edit must survive that. The desktop shell's slot
       borrows this element while it is mounted. -->
<div hidden bind:this={docsParking}>
  <div class="docs-surface" bind:this={docsSurface}>
    {#if appReady && DocsFeature}
      <section class="feature-shell docs-shell" hidden={getPage() !== "docs"} aria-hidden={getPage() !== "docs"}>
        <DocsFeature
          route={docsRoute}
          active={getPage() === "docs"}
          onRouteChange={(next, options) => {
            if (options?.replace) replaceUrl(docsHref(next));
            else navigate(docsHref(next));
          }}
          searchReferences={searchKataReferences}
          onOpenKataReference={(reference, project, daemonId, kind) => {
            void openKataReference(reference, project, daemonId, kind);
          }}
        />
      </section>
    {/if}
  </div>
</div>

{#if !onboardingActive}
  <AddRepositoryDialog />
  <ItemReferencePopover
    getConfiguredRepos={() => stores?.settings.getConfiguredRepos() ?? []}
    getCurrentItem={() => {
      const current = getRoute();
      if (current.page === "activity" && drawerItem) return drawerItem;
      if ((current.page === "pulls" || current.page === "queues") && current.selected) {
        return { itemType: "pr", ...current.selected };
      }
      if (current.page === "issues" && current.selected) {
        return { itemType: "issue", ...current.selected };
      }
      if (current.page === "focus" && (current.itemType === "pr" || current.itemType === "issue")) {
        return current;
      }
      return null;
    }}
    onOpenItem={handleItemReference}
  />
  <Palette docsSearch={docsAPI.searchAll} onOpenDoc={openDoc} onOpenItem={handleItemReference} />
  <Cheatsheet />
  {#if workspacesEnabled}
    <NewWorkspaceDialog
      open={isNewWorkspaceDialogOpen()}
      seedRepo={getNewWorkspaceSeedRepo()}
      initialSource={getNewWorkspaceSource()}
      onClose={closeNewWorkspaceDialog}
      onCreated={(workspaceId, hostKey) => {
        if (isMobilePage(getPage())) openCreatedMobileWorkspace(workspaceId, hostKey);
        else if (hostKey) {
          navigate(`/terminal/fleet/${encodeURIComponent(hostKey)}/${encodeURIComponent(workspaceId)}`);
        } else {
          navigate(`/terminal/${encodeURIComponent(workspaceId)}`);
        }
      }}
    />
  {/if}
{/if}

<!-- Handed to every detail view: the controls themselves come from the hosted
     workspace's live view, and this component is the popover that holds them in a
     pane's tab strip. Declared here because the root owns the workspace slot. -->
{#snippet providerUnavailableState()}
  <section class="provider-unavailable-state" role="status" aria-live="polite">
    <h1>Hub unavailable</h1>
    <p>
      Showing the last provider data loaded in this tab, when available. Sync and refresh are paused; provider changes
      are unavailable. {#if workspacesEnabled}Local workspaces remain available.{/if}
    </p>
  </section>
{/snippet}

{#snippet workspacePaneControls(leaf: TabbedPanelLeaf)}
  <WorkspacePaneControls {leaf} />
{/snippet}

<style>
  .mobile-shell {
    --mobile-type-xs: var(--font-size-xs);
    --mobile-type-sm: var(--font-size-sm);
    --mobile-type-body: var(--font-size-md);
    --mobile-type-title: var(--font-size-xl);
    --mobile-type-display: var(--font-size-2xl);
    --mobile-type-metric: var(--font-size-2xl);
    --mobile-chrome-space-xs: 6.5px;
    --mobile-chrome-space-sm: 10px;
    --mobile-chrome-space-md: 13px;
    container-type: inline-size;
    flex: 1;
    min-height: 0;
    display: flex;
    flex-direction: column;
    overflow: hidden;
    padding-top: env(safe-area-inset-top);
    background: var(--bg-primary);
  }

  .mobile-main {
    flex: 1;
    min-height: 0;
    display: flex;
    flex-direction: column;
    overflow: hidden;
  }

  .mobile-main > .focus-layout--phone {
    padding-bottom: env(safe-area-inset-bottom);
  }

  .mobile-workspace-route,
  .mobile-workspace-route__terminal {
    flex: 1;
    min-height: 0;
    display: flex;
    flex-direction: column;
  }

  .mobile-workspace-route__terminal[hidden] {
    display: none;
  }

  .mobile-main :global(.controls-bar) {
    align-items: stretch;
    flex-wrap: wrap;
    gap: var(--mobile-chrome-space-sm);
    padding: var(--mobile-chrome-space-sm);
  }

  .mobile-main :global(.kit-search-input) {
    min-height: var(--mobile-chrome-hit-target);
  }

  .focus-layout {
    flex: 1;
    overflow-y: auto;
    background: var(--bg-primary);
    display: flex;
    flex-direction: column;
  }

  .focus-layout--phone {
    --mobile-type-xs: var(--font-size-xs);
    --mobile-type-sm: var(--font-size-sm);
    --mobile-type-body: var(--font-size-md);
    --mobile-type-title: var(--font-size-xl);
    --mobile-type-display: var(--font-size-2xl);
    --mobile-type-metric: var(--font-size-2xl);
    --focus-detail-type-xs: var(--mobile-type-xs);
    --focus-detail-type-sm: var(--mobile-type-sm);
    --focus-detail-type-body: var(--mobile-type-body);
    --focus-detail-type-title: var(--mobile-type-title);
    --focus-detail-space-xs: 6px;
    --focus-detail-space-sm: 9px;
    --focus-detail-space-md: 12px;
    --focus-detail-hit-target: 38px;
    --focus-detail-chip-height: 32px;
    --detail-mobile-type-xs: var(--focus-detail-type-xs);
    --detail-mobile-type-sm: var(--focus-detail-type-sm);
    --detail-mobile-type-body: var(--focus-detail-type-body);
    --detail-mobile-type-title: var(--focus-detail-type-title);
    --detail-mobile-hit-target: var(--focus-detail-hit-target);
    overflow: hidden;
    min-width: 0;
  }

  .focus-layout--phone :global(.kit-sidebar-layout),
  .focus-layout--phone :global(.kit-sidebar-layout__main) {
    width: 100%;
    min-width: 0;
  }

  .focus-layout--phone :global(.kit-sidebar-layout__main) {
    overflow-y: auto;
  }

  .focus-layout--phone :global(.pull-detail),
  .focus-layout--phone :global(.issue-detail) {
    box-sizing: border-box;
    width: 100%;
    max-width: none;
    padding: var(--focus-detail-space-sm);
    font-size: var(--font-size-md);
    line-height: 1.58;
  }

  /* The phone padding is too thin to hold the sync spinner fully above the content. */
  .focus-layout--phone :global(.pull-detail .sync-indicator) {
    bottom: calc(100% - 1px);
  }

  .focus-layout--phone :global(.pull-detail-content),
  .focus-layout--phone :global(.issue-detail-content) {
    width: 100%;
    max-width: none;
    margin: 0;
    gap: var(--focus-detail-space-md);
  }

  .focus-layout--phone :global(.detail-header),
  .focus-layout--phone :global(.title-line) {
    align-items: flex-start;
    gap: var(--focus-detail-space-sm);
  }

  .focus-layout--phone :global(.detail-title) {
    font-size: var(--font-size-xl);
    line-height: 1.22;
    letter-spacing: -0.015em;
  }

  .focus-layout--phone :global(.meta-row),
  .focus-layout--phone :global(.chips-row),
  .focus-layout--phone :global(.actions-row) {
    gap: var(--focus-detail-space-xs);
  }

  .focus-layout--phone :global(.meta-row) {
    align-items: flex-start;
  }

  .focus-layout--phone :global(.meta-branch) {
    display: block;
    flex: 1 1 100%;
    min-width: 0;
    max-width: 100%;
    overflow-wrap: anywhere;
    white-space: normal;
  }

  .focus-layout--phone :global(.branch-name-btn) {
    max-width: 100%;
    white-space: normal;
    overflow-wrap: anywhere;
    word-break: break-word;
    text-align: left;
  }

  .focus-layout--phone :global(.branch-name-btn--head) {
    display: inline;
    max-width: none;
  }

  .focus-layout--phone :global(.branch-target) {
    margin-left: var(--space-1);
  }

  .focus-layout--phone :global(.meta-item),
  .focus-layout--phone :global(.meta-sep),
  .focus-layout--phone :global(.sync-indicator),
  .focus-layout--phone :global(.section-title),
  .focus-layout--phone :global(.section-title-inline),
  .focus-layout--phone :global(.loading-placeholder),
  .focus-layout--phone :global(.detail-tabs .kit-tabs__tab) {
    font-size: var(--font-size-sm);
    line-height: 1.35;
  }

  .focus-layout--phone :global(.inset-box),
  .focus-layout--phone :global(.markdown-body),
  .focus-layout--phone :global(.add-description-btn),
  .focus-layout--phone :global(.detail-load-error) {
    font-size: var(--font-size-phone-prose);
    line-height: 1.5;
  }

  .focus-layout--phone :global(.comment-editor-input),
  .focus-layout--phone :global(.body-edit-textarea),
  .focus-layout--phone :global(.title-edit-input) {
    font-size: var(--font-size-md);
    line-height: 1.5;
  }

  .focus-layout--phone :global(.inset-box) {
    box-sizing: border-box;
    width: 100%;
    padding: var(--focus-detail-space-sm);
    border-radius: 11px;
  }

  .focus-layout--phone :global(.markdown-body pre),
  .focus-layout--phone :global(.markdown-body code) {
    max-width: 100%;
    white-space: pre-wrap;
    overflow-wrap: anywhere;
    word-break: break-word;
  }

  .focus-layout--phone :global(.edit-title-btn),
  .focus-layout--phone :global(.star-btn),
  .focus-layout--phone :global(.gh-link),
  .focus-layout--phone :global(.copy-icon-btn),
  .focus-layout--phone :global(.detail-description__toggle),
  .focus-layout--phone :global(.kit-button),
  .focus-layout--phone :global(.detail-tabs .kit-tabs__tab),
  .focus-layout--phone :global(.add-description-btn) {
    min-width: var(--focus-detail-hit-target);
    min-height: var(--focus-detail-hit-target);
    font-size: var(--font-size-sm);
  }

  /* The header's title actions are bare icons on desktop; on a phone they
   * become bordered, equal squares so the tap targets are visible. The
   * inline number copy button stays text-sized: it sits in a text row. */
  .focus-layout--phone :global(.edit-title-btn),
  .focus-layout--phone :global(.star-btn),
  .focus-layout--phone :global(.gh-link) {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    margin-top: 0;
    border: var(--border-width) solid var(--border-default);
    border-radius: var(--radius-sm);
    background: var(--bg-surface);
  }

  /* One control family for the phone status row. State, CI, diff stat,
   * review decision, labels, assignees, and reviewers all render as the same
   * rounded-rectangle control at the action-grid height, one size, one
   * weight, plain case. Tone tints still carry status; the pill shape and
   * uppercase label treatment are desktop density devices that read as
   * mismatched badges next to phone buttons. */
  .focus-layout--phone :global(.chips-row .kit-chip),
  .focus-layout--phone :global(.chips-row .kit-button),
  .focus-layout--phone :global(.chips-row .diff-summary-trigger) {
    min-height: var(--focus-detail-chip-height);
    min-width: 0;
    padding: 0 12px;
    border-radius: var(--radius-sm);
    font-size: var(--font-size-sm);
    font-weight: var(--font-weight-medium, 500);
    letter-spacing: normal;
    line-height: normal;
    text-transform: none;
  }

  .focus-layout--phone :global(.chips-row .btn--labels svg) {
    width: 16px;
    height: 16px;
  }

  /* Branch names are identifiers, so they keep the app mono face, at the
   * inline-code ratio the markdown body already uses so the mono line reads
   * the same size as the sans repository line above it. */
  .focus-layout--phone :global(.branch-name-btn) {
    font-family: var(--font-mono);
    font-size: 0.9em;
  }

  .focus-layout--phone :global(.meta-row .copy-number-btn) {
    /* WCAG 2.5.8 target minimum; the full phone hit target belongs to
     * standalone controls, not to a number sitting inside a text row. */
    min-width: 24px;
    min-height: 24px;
  }

  .focus-layout--phone :global(.actions-row) {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }

  .focus-layout--phone :global(.actions-row .kit-button) {
    width: 100%;
    justify-content: center;
  }

  .focus-layout--phone :global(.comment-editor-input) {
    min-height: 97.5px;
    max-height: 45svh;
    padding: var(--focus-detail-space-sm);
    border-radius: 11px;
  }

  .app-main {
    flex: 1;
    min-height: 0;
    overflow: clip;
    display: flex;
    flex-direction: column;
    position: relative;
  }

  .workspace-tab-slot {
    display: flex;
    flex: 1;
    min-height: 0;
    min-width: 0;
  }

  .loading-state {
    display: flex;
    align-items: center;
    justify-content: center;
    gap: var(--mobile-chrome-space-sm, 8px);
    flex: 1;
    color: var(--text-muted);
    font-size: var(--font-size-sm);
    animation: fade-in 0.3s ease;
  }

  /* A long repository name must not push the button beside it off a phone. */
  .loading-state > span {
    overflow-wrap: anywhere;
  }

  .provider-unavailable-state {
    display: flex;
    align-items: center;
    gap: 8px;
    padding: 8px 12px;
    border-bottom: 1px solid color-mix(in srgb, var(--accent-red) 28%, var(--border-subtle));
    background: color-mix(in srgb, var(--accent-red) 7%, var(--bg-surface));
  }

  .provider-unavailable-state h1,
  .provider-unavailable-state p {
    margin: 0;
  }

  .provider-unavailable-state h1 {
    color: var(--accent-red);
    font-size: var(--font-size-sm);
    white-space: nowrap;
  }

  .provider-unavailable-state p {
    color: var(--text-muted);
    font-size: var(--font-size-sm);
  }

  .docs-surface {
    display: contents;
  }

  .feature-shell {
    flex: 1;
    min-height: 0;
    display: flex;
    flex-direction: column;
    overflow: hidden;
  }

  .feature-shell[hidden] {
    display: none;
  }

  @keyframes fade-in {
    from {
      opacity: 0;
    }
    to {
      opacity: 1;
    }
  }
</style>
