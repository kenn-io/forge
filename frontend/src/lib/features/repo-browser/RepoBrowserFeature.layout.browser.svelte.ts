import { describe, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { render } from "vitest-browser-svelte";

import "../../../app.css";
import type { GeneratedClient } from "../../api/generated-api.js";
import RepoBrowserFeature from "./RepoBrowserFeatureTestHarness.svelte";

const route = {
  mode: "source" as const,
  name: "widgets",
  owner: "acme",
  page: "repo-browser" as const,
  platformHost: "github.com",
  provider: "github",
  repoPath: "acme/widgets",
};

function testClient(): GeneratedClient {
  const repo = {
    name: "widgets",
    owner: "acme",
    platform: "github",
    platform_host: "github.com",
    repo_path: "acme/widgets",
  };
  const ref = { type: "branch", name: "main", sha: "main-sha", stale: false };
  return {
    GET: vi.fn(async (path: string) => {
      if (path.endsWith("/browser/refs")) {
        return { data: { repo, refs: [ref], default_ref: ref }, response: new Response(null, { status: 200 }) };
      }
      if (path.endsWith("/browser/tree")) {
        return { data: { repo, ref, entries: [], truncated: false }, response: new Response(null, { status: 200 }) };
      }
      if (path.endsWith("/browser/last-changed")) {
        return { data: { repo, ref, commits: {} }, response: new Response(null, { status: 200 }) };
      }
      throw new Error(`unexpected GET ${path}`);
    }),
  } as unknown as GeneratedClient;
}

describe("repository browser responsive rails", () => {
  it("reserves the visible history rail above the 900px breakpoint", async () => {
    await page.viewport(940, 700);
    await render(RepoBrowserFeature, {
      props: {
        client: testClient(),
        route,
        onRouteChange: vi.fn(),
      },
    });

    const content = document.querySelector<HTMLElement>(".repo-browser__content");
    expect(content).not.toBeNull();
    Object.defineProperty(content!, "clientWidth", { configurable: true, value: 940 });
    window.dispatchEvent(new Event("resize"));

    await vi.waitFor(() => {
      const sidebar = document.querySelector<HTMLElement>(".repo-browser__sidebar");
      expect(sidebar?.style.width).toBe("260px");
    });
    await expect.element(page.getByRole("separator", { name: "Resize file history" })).toBeVisible();
  });

  it("lists a file whose name is not UTF-8 and explains why it cannot be opened", async () => {
    await page.viewport(1100, 420);
    const unavailable = "caf\u0000\\xE9.md";
    const repo = { name: "widgets", owner: "acme", platform: "github", platform_host: "github.com" };
    const ref = { type: "branch", name: "main", sha: "main-sha", stale: false };
    const base = testClient();
    const client = {
      GET: vi.fn(async (path: string) => {
        if (!path.endsWith("/browser/tree")) return (base as unknown as { GET: (path: string) => unknown }).GET(path);
        const entries = [{ path: unavailable, type: "unavailable", size: 4 }];
        return { data: { repo, ref, entries, truncated: false }, response: new Response(null, { status: 200 }) };
      }),
    } as unknown as GeneratedClient;
    const container = document.createElement("div");
    container.style.display = "flex";
    container.style.flexDirection = "column";
    container.style.height = "420px";
    document.body.append(container);

    try {
      await render(RepoBrowserFeature, { target: container, props: { client, route, onRouteChange: vi.fn() } });
      await page.getByRole("treeitem", { name: /caf.*xE9\.md/ }).click();
      await expect.element(page.getByText("File name is not valid UTF-8, so this file cannot be opened")).toBeVisible();
    } finally {
      container.remove();
    }
  });

  it("fetches last-changed commits only for visible rows and updates decorations in place while scrolling", async () => {
    await page.viewport(1100, 420);
    const repo = {
      name: "widgets",
      owner: "acme",
      platform: "github",
      platform_host: "github.com",
      repo_path: "acme/widgets",
    };
    const ref = { type: "branch", name: "main", sha: "main-sha", stale: false };
    const entries = [
      { path: "README.md", type: "blob", size: 12 },
      ...Array.from({ length: 80 }, (_, index) => ({
        path: `src/file-${String(index).padStart(2, "0")}.ts`,
        type: "blob",
        size: 30,
      })),
    ];
    const requestedLastChangedBatches: string[][] = [];
    const client = {
      GET: vi.fn(async (path: string, options?: { params?: { query?: Record<string, unknown> } }) => {
        if (path.endsWith("/browser/refs")) {
          return { data: { repo, refs: [ref], default_ref: ref }, response: new Response(null, { status: 200 }) };
        }
        if (path.endsWith("/browser/tree")) {
          return { data: { repo, ref, entries, truncated: false }, response: new Response(null, { status: 200 }) };
        }
        if (path.endsWith("/browser/blob")) {
          const requestedPath = String(options?.params?.query?.path ?? "README.md");
          return {
            data: {
              repo,
              ref,
              blob: {
                path: requestedPath,
                sha: "blob-sha",
                size: 12,
                media_type: "text/plain; charset=utf-8",
                encoding: "utf-8",
                content: "# Widgets\n",
                binary: false,
                too_large: false,
              },
            },
            response: new Response(null, { status: 200 }),
          };
        }
        if (path.endsWith("/browser/history")) {
          const requestedPath = String(options?.params?.query?.path ?? "README.md");
          return {
            data: { repo, ref, path: requestedPath, commits: [] },
            response: new Response(null, { status: 200 }),
          };
        }
        if (path.endsWith("/browser/last-changed")) {
          const raw = options?.params?.query?.path;
          const batch = Array.isArray(raw) ? raw.map(String) : raw ? [String(raw)] : [];
          requestedLastChangedBatches.push(batch);
          return {
            data: {
              repo,
              ref,
              commits: Object.fromEntries(
                batch.map((filePath) => [
                  filePath,
                  {
                    sha: "abcdef0123456789abcdef0123456789abcdef01",
                    subject: `update ${filePath}`,
                    body: "",
                    author_name: "Alice",
                    author_email: "alice@example.com",
                    authored_at: "2026-06-01T00:00:00Z",
                  },
                ]),
              ),
            },
            response: new Response(null, { status: 200 }),
          };
        }
        throw new Error(`unexpected GET ${path}`);
      }),
    } as unknown as GeneratedClient;

    const container = document.createElement("div");
    container.style.display = "flex";
    container.style.flexDirection = "column";
    container.style.height = "420px";
    container.style.width = "1100px";
    document.body.append(container);

    try {
      await render(RepoBrowserFeature, {
        target: container,
        props: {
          client,
          route: { ...route, path: "README.md" },
          onRouteChange: vi.fn(),
        },
      });

      const host = container.querySelector<HTMLElement>(".diff-file-tree");
      if (!host) throw new Error("missing tree host");
      const root = host.shadowRoot;
      if (!root) throw new Error("missing tree shadow root");

      await vi.waitFor(() => {
        expect(requestedLastChangedBatches.length).toBeGreaterThan(0);
        const firstRowAge = root.querySelector<HTMLElement>(
          '[data-item-path="src/file-00.ts"] [data-item-section="decoration"] > span',
        );
        expect(firstRowAge?.textContent?.length).toBeGreaterThan(0);
      });

      // Only visible rows were requested, never the offscreen tail of the tree.
      const initialRequested = new Set(requestedLastChangedBatches.flat());
      expect(initialRequested.size).toBeLessThan(entries.length);
      expect(initialRequested.has("src/file-79.ts")).toBe(false);
      expect(root.querySelectorAll("[data-item-type='file']").length).toBeLessThan(entries.length);

      // Scrolling to the bottom requests last-changed for the newly visible rows and decorates them in place.
      const scrollEl = root.querySelector<HTMLElement>("[data-file-tree-virtualized-scroll='true']");
      if (!scrollEl) throw new Error("missing scroll container");
      scrollEl.scrollTop = scrollEl.scrollHeight;
      scrollEl.dispatchEvent(new Event("scroll"));
      const scrolledTop = scrollEl.scrollTop;
      expect(scrolledTop).toBeGreaterThan(0);

      await vi.waitFor(() => {
        expect(requestedLastChangedBatches.flat()).toContain("src/file-79.ts");
      });
      await vi.waitFor(() => {
        const tailAge = root.querySelector<HTMLElement>(
          '[data-item-path="src/file-79.ts"] [data-item-section="decoration"] > span',
        );
        expect(tailAge?.textContent?.length).toBeGreaterThan(0);
      });
      expect(root.querySelector("[data-file-tree-virtualized-scroll='true']")).toBe(scrollEl);
      expect(scrollEl.scrollTop).toBe(scrolledTop);
    } finally {
      container.remove();
    }
  });
});
