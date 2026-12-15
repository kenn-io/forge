import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { afterEach, expect, it, vi } from "vite-plus/test";
import { GeneratedProblemResponse } from "../../api/runtime.js";
import { makeGeneratedClient } from "../../testing/generated-client.js";
import { ref, addedRepos, bulkAdded } from "./add-repository-fixtures.js";
import Harness from "./AddRepositoryActionHarness.svelte";

afterEach(() => {
  cleanup();
});

const oldLink = { ...ref, name: "old-name", repoPath: "other/old-name" };
const renamed = {
  provider: "github",
  platform_host: "github.com",
  owner: "other",
  name: "new-name",
  repo_path: "other/new-name",
};

function setup(
  services: {
    bulkAddRepos?: () => Promise<unknown>;
    resolveRepoItem?: (params: { name: string }) => Promise<unknown>;
    listRepos?: () => Promise<unknown>;
    getSettings?: () => Promise<unknown>;
  },
  props: Record<string, unknown> = {},
) {
  const stores = { settings: { setConfiguredRepos: vi.fn() }, sync: { refreshSyncStatus: vi.fn() } };
  const bulkAddRepos = vi.fn(services.bulkAddRepos ?? (async () => bulkAdded));
  const resolveRepoItem = vi.fn(
    services.resolveRepoItem ?? (async () => ({ number: 77, item_type: "pr", repo_tracked: true })),
  );
  const client = makeGeneratedClient({
    SettingsService: { ...(services.getSettings && { getSettings: services.getSettings as never }) },
    RepositoriesService: {
      bulkAddRepos: bulkAddRepos as never,
      resolveRepoItem: resolveRepoItem as never,
      ...(services.listRepos && { listRepos: services.listRepos as never }),
    },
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

it("adds a renamed repository, updates configured repositories, and opens the item", async () => {
  const repos = [{ provider: "github", owner: "other", name: "new-name" }];
  const onResolved = vi.fn();
  const listRepos = vi.fn(() => new Promise<never>(() => {}));
  const { stores, bulkAddRepos } = setup(
    {
      bulkAddRepos: async () => ({ repos, added: [renamed] }),
      listRepos,
      resolveRepoItem: async (params: { name: string }) =>
        params.name === renamed.name
          ? { number: 77, item_type: "pr", repo_tracked: true }
          : { number: 77, repo_tracked: false },
    },
    { ref: oldLink, label: `Add ${oldLink.repoPath}`, onResolved },
  );

  await fireEvent.click(screen.getByRole("button", { name: `Add ${oldLink.repoPath}` }));

  await waitFor(() =>
    expect(onResolved).toHaveBeenCalledWith(
      expect.objectContaining({ itemType: "pr", repoPath: "other/new-name", number: 77 }),
    ),
  );
  expect(stores.settings.setConfiguredRepos).toHaveBeenCalledWith(repos);
  expect(stores.sync.refreshSyncStatus).toHaveBeenCalled();
  await waitFor(() => expect(listRepos).toHaveBeenCalled());
  expect(bulkAddRepos).toHaveBeenCalledWith(
    {
      repos: [
        { provider: "github", host: "github.com", owner: "other", name: oldLink.name, repo_path: oldLink.repoPath },
      ],
    },
    expect.anything(),
  );
});

it("opens an already configured repository through its old name", async () => {
  const onResolved = vi.fn();
  setup(
    {
      bulkAddRepos: async () => ({
        repos: [{ provider: "github", owner: "other", name: "new-name" }],
        added: [],
        resolved: [renamed],
      }),
      resolveRepoItem: async ({ name }) =>
        name === renamed.name
          ? { number: 77, item_type: "pr", repo_tracked: true }
          : { number: 77, repo_tracked: false },
    },
    { ref: oldLink, onResolved },
  );

  await fireEvent.click(screen.getByRole("button", { name: "Add other/repo" }));
  await waitFor(() =>
    expect(onResolved).toHaveBeenCalledWith(expect.objectContaining({ repoPath: "other/new-name", number: 77 })),
  );
});

it("refreshes repositories and sync status when the action unmounts during an add", async () => {
  const stores = { settings: { setConfiguredRepos: vi.fn() }, sync: { refreshSyncStatus: vi.fn() } };
  const release = Promise.withResolvers<void>();
  const bulkAddRepos = vi.fn(async () => {
    await release.promise;
    return bulkAdded;
  });
  const listRepos = vi.fn(async () => []);
  const client = makeGeneratedClient({
    RepositoriesService: { bulkAddRepos: bulkAddRepos as never, listRepos: listRepos as never },
  });
  render(Harness, { props: { client, stores, offer: ref } });

  await fireEvent.click(await screen.findByRole("button", { name: "Add and open" }));
  await waitFor(() => expect(bulkAddRepos).toHaveBeenCalledTimes(1));
  await fireEvent.click(screen.getByRole("button", { name: "Close" }));
  release.resolve();

  await waitFor(() => expect(stores.settings.setConfiguredRepos).toHaveBeenCalledWith(addedRepos));
  expect(stores.sync.refreshSyncStatus).toHaveBeenCalled();
  await waitFor(() => expect(listRepos).toHaveBeenCalled());
});

it("shows why an add failed, and the add button adds again before opening", async () => {
  const onResolved = vi.fn();
  const { bulkAddRepos } = setup({ bulkAddRepos: async () => badRequest("repository not found") }, { onResolved });

  await fireEvent.click(screen.getByRole("button", { name: "Add other/repo" }));

  expect((await screen.findByRole("alert")).textContent).toContain("repository not found");
  expect(onResolved).not.toHaveBeenCalled();
  bulkAddRepos.mockResolvedValue(bulkAdded);
  await fireEvent.click(screen.getByRole("button", { name: "Add other/repo" }));
  await waitFor(() => expect(onResolved).toHaveBeenCalledTimes(1));
  expect(bulkAddRepos).toHaveBeenCalledTimes(2);
});

it("shows the lookup error after adding and opens the item without adding again", async () => {
  const onResolved = vi.fn();
  const { bulkAddRepos, resolveRepoItem } = setup(
    {
      bulkAddRepos: async () => {
        throw new TypeError("response lost after commit");
      },
      getSettings: async () => ({
        repos: [{ ...addedRepos[0], platform_host: "github.com", repo_path: "other/repo" }],
      }),
      resolveRepoItem: async () => {
        throw new Error("lookup failed");
      },
    },
    { onResolved },
  );

  await fireEvent.click(screen.getByRole("button", { name: "Add other/repo" }));

  await screen.findByRole("alert");
  expect(screen.getByText("other/repo was added.")).toBeTruthy();
  expect(screen.queryByText("other/repo isn't in Forge yet.")).toBeNull();
  expect(resolveRepoItem).toHaveBeenCalledTimes(1);
  expect(onResolved).not.toHaveBeenCalled();
  resolveRepoItem.mockResolvedValue({ number: 77, item_type: "pr", repo_tracked: true });
  await fireEvent.click(screen.getByRole("button", { name: "Open" }));
  await waitFor(() => expect(onResolved).toHaveBeenCalledTimes(1));
  expect(screen.queryByRole("alert")).toBeNull();
  expect(bulkAddRepos).toHaveBeenCalledTimes(1);
});
