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
  extra: { client?: ReturnType<typeof makeGeneratedClient>; onNavigate?: (item: unknown) => void } = {},
) {
  render(Harness, {
    props: {
      client: extra.client ?? makeGeneratedClient({}),
      onNavigate: extra.onNavigate,
      stores: { settings: { setConfiguredRepos: vi.fn() }, sync: { refreshSyncStatus: vi.fn() } },
      offer: {
        provider: "github",
        platformHost: "github.com",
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

it("opens the provider at the comment a reference points to", async () => {
  const open = vi.fn();
  vi.stubGlobal("open", open);
  const url = "https://github.com/acme/widget/issues/7#issuecomment-123";
  renderOffer(url);

  await fireEvent.click(screen.getByRole("button", { name: "Open on GitHub" }));

  expect(open).toHaveBeenCalledWith(url, "_blank", "noopener,noreferrer");
});

it.each(["javascript:alert(1)#x", "https://evil.example/acme/widget/issues/7#issuecomment-123"])(
  "opens the item's own provider page instead of a link elsewhere: %s",
  async (url) => {
    const open = vi.fn();
    vi.stubGlobal("open", open);
    renderOffer(url);

    await fireEvent.click(screen.getByRole("button", { name: "Open on GitHub" }));

    expect(open).toHaveBeenCalledWith("https://github.com/acme/widget/issues/7", "_blank", "noopener,noreferrer");
  },
);

it("offers no provider page for a reference whose item type is unknown", async () => {
  renderOffer(undefined, "none");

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

it("opens the item once the repository is added", async () => {
  const onNavigate = vi.fn();
  renderOffer(undefined, "issue", { client: addingClient(Promise.resolve()), onNavigate });

  await fireEvent.click(screen.getByRole("button", { name: "Add and open" }));

  await waitFor(() => expect(onNavigate).toHaveBeenCalledTimes(1));
});

it("closes without opening the item when the user navigates away while the repository is being added", async () => {
  let finish: () => void = () => {};
  const release = new Promise<void>((resolve) => {
    finish = resolve;
  });
  const onNavigate = vi.fn();
  renderOffer(undefined, "issue", { client: addingClient(release), onNavigate });

  await fireEvent.click(screen.getByRole("button", { name: "Add and open" }));
  await screen.findByRole("button", { name: "Adding…" });
  window.dispatchEvent(new PopStateEvent("popstate"));
  finish();

  await waitFor(() => expect(screen.queryByRole("button", { name: "Adding…" })).toBeNull());
  expect(onNavigate).not.toHaveBeenCalled();
});
