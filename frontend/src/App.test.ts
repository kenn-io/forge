import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { Cause, Effect } from "effect";
import { tick } from "svelte";
import { afterAll, afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import * as telemetry from "./lib/app/telemetry.js";
import { mountApplication } from "./lib/app/mount.js";
import type { AppExecution, OwnedAppRuntime } from "./lib/app/runtime.js";
import { makeTestAppRuntime } from "./lib/testing/effect-layers.js";
import { makeGeneratedClient } from "./lib/testing/generated-client.js";
// Compile the root component during collection so Vite transform work is not
// charged against the first lazy-feature test's behavioral timeout.
import "./App.svelte";

const featureImports = vi.hoisted(() => ({
  docs: 0,
  failDocsOnce: false,
  coldScreens: [] as string[],
}));

let reportError: import("./lib/app-stores.svelte.js").AppStoreOptions["onError"];

const startup = vi.hoisted(() => ({
  autoReady: true,
  emptyConfiguredRepos: false,
  readyCallbacks: [] as Array<() => void>,
}));

const kataIntegration = vi.hoisted(() => ({
  search: vi.fn(),
  resolveReference: vi.fn(),
  resolveUID: vi.fn(),
  launch: vi.fn(),
}));

vi.mock("./lib/app-stores.svelte.js", async (original) => {
  const actual = await original<typeof import("./lib/app-stores.svelte.js")>();
  return {
    ...actual,
    createAppStores: (...args: Parameters<typeof actual.createAppStores>) => {
      reportError = args[0].onError;
      const stores = actual.createAppStores(...args);
      if (startup.emptyConfiguredRepos) stores.stores.settings.setConfiguredRepos([]);
      return stores;
    },
  };
});

vi.mock("./lib/Provider.svelte", async () => ({
  default: (await import("./lib/testing/AppProviderMock.svelte")).default,
}));
vi.mock("./lib/views/PRListView.svelte", async () => ({
  default: (await import("./lib/testing/AppNavigationContextProbe.svelte")).default,
}));
vi.mock("./lib/views/IssueListView.svelte", async () => ({
  default: (await import("./lib/testing/AppViewStub.svelte")).default,
}));
vi.mock("./lib/views/ActivityFeedView.svelte", async () => ({
  default: (await import("./lib/testing/AppViewStub.svelte")).default,
}));
vi.mock("./lib/views/MobileActivityView.svelte", async () => ({
  default: (await import("./lib/testing/AppViewStub.svelte")).default,
}));
vi.mock("./lib/views/FocusListView.svelte", async () => ({
  default: (await import("./lib/testing/AppNavigationContextProbe.svelte")).default,
}));
vi.mock("./lib/components/workspace/WorkspaceCreateSplitButton.svelte", async () => ({
  default: (await import("./lib/testing/AppViewStub.svelte")).default,
}));
vi.mock("./lib/context.js", async (importOriginal) => ({
  ...(await importOriginal<typeof import("./lib/context.js")>()),
  getStores: () => ({
    settings: {
      getLaunchTargets: () => [],
      getTerminalSettings: () => ({ retained_sessions: 10 }),
    },
  }),
}));
vi.mock("./lib/utils/repo-filter-values.js", async (importOriginal) => ({
  ...(await importOriginal<typeof import("./lib/utils/repo-filter-values.js")>()),
  normalizeRepoFilterSelection: (repo: string | undefined) => repo,
}));

vi.mock("./lib/components/layout/AppHeader.svelte", async () => ({
  default: (await import("./lib/testing/AppViewStub.svelte")).default,
}));
vi.mock("./lib/components/layout/StatusBar.svelte", async () => ({
  default: (await import("./lib/testing/AppViewStub.svelte")).default,
}));
vi.mock("./lib/components/keyboard/Palette.svelte", async () => ({
  default: (await import("./lib/testing/AppViewStub.svelte")).default,
}));
vi.mock("./lib/components/keyboard/Cheatsheet.svelte", async () => ({
  default: (await import("./lib/testing/AppViewStub.svelte")).default,
}));
vi.mock("./lib/components/repositories/RepoSummaryPage.svelte", async () => ({
  default: (await import("./lib/testing/AppViewStub.svelte")).default,
}));
vi.mock("./lib/components/settings/SettingsPage.svelte", async () => {
  featureImports.coldScreens.push("settings");
  return { default: (await import("./lib/testing/AppViewStub.svelte")).default };
});
vi.mock("./lib/components/actions/ActionsPage.svelte", async () => {
  featureImports.coldScreens.push("actions");
  return { default: (await import("./lib/testing/AppViewStub.svelte")).default };
});
vi.mock("./lib/components/terminal/WorkspaceTerminalView.svelte", async () => ({
  default: (await import("./lib/testing/AppViewStub.svelte")).default,
}));

vi.mock("./lib/components/design-system/DesignSystemPage.svelte", async () => {
  featureImports.coldScreens.push("design-system");
  return { default: (await import("./lib/testing/AppViewStub.svelte")).default };
});
vi.mock("./lib/features/docs/DocsFeature.svelte", async () => {
  featureImports.docs += 1;
  if (featureImports.failDocsOnce) {
    featureImports.failDocsOnce = false;
    throw new Error("docs chunk unavailable");
  }
  return {
    default: (await import("./lib/testing/AppDocsFeatureMock.svelte")).default,
  };
});
vi.mock("./lib/features/docs/DocsFeature.svelte?retry", async () => {
  featureImports.docs += 1;
  return {
    default: (await import("./lib/testing/AppDocsFeatureMock.svelte")).default,
  };
});
vi.mock("./lib/features/docs/DocsFeature.svelte?retry2", async () => {
  featureImports.docs += 1;
  return {
    default: (await import("./lib/testing/AppDocsFeatureMock.svelte")).default,
  };
});
vi.mock("./lib/api/kata/integration.js", () => ({
  fetchKataDaemons: vi.fn(async () => []),
  resolveKataIssueReference: kataIntegration.resolveUID,
  resolveKataTextReference: kataIntegration.resolveReference,
  searchKataReferences: kataIntegration.search,
  resolveKataLaunchTarget: kataIntegration.launch,
}));
vi.mock("./lib/api/docs/api.js", () => ({
  createDocsAPI: () => ({}),
}));
vi.mock("./lib/utils/appStartup.js", () => ({
  runAppStartup: (
    _runtime: OwnedAppRuntime,
    {
      afterBackendReady,
      onReady,
    }: {
      afterBackendReady?: Effect.Effect<void>;
      onReady: () => void;
    },
  ) => {
    const markReady = () => {
      if (afterBackendReady) Effect.runFork(afterBackendReady);
      onReady();
    };
    if (startup.autoReady) {
      queueMicrotask(markReady);
    } else {
      startup.readyCallbacks.push(markReady);
    }
    return vi.fn();
  },
}));

function installBrowserGlobals() {
  vi.stubGlobal("matchMedia", (query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener: vi.fn(),
    removeEventListener: vi.fn(),
    addListener: vi.fn(),
    removeListener: vi.fn(),
    dispatchEvent: vi.fn(),
  }));
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe = vi.fn();
      unobserve = vi.fn();
      disconnect = vi.fn();
    },
  );
}

function createAppTarget() {
  const target = document.createElement("div");
  target.id = "app";
  document.body.appendChild(target);
  return target;
}

function testAppRuntime(onDispose: () => void): OwnedAppRuntime {
  return {
    disposeEffect: Effect.sync(onDispose),
    runCommand: <A, E>(): AppExecution<A, E> => ({
      interrupt: () => {},
      await: Effect.never,
      exit: new Promise(() => {}),
    }),
    runMicrotask: (): AppExecution<void, never> => ({
      interrupt: () => {},
      await: Effect.never,
      exit: new Promise(() => {}),
    }),
  };
}

const appRuntime = makeTestAppRuntime(makeGeneratedClient());

describe("App feature routes", () => {
  beforeEach(async () => {
    localStorage.clear();
    startup.emptyConfiguredRepos = false;
    vi.clearAllMocks();
    featureImports.docs = 0;
    featureImports.failDocsOnce = false;
    startup.autoReady = true;
    startup.readyCallbacks = [];
    kataIntegration.search.mockResolvedValue([]);
    kataIntegration.resolveReference.mockRejectedValue(new Error("reference not resolved"));
    kataIntegration.launch.mockResolvedValue({ available: false, reason: "browser_unavailable" });
    installBrowserGlobals();
    window.history.replaceState(null, "", "/pulls");
    const { replaceUrl } = await import("./lib/stores/router.svelte.ts");
    replaceUrl("/pulls");
  });

  afterEach(() => {
    delete window.__KENN_EMBEDDED_KENN_LINKS__;
    delete window.ReactNativeWebView;
    cleanup();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  afterAll(async () => {
    await Effect.runPromise(appRuntime.disposeEffect);
  });

  it("does not reread projects on navigation", async () => {
    localStorage.setItem("kenn-forge:first-run-onboarding", "complete");
    startup.emptyConfiguredRepos = true;
    const listProjects = vi.fn(async () => ({
      projects: [{ id: "p1", display_name: "repo", local_path: "/code/repo", created_at: "", updated_at: "" }],
    }));
    const runtime = makeTestAppRuntime(makeGeneratedClient({ ProjectsService: { listProjects } }));
    const { default: App } = await import("./App.svelte");
    const { replaceUrl } = await import("./lib/stores/router.svelte.ts");
    try {
      render(App, { target: createAppTarget(), props: { runtime } });
      await waitFor(() => expect(listProjects).toHaveBeenCalledOnce());
      for (const page of ["/issues", "/pulls", "/issues"]) {
        replaceUrl(page);
        await tick();
      }
      expect(listProjects).toHaveBeenCalledOnce();
    } finally {
      cleanup();
      await Effect.runPromise(runtime.disposeEffect);
    }
  });

  it("sees a project added after load before reopening setup", async () => {
    localStorage.setItem("kenn-forge:first-run-onboarding", "complete");
    startup.emptyConfiguredRepos = true;
    const project = { id: "p1", display_name: "repo", local_path: "/code/repo", created_at: "", updated_at: "" };
    let projects: Array<typeof project> = [];
    const listProjects = vi.fn(async () => ({ projects }));
    const runtime = makeTestAppRuntime(makeGeneratedClient({ ProjectsService: { listProjects } }));
    let projectRead: Promise<unknown> | undefined;
    const runCommand: OwnedAppRuntime["runCommand"] = (program, options) => {
      const execution = runtime.runCommand(program, options);
      if (options.operation === "list onboarding projects") projectRead = execution.exit;
      return execution;
    };
    const { default: App } = await import("./App.svelte");
    const { replaceUrl } = await import("./lib/stores/router.svelte.ts");
    replaceUrl("/workspaces");
    try {
      render(App, { target: createAppTarget(), props: { runtime: { ...runtime, runCommand } } });
      await waitFor(() => expect(listProjects).toHaveBeenCalled());
      await projectRead;
      projects = [project];
      replaceUrl("/pulls");
      await tick();
      await projectRead;
      await tick();
      expect(screen.queryByRole("region", { name: "Kenn Forge first-run setup" })).toBeNull();
    } finally {
      cleanup();
      await Effect.runPromise(runtime.disposeEffect);
    }
  });

  it.each([
    { stale: true, opens: true },
    { stale: false, opens: false },
    { stale: null, opens: false },
  ])("reopens completed setup only without available registered projects", async ({ stale, opens }) => {
    localStorage.setItem("kenn-forge:first-run-onboarding", "complete");
    startup.emptyConfiguredRepos = true;
    const listProjects = vi.fn(async () => {
      if (stale === null) throw new Error("unavailable");
      return {
        projects: [
          { id: "p1", display_name: "repo", local_path: "/code/repo", is_stale: stale, created_at: "", updated_at: "" },
        ],
      };
    });
    const runtime = makeTestAppRuntime(makeGeneratedClient({ ProjectsService: { listProjects } }));
    let projectRead: Promise<unknown> | undefined;
    const runCommand: OwnedAppRuntime["runCommand"] = (program, options) => {
      const execution = runtime.runCommand(program, options);
      if (options.operation === "list onboarding projects") projectRead = execution.exit;
      return execution;
    };
    const { default: App } = await import("./App.svelte");
    try {
      render(App, { target: createAppTarget(), props: { runtime: { ...runtime, runCommand } } });
      await waitFor(() => expect(listProjects).toHaveBeenCalled());
      await projectRead;
      await tick();
      await waitFor(() =>
        expect(Boolean(screen.queryByRole("region", { name: "Kenn Forge first-run setup" }))).toBe(opens),
      );
    } finally {
      cleanup();
      await Effect.runPromise(runtime.disposeEffect);
    }
  });

  it("preserves structured replace navigation through application context", async () => {
    const replaceState = vi.spyOn(window.history, "replaceState");
    const pushState = vi.spyOn(window.history, "pushState");
    const { default: App } = await import("./App.svelte");

    render(App, { target: createAppTarget(), props: { runtime: appRuntime } });
    await waitFor(() => expect(screen.getByRole("button", { name: "Replace navigation probe" })).toBeTruthy());
    replaceState.mockClear();
    pushState.mockClear();

    await fireEvent.click(screen.getByRole("button", { name: "Replace navigation probe" }));

    expect(replaceState).toHaveBeenCalledWith(null, "", "/issues");
    expect(pushState).not.toHaveBeenCalled();
  });

  it("loads infrequent screens only when their route is opened", async () => {
    const { default: App } = await import("./App.svelte");
    render(App, { target: createAppTarget(), props: { runtime: appRuntime } });
    await waitFor(() => expect(screen.queryByRole("status", { name: "Loading" })).toBeNull());
    expect(featureImports.coldScreens).toEqual([]);

    const { navigate } = await import("./lib/stores/router.svelte.ts");
    navigate("/settings");
    await waitFor(() => expect(featureImports.coldScreens).toEqual(["settings"]));
    navigate("/design-system");
    await waitFor(() => expect(featureImports.coldScreens).toEqual(["settings", "design-system"]));
  });

  it("retries lazy feature imports after a chunk load failure", async () => {
    featureImports.failDocsOnce = true;
    const { replaceUrl } = await import("./lib/stores/router.svelte.ts");
    replaceUrl("/docs?folder=notes&doc=README.md");
    const { default: App } = await import("./App.svelte");

    render(App, { target: createAppTarget(), props: { runtime: appRuntime } });

    await waitFor(() => expect(featureImports.docs).toBe(1));
    expect(screen.getByText(/\[vitest\] There was an error when mocking a module/)).toBeTruthy();
    expect(featureImports.docs).toBe(1);

    await fireEvent.click(screen.getByRole("button", { name: "Retry loading Docs" }));

    await waitFor(() => expect(screen.getByTestId("docs-feature")).toBeTruthy());
    expect(featureImports.docs).toBe(2);
  }, 10_000);

  it("waits for app readiness before mounting lazy feature shells", async () => {
    startup.autoReady = false;
    const { replaceUrl } = await import("./lib/stores/router.svelte.ts");
    replaceUrl("/docs?folder=notes&doc=README.md");
    const { default: App } = await import("./App.svelte");

    render(App, { target: createAppTarget(), props: { runtime: appRuntime } });
    await waitFor(() => expect(screen.getByRole("status", { name: "Loading" })).toBeTruthy());
    await waitFor(() => expect(featureImports.docs).toBe(1));

    expect(screen.queryByTestId("docs-feature")).toBeNull();

    for (const onReady of startup.readyCallbacks) {
      onReady();
    }
    await waitFor(() => expect(screen.getByTestId("docs-feature")).toBeTruthy());
  });

  it("keeps Docs mounted while hidden", async () => {
    const { default: App } = await import("./App.svelte");

    render(App, { target: createAppTarget(), props: { runtime: appRuntime } });
    await waitFor(() => expect(screen.queryByRole("status", { name: "Loading" })).toBeNull());

    const { navigate } = await import("./lib/stores/router.svelte.ts");

    navigate("/docs?folder=notes&doc=README.md");
    await waitFor(() => expect(screen.getByTestId("docs-feature")).toBeTruthy());

    await fireEvent.click(screen.getByRole("button", { name: "Docs count 0" }));
    expect(document.querySelector("[data-testid='docs-feature'] button")?.textContent).toContain("Docs count 1");

    navigate("/repos");
    await waitFor(() => expect(document.querySelector(".docs-shell")?.hasAttribute("hidden")).toBe(true));
    expect(document.querySelector("[data-testid='docs-feature'] button")?.textContent).toContain("Docs count 1");

    navigate("/docs?folder=notes&doc=guide.md");
    await waitFor(() => expect(document.querySelector(".docs-shell")?.hasAttribute("hidden")).toBe(false));
    expect(document.querySelector("[data-testid='docs-feature'] button")?.textContent).toContain("Docs count 1");
  });

  it("keeps both deferred merge actions when the provider returns details", async () => {
    const { default: App } = await import("./App.svelte");
    const { getFlashes, dismissFlash } = await import("./lib/stores/flash.svelte.js");
    render(App, { target: createAppTarget(), props: { runtime: appRuntime } });
    try {
      reportError?.(
        "GitLab refused the merge.",
        {
          provider: "gitlab",
          platformHost: "gitlab.example.com",
          repoPath: "acme/widget",
          owner: "acme",
          name: "widget",
          number: 42,
        },
        "403 forbidden",
      );
      await tick();
      expect(screen.getByRole("button", { name: "Copy details" })).toBeTruthy();
      await fireEvent.click(screen.getByRole("button", { name: "Open pull request" }));
      expect(window.location.pathname).toBe("/host/gitlab.example.com/pulls/gitlab/acme/widget/42");
    } finally {
      for (const flash of getFlashes()) dismissFlash(flash.id);
    }
  });

  it("renders flashes raised through the shared store in the app-mounted kit banner", async () => {
    const { default: App } = await import("./App.svelte");
    render(App, { target: createAppTarget(), props: { runtime: appRuntime } });
    await waitFor(() => expect(screen.queryByRole("status", { name: "Loading" })).toBeNull());

    // Import through the same facade every caller uses. This guards the
    // single-module-instance invariant the flash unification depends on: if
    // If frontend modules ever resolve different kit-ui copies, the
    // flash lands in a store the mounted banner does not read and this fails.
    const { showFlash, getFlashes, dismissFlash } = await import("./lib/stores/flash.svelte.js");
    try {
      showFlash("first shared-store flash");
      await waitFor(() => expect(screen.getByText("first shared-store flash")).toBeTruthy());

      // Stacking (not latest-wins replacement) is the intended semantics of
      // the kit store; both flashes stay visible.
      showFlash("second shared-store flash");
      await waitFor(() => expect(screen.getByText("second shared-store flash")).toBeTruthy());
      expect(screen.getByText("first shared-store flash")).toBeTruthy();
    } finally {
      for (const flash of getFlashes()) dismissFlash(flash.id);
    }
  });

  it.each(["plain browser", "Android app"])(
    "opens a Docs Kata reference through its pinned daemon launch target in the %s",
    async (host) => {
      if (host === "Android app") {
        window.__KENN_EMBEDDED_KENN_LINKS__ = true;
        window.ReactNativeWebView = { postMessage: vi.fn() };
      }
      kataIntegration.resolveReference.mockResolvedValueOnce({
        uid: "issue-solo",
        project_uid: "project-a",
      });
      kataIntegration.launch.mockResolvedValueOnce({
        available: true,
        url: "https://kata.example.test/kata?issue=issue-solo#direct=1",
      });
      const replace = vi.fn();
      const close = vi.fn();
      const popup = { opener: window, close, location: { replace } } as unknown as Window;
      const open = vi.spyOn(window, "open").mockReturnValue(popup);
      const { replaceUrl } = await import("./lib/stores/router.svelte.ts");
      replaceUrl("/docs?folder=notes&doc=README.md");
      const { default: App } = await import("./App.svelte");

      render(App, { target: createAppTarget(), props: { runtime: appRuntime } });
      await waitFor(() => expect(screen.getByTestId("docs-feature")).toBeTruthy());
      await fireEvent.click(screen.getByRole("button", { name: "Open Kata reference" }));

      await waitFor(() =>
        expect(replace).toHaveBeenCalledWith("https://kata.example.test/kata?issue=issue-solo#direct=1"),
      );
      expect(open.mock.calls).toEqual([["about:blank", "_blank"]]);
      expect(popup.opener).toBeNull();
      expect(close).not.toHaveBeenCalled();
      expect(kataIntegration.resolveReference).toHaveBeenCalledWith("docs-daemon", undefined, "solo");
      expect(kataIntegration.search).not.toHaveBeenCalled();
      expect(kataIntegration.launch).toHaveBeenCalledWith("docs-daemon", "issue-solo");
    },
  );

  it("opens a Docs Kata reference by link in an app that opens kenn:// links", async () => {
    window.__KENN_EMBEDDED_KENN_LINKS__ = true;
    kataIntegration.resolveReference.mockResolvedValueOnce({
      uid: "issue-solo",
      project_uid: "project-a",
    });
    // Such an app routes the link and denies the popup.
    const open = vi.spyOn(window, "open").mockReturnValue(null);
    const { replaceUrl } = await import("./lib/stores/router.svelte.ts");
    replaceUrl("/docs?folder=notes&doc=README.md");
    const { default: App } = await import("./App.svelte");

    render(App, { target: createAppTarget(), props: { runtime: appRuntime } });
    await waitFor(() => expect(screen.getByTestId("docs-feature")).toBeTruthy());
    await fireEvent.click(screen.getByRole("button", { name: "Open Kata reference" }));

    await waitFor(() => expect(open.mock.calls).toEqual([["kenn://kata?issue=issue-solo", "_blank", "noopener"]]));
    const { getFlashes } = await import("./lib/stores/flash.svelte.js");
    expect(getFlashes()).toEqual([]);
    expect(kataIntegration.launch).not.toHaveBeenCalled();
  });

  it("opens a completed qualified Docs Kata reference through exact resolution", async () => {
    kataIntegration.resolveReference.mockResolvedValueOnce({
      uid: "issue-closed",
      project_uid: "project-a",
    });
    kataIntegration.launch.mockResolvedValueOnce({
      available: true,
      url: "https://kata.example.test/issues/issue-closed",
    });
    const replace = vi.fn();
    const popup = { opener: window, close: vi.fn(), location: { replace } } as unknown as Window;
    vi.spyOn(window, "open").mockReturnValue(popup);
    const { replaceUrl } = await import("./lib/stores/router.svelte.ts");
    replaceUrl("/docs?folder=notes&doc=README.md");
    const { default: App } = await import("./App.svelte");

    render(App, { target: createAppTarget(), props: { runtime: appRuntime } });
    await waitFor(() => expect(screen.getByTestId("docs-feature")).toBeTruthy());
    await fireEvent.click(screen.getByRole("button", { name: "Open closed Kata reference" }));

    await waitFor(() => expect(replace).toHaveBeenCalledWith("https://kata.example.test/issues/issue-closed"));
    expect(kataIntegration.resolveReference).toHaveBeenCalledWith("docs-daemon", "Project A", "closed-task");
    expect(kataIntegration.search).not.toHaveBeenCalled();
    expect(kataIntegration.launch).toHaveBeenCalledWith("docs-daemon", "issue-closed");
  });

  it("opens a completed bare Docs Kata reference through unique exact resolution", async () => {
    kataIntegration.resolveReference.mockResolvedValueOnce({
      uid: "issue-completed-bare",
      project_uid: "project-a",
    });
    kataIntegration.launch.mockResolvedValueOnce({
      available: true,
      url: "https://kata.example.test/issues/issue-completed-bare",
    });
    const replace = vi.fn();
    const popup = { opener: window, close: vi.fn(), location: { replace } } as unknown as Window;
    vi.spyOn(window, "open").mockReturnValue(popup);
    const { replaceUrl } = await import("./lib/stores/router.svelte.ts");
    replaceUrl("/docs?folder=notes&doc=README.md");
    const { default: App } = await import("./App.svelte");

    render(App, { target: createAppTarget(), props: { runtime: appRuntime } });
    await waitFor(() => expect(screen.getByTestId("docs-feature")).toBeTruthy());
    await fireEvent.click(screen.getByRole("button", { name: "Open completed bare Kata reference" }));

    await waitFor(() => expect(replace).toHaveBeenCalledWith("https://kata.example.test/issues/issue-completed-bare"));
    expect(kataIntegration.resolveReference).toHaveBeenCalledWith("docs-daemon", undefined, "completed-bare");
    expect(kataIntegration.search).not.toHaveBeenCalled();
    expect(kataIntegration.launch).toHaveBeenCalledWith("docs-daemon", "issue-completed-bare");
  });

  it("rejects an unsafe Docs Kata launch target before navigating the reserved window", async () => {
    kataIntegration.resolveReference.mockResolvedValueOnce({
      uid: "issue-unsafe",
      project_uid: "project-a",
    });
    kataIntegration.launch.mockResolvedValueOnce({
      available: true,
      url: "javascript:alert(document.cookie)",
    });
    const replace = vi.fn();
    const close = vi.fn();
    const popup = { opener: window, close, location: { replace } } as unknown as Window;
    vi.spyOn(window, "open").mockReturnValue(popup);
    const { replaceUrl } = await import("./lib/stores/router.svelte.ts");
    replaceUrl("/docs?folder=notes&doc=README.md");
    const { default: App } = await import("./App.svelte");

    render(App, { target: createAppTarget(), props: { runtime: appRuntime } });
    await waitFor(() => expect(screen.getByTestId("docs-feature")).toBeTruthy());
    await fireEvent.click(screen.getByRole("button", { name: "Open Kata reference" }));

    const { getFlashes, dismissFlash } = await import("./lib/stores/flash.svelte.js");
    await waitFor(() => expect(close).toHaveBeenCalledTimes(1));
    expect(replace).not.toHaveBeenCalled();
    expect(getFlashes()).toContainEqual(
      expect.objectContaining({ message: "Kata returned an unsafe browser URL.", tone: "danger" }),
    );
    for (const flash of getFlashes()) dismissFlash(flash.id);
  });

  it("awaits Svelte unmount and managed runtime finalizers exactly once", async () => {
    const target = createAppTarget();
    const finalized = vi.fn();
    const mounted = mountApplication(target, testAppRuntime(finalized));
    await waitFor(() => expect(target.childElementCount).toBeGreaterThan(0));

    await Effect.runPromise(mounted.dispose);
    await Effect.runPromise(mounted.dispose);

    expect(target.childElementCount).toBe(0);
    expect(finalized).toHaveBeenCalledOnce();
  });

  it.each([
    [59_999, "under_1m"],
    [60_000, "1_to_5m"],
    [120_000, "1_to_5m"],
    [300_000, "5_to_30m"],
    [1_800_000, "5_to_30m"],
    [1_800_001, "30m_to_2h"],
    [7_200_000, "30m_to_2h"],
    [7_200_001, "over_2h"],
  ])("reports %i visible milliseconds as %s through the daemon route", async (elapsed, bucket) => {
    startup.autoReady = false;
    let now = 0;
    let hidden = true;
    vi.spyOn(performance, "now").mockImplementation(() => now);
    vi.spyOn(document, "hidden", "get").mockImplementation(() => hidden);
    const posts: Array<{ url: string; body: unknown; keepalive: boolean }> = [];
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      const request = new Request(input, init);
      posts.push({ url: request.url, body: await request.json(), keepalive: request.keepalive });
      return Response.json({ status: "queued" }, { status: 202 });
    });
    let appOpens: { interruptUnsafe: () => void } | undefined;
    const runtime: OwnedAppRuntime = {
      ...testAppRuntime(() => {}),
      runCommand: <A, E>(program: unknown, options: { readonly operation: string }): AppExecution<A, E> => {
        if (options.operation !== "report app opens") {
          return { interrupt: () => {}, await: Effect.never, exit: new Promise(() => {}) };
        }
        appOpens = Effect.runFork(program as Effect.Effect<A, E>);
        return { interrupt: () => appOpens?.interruptUnsafe(), await: Effect.never, exit: new Promise(() => {}) };
      },
    };
    const mounted = mountApplication(createAppTarget(), runtime);

    await waitFor(() => expect(posts).toHaveLength(1));
    expect(posts[0]?.url).toMatch(/\/api\/v1\/telemetry\/events$/);
    expect(posts[0]?.body).toEqual({ event: "app_opened", properties: { surface: "web" } });
    now = 600_000;
    window.dispatchEvent(new Event("pagehide"));
    hidden = false;
    document.dispatchEvent(new Event("visibilitychange"));
    now += elapsed;
    hidden = true;
    document.dispatchEvent(new Event("visibilitychange"));
    window.dispatchEvent(new Event("pagehide"));
    await waitFor(() => expect(posts).toHaveLength(2));
    expect(posts[1]?.url).toBe(posts[0]?.url);
    expect(posts[1]?.keepalive).toBe(true);
    expect(posts[1]?.body).toEqual({ event: "session_ended", properties: { surface: "web", duration_bucket: bucket } });
    now += 600_000;
    hidden = false;
    window.dispatchEvent(new Event("pageshow"));
    now += 120_000;
    window.dispatchEvent(new Event("pagehide"));
    await waitFor(() => expect(posts).toHaveLength(3));
    expect(posts[2]?.body).toEqual({
      event: "session_ended",
      properties: { surface: "web", duration_bucket: "1_to_5m" },
    });
    await Effect.runPromise(mounted.dispose);
    window.dispatchEvent(new Event("pageshow"));
    window.dispatchEvent(new Event("pagehide"));
    expect(posts).toHaveLength(3);
  });

  it("reports mapped screens after startup, navigation, and history", async () => {
    startup.autoReady = false;
    const reportScreen = vi.spyOn(telemetry, "reportScreen");
    const runtime = testAppRuntime(() => {});
    const { replaceUrl, navigate } = await import("./lib/stores/router.svelte.ts");
    replaceUrl("/docs?folder=notes&doc=README.md");
    const mounted = mountApplication(createAppTarget(), runtime);
    try {
      await waitFor(() => expect(startup.readyCallbacks).toHaveLength(1));
      expect(reportScreen).not.toHaveBeenCalled();
      startup.readyCallbacks[0]!();
      await waitFor(() => expect(reportScreen).toHaveBeenLastCalledWith(runtime, "docs"));
      navigate("/settings");
      await waitFor(() => expect(reportScreen).toHaveBeenLastCalledWith(runtime, "settings"));
      window.history.replaceState(null, "", "/issues");
      window.dispatchEvent(new PopStateEvent("popstate"));
      await waitFor(() => expect(reportScreen).toHaveBeenLastCalledWith(runtime, "issues"));
    } finally {
      await Effect.runPromise(mounted.dispose);
    }
  });

  it("preserves visible duration while a later-day permission check pauses tracking", async () => {
    startup.autoReady = false;
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(new Date("2026-10-17T23:58:00Z"));
    let now = 0;
    vi.spyOn(performance, "now").mockImplementation(() => now);
    vi.spyOn(document, "hidden", "get").mockReturnValue(false);
    const receipt = Promise.withResolvers<Response>();
    const posts: Array<{ event: string; properties: Record<string, string> }> = [];
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      posts.push(await new Request(input, init).json());
      return posts.length === 2 ? receipt.promise : Response.json({ status: "queued" }, { status: 202 });
    });
    const startReporter = vi.spyOn(telemetry, "startRuntimeTelemetry");
    const owner = makeTestAppRuntime();
    const runtime: OwnedAppRuntime = {
      ...testAppRuntime(() => {}),
      disposeEffect: owner.disposeEffect,
      runCommand: (program, options) =>
        options.operation === "report app opens"
          ? owner.runCommand(program, options)
          : testAppRuntime(() => {}).runCommand(program, options),
    };
    const mounted = mountApplication(createAppTarget(), runtime);
    try {
      const quiet = vi.fn();
      startReporter.mock.results[0]!.value.onQuietChange(quiet);
      await vi.waitFor(() => expect(quiet).toHaveBeenLastCalledWith(false, "enabled"));
      now = 240_000;
      vi.setSystemTime(new Date("2026-10-18T00:02:00Z"));
      window.dispatchEvent(new Event("focus"));
      await vi.waitFor(() => expect(quiet).toHaveBeenLastCalledWith(true, "checking"));
      now += 2_400_000;
      receipt.resolve(Response.json({ status: "queued" }, { status: 202 }));
      await vi.waitFor(() => expect(quiet).toHaveBeenLastCalledWith(false, "enabled"));
      now += 120_000;
      window.dispatchEvent(new Event("pagehide"));
      await vi.waitFor(() =>
        expect(posts.at(-1)).toEqual({
          event: "session_ended",
          properties: { surface: "web", duration_bucket: "5_to_30m" },
        }),
      );
    } finally {
      await Effect.runPromise(mounted.dispose);
      vi.useRealTimers();
    }
  });

  it("stops session reporting after a disabled receipt", async () => {
    startup.autoReady = false;
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(new Date("2026-01-02T12:00:00Z"));
    let hidden = false;
    let now = 0;
    vi.spyOn(performance, "now").mockImplementation(() => now);
    vi.spyOn(document, "hidden", "get").mockImplementation(() => hidden);
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      const body = (await new Request(input, init).json()) as { event: string };
      return Response.json({ status: body.event === "screen_viewed" ? "disabled" : "queued" }, { status: 202 });
    });
    const startReporter = vi.spyOn(telemetry, "startRuntimeTelemetry");
    const owner = makeTestAppRuntime();
    const runtime: OwnedAppRuntime = {
      ...testAppRuntime(() => {}),
      disposeEffect: owner.disposeEffect,
      runCommand: (program, options) =>
        options.operation === "report app opens"
          ? owner.runCommand(program, options)
          : testAppRuntime(() => {}).runCommand(program, options),
    };
    const mounted = mountApplication(createAppTarget(), runtime);
    try {
      const reporter = startReporter.mock.results[0]!.value;
      const quiet = vi.fn();
      reporter.onQuietChange(quiet);
      await vi.waitFor(() => expect(quiet).toHaveBeenLastCalledWith(false, "enabled"));
      const reportVisit = vi.spyOn(reporter, "reportVisit");
      now = 120_000;
      window.dispatchEvent(new Event("pagehide"));
      await vi.waitFor(() => expect(reportVisit).toHaveBeenCalledOnce());
      window.dispatchEvent(new Event("pageshow"));
      now = 240_000;
      hidden = true;
      document.dispatchEvent(new Event("visibilitychange"));
      reporter.reportScreen("settings");
      await vi.waitFor(() => expect(quiet).toHaveBeenLastCalledWith(true, "disabled"));
      reportVisit.mockClear();
      window.dispatchEvent(new Event("pagehide"));
      hidden = false;
      window.dispatchEvent(new Event("pageshow"));
      now += 120_000;
      window.dispatchEvent(new Event("pagehide"));
      expect(reportVisit).not.toHaveBeenCalled();
    } finally {
      await Effect.runPromise(mounted.dispose);
      vi.useRealTimers();
    }
  });

  it("reports a non-interruption root finalizer defect", async () => {
    const target = createAppTarget();
    const reportFailure = vi.fn();
    const mounted = mountApplication(
      target,
      testAppRuntime(() => {
        throw new Error("finalizer failed");
      }),
      reportFailure,
    );
    await waitFor(() => expect(target.childElementCount).toBeGreaterThan(0));

    await Effect.runPromiseExit(mounted.dispose);

    await waitFor(() => expect(reportFailure).toHaveBeenCalledOnce());
    expect(Cause.hasDies(reportFailure.mock.calls[0]?.[0])).toBe(true);
    expect(target.querySelector('[role="alert"]')?.textContent).toContain("Kenn Forge could not start");
  });

  it("does not scan the filesystem on navigation without registered projects", async () => {
    localStorage.setItem("kenn-forge:first-run-onboarding", "complete");
    startup.emptyConfiguredRepos = true;
    const listFilesystemRepositories = vi.fn(async () => ({
      repositories: [],
      home_dir: "/home/user",
      searched_dirs: [],
    }));
    const runtime = makeTestAppRuntime(makeGeneratedClient({ SystemService: { listFilesystemRepositories } }));
    const { default: App } = await import("./App.svelte");
    const { replaceUrl } = await import("./lib/stores/router.svelte.ts");
    replaceUrl("/workspaces");
    try {
      render(App, { target: createAppTarget(), props: { runtime } });
      for (const path of ["/workspaces", "/settings", "/workspaces"]) {
        replaceUrl(path);
        await new Promise((resolve) => setTimeout(resolve, 20));
      }
      expect(listFilesystemRepositories).not.toHaveBeenCalled();
    } finally {
      cleanup();
      await Effect.runPromise(runtime.disposeEffect);
    }
  });
});
