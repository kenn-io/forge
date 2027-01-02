// @vitest-environment jsdom

import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/svelte";
import { tick } from "svelte";
import { afterEach, describe, expect, it, vi, type Mock } from "vite-plus/test";
import type { RouteMethod, RouteRequest } from "../../testing/test/route-mock-client.js";

vi.mock("./PierreFileContents.svelte", async () => ({
  default: (await import("./RepoBrowserFeatureTestPierreFileContents.svelte")).default,
}));

vi.mock("../../components/diff/PierreFileTree.svelte", async () => ({
  default: (await import("./RepoBrowserFeatureTestFileTree.svelte")).default,
}));

import RepoBrowserFeature from "./RepoBrowserFeatureTestHarness.svelte";
import { SPLIT_HANDLE_SIZE } from "../../utils/split-handle.js";

const repo = {
  provider: "github",
  platformHost: "github.com",
  owner: "acme",
  name: "widgets",
  repoPath: "acme/widgets",
};

const route = {
  page: "repo-browser",
  provider: "github",
  owner: "acme",
  name: "widgets",
  repoPath: "acme/widgets",
  path: "README.md",
  mode: "preview",
} as const;

type TestGetOptions = RouteRequest;
type TestClient = { readonly GET: Mock<RouteMethod> };

type TestClientOptions = {
  readme?: string;
  readmeBlobResponse?: Promise<unknown>;
  sourceFile?: {
    path: string;
    content: string;
    encoding?: string;
    gitLFS?: boolean;
  };
  refs?: Array<{ type: "branch" | "tag"; name: string; sha: string; stale: boolean }>;
  refsTruncated?: boolean;
  treeTruncated?: boolean;
  historyPages?: Array<{
    commits: Array<{
      sha: string;
      subject: string;
      body: string;
      author_name: string;
      author_email: string;
      authored_at: string;
    }>;
    has_more: boolean;
  }>;
  lfsAssets?: string[];
};

function mockPointerCapture(element: HTMLElement): void {
  Object.defineProperties(element, {
    setPointerCapture: { configurable: true, value: vi.fn() },
    hasPointerCapture: { configurable: true, value: vi.fn(() => true) },
    releasePointerCapture: { configurable: true, value: vi.fn() },
  });
}

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("RepoBrowserFeature", () => {
  it("keeps a user-selected path when the automatic initial path is superseded", async () => {
    let resolveReadmeBlob: ((value: unknown) => void) | undefined;
    const readmeBlobResponse = new Promise<unknown>((resolve) => {
      resolveReadmeBlob = resolve;
    });
    const client = testClient({ readmeBlobResponse });
    const onRouteChange = vi.fn();
    render(RepoBrowserFeature, {
      props: {
        client,
        route: { ...route, path: undefined, mode: "source" },
        onRouteChange,
      },
    });

    await fireEvent.click(await screen.findByText("docs/guide.md"));
    await waitFor(() =>
      expect(onRouteChange).toHaveBeenLastCalledWith(expect.objectContaining({ path: "docs/guide.md" }), undefined),
    );

    resolveReadmeBlob?.(blobResponse("README.md", "# README\n"));
    await waitFor(() =>
      expect(requestedURLs(client).filter((url) => url.includes("path=README.md"))).not.toHaveLength(0),
    );
    await tick();

    expect(onRouteChange).toHaveBeenLastCalledWith(expect.objectContaining({ path: "docs/guide.md" }), undefined);
  });

  it("preserves markdown anchor fragments when opening repo docs", async () => {
    Element.prototype.scrollIntoView = vi.fn();
    const onRouteChange = vi.fn();
    render(RepoBrowserFeature, {
      props: {
        client: testClient(),
        route,
        onRouteChange,
      },
    });

    await fireEvent.click(await screen.findByRole("link", { name: "Guide" }));

    await screen.findByRole("heading", { name: "Install" });
    await waitFor(() => {
      expect(onRouteChange).toHaveBeenLastCalledWith(
        expect.objectContaining({
          path: "docs/guide.md",
          viewMode: "preview",
          anchor: "install",
        }),
        undefined,
      );
    });
  });

  it("shows an image embed found elsewhere in the repository", async () => {
    render(RepoBrowserFeature, {
      props: {
        client: testClient({ readme: "![[logo.png]]", sourceFile: { path: "assets/logo.png", content: "" } }),
        route,
        onRouteChange: vi.fn(),
      },
    });

    const image = await screen.findByRole("img", { name: "logo.png" });
    expect(new URL(image.getAttribute("src") ?? "").searchParams.get("path")).toBe("assets/logo.png");
  });

  // An HTML parser replaces NUL in an attribute, so such a path in a rendered
  // link could name another file.
  it("keeps names that are not UTF-8 out of rendered note links", async () => {
    const unavailable = "d\u0000\\xE9/";
    const entries = [
      { path: "README.md", type: "blob", size: 60 },
      { path: `${unavailable}gone.md`, type: "unavailable", size: 4 },
      { path: `${unavailable}one.md`, type: "unavailable", size: 4 },
      { path: `${unavailable}two.md`, type: "unavailable", size: 4 },
      { path: "a/one.md", type: "blob", size: 4 },
      { path: "a/two.md", type: "blob", size: 4 },
      { path: "b/two.md", type: "blob", size: 4 },
    ];
    const base = testClient({
      readmeBlobResponse: Promise.resolve(blobResponse("README.md", "[[gone]] and [[one]] and [[two]]\n")),
    });
    const client = {
      GET: vi.fn<RouteMethod>((path, options) => {
        if (path.endsWith("/browser/last-changed")) return Promise.resolve(lastChangedResponse("main-sha"));
        if (!path.endsWith("/browser/tree")) return base.GET(path, options);
        return Promise.resolve({
          data: {
            repo,
            ref: { type: "branch", name: "main", sha: "main-sha", stale: false },
            entries,
            truncated: false,
          },
          response: new Response(null, { status: 200 }),
        });
      }),
    };
    render(RepoBrowserFeature, { props: { client, route, onRouteChange: vi.fn() } });

    const one = await screen.findByRole("link", { name: "one" });
    expect(one.getAttribute("data-doc-link")).toBe("a/one.md");
    expect(screen.queryByRole("link", { name: "gone" })).toBeNull();

    await fireEvent.click(screen.getByRole("link", { name: "two" }));
    const picker = await screen.findByRole("dialog", { name: "Pick a note" });
    const choices = within(picker)
      .getAllByRole("listitem")
      .map((item) => item.textContent?.trim());
    expect(choices).toEqual(["a/two.md", "b/two.md"]);
  });

  it.each([
    ["src/app.py", "src/app.py"],
    ["src/", "src"],
    ["./", "README.md"],
  ])("opens the repository link %s in the source browser", async (href, path) => {
    const onRouteChange = vi.fn();
    const sourceFile = { path: "src/app.py", content: "def main():\n    return 1\n" };
    render(RepoBrowserFeature, {
      props: {
        client: testClient({ sourceFile, readme: `[target](${href})\n` }),
        route,
        onRouteChange,
      },
    });

    await fireEvent.click(await screen.findByRole("link", { name: "target" }));

    await waitFor(() =>
      expect(onRouteChange).toHaveBeenLastCalledWith(
        expect.objectContaining({ path, refName: "main", refSHA: "main-sha" }),
        undefined,
      ),
    );
  });

  it.each([
    [
      "path",
      () => fireEvent.input(screen.getByRole("searchbox", { name: "Filter files" }), { target: { value: "md" } }),
    ],
    ["category", () => fireEvent.click(screen.getByRole("button", { name: /^Plans\/docs/ }))],
  ])("shows a linked file hidden by the %s filter", async (_name, applyFilter) => {
    const sourceFile = { path: "src/app.py", content: "def main():\n    return 1\n" };
    render(RepoBrowserFeature, {
      props: { client: testClient({ sourceFile, readme: "[target](src/app.py)\n" }), route, onRouteChange: vi.fn() },
    });
    const link = await screen.findByRole("link", { name: "target" });
    await applyFilter();
    await waitFor(() => expect(screen.queryByRole("button", { name: "src/app.py" })).toBeNull());

    await fireEvent.click(link);

    await screen.findByRole("button", { name: "src/app.py" });
  });

  it("keeps the file filter when a link jumps to a heading in the shown file", async () => {
    const onRouteChange = vi.fn();
    render(RepoBrowserFeature, {
      props: { client: testClient({ readme: "[jump](#install)\n\n## Install\n" }), route, onRouteChange },
    });
    const link = await screen.findByRole("link", { name: "jump" });
    const filter = screen.getByRole<HTMLInputElement>("searchbox", { name: "Filter files" });
    await fireEvent.input(filter, { target: { value: "readme" } });

    await fireEvent.click(link);

    await waitFor(() =>
      expect(onRouteChange).toHaveBeenLastCalledWith(expect.objectContaining({ anchor: "install" }), undefined),
    );
    expect(filter.value).toBe("readme");
  });

  it("does not ask the file tree to reveal a path picked in the tree", async () => {
    const onRouteChange = vi.fn();
    render(RepoBrowserFeature, { props: { client: testClient(), route, onRouteChange } });
    await screen.findByRole("link", { name: "Guide" });
    const revealKey = screen.getByTestId("tree-reveal-key").textContent;

    await fireEvent.click(screen.getByRole("button", { name: "docs/guide.md" }));

    await screen.findByRole("heading", { name: "Install" });
    await waitFor(() => expect(onRouteChange).toHaveBeenCalled());
    expect(screen.getByTestId("tree-reveal-key").textContent).toBe(revealKey);
  });

  it("renders markdown issue references as provider item links", async () => {
    render(RepoBrowserFeature, {
      props: {
        client: testClient(),
        route,
        onRouteChange: vi.fn(),
      },
    });

    const issueLink = await screen.findByRole("link", { name: "#12" });

    expect(issueLink.classList.contains("item-ref")).toBe(true);
    expect(issueLink.getAttribute("href")).toBe("/issues/github/acme/widgets/12?type=unknown");
    expect(issueLink.getAttribute("data-provider")).toBe("github");
    expect(issueLink.getAttribute("data-repo-path")).toBe("acme/widgets");
    expect(issueLink.getAttribute("data-external-url")).toBe("https://github.com/acme/widgets/issues/12");
  });

  it("opens links that leave the repository on the provider", async () => {
    render(RepoBrowserFeature, {
      props: {
        client: testClient({ readme: "[Releases](../../releases)" }),
        route,
        onRouteChange: vi.fn(),
      },
    });

    const releases = await screen.findByRole("link", { name: "Releases" });
    expect(releases.getAttribute("href")).toBe("https://github.com/acme/widgets/releases");
    expect(releases.getAttribute("target")).toBe("_blank");
  });

  it("hides zero-count file category filters", async () => {
    render(RepoBrowserFeature, {
      props: {
        client: testClient(),
        route,
        onRouteChange: vi.fn(),
      },
    });

    expect(await screen.findByRole("button", { name: "Plans/docs 2" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "All 2" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Code 0" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Tests 0" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Other 0" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Generated 0" })).toBeNull();
  });

  it("applies route anchor changes for the selected markdown file", async () => {
    const scrollIntoView = vi.fn();
    Element.prototype.scrollIntoView = scrollIntoView;
    const client = testClient();
    const onRouteChange = vi.fn();
    const { rerender } = render(RepoBrowserFeature, {
      props: {
        client,
        route: {
          ...route,
          path: "docs/guide.md",
          anchor: "install",
        },
        onRouteChange,
      },
    });

    await screen.findByRole("heading", { name: "Install" });
    await waitFor(() => expect(scrolledHeadingIDs(scrollIntoView)).toContain("install"));

    scrollIntoView.mockClear();
    await rerender({
      client,
      route: {
        ...route,
        path: "docs/guide.md",
        anchor: "usage",
      },
      onRouteChange,
    });

    await screen.findByRole("heading", { name: "Usage" });
    await waitFor(() => expect(scrolledHeadingIDs(scrollIntoView)).toContain("usage"));
  });

  it("does not reload the repo when the resolved branch SHA is added to the route", async () => {
    const client = testClient();
    const onRouteChange = vi.fn();
    const { rerender } = render(RepoBrowserFeature, {
      props: {
        client,
        route: {
          ...route,
          refType: "branch",
          refName: "main",
          path: undefined,
        },
        onRouteChange,
      },
    });

    await waitFor(() => expect(client.GET).toHaveBeenCalledTimes(5));
    await waitFor(() => {
      expect(onRouteChange).toHaveBeenLastCalledWith(
        expect.objectContaining({
          refType: "branch",
          refName: "main",
          refSHA: "main-sha",
          path: "README.md",
        }),
        { replace: true },
      );
    });

    await rerender({
      client,
      route: {
        ...route,
        refType: "branch",
        refName: "main",
        refSHA: "main-sha",
        path: "README.md",
      },
      onRouteChange,
    });

    await tick();
    expect(client.GET).toHaveBeenCalledTimes(5);
  });

  it("does not reload the repo when a view-mode route adds the resolved branch SHA", async () => {
    const client = testClient();
    const onRouteChange = vi.fn();
    const initialRoute = {
      ...route,
      refType: "branch" as const,
      refName: "main",
      mode: "source" as const,
    };
    const { rerender } = render(RepoBrowserFeature, {
      props: {
        client,
        route: initialRoute,
        onRouteChange,
      },
    });

    await waitFor(() => expect(client.GET).toHaveBeenCalledTimes(5));
    await fireEvent.click(screen.getByRole("button", { name: "Preview" }));
    await waitFor(() => expect(onRouteChange).toHaveBeenCalled());
    const [nextRoute] = onRouteChange.mock.calls.at(-1)!;

    await rerender({
      client,
      route: {
        ...initialRoute,
        refSHA: nextRoute.refSHA,
        mode: nextRoute.viewMode,
      },
      onRouteChange,
    });

    await screen.findByRole("link", { name: "Guide" });
    expect(client.GET).toHaveBeenCalledTimes(5);

    await rerender({
      client,
      route: {
        ...initialRoute,
        anchor: "install",
      },
      onRouteChange,
    });

    await tick();
    expect(client.GET).toHaveBeenCalledTimes(5);
  });

  it("reloads the repo when the same branch route moves to a different resolved SHA", async () => {
    const client = testClient();
    const onRouteChange = vi.fn();
    const { rerender } = render(RepoBrowserFeature, {
      props: {
        client,
        route: {
          ...route,
          refType: "branch",
          refName: "main",
          refSHA: "main-sha",
          path: "README.md",
        },
        onRouteChange,
      },
    });

    await waitFor(() => expect(client.GET).toHaveBeenCalledTimes(5));
    await rerender({
      client,
      route: {
        ...route,
        refType: "branch",
        refName: "main",
        refSHA: "main-next-sha",
        path: "README.md",
      },
      onRouteChange,
    });

    await waitFor(() => expect(client.GET).toHaveBeenCalledTimes(10));
    const calls = client.GET.mock.calls;
    const urls = calls.map(([path, options]) => testURL(path, options));
    expect(urls).toContain(
      "/repo/github/acme/widgets/browser/tree?repo_path=acme%2Fwidgets&ref_type=branch&ref_name=main&ref_sha=main-next-sha",
    );
  });

  it("does not reload the repo when a no-ref route is self-replaced with the default ref", async () => {
    const client = testClient();
    const onRouteChange = vi.fn();
    const { rerender } = render(RepoBrowserFeature, {
      props: {
        client,
        route: {
          ...route,
          path: undefined,
        },
        onRouteChange,
      },
    });

    await waitFor(() => expect(client.GET).toHaveBeenCalledTimes(5));
    await waitFor(() => {
      expect(onRouteChange).toHaveBeenLastCalledWith(
        expect.objectContaining({
          refType: "branch",
          refName: "main",
          refSHA: "main-sha",
          path: "README.md",
        }),
        { replace: true },
      );
    });

    await rerender({
      client,
      route: {
        ...route,
        refType: "branch",
        refName: "main",
        refSHA: "main-sha",
        path: "README.md",
      },
      onRouteChange,
    });

    await tick();
    expect(client.GET).toHaveBeenCalledTimes(5);
  });

  it("does not reload the repo again after a user ref change updates the route", async () => {
    const client = testClient();
    const onRouteChange = vi.fn();
    const { rerender } = render(RepoBrowserFeature, {
      props: {
        client,
        route,
        onRouteChange,
      },
    });

    await waitFor(() => expect(client.GET).toHaveBeenCalledTimes(5));
    await fireEvent.click(await screen.findByRole("button", { name: "Select repository ref: branch: main main-sha" }));
    await fireEvent.input(screen.getByRole("combobox", { name: "Search repository refs" }), {
      target: { value: "v1" },
    });
    await fireEvent.click(screen.getByRole("tab", { name: "Tags 1" }));
    await fireEvent.mouseDown(screen.getByRole("option", { name: "v1.0.0 tag-sha" }));
    await waitFor(() => expect(client.GET).toHaveBeenCalledTimes(10));
    await waitFor(() => {
      expect(onRouteChange).toHaveBeenLastCalledWith(
        expect.objectContaining({
          refType: "tag",
          refName: "v1.0.0",
          refSHA: "tag-sha",
          path: "README.md",
        }),
        undefined,
      );
    });

    await rerender({
      client,
      route: {
        ...route,
        refType: "tag",
        refName: "v1.0.0",
        refSHA: "tag-sha",
      },
      onRouteChange,
    });

    await tick();
    expect(client.GET).toHaveBeenCalledTimes(10);
  });

  it("keeps the ref picker open and the route unchanged when the selected ref tree fails", async () => {
    const base = testClient();
    let tagTreeAttempts = 0;
    const client = {
      GET: vi.fn<RouteMethod>((path, options) => {
        if (
          testURL(path, options) ===
          "/repo/github/acme/widgets/browser/tree?repo_path=acme%2Fwidgets&ref_type=tag&ref_name=v1.0.0&ref_sha=tag-sha"
        ) {
          tagTreeAttempts += 1;
          if (tagTreeAttempts === 1) {
            return Promise.resolve({
              error: { detail: "tree failed" },
              response: new Response(null, { status: 500 }),
            });
          }
        }
        return base.GET(path, options);
      }),
    };
    const onRouteChange = vi.fn();
    render(RepoBrowserFeature, {
      props: {
        client,
        route: {
          ...route,
          refType: "branch",
          refName: "main",
          refSHA: "main-sha",
        },
        onRouteChange,
      },
    });

    await waitFor(() => expect(client.GET).toHaveBeenCalledTimes(5));
    await fireEvent.click(await screen.findByRole("button", { name: "Select repository ref: branch: main main-sha" }));
    const search = screen.getByRole("combobox", { name: "Search repository refs" });
    await fireEvent.input(search, { target: { value: "v1" } });
    await fireEvent.click(screen.getByRole("tab", { name: "Tags 1" }));
    await fireEvent.mouseDown(screen.getByRole("option", { name: "v1.0.0 tag-sha" }));

    expect(await screen.findByText("Couldn't load repository ref")).toBeTruthy();
    expect((screen.getByRole("combobox", { name: "Search repository refs" }) as HTMLInputElement).value).toBe("v1");
    expect(screen.getByText("main")).toBeTruthy();
    expect(onRouteChange).not.toHaveBeenCalled();

    await fireEvent.mouseDown(screen.getByRole("option", { name: "v1.0.0 tag-sha" }));

    await waitFor(() => {
      expect(onRouteChange).toHaveBeenLastCalledWith(
        expect.objectContaining({
          refType: "tag",
          refName: "v1.0.0",
          refSHA: "tag-sha",
          path: "README.md",
        }),
        undefined,
      );
    });
    expect(screen.queryByRole("combobox", { name: "Search repository refs" })).toBeNull();
  });

  it("reloads the original ref when browser history returns after a user ref change", async () => {
    const client = testClient();
    const onRouteChange = vi.fn();
    const { rerender } = render(RepoBrowserFeature, {
      props: {
        client,
        route,
        onRouteChange,
      },
    });

    await waitFor(() => expect(client.GET).toHaveBeenCalledTimes(5));
    await fireEvent.click(await screen.findByRole("button", { name: "Select repository ref: branch: main main-sha" }));
    await fireEvent.input(screen.getByRole("combobox", { name: "Search repository refs" }), {
      target: { value: "v1" },
    });
    await fireEvent.click(screen.getByRole("tab", { name: "Tags 1" }));
    await fireEvent.mouseDown(screen.getByRole("option", { name: "v1.0.0 tag-sha" }));
    await waitFor(() => expect(client.GET).toHaveBeenCalledTimes(10));

    await rerender({
      client,
      route: {
        ...route,
        refType: "tag",
        refName: "v1.0.0",
        refSHA: "tag-sha",
        path: "README.md",
      },
      onRouteChange,
    });
    await tick();

    await rerender({
      client,
      route: {
        ...route,
        refType: "branch",
        refName: "main",
        refSHA: "main-sha",
        path: "README.md",
      },
      onRouteChange,
    });

    await waitFor(() => expect(client.GET).toHaveBeenCalledTimes(15));
    expect(await screen.findByRole("button", { name: "Select repository ref: branch: main main-sha" })).toBeTruthy();
  });

  it("filters branch and tag refs in separate typeahead tabs", async () => {
    const client = testClient({
      refs: [
        { type: "branch", name: "main", sha: "main-sha", stale: false },
        { type: "branch", name: "feature/caching", sha: "feature-sha", stale: false },
        { type: "branch", name: "release/v1", sha: "release-sha", stale: false },
        { type: "tag", name: "v1.0.0", sha: "tag-sha", stale: false },
        { type: "tag", name: "feature-preview", sha: "preview-sha", stale: false },
      ],
    });
    render(RepoBrowserFeature, {
      props: {
        client,
        route,
        onRouteChange: vi.fn(),
      },
    });

    await fireEvent.click(await screen.findByRole("button", { name: "Select repository ref: branch: main main-sha" }));
    const input = screen.getByRole("combobox", { name: "Search repository refs" });
    await fireEvent.input(input, { target: { value: "v1" } });

    expect(screen.getByRole("tab", { name: "Branches 3" }).getAttribute("aria-selected")).toBe("true");
    expect(screen.getByRole("option", { name: "release/v1 release-" })).toBeTruthy();
    expect(screen.queryByRole("option", { name: "tag: v1.0.0 tag-sha" })).toBeNull();

    await fireEvent.click(screen.getByRole("tab", { name: "Tags 2" }));

    expect(screen.getByRole("tab", { name: "Tags 2" }).getAttribute("aria-selected")).toBe("true");
    expect((screen.getByRole("combobox", { name: "Search repository refs" }) as HTMLInputElement).value).toBe("v1");
    expect(screen.getByRole("option", { name: "v1.0.0 tag-sha" })).toBeTruthy();
    expect(screen.queryByRole("option", { name: "feature-preview preview-" })).toBeNull();
    expect(screen.queryByRole("option", { name: "branch: release/v1 release-" })).toBeNull();
  });

  it("shows a branch fetched since the page loaded when the ref picker opens again", async () => {
    const refs: NonNullable<TestClientOptions["refs"]> = [
      { type: "branch", name: "main", sha: "main-sha", stale: false },
    ];
    const base = testClient({ refs });
    let refsFail = false;
    const client = {
      GET: vi.fn<RouteMethod>((path, options) =>
        refsFail && path.endsWith("/browser/refs")
          ? Promise.resolve({ error: { detail: "clone is busy" }, response: new Response(null, { status: 409 }) })
          : base.GET(path, options),
      ),
    };
    render(RepoBrowserFeature, { props: { client, route, onRouteChange: vi.fn() } });
    const trigger = { name: "Select repository ref: branch: main main-sha" };

    await fireEvent.click(await screen.findByRole("button", trigger));
    await fireEvent.keyDown(screen.getByRole("combobox"), { key: "Escape" });
    refs.push({ type: "branch", name: "feature/new", sha: "new-sha", stale: false });
    await fireEvent.click(await screen.findByRole("button", trigger));

    expect(await screen.findByRole("option", { name: "feature/new new-sha" })).toBeTruthy();

    refsFail = true;
    await fireEvent.keyDown(screen.getByRole("combobox"), { key: "Escape" });
    await fireEvent.click(await screen.findByRole("button", trigger));

    expect(await screen.findByText("clone is busy. Refresh to retry.")).toBeTruthy();
    expect(screen.getByRole("option", { name: "feature/new new-sha" })).toBeTruthy();
  });

  it("matches repository refs by the complete SHA", async () => {
    render(RepoBrowserFeature, {
      props: {
        client: testClient({
          refs: [
            { type: "branch", name: "main", sha: "main-sha", stale: false },
            {
              type: "branch",
              name: "needle-branch",
              sha: "0123456789abcdef0123456789abcdef01234567",
              stale: false,
            },
          ],
        }),
        route,
        onRouteChange: vi.fn(),
      },
    });

    await fireEvent.click(await screen.findByRole("button", { name: "Select repository ref: branch: main main-sha" }));
    await fireEvent.input(screen.getByRole("combobox", { name: "Search repository refs" }), {
      target: { value: "cdef01234567" },
    });

    expect(screen.getByRole("option", { name: "needle-branch 01234567" })).toBeTruthy();
  });

  it("searches the full ref collection before applying the render limit", async () => {
    const overflowRef = {
      type: "branch" as const,
      name: "target/beyond-limit",
      sha: "target-sha",
      stale: false,
    };
    const refs = [
      { type: "branch" as const, name: "main", sha: "main-sha", stale: false },
      ...Array.from({ length: 100 }, (_, index) => ({
        type: "branch" as const,
        name: `feature/${String(index).padStart(3, "0")}`,
        sha: `feature-${String(index).padStart(3, "0")}`,
        stale: false,
      })),
      overflowRef,
    ];
    render(RepoBrowserFeature, {
      props: {
        client: testClient({ refs }),
        route,
        onRouteChange: vi.fn(),
      },
    });

    await fireEvent.click(await screen.findByRole("button", { name: "Select repository ref: branch: main main-sha" }));
    expect(screen.queryByRole("option", { name: "target/beyond-limit target-s" })).toBeNull();

    await fireEvent.input(screen.getByRole("combobox", { name: "Search repository refs" }), {
      target: { value: "beyond-limit" },
    });

    expect(screen.getByRole("option", { name: "target/beyond-limit target-s" })).toBeTruthy();
    expect(screen.queryByText(/Showing first/)).toBeNull();
  });

  it("does not reload when the active ref is selected again", async () => {
    const client = testClient();
    const onRouteChange = vi.fn();
    render(RepoBrowserFeature, {
      props: {
        client,
        route,
        onRouteChange,
      },
    });

    await waitFor(() => expect(client.GET).toHaveBeenCalledTimes(5));
    await fireEvent.click(await screen.findByRole("button", { name: "Select repository ref: branch: main main-sha" }));
    await fireEvent.mouseDown(screen.getByRole("option", { name: "main main-sha" }));
    await tick();

    // Opening the picker reads only the refs again.
    expect(client.GET).toHaveBeenCalledTimes(6);
    expect(requestedURLs(client).at(-1)).toContain("/browser/refs?");
    expect(onRouteChange).not.toHaveBeenCalled();
  });

  it("opens files at the web address the server reports for the repository", async () => {
    const host = "gitea.example.test:3000";
    const base = testClient();
    const client = {
      GET: vi.fn<RouteMethod>((path, options) => {
        if (path.endsWith("/browser/tree")) {
          return Promise.resolve({
            data: {
              repo,
              web_url: `http://${host}/git/acme/widgets`,
              ref: { type: "branch", name: "main", sha: "main-sha", stale: false },
              entries: [{ path: "README.md", type: "blob", size: 31 }],
              truncated: false,
            },
            response: new Response(null, { status: 200 }),
          });
        }
        return base.GET(path.replace("/host/{platform_host}", ""), {
          params: { ...options?.params, path: { provider: "github", owner: "acme", name: "widgets" } },
        });
      }),
    };
    render(RepoBrowserFeature, {
      props: { client, route: { ...route, provider: "gitea", platformHost: host }, onRouteChange: vi.fn() },
    });

    const link = await screen.findByTitle("Open on forge");
    expect(link.getAttribute("href")).toBe(`http://${host}/git/acme/widgets/src/branch/main/README.md`);
  });

  it("renders source files through Pierre file contents", async () => {
    const sourceFile = {
      path: "internal/main.go",
      content: "package main\n\nfunc main() {}\n",
    };
    render(RepoBrowserFeature, {
      props: {
        client: testClient({ sourceFile }),
        route: {
          ...route,
          path: sourceFile.path,
          mode: "source",
        },
        onRouteChange: vi.fn(),
      },
    });

    const viewer = await screen.findByTestId("repo-browser-pierre-file-contents");

    expect(viewer.getAttribute("data-path")).toBe(sourceFile.path);
    expect(viewer.textContent).toContain("package main");
  });

  it("renders an empty viewer for a direct directory route without loading a blob", async () => {
    const client = testClient();
    render(RepoBrowserFeature, {
      props: {
        client,
        route: {
          ...route,
          path: "docs",
          mode: "source",
        },
        onRouteChange: vi.fn(),
      },
    });

    await screen.findByText("docs");
    expect(await screen.findByText("Select a file")).toBeTruthy();
    expect(screen.queryByTestId("repo-browser-pierre-file-contents")).toBeNull();
    expect(document.body.textContent).not.toContain("unexpected");
    expect(requestedURLs(client)).not.toContain(
      "/repo/github/acme/widgets/browser/blob?repo_path=acme%2Fwidgets&ref_type=commit&ref_sha=main-sha&path=docs",
    );
    expect(requestedURLs(client)).not.toContain(
      "/repo/github/acme/widgets/browser/history?repo_path=acme%2Fwidgets&ref_type=commit&ref_sha=main-sha&path=docs",
    );
  });

  it("resizes both side rails within usable viewer constraints across view modes", async () => {
    // The history rail only shows on a desktop-width viewport.
    vi.stubGlobal("matchMedia", (query: string) => ({
      matches: query === "(min-width: 901px)",
      media: query,
      addEventListener: () => {},
      removeEventListener: () => {},
    }));
    render(RepoBrowserFeature, {
      props: {
        client: testClient(),
        route,
        onRouteChange: vi.fn(),
      },
    });

    const history = await screen.findByLabelText("File history");
    const content = document.querySelector(".repo-browser__content") as HTMLElement | null;
    const sidebar = document.querySelector(".repo-browser__sidebar") as HTMLElement | null;
    expect(content).not.toBeNull();
    expect(sidebar).not.toBeNull();
    setReadonlyNumber(content!, "clientWidth", 1200);
    sidebar!.getBoundingClientRect = () => ({ width: Number.parseInt(sidebar!.style.width || "340", 10) }) as DOMRect;

    const filesHandle = screen.getByRole("separator", { name: "Resize file tree" });
    expect(sidebar!.getAttribute("style")).toContain("width: 340px");

    mockPointerCapture(filesHandle);
    await fireEvent.pointerDown(filesHandle, { button: 0, clientX: 200, pointerId: 1 });
    await fireEvent.pointerMove(filesHandle, { clientX: 300, pointerId: 1 });
    expect(sidebar!.getAttribute("style")).toContain("width: 440px");

    await fireEvent.pointerMove(filesHandle, { clientX: 700, pointerId: 1 });
    expect(sidebar!.getAttribute("style")).toContain(`width: ${520 - 2 * SPLIT_HANDLE_SIZE}px`);

    await fireEvent.pointerMove(filesHandle, { clientX: -100, pointerId: 1 });
    expect(sidebar!.getAttribute("style")).toContain("width: 260px");
    await fireEvent.pointerUp(filesHandle, { clientX: -100, pointerId: 1 });

    await fireEvent.keyDown(filesHandle, { key: "ArrowRight" });
    expect(sidebar!.getAttribute("style")).toContain("width: 284px");

    const historyHandle = screen.getByRole("separator", { name: "Resize file history" });
    expect(history.getAttribute("style")).toContain("width: 320px");

    mockPointerCapture(historyHandle);
    await fireEvent.pointerDown(historyHandle, { button: 0, clientX: 800, pointerId: 2 });
    await fireEvent.pointerMove(historyHandle, { clientX: 700, pointerId: 2 });
    expect(history.getAttribute("style")).toContain("width: 420px");

    await fireEvent.pointerMove(historyHandle, { clientX: 350, pointerId: 2 });
    expect(history.getAttribute("style")).toContain(`width: ${556 - 2 * SPLIT_HANDLE_SIZE}px`);

    await fireEvent.pointerMove(historyHandle, { clientX: 1200, pointerId: 2 });
    expect(history.getAttribute("style")).toContain("width: 260px");
    await fireEvent.pointerUp(historyHandle, { clientX: 1200, pointerId: 2 });

    await fireEvent.keyDown(historyHandle, { key: "ArrowLeft" });
    expect(history.getAttribute("style")).toContain("width: 284px");

    await fireEvent.click(screen.getByRole("button", { name: "Source" }));
    expect(history.getAttribute("style")).toContain("width: 284px");
    expect(sidebar!.getAttribute("style")).toContain("width: 284px");
    await fireEvent.click(screen.getByRole("button", { name: "Preview" }));
    expect(history.getAttribute("style")).toContain("width: 284px");
    expect(sidebar!.getAttribute("style")).toContain("width: 284px");
  });

  it("renders commit-pinned file contents while refs are still pending", async () => {
    const commitSha = "1234567890abcdef1234567890abcdef12345678";
    let resolveRefs!: (value: unknown) => void;
    const refsPromise = new Promise<unknown>((resolve) => {
      resolveRefs = resolve;
    });
    const base = testClient();
    const client: TestClient = {
      GET: vi.fn<RouteMethod>((path, options) => {
        const url = testURL(path, options);
        if (url === "/repo/github/acme/widgets/browser/refs?repo_path=acme%2Fwidgets") {
          return refsPromise;
        }
        if (
          url === `/repo/github/acme/widgets/browser/tree?repo_path=acme%2Fwidgets&ref_type=commit&ref_sha=${commitSha}`
        ) {
          return Promise.resolve({
            data: {
              repo,
              ref: { type: "commit", name: "", sha: commitSha, stale: false },
              entries: [{ path: "README.md", type: "blob", size: 18 }],
              truncated: false,
            },
            response: new Response(null, { status: 200 }),
          });
        }
        if (
          url ===
          `/repo/github/acme/widgets/browser/blob?repo_path=acme%2Fwidgets&ref_type=commit&ref_sha=${commitSha}&path=README.md`
        ) {
          return Promise.resolve({
            data: {
              repo,
              ref: { type: "commit", name: "", sha: commitSha, stale: false },
              blob: {
                path: "README.md",
                sha: "commit-blob-sha",
                size: 18,
                media_type: "text/markdown; charset=utf-8",
                encoding: "utf-8",
                content: "# Commit snapshot\n",
                binary: false,
                too_large: false,
              },
            },
            response: new Response(null, { status: 200 }),
          });
        }
        if (
          url ===
          `/repo/github/acme/widgets/browser/history?repo_path=acme%2Fwidgets&ref_type=commit&ref_sha=${commitSha}&path=README.md`
        ) {
          return Promise.resolve(historyResponse("README.md"));
        }
        if (
          url ===
          `/repo/github/acme/widgets/browser/last-changed?repo_path=acme%2Fwidgets&ref_type=commit&ref_sha=${commitSha}&path=README.md`
        ) {
          return Promise.resolve(lastChangedResponse(commitSha));
        }
        return base.GET(path, options);
      }),
    };
    const onRouteChange = vi.fn();
    render(RepoBrowserFeature, {
      props: {
        client,
        route: {
          ...route,
          refType: "commit",
          refName: "",
          refSHA: commitSha,
          path: undefined,
          mode: "source",
        },
        onRouteChange,
      },
    });

    expect(await screen.findByText("# Commit snapshot")).toBeTruthy();
    expect(screen.queryByText("Loading")).toBeNull();

    resolveRefs({
      data: {
        repo,
        refs: [
          { type: "branch", name: "main", sha: "main-sha", stale: false },
          { type: "tag", name: "v1.0.0", sha: "tag-sha", stale: false },
        ],
        default_ref: { type: "branch", name: "main", sha: "main-sha", stale: false },
      },
      response: new Response(null, { status: 200 }),
    });

    await waitFor(() => {
      expect(onRouteChange).toHaveBeenLastCalledWith(
        expect.objectContaining({
          refType: "commit",
          refSHA: commitSha,
          path: "README.md",
        }),
        { replace: true },
      );
    });
  });

  it("shows the refs load error in the ref picker while keeping pinned commit contents visible", async () => {
    const commitSha = "1234567890abcdef1234567890abcdef12345678";
    let failRefs = true;
    const base = testClient();
    const client: TestClient = {
      GET: vi.fn<RouteMethod>((path, options) => {
        const url = testURL(path, options);
        if (url === "/repo/github/acme/widgets/browser/refs?repo_path=acme%2Fwidgets") {
          if (failRefs) {
            return Promise.resolve({
              error: { title: "Internal Server Error", detail: "refs lookup failed" },
              response: new Response(null, { status: 500 }),
            });
          }
          return Promise.resolve({
            data: {
              repo,
              refs: [{ type: "branch", name: "main", sha: "main-sha", stale: false }],
              default_ref: { type: "branch", name: "main", sha: "main-sha", stale: false },
            },
            response: new Response(null, { status: 200 }),
          });
        }
        if (
          url === `/repo/github/acme/widgets/browser/tree?repo_path=acme%2Fwidgets&ref_type=commit&ref_sha=${commitSha}`
        ) {
          return Promise.resolve({
            data: {
              repo,
              ref: { type: "commit", name: "", sha: commitSha, stale: false },
              entries: [{ path: "README.md", type: "blob", size: 18 }],
              truncated: false,
            },
            response: new Response(null, { status: 200 }),
          });
        }
        if (
          url ===
          `/repo/github/acme/widgets/browser/blob?repo_path=acme%2Fwidgets&ref_type=commit&ref_sha=${commitSha}&path=README.md`
        ) {
          return Promise.resolve({
            data: {
              repo,
              ref: { type: "commit", name: "", sha: commitSha, stale: false },
              blob: {
                path: "README.md",
                sha: "commit-blob-sha",
                size: 18,
                media_type: "text/markdown; charset=utf-8",
                encoding: "utf-8",
                content: "# Commit snapshot\n",
                binary: false,
                too_large: false,
              },
            },
            response: new Response(null, { status: 200 }),
          });
        }
        if (
          url ===
          `/repo/github/acme/widgets/browser/history?repo_path=acme%2Fwidgets&ref_type=commit&ref_sha=${commitSha}&path=README.md`
        ) {
          return Promise.resolve(historyResponse("README.md"));
        }
        if (
          url ===
          `/repo/github/acme/widgets/browser/last-changed?repo_path=acme%2Fwidgets&ref_type=commit&ref_sha=${commitSha}&path=README.md`
        ) {
          return Promise.resolve(lastChangedResponse(commitSha));
        }
        return base.GET(path, options);
      }),
    };
    render(RepoBrowserFeature, {
      props: {
        client,
        route: {
          ...route,
          refType: "commit",
          refName: "",
          refSHA: commitSha,
          path: "README.md",
          mode: "source",
        },
        onRouteChange: vi.fn(),
      },
    });

    expect(await screen.findByText("# Commit snapshot")).toBeTruthy();

    await fireEvent.click(screen.getByRole("button", { name: /Select repository ref:/ }));
    expect((await screen.findByRole("alert")).textContent).toContain("refs lookup failed. Refresh to retry.");
    expect(screen.queryByText("No branches match")).toBeNull();

    failRefs = false;
    await fireEvent.click(screen.getByRole("button", { name: "Refresh repository" }));
    await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
    expect(await screen.findByText("# Commit snapshot")).toBeTruthy();
  });

  it("shows tree and ref truncation notices, encoding badge, Git LFS notices, and paginated history", async () => {
    const client = testClient({
      treeTruncated: true,
      refsTruncated: true,
      sourceFile: {
        path: "notes.txt",
        content: "Grüße aus Köln\n",
        encoding: "windows-1252",
      },
      historyPages: [
        {
          commits: [
            {
              sha: "c1",
              subject: "newest commit",
              body: "",
              author_name: "Alice",
              author_email: "alice@example.com",
              authored_at: "2026-06-02T00:00:00Z",
            },
            {
              sha: "c2",
              subject: "older commit",
              body: "",
              author_name: "Alice",
              author_email: "alice@example.com",
              authored_at: "2026-06-01T00:00:00Z",
            },
          ],
          has_more: true,
        },
        {
          commits: [
            {
              sha: "c3",
              subject: "initial commit",
              body: "",
              author_name: "Alice",
              author_email: "alice@example.com",
              authored_at: "2026-05-01T00:00:00Z",
            },
          ],
          has_more: false,
        },
      ],
    });
    render(RepoBrowserFeature, {
      props: {
        client,
        route: { ...route, path: "notes.txt", mode: "source" },
        onRouteChange: vi.fn(),
      },
    });

    expect(await screen.findByText(/Showing first 3 files — later folders are omitted\./)).toBeTruthy();
    expect(await screen.findByText("windows-1252")).toBeTruthy();
    const historyRail = screen.getByLabelText("File history");
    expect(within(historyRail).getByText("2+")).toBeTruthy();

    await fireEvent.click(within(historyRail).getByRole("button", { name: "Load more" }));
    expect(await within(historyRail).findByText("initial commit")).toBeTruthy();
    expect(within(historyRail).getByText("3")).toBeTruthy();
    expect(within(historyRail).queryByRole("button", { name: "Load more" })).toBeNull();

    await fireEvent.click(screen.getByRole("button", { name: /Select repository ref:/ }));
    expect(await screen.findByText(/List truncated at 2 refs/)).toBeTruthy();
  });

  it("shows a Git LFS notice with a forge link for LFS files and broken README LFS images", async () => {
    const client = testClient({
      readme: "# Demo\n\n![App screenshot](images/screen.png)\n",
      lfsAssets: ["images/screen.png"],
      sourceFile: {
        path: "images/screen.png",
        content: "version https://git-lfs.github.com/spec/v1\noid sha256:0000\nsize 123\n",
        gitLFS: true,
      },
    });
    const { container } = render(RepoBrowserFeature, {
      props: {
        client,
        route: { ...route, path: "README.md", mode: "preview" },
        onRouteChange: vi.fn(),
      },
    });

    const img = await waitFor(() => {
      const found = container.querySelector<HTMLImageElement>(".doc-markdown img");
      expect(found).toBeTruthy();
      return found!;
    });
    await fireEvent.error(img);

    expect(await screen.findByText(/App screenshot — stored in Git LFS/)).toBeTruthy();
    const markdown = container.querySelector<HTMLElement>(".doc-markdown")!;
    const inlineLink = within(markdown).getByRole("link", { name: "Open on forge" });
    expect(inlineLink.getAttribute("href")).toBe("https://github.com/acme/widgets/blob/main/images/screen.png");

    await fireEvent.click(screen.getByText("images/screen.png"));
    expect(await screen.findByText(/Stored in Git LFS — file content is not in this clone\./)).toBeTruthy();
  });
});

function scrolledHeadingIDs(scrollIntoView: ReturnType<typeof vi.fn>): string[] {
  return scrollIntoView.mock.contexts.flatMap((context) => {
    if (context instanceof HTMLElement && context.id) return [context.id];
    return [];
  });
}

function setReadonlyNumber(element: HTMLElement, property: "clientWidth", value: number): void {
  Object.defineProperty(element, property, {
    configurable: true,
    get: () => value,
  });
}

function testClient(clientOptions: TestClientOptions = {}): TestClient {
  const refs = clientOptions.refs ?? [
    { type: "branch" as const, name: "main", sha: "main-sha", stale: false },
    { type: "tag" as const, name: "v1.0.0", sha: "tag-sha", stale: false },
  ];
  return {
    GET: vi.fn<RouteMethod>(async (path, options) => {
      const url = testURL(path, options);
      const treeEntries = testTreeEntries(clientOptions);
      if (url === "/repo/github/acme/widgets/browser/refs?repo_path=acme%2Fwidgets") {
        return {
          data: {
            repo,
            refs,
            default_ref: { type: "branch", name: "main", sha: "main-sha", stale: false },
            truncated: Boolean(clientOptions.refsTruncated),
          },
          response: new Response(null, { status: 200 }),
        };
      }
      if (
        url ===
        "/repo/github/acme/widgets/browser/tree?repo_path=acme%2Fwidgets&ref_type=branch&ref_name=main&ref_sha=main-sha"
      ) {
        return {
          data: {
            repo,
            web_url: "https://github.com/acme/widgets",
            ref: { type: "branch", name: "main", sha: "main-sha", stale: false },
            entries: treeEntries,
            truncated: Boolean(clientOptions.treeTruncated),
          },
          response: new Response(null, { status: 200 }),
        };
      }
      if (
        url ===
        "/repo/github/acme/widgets/browser/tree?repo_path=acme%2Fwidgets&ref_type=branch&ref_name=main&ref_sha=main-next-sha"
      ) {
        return {
          data: {
            repo,
            ref: { type: "branch", name: "main", sha: "main-next-sha", stale: false },
            entries: treeEntries,
            truncated: false,
          },
          response: new Response(null, { status: 200 }),
        };
      }
      if (
        url ===
        "/repo/github/acme/widgets/browser/tree?repo_path=acme%2Fwidgets&ref_type=tag&ref_name=v1.0.0&ref_sha=tag-sha"
      ) {
        return {
          data: {
            repo,
            ref: { type: "tag", name: "v1.0.0", sha: "tag-sha", stale: false },
            entries: treeEntries,
            truncated: false,
          },
          response: new Response(null, { status: 200 }),
        };
      }
      if (url === lastChangedURL("main-sha", treeEntries)) {
        return lastChangedResponse("main-sha");
      }
      if (url === lastChangedURL("main-next-sha", treeEntries)) {
        return lastChangedResponse("main-next-sha");
      }
      if (url === lastChangedURL("tag-sha", treeEntries)) {
        return lastChangedResponse("tag-sha");
      }
      if (
        url ===
        "/repo/github/acme/widgets/browser/last-changed?repo_path=acme%2Fwidgets&ref_type=commit&ref_sha=main-sha&path=README.md&path=docs%2Fguide.md"
      ) {
        return {
          data: {
            repo,
            ref: { type: "branch", name: "main", sha: "main-sha", stale: false },
            commits: {},
          },
          response: new Response(null, { status: 200 }),
        };
      }
      if (
        url ===
        "/repo/github/acme/widgets/browser/last-changed?repo_path=acme%2Fwidgets&ref_type=commit&ref_sha=main-next-sha&path=README.md&path=docs%2Fguide.md"
      ) {
        return {
          data: {
            repo,
            ref: { type: "branch", name: "main", sha: "main-next-sha", stale: false },
            commits: {},
          },
          response: new Response(null, { status: 200 }),
        };
      }
      if (
        url ===
        "/repo/github/acme/widgets/browser/last-changed?repo_path=acme%2Fwidgets&ref_type=commit&ref_sha=tag-sha&path=README.md&path=docs%2Fguide.md"
      ) {
        return {
          data: {
            repo,
            ref: { type: "tag", name: "v1.0.0", sha: "tag-sha", stale: false },
            commits: {},
          },
          response: new Response(null, { status: 200 }),
        };
      }
      if (
        url ===
        "/repo/github/acme/widgets/browser/blob?repo_path=acme%2Fwidgets&ref_type=commit&ref_sha=main-sha&path=README.md"
      ) {
        if (clientOptions.readmeBlobResponse) return clientOptions.readmeBlobResponse;
        return blobResponse("README.md", clientOptions.readme ?? "[Guide](docs/guide.md#install)\n\nSee #12.\n");
      }
      if (
        url ===
        "/repo/github/acme/widgets/browser/blob?repo_path=acme%2Fwidgets&ref_type=commit&ref_sha=main-next-sha&path=README.md"
      ) {
        return blobResponse("README.md", "Updated README\n");
      }
      if (
        url ===
        "/repo/github/acme/widgets/browser/blob?repo_path=acme%2Fwidgets&ref_type=commit&ref_sha=tag-sha&path=README.md"
      ) {
        return blobResponse("README.md", "[Guide](docs/guide.md#install)\n\nSee #12.\n");
      }
      if (
        url ===
        "/repo/github/acme/widgets/browser/history?repo_path=acme%2Fwidgets&ref_type=commit&ref_sha=main-sha&path=README.md"
      ) {
        return historyResponse("README.md");
      }
      if (
        url ===
        "/repo/github/acme/widgets/browser/history?repo_path=acme%2Fwidgets&ref_type=commit&ref_sha=main-next-sha&path=README.md"
      ) {
        return historyResponse("README.md");
      }
      if (
        url ===
        "/repo/github/acme/widgets/browser/history?repo_path=acme%2Fwidgets&ref_type=commit&ref_sha=tag-sha&path=README.md"
      ) {
        return historyResponse("README.md");
      }
      if (
        url ===
        "/repo/github/acme/widgets/browser/blob?repo_path=acme%2Fwidgets&ref_type=commit&ref_sha=main-sha&path=docs%2Fguide.md"
      ) {
        return blobResponse("docs/guide.md", "# Install\n\n## Usage\n");
      }
      if (
        url ===
        "/repo/github/acme/widgets/browser/history?repo_path=acme%2Fwidgets&ref_type=commit&ref_sha=main-sha&path=docs%2Fguide.md"
      ) {
        return historyResponse("docs/guide.md");
      }
      if (clientOptions.sourceFile && url === sourceEndpointURL("blob", "main-sha", clientOptions.sourceFile.path)) {
        const file = clientOptions.sourceFile;
        const response = blobResponse(file.path, file.content);
        if (file.encoding) response.data.blob.encoding = file.encoding;
        if (file.gitLFS) response.data.blob.git_lfs = true;
        return response;
      }
      if (clientOptions.sourceFile && url === sourceEndpointURL("history", "main-sha", clientOptions.sourceFile.path)) {
        if (clientOptions.historyPages?.[0]) {
          return {
            data: {
              repo,
              ref: { type: "branch", name: "main", sha: "main-sha", stale: false },
              path: clientOptions.sourceFile.path,
              ...clientOptions.historyPages[0],
            },
            response: new Response(null, { status: 200 }),
          };
        }
        return historyResponse(clientOptions.sourceFile.path);
      }
      if (
        clientOptions.sourceFile &&
        clientOptions.historyPages?.[1] &&
        url === `${sourceEndpointURL("history", "main-sha", clientOptions.sourceFile.path)}&offset=2`
      ) {
        return {
          data: {
            repo,
            ref: { type: "branch", name: "main", sha: "main-sha", stale: false },
            path: clientOptions.sourceFile.path,
            ...clientOptions.historyPages[1],
          },
          response: new Response(null, { status: 200 }),
        };
      }
      if (clientOptions.lfsAssets) {
        for (const lfsPath of clientOptions.lfsAssets) {
          if (url === sourceEndpointURL("blob", "main-sha", lfsPath)) {
            const response = blobResponse(lfsPath, "version https://git-lfs.github.com/spec/v1\n");
            response.data.blob.git_lfs = true;
            return response;
          }
        }
      }
      return {
        error: { detail: `unexpected ${url}` },
        response: new Response(null, { status: 404 }),
      };
    }),
  };
}

function testTreeEntries(options: TestClientOptions) {
  return [
    { path: "README.md", type: "blob", size: 31 },
    { path: "docs/guide.md", type: "blob", size: 18 },
    ...(options.sourceFile
      ? [{ path: options.sourceFile.path, type: "blob", size: options.sourceFile.content.length }]
      : []),
  ];
}

function lastChangedURL(refSHA: string, entries: ReturnType<typeof testTreeEntries>): string {
  const paths = entries.map((entry) => `path=${encodeURIComponent(entry.path)}`).join("&");
  return `/repo/github/acme/widgets/browser/last-changed?repo_path=acme%2Fwidgets&ref_type=commit&ref_sha=${refSHA}&${paths}`;
}

function sourceEndpointURL(endpoint: "blob" | "history", refSHA: string, path: string): string {
  return `/repo/github/acme/widgets/browser/${endpoint}?repo_path=acme%2Fwidgets&ref_type=commit&ref_sha=${refSHA}&path=${encodeURIComponent(path)}`;
}

function testURL(path: string, options?: TestGetOptions): string {
  let url = path;
  for (const [key, value] of Object.entries(options?.params?.path ?? {})) {
    url = url.replace(`{${key}}`, encodeURIComponent(String(value)));
  }
  const query = new URLSearchParams();
  for (const [key, value] of Object.entries(options?.params?.query ?? {})) {
    if (value !== undefined) query.set(key, String(value));
  }
  const qs = query.toString();
  return qs ? `${url}?${qs}` : url;
}

function requestedURLs(client: TestClient): string[] {
  return client.GET.mock.calls.map(([path, options]) => testURL(path, options));
}

function blobResponse(path: string, content: string) {
  return {
    data: {
      repo,
      ref: { type: "branch", name: "main", sha: "main-sha", stale: false },
      blob: {
        path,
        sha: `${path}-blob-sha`,
        size: content.length,
        media_type: "text/markdown; charset=utf-8",
        encoding: "utf-8",
        content,
        binary: false,
        too_large: false,
        git_lfs: false,
      },
    },
    response: new Response(null, { status: 200 }),
  };
}

function historyResponse(path: string) {
  return {
    data: {
      repo,
      ref: { type: "branch", name: "main", sha: "main-sha", stale: false },
      path,
      commits: [],
    },
    response: new Response(null, { status: 200 }),
  };
}

function lastChangedResponse(refSHA: string) {
  return {
    data: {
      repo,
      ref: { type: "branch", name: "main", sha: refSHA, stale: false },
      commits: {},
    },
    response: new Response(null, { status: 200 }),
  };
}
