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
    platformHost?: string;
  } = {},
) {
  render(Harness, {
    props: {
      client: extra.client ?? makeGeneratedClient({}),
      ...(extra.onNavigate ? { onNavigate: extra.onNavigate } : {}),
      stores: { settings: { setConfiguredRepos: vi.fn() }, sync: { refreshSyncStatus: vi.fn() } },
      offer: {
        provider: extra.provider ?? "github",
        platformHost: extra.platformHost ?? (extra.provider === "bitbucket" ? "bitbucket.org" : "github.com"),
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

it("opens the original HTTP Gitea item link including its fragment", async () => {
  const open = vi.fn();
  vi.stubGlobal("open", open);
  const url = "http://gitea.example:3000/acme/widget/issues/7#issuecomment-123";
  renderOffer(url, "issue", { provider: "gitea", platformHost: "gitea.example:3000" });

  await fireEvent.click(screen.getByRole("button", { name: "Open on Gitea" }));
  expect(open).toHaveBeenCalledWith(url, "_blank", "noopener,noreferrer");
});

it.each([
  {
    url: "https://github.com/acme/widget/issues/7#issuecomment-123",
    expected: "https://github.com/acme/widget/issues/7#issuecomment-123",
    itemType: "issue",
    provider: "github",
  },
  {
    url: "javascript:alert(1)#x",
    expected: "https://github.com/acme/widget/issues/7",
    itemType: "issue",
    provider: "github",
  },
  {
    url: "https://evil.example/acme/widget/issues/7#issuecomment-123",
    expected: "https://github.com/acme/widget/issues/7",
    itemType: "issue",
    provider: "github",
  },
  { url: undefined, expected: "https://github.com/acme/widget/issues/7", itemType: "none", provider: "github" },
  { url: undefined, expected: undefined, itemType: "none", provider: "bitbucket" },
] as const)(
  "offers the appropriate provider page for $provider $url",
  async ({ url, expected, itemType, provider }) => {
    const open = vi.fn();
    vi.stubGlobal("open", open);
    renderOffer(url, itemType, { provider });

    if (expected !== undefined) {
      await fireEvent.click(screen.getByRole("button", { name: "Open on GitHub" }));
      expect(open).toHaveBeenCalledWith(expected, "_blank", "noopener,noreferrer");
    } else {
      await screen.findByRole("button", { name: "Add and open" });
      expect(screen.queryByRole("button", { name: /^Open on/ })).toBeNull();
    }
  },
);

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

const ref = {
  provider: "github",
  platformHost: "github.com",
  owner: "other",
  name: "repo",
  repoPath: "other/repo",
  number: 77,
  itemType: "pr" as const,
};
const addedRepos = [{ provider: "github", owner: "other", name: "repo" }];
const bulkAdded = {
  repos: addedRepos,
  added: [{ provider: "github", platform_host: "github.com", owner: "other", name: "repo", repo_path: "other/repo" }],
};

it.each([
  { label: "the response names the repository", added: bulkAdded.added },
  { label: "recovery returns no repository details", added: [] },
])("labels the dismiss button Close when opening fails and $label", async ({ added }) => {
  const stores = { settings: { setConfiguredRepos: vi.fn() }, sync: { refreshSyncStatus: vi.fn() } };
  const client = makeGeneratedClient({
    RepositoriesService: {
      bulkAddRepos: (async () => ({ ...bulkAdded, added })) as never,
      listRepos: (async () => []) as never,
      resolveRepoItem: (async () => ({ number: 77, repo_tracked: false })) as never,
    },
  });
  render(Harness, { props: { client, stores, offer: ref } });

  expect(screen.getByRole("button", { name: "Cancel" })).toBeTruthy();
  await fireEvent.click(await screen.findByRole("button", { name: "Add and open" }));

  await screen.findByRole("alert");
  expect(screen.queryByRole("button", { name: "Cancel" })).toBeNull();
  expect(screen.getByRole("button", { name: "Close" })).toBeTruthy();
});

it("refreshes configured repositories, sync status, and the catalog when the dialog closes during a successful add", async () => {
  let finishAdd!: (value: unknown) => void;
  const stores = { settings: { setConfiguredRepos: vi.fn() }, sync: { refreshSyncStatus: vi.fn() } };
  const bulkAddRepos = vi.fn(() => new Promise((resolve) => (finishAdd = resolve)));
  const listRepos = vi.fn(async () => []);
  const client = makeGeneratedClient({
    RepositoriesService: { bulkAddRepos: bulkAddRepos as never, listRepos: listRepos as never },
  });
  render(Harness, { props: { client, stores, offer: ref } });

  await fireEvent.click(await screen.findByRole("button", { name: "Add and open" }));
  await waitFor(() => expect(bulkAddRepos).toHaveBeenCalledTimes(1));
  expect(screen.queryByRole("button", { name: "Cancel" })).toBeNull();
  await fireEvent.click(screen.getByRole("button", { name: "Close" }));
  finishAdd(bulkAdded);

  await waitFor(() => expect(stores.settings.setConfiguredRepos).toHaveBeenCalledWith(addedRepos));
  expect(stores.sync.refreshSyncStatus).toHaveBeenCalled();
  expect(listRepos).toHaveBeenCalled();
});
