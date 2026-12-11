import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { afterEach, expect, it, vi } from "vite-plus/test";
import { GeneratedProblemResponse } from "../../api/runtime.js";
import { makeGeneratedClient } from "../../testing/generated-client.js";
import Harness from "./AddRepositoryActionHarness.svelte";

afterEach(cleanup);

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

function setup(
  services: { bulkAddRepos?: () => Promise<unknown>; resolveRepoItem?: () => Promise<unknown> },
  props: Record<string, unknown> = {},
) {
  const stores = { settings: { setConfiguredRepos: vi.fn() }, sync: { refreshSyncStatus: vi.fn() } };
  const bulkAddRepos = vi.fn(services.bulkAddRepos ?? (async () => ({ repos: addedRepos })));
  const resolveRepoItem = vi.fn(
    services.resolveRepoItem ?? (async () => ({ number: 77, item_type: "pr", repo_tracked: true })),
  );
  const client = makeGeneratedClient({
    RepositoriesService: { bulkAddRepos: bulkAddRepos as never, resolveRepoItem: resolveRepoItem as never },
  });
  render(Harness, {
    props: {
      client,
      stores,
      ref,
      message: "other/repo isn't in Forge yet.",
      label: "Add other/repo",
      onResolved: vi.fn(),
      ...props,
    },
  });
  return { stores, bulkAddRepos, resolveRepoItem };
}

function badRequest(detail: string): never {
  const problem = { status: 400, code: "badRequest" as const, title: "Bad Request", detail };
  throw new GeneratedProblemResponse(problem, Response.json(problem, { status: 400 }));
}

it("adds the repository, updates the configured repositories, and opens the item", async () => {
  const onResolved = vi.fn();
  const { stores } = setup({}, { onResolved });

  await fireEvent.click(screen.getByRole("button", { name: "Add other/repo" }));

  await waitFor(() =>
    expect(onResolved).toHaveBeenCalledWith(
      expect.objectContaining({ itemType: "pr", repoPath: "other/repo", number: 77 }),
    ),
  );
  expect(stores.settings.setConfiguredRepos).toHaveBeenCalledWith(addedRepos);
  expect(stores.sync.refreshSyncStatus).toHaveBeenCalled();
});

it("shows why an add failed, and Retry adds again before opening", async () => {
  const onResolved = vi.fn();
  const { bulkAddRepos, resolveRepoItem } = setup(
    { bulkAddRepos: async () => badRequest("repository not found") },
    { onResolved },
  );

  await fireEvent.click(screen.getByRole("button", { name: "Add other/repo" }));

  await screen.findByRole("alert");
  expect(resolveRepoItem).not.toHaveBeenCalled();
  bulkAddRepos.mockResolvedValue({ repos: addedRepos });
  await fireEvent.click(screen.getByRole("button", { name: "Retry" }));
  await waitFor(() => expect(onResolved).toHaveBeenCalledTimes(1));
  expect(bulkAddRepos).toHaveBeenCalledTimes(2);
});

it("opens the item once sync has the added repository", async () => {
  const onResolved = vi.fn();
  const { bulkAddRepos, resolveRepoItem } = setup(
    { resolveRepoItem: async () => ({ number: 77, repo_tracked: false }) },
    { onResolved },
  );

  await fireEvent.click(screen.getByRole("button", { name: "Add other/repo" }));

  await waitFor(() => expect(resolveRepoItem).toHaveBeenCalledTimes(1));
  resolveRepoItem.mockResolvedValue({ number: 77, item_type: "pr", repo_tracked: true });
  await waitFor(() => expect(onResolved).toHaveBeenCalledTimes(1), { timeout: 3000 });
  expect(screen.queryByRole("alert")).toBeNull();
  expect(bulkAddRepos).toHaveBeenCalledTimes(1);
});

it.each([
  ["a typed reference", ref, "Open on GitHub"],
  ["an untyped reference", { ...ref, itemType: undefined }, null],
])("offers the provider page in the dialog only for %s", async (_label, offered, providerButton) => {
  setup({}, { offer: offered });

  await screen.findByRole("button", { name: "Add and open" });
  if (providerButton) expect(screen.getByRole("button", { name: providerButton })).toBeTruthy();
  else expect(screen.queryByRole("button", { name: /^Open on/ })).toBeNull();
  await fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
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
  await fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
  finishAdd({ repos: addedRepos });

  await waitFor(() => expect(stores.settings.setConfiguredRepos).toHaveBeenCalledWith(addedRepos));
  expect(stores.sync.refreshSyncStatus).toHaveBeenCalled();
  expect(listRepos).toHaveBeenCalled();
});
