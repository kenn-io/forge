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
  renderWithAppRuntime(SearchByMeaningSettings, {});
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

  it("shows the download size, then progress, then On", async () => {
    vi.useFakeTimers();
    const calls = stubStatus(
      [
        status({ download_bytes: 295_000_000 }),
        status({ state: "downloading", downloaded: 120_000_000, total: 295_000_000 }),
        status({ state: "on", model: "team-embed" }),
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
    expect(screen.getByText("On")).toBeTruthy();
    expect(screen.getByText("Model: team-embed")).toBeTruthy();
    expect(calls.filter((call) => call.method === "POST")).toEqual([
      { method: "POST", body: { shown_bytes: 295_000_000 } },
    ]);
  });

  it("says why Ollama can't serve the model, with only Turn off", async () => {
    vi.useFakeTimers();
    const error = "Search by meaning needs Ollama running with the nomic-embed-text model.";
    stubStatus([status({ state: "unavailable", error })]);
    renderSettings();
    await tick(0);

    expect(screen.getByText(error)).toBeTruthy();
    expect(screen.getByRole("button", { name: "Turn off" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Turn on" })).toBeNull();
  });

  it.each([
    { bytes: 295_000_000, reason: undefined },
    { bytes: 0, reason: "Your disk is full." },
  ])("shows a missing model with $bytes bytes to download", async ({ bytes, reason }) => {
    vi.useFakeTimers();
    const missing = status({
      state: "unavailable",
      repairable: true,
      download_bytes: bytes,
      ...(reason ? { error: reason } : {}),
    });
    const calls = stubStatus([missing], status({ state: "downloading", total: bytes }));
    renderSettings();
    await tick(0);

    expect(screen.getByText(reason ?? "Search by meaning's model is missing or damaged.")).toBeTruthy();
    if (bytes) {
      expect(screen.getByText("Downloads 295 MB once, shared with other apps that search by meaning")).toBeTruthy();
    }
    await fireEvent.click(screen.getByRole("button", { name: "Turn on" }));
    await tick(0);
    expect(calls.filter((call) => call.method === "POST")).toEqual([{ method: "POST", body: { shown_bytes: bytes } }]);
  });

  it("says Ollama serves it", async () => {
    const calls = stubStatus(
      [status({ download_bytes: 295_000_000, ollama_available: true })],
      status({ state: "on" }),
    );
    renderSettings();

    expect(await screen.findByText("Uses Ollama on this computer")).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Turn on" }));

    expect(await screen.findByText("On")).toBeTruthy();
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
    if (button) {
      expect(screen.getByRole("button", { name: button })).toBeTruthy();
      expect(screen.queryByRole("button", { name: "Turn off" })).toBeNull();
    }
  });

  it.each([
    ["on", status({ state: "on" })],
    ["a model that couldn't start", status({ state: "unavailable", error: "Search by meaning couldn't start." })],
    ["a repair that failed", status({ state: "failed", repairable: true, error: "Couldn't turn on." })],
  ])("offers Turn off for %s", async (_name, current) => {
    vi.useFakeTimers();
    const methods: string[] = [];
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      const request = input instanceof Request ? input : new Request(input, init);
      methods.push(request.method);
      return Response.json(request.method === "DELETE" ? status({ state: "off" }) : current);
    });
    renderSettings();
    await tick(0);

    await fireEvent.click(screen.getByRole("button", { name: "Turn off" }));
    await tick(0);

    expect(screen.getByRole("button", { name: "Turn on" })).toBeTruthy();
    await tick(5000);
    expect(methods).toEqual(["GET", "DELETE"]);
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
    vi.useFakeTimers();
    vi.stubGlobal("fetch", async () => {
      throw new TypeError("connection lost");
    });
    renderSettings();
    await tick(10_000);
    expect(screen.getByText("Couldn't load search by meaning.")).toBeTruthy();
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
    vi.useFakeTimers();
    renderSettings();
    await tick(10_000);
    expect(screen.getByText("On")).toBeTruthy();
    expect(screen.queryByText("Couldn't load search by meaning.")).toBeNull();
  });

  it.each([
    ["Turn off", "DELETE", status({ state: "on" }), "On"],
    ["Turn on", "POST", status({ download_bytes: 295_000_000 }), null],
  ])("says when %s fails", async (button, method, current, stays) => {
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      const request = input instanceof Request ? input : new Request(input, init);
      if (request.method === method) {
        return Response.json(
          {
            code: "serviceUnavailable",
            type: "about:blank",
            title: "Service Unavailable",
            status: 503,
            detail: "Forge is shutting down.",
          },
          { status: 503, headers: { "Content-Type": "application/problem+json" } },
        );
      }
      return Response.json(current);
    });
    renderSettings();

    await fireEvent.click(await screen.findByRole("button", { name: button }));

    await waitFor(() => expect(flash.getFlash()).toMatchObject({ tone: "danger", message: "Forge is shutting down." }));
    if (stays) expect(screen.getByText(stays)).toBeTruthy();
    expect(screen.getByRole("button", { name: button })).toBeTruthy();
  });

  it("keeps polling after failed status reads", async () => {
    vi.useFakeTimers();
    const reads = [
      status({ state: "downloading", downloaded: 120_000_000, total: 295_000_000 }),
      null,
      null,
      null,
      status({ state: "on" }),
    ];
    let calls = 0;
    vi.stubGlobal("fetch", async () => {
      calls += 1;
      const next = reads.length > 1 ? reads.shift()! : reads[0]!;
      if (next === null) throw new TypeError("connection lost");
      return Response.json(next);
    });
    renderSettings();

    await tick(0);
    expect(screen.getByText("Downloading 120 MB of 295 MB")).toBeTruthy();
    await tick(10_000);
    expect(screen.getByText("On")).toBeTruthy();
    const finished = calls;
    await tick(5000);
    expect(calls).toBe(finished);
  });

  it("keeps Turn on's download when a status read from window focus would answer late", async () => {
    vi.useFakeTimers();
    let reads = 0;
    let answerLate = (): void => {};
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      const request = input instanceof Request ? input : new Request(input, init);
      if (request.method === "POST") return Response.json(status({ state: "downloading", total: 295_000_000 }));
      reads += 1;
      if (reads === 1) return Response.json(status({ download_bytes: 295_000_000 }));
      return new Promise<Response>((resolve) => {
        answerLate = () => resolve(Response.json(status({ download_bytes: 295_000_000 })));
      });
    });
    renderSettings();
    await tick(0);

    window.dispatchEvent(new Event("focus"));
    await fireEvent.click(screen.getByRole("button", { name: "Turn on" }));
    await tick(0);
    answerLate();
    await tick(0);

    expect(screen.queryByRole("button", { name: "Turn on" })).toBeNull();
    expect(screen.getByRole("progressbar")).toBeTruthy();
  });

  it("reloads after a restart from another section", async () => {
    const reads = [
      status({ state: "unavailable", error: "Search by meaning couldn't start." }),
      status({ state: "on" }),
    ];
    vi.stubGlobal("fetch", async () => Response.json(reads.length > 1 ? reads.shift()! : reads[0]!));
    const view = renderWithAppRuntime(SearchByMeaningSettings, { restarting: false });

    expect(await screen.findByText("Search by meaning couldn't start.")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Restart now" })).toBeNull();
    for (const restarting of [true, false]) {
      await view.rerender({ component: SearchByMeaningSettings, componentProps: { restarting } });
    }
    expect(await screen.findByText("On")).toBeTruthy();
  });

  it("reads one status at a time while a read stalls", async () => {
    vi.useFakeTimers();
    let reads = 0;
    vi.stubGlobal("fetch", async () => {
      reads += 1;
      if (reads === 1) {
        return Response.json(status({ state: "downloading", downloaded: 120_000_000, total: 295_000_000 }));
      }
      return new Promise<Response>(() => {});
    });
    renderSettings();

    await tick(5000);
    expect(reads).toBe(2);
  });
});
