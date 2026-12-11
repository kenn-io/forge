import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { makeGeneratedClient } from "../../testing/generated-client.js";
import Harness from "./AddRepositoryActionHarness.svelte";

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "Date"] });
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
});

// An old link points at other/old-name. The provider says the repository is now other/new-name,
// so Forge tracks it under the new route and the old route no longer resolves.
const oldLink = {
  provider: "github",
  platformHost: "github.com",
  owner: "other",
  name: "old-name",
  repoPath: "other/old-name",
  number: 77,
  itemType: "pr" as const,
};

const renamed = {
  provider: "github",
  platform_host: "github.com",
  owner: "other",
  name: "new-name",
  repo_path: "other/new-name",
};

it("opens the item after adding a repository that was renamed since the link was made", async () => {
  const onResolved = vi.fn();
  const stores = { settings: { setConfiguredRepos: vi.fn() }, sync: { refreshSyncStatus: vi.fn() } };
  const bulkAddRepos = vi.fn(async () => ({
    repos: [{ provider: "github", owner: "other", name: "new-name" }],
    added: [renamed],
  }));
  const resolveRepoItem = vi.fn(async (params: { owner: string; name: string }) =>
    params.name === "new-name"
      ? { number: 77, item_type: "pr", repo_tracked: true }
      : { number: 77, repo_tracked: false },
  );
  const client = makeGeneratedClient({
    RepositoriesService: { bulkAddRepos: bulkAddRepos as never, resolveRepoItem: resolveRepoItem as never },
  });
  render(Harness, {
    props: {
      client,
      stores,
      ref: oldLink,
      message: "other/old-name isn't in Forge yet.",
      label: "Add other/old-name",
      onResolved,
    },
  });

  await fireEvent.click(screen.getByRole("button", { name: "Add other/old-name" }));
  await waitFor(() => expect(resolveRepoItem).toHaveBeenCalled());
  // Past the 30-retry window, so a late row can't explain the result.
  await vi.advanceTimersByTimeAsync(35_000);

  expect(onResolved).toHaveBeenCalledWith(expect.objectContaining({ repoPath: "other/new-name", number: 77 }));
});

// Another tab added unrelated repositories while this add ran, so the snapshot holds more
// than the one repository this add returned. Item #77 exists in the other repository too.
it("opens the repository this add returned when other repositories were added at the same time", async () => {
  const onResolved = vi.fn();
  const stores = { settings: { setConfiguredRepos: vi.fn() }, sync: { refreshSyncStatus: vi.fn() } };
  const bulkAddRepos = vi.fn(async () => ({
    repos: [
      { provider: "github", owner: "team", name: "concurrent" },
      { provider: "github", owner: "team", name: "other-concurrent" },
      { provider: "github", owner: "other", name: "new-name" },
    ],
    added: [renamed],
  }));
  const resolveRepoItem = vi.fn(async () => ({ number: 77, item_type: "pr", repo_tracked: true }));
  const client = makeGeneratedClient({
    RepositoriesService: { bulkAddRepos: bulkAddRepos as never, resolveRepoItem: resolveRepoItem as never },
  });
  render(Harness, {
    props: {
      client,
      stores,
      ref: oldLink,
      message: "other/old-name isn't in Forge yet.",
      label: "Add other/old-name",
      onResolved,
    },
  });

  await fireEvent.click(screen.getByRole("button", { name: "Add other/old-name" }));
  await waitFor(() => expect(onResolved).toHaveBeenCalled());

  expect(resolveRepoItem).toHaveBeenCalledWith(
    expect.objectContaining({ owner: "other", name: "new-name" }),
    expect.anything(),
    expect.anything(),
  );
  expect(onResolved).toHaveBeenCalledWith(expect.objectContaining({ repoPath: "other/new-name", number: 77 }));
});
