import { Effect } from "effect";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { makeAppRuntime, type OwnedAppRuntime } from "../app/runtime.js";
import { refreshToolingStatus, resolveToolingStatus, resetToolingStatusForTest } from "./tooling-status.svelte.js";
import type { ToolingStatusValue } from "./tooling-status.svelte.js";

const serverStatus: ToolingStatusValue = {
  git: { available: true, version: "2.44.0" },
  gh: { available: true, authenticated: true, user: "octocat", host: "github.com" },
  glab: { available: false, authenticated: false },
};

let runtime: OwnedAppRuntime;

function toolingResponse(status: ToolingStatusValue): Response {
  return new Response(JSON.stringify(status), {
    status: 200,
    headers: { "Content-Type": "application/json" },
  });
}

beforeEach(() => {
  runtime = makeAppRuntime();
});

afterEach(async () => {
  await Effect.runPromise(runtime.disposeEffect);
  resetToolingStatusForTest();
  vi.unstubAllGlobals();
});

describe("resolveToolingStatus", () => {
  it("refreshes a cached status after a connection", async () => {
    const initial = { ...serverStatus, gh: { available: false, authenticated: false } };
    const fetcher = vi
      .fn()
      .mockResolvedValueOnce(toolingResponse(initial))
      .mockResolvedValue(toolingResponse(serverStatus));
    vi.stubGlobal("fetch", fetcher);
    resolveToolingStatus(runtime);
    await vi.waitFor(() => expect(resolveToolingStatus(runtime)).toEqual(initial));
    await runtime.runCommand(refreshToolingStatus, {
      operation: "refresh tooling",
      safeContext: {},
      onFailure: () => {},
    }).exit;
    expect(resolveToolingStatus(runtime)).toEqual(serverStatus);
    expect(fetcher).toHaveBeenCalledTimes(2);
    const url = (call: unknown[]) => new URL(new Request(call[0] as RequestInfo, call[1] as RequestInit).url);
    expect(url(fetcher.mock.calls[0]!).searchParams.has("refresh")).toBe(false);
    expect(url(fetcher.mock.calls[1]!).searchParams.get("refresh")).toBe("true");
  });
  it("keeps the last status and reports the failure when a refresh fails", async () => {
    const fetcher = vi
      .fn()
      .mockResolvedValueOnce(toolingResponse(serverStatus))
      .mockResolvedValue(new Response("{}", { status: 500, headers: { "Content-Type": "application/problem+json" } }));
    vi.stubGlobal("fetch", fetcher);
    resolveToolingStatus(runtime);
    await vi.waitFor(() => expect(resolveToolingStatus(runtime)).toEqual(serverStatus));
    const onFailure = vi.fn();
    await runtime.runCommand(refreshToolingStatus, { operation: "refresh tooling", safeContext: {}, onFailure }).exit;
    expect(onFailure).toHaveBeenCalled();
    expect(resolveToolingStatus(runtime)).toEqual(serverStatus);
  });
  it("fetches the server probe once in standalone mode", async () => {
    const fetcher = vi.fn(async () => toolingResponse(serverStatus));
    vi.stubGlobal("fetch", fetcher);

    expect(resolveToolingStatus(runtime)).toBeUndefined();
    resolveToolingStatus(runtime);
    await vi.waitFor(() => {
      expect(resolveToolingStatus(runtime)).toEqual(serverStatus);
    });
    expect(fetcher).toHaveBeenCalledTimes(1);
  });

  it("leaves the status unknown when the standalone fetch fails", async () => {
    const fetcher = vi.fn(async () => {
      throw new Error("server unreachable");
    });
    vi.stubGlobal("fetch", fetcher);

    expect(resolveToolingStatus(runtime)).toBeUndefined();
    await Promise.resolve();
    await Promise.resolve();
    expect(resolveToolingStatus(runtime)).toBeUndefined();
    expect(fetcher).toHaveBeenCalledTimes(1);
  });

  it("aborts a disposed runtime's probe and lets a replacement runtime retry", async () => {
    const signals: AbortSignal[] = [];
    const fetcher = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const request = new Request(input, init);
      signals.push(request.signal);
      return new Promise<Response>(() => undefined);
    });
    vi.stubGlobal("fetch", fetcher);
    expect(resolveToolingStatus(runtime)).toBeUndefined();
    await vi.waitFor(() => expect(fetcher).toHaveBeenCalledTimes(1));

    await Effect.runPromise(runtime.disposeEffect);
    expect(signals[0]?.aborted).toBe(true);
    runtime = makeAppRuntime();
    resetToolingStatusForTest();
    expect(resolveToolingStatus(runtime)).toBeUndefined();

    await vi.waitFor(() => expect(fetcher).toHaveBeenCalledTimes(2));
  });
});
