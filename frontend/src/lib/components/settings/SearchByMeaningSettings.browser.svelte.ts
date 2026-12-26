import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { render } from "vitest-browser-svelte";

import "../../../app.css";
import type { SearchByMeaningStatus } from "../../api/generated/models/index.js";
import SearchByMeaningSettings from "./SearchByMeaningSettings.svelte";
import { appRuntimeHarness } from "../../../test/appRuntimeHarness.js";

const Harness = appRuntimeHarness(SearchByMeaningSettings);

async function renderState(overrides: Partial<SearchByMeaningStatus>) {
  const status: SearchByMeaningStatus = {
    state: "on",
    download_bytes: 0,
    ollama_available: false,
    repairable: false,
    downloaded: 0,
    total: 0,
    ...overrides,
  };
  vi.stubGlobal("fetch", async () => Response.json(status));
  const screen = await render(Harness, {
    props: { component: SearchByMeaningSettings, componentProps: { onRestarted: vi.fn() } },
  });

  const turnOff = page.getByRole("button", { name: "Turn off" });
  await expect.element(turnOff).toBeVisible();
  const button = turnOff.element();
  const wrapper = button.closest<HTMLElement>(".status-row")!;
  return { container: screen.container, wrapper, row: wrapper.firstElementChild!, button };
}

describe("SearchByMeaningSettings Turn off layout (browser)", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  const states: [string, Partial<SearchByMeaningStatus>][] = [
    ["on", { state: "on" }],
    ["repairable", { state: "unavailable", repairable: true }],
  ];

  describe.each(states)("%s", (_name, status) => {
    it("puts Turn off beside the row on desktop", async () => {
      await page.viewport(1280, 800);
      const { container, wrapper, row, button } = await renderState(status);
      const outer = wrapper.getBoundingClientRect();
      const rowBox = row.getBoundingClientRect();
      const buttonBox = button.getBoundingClientRect();

      expect(outer.width).toBeCloseTo(container.getBoundingClientRect().width, 0);
      expect(buttonBox.left).toBeGreaterThanOrEqual(rowBox.right);
      expect(buttonBox.right).toBeLessThanOrEqual(outer.right + 0.5);
      expect(buttonBox.top).toBeLessThan(rowBox.bottom);
      expect(buttonBox.bottom).toBeGreaterThan(rowBox.top);
    });

    it("puts Turn off below a full-width row on a phone", async () => {
      await page.viewport(390, 800);
      const { container, wrapper, row, button } = await renderState(status);
      const outer = wrapper.getBoundingClientRect();
      const rowBox = row.getBoundingClientRect();
      const buttonBox = button.getBoundingClientRect();

      expect(outer.width).toBeCloseTo(container.getBoundingClientRect().width, 0);
      expect(rowBox.width).toBeCloseTo(outer.width, 0);
      expect(buttonBox.top).toBeGreaterThanOrEqual(rowBox.bottom);
      expect(buttonBox.left).toBeCloseTo(outer.left, 0);
      expect(buttonBox.right).toBeLessThanOrEqual(outer.right + 0.5);
    });
  });

  it.each([0, 1_000_000])("keeps Try again level with Turn off with %d bytes to download", async (bytes) => {
    await page.viewport(1280, 800);
    const { button } = await renderState({ state: "unavailable", repairable: true, download_bytes: bytes });
    const tryAgain = page.getByRole("button", { name: "Try again" }).element();

    expect(tryAgain.getBoundingClientRect().top).toBeCloseTo(button.getBoundingClientRect().top, 0);
  });

  it("shows a missing model's progress without an error or a Try again button", async () => {
    await page.viewport(390, 800);
    const message = "The search by meaning model was missing, so Forge is downloading it again.";
    const { wrapper, row, button } = await renderState({ state: "unavailable", repairable: true, error: message });
    const buttonBox = button.getBoundingClientRect();
    const noteGap =
      page.getByText(message).element().getBoundingClientRect().top - wrapper.getBoundingClientRect().bottom;

    expect(page.getByRole("button", { name: "Try again" }).elements()).toHaveLength(0);
    expect(noteGap).toBeGreaterThan(buttonBox.top - row.getBoundingClientRect().bottom);
    const muted = document.body.appendChild(document.createElement("span"));
    muted.style.color = "var(--text-muted)";

    expect(getComputedStyle(page.getByText(message).element()).color).toBe(getComputedStyle(muted).color);
    muted.style.color = "color-mix(in srgb, var(--accent-amber) 65%, var(--text-primary))";
    const chip = page.getByText("Unavailable").element();
    expect(getComputedStyle(chip).color).toBe(getComputedStyle(muted).color);
    muted.remove();
  });
});
