import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import type { PinnedFilter } from "../../api/types.js";
import { makeStartupSnapshot } from "../../../test/startupSnapshot.js";
import { makeGeneratedClient } from "../../testing/generated-client.js";
import { createPinnedQueryFiltersStore } from "../../stores/pinned-query-filters.svelte.js";
import { createSettingsStore } from "../../stores/settings.svelte.js";
import PinnedFilterStripTestHarness from "./PinnedFilterStripTestHarness.svelte";

describe("PinnedFilterStrip", () => {
  const updateSettings = vi.fn();
  const getSettings = vi.fn();

  beforeEach(() => {
    localStorage.clear();
    updateSettings.mockReset();
    getSettings.mockReset();
  });

  afterEach(() => {
    cleanup();
    localStorage.clear();
  });

  function renderStrip(
    options: {
      initialPins?: PinnedFilter[];
      surface?: "pulls" | "issues" | "activity" | "workspaces" | "worklists";
      searchText?: string;
      onchange?: () => void;
      onclearsearch?: () => void;
      pinnedFilters?: ReturnType<typeof createPinnedQueryFiltersStore>;
    } = {},
  ) {
    const settings = createSettingsStore();
    settings.setPinnedFilters(options.initialPins ?? []);
    const pinnedFilters = options.pinnedFilters ?? createPinnedQueryFiltersStore();
    updateSettings.mockImplementation(async (request: { pinned_filters?: PinnedFilter[] }) =>
      makeStartupSnapshot({ pinned_filters: request.pinned_filters ?? [] }),
    );
    const client = makeGeneratedClient({
      SettingsService: { updateSettings, getSettings },
    });
    const rendered = render(PinnedFilterStripTestHarness, {
      props: {
        client,
        settings,
        pinnedFilters,
        surface: options.surface ?? "pulls",
        searchText: options.searchText ?? "",
        onchange: options.onchange,
        onclearsearch: options.onclearsearch,
      },
    });
    return { ...rendered, settings, pinnedFilters };
  }

  it("cycles a single-token pin through require, exclude, and off on click and fires onchange", async () => {
    const onchange = vi.fn();
    const { pinnedFilters } = renderStrip({
      initialPins: [{ query: "@acme" }, { query: "!@dependabot[bot]", label: "No bots" }],
      onchange,
    });

    const orgChip = screen.getByRole("button", { name: "@acme: inactive" });
    await fireEvent.click(orgChip);
    expect(pinnedFilters.getState("pulls", "@acme")).toBe("require");
    expect(screen.getByRole("button", { name: "@acme: active" })).toBeTruthy();

    await fireEvent.click(screen.getByRole("button", { name: "@acme: active" }));
    expect(pinnedFilters.getState("pulls", "@acme")).toBe("exclude");
    expect(screen.getByRole("button", { name: "@acme: excluded" }).textContent?.trim()).toBe("!@acme");

    await fireEvent.click(screen.getByRole("button", { name: "@acme: excluded" }));
    expect(pinnedFilters.getState("pulls", "@acme")).toBeUndefined();
    expect(onchange).toHaveBeenCalledTimes(3);
  });

  it("pre-fills unsaved search text in the + popover, persists the new pin, activates it, and clears search", async () => {
    const onchange = vi.fn();
    const onclearsearch = vi.fn();
    const { settings, pinnedFilters } = renderStrip({
      initialPins: [{ query: "@acme" }],
      searchText: "@acme/core",
      onchange,
      onclearsearch,
    });

    await fireEvent.click(screen.getByRole("button", { name: "Pin filter" }));
    const dialog = await screen.findByRole("dialog", { name: "Pinned filters" });
    const queryInput = within(dialog).getByLabelText("Filter query") as HTMLInputElement;
    expect(queryInput.value).toBe("@acme/core");

    await fireEvent.input(within(dialog).getByLabelText("Filter label"), { target: { value: "Core team" } });
    await fireEvent.click(within(dialog).getByRole("button", { name: "Pin" }));

    await waitFor(() => {
      expect(updateSettings).toHaveBeenCalledWith(
        { pinned_filters: [{ query: "@acme" }, { query: "@acme/core", label: "Core team" }] },
        expect.anything(),
      );
    });
    expect(settings.getPinnedFilters()).toEqual([{ query: "@acme" }, { query: "@acme/core", label: "Core team" }]);
    expect(pinnedFilters.getState("pulls", "@acme/core")).toBe("require");
    expect(onclearsearch).toHaveBeenCalledTimes(1);
    expect(onchange).toHaveBeenCalledTimes(1);
  });

  it("rejects duplicate pinned queries inline without calling the server", async () => {
    renderStrip({ initialPins: [{ query: "@acme" }] });

    await fireEvent.click(screen.getByRole("button", { name: "Pin filter" }));
    const dialog = await screen.findByRole("dialog", { name: "Pinned filters" });
    await fireEvent.input(within(dialog).getByLabelText("Filter query"), { target: { value: "@ACME" } });
    await fireEvent.click(within(dialog).getByRole("button", { name: "Pin" }));

    expect(within(dialog).getByRole("alert").textContent).toContain("Already pinned");
    expect(updateSettings).not.toHaveBeenCalled();
  });

  it("supports editing and unpinning via the right-click context menu", async () => {
    const onchange = vi.fn();
    const pinnedFilters = createPinnedQueryFiltersStore();
    pinnedFilters.setState("pulls", "@acme", "require");
    const { settings } = renderStrip({
      initialPins: [{ query: "@acme" }],
      pinnedFilters,
      onchange,
    });

    const chip = screen.getByRole("button", { name: "@acme: active" });
    await fireEvent.contextMenu(chip);

    const menu = await screen.findByRole("menu", { name: "Pinned filter actions for @acme" });
    await fireEvent.click(within(menu).getByRole("menuitem", { name: "Exclude !@acme" }));
    expect(pinnedFilters.getState("pulls", "@acme")).toBe("exclude");

    await fireEvent.contextMenu(screen.getByRole("button", { name: "@acme: excluded" }));
    const editMenu = await screen.findByRole("menu", { name: "Pinned filter actions for @acme" });
    await fireEvent.click(within(editMenu).getByRole("menuitem", { name: "Edit pin…" }));

    const dialog = await screen.findByRole("dialog", { name: "Pinned filters" });
    await fireEvent.input(within(dialog).getByLabelText("Filter query"), { target: { value: "@acme/ui" } });
    await fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));

    await waitFor(() => {
      expect(settings.getPinnedFilters()).toEqual([{ query: "@acme/ui" }]);
    });
    expect(pinnedFilters.getState("pulls", "@acme/ui")).toBe("exclude");

    await fireEvent.contextMenu(screen.getByRole("button", { name: "@acme/ui: excluded" }));
    const unpinMenu = await screen.findByRole("menu", { name: "Pinned filter actions for @acme/ui" });
    await fireEvent.click(within(unpinMenu).getByRole("menuitem", { name: "Unpin" }));

    await waitFor(() => {
      expect(settings.getPinnedFilters()).toEqual([]);
    });
    expect(pinnedFilters.getState("pulls", "@acme/ui")).toBeUndefined();
    expect(screen.getByText("No pinned filters")).toBeTruthy();
  });
});
