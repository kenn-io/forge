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

const restarting = "Restarting Forge to apply this. Running workspaces keep running.";

type Call = { method: string; body?: unknown };

function stubStatus(reads: SearchByMeaningStatus[], turnOn?: SearchByMeaningStatus): Call[] {
  const calls: Call[] = [];
  vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
    const request = input instanceof Request ? input : new Request(input, init);
    // A finished restart rereads the page's settings.
    if (new URL(request.url).pathname === "/api/v1/settings/local") return Response.json({});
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

  it("shows the download size, then progress, then the restart", async () => {
    vi.useFakeTimers();
    const calls = stubStatus(
      [
        status({ download_bytes: 295_000_000 }),
        status({ state: "downloading", downloaded: 120_000_000, total: 295_000_000 }),
        status({ state: "restart" }),
        status({ state: "on" }),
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
    expect(screen.getByText(restarting)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Restart now" })).toBeNull();
    // The extra time lets the settings read finish before the status shows.
    await tick(1100);
    expect(screen.getByText("On")).toBeTruthy();
    expect(calls.filter((call) => call.method === "POST")).toEqual([
      { method: "POST", body: { shown_bytes: 295_000_000 } },
    ]);
  });

  it("hands the page the settings its own restart changed", async () => {
    vi.useFakeTimers();
    const reads = [status({ state: "on" }), status({ state: "restart" }), status({ state: "off" })];
    const local = { mcp: { active_url: "http://127.0.0.1:8092/mcp", restart_required: false } };
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      const request = input instanceof Request ? input : new Request(input, init);
      if (new URL(request.url).pathname === "/api/v1/settings/local") return Response.json(local);
      if (request.method === "DELETE") return Response.json(status({ state: "restart" }));
      return Response.json(reads.length > 1 ? reads.shift()! : reads[0]!);
    });
    const onRestarted = vi.fn();
    renderWithAppRuntime(SearchByMeaningSettings, { onRestarted });
    await tick(0);

    await fireEvent.click(screen.getByRole("button", { name: "Turn off" }));
    await tick(1000);
    expect(onRestarted).not.toHaveBeenCalled();
    await tick(5000);
    expect(onRestarted.mock.calls).toEqual([[local]]);
    expect(screen.queryByText(restarting)).toBeNull();
  });

  it("offers Restart now with the reason when Forge can't restart itself", async () => {
    vi.useFakeTimers();
    const calls = stubStatus([status({ state: "restart", error: "Port 8091 is already in use." })]);
    renderSettings();
    await tick(0);

    expect(screen.getByRole("alert").textContent).toBe("Port 8091 is already in use.");
    expect(screen.getByRole("button", { name: "Restart now" })).toBeTruthy();
    expect(screen.queryByText(restarting)).toBeNull();
    await tick(5000);
    expect(calls).toHaveLength(1);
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
      status({ state: "restart" }),
    );
    renderSettings();

    expect(await screen.findByText("Uses Ollama on this computer")).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Turn on" }));

    expect(await screen.findByText(restarting)).toBeTruthy();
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
    ["a model that couldn't start", status({ state: "unavailable" })],
    ["a repair that failed", status({ state: "failed", repairable: true, error: "Couldn't turn on." })],
  ])("offers Turn off for %s", async (_name, current) => {
    const methods: string[] = [];
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      const request = input instanceof Request ? input : new Request(input, init);
      methods.push(request.method);
      return Response.json(request.method === "DELETE" ? status({ state: "restart" }) : current);
    });
    renderSettings();

    await fireEvent.click(await screen.findByRole("button", { name: "Turn off" }));

    expect(await screen.findByText(restarting)).toBeTruthy();
    expect(methods.filter((method) => method !== "GET")).toEqual(["DELETE"]);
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

  it("says when search by meaning couldn't start", async () => {
    stubStatus([status({ state: "unavailable" })]);
    renderSettings();

    expect(
      await screen.findByText("Search by meaning couldn't start. Restart Forge to try again, or check Forge's log."),
    ).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Restart now" })).toBeNull();
  });

  it.each([
    ["the settings' restart flag changes", [{ restartRequired: true }, { restartRequired: false }]],
    ["a restart from another section", [{ restarting: false }, { restarting: true }, { restarting: false }]],
  ])("reloads when %s", async (_trigger, props) => {
    const reads = [status({ state: "restart", error: "Port in use." }), status({ state: "on" })];
    vi.stubGlobal("fetch", async () => Response.json(reads.length > 1 ? reads.shift()! : reads[0]!));
    const onRestarted = vi.fn();
    const [first, ...rest] = props;
    const view = renderWithAppRuntime(SearchByMeaningSettings, { onRestarted, ...first });

    expect(await screen.findByText("Restart Forge to apply search by meaning changes.")).toBeTruthy();
    for (const next of rest) {
      await view.rerender({ component: SearchByMeaningSettings, componentProps: { onRestarted, ...next } });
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
    renderWithAppRuntime(SearchByMeaningSettings, { onRestarted: vi.fn() });

    await tick(5000);
    expect(reads).toBe(2);
  });
});
