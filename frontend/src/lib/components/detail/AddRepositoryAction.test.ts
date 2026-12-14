import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { afterEach, expect, it, vi } from "vite-plus/test";
import { GeneratedProblemResponse } from "../../api/runtime.js";
import { makeGeneratedClient } from "../../testing/generated-client.js";
import { ref, addedRepos, bulkAdded } from "./add-repository-fixtures.js";
import Harness from "./AddRepositoryActionHarness.svelte";

afterEach(() => {
  cleanup();
  vi.useRealTimers();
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
  },
  props: Record<string, unknown> = {},
) {
  const stores = { settings: { setConfiguredRepos: vi.fn() }, sync: { refreshSyncStatus: vi.fn() } };
  const bulkAddRepos = vi.fn(services.bulkAddRepos ?? (async () => bulkAdded));
  const resolveRepoItem = vi.fn(
    services.resolveRepoItem ?? (async () => ({ number: 77, item_type: "pr", repo_tracked: true })),
  );
  const client = makeGeneratedClient({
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

it("shows why an add failed, and the add button adds again before opening", async () => {
  const onResolved = vi.fn();
  const { bulkAddRepos, resolveRepoItem } = setup(
    { bulkAddRepos: async () => badRequest("repository not found") },
    { onResolved },
  );
  resolveRepoItem.mockResolvedValueOnce({ number: 77, repo_tracked: false });

  await fireEvent.click(screen.getByRole("button", { name: "Add other/repo" }));

  expect((await screen.findByRole("alert")).textContent).toContain("repository not found");
  expect(onResolved).not.toHaveBeenCalled();
  bulkAddRepos.mockResolvedValue(bulkAdded);
  await fireEvent.click(screen.getByRole("button", { name: "Add other/repo" }));
  await waitFor(() => expect(onResolved).toHaveBeenCalledTimes(1));
  expect(bulkAddRepos).toHaveBeenCalledTimes(2);
});

it("opens the item when the add fails after Forge started tracking the repository", async () => {
  const onResolved = vi.fn();
  const { stores, bulkAddRepos } = setup(
    {
      bulkAddRepos: async () => {
        const problem = {
          status: 500,
          code: "internalError" as const,
          title: "Internal Server Error",
          detail: "read repos",
        };
        throw new GeneratedProblemResponse(problem, Response.json(problem, { status: 500 }));
      },
    },
    { onResolved },
  );

  await fireEvent.click(screen.getByRole("button", { name: "Add other/repo" }));

  await waitFor(() => expect(onResolved).toHaveBeenCalledTimes(1));
  expect(screen.queryByRole("alert")).toBeNull();
  expect(stores.sync.refreshSyncStatus).toHaveBeenCalled();
  expect(bulkAddRepos).toHaveBeenCalledTimes(1);
});

it("shows the lookup error after an add and Open opens the item without adding again", async () => {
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
  await fireEvent.click(screen.getByRole("button", { name: "Open" }));
  await waitFor(() => expect(onResolved).toHaveBeenCalledTimes(1));
  expect(screen.queryByRole("alert")).toBeNull();
  expect(bulkAddRepos).toHaveBeenCalledTimes(1);
});

it("opens after a recovered add and a temporarily failed lookup without adding again", async () => {
  const onResolved = vi.fn();
  const { bulkAddRepos, resolveRepoItem } = setup(
    {
      bulkAddRepos: async () => ({ repos: addedRepos, added: [] }),
      resolveRepoItem: async () => {
        throw new TypeError("Failed to fetch");
      },
    },
    { onResolved },
  );

  await fireEvent.click(screen.getByRole("button", { name: "Add other/repo" }));

  await screen.findByRole("alert");
  expect(screen.getByText("other/repo was added.")).toBeTruthy();
  bulkAddRepos.mockImplementation(async () => badRequest("all selected repositories are already configured"));
  resolveRepoItem.mockResolvedValue({ number: 77, item_type: "pr", repo_tracked: true });
  await fireEvent.click(screen.getByRole("button", { name: "Open" }));
  await waitFor(() => expect(onResolved).toHaveBeenCalledTimes(1));
  expect(bulkAddRepos).toHaveBeenCalledTimes(1);
});

it("opens the item while the repository catalog is still loading", async () => {
  const onResolved = vi.fn();
  const listRepos = vi.fn(() => new Promise<never>(() => {}));
  setup({ listRepos }, { onResolved });

  await fireEvent.click(screen.getByRole("button", { name: "Add other/repo" }));

  await waitFor(() => expect(onResolved).toHaveBeenCalledTimes(1));
  await waitFor(() => expect(listRepos).toHaveBeenCalled());
});
