import { Effect } from "effect";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { makeAppRuntime } from "../app/runtime.js";
import { makeGeneratedClient } from "../testing/generated-client.js";

const mocks = vi.hoisted(() => ({
  post: vi.fn(),
  recordOpen: vi.fn(),
  repos: vi.fn(),
  navigate: vi.fn(),
  navigateToURL: vi.fn(),
  showFlash: vi.fn(),
}));

vi.mock("./pageNavigation.js", async (importOriginal) => {
  const actual = await importOriginal<typeof import("./pageNavigation.js")>();
  return { ...actual, navigateToURL: mocks.navigateToURL };
});

vi.mock("../api/runtime.js", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api/runtime.js")>();
  return {
    ...actual,
    client: {
      POST: mocks.post,
    },
  };
});

vi.mock("../stores/router.svelte.js", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../stores/router.svelte.js")>();
  return {
    ...actual,
    navigate: mocks.navigate,
    buildItemRoute: vi.fn((ref) =>
      ref.itemType === "pr"
        ? `/pulls/${ref.provider}/${ref.repoPath}/${ref.number}`
        : `/issues/${ref.provider}/${ref.repoPath}/${ref.number}`,
    ),
  };
});

vi.mock("../stores/flash.svelte.js", () => ({
  showFlash: mocks.showFlash,
}));

async function clickItemRef(
  attributes: Record<string, string>,
  contexts: Array<{ provider: string; platformHost?: string }> = [],
  event: { type: string; init: MouseEventInit } = { type: "click", init: { button: 0 } },
  onNotTracked?: (ref: unknown) => void,
): Promise<{ captured: boolean; href: string; target: string }> {
  const { initItemRefHandler } = await import("./itemRefHandler.js");
  const runtime = makeAppRuntime(
    makeGeneratedClient({
      RepositoriesService: {
        listRepos: mocks.repos,
        recordUntrackedRepoOpen: mocks.recordOpen,
        resolveRepoItem: mocks.post,
        resolveRepoItemOnHost: mocks.post,
      },
    }),
  );
  const cleanup = initItemRefHandler(runtime, undefined, document, () => contexts, onNotTracked);
  const anchor = document.createElement("a");
  anchor.className = "item-ref";
  anchor.href = attributes.href ?? "/issues/github/acme/widgets/12";
  anchor.textContent = "#12";
  for (const [name, value] of Object.entries(attributes)) {
    if (name === "href") continue;
    anchor.setAttribute(name, value);
  }
  document.body.appendChild(anchor);
  await vi.waitFor(() => expect(mocks.repos).toHaveBeenCalled());
  await new Promise((resolve) => setTimeout(resolve, 0));
  let captured = false;
  const observe = (event: Event) => {
    captured = event.defaultPrevented;
    event.preventDefault();
  };
  document.addEventListener(event.type, observe);
  anchor.dispatchEvent(new MouseEvent(event.type, { bubbles: true, cancelable: true, ...event.init }));
  if (captured) await vi.waitFor(() => expect(mocks.post).toHaveBeenCalled());
  await new Promise((resolve) => setTimeout(resolve, 0));
  cleanup();
  document.removeEventListener(event.type, observe);
  await Effect.runPromise(runtime.disposeEffect);
  return { captured, href: anchor.href, target: anchor.target };
}

describe("itemRefHandler", () => {
  beforeEach(() => {
    mocks.repos.mockResolvedValue(
      [
        ["github", "github.com", "acme", "widgets"],
        ["gitlab", "gitlab.com", "acme", "widgets"],
        ["gitlab", "gitlab.example.com", "group", "project"],
        ["forgejo", "forge.example.com", "acme", "widgets"],
        ["gitea", "git.example.com", "acme", "widgets"],
        ["bitbucket", "bitbucket.org", "acme", "widgets"],
      ].map(([Platform, PlatformHost, Owner, Name]) => ({
        Platform,
        PlatformHost,
        Owner,
        Name,
        ID: 1,
        PlatformRepoID: 1,
        AllowMergeCommit: true,
        AllowRebaseMerge: true,
        AllowSquashMerge: true,
        CreatedAt: "2026-01-01T00:00:00Z",
        LastSyncCompletedAt: null,
        LastSyncStartedAt: null,
        LastSyncError: "",
        ViewerCanMerge: true,
      })),
    );
  });
  afterEach(() => {
    document.body.innerHTML = "";
    vi.restoreAllMocks();
    mocks.post.mockReset();
    mocks.recordOpen.mockReset();
    mocks.repos.mockReset();
    mocks.navigate.mockReset();
    mocks.navigateToURL.mockReset();
    mocks.showFlash.mockReset();
  });

  it.each([
    ["github", "github.com", "https://github.com/acme/widgets/pull/12", "pr"],
    ["github", "github.com", "https://github.com/acme/widgets/issues/12", "issue"],
    ["gitlab", "gitlab.com", "https://gitlab.com/acme/widgets/-/merge_requests/12", "pr"],
    ["forgejo", "forge.example.com", "https://forge.example.com/acme/widgets/pulls/12", "pr"],
    ["gitea", "git.example.com", "https://git.example.com/acme/widgets/issues/12", "issue"],
    ["bitbucket", "bitbucket.org", "https://bitbucket.org/acme/widgets/pull-requests/12", "pr"],
  ])("routes dynamically inserted %s links without item-ref markup", async (provider, platformHost, href, itemType) => {
    const open = vi.spyOn(window, "open").mockImplementation(() => null);
    mocks.post.mockResolvedValue({ repo_tracked: true, item_type: itemType });
    const contexts = platformHost.endsWith(".example.com") ? [{ provider, platformHost }] : [];

    await clickItemRef({ class: "", href }, contexts);

    expect(mocks.navigate).toHaveBeenCalledWith(
      `/${itemType === "pr" ? "pulls" : "issues"}/${provider}/acme/widgets/12`,
    );
    expect(open).not.toHaveBeenCalled();
  });

  it.each(["_blank", "details"])("leaves explicit target %s to the browser", async (target) => {
    const result = await clickItemRef({ class: "", href: "https://github.com/acme/widgets/pull/12", target });
    expect(result.captured).toBe(false);
    expect(result.target).toBe(target);
    expect(mocks.post).not.toHaveBeenCalled();
    expect(mocks.navigate).not.toHaveBeenCalled();
  });

  it("routes explicit current-page links inside Forge", async () => {
    mocks.post.mockResolvedValue({ repo_tracked: true, item_type: "pr" });
    const result = await clickItemRef({ class: "", href: "https://github.com/acme/widgets/pull/12", target: "_self" });
    expect(result.captured).toBe(true);
    expect(mocks.navigate).toHaveBeenCalledWith("/pulls/github/acme/widgets/12");
  });

  it.each([
    ["https://github.com/acme/widgets/pull/12", { ctrlKey: true }],
    ["https://github.com/acme/widgets/issues/12", { metaKey: true }],
    ["https://example.com/acme/widgets/pull/12", {}],
    ["https://github.com/acme/widgets/actions/runs/12", {}],
  ])("leaves external or modified clicks to the browser: %s", async (href, modifiers) => {
    const { initItemRefHandler } = await import("./itemRefHandler.js");
    const runtime = makeAppRuntime(makeGeneratedClient({ RepositoriesService: { listRepos: mocks.repos } }));
    const root = document.createElement("div");
    const cleanup = initItemRefHandler(runtime, undefined, root);
    const anchor = document.createElement("a");
    anchor.href = href;
    root.append(anchor);
    let captured = true;
    root.addEventListener("click", (event) => {
      captured = event.defaultPrevented;
      event.preventDefault();
    });
    anchor.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, ...modifiers }));
    expect(captured).toBe(false);
    cleanup();
    await Effect.runPromise(runtime.disposeEffect);
  });

  it("navigates internally when the referenced repo is tracked", async () => {
    const open = vi.spyOn(window, "open").mockImplementation(() => null);
    mocks.post.mockResolvedValue({ repo_tracked: true, item_type: "pr" });

    await clickItemRef({
      "data-provider": "github",
      "data-platform-host": "github.com",
      "data-owner": "acme",
      "data-name": "widgets",
      "data-repo-path": "acme/widgets",
      "data-number": "12",
      "data-item-type": "pr",
      "data-external-url": "https://github.com/acme/widgets/pull/12",
    });

    expect(mocks.post).toHaveBeenCalledWith(
      { provider: "github", owner: "acme", name: "widgets", number: 12 },
      { item_type: "pr" },
      { signal: expect.any(AbortSignal) },
    );
    expect(mocks.navigate).toHaveBeenCalledWith("/pulls/github/acme/widgets/12");
    expect(open).not.toHaveBeenCalled();
    expect(mocks.showFlash).not.toHaveBeenCalled();
  });

  it("routes from the data attributes so a base-path href is not prefixed twice", async () => {
    mocks.post.mockResolvedValue({ repo_tracked: true, item_type: "pr" });

    const result = await clickItemRef({
      href: "/forge/pulls/github/acme/widgets/12",
      "data-provider": "github",
      "data-platform-host": "github.com",
      "data-owner": "acme",
      "data-name": "widgets",
      "data-repo-path": "acme/widgets",
      "data-number": "12",
      "data-item-type": "pr",
    });

    expect(result.captured).toBe(true);
    expect(mocks.navigate).toHaveBeenCalledExactlyOnceWith("/pulls/github/acme/widgets/12");
  });

  it("passes the item type hint on the host route", async () => {
    mocks.post.mockResolvedValue({ repo_tracked: true, item_type: "issue" });

    await clickItemRef({
      "data-provider": "gitlab",
      "data-platform-host": "gitlab.example.com",
      "data-owner": "group",
      "data-name": "project",
      "data-repo-path": "group/project",
      "data-number": "10",
      "data-item-type": "issue",
      "data-external-url": "https://gitlab.example.com/group/project/-/issues/10",
    });

    expect(mocks.post).toHaveBeenCalledWith(
      expect.objectContaining({
        platformHost: "gitlab.example.com",
        provider: "gitlab",
        owner: "group",
        name: "project",
        number: 10,
      }),
      { item_type: "issue" },
      expect.objectContaining({ signal: expect.anything() }),
    );
  });

  it("passes Bitbucket Cloud issue item type hints so a same-numbered PR does not win", async () => {
    mocks.post.mockResolvedValue({ repo_tracked: true, item_type: "issue" });

    await clickItemRef({ class: "", href: "https://bitbucket.org/acme/widgets/issues/5" });

    expect(mocks.post).toHaveBeenCalledWith(
      expect.objectContaining({ provider: "bitbucket", owner: "acme", name: "widgets", number: 5 }),
      { item_type: "issue" },
      expect.objectContaining({ signal: expect.anything() }),
    );
    expect(mocks.navigate).toHaveBeenCalledWith("/issues/bitbucket/acme/widgets/5");
  });

  const untrackedReference = {
    "data-provider": "github",
    "data-platform-host": "github.com",
    "data-owner": "other",
    "data-name": "repo",
    "data-repo-path": "other/repo",
    "data-number": "77",
    "data-external-url": "https://github.com/other/repo/issues/77",
  };

  it("opens a hidden tracked repository missing from the repository list", async () => {
    const onNotTracked = vi.fn();
    mocks.post.mockResolvedValue({ repo_tracked: true, item_type: "issue" });

    await clickItemRef(untrackedReference, [], undefined, onNotTracked);

    await vi.waitFor(() => expect(mocks.navigate).toHaveBeenCalledWith("/issues/github/other/repo/77"));
    expect(onNotTracked).not.toHaveBeenCalled();
  });

  it.each([
    [
      "an untracked new-tab item link",
      { ...untrackedReference, target: "_blank" },
      { repo_tracked: false, number: 77 },
      false,
    ],
    ["an untracked reference when the repository list never loaded", untrackedReference, { repo_tracked: false }, true],
  ])("offers to add the repository of %s", async (_label, attributes, resolved, listFails) => {
    const onNotTracked = vi.fn();
    if (listFails) mocks.repos.mockRejectedValue(new Error("offline"));
    mocks.post.mockResolvedValue(resolved);

    const click = await clickItemRef(attributes, [], undefined, onNotTracked);
    await vi.waitFor(() => expect(onNotTracked).toHaveBeenCalledTimes(1));

    expect(click.captured).toBe(true);
    expect(onNotTracked).toHaveBeenCalledWith(expect.objectContaining({ repoPath: "other/repo", number: 77 }));
  });

  it("leaves a new-tab provider link to a hidden tracked repository to the browser", async () => {
    const onNotTracked = vi.fn();
    mocks.post.mockResolvedValue({ repo_tracked: true, item_type: "pr" });

    const click = await clickItemRef(
      { class: "", href: "https://github.com/other/repo/pull/77", target: "_blank" },
      [],
      undefined,
      onNotTracked,
    );

    expect(click.captured).toBe(false);
    expect(mocks.post).not.toHaveBeenCalled();
    expect(mocks.navigate).not.toHaveBeenCalled();
    expect(onNotTracked).not.toHaveBeenCalled();
  });

  it("offers to add an untracked reference on a plain click", async () => {
    const open = vi.spyOn(window, "open").mockImplementation(() => null);
    const onNotTracked = vi.fn();
    mocks.post.mockResolvedValue({ repo_tracked: false });

    const click = await clickItemRef(untrackedReference, [], undefined, onNotTracked);
    await vi.waitFor(() => expect(onNotTracked).toHaveBeenCalledTimes(1));
    expect(click.captured).toBe(true);
    expect(onNotTracked).toHaveBeenCalledWith(expect.objectContaining({ repoPath: "other/repo", number: 77 }));
    expect(click.href).toBe("http://localhost:3000/issues/github/acme/widgets/12");
    expect(mocks.post).toHaveBeenCalledTimes(1);
    expect(mocks.recordOpen).not.toHaveBeenCalled();
    expect(open).not.toHaveBeenCalled();
    expect(mocks.showFlash).not.toHaveBeenCalled();
  });

  it.each([
    ["ctrl-click", "click", { button: 0, ctrlKey: true }, true],
    ["cmd-click", "click", { button: 0, metaKey: true }, true],
    ["shift-click", "click", { button: 0, shiftKey: true }, true],
    ["middle click", "auxclick", { button: 1 }, true],
    ["context menu", "contextmenu", { button: 2 }, false],
  ])("opens an untracked reference at the provider on %s", async (_label, type, init, records) => {
    const click = await clickItemRef(untrackedReference, [], { type, init });

    expect(mocks.recordOpen).toHaveBeenCalledTimes(records ? 1 : 0);
    if (records)
      expect(mocks.recordOpen).toHaveBeenCalledWith(
        expect.objectContaining({ provider: "github", host: "github.com", owner: "other", name: "repo", number: 77 }),
        { signal: expect.anything(), keepalive: true },
      );
    expect(click).toEqual({ captured: false, href: "https://github.com/other/repo/issues/77", target: "" });
    expect(mocks.post).not.toHaveBeenCalled();
    expect(mocks.navigate).not.toHaveBeenCalled();
  });

  it("offers the worklist's add once when both handlers receive its click", async () => {
    const { initItemRefHandler } = await import("./itemRefHandler.js");
    const runtime = makeAppRuntime(
      makeGeneratedClient({
        RepositoriesService: { listRepos: mocks.repos, resolveRepoItem: mocks.post },
      }),
    );
    mocks.post.mockResolvedValue({ repo_tracked: false });
    const appOffer = vi.fn();
    const worklistOffer = vi.fn();
    const container = document.createElement("div");
    const anchor = document.createElement("a");
    anchor.className = "item-ref";
    for (const [name, value] of Object.entries(untrackedReference)) anchor.setAttribute(name, value);
    container.appendChild(anchor);
    document.body.appendChild(container);
    const cleanupDocument = initItemRefHandler(runtime, undefined, document, undefined, appOffer);
    const cleanupContainer = initItemRefHandler(runtime, undefined, container, undefined, worklistOffer);
    await vi.waitFor(() => expect(mocks.repos).toHaveBeenCalled());
    const event = new MouseEvent("click", { bubbles: true, cancelable: true, button: 0 });
    anchor.dispatchEvent(event);
    await vi.waitFor(() => expect(worklistOffer).toHaveBeenCalledTimes(1));
    expect(appOffer).not.toHaveBeenCalled();
    expect(mocks.post).toHaveBeenCalledTimes(1);
    cleanupContainer();
    cleanupDocument();
    await Effect.runPromise(runtime.disposeEffect);
  });

  it("restores the Forge route once the repository of a rewritten link is tracked", async () => {
    const { initItemRefHandler } = await import("./itemRefHandler.js");
    const { RepositoryReads } = await import("../api/repository-reads.js");
    const runtime = makeAppRuntime(
      makeGeneratedClient({
        RepositoriesService: { listRepos: mocks.repos },
      }),
    );
    const anchor = document.createElement("a");
    anchor.className = "item-ref";
    anchor.href = "/issues/github/other/repo/77";
    for (const [name, value] of Object.entries(untrackedReference)) anchor.setAttribute(name, value);
    document.body.appendChild(anchor);
    const cleanup = initItemRefHandler(runtime, undefined, document);
    await vi.waitFor(() => expect(mocks.repos).toHaveBeenCalled());
    const [listed] = await mocks.repos.mock.results[0]!.value;
    const ctrlClick = () => {
      const event = new MouseEvent("click", { bubbles: true, cancelable: true, button: 0, ctrlKey: true });
      anchor.dispatchEvent(event);
      event.preventDefault();
      return anchor.href;
    };

    expect(ctrlClick()).toBe("https://github.com/other/repo/issues/77");
    mocks.repos.mockResolvedValue([{ ...listed, Owner: "other", Name: "repo" }]);
    await runtime.runCommand(
      Effect.gen(function* () {
        yield* (yield* RepositoryReads).refresh;
      }),
      { operation: "refresh repositories", safeContext: {}, onFailure: () => {} },
    ).exit;
    expect(ctrlClick()).toBe("http://localhost:3000/issues/github/other/repo/77");

    cleanup();
    await Effect.runPromise(runtime.disposeEffect);
  });

  it("keeps the Forge route of a tracked reference on ctrl-click", async () => {
    const click = await clickItemRef(
      { ...untrackedReference, "data-owner": "acme", "data-name": "widgets", "data-repo-path": "acme/widgets" },
      [],
      { type: "click", init: { button: 0, ctrlKey: true } },
    );

    expect(click).toEqual({ captured: false, href: "http://localhost:3000/issues/github/acme/widgets/12", target: "" });
  });

  it("rejects non-http external fallbacks for untracked references", async () => {
    const open = vi.spyOn(window, "open").mockImplementation(() => null);
    mocks.post.mockResolvedValue({ repo_tracked: false, item_type: "issue" });

    await clickItemRef({
      "data-provider": "github",
      "data-platform-host": "github.com",
      "data-owner": "other",
      "data-name": "repo",
      "data-repo-path": "other/repo",
      "data-number": "77",
      "data-external-url": "javascript:alert(1)",
    });

    expect(open).not.toHaveBeenCalled();
    expect(mocks.navigate).not.toHaveBeenCalled();
    expect(mocks.showFlash).toHaveBeenCalledWith("other/repo is not tracked. Add it in Settings to navigate here.", {
      tone: "danger",
    });
  });

  it("keeps the not-tracked flash for references without an external fallback", async () => {
    mocks.post.mockResolvedValue({ repo_tracked: false, item_type: "issue" });

    await clickItemRef({
      "data-provider": "github",
      "data-platform-host": "github.com",
      "data-owner": "other",
      "data-name": "repo",
      "data-repo-path": "other/repo",
      "data-number": "77",
    });

    expect(mocks.showFlash).toHaveBeenCalledWith("other/repo is not tracked. Add it in Settings to navigate here.", {
      tone: "danger",
    });
    expect(mocks.navigate).not.toHaveBeenCalled();
  });
  const unsyncedForgejoPull = {
    "data-provider": "forgejo",
    "data-platform-host": "forge.example.com",
    "data-owner": "acme",
    "data-name": "widgets",
    "data-repo-path": "acme/widgets",
    "data-number": "12",
  };

  async function problemResponse(status: number, code: "notFound" | "upstreamError"): Promise<never> {
    const { GeneratedProblemResponse } = await import("../api/runtime.js");
    const problem = { status, code, title: "Problem", detail: "problem" };
    throw new GeneratedProblemResponse(problem, Response.json(problem, { status }));
  }

  it("opens the provider page when a tracked repository has not synced the item", async () => {
    mocks.post.mockImplementation(() => problemResponse(404, "notFound"));

    const click = await clickItemRef({
      ...unsyncedForgejoPull,
      "data-external-url": "https://forge.example.com/acme/widgets/pulls/12",
    });

    expect(click.captured).toBe(true);
    expect(mocks.navigateToURL).toHaveBeenCalledWith("https://forge.example.com/acme/widgets/pulls/12");
    expect(mocks.showFlash).not.toHaveBeenCalled();
    expect(mocks.navigate).not.toHaveBeenCalled();
  });

  it.each([
    ["without a provider URL", {}],
    ["with a non-http provider URL", { "data-external-url": "javascript:alert(1)" }],
  ])("keeps the not-found flash for an unsynced item %s", async (_label, extra) => {
    mocks.post.mockImplementation(() => problemResponse(404, "notFound"));

    await clickItemRef({ ...unsyncedForgejoPull, ...extra });

    expect(mocks.showFlash).toHaveBeenCalledWith("Item acme/widgets#12 not found.", { tone: "danger" });
    expect(mocks.navigateToURL).not.toHaveBeenCalled();
  });

  // Clicks a Forgejo link from /?selected=pr:12, changes the URL to each of
  // laterURLs while the lookup is pending, then lets the lookup finish.
  async function clickWithDelayedLookup(
    laterURLs: readonly string[],
    outcome:
      | { status: 404; code: "notFound"; externalUrl?: string }
      | { status: 200; body: { repo_tracked: boolean; item_type: string } },
  ): Promise<void> {
    const { initItemRefHandler } = await import("./itemRefHandler.js");
    const runtime = makeAppRuntime(
      makeGeneratedClient({ RepositoriesService: { listRepos: mocks.repos, resolveRepoItemOnHost: mocks.post } }),
    );
    const lookupStarted = Promise.withResolvers<void>();
    const releaseLookup = Promise.withResolvers<void>();
    let lookupSettled = false;
    mocks.post.mockImplementation(async () => {
      lookupStarted.resolve();
      await releaseLookup.promise;
      lookupSettled = true;
      return outcome.status === 200 ? outcome.body : problemResponse(outcome.status, outcome.code);
    });
    const originURL = window.location.pathname + window.location.search;
    window.history.pushState(null, "", "/?selected=pr:12");
    const cleanup = initItemRefHandler(runtime, undefined, document);
    await vi.waitFor(() => expect(mocks.repos).toHaveBeenCalled());
    const anchor = document.createElement("a");
    anchor.className = "item-ref";
    anchor.href = "/pulls/forgejo/acme/widgets/12";
    const attributes: Record<string, string> = { ...unsyncedForgejoPull };
    if ("externalUrl" in outcome && outcome.externalUrl) attributes["data-external-url"] = outcome.externalUrl;
    for (const [name, value] of Object.entries(attributes)) anchor.setAttribute(name, value);
    document.body.appendChild(anchor);
    try {
      anchor.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, button: 0 }));
      await lookupStarted.promise;
      for (const url of laterURLs) window.history.replaceState(null, "", url);
      releaseLookup.resolve();
      await vi.waitFor(() => expect(lookupSettled).toBe(true));
      await new Promise((resolve) => setTimeout(resolve, 0));
    } finally {
      window.history.pushState(null, "", originURL);
      cleanup();
      await Effect.runPromise(runtime.disposeEffect);
    }
  }

  it.each([
    ["Activity rewrites the same URL", ["/?selected=pr:12"], true],
    ["the user moved to another page", ["/settings"], false],
    ["the user left and came back to the same page", ["/settings", "/?selected=pr:12"], false],
  ])("opens the provider page for a late 404 when %s", async (_label, laterURLs, opens) => {
    const externalUrl = "https://forge.example.com/acme/widgets/pulls/12";
    await clickWithDelayedLookup(laterURLs, { status: 404, code: "notFound", externalUrl });

    if (opens) expect(mocks.navigateToURL).toHaveBeenCalledWith(externalUrl);
    else expect(mocks.navigateToURL).not.toHaveBeenCalled();
    expect(mocks.showFlash).not.toHaveBeenCalled();
  });

  it.each([
    ["the user stays on the page", [], true],
    ["the user moved to another page", ["/settings"], false],
  ])("opens a late resolved item when %s", async (_label, laterURLs, opens) => {
    await clickWithDelayedLookup(laterURLs, { status: 200, body: { repo_tracked: true, item_type: "pr" } });

    if (opens) expect(mocks.navigate).toHaveBeenCalledWith("/pulls/forgejo/acme/widgets/12");
    else expect(mocks.navigate).not.toHaveBeenCalled();
  });

  it("shows the not-found flash for a late lookup only while the user stays on the page", async () => {
    const notFound = { status: 404, code: "notFound" } as const;
    await clickWithDelayedLookup([], notFound);
    expect(mocks.showFlash).toHaveBeenCalledWith("Item acme/widgets#12 not found.", { tone: "danger" });

    mocks.showFlash.mockReset();
    await clickWithDelayedLookup(["/settings"], notFound);
    expect(mocks.showFlash).not.toHaveBeenCalled();
  });

  it("keeps the failure flash when the resolver fails for another reason", async () => {
    mocks.post.mockImplementation(() => problemResponse(502, "upstreamError"));

    await clickItemRef({
      ...unsyncedForgejoPull,
      "data-external-url": "https://forge.example.com/acme/widgets/pulls/12",
    });

    expect(mocks.showFlash).toHaveBeenCalledWith("Could not open acme/widgets#12. Try again.", {
      tone: "danger",
    });
    expect(mocks.navigateToURL).not.toHaveBeenCalled();
  });
});
