import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, expect, it, vi } from "vite-plus/test";
import { makeGeneratedClient } from "../../testing/generated-client.js";
import Harness from "./AddRepositoryActionHarness.svelte";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

function renderOffer(externalUrl: string | undefined, itemType: "issue" | "none" = "issue") {
  render(Harness, {
    props: {
      client: makeGeneratedClient({}),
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
