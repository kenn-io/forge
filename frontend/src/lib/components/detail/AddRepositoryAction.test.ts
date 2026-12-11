import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { afterEach, expect, it, vi } from "vite-plus/test";
import { GeneratedProblemResponse } from "../../api/runtime.js";
import { makeGeneratedClient } from "../../testing/generated-client.js";
import Harness from "./AddRepositoryActionHarness.svelte";

afterEach(() => {
  cleanup();
  vi.useRealTimers();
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
const oldLink = { ...ref, name: "old-name", repoPath: "other/old-name" };
const renamed = {
  provider: "github",
  platform_host: "github.com",
  owner: "other",
  name: "new-name",
  repo_path: "other/new-name",
};

function setup(
  services: { bulkAddRepos?: () => Promise<unknown>; resolveRepoItem?: (params: { name: string }) => Promise<unknown> },
  props: Record<string, unknown> = {},
) {
  const stores = { settings: { setConfiguredRepos: vi.fn() }, sync: { refreshSyncStatus: vi.fn() } };
  const bulkAddRepos = vi.fn(services.bulkAddRepos ?? (async () => bulkAdded));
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

it.each([
  { label: "repository", input: ref, repos: addedRepos, added: bulkAdded.added, expected: "other/repo" },
  {
    label: "renamed repository with concurrent additions",
    input: oldLink,
    repos: [
      { provider: "github", owner: "team", name: "concurrent" },
      { provider: "github", owner: "team", name: "other-concurrent" },
      { provider: "github", owner: "other", name: "new-name" },
    ],
    added: [renamed],
    expected: "other/new-name",
  },
])(
  "adds the $label, updates configured repositories, and opens the item",
  async ({ input, repos, added, expected }) => {
    const onResolved = vi.fn();
    const { stores, bulkAddRepos, resolveRepoItem } = setup(
      {
        bulkAddRepos: async () => ({ repos, added }),
        resolveRepoItem: async (params: { name: string }) =>
          params.name === added[0]!.name
            ? { number: 77, item_type: "pr", repo_tracked: true }
            : { number: 77, repo_tracked: false },
      },
      { ref: input, label: `Add ${input.repoPath}`, onResolved },
    );

    await fireEvent.click(screen.getByRole("button", { name: `Add ${input.repoPath}` }));

    await waitFor(() =>
      expect(onResolved).toHaveBeenCalledWith(
        expect.objectContaining({ itemType: "pr", repoPath: expected, number: 77 }),
      ),
    );
    expect(stores.settings.setConfiguredRepos).toHaveBeenCalledWith(repos);
    expect(stores.sync.refreshSyncStatus).toHaveBeenCalled();
    expect(resolveRepoItem).toHaveBeenCalledWith(
      expect.objectContaining({ owner: "other", name: added[0]!.name }),
      expect.anything(),
      expect.anything(),
    );
    expect(bulkAddRepos).toHaveBeenCalledWith(
      {
        repos: [
          { provider: "github", host: "github.com", owner: "other", name: input.name, repo_path: input.repoPath },
        ],
      },
      expect.anything(),
    );
  },
);

it("shows why an add failed, and Retry adds again before opening", async () => {
  const onResolved = vi.fn();
  const { bulkAddRepos, resolveRepoItem } = setup(
    { bulkAddRepos: async () => badRequest("repository not found") },
    { onResolved },
  );

  await fireEvent.click(screen.getByRole("button", { name: "Add other/repo" }));

  await screen.findByRole("alert");
  expect(resolveRepoItem).not.toHaveBeenCalled();
  bulkAddRepos.mockResolvedValue(bulkAdded);
  await fireEvent.click(screen.getByRole("button", { name: "Retry" }));
  await waitFor(() => expect(onResolved).toHaveBeenCalledTimes(1));
  expect(bulkAddRepos).toHaveBeenCalledTimes(2);
});

it("shows the lookup error after an add and Retry opens the item without adding again", async () => {
  const onResolved = vi.fn();
  const { bulkAddRepos, resolveRepoItem } = setup(
    { resolveRepoItem: async () => ({ number: 77, repo_tracked: false }) },
    { onResolved },
  );

  await fireEvent.click(screen.getByRole("button", { name: "Add other/repo" }));

  await screen.findByRole("alert");
  expect(screen.getByText("other/repo was added.")).toBeTruthy();
  expect(screen.queryByText("other/repo isn't in Forge yet.")).toBeNull();
  expect(resolveRepoItem).toHaveBeenCalledTimes(1);
  expect(onResolved).not.toHaveBeenCalled();
  resolveRepoItem.mockResolvedValue({ number: 77, item_type: "pr", repo_tracked: true });
  await fireEvent.click(screen.getByRole("button", { name: "Retry" }));
  await waitFor(() => expect(onResolved).toHaveBeenCalledTimes(1));
  expect(screen.queryByRole("alert")).toBeNull();
  expect(bulkAddRepos).toHaveBeenCalledTimes(1);
});

it("labels the dialog's dismiss button Close once the repository was added but opening failed", async () => {
  const stores = { settings: { setConfiguredRepos: vi.fn() }, sync: { refreshSyncStatus: vi.fn() } };
  const client = makeGeneratedClient({
    RepositoriesService: {
      bulkAddRepos: (async () => bulkAdded) as never,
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

it("Retry adds again when a recovered add reported no repository, then opens the current name", async () => {
  const onResolved = vi.fn();
  const { bulkAddRepos, resolveRepoItem } = setup(
    {
      bulkAddRepos: async () => ({ repos: addedRepos, added: [] }),
      resolveRepoItem: async (params) =>
        params.name === renamed.name
          ? { number: 77, item_type: "pr", repo_tracked: true }
          : { number: 77, repo_tracked: false },
    },
    { onResolved, ref: oldLink },
  );

  await fireEvent.click(screen.getByRole("button", { name: "Add other/repo" }));

  await screen.findByRole("alert");
  bulkAddRepos.mockResolvedValue({ repos: addedRepos, added: [renamed] });
  await fireEvent.click(screen.getByRole("button", { name: "Retry" }));
  await waitFor(() => expect(onResolved).toHaveBeenCalledTimes(1));
  expect(bulkAddRepos).toHaveBeenCalledTimes(2);
  expect(resolveRepoItem.mock.lastCall?.[0]).toEqual(expect.objectContaining({ name: renamed.name }));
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
