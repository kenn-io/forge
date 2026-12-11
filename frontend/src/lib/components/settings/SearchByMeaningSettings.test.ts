import { cleanup, fireEvent, screen, waitFor } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import type { SearchByMeaningStatus } from "../../api/generated/models/index.js";
import * as flash from "../../stores/flash.svelte.js";
import SearchByMeaningSettings from "./SearchByMeaningSettings.svelte";
import { renderWithAppRuntime } from "../../../test/renderWithAppRuntime.js";

function status(overrides: Partial<SearchByMeaningStatus>): SearchByMeaningStatus {
  return {
    state: "off",
    download_bytes: 0,
    ollama_available: false,
    repairable: false,
    downloaded: 0,
    total: 0,
    ...overrides,
  };
}

type Call = { method: string; body?: unknown };

function stubStatus(reads: SearchByMeaningStatus[], turnOn?: SearchByMeaningStatus): Call[] {
  const calls: Call[] = [];
  vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
    const request = input instanceof Request ? input : new Request(input, init);
    expect(new URL(request.url).pathname).toBe("/api/v1/settings/search-by-meaning");
    if (request.method === "POST") {
      calls.push({ method: request.method, body: await request.json() });
      return Response.json(turnOn);
    }
    calls.push({ method: request.method });
    const next = reads.length > 1 ? reads.shift()! : reads[0]!;
    return Response.json(next);
  });
  return calls;
}

function renderSettings(): void {
  renderWithAppRuntime(SearchByMeaningSettings, { onRestarted: vi.fn() });
}

// Polling and retries run on fake timers so the tests don't wait on real seconds.
async function tick(ms: number): Promise<void> {
  await vi.advanceTimersByTimeAsync(ms);
}

describe("SearchByMeaningSettings", () => {
  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
    vi.useRealTimers();
    for (const item of flash.getFlashes()) flash.dismissFlash(item.id);
  });

  it("shows the download size, then progress, then Restart now", async () => {
    vi.useFakeTimers();
    const calls = stubStatus(
      [
        status({ download_bytes: 295_000_000 }),
        status({ state: "downloading", downloaded: 120_000_000, total: 295_000_000 }),
        status({ state: "restart" }),
      ],
      status({ state: "downloading", downloaded: 0, total: 295_000_000 }),
    );
    renderSettings();

    await tick(0);
    expect(screen.getByText("Downloads 295 MB once, shared with other apps that search by meaning")).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Turn on" }));
    await tick(0);

    expect(screen.getByRole("progressbar")).toBeTruthy();
    await tick(1000);
    expect(screen.getByText("Downloading 120 MB of 295 MB")).toBeTruthy();
    await tick(1000);
    expect(screen.getByText("Restart Forge to apply search by meaning changes.")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Restart now" })).toBeTruthy();
    expect(calls.filter((call) => call.method === "POST")).toEqual([
      { method: "POST", body: { shown_bytes: 295_000_000 } },
    ]);
  });

  it("shows a larger download than shown and keeps Turn on", async () => {
    const asked = "The download grew to about 295 MB. Turn on again to start it.";
    const calls = stubStatus([status({})], status({ state: "off", download_bytes: 295_000_000, error: asked }));
    renderSettings();

    await fireEvent.click(await screen.findByRole("button", { name: "Turn on" }));

    expect(
      await screen.findByText("Downloads 295 MB once, shared with other apps that search by meaning"),
    ).toBeTruthy();
    expect(screen.getByText(asked)).toBeTruthy();
    expect(screen.getByRole("button", { name: "Turn on" })).toBeTruthy();
    expect(calls.filter((call) => call.method === "POST")).toEqual([{ method: "POST", body: { shown_bytes: 0 } }]);
  });

  it("offers Turn on for a missing model it can download again", async () => {
    const calls = stubStatus(
      [status({ state: "unavailable", repairable: true, download_bytes: 295_000_000 })],
      status({ state: "downloading", total: 295_000_000 }),
    );
    renderSettings();

    expect(await screen.findByText("Search by meaning's model is missing or damaged.")).toBeTruthy();
    expect(screen.getByText("Downloads 295 MB once, shared with other apps that search by meaning")).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Turn on" }));
    await waitFor(() =>
      expect(calls.filter((call) => call.method === "POST")).toEqual([
        { method: "POST", body: { shown_bytes: 295_000_000 } },
      ]),
    );
  });

  it("says Ollama serves it", async () => {
    const calls = stubStatus(
      [status({ download_bytes: 295_000_000, ollama_available: true })],
      status({ state: "restart" }),
    );
    renderSettings();

    expect(await screen.findByText("Uses Ollama on this computer")).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Turn on" }));

    expect(await screen.findByText("Restart Forge to apply search by meaning changes.")).toBeTruthy();
    expect(calls.filter((call) => call.method === "POST")).toEqual([{ method: "POST", body: { shown_bytes: 0 } }]);
  });

  it.each([
    [status({ state: "on" }), "On", null],
    [
      status({
        state: "failed",
        error: "Couldn't turn on search by meaning: network down",
        download_bytes: 295_000_000,
      }),
      "Couldn't turn on search by meaning: network down",
      "Try again",
    ],
  ])("shows the %s state", async (current, text, button) => {
    stubStatus([current]);
    renderSettings();
    expect(await screen.findByText(text)).toBeTruthy();
    if (button) expect(screen.getByRole("button", { name: button })).toBeTruthy();
  });

  // The palette's Set up opens this panel on a spoke too; the panel has to lead
  // the user to the hub, where turning it on works, rather than dead-end.
  it("on a spoke, shows how to turn search by meaning on at the hub", async () => {
    stubStatus([status({ state: "hub" })]);
    renderSettings();

    expect(await screen.findByText("Search by meaning is managed by the fleet hub.")).toBeTruthy();
    expect(
      screen.getByText("To turn it on, pick the hub from the machine menu next to the logo. This setting opens there."),
    ).toBeTruthy();
  });

  it("says when status won't load, without a popup", async () => {
    vi.stubGlobal("fetch", async () => {
      throw new TypeError("connection lost");
    });
    renderSettings();
    expect(await screen.findByText("Couldn't load search by meaning.", {}, { timeout: 5000 })).toBeTruthy();
    expect(flash.getFlashes()).toHaveLength(0);
  });

  it("retries a first status read that fails once", async () => {
    let failed = false;
    vi.stubGlobal("fetch", async () => {
      if (!failed) {
        failed = true;
        throw new TypeError("connection lost");
      }
      return Response.json(status({ state: "on" }));
    });
    renderSettings();
    expect(await screen.findByText("On", {}, { timeout: 3000 })).toBeTruthy();
    expect(screen.queryByText("Couldn't load search by meaning.")).toBeNull();
  });

  it("says when Turn on fails", async () => {
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      const request = input instanceof Request ? input : new Request(input, init);
      if (request.method === "POST") {
        return Response.json(
          {
            code: "badRequest",
            type: "about:blank",
            title: "Bad Request",
            status: 400,
            detail: "Forge is shutting down.",
          },
          { status: 400, headers: { "Content-Type": "application/problem+json" } },
        );
      }
      return Response.json(status({ download_bytes: 295_000_000 }));
    });
    renderSettings();

    await fireEvent.click(await screen.findByRole("button", { name: "Turn on" }));
    await waitFor(() => expect(flash.getFlash()).toMatchObject({ tone: "danger", message: "Forge is shutting down." }));
  });

  it("keeps polling after failed status reads", async () => {
    vi.useFakeTimers();
    const reads = [
      status({ state: "downloading", downloaded: 120_000_000, total: 295_000_000 }),
      null,
      null,
      null,
      status({ state: "restart" }),
    ];
    vi.stubGlobal("fetch", async () => {
      const next = reads.length > 1 ? reads.shift()! : reads[0]!;
      if (next === null) throw new TypeError("connection lost");
      return Response.json(next);
    });
    renderSettings();

    await tick(0);
    expect(screen.getByText("Downloading 120 MB of 295 MB")).toBeTruthy();
    await tick(10_000);
    expect(screen.getByText("Restart Forge to apply search by meaning changes.")).toBeTruthy();
  });

  it("offers a restart when search by meaning couldn't start", async () => {
    stubStatus([status({ state: "unavailable" })]);
    renderSettings();

    expect(
      await screen.findByText("Search by meaning couldn't start. Restart Forge to try again, or check Forge's log."),
    ).toBeTruthy();
    expect(screen.getByRole("button", { name: "Restart now" })).toBeTruthy();
  });

  it("reloads when the settings' restart flag changes", async () => {
    const reads = [status({ state: "restart" }), status({ state: "on" })];
    vi.stubGlobal("fetch", async () => Response.json(reads.length > 1 ? reads.shift()! : reads[0]!));
    const onRestarted = vi.fn();
    const view = renderWithAppRuntime(SearchByMeaningSettings, { onRestarted, restartRequired: true });

    expect(await screen.findByText("Restart Forge to apply search by meaning changes.")).toBeTruthy();
    await view.rerender({
      component: SearchByMeaningSettings,
      componentProps: { onRestarted, restartRequired: false },
    });
    expect(await screen.findByText("On")).toBeTruthy();
  });

  it("reloads after a restart from another section", async () => {
    const reads = [status({ state: "restart" }), status({ state: "on" })];
    vi.stubGlobal("fetch", async () => Response.json(reads.length > 1 ? reads.shift()! : reads[0]!));
    const onRestarted = vi.fn();
    const view = renderWithAppRuntime(SearchByMeaningSettings, { onRestarted, restarting: false });

    expect(await screen.findByText("Restart Forge to apply search by meaning changes.")).toBeTruthy();
    await view.rerender({ component: SearchByMeaningSettings, componentProps: { onRestarted, restarting: true } });
    await view.rerender({ component: SearchByMeaningSettings, componentProps: { onRestarted, restarting: false } });
    expect(await screen.findByText("On")).toBeTruthy();
  });
});
