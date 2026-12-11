import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { afterEach, expect, it, vi } from "vite-plus/test";
import { makeGeneratedClient } from "../../testing/generated-client.js";
import Harness from "./AddRepositoryActionHarness.svelte";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

function renderOffer(
  externalUrl: string | undefined,
  itemType: "issue" | "none" = "issue",
  extra: {
    client?: ReturnType<typeof makeGeneratedClient>;
    onNavigate?: (item: unknown) => void;
    provider?: string;
  } = {},
) {
  render(Harness, {
    props: {
      client: extra.client ?? makeGeneratedClient({}),
      ...(extra.onNavigate ? { onNavigate: extra.onNavigate } : {}),
      stores: { settings: { setConfiguredRepos: vi.fn() }, sync: { refreshSyncStatus: vi.fn() } },
      offer: {
        provider: extra.provider ?? "github",
        platformHost: extra.provider === "bitbucket" ? "bitbucket.org" : "github.com",
        owner: "acme",
        name: "widget",
        repoPath: "acme/widget",
        number: 7,
        itemType: itemType === "none" ? undefined : itemType,
        externalUrl,
      },
    },
  });
}

it.each([
  {
    url: "https://github.com/acme/widget/issues/7#issuecomment-123",
    expected: "https://github.com/acme/widget/issues/7#issuecomment-123",
    itemType: "issue",
  },
  { url: "javascript:alert(1)#x", expected: "https://github.com/acme/widget/issues/7", itemType: "issue" },
  {
    url: "https://evil.example/acme/widget/issues/7#issuecomment-123",
    expected: "https://github.com/acme/widget/issues/7",
    itemType: "issue",
  },
  { url: undefined, expected: "https://github.com/acme/widget/issues/7", itemType: "none" },
] as const)("offers the appropriate provider page for $url", async ({ url, expected, itemType }) => {
  const open = vi.fn();
  vi.stubGlobal("open", open);
  renderOffer(url, itemType);

  if (expected) {
    await fireEvent.click(screen.getByRole("button", { name: "Open on GitHub" }));
    expect(open).toHaveBeenCalledWith(expected, "_blank", "noopener,noreferrer");
  } else {
    await screen.findByRole("button", { name: "Add and open" });
    expect(screen.queryByRole("button", { name: /^Open on/ })).toBeNull();
  }
});

it("offers no provider page for an untyped Bitbucket reference", async () => {
  renderOffer(undefined, "none", { provider: "bitbucket" });

  await screen.findByRole("button", { name: "Add and open" });
  expect(screen.queryByRole("button", { name: /^Open on/ })).toBeNull();
});

function addingClient(release: Promise<void>) {
  return makeGeneratedClient({
    RepositoriesService: {
      bulkAddRepos: (async () => {
        await release;
        return {
          repos: [{ provider: "github", owner: "acme", name: "widget" }],
          added: [
            {
              provider: "github",
              platform_host: "github.com",
              owner: "acme",
              name: "widget",
              repo_path: "acme/widget",
            },
          ],
        };
      }) as never,
      resolveRepoItem: (async () => ({ number: 7, item_type: "issue", repo_tracked: true })) as never,
    },
  });
}

it.each([false, true])("opens the added item unless the user navigated away: %s", async (navigated) => {
  let finish: () => void = () => {};
  const release = new Promise<void>((resolve) => {
    finish = resolve;
  });
  const onNavigate = vi.fn();
  renderOffer(undefined, "issue", { client: addingClient(release), onNavigate });

  await fireEvent.click(screen.getByRole("button", { name: "Add and open" }));
  await screen.findByRole("button", { name: "Adding…" });
  if (navigated) window.dispatchEvent(new PopStateEvent("popstate"));
  finish();

  await waitFor(() => expect(screen.queryByRole("button", { name: "Adding…" })).toBeNull());
  expect(onNavigate).toHaveBeenCalledTimes(navigated ? 0 : 1);
});
