import { describe, expect, it, beforeEach, afterEach, vi } from "vite-plus/test";
import {
  navigate,
  replaceUrl,
  getRoute,
  getCommentNavigation,
  getDetailTab,
  isDiffView,
  getSelectedPRFromRoute,
  getPage,
  isMobilePage,
  getLastActivityRoute,
  getLastWorkspaceRoute,
  forgetWorkspaceRoute,
  buildMobileWorkspaceRoute,
  buildMobileWorkspaceItemRoute,
  getURLChangeCount,
} from "./router.svelte.js";
import { repositoryIdKey, repositoryUUIDKey } from "../api/repository-key.js";
import {
  buildFocusIssueRoute,
  buildFocusPullRequestFilesRoute,
  buildFocusPullRequestRoute,
  buildMergeQueuePullRoute,
} from "../routes.js";

const prRoute = "/pulls/github/acme/widgets/42";
const prFilesRoute = "/pulls/github/acme/widgets/42/files";
const focusPrRoute = "/focus/pulls/github/acme/widgets/42";
const focusPrFilesRoute = "/focus/pulls/github/acme/widgets/42/files";
const prRef = {
  provider: "github",
  platformHost: "github.com",
  owner: "acme",
  name: "widgets",
  repoPath: "acme/widgets",
  number: 42,
};

describe("router /pulls files route", () => {
  beforeEach(() => {
    navigate("/pulls");
  });

  it("parses provider pull files route as list view with files tab", () => {
    navigate(prFilesRoute);
    expect(getRoute()).toEqual({
      page: "pulls",
      view: "list",
      selected: prRef,
      tab: "files",
    });
  });

  it("getDetailTab returns files for files route", () => {
    navigate(prFilesRoute);
    expect(getDetailTab()).toBe("files");
  });

  it("getDetailTab returns conversation for non-files PR route", () => {
    navigate(prRoute);
    expect(getDetailTab()).toBe("conversation");
  });

  it("isDiffView returns true for files route", () => {
    navigate(prFilesRoute);
    expect(isDiffView()).toBe(true);
  });

  it("isDiffView returns false for conversation route", () => {
    navigate(prRoute);
    expect(isDiffView()).toBe(false);
  });

  it("getSelectedPRFromRoute returns PR for files route", () => {
    navigate(prFilesRoute);
    expect(getSelectedPRFromRoute()).toEqual(prRef);
  });

  it("getSelectedPRFromRoute returns PR for conversation route", () => {
    navigate(prRoute);
    expect(getSelectedPRFromRoute()).toEqual(prRef);
  });

  it("getSelectedPRFromRoute returns null for pull list without selection", () => {
    navigate("/pulls");
    expect(getSelectedPRFromRoute()).toBeNull();
  });

  it("parses focus provider pull files route as focused PR with files tab", () => {
    navigate(focusPrFilesRoute);
    expect(getRoute()).toEqual({
      page: "focus",
      itemType: "pr",
      ...prRef,
      tab: "files",
    });
  });

  it("parses hosted focus provider pull files route as focused PR with files tab", () => {
    navigate("/focus/host/ghe.example.com/pulls/github/acme/widgets/42/files");
    expect(getRoute()).toEqual({
      page: "focus",
      itemType: "pr",
      provider: "github",
      platformHost: "ghe.example.com",
      owner: "acme",
      name: "widgets",
      repoPath: "acme/widgets",
      number: 42,
      tab: "files",
    });
  });

  it("focus PR files route participates in detail-tab helpers", () => {
    navigate(focusPrFilesRoute);
    expect(getDetailTab()).toBe("files");
    expect(isDiffView()).toBe(true);
  });

  it("focus PR conversation route remains the conversation tab", () => {
    navigate(focusPrRoute);
    expect(getDetailTab()).toBe("conversation");
    expect(isDiffView()).toBe(false);
  });

  it("getPage returns pulls for files route", () => {
    navigate(prFilesRoute);
    expect(getPage()).toBe("pulls");
  });
});

describe("router basic routes", () => {
  it("parses local and Fleet mobile workspace routes", () => {
    navigate("/m/workspaces");
    expect(getRoute()).toEqual({ page: "mobile-workspaces" });

    navigate("/m/workspaces/local/ws-1");
    expect(getRoute()).toEqual({
      page: "mobile-workspace-terminal",
      workspaceId: "ws-1",
    });

    navigate("/m/workspaces/fleet/laptop/ws-2/item");
    expect(getRoute()).toEqual({
      page: "mobile-workspace-item",
      workspaceId: "ws-2",
      hostKey: "laptop",
    });

    navigate("/m/workspaces/fleet/laptop/ws-2/item/files");
    expect(getRoute()).toEqual({
      page: "mobile-workspace-item",
      workspaceId: "ws-2",
      hostKey: "laptop",
      tab: "files",
    });

    navigate("/m/workspaces/local/itemized-workspace");
    expect(getRoute()).toEqual({
      page: "mobile-workspace-terminal",
      workspaceId: "itemized-workspace",
    });

    navigate("/m/workspaces/fleet/itemized-host/ws-3");
    expect(getRoute()).toEqual({
      page: "mobile-workspace-terminal",
      workspaceId: "ws-3",
      hostKey: "itemized-host",
    });
  });

  it("parses the merge queues route and a pull request opened beside it", () => {
    navigate("/queues");
    expect(getRoute()).toEqual({ page: "queues" });

    const ref = buildMergeQueuePullRoute({
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "widgets",
      repoPath: "acme/widgets",
      number: 11,
    });
    navigate(ref);
    expect(getRoute()).toMatchObject({ page: "queues", selected: { repoPath: "acme/widgets", number: 11 } });
    expect(getRoute()).not.toHaveProperty("tab");

    navigate("/host/ghe.example.com/queues/github/acme/widgets/12/files");
    expect(getRoute()).toMatchObject({
      page: "queues",
      tab: "files",
      selected: { platformHost: "ghe.example.com", repoPath: "acme/widgets", number: 12 },
    });

    navigate("/queues/github/acme");
    expect(getRoute()).toEqual({ page: "queues" });
  });

  it("parses phone worklist routes", () => {
    navigate("/m/worklists");
    expect(getRoute()).toEqual({ page: "mobile-worklists", worklistId: null });
    expect(isMobilePage(getPage())).toBe(true);

    navigate("/m/worklists/5");
    expect(getRoute()).toEqual({ page: "mobile-worklists", worklistId: 5 });

    navigate("/m/worklists/0");
    expect(getRoute().page).not.toBe("mobile-worklists");
  });

  it("keeps a focus item's verified repository identity through its route", () => {
    const ref = { provider: "github", owner: "acme", name: "widgets", repoPath: "acme/widgets", number: 42 };

    navigate(buildFocusPullRequestFilesRoute({ ...ref, repositoryKey: repositoryIdKey(3003) }));
    expect(getRoute()).toMatchObject({
      page: "focus",
      itemType: "pr",
      tab: "files",
      repositoryKey: repositoryIdKey(3003),
    });

    navigate(buildFocusIssueRoute({ ...ref, number: 7, repositoryKey: repositoryUUIDKey("{repo-uuid}") }));
    expect(getRoute()).toMatchObject({
      page: "focus",
      itemType: "issue",
      repositoryKey: repositoryUUIDKey("{repo-uuid}"),
    });

    navigate(buildFocusPullRequestRoute(ref));
    expect(window.location.search).toBe("");
    expect(getRoute()).not.toHaveProperty("repositoryKey");
  });

  it("builds escaped local and Fleet mobile workspace routes", () => {
    expect(buildMobileWorkspaceRoute("ws/one")).toBe("/m/workspaces/local/ws%2Fone");
    expect(buildMobileWorkspaceRoute("ws two", "dev/laptop")).toBe("/m/workspaces/fleet/dev%2Flaptop/ws%20two");
    expect(buildMobileWorkspaceItemRoute("ws two", "dev/laptop", "files")).toBe(
      "/m/workspaces/fleet/dev%2Flaptop/ws%20two/item/files",
    );
  });

  it("parses /design-system", () => {
    navigate("/design-system");
    expect(getRoute()).toEqual({ page: "design-system" });
    expect(getPage()).toBe("design-system");
  });

  it("parses and navigates to the top-level Actions workspace", () => {
    navigate("/actions");

    expect(getRoute()).toEqual({ page: "actions" });
    expect(getPage()).toBe("actions");
    expect(window.location.pathname + window.location.search).toBe("/actions");
  });

  it("parses /pulls as list view", () => {
    navigate("/pulls");
    expect(getRoute()).toEqual({ page: "pulls", view: "list" });
  });

  it("parses provider pull routes with escaped nested repo paths", () => {
    navigate("/host/gitlab.example.com%3A8443/pulls/gitlab/Group%2FSubGroup%2FSubGroup%202/My_Project.v2/12");

    expect(getRoute()).toEqual({
      page: "pulls",
      view: "list",
      selected: {
        owner: "Group/SubGroup/SubGroup 2",
        name: "My_Project.v2",
        provider: "gitlab",
        platformHost: "gitlab.example.com:8443",
        repoPath: "Group/SubGroup/SubGroup 2/My_Project.v2",
        number: 12,
      },
    });
  });

  it.each(["pulls", "issues"])("resolves the Bitbucket Cloud host on %s and focus routes", (page) => {
    const path = `/${page}/bitbucket/acme/widgets/42`;
    navigate(path);
    expect(getRoute()).toMatchObject({ page, selected: { platformHost: "bitbucket.org" } });

    navigate(`/focus${path}`);
    expect(getRoute()).toMatchObject({ page: "focus", platformHost: "bitbucket.org" });
  });

  it("resolves the Bitbucket Cloud host in the repository browser", () => {
    navigate("/repo/browser?provider=bitbucket&repo_path=acme%2Fwidgets");
    expect(getRoute()).toMatchObject({ page: "repo-browser", platformHost: "bitbucket.org" });
  });

  it("uses public Forgejo and Gitea hosts for provider pull routes", () => {
    navigate("/pulls/forgejo/forgejo/forgejo/12/files");
    expect(getRoute()).toEqual({
      page: "pulls",
      view: "list",
      selected: {
        owner: "forgejo",
        name: "forgejo",
        provider: "forgejo",
        platformHost: "codeberg.org",
        repoPath: "forgejo/forgejo",
        number: 12,
      },
      tab: "files",
    });

    navigate("/pulls/gitea/gitea/tea/3");
    expect(getRoute()).toEqual({
      page: "pulls",
      view: "list",
      selected: {
        owner: "gitea",
        name: "tea",
        provider: "gitea",
        platformHost: "gitea.com",
        repoPath: "gitea/tea",
        number: 3,
      },
    });
  });

  it("parses provider pull files routes with escaped nested repo paths", () => {
    navigate("/host/gitlab.example.com%3A8443/pulls/gitlab/Group%2FSubGroup%2FSubGroup%202/My_Project.v2/12/files");

    expect(getRoute()).toEqual({
      page: "pulls",
      view: "list",
      selected: {
        owner: "Group/SubGroup/SubGroup 2",
        name: "My_Project.v2",
        provider: "gitlab",
        platformHost: "gitlab.example.com:8443",
        repoPath: "Group/SubGroup/SubGroup 2/My_Project.v2",
        number: 12,
      },
      tab: "files",
    });
  });

  it("parses / as activity", () => {
    navigate("/");
    expect(getRoute()).toEqual({ page: "activity" });
  });

  it("parses /repos", () => {
    navigate("/repos");
    expect(getRoute()).toEqual({ page: "repos" });
  });

  it("parses /repos/", () => {
    navigate("/repos/");
    expect(getRoute()).toEqual({ page: "repos" });
  });

  it("parses repo browser routes with selected ref, path, and view mode", () => {
    navigate(
      "/repo/browser?provider=gitlab&platform_host=gitlab.example.com&repo_path=Group%2FSub%20Team%2FProject&ref_type=branch&ref_name=feature%2Frepo-browser&ref_sha=abc123&path=docs%2FREADME.md&mode=preview",
    );

    expect(getRoute()).toEqual({
      page: "repo-browser",
      provider: "gitlab",
      platformHost: "gitlab.example.com",
      repoPath: "Group/Sub Team/Project",
      owner: "Group/Sub Team",
      name: "Project",
      refType: "branch",
      refName: "feature/repo-browser",
      refSHA: "abc123",
      path: "docs/README.md",
      mode: "preview",
    });
    expect(getPage()).toBe("repo-browser");
  });

  it("parses repo browser routes without letting URL fragments corrupt query params", () => {
    navigate("/repo/browser?provider=github&repo_path=acme%2Fwidgets&path=docs%2Fguide.md&mode=preview#api-reference");

    expect(getRoute()).toEqual({
      page: "repo-browser",
      provider: "github",
      platformHost: "github.com",
      repoPath: "acme/widgets",
      owner: "acme",
      name: "widgets",
      path: "docs/guide.md",
      mode: "preview",
      anchor: "api-reference",
    });
  });
  it("parses /docs route state", () => {
    navigate("/docs?folder=notes&doc=Daily%2Ftoday.md");
    expect(getRoute()).toEqual({
      page: "docs",
      folder: "notes",
      doc: "Daily/today.md",
    });
    expect(getPage()).toBe("docs");
  });
  it("parses provider issue routes with special characters in repo paths", () => {
    navigate("/host/gitlab.example.test%3A8443/issues/gitlab/Team%20One%2FSub%20Team/project%2B%231/7");

    expect(getRoute()).toEqual({
      page: "issues",
      selected: {
        owner: "Team One/Sub Team",
        name: "project+#1",
        provider: "gitlab",
        platformHost: "gitlab.example.test:8443",
        repoPath: "Team One/Sub Team/project+#1",
        number: 7,
      },
    });
  });

  it("parses focus provider pull and issue routes", () => {
    navigate("/focus/pulls/github/acme/widgets/42");
    expect(getRoute()).toEqual({
      page: "focus",
      itemType: "pr",
      ...prRef,
    });

    navigate("/focus/host/ghe.example.com/issues/github/acme/widgets/7");
    expect(getRoute()).toEqual({
      page: "focus",
      itemType: "issue",
      provider: "github",
      platformHost: "ghe.example.com",
      owner: "acme",
      name: "widgets",
      repoPath: "acme/widgets",
      number: 7,
    });
  });

  it("treats legacy /workspaces/panel routes as workspaces page", () => {
    navigate("/workspaces/panel/github.com/acme/widgets/42");
    expect(getRoute()).toEqual({ page: "workspaces" });
    expect(getPage()).toBe("workspaces");
  });
});

describe("project intake routes", () => {
  it("parses /project-intake with an optional host", () => {
    navigate("/project-intake");
    expect(getRoute()).toEqual({ page: "project-intake" });

    navigate("/project-intake?host=epyc");
    expect(getRoute()).toEqual({
      page: "project-intake",
      hostKey: "epyc",
    });
  });
});

describe("router last activity route", () => {
  beforeEach(() => {
    navigate("/");
  });

  it("captures the Activity URL when leaving for another page", () => {
    navigate("/?selected=pr:1&provider=github&repo_path=acme%2Fwidgets");
    navigate("/pulls");
    expect(getLastActivityRoute()).toBe("/?selected=pr:1&provider=github&repo_path=acme%2Fwidgets");
  });

  it("captures the Activity URL on a non-tab exit such as the settings route", () => {
    navigate("/?selected=issue:10&provider=github&repo_path=acme%2Fwidgets");
    navigate("/settings");
    expect(getLastActivityRoute()).toBe("/?selected=issue:10&provider=github&repo_path=acme%2Fwidgets");
  });

  it("does not overwrite the cached route while navigating between non-Activity pages", () => {
    navigate("/?range=30d");
    navigate("/pulls");
    navigate("/issues");
    navigate("/settings");
    expect(getLastActivityRoute()).toBe("/?range=30d");
  });

  it("captures filter-only query changes written without a route update", () => {
    // Activity feed filters call history.replaceState directly, which does
    // not update the reactive route. Capturing at navigate() time reads the
    // live location, so those changes are still preserved on exit.
    history.replaceState(null, "", "/?range=90d&view=threaded");
    navigate("/pulls");
    expect(getLastActivityRoute()).toBe("/?range=90d&view=threaded");
  });

  it("captures direct Activity filter writes before leaving via Back/Forward", () => {
    navigate("/?range=7d");
    history.replaceState(null, "", "/?range=90d&view=threaded");
    history.replaceState(null, "", "/pulls");
    window.dispatchEvent(new Event("popstate"));
    expect(getPage()).toBe("pulls");
    expect(getLastActivityRoute()).toBe("/?range=90d&view=threaded");
  });

  it("refreshes the cache when a drawer selection is written via replaceUrl", () => {
    replaceUrl("/?selected=pr:2&provider=github&repo_path=acme%2Fwidgets");
    expect(getLastActivityRoute()).toBe("/?selected=pr:2&provider=github&repo_path=acme%2Fwidgets");
  });

  it("captures the Activity URL when browser Back/Forward lands on Activity", () => {
    navigate("/pulls");
    // Simulate the browser restoring an Activity history entry: the URL
    // changes underneath the app and a popstate fires without navigate().
    history.replaceState(null, "", "/?selected=pr:7&provider=github&repo_path=acme%2Fwidgets");
    window.dispatchEvent(new Event("popstate"));
    expect(getLastActivityRoute()).toBe("/?selected=pr:7&provider=github&repo_path=acme%2Fwidgets");
  });

  it("preserves a drawer change made before leaving Activity via Back/Forward", () => {
    // Reviewer scenario: change the drawer selection on Activity, then use
    // Back to leave without navigate(). The cache must hold the latest
    // Activity selection, not a stale one.
    replaceUrl("/?selected=pr:2&provider=github&repo_path=acme%2Fwidgets");
    history.replaceState(null, "", "/pulls");
    window.dispatchEvent(new Event("popstate"));
    expect(getPage()).toBe("pulls");
    expect(getLastActivityRoute()).toBe("/?selected=pr:2&provider=github&repo_path=acme%2Fwidgets");
  });

  it("omits cleared mobile search from the remembered Activity route while keeping selection and filters", async () => {
    const { createActivityStore } = await import("./activity.svelte.js");
    navigate("/?search=old&range=30d&selected=pr:1&provider=github&repo_path=acme%2Fwidgets");
    const store = createActivityStore({ runtime: {} as never });
    store.initializeFromMount();
    expect(store.getActivitySearch()).toBe("old");

    navigate("/m");
    store.setActivitySearch(undefined);
    navigate("/m/pulls");
    navigate("/pulls");
    const remembered = new URL(getLastActivityRoute(), "https://example.invalid");
    expect(remembered.searchParams.has("search")).toBe(false);
    expect(remembered.searchParams.get("range")).toBe("30d");
    expect(remembered.searchParams.get("selected")).toBe("pr:1");

    navigate(getLastActivityRoute());
    store.initializeFromMount();
    expect(store.getActivitySearch()).toBeUndefined();
  });
});

describe("workspace route memory", () => {
  beforeEach(() => {
    navigate("/workspaces");
  });

  it("remembers a local terminal route left via navigate()", () => {
    navigate("/terminal/ws-1");
    navigate("/pulls");
    expect(getLastWorkspaceRoute()).toBe("/terminal/ws-1");
  });

  it("remembers a fleet terminal route", () => {
    navigate("/terminal/fleet/build-host/ws-9");
    navigate("/pulls");
    expect(getLastWorkspaceRoute()).toBe("/terminal/fleet/build-host/ws-9");
  });

  it("remembers the bare list when the user left from /workspaces", () => {
    navigate("/terminal/ws-1");
    navigate("/workspaces");
    navigate("/pulls");
    expect(getLastWorkspaceRoute()).toBe("/workspaces");
  });

  it("captures direct replaceState writes before leaving via Back/Forward", () => {
    navigate("/terminal/ws-1");
    history.replaceState(null, "", "/terminal/ws-2");
    history.replaceState(null, "", "/pulls");
    window.dispatchEvent(new Event("popstate"));
    expect(getPage()).toBe("pulls");
    expect(getLastWorkspaceRoute()).toBe("/terminal/ws-2");
  });

  it("captures the workspace URL when Back/Forward lands on a terminal route", () => {
    navigate("/pulls");
    history.replaceState(null, "", "/terminal/ws-3");
    window.dispatchEvent(new Event("popstate"));
    expect(getLastWorkspaceRoute()).toBe("/terminal/ws-3");
  });

  it("remembers a terminal route entered via navigate() and left via Back", () => {
    navigate("/pulls");
    navigate("/terminal/ws-back-1");
    // Browser Back skips navigate(): popstate lands on the previous route
    // and only remembers the route it lands on, so the terminal visit must
    // already be in route memory from the navigate() that entered it.
    history.replaceState(null, "", "/pulls");
    window.dispatchEvent(new Event("popstate"));
    expect(getPage()).toBe("pulls");
    expect(getLastWorkspaceRoute()).toBe("/terminal/ws-back-1");
  });

  it("forgets a deleted workspace's terminal route", () => {
    navigate("/terminal/ws-del-1");
    navigate("/pulls");
    forgetWorkspaceRoute("ws-del-1");
    expect(getLastWorkspaceRoute()).toBe("/workspaces");
  });

  it("requires a matching host key to forget a fleet terminal route", () => {
    navigate("/terminal/fleet/build-host/ws-del-2");
    navigate("/pulls");
    forgetWorkspaceRoute("ws-del-2"); // local identity: a different workspace
    expect(getLastWorkspaceRoute()).toBe("/terminal/fleet/build-host/ws-del-2");
    forgetWorkspaceRoute("ws-del-2", "build-host");
    expect(getLastWorkspaceRoute()).toBe("/workspaces");
  });

  it("never re-remembers a forgotten route", () => {
    // Deleting from the terminal page: forget fires first, then the app
    // navigates to /workspaces, which re-captures the dying URL and must
    // refuse it.
    navigate("/terminal/ws-del-3");
    forgetWorkspaceRoute("ws-del-3");
    navigate("/workspaces");
    expect(getLastWorkspaceRoute()).toBe("/workspaces");
    // Other workspaces are still remembered normally afterwards.
    navigate("/terminal/ws-del-4");
    navigate("/pulls");
    expect(getLastWorkspaceRoute()).toBe("/terminal/ws-del-4");
  });
});

describe("Activity preferences after Settings", () => {
  afterEach(() => {
    navigate("/");
    history.replaceState(null, "", "/");
  });

  it.each(["0", "1"])("restores the queued merge choice %s on return", (choice) => {
    navigate(`/?hide_merge_queued=${choice}`);
    navigate("/settings");
    navigate("/");
    expect(new URLSearchParams(window.location.search).get("hide_merge_queued")).toBe(choice);
  });

  it.each(["0", "1"])("restores the time window, view, and hide-closed choice %s on return", (hideClosed) => {
    navigate(`/?range=90d&view=threaded&hide_closed=${hideClosed}`);
    navigate("/settings");
    navigate("/");
    const restored = new URLSearchParams(window.location.search);
    expect(restored.get("range")).toBe("90d");
    expect(restored.get("view")).toBe("threaded");
    expect(restored.get("hide_closed")).toBe(hideClosed);
  });
});

describe("router /worklists routes", () => {
  afterEach(() => {
    navigate("/");
  });

  it("parses the bare page as no list chosen yet", () => {
    navigate("/worklists");
    expect(getRoute()).toEqual({ page: "worklists", worklistId: null });
  });

  it("parses a list id with the selected item from the query", () => {
    navigate(
      "/worklists/7?selected=pr%3A42&provider=gitlab&platform_host=gitlab.example.com&repo_path=acme%2Fplatform%2Fwidgets&selected_tab=files",
    );
    expect(getRoute()).toEqual({
      page: "worklists",
      worklistId: 7,
      selected: {
        itemType: "pr",
        provider: "gitlab",
        platformHost: "gitlab.example.com",
        repoPath: "acme/platform/widgets",
        owner: "acme/platform",
        name: "widgets",
        number: 42,
        detailTab: "files",
      },
    });
  });

  it("ignores an incomplete selection and keeps the list", () => {
    navigate("/worklists/7?selected=issue%3A9&provider=github");
    expect(getRoute()).toEqual({ page: "worklists", worklistId: 7 });
  });

  it("parses a worklist link as an import carrying its fragment", () => {
    navigate("/worklists/import#v1.ZY9Ba8Mw-_x");
    expect(getRoute()).toEqual({ page: "worklists", worklistId: null, importFragment: "v1.ZY9Ba8Mw-_x" });
    navigate("/worklists/import");
    expect(getRoute()).toEqual({ page: "worklists", worklistId: null, importFragment: "" });
  });

  it("treats a malformed id as no list chosen", () => {
    navigate("/worklists/0");
    expect(getRoute()).toEqual({ page: "worklists", worklistId: null });
    navigate("/worklists/abc");
    expect(getRoute()).toEqual({ page: "worklists", worklistId: null });
  });
});

describe("comment navigation", () => {
  it.each([
    ["/pulls/gh/acme/widgets/42", "pull"],
    ["/issues/gh/acme/widgets/42", "issue"],
    ["/focus/pulls/gh/acme/widgets/42", "pull"],
    ["/focus/issues/gh/acme/widgets/42", "issue"],
  ] as const)("recognizes GitHub comment targets through %s", (path, itemType) => {
    navigate(`${path}#issuecomment-123`);
    expect(getCommentNavigation({ ...prRef, itemType })?.commentAnchor).toBe("issuecomment-123");
  });

  it("preserves targets for selected items and creates a request for every navigation", () => {
    const item = { ...prRef, itemType: "pull" as const };
    const path = "/host/github.com/pulls/github/acme/widgets/42#issuecomment-123";
    navigate(path);
    const first = getCommentNavigation(item);
    expect(first?.commentAnchor).toBe("issuecomment-123");
    navigate(path);
    expect(getCommentNavigation(item)).not.toBe(first);
    expect(getCommentNavigation({ ...item, number: 43 })).toBeNull();
    expect(getCommentNavigation({ ...item, platformHost: "code.example" })).toBeNull();
    expect(getCommentNavigation({ ...item, itemType: "issue" })).toBeNull();
    navigate("/host/github.com/pulls/github/acme/widgets/42/files#issuecomment-123");
    expect(getCommentNavigation(item)).toBeNull();
    navigate("/pulls#issuecomment-123");
    expect(getCommentNavigation(item)).toBeNull();
  });

  it("matches mixed-case repository routes and preserves comment anchors on untyped item lookups", () => {
    navigate("/pulls/github/Acme/Widgets/42#discussion_r55");
    expect(getCommentNavigation({ ...prRef, itemType: "pull" })?.commentAnchor).toBe("discussion_r55");

    navigate("/issues/github/acme/widgets/42?type=unknown#issuecomment-123");
    expect(getRoute()).toMatchObject({
      page: "item-lookup",
      number: 42,
      commentAnchor: "issuecomment-123",
    });
  });
});

describe("router URL change count", () => {
  it.each([
    ["navigate", () => navigate("/settings")],
    ["replaceUrl", () => replaceUrl("/?selected=pr:1")],
    ["a direct history.replaceState", () => window.history.replaceState(null, "", "/?range=7d")],
    ["browser back or forward", () => window.dispatchEvent(new PopStateEvent("popstate"))],
  ])("advances on a URL change made by %s", (_label, change) => {
    const before = getURLChangeCount();
    change();
    expect(getURLChangeCount()).toBeGreaterThan(before);
  });

  it("does not advance when history.replaceState leaves the URL unchanged", () => {
    navigate("/?range=7d");
    const before = getURLChangeCount();
    window.history.replaceState(null, "", "/?range=7d");
    expect(getURLChangeCount()).toBe(before);
  });
});
