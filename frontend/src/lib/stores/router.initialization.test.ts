import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

const issueRoute = "/host/ghe.example.com/issues/github/acme/widget/7";
// Each imported router wraps history.replaceState; restore it so a router from
// an earlier test cannot record routes during a later one.
const originalReplaceState = window.history.replaceState;

async function importRouterAt(path: string) {
  vi.resetModules();
  window.history.replaceState(null, "", path);
  return import("./router.svelte.js");
}

describe("router initialization", () => {
  beforeEach(() => {
    window.sessionStorage.clear();
  });

  afterEach(() => {
    window.history.replaceState = originalReplaceState;
    delete window.__BASE_PATH__;
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
    window.sessionStorage.clear();
    window.history.replaceState(null, "", "/");
    vi.resetModules();
  });

  it("opens Workspaces for the native tablet desktop launch URL", async () => {
    window.__BASE_PATH__ = "/forge/";
    // mobile/connection.test.ts pins launchURL to this tablet desktop route.
    const router = await importRouterAt("/forge/workspaces?desktop=1");
    expect(router.getRoute()).toEqual({ page: "workspaces" });
  });

  it("restores a native workspace URL when Android Back reports the HTML document's initial URL", async () => {
    vi.stubGlobal("ReactNativeWebView", { postMessage: vi.fn() });
    window.__BASE_PATH__ = "/forge/";
    const router = await importRouterAt("/forge/workspaces?desktop=1");
    router.navigate("/terminal/workspace-a", { origin: "workspaces" });
    const workspaceState = history.state;
    router.navigate("/");

    // loadDataWithBaseURL preserves entry state but returns its original URL.
    originalReplaceState.call(history, workspaceState, "", "/forge/workspaces?desktop=1");
    window.dispatchEvent(new PopStateEvent("popstate", { state: workspaceState }));

    expect(router.getRoute()).toEqual({ page: "terminal", workspaceId: "workspace-a" });
    expect(window.location.pathname).toBe("/forge/terminal/workspace-a");
    expect(history.state.origin).toBe("workspaces");
  });

  it("withBasePath prefixes hrefs when mounted under a base path", async () => {
    window.__BASE_PATH__ = "/kenn-forge/";
    const { withBasePath } = await importRouterAt("/kenn-forge/docs");
    expect(withBasePath("/docs?folder=notes&doc=README.md")).toBe("/kenn-forge/docs?folder=notes&doc=README.md");
  });

  it("withBasePath is a no-op at the root base path", async () => {
    window.__BASE_PATH__ = "/";
    const { withBasePath } = await importRouterAt("/docs");
    expect(withBasePath("/docs?folder=notes")).toBe("/docs?folder=notes");
  });

  it("preserves provider issue route state on initial load", async () => {
    const { getRoute } = await importRouterAt(issueRoute);

    expect(getRoute()).toEqual({
      page: "issues",
      selected: {
        provider: "github",
        owner: "acme",
        name: "widget",
        repoPath: "acme/widget",
        number: 7,
        platformHost: "ghe.example.com",
      },
    });
  });

  it("defaults the last workspace route to /workspaces on initial load", async () => {
    const { getLastWorkspaceRoute } = await importRouterAt("/");

    expect(getLastWorkspaceRoute()).toBe("/workspaces");
  });

  it("seeds the last workspace route from an initial load on a terminal route", async () => {
    const { getLastWorkspaceRoute } = await importRouterAt("/terminal/ws-seed");

    expect(getLastWorkspaceRoute()).toBe("/terminal/ws-seed");
  });

  it("restores the last Activity route after reloading on Workspaces", async () => {
    const activityRoute = "/?item_types=pr&event_types=comment,review,force_push";
    const router = await importRouterAt(activityRoute);
    router.navigate("/workspaces");

    const reloadedRouter = await importRouterAt("/workspaces");

    expect(reloadedRouter.getLastActivityRoute()).toBe(activityRoute);
  });

  it.each(["0", "1"])("restores the queued merge choice %s after loading a partial Activity URL", async (choice) => {
    window.sessionStorage.setItem("kenn-forge:last-activity-route", `/?hide_merge_queued=${choice}`);
    await importRouterAt("/?view=flat");
    expect(new URLSearchParams(window.location.search).get("hide_merge_queued")).toBe(choice);
  });

  it("opens an Activity link without the last visit's Starred filter or label exclusions", async () => {
    window.sessionStorage.setItem("kenn-forge:last-activity-route", "/?starred=1&exclude_labels=docs");

    await importRouterAt("/?labels=docs&labels=bug");

    expect([...new URLSearchParams(window.location.search)]).toEqual([
      ["labels", "docs"],
      ["labels", "bug"],
    ]);
  });

  it("restores stored Activity filters when a base-path URL only sets the view", async () => {
    window.__BASE_PATH__ = "/kenn-forge/";
    window.sessionStorage.setItem(
      "kenn-forge:last-activity-route",
      "/?view=flat&item_types=pr&event_types=comment,review,force_push&notif=0&hide_branch=1&author=Alice%20Smith",
    );

    const router = await importRouterAt("/kenn-forge/?view=threaded");
    const restoredURL = new URL(window.location.href);

    expect(restoredURL.pathname).toBe("/kenn-forge/");
    expect(restoredURL.searchParams.get("view")).toBe("threaded");
    expect(restoredURL.searchParams.get("item_types")).toBe("pr");
    expect(restoredURL.searchParams.get("event_types")).toBe("comment,review,force_push");
    expect(restoredURL.searchParams.get("notif")).toBe("0");
    expect(restoredURL.searchParams.get("hide_branch")).toBe("1");
    expect(restoredURL.searchParams.get("author")).toBe("Alice Smith");
    expect(new URL(router.getLastActivityRoute(), "https://example.com").searchParams.get("view")).toBe("threaded");
  });

  it("treats the base path without a trailing slash as the app root", async () => {
    window.__BASE_PATH__ = "/kenn-forge/";
    const router = await importRouterAt("/kenn-forge?view=threaded&notif=0");

    expect(router.getRoute()).toEqual({ page: "activity" });
    expect(router.getLastActivityRoute()).toBe("/?view=threaded&notif=0");
  });

  it("restores stored Activity filters when a bare base-path URL only sets the view", async () => {
    window.__BASE_PATH__ = "/kenn-forge/";
    window.sessionStorage.setItem("kenn-forge:last-activity-route", "/?item_types=pr&notif=0");

    await importRouterAt("/kenn-forge?view=threaded");
    const restoredURL = new URL(window.location.href);

    expect(restoredURL.searchParams.get("view")).toBe("threaded");
    expect(restoredURL.searchParams.get("item_types")).toBe("pr");
    expect(restoredURL.searchParams.get("notif")).toBe("0");
  });

  it("restores stored Activity filters when SPA navigation enters from Settings", async () => {
    window.__BASE_PATH__ = "/kenn-forge/";
    window.sessionStorage.setItem(
      "kenn-forge:last-activity-route",
      "/?item_types=pr&event_types=comment,review,force_push&notif=0&hide_branch=1&author=Alice",
    );
    const router = await importRouterAt("/kenn-forge/settings");

    router.navigate("/?view=threaded&author=Bob");
    const restoredURL = new URL(window.location.href);

    expect(restoredURL.pathname).toBe("/kenn-forge/");
    expect(restoredURL.searchParams.get("view")).toBe("threaded");
    expect(restoredURL.searchParams.get("item_types")).toBe("pr");
    expect(restoredURL.searchParams.get("event_types")).toBe("comment,review,force_push");
    expect(restoredURL.searchParams.get("notif")).toBe("0");
    expect(restoredURL.searchParams.get("hide_branch")).toBe("1");
    expect(restoredURL.searchParams.get("author")).toBe("Bob");
  });

  it("restores a stored legacy Activity filter for migration during store hydration", async () => {
    window.__BASE_PATH__ = "/kenn-forge/";
    window.sessionStorage.setItem("kenn-forge:last-activity-route", "/?types=new_issue,comment,notification&notif=0");
    const router = await importRouterAt("/kenn-forge/settings");

    router.navigate("/?view=threaded");
    const restoredURL = new URL(window.location.href);

    expect(restoredURL.pathname).toBe("/kenn-forge/");
    expect(restoredURL.searchParams.get("view")).toBe("threaded");
    expect(restoredURL.searchParams.get("types")).toBe("new_issue,comment,notification");
    expect(restoredURL.searchParams.get("notif")).toBe("0");
  });

  it("keeps an explicit legacy Activity bookmark ahead of canonical session filters", async () => {
    window.__BASE_PATH__ = "/kenn-forge/";
    window.sessionStorage.setItem("kenn-forge:last-activity-route", "/?item_types=pr&event_types=comment&notif=0");

    await importRouterAt("/kenn-forge/?types=new_issue,review,notification");
    const { createActivityStore } = await import("./activity.svelte.js");
    const store = createActivityStore({ runtime: {} as never });
    store.initializeFromMount();

    expect([...store.getEnabledItemTypes()]).toEqual(["issue"]);
    expect([...store.getEnabledEvents()]).toEqual(["review"]);
    const normalizedURL = new URL(window.location.href);
    expect(normalizedURL.searchParams.has("types")).toBe(false);
    expect(normalizedURL.searchParams.get("item_types")).toBe("issue");
    expect(normalizedURL.searchParams.get("event_types")).toBe("review");
  });

  it("restores stored Activity filters when Back or Forward enters Activity", async () => {
    window.__BASE_PATH__ = "/kenn-forge/";
    window.sessionStorage.setItem(
      "kenn-forge:last-activity-route",
      "/?item_types=pr&event_types=comment,review,force_push",
    );
    await importRouterAt("/kenn-forge/settings");

    window.history.pushState(null, "", "/kenn-forge/?view=threaded");
    window.dispatchEvent(new PopStateEvent("popstate"));
    const restoredURL = new URL(window.location.href);

    expect(restoredURL.searchParams.get("view")).toBe("threaded");
    expect(restoredURL.searchParams.get("item_types")).toBe("pr");
    expect(restoredURL.searchParams.get("event_types")).toBe("comment,review,force_push");
  });

  it.each(["/workspaces", "/unexpected", "//", "///?item_types=pr", "//example.com/?item_types=pr"])(
    "ignores an invalid stored Activity route: %s",
    async (storedRoute) => {
      window.sessionStorage.setItem("kenn-forge:last-activity-route", storedRoute);

      const router = await importRouterAt("/workspaces");

      expect(router.getLastActivityRoute()).toBe("/");
    },
  );

  it("uses the default Activity route when session storage reads are blocked", async () => {
    vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => {
      throw new DOMException("blocked", "SecurityError");
    });

    const router = await importRouterAt("/workspaces");

    expect(router.getLastActivityRoute()).toBe("/");
  });

  it("keeps the in-memory Activity route when session storage writes are blocked", async () => {
    const activityRoute = "/?item_types=pr&event_types=comment,review,force_push";
    const router = await importRouterAt(activityRoute);
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new DOMException("blocked", "SecurityError");
    });

    expect(() => router.navigate("/workspaces")).not.toThrow();
    expect(router.getLastActivityRoute()).toBe(activityRoute);
  });

  it("preserves provider issue route state on popstate", async () => {
    const { getRoute } = await importRouterAt("/issues");

    window.history.pushState(null, "", issueRoute);
    window.dispatchEvent(new PopStateEvent("popstate"));

    expect(getRoute()).toEqual({
      page: "issues",
      selected: {
        provider: "github",
        owner: "acme",
        name: "widget",
        repoPath: "acme/widget",
        number: 7,
        platformHost: "ghe.example.com",
      },
    });
  });
});
