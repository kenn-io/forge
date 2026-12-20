import { Spinner } from "@kenn-io/kit-ui";
import { cleanup, fireEvent, screen, waitFor, within } from "@testing-library/svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { GeneratedProblemResponse } from "../../api/runtime.js";
import type { PinnedFilter } from "../../api/types.js";
import { renderWithAppRuntime } from "../../../test/renderWithAppRuntime.js";
import { makeStartupSnapshot } from "../../../test/startupSnapshot.js";
import { STORES_KEY } from "../../context.js";
import { dismissFlash, getFlashes } from "../../stores/flash.svelte.js";
import { createPinnedQueryFiltersStore } from "../../stores/pinned-query-filters.svelte.js";
import { createSettingsStore } from "../../stores/settings.svelte.js";
import { makeGeneratedClient } from "../../testing/generated-client.js";
import PinnedFilterStrip from "./PinnedFilterStrip.svelte";

describe("PinnedFilterStrip", () => {
  const updateSettings = vi.fn();

  function clearFlashes() {
    for (const flash of getFlashes()) dismissFlash(flash.id);
  }

  beforeEach(() => {
    localStorage.clear();
    clearFlashes();
    updateSettings
      .mockReset()
      .mockImplementation(async (request: { pinned_filters?: PinnedFilter[] }) =>
        makeStartupSnapshot({ pinned_filters: request.pinned_filters ?? [] }),
      );
  });

  afterEach(() => {
    cleanup();
    clearFlashes();
    localStorage.clear();
  });

  function renderStrip(
    initialPins: PinnedFilter[],
    options: {
      searchText?: string;
      phone?: boolean;
      onchange?: () => void;
      onclearsearch?: () => void;
      ready?: boolean;
    } = {},
  ) {
    const { ready = true, ...props } = options;
    const settings = createSettingsStore();
    if (ready || initialPins.length > 0) settings.setPinnedFilters(initialPins, ready);
    const pinnedFilters = createPinnedQueryFiltersStore();
    const client = makeGeneratedClient({ SettingsService: { updateSettings } });
    const rendered = renderWithAppRuntime(
      PinnedFilterStrip,
      { surface: "pulls", ...props },
      { client, context: new Map([[STORES_KEY, { settings, pinnedFilters }]]) },
    );
    const rerenderStrip = (nextProps: Omit<typeof options, "ready">) =>
      rendered.rerender({ component: PinnedFilterStrip, componentProps: { surface: "pulls", ...nextProps }, client });
    const swapOutStrip = () => rendered.rerender({ component: Spinner as never, componentProps: {} as never, client });
    return { ...rendered, rerenderStrip, swapOutStrip, settings, pinnedFilters };
  }

  it("cycles a single-token pin through require, exclude, and off on click and fires onchange", async () => {
    const onchange = vi.fn();
    const { pinnedFilters } = renderStrip([{ query: "@acme" }, { query: "!@dependabot[bot]", label: "No bots" }], {
      onchange,
    });

    await fireEvent.click(screen.getByRole("button", { name: "@acme: inactive" }));
    expect(pinnedFilters.getState("pulls", "@acme")).toBe("require");

    await fireEvent.click(screen.getByRole("button", { name: "@acme: active" }));
    expect(pinnedFilters.getState("pulls", "@acme")).toBe("exclude");
    expect(screen.getByRole("button", { name: "@acme: excluded" }).textContent?.trim()).toBe("!@acme");

    await fireEvent.click(screen.getByRole("button", { name: "@acme: excluded" }));
    expect(pinnedFilters.getState("pulls", "@acme")).toBeUndefined();
    expect(onchange).toHaveBeenCalledTimes(3);
  });

  it("pre-fills unsaved search text, rejects duplicates inline, persists new pin, activates it, and clears search", async () => {
    const onchange = vi.fn();
    const onclearsearch = vi.fn();
    const { settings, pinnedFilters } = renderStrip([{ query: "@acme" }], {
      searchText: "@acme/core",
      onchange,
      onclearsearch,
    });

    const addButton = screen.getByRole("button", { name: "Pin filter" });
    await fireEvent.click(addButton);
    const dialog = await screen.findByRole("dialog", { name: "Pinned filters" });
    const queryInput = within(dialog).getByLabelText("Filter query") as HTMLInputElement;
    expect(queryInput.value).toBe("@acme/core");

    await fireEvent.input(queryInput, { target: { value: "@ACME" } });
    await fireEvent.click(within(dialog).getByRole("button", { name: "Pin" }));
    expect(within(dialog).getByRole("alert").textContent).toContain("Already pinned");
    expect(updateSettings).not.toHaveBeenCalled();

    await fireEvent.input(queryInput, { target: { value: "@acme/core" } });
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

    await fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("dialog", { name: "Pinned filters" })).toBeNull();
    expect(document.activeElement).toBe(addButton);
  });

  it("supports excluding from active, switching back to require, editing, and unpinning via context menu", async () => {
    const { settings, pinnedFilters } = renderStrip([{ query: "@acme" }]);

    await fireEvent.click(screen.getByRole("button", { name: "@acme: inactive" }));
    await fireEvent.contextMenu(screen.getByRole("button", { name: "@acme: active" }));
    const excludeMenu = await screen.findByRole("menu", { name: "Pinned filter actions for @acme" });
    await fireEvent.click(within(excludeMenu).getByRole("menuitem", { name: "Exclude !@acme" }));
    expect(pinnedFilters.getState("pulls", "@acme")).toBe("exclude");

    await fireEvent.contextMenu(screen.getByRole("button", { name: "@acme: excluded" }));
    const requireMenu = await screen.findByRole("menu", { name: "Pinned filter actions for @acme" });
    await fireEvent.click(within(requireMenu).getByRole("menuitem", { name: "Require @acme" }));
    expect(pinnedFilters.getState("pulls", "@acme")).toBe("require");

    await fireEvent.contextMenu(screen.getByRole("button", { name: "@acme: active" }));
    const editMenu = await screen.findByRole("menu", { name: "Pinned filter actions for @acme" });
    await fireEvent.click(within(editMenu).getByRole("menuitem", { name: "Edit pin…" }));
    const dialog = await screen.findByRole("dialog", { name: "Pinned filters" });
    await fireEvent.input(within(dialog).getByLabelText("Filter query"), { target: { value: "@acme/ui" } });
    await fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(settings.getPinnedFilters()).toEqual([{ query: "@acme/ui" }]));
    expect(pinnedFilters.getState("pulls", "@acme/ui")).toBe("require");

    await fireEvent.contextMenu(screen.getByRole("button", { name: "@acme/ui: active" }));
    const unpinMenu = await screen.findByRole("menu", { name: "Pinned filter actions for @acme/ui" });
    await fireEvent.click(within(unpinMenu).getByRole("menuitem", { name: "Unpin" }));
    await waitFor(() => expect(settings.getPinnedFilters()).toEqual([]));
    expect(pinnedFilters.getState("pulls", "@acme/ui")).toBeUndefined();
    expect(screen.getByText("No pinned filters")).toBeTruthy();
  });

  it("surfaces right-click unpin failures visibly and disables edits until settings are ready", async () => {
    updateSettings.mockRejectedValueOnce(
      new GeneratedProblemResponse(
        { code: "badRequest", title: "Bad Request", detail: "hub unreachable", status: 400 },
        new Response(null, { status: 400 }),
      ),
    );
    const { settings } = renderStrip([{ query: "@acme" }]);

    await fireEvent.contextMenu(screen.getByRole("button", { name: "@acme: inactive" }));
    const menu = await screen.findByRole("menu", { name: "Pinned filter actions for @acme" });
    await fireEvent.click(within(menu).getByRole("menuitem", { name: "Unpin" }));
    expect((await screen.findByRole("alert")).textContent).toContain("hub unreachable");
    expect(settings.getPinnedFilters()).toEqual([{ query: "@acme" }]);

    cleanup();
    renderStrip([], { ready: false });
    expect((screen.getByRole("button", { name: "Pin filter" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("uses neutral contrast on inactive chips, validates queries inline, restores popover focus, guards stale search clear, and opens PhoneModal in phone mode", async () => {
    const onclearsearch = vi.fn();
    let releaseSave: ((snapshot: ReturnType<typeof makeStartupSnapshot>) => void) | undefined;
    updateSettings.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          releaseSave = resolve;
        }),
    );

    const { rerenderStrip } = renderStrip([{ query: "@acme" }], {
      searchText: "@acme/core",
      onclearsearch,
    });

    const inactiveChip = screen.getByRole("button", { name: "@acme: inactive" });
    expect(inactiveChip.className).toContain("kit-chip--tone-neutral");

    await fireEvent.click(screen.getByRole("button", { name: "Pin filter" }));
    const dialog = await screen.findByRole("dialog", { name: "Pinned filters" });
    const queryInput = within(dialog).getByLabelText("Filter query") as HTMLInputElement;

    // Plain-language client validation rejects unclosed quotes before calling API.
    await fireEvent.input(queryInput, { target: { value: '"needs review' } });
    await fireEvent.click(within(dialog).getByRole("button", { name: "Pin" }));
    expect(within(dialog).getByRole("alert").textContent).toBe("Close the quote in this filter query.");
    expect(updateSettings).not.toHaveBeenCalled();

    // Editing and canceling inside an open popover move focus back from the clicked button to the query input.
    const editButton = within(dialog).getByRole("button", { name: "Edit @acme" });
    editButton.focus();
    expect(document.activeElement).toBe(editButton);
    await fireEvent.click(editButton);
    await waitFor(() => expect(document.activeElement).toBe(queryInput));

    const cancelButton = within(dialog).getByRole("button", { name: "Cancel" });
    cancelButton.focus();
    expect(document.activeElement).toBe(cancelButton);
    await fireEvent.click(cancelButton);
    await waitFor(() => expect(document.activeElement).toBe(queryInput));

    // Changing searchText while a save is in flight prevents the completion callback from clearing newer search.
    await fireEvent.input(queryInput, { target: { value: "@acme/core" } });
    await fireEvent.click(within(dialog).getByRole("button", { name: "Pin" }));
    await waitFor(() => expect(updateSettings).toHaveBeenCalledTimes(1));
    await rerenderStrip({ searchText: "newer query", onclearsearch });
    releaseSave?.(makeStartupSnapshot({ pinned_filters: [{ query: "@acme" }, { query: "@acme/core" }] }));
    await waitFor(() => expect(within(dialog).getByRole("button", { name: "Edit @acme/core" })).toBeTruthy());
    expect(onclearsearch).not.toHaveBeenCalled();

    // Unmounting mid-save still updates shared settings and toggles without invoking stale view callbacks.
    cleanup();
    const unmountedClear = vi.fn();
    const unmountedChange = vi.fn();
    let releaseUnmountedSave: ((snapshot: ReturnType<typeof makeStartupSnapshot>) => void) | undefined;
    updateSettings.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          releaseUnmountedSave = resolve;
        }),
    );
    const mounted = renderStrip([{ query: "@acme" }], {
      searchText: "@acme/team",
      onclearsearch: unmountedClear,
      onchange: unmountedChange,
    });
    await fireEvent.click(screen.getByRole("button", { name: "Pin filter" }));
    const mountedDialog = await screen.findByRole("dialog", { name: "Pinned filters" });
    await fireEvent.click(within(mountedDialog).getByRole("button", { name: "Pin" }));
    await waitFor(() => expect(updateSettings).toHaveBeenCalledTimes(2));
    await mounted.swapOutStrip();
    releaseUnmountedSave?.(makeStartupSnapshot({ pinned_filters: [{ query: "@acme" }, { query: "@acme/team" }] }));
    await waitFor(() =>
      expect(mounted.settings.getPinnedFilters()).toEqual([{ query: "@acme" }, { query: "@acme/team" }]),
    );
    expect(mounted.pinnedFilters.getState("pulls", "@acme/team")).toBe("require");
    expect(mounted.pinnedFilters.isSaving()).toBe(false);
    expect(unmountedClear).not.toHaveBeenCalled();
    expect(unmountedChange).not.toHaveBeenCalled();

    // A save or unpin that fails after unmount surfaces a danger flash on the active view.
    cleanup();
    clearFlashes();
    let rejectUnmounted: ((error: unknown) => void) | undefined;
    updateSettings.mockImplementationOnce(
      () =>
        new Promise((_resolve, reject) => {
          rejectUnmounted = reject;
        }),
    );
    const failing = renderStrip([{ query: "@acme" }]);
    await fireEvent.contextMenu(screen.getByRole("button", { name: "@acme: inactive" }));
    const failMenu = await screen.findByRole("menu", { name: "Pinned filter actions for @acme" });
    await fireEvent.click(within(failMenu).getByRole("menuitem", { name: "Unpin" }));
    await waitFor(() => expect(updateSettings).toHaveBeenCalledTimes(3));
    await failing.swapOutStrip();
    rejectUnmounted?.(
      new GeneratedProblemResponse(
        { code: "badRequest", title: "Bad Request", detail: "spoke save failed", status: 400 },
        new Response(null, { status: 400 }),
      ),
    );
    await waitFor(() =>
      expect(getFlashes().some((flash) => flash.tone === "danger" && flash.message.includes("spoke save failed"))).toBe(
        true,
      ),
    );
    expect(failing.pinnedFilters.isSaving()).toBe(false);

    // Phone mode renders the manager inside PhoneModal.
    cleanup();
    renderStrip([{ query: "@acme" }], { phone: true });
    await fireEvent.click(screen.getByRole("button", { name: "Pin filter" }));
    const phoneDialog = await screen.findByRole("dialog", { name: "Pinned filters" });
    expect(phoneDialog.closest("[data-phone-modal]")).not.toBeNull();
  });
});
