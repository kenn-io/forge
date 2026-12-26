import { afterEach, assert, it, vi } from "@effect/vitest";
import { Deferred, Effect, Fiber, Layer } from "effect";
import { TestClock } from "effect/testing";
import { GeneratedApiLive } from "../api/generated-api.js";
import type {
  SettingsResponse as GeneratedSettingsResponse,
  UpdateFleetSettingsInputBody,
} from "../api/generated/models/index.js";
import { DEFAULT_TERMINAL_SETTINGS } from "../api/types.js";
import { StreamingFetchLive } from "../browser/streaming-fetch.js";
import { makeStartupSnapshot } from "../../test/startupSnapshot.js";
import { StartupWorkflowLive } from "../app/startup-workflow.js";
import { SettingsWorkflow, SettingsWorkflowLive, settingsErrorMessage } from "./settings-workflow.js";

type SettingsResponse = GeneratedSettingsResponse;
type FleetSettingsUpdate = UpdateFleetSettingsInputBody;

function makeSettings(repos: SettingsResponse["repos"] = []): SettingsResponse {
  return makeStartupSnapshot({
    repos,
    terminal: { ...DEFAULT_TERMINAL_SETTINGS, retained_sessions: 0 },
  });
}

const StartupTestLayer = Layer.provideMerge(StartupWorkflowLive, Layer.mergeAll(GeneratedApiLive, StreamingFetchLive));
const SettingsTestLayer = Layer.provideMerge(SettingsWorkflowLive, StartupTestLayer);

afterEach(() => {
  vi.unstubAllGlobals();
});

it.layer(SettingsTestLayer, { excludeTestServices: true })("restart", (it) => {
  it.effect(
    "reconnects after restart",
    () =>
      Effect.gen(function* () {
        const workflow = yield* SettingsWorkflow;
        for (const testCase of [
          "fleet",
          "sync",
          "notifications",
          "search by meaning",
          "lost response",
          "read errors",
        ] as const) {
          const settings = makeSettings();
          let posts = 0;
          let reads = 0;
          vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
            const request = input instanceof Request ? input : new Request(input, init);
            if (request.method === "POST") {
              posts++;
              assert.strictEqual(new URL(request.url).pathname, "/api/v1/settings/restart");
              if (testCase === "lost response") throw new TypeError("response lost");
              return new Response(null, { status: 202 });
            }
            reads++;
            if (testCase === "read errors" && reads <= 3) throw new TypeError("connection lost");
            const pending = reads < (testCase === "read errors" ? 5 : 2);
            return Response.json({
              ...settings,
              fleet: { ...settings.fleet, restart_required: testCase === "fleet" && pending },
              mcp: {
                ...settings.mcp,
                restart_required: ["lost response", "read errors"].includes(testCase) && pending,
              },
              sync: { ...settings.sync, restart_required: testCase === "sync" && pending },
              notifications: { ...settings.notifications, restart_required: testCase === "notifications" && pending },
              search_by_meaning_restart_required: testCase === "search by meaning" && pending,
            });
          });
          const result = yield* workflow.restart;
          assert.strictEqual(posts, 1);
          assert.strictEqual(reads, testCase === "read errors" ? 5 : 2);
          assert.isFalse(result.fleet.restart_required);
          assert.isFalse(result.mcp.restart_required);
          assert.isNotTrue(result.search_by_meaning_restart_required);
        }
      }),
    20000,
  );
  it.effect("allows other saves while waiting for Forge to restart", () =>
    Effect.gen(function* () {
      const settings = makeSettings();
      let releaseRead = () => {};
      let markReadStarted = () => {};
      const readStarted = new Promise<void>((resolve) => {
        markReadStarted = resolve;
      });
      const readGate = new Promise<void>((resolve) => {
        releaseRead = resolve;
      });
      vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
        const request = input instanceof Request ? input : new Request(input, init);
        if (request.method === "POST") return new Response(null, { status: 202 });
        if (request.method === "PUT") return Response.json(settings);
        markReadStarted();
        await readGate;
        return Response.json({ ...settings, mcp: { ...settings.mcp, restart_required: false } });
      });
      const workflow = yield* SettingsWorkflow;
      const restarting = yield* Effect.forkChild(workflow.restart);
      yield* Effect.promise(() => readStarted);
      try {
        const saved = yield* workflow.persist(() => ({ terminal: { ...settings.terminal, font_size: 14 } }));
        assert.deepStrictEqual(saved, settings);
      } finally {
        releaseRead();
      }
      yield* Fiber.join(restarting);
    }),
  );
});

it.layer(SettingsTestLayer, { buildPerTest: true })("restart timeout", (it) => {
  it.effect("aborts an in-flight restart at the overall deadline", () =>
    Effect.gen(function* () {
      const settings = makeSettings();
      let release!: (response: Response) => void;
      const saveStarted = yield* Deferred.make<void>();
      const postStarted = yield* Deferred.make<void>();
      const postAborted = yield* Deferred.make<void>();
      let puts = 0;
      vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
        const request = input instanceof Request ? input : new Request(input, init);
        if (request.method === "PUT" && ++puts === 1) {
          Effect.runSync(Deferred.succeed(saveStarted, undefined));
          return new Promise<Response>((resolve) => {
            release = resolve;
          });
        }
        if (request.method === "POST") {
          Effect.runSync(Deferred.succeed(postStarted, undefined));
          return new Promise<Response>((_resolve, reject) => {
            request.signal.addEventListener(
              "abort",
              () => {
                Effect.runSync(Deferred.succeed(postAborted, undefined));
                reject(request.signal.reason);
              },
              { once: true },
            );
          });
        }
        return Response.json(settings);
      });
      const workflow = yield* SettingsWorkflow;
      const save = yield* Effect.forkChild(workflow.persist(() => ({ mcp: { enabled: true } })));
      yield* Deferred.await(saveStarted);
      const restart = yield* Effect.forkChild(Effect.flip(workflow.restart));
      yield* TestClock.adjust("235 seconds");
      release(Response.json(settings));
      yield* Fiber.join(save);
      yield* Deferred.await(postStarted);
      yield* TestClock.adjust("5 seconds");
      assert.strictEqual((yield* Fiber.join(restart))._tag, "SettingsRestartTimeout");
      yield* Deferred.await(postAborted);
      yield* workflow.persist(() => ({ mcp: { enabled: false } }));
      assert.strictEqual(puts, 2);
    }),
  );
  it.effect("does not restart after expiring behind an earlier save", () =>
    Effect.gen(function* () {
      const settings = makeSettings();
      let release!: (response: Response) => void;
      const started = yield* Deferred.make<void>();
      let posts = 0;
      let puts = 0;
      vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
        const request = input instanceof Request ? input : new Request(input, init);
        if (request.method === "POST") posts++;
        if (request.method === "PUT" && ++puts === 1) {
          Effect.runSync(Deferred.succeed(started, undefined));
          return new Promise<Response>((resolve) => {
            release = resolve;
          });
        }
        return Response.json(settings);
      });
      const workflow = yield* SettingsWorkflow;
      const save = yield* Effect.forkChild(workflow.persist(() => ({ mcp: { enabled: true } })));
      yield* Deferred.await(started);
      const restart = yield* Effect.forkChild(Effect.flip(workflow.restart));
      yield* TestClock.adjust("4 minutes");
      assert.strictEqual((yield* Fiber.join(restart))._tag, "SettingsRestartTimeout");
      release(Response.json(settings));
      yield* Fiber.join(save);
      yield* workflow.persist(() => ({ mcp: { enabled: false } }));
      assert.strictEqual(posts, 0);
      assert.strictEqual(puts, 2);
    }),
  );
  it.effect("reports a timeout when Forge has not returned after four minutes", () =>
    Effect.gen(function* () {
      let posts = 0;
      let markReadStarted = () => {};
      const readStarted = new Promise<void>((resolve) => {
        markReadStarted = resolve;
      });
      vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
        const request = input instanceof Request ? input : new Request(input, init);
        if (request.method === "POST") {
          posts++;
          return new Response(null, { status: 202 });
        }
        markReadStarted();
        return new Promise<Response>((_resolve, reject) => {
          request.signal.addEventListener("abort", () => reject(request.signal.reason), { once: true });
        });
      });
      const workflow = yield* SettingsWorkflow;
      const restart = yield* Effect.forkChild(Effect.flip(workflow.restart));
      yield* Effect.promise(() => readStarted);
      yield* TestClock.adjust("239 seconds");
      assert.isUndefined(restart.pollUnsafe());
      yield* TestClock.adjust("1 second");
      const failure = yield* Fiber.join(restart);
      assert.strictEqual(failure._tag, "SettingsRestartTimeout");
      assert.strictEqual(
        settingsErrorMessage(failure),
        "Couldn't confirm Forge restarted. Check its log or try again.",
      );
      assert.strictEqual(posts, 1);
    }),
  );
  it.effect("stops a restart request that never finishes and lets later saves run", () =>
    Effect.gen(function* () {
      const settings = makeSettings();
      let puts = 0;
      vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
        const request = input instanceof Request ? input : new Request(input, init);
        if (request.method === "POST") {
          return new Promise<Response>((_resolve, reject) => {
            request.signal.addEventListener("abort", () => reject(request.signal.reason), { once: true });
          });
        }
        if (request.method === "PUT") {
          puts++;
          return Response.json(settings);
        }
        return Response.json({ ...settings, mcp: { ...settings.mcp, restart_required: true } });
      });
      const workflow = yield* SettingsWorkflow;
      const restart = yield* Effect.forkChild(Effect.flip(workflow.restart));
      yield* TestClock.adjust("10 seconds");
      yield* workflow.persist(() => ({ mcp: { enabled: true } }));
      assert.strictEqual(puts, 1);
      yield* Fiber.interrupt(restart);
    }),
  );
  it.effect("explains sign-in when the restart cleared the browser session", () =>
    Effect.gen(function* () {
      vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
        const request = input instanceof Request ? input : new Request(input, init);
        if (request.method === "POST") return new Response(null, { status: 202 });
        return Response.json(
          { code: "unauthorized", detail: "sign in required", type: "about:blank" },
          { status: 401 },
        );
      });
      const workflow = yield* SettingsWorkflow;
      const failure = yield* Effect.flip(workflow.restart);
      assert.strictEqual(failure._tag, "SettingsRestartSignInRequired");
    }),
  );
});

it.layer(SettingsTestLayer)("ordered settings writes", (it) => {
  it.effect("reads local settings after previously submitted saves finish", () =>
    Effect.gen(function* () {
      let releaseSave = () => {};
      const saveGate = new Promise<void>((resolve) => {
        releaseSave = resolve;
      });
      let settings = makeSettings();
      const requests: string[] = [];
      vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
        const request = input instanceof Request ? input : new Request(input, init);
        requests.push(request.method);
        if (request.method === "PUT") {
          await saveGate;
          const update = await request.json();
          settings = { ...settings, ...update };
        }
        return Response.json(settings);
      });
      const workflow = yield* SettingsWorkflow;
      const save = yield* Effect.forkChild(
        workflow.persist(() => ({
          activity: { ...settings.activity, time_range: "90d", item_types: ["pr"], event_types: ["comment", "review"] },
        })),
      );
      yield* Effect.yieldNow;
      const read = yield* Effect.forkChild(workflow.readLocal);
      yield* Effect.yieldNow;
      try {
        assert.deepStrictEqual(requests, ["PUT"]);
      } finally {
        releaseSave();
      }
      yield* Fiber.join(save);
      const loaded = yield* Fiber.join(read);
      assert.strictEqual(loaded.activity.time_range, "90d");
      assert.deepStrictEqual(loaded.activity.item_types, ["pr"]);
      assert.deepStrictEqual(loaded.activity.event_types, ["comment", "review"]);
    }),
  );

  it.effect("cancels an abandoned local read so later saves can finish", () =>
    Effect.gen(function* () {
      let requestSignal: AbortSignal | undefined;
      let releaseRead = () => {};
      let markReadStarted = () => {};
      const readStarted = new Promise<void>((resolve) => {
        markReadStarted = resolve;
      });
      const settings = makeSettings();
      vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
        const request = input instanceof Request ? input : new Request(input, init);
        if (request.method === "GET") {
          assert.strictEqual(new URL(request.url).pathname, "/api/v1/settings/local");
          requestSignal = request.signal;
          return new Promise<Response>((resolve, reject) => {
            releaseRead = () => resolve(Response.json(settings));
            request.signal.addEventListener("abort", () => reject(request.signal.reason), { once: true });
            markReadStarted();
          });
        }
        assert.strictEqual(request.method, "PUT");
        assert.strictEqual(new URL(request.url).pathname, "/api/v1/settings");
        const update = await request.json();
        assert.strictEqual(update.terminal.font_size, 14);
        return Response.json({ ...settings, terminal: { ...settings.terminal, font_size: 14 } });
      });
      const workflow = yield* SettingsWorkflow;
      const read = yield* Effect.forkChild(workflow.readLocal);
      yield* Effect.promise(() => readStarted);
      try {
        yield* Fiber.interrupt(read);
        assert.isTrue(requestSignal?.aborted);

        const saved = yield* workflow.persist(() => ({ terminal: { ...settings.terminal, font_size: 14 } }));
        assert.strictEqual(saved.terminal.font_size, 14);
      } finally {
        releaseRead();
      }
    }),
  );

  it.effect("skips an abandoned read waiting for a save without cancelling that save", () =>
    Effect.gen(function* () {
      let releaseSave = () => {};
      const saveGate = new Promise<void>((resolve) => {
        releaseSave = resolve;
      });
      let markSaveStarted = () => {};
      const saveStarted = new Promise<void>((resolve) => {
        markSaveStarted = resolve;
      });
      let settings = makeSettings();
      const requests: string[] = [];
      vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
        const request = input instanceof Request ? input : new Request(input, init);
        requests.push(request.method);
        if (request.method === "PUT") {
          markSaveStarted();
          await saveGate;
          const update = await request.json();
          settings = { ...settings, terminal: { ...settings.terminal, ...update.terminal } };
        }
        return Response.json(settings);
      });
      const workflow = yield* SettingsWorkflow;
      const save = yield* Effect.forkChild(
        workflow.persist(() => ({ terminal: { ...settings.terminal, font_size: 14 } })),
      );
      yield* Effect.promise(() => saveStarted);
      const read = yield* Effect.forkChild(workflow.readLocal);
      yield* Effect.yieldNow;
      try {
        yield* Fiber.interrupt(read);
      } finally {
        releaseSave();
      }
      assert.strictEqual((yield* Fiber.join(save)).terminal.font_size, 14);
      const saved = yield* workflow.persist(() => ({ terminal: { ...settings.terminal, font_size: 16 } }));
      assert.strictEqual(saved.terminal.font_size, 16);
      assert.deepStrictEqual(requests, ["PUT", "PUT"]);
    }),
  );

  it.effect("reconciles notification, retention, and Activity saves after a lost response", () =>
    Effect.gen(function* () {
      const workflow = yield* SettingsWorkflow;
      for (const field of ["notifications", "retention"] as const) {
        for (const committed of [true, false]) {
          const settings = makeSettings();
          const snapshot = {
            ...settings,
            notifications: { ...settings.notifications, mode: committed ? ("off" as const) : ("on" as const) },
            activity: { ...settings.activity, default_branch_retention_days: committed ? 180 : 90 },
          };
          vi.stubGlobal("fetch", (input: RequestInfo | URL, init?: RequestInit) => {
            const request = input instanceof Request ? input : new Request(input, init);
            return request.method === "PUT"
              ? Promise.reject(new TypeError("response lost"))
              : Promise.resolve(Response.json(snapshot));
          });
          const result = workflow.persist(() =>
            field === "notifications" ? { notifications: { mode: "off" } } : { sync: { branch_retention_days: 180 } },
          );
          if (committed) assert.deepStrictEqual(yield* result, snapshot);
          else assert.strictEqual((yield* Effect.flip(result))._tag, "TransientTransportError");
        }
      }
      const settings = makeSettings();
      const { default_branch_retention_days: _retention, ...activity } = {
        ...settings.activity,
        hide_bots: !settings.activity.hide_bots,
      };
      const saved = {
        ...settings,
        activity: { ...Object.fromEntries(Object.entries(activity).reverse()), default_branch_retention_days: 180 },
      };
      vi.stubGlobal("fetch", (input: RequestInfo | URL, init?: RequestInit) => {
        const request = input instanceof Request ? input : new Request(input, init);
        return request.method === "PUT"
          ? Promise.reject(new TypeError("response lost"))
          : Promise.resolve(Response.json(saved));
      });
      assert.deepStrictEqual(yield* workflow.persist(() => ({ activity })), saved);
    }),
  );

  it.effect("confirms a partial ACP update after its response is lost", () =>
    Effect.gen(function* () {
      const saved = { ...makeSettings(), acp: { font_family: "serif", font_size: 18 } };
      vi.stubGlobal("fetch", (input: RequestInfo | URL, init?: RequestInit) => {
        const request = input instanceof Request ? input : new Request(input, init);
        return request.method === "PUT"
          ? Promise.reject(new TypeError("response lost after commit"))
          : Promise.resolve(Response.json(saved));
      });
      const workflow = yield* SettingsWorkflow;
      const result = yield* workflow.persist(() => ({ acp: { font_size: 18 } }));
      assert.deepStrictEqual(result.acp, { font_family: "serif", font_size: 18 });
    }),
  );

  it.effect("rejects ACP recovery when the requested field was not persisted", () =>
    Effect.gen(function* () {
      vi.stubGlobal("fetch", (input: RequestInfo | URL, init?: RequestInit) => {
        const request = input instanceof Request ? input : new Request(input, init);
        return request.method === "PUT"
          ? Promise.reject(new TypeError("response lost before commit"))
          : Promise.resolve(Response.json(makeSettings()));
      });
      const workflow = yield* SettingsWorkflow;
      const failure = yield* Effect.flip(workflow.persist(() => ({ acp: { font_family: "serif" } })));
      assert.strictEqual(failure._tag, "TransientTransportError");
    }),
  );

  // What the form sends for the Rex socket, and what the server answers with.
  for (const socket of [
    { name: "an empty socket the server leaves out", sent: "", stored: undefined },
    {
      name: "a socket path the server returns as a URL",
      sent: "/run/user/1000/my rex/server.sock",
      stored: "unix:///run/user/1000/my%20rex/server.sock",
    },
  ]) {
    it.effect(`confirms a terminal save with ${socket.name} after its response is lost`, () =>
      Effect.gen(function* () {
        const original = makeSettings();
        const { rex_endpoint: _, ...terminal } = original.terminal;
        const saved = {
          ...original,
          terminal: {
            ...terminal,
            backend: "rex" as const,
            font_size: 14,
            ...(socket.stored ? { rex_endpoint: socket.stored } : {}),
          },
        };
        let committed = false;
        vi.stubGlobal("fetch", (input: RequestInfo | URL, init?: RequestInit) => {
          const request = input instanceof Request ? input : new Request(input, init);
          if (request.method === "PUT") {
            committed = true;
            return Promise.reject(new TypeError("response lost after commit"));
          }
          return Promise.resolve(Response.json(committed ? saved : original));
        });
        const workflow = yield* SettingsWorkflow;
        const result = yield* workflow.persist(() => ({
          terminal: { ...original.terminal, backend: "rex" as const, rex_endpoint: socket.sent, font_size: 14 },
        }));
        assert.strictEqual(result.terminal.font_size, 14);
        assert.strictEqual(result.terminal.backend, "rex");
      }),
    );
  }

  it.effect("rejects terminal recovery when the host kept another Rex socket", () =>
    Effect.gen(function* () {
      const original = makeSettings();
      const held = {
        ...original,
        terminal: {
          ...original.terminal,
          backend: "rex" as const,
          rex_endpoint: "unix:///run/user/1000/rex/server.sock",
        },
      };
      vi.stubGlobal("fetch", (input: RequestInfo | URL, init?: RequestInit) => {
        const request = input instanceof Request ? input : new Request(input, init);
        return request.method === "PUT"
          ? Promise.reject(new TypeError("response lost before commit"))
          : Promise.resolve(Response.json(held));
      });
      const workflow = yield* SettingsWorkflow;
      const failure = yield* Effect.flip(
        workflow.persist(() => ({
          terminal: { ...original.terminal, backend: "rex" as const, rex_endpoint: "/run/user/1000/other/server.sock" },
        })),
      );
      assert.strictEqual(failure._tag, "TransientTransportError");
    }),
  );

  it.effect("serializes fleet updates behind shared settings writes", () =>
    Effect.gen(function* () {
      let releaseFirstResponse = () => {};
      const firstResponse = new Promise<void>((resolve) => {
        releaseFirstResponse = resolve;
      });
      const observedFontSizes: number[] = [];
      const observedRequests: string[] = [];
      const settings = makeSettings();
      const fleetUpdate = {
        enabled: true,
        peer_timeout: "4s",
        sessions: { include_unmanaged_details: false },
      } satisfies FleetSettingsUpdate;
      let currentFleet = settings.fleet;
      const fetch: typeof globalThis.fetch = (input, init) => {
        const request = input instanceof Request ? input : new Request(input, init);
        const path = new URL(request.url).pathname;
        observedRequests.push(`${request.method} ${path}`);
        if (request.method === "GET" && path.endsWith("/settings")) {
          return Promise.resolve(Response.json({ ...settings, fleet: currentFleet }));
        }
        return request
          .clone()
          .json()
          .then((body: unknown) => {
            if (path.endsWith("/settings/fleet")) {
              currentFleet = { ...settings.fleet, ...fleetUpdate, restart_required: true };
              return Response.json(currentFleet);
            }
            if (
              typeof body !== "object" ||
              body === null ||
              !("terminal" in body) ||
              typeof body.terminal !== "object" ||
              body.terminal === null ||
              !("font_size" in body.terminal) ||
              typeof body.terminal.font_size !== "number"
            ) {
              return Response.json({ detail: "invalid settings request" }, { status: 400 });
            }
            observedFontSizes.push(body.terminal.font_size);
            const response = Response.json({
              ...settings,
              terminal: { ...settings.terminal, font_size: body.terminal.font_size },
            });
            if (observedFontSizes.length === 1) {
              return firstResponse.then(() => response);
            }
            return response;
          });
      };
      vi.stubGlobal("fetch", fetch);

      const workflow = yield* SettingsWorkflow;
      const first = yield* Effect.forkChild(
        workflow.persist(() => ({ terminal: { ...settings.terminal, font_size: 13 } })),
      );
      yield* Effect.yieldNow;
      const second = yield* Effect.forkChild(workflow.updateFleet(fleetUpdate));
      yield* Effect.yieldNow;

      assert.deepStrictEqual(observedFontSizes, [13]);
      assert.deepStrictEqual(observedRequests, ["PUT /api/v1/settings"]);
      releaseFirstResponse();
      yield* Fiber.join(first);
      const updated = yield* Fiber.join(second);
      assert.isTrue(updated.enabled);
      assert.deepStrictEqual(observedRequests, ["PUT /api/v1/settings", "PUT /api/v1/settings/fleet"]);
    }),
  );

  it.effect("does not turn a committed repository removal into a refresh failure", () =>
    Effect.gen(function* () {
      const observedRequests: string[] = [];
      const fetch: typeof globalThis.fetch = (input, init) => {
        const request = input instanceof Request ? input : new Request(input, init);
        const path = new URL(request.url).pathname;
        observedRequests.push(`${request.method} ${path}`);
        if (request.method === "DELETE") return Promise.resolve(new Response(null, { status: 204 }));
        return Promise.reject(new Error("settings refresh unavailable"));
      };
      vi.stubGlobal("fetch", fetch);

      const workflow = yield* SettingsWorkflow;
      yield* workflow.removeRepo("acme", "api", { provider: "github", host: "github.com" });

      assert.deepStrictEqual(observedRequests, ["DELETE /api/v1/repo/github/acme/api"]);
    }),
  );

  it.effect("reports a tracking glob the server still has after its removal fails", () =>
    Effect.gen(function* () {
      const glob = {
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "lib-*",
        repo_path: "acme/lib-*",
        is_glob: true,
        matched_repo_count: 2,
        hidden_from_ui: false,
        issue_pr_references: true,
      };
      const workflow = yield* SettingsWorkflow;
      for (const testCase of [
        { remaining: [glob], outcome: "Failure" },
        { remaining: [], outcome: "Success" },
      ]) {
        vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
          const request = input instanceof Request ? input : new Request(input, init);
          if (request.method === "DELETE") throw new TypeError("connection lost");
          return Response.json(makeSettings(testCase.remaining));
        });

        const exit = yield* Effect.exit(
          workflow.removeRepo("acme", "lib-*", { provider: "github", host: "github.com" }),
        );

        assert.strictEqual(exit._tag, testCase.outcome);
      }
    }),
  );

  it.effect("aborts the generated preview request when its fiber is interrupted", () =>
    Effect.gen(function* () {
      let requestSignal: AbortSignal | undefined;
      let markStarted = () => {};
      const started = new Promise<void>((resolve) => {
        markStarted = resolve;
      });
      const fetch: typeof globalThis.fetch = (input, init) => {
        const request = input instanceof Request ? input : new Request(input, init);
        requestSignal = request.signal;
        markStarted();
        return new Promise(() => {});
      };
      vi.stubGlobal("fetch", fetch);

      const workflow = yield* SettingsWorkflow;
      const preview = yield* Effect.forkChild(
        workflow.previewRepos("acme", "*", { provider: "github", host: "github.com" }),
      );
      yield* Effect.promise(() => started);
      yield* Fiber.interrupt(preview);

      assert.isTrue(requestSignal?.aborted);
    }),
  );

  it.effect("keeps a repository added by another window when its clone path is rejected", () =>
    Effect.gen(function* () {
      const observedRequests: string[] = [];
      vi.stubGlobal("fetch", (input: RequestInfo | URL, init?: RequestInit) => {
        const request = input instanceof Request ? input : new Request(input, init);
        observedRequests.push(request.method);
        return Promise.resolve(
          request.method === "POST"
            ? Response.json({ repos: [], added: [] })
            : Response.json(
                { code: "validationError", detail: "clone path does not exist", type: "about:blank" },
                { status: 400 },
              ),
        );
      });
      const workflow = yield* SettingsWorkflow;
      const failure = yield* Effect.flip(
        workflow.promoteRepo(
          { provider: "github", host: "github.com", owner: "acme", name: "api", repo_path: "acme/api" },
          "/missing/api",
          false,
        ),
      );
      assert.strictEqual(failure._tag, "ApiProblemError");
      assert.deepStrictEqual(observedRequests, ["POST", "PUT"]);
    }),
  );

  it.effect("rolls back a newly added exact repository when its clone path is rejected", () =>
    Effect.gen(function* () {
      const observedRequests: string[] = [];
      const fetch: typeof globalThis.fetch = (input, init) => {
        const request = input instanceof Request ? input : new Request(input, init);
        const path = new URL(request.url).pathname;
        observedRequests.push(`${request.method} ${path}`);
        if (request.method === "POST")
          return Promise.resolve(
            Response.json({
              repos: [],
              added: [
                { provider: "github", platform_host: "github.com", owner: "acme", name: "api", repo_path: "acme/api" },
              ],
            }),
          );
        if (request.method === "PUT") {
          return Promise.resolve(
            Response.json(
              {
                code: "validationError",
                detail: "clone path does not exist",
                type: "about:blank",
              },
              { status: 400 },
            ),
          );
        }
        return Promise.resolve(new Response(null, { status: 204 }));
      };
      vi.stubGlobal("fetch", fetch);

      const workflow = yield* SettingsWorkflow;
      const failure = yield* Effect.flip(
        workflow.promoteRepo(
          {
            provider: "github",
            host: "github.com",
            owner: "acme",
            name: "api",
            repo_path: "acme/api",
          },
          "/missing/api",
          false,
        ),
      );

      assert.strictEqual(failure._tag, "ApiProblemError");
      assert.deepStrictEqual(observedRequests, [
        "POST /api/v1/repos/bulk",
        "PUT /api/v1/repo/github/acme/api/worktree-base",
        "DELETE /api/v1/repo/github/acme/api",
      ]);
    }),
  );

  it.effect("reports a confirmed surviving repository after rollback fails", () =>
    Effect.gen(function* () {
      const fetch: typeof globalThis.fetch = (input, init) => {
        const request = input instanceof Request ? input : new Request(input, init);
        if (request.method === "POST")
          return Promise.resolve(
            Response.json({
              repos: [],
              added: [
                { provider: "github", platform_host: "github.com", owner: "acme", name: "api", repo_path: "acme/api" },
              ],
            }),
          );
        if (request.method === "GET") {
          return Promise.resolve(
            Response.json(
              makeSettings([
                {
                  provider: "github",
                  platform_host: "github.com",
                  owner: "acme",
                  name: "api",
                  repo_path: "acme/api",
                  is_glob: false,
                  issue_pr_references: false,
                  matched_repo_count: 0,
                  hidden_from_ui: false,
                },
              ]),
            ),
          );
        }
        const detail = request.method === "PUT" ? "clone path does not exist" : "repository removal failed";
        return Promise.resolve(
          Response.json(
            {
              code: request.method === "PUT" ? "validationError" : "upstreamError",
              detail,
              type: "about:blank",
            },
            { status: request.method === "PUT" ? 400 : 502 },
          ),
        );
      };
      vi.stubGlobal("fetch", fetch);

      const workflow = yield* SettingsWorkflow;
      const failure = yield* Effect.flip(
        workflow.promoteRepo(
          {
            provider: "github",
            host: "github.com",
            owner: "acme",
            name: "api",
            repo_path: "acme/api",
          },
          "/missing/api",
          false,
        ),
      );

      assert.strictEqual(failure._tag, "RepoPromotionRollbackError");
      if (failure._tag !== "RepoPromotionRollbackError") return;
      assert.strictEqual(failure.settings.repos[0]?.repo_path, "acme/api");
      assert.strictEqual(
        settingsErrorMessage(failure),
        "clone path does not exist; rollback failed: repository removal failed",
      );
    }),
  );

  it.effect("returns the original promotion failure when reconciliation confirms rollback", () =>
    Effect.gen(function* () {
      const fetch: typeof globalThis.fetch = (input, init) => {
        const request = input instanceof Request ? input : new Request(input, init);
        if (request.method === "POST")
          return Promise.resolve(
            Response.json({
              repos: [],
              added: [
                { provider: "github", platform_host: "github.com", owner: "acme", name: "api", repo_path: "acme/api" },
              ],
            }),
          );
        if (request.method === "GET") return Promise.resolve(Response.json(makeSettings()));
        if (request.method === "DELETE") {
          return Promise.resolve(
            Response.json(
              { code: "upstreamError", detail: "repository removal failed", type: "about:blank" },
              { status: 502 },
            ),
          );
        }
        return Promise.resolve(
          Response.json(
            { code: "validationError", detail: "clone path does not exist", type: "about:blank" },
            { status: 400 },
          ),
        );
      };
      vi.stubGlobal("fetch", fetch);

      const workflow = yield* SettingsWorkflow;
      const failure = yield* Effect.flip(
        workflow.promoteRepo(
          { provider: "github", host: "github.com", owner: "acme", name: "api", repo_path: "acme/api" },
          "/missing/api",
          false,
        ),
      );

      assert.strictEqual(failure._tag, "ApiProblemError");
      assert.strictEqual(settingsErrorMessage(failure), "clone path does not exist");
    }),
  );

  it.effect("reports uncertain promotion state when rollback reconciliation also fails", () =>
    Effect.gen(function* () {
      const fetch: typeof globalThis.fetch = (input, init) => {
        const request = input instanceof Request ? input : new Request(input, init);
        if (request.method === "POST")
          return Promise.resolve(
            Response.json({
              repos: [],
              added: [
                { provider: "github", platform_host: "github.com", owner: "acme", name: "api", repo_path: "acme/api" },
              ],
            }),
          );
        const detail =
          request.method === "PUT"
            ? "clone path does not exist"
            : request.method === "DELETE"
              ? "repository removal failed"
              : "settings unavailable";
        return Promise.resolve(
          Response.json(
            {
              code: request.method === "PUT" ? "validationError" : "upstreamError",
              detail,
              type: "about:blank",
            },
            { status: request.method === "PUT" ? 400 : 502 },
          ),
        );
      };
      vi.stubGlobal("fetch", fetch);

      const workflow = yield* SettingsWorkflow;
      const failure = yield* Effect.flip(
        workflow.promoteRepo(
          {
            provider: "github",
            host: "github.com",
            owner: "delta",
            name: "uncertain-api",
            repo_path: "delta/uncertain-api",
          },
          "/missing/uncertain-api",
          false,
        ),
      );

      assert.strictEqual(failure._tag, "RepoPromotionStateUncertainError");
      assert.strictEqual(
        settingsErrorMessage(failure),
        "clone path does not exist; repository state could not be confirmed. Reload settings before retrying",
      );
    }),
  );

  it.effect("reconciles a previous uncertain promotion before allowing its retry", () =>
    Effect.gen(function* () {
      const repo = {
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "api",
        repo_path: "acme/api",
        is_glob: false,
        issue_pr_references: false,
        matched_repo_count: 0,
        hidden_from_ui: false,
      };
      const configured = makeSettings([repo]);
      const saved = makeSettings([{ ...repo, worktree_base_path: "/worktrees/api" }]);
      const observedRequests: string[] = [];
      let firstAttempt = true;
      let reconciliationRequests = 0;
      const fetch: typeof globalThis.fetch = (input, init) => {
        const request = input instanceof Request ? input : new Request(input, init);
        const path = new URL(request.url).pathname;
        observedRequests.push(`${request.method} ${path}`);
        if (request.method === "POST")
          return Promise.resolve(
            Response.json({
              repos: [],
              added: [
                { provider: "github", platform_host: "github.com", owner: "acme", name: "api", repo_path: "acme/api" },
              ],
            }),
          );
        if (request.method === "GET") {
          reconciliationRequests += 1;
          if (firstAttempt) {
            firstAttempt = false;
            return Promise.resolve(
              Response.json(
                { code: "upstreamError", detail: "settings unavailable", type: "about:blank" },
                { status: 502 },
              ),
            );
          }
          return Promise.resolve(Response.json(configured));
        }
        if (request.method === "DELETE") {
          return Promise.resolve(
            Response.json(
              { code: "upstreamError", detail: "repository removal failed", type: "about:blank" },
              { status: 502 },
            ),
          );
        }
        if (reconciliationRequests === 0) {
          return Promise.resolve(
            Response.json(
              { code: "validationError", detail: "clone path does not exist", type: "about:blank" },
              { status: 400 },
            ),
          );
        }
        return Promise.resolve(Response.json(saved));
      };
      vi.stubGlobal("fetch", fetch);

      const workflow = yield* SettingsWorkflow;
      yield* Effect.exit(
        workflow.promoteRepo(
          { provider: "github", owner: "acme", name: "api", repo_path: "acme/api" },
          "/worktrees/api",
          false,
        ),
      );
      const result = yield* workflow.promoteRepo(
        { provider: "github", owner: "acme", name: "api", repo_path: "acme/api" },
        "/worktrees/api",
        false,
      );

      assert.strictEqual(result.repos[0]?.worktree_base_path, "/worktrees/api");
      assert.deepStrictEqual(observedRequests, [
        "POST /api/v1/repos/bulk",
        "PUT /api/v1/repo/github/acme/api/worktree-base",
        "DELETE /api/v1/repo/github/acme/api",
        "GET /api/v1/settings",
        "GET /api/v1/settings",
        "PUT /api/v1/repo/github/acme/api/worktree-base",
      ]);
    }),
  );

  it.effect("continues promotion after a lost add response when reconciliation finds the exact repository", () =>
    Effect.gen(function* () {
      const observedRequests: string[] = [];
      const configured = makeSettings([
        {
          provider: "github",
          platform_host: "github.com",
          owner: "acme",
          name: "api",
          repo_path: "acme/api",
          is_glob: false,
          issue_pr_references: false,
          matched_repo_count: 0,
          hidden_from_ui: false,
        },
      ]);
      const saved = {
        ...configured,
        repos: configured.repos.map((repo) => ({ ...repo, worktree_base_path: "/worktrees/api" })),
      };
      const fetch: typeof globalThis.fetch = (input, init) => {
        const request = input instanceof Request ? input : new Request(input, init);
        const path = new URL(request.url).pathname;
        observedRequests.push(`${request.method} ${path}`);
        if (request.method === "POST") return Promise.reject(new TypeError("response lost after commit"));
        if (request.method === "GET") return Promise.resolve(Response.json(configured));
        return Promise.resolve(Response.json(saved));
      };
      vi.stubGlobal("fetch", fetch);

      const workflow = yield* SettingsWorkflow;
      const result = yield* workflow.promoteRepo(
        { provider: "github", owner: "acme", name: "api", repo_path: "acme/api" },
        "/worktrees/api",
        false,
      );

      assert.strictEqual(result.repos[0]?.worktree_base_path, "/worktrees/api");
      assert.deepStrictEqual(observedRequests, [
        "POST /api/v1/repos/bulk",
        "GET /api/v1/settings",
        "PUT /api/v1/repo/github/acme/api/worktree-base",
      ]);
    }),
  );

  it.effect("does not confuse a custom-host repository with an omitted default-host promotion", () =>
    Effect.gen(function* () {
      const fetch: typeof globalThis.fetch = (input, init) => {
        const request = input instanceof Request ? input : new Request(input, init);
        if (request.method === "POST")
          return Promise.resolve(
            Response.json({
              repos: [],
              added: [
                { provider: "github", platform_host: "github.com", owner: "acme", name: "api", repo_path: "acme/api" },
              ],
            }),
          );
        if (request.method === "GET") {
          return Promise.resolve(
            Response.json(
              makeSettings([
                {
                  provider: "github",
                  platform_host: "github.enterprise.test",
                  owner: "acme",
                  name: "api",
                  repo_path: "acme/api",
                  is_glob: false,
                  issue_pr_references: false,
                  matched_repo_count: 0,
                  hidden_from_ui: false,
                },
              ]),
            ),
          );
        }
        const detail = request.method === "PUT" ? "clone path does not exist" : "repository removal failed";
        return Promise.resolve(Response.json({ code: "upstreamError", detail, type: "about:blank" }, { status: 502 }));
      };
      vi.stubGlobal("fetch", fetch);

      const workflow = yield* SettingsWorkflow;
      const failure = yield* Effect.flip(
        workflow.promoteRepo(
          { provider: "gh", owner: "acme", name: "api", repo_path: "acme/api" },
          "/missing/api",
          false,
        ),
      );

      assert.strictEqual(failure._tag, "ApiProblemError");
    }),
  );

  it.effect("returns the authoritative settings after a save response is lost", () =>
    Effect.gen(function* () {
      const original = makeSettings();
      const saved = { ...original, activity: { ...original.activity, hide_bots: true } };
      let committed = false;
      const fetch: typeof globalThis.fetch = (input, init) => {
        const request = input instanceof Request ? input : new Request(input, init);
        if (request.method === "PUT") {
          committed = true;
          return Promise.reject(new TypeError("response lost after commit"));
        }
        return Promise.resolve(Response.json(committed ? saved : original));
      };
      vi.stubGlobal("fetch", fetch);

      const workflow = yield* SettingsWorkflow;
      const result = yield* workflow.persist(() => ({ activity: saved.activity }));

      assert.isTrue(result.activity.hide_bots);
    }),
  );

  for (const restricted of [false, true]) {
    it.effect(`recognizes saved agent settings with server field order: ${restricted}`, () =>
      Effect.gen(function* () {
        const original = makeSettings();
        const requested = {
          protocol: "acp" as const,
          key: "chat",
          label: "Chat",
          command: ["chat-agent"],
          enabled: true,
          disable_forge_tools: restricted,
        };
        // Go's response starts with the optional restriction and omits false.
        const saved = {
          ...original,
          agents: [
            {
              ...(restricted ? { disable_forge_tools: true } : {}),
              protocol: "acp" as const,
              key: "chat",
              label: "Chat",
              command: ["chat-agent"],
              enabled: true,
            },
          ],
        };
        let committed = false;
        vi.stubGlobal("fetch", (input: RequestInfo | URL, init?: RequestInit) => {
          const request = input instanceof Request ? input : new Request(input, init);
          if (request.method === "PUT") {
            committed = true;
            return Promise.reject(new TypeError("response lost after commit"));
          }
          return Promise.resolve(Response.json(committed ? saved : original));
        });
        const workflow = yield* SettingsWorkflow;
        const result = yield* workflow.persist(() => ({ agents: [requested] }));
        assert.deepStrictEqual(result.agents, saved.agents);
      }),
    );
  }

  it.effect("returns authoritative detail settings after a save response is lost", () =>
    Effect.gen(function* () {
      const original = makeSettings();
      const saved = { ...original, detail: { ...original.detail, initial_timeline_entry_limit: 80 } };
      let committed = false;
      const fetch: typeof globalThis.fetch = (input, init) => {
        const request = input instanceof Request ? input : new Request(input, init);
        if (request.method === "PUT") {
          committed = true;
          return Promise.reject(new TypeError("response lost after commit"));
        }
        return Promise.resolve(Response.json(committed ? saved : original));
      };
      vi.stubGlobal("fetch", fetch);

      const workflow = yield* SettingsWorkflow;
      const result = yield* workflow.persist(() => ({ detail: saved.detail }));

      assert.strictEqual(result.detail.initial_timeline_entry_limit, 80);
    }),
  );

  it.effect("does not report detail settings committed when reconciliation returns the prior value", () =>
    Effect.gen(function* () {
      const original = makeSettings();
      const requested = { ...original.detail, initial_timeline_entry_limit: 80 };
      const fetch: typeof globalThis.fetch = (input, init) => {
        const request = input instanceof Request ? input : new Request(input, init);
        return request.method === "PUT"
          ? Promise.reject(new TypeError("response lost before commit"))
          : Promise.resolve(Response.json(original));
      };
      vi.stubGlobal("fetch", fetch);

      const workflow = yield* SettingsWorkflow;
      const failure = yield* Effect.flip(workflow.persist(() => ({ detail: requested })));

      assert.strictEqual(failure._tag, "TransientTransportError");
    }),
  );

  it.effect("reconciles repository preset saves after a response is lost", () =>
    Effect.gen(function* () {
      const original = makeSettings();
      const repoPresets = [
        {
          name: "Review queue",
          repos: [
            {
              provider: "github",
              platform_host: "github.com",
              platform_repo_id: 1102,
              repo_path: "acme/widgets",
            },
          ],
        },
      ];
      const saved = { ...original, repo_presets: repoPresets };
      let committed = false;
      const fetch: typeof globalThis.fetch = (input, init) => {
        const request = input instanceof Request ? input : new Request(input, init);
        if (request.method === "POST") {
          committed = true;
          return Promise.reject(new TypeError("response lost after commit"));
        }
        return Promise.resolve(Response.json(committed ? saved : original));
      };
      vi.stubGlobal("fetch", fetch);

      const workflow = yield* SettingsWorkflow;
      const result = yield* workflow.createRepoPreset(repoPresets[0]!);

      assert.deepStrictEqual(result.repo_presets, repoPresets);
    }),
  );

  it.effect("does not report repository presets committed when reconciliation returns the old collection", () =>
    Effect.gen(function* () {
      const original = makeSettings();
      const repoPresets = [
        {
          name: "Review queue",
          repos: [
            {
              provider: "github",
              platform_host: "github.com",
              platform_repo_id: 1102,
              repo_path: "acme/widgets",
            },
          ],
        },
      ];
      const fetch: typeof globalThis.fetch = (input, init) => {
        const request = input instanceof Request ? input : new Request(input, init);
        return request.method === "POST"
          ? Promise.reject(new TypeError("response lost before commit"))
          : Promise.resolve(Response.json(original));
      };
      vi.stubGlobal("fetch", fetch);

      const workflow = yield* SettingsWorkflow;
      const failure = yield* Effect.flip(workflow.createRepoPreset(repoPresets[0]!));

      assert.strictEqual(failure._tag, "TransientTransportError");
    }),
  );

  it.effect("returns the authoritative repository list after a bulk-add response is lost", () =>
    Effect.gen(function* () {
      const configured = makeSettings([
        {
          provider: "gitlab",
          platform_host: "gitlab.com",
          owner: "acme",
          name: "api",
          repo_path: "acme/api",
          is_glob: false,
          issue_pr_references: false,
          matched_repo_count: 0,
          hidden_from_ui: false,
        },
      ]);
      const fetch: typeof globalThis.fetch = (input, init) => {
        const request = input instanceof Request ? input : new Request(input, init);
        return request.method === "POST"
          ? Promise.reject(new TypeError("response lost after commit"))
          : Promise.resolve(Response.json(configured));
      };
      vi.stubGlobal("fetch", fetch);

      const workflow = yield* SettingsWorkflow;
      const result = yield* workflow.bulkAddRepos([
        { provider: "gl", owner: "acme", name: "api", repo_path: "acme/api" },
      ]);

      assert.strictEqual(result.repos[0]?.provider, "gitlab");
      assert.deepStrictEqual(result.added, []);
    }),
  );

  it.effect("confirms a GitHub pattern the server saved in lower case after its response is lost", () =>
    Effect.gen(function* () {
      const configured = makeSettings([
        {
          provider: "github",
          platform_host: "github.com",
          owner: "acme",
          name: "lib-*",
          repo_path: "acme/lib-*",
          is_glob: true,
          issue_pr_references: false,
          matched_repo_count: 0,
          hidden_from_ui: false,
        },
      ]);
      vi.stubGlobal("fetch", (input: RequestInfo | URL, init?: RequestInit) => {
        const request = input instanceof Request ? input : new Request(input, init);
        return request.method === "POST"
          ? Promise.reject(new TypeError("response lost after commit"))
          : Promise.resolve(Response.json(configured));
      });

      const workflow = yield* SettingsWorkflow;
      const result = yield* workflow.addRepo("Acme", "Lib-*", { provider: "github", host: "github.com" });

      assert.strictEqual(result.repos[0]?.name, "lib-*");
    }),
  );

  it.effect("returns the repositories a bulk add created next to the settings", () =>
    Effect.gen(function* () {
      const added = [
        {
          provider: "github",
          platform_host: "github.com",
          owner: "acme",
          name: "new-name",
          repo_path: "acme/new-name",
        },
      ];
      vi.stubGlobal("fetch", () => Promise.resolve(Response.json({ ...makeSettings(), added }, { status: 201 })));

      const workflow = yield* SettingsWorkflow;
      const result = yield* workflow.bulkAddRepos([
        { provider: "github", owner: "acme", name: "old-name", repo_path: "acme/old-name" },
      ]);

      assert.deepStrictEqual(result.added, added);
    }),
  );

  it.effect("reconciles retained settings uncertainty before retrying the same intent", () =>
    Effect.gen(function* () {
      const original = makeSettings();
      const saved = { ...original, activity: { ...original.activity, hide_bots: true } };
      const observedRequests: string[] = [];
      let putRequests = 0;
      let settingsReads = 0;
      const fetch: typeof globalThis.fetch = (input, init) => {
        const request = input instanceof Request ? input : new Request(input, init);
        const path = new URL(request.url).pathname;
        observedRequests.push(`${request.method} ${path}`);
        if (request.method === "PUT") {
          putRequests += 1;
          return putRequests === 1
            ? Promise.reject(new TypeError("response lost after commit"))
            : Promise.resolve(Response.json(saved));
        }
        settingsReads += 1;
        return settingsReads === 1
          ? Promise.resolve(
              Response.json(
                { code: "upstreamError", detail: "settings unavailable", type: "about:blank" },
                { status: 502 },
              ),
            )
          : Promise.resolve(Response.json(saved));
      };
      vi.stubGlobal("fetch", fetch);

      const workflow = yield* SettingsWorkflow;
      const first = yield* workflow.persist(() => ({ activity: saved.activity })).pipe(Effect.exit);
      const second = yield* workflow.persist(() => ({ activity: saved.activity }));

      assert.strictEqual(first._tag, "Failure");
      assert.isTrue(second.activity.hide_bots);
      assert.strictEqual(putRequests, 1);
      assert.deepStrictEqual(observedRequests, [
        "PUT /api/v1/settings",
        "GET /api/v1/settings",
        "GET /api/v1/settings",
      ]);
    }),
  );

  it.effect("reports an airplane-mode change that did not take effect after a transport failure", () =>
    Effect.gen(function* () {
      const workflow = yield* SettingsWorkflow;
      for (const enabled of [true, false]) {
        const original = { ...makeSettings(), airplane_mode: !enabled };
        const fetch: typeof globalThis.fetch = (input, init) => {
          const request = input instanceof Request ? input : new Request(input, init);
          return request.method === "PUT"
            ? Promise.reject(new TypeError("request did not reach server"))
            : Promise.resolve(Response.json(original));
        };
        vi.stubGlobal("fetch", fetch);

        const failure = yield* Effect.flip(workflow.persist(() => ({ airplane_mode: enabled })));

        assert.strictEqual(failure._tag, "TransientTransportError");
      }
    }),
  );

  it.effect("reports an MCP companion change that did not take effect after a transport failure", () =>
    Effect.gen(function* () {
      const workflow = yield* SettingsWorkflow;
      const original = makeSettings();
      original.mcp = { ...original.mcp, enabled: true, diff_cache_mb: 128 };
      vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
        const request = input instanceof Request ? input : new Request(input, init);
        if (request.method === "PUT") throw new TypeError("request did not reach server");
        return Response.json(original);
      });

      for (const change of [{ enabled: false }, { port: 9123 }, { diff_cache_mb: 256 }]) {
        const failure = yield* Effect.flip(
          workflow.persist(() => ({ mcp: { enabled: true, port: 0, diff_cache_mb: 128, ...change } })),
        );

        assert.strictEqual(failure._tag, "TransientTransportError");
      }
    }),
  );

  it.effect("accepts a committed MCP companion change after its response is lost", () =>
    Effect.gen(function* () {
      const workflow = yield* SettingsWorkflow;
      // The server leaves a default port and cache size out of its answer.
      const { port: _port, diff_cache_mb: _cache, ...mcp } = makeSettings().mcp;
      const saved = { ...makeSettings(), mcp: { ...mcp, enabled: false } };
      vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
        const request = input instanceof Request ? input : new Request(input, init);
        if (request.method === "PUT") throw new TypeError("response lost after commit");
        return Response.json(saved);
      });

      const result = yield* workflow.persist(() => ({ mcp: { enabled: false, port: 0, diff_cache_mb: 0 } }));

      assert.isFalse(result.mcp.enabled);
    }),
  );

  it.effect("reports an agent environment change that did not take effect after a transport failure", () =>
    Effect.gen(function* () {
      const chat = { key: "chat", label: "Chat", command: ["chat-agent"], enabled: true };
      const original = { ...makeSettings(), agents: [chat] };
      const fetch: typeof globalThis.fetch = (input, init) => {
        const request = input instanceof Request ? input : new Request(input, init);
        return request.method === "PUT"
          ? Promise.reject(new TypeError("request did not reach server"))
          : Promise.resolve(Response.json(original));
      };
      vi.stubGlobal("fetch", fetch);

      const workflow = yield* SettingsWorkflow;
      const failure = yield* Effect.flip(workflow.persist(() => ({ agents: [{ ...chat, env: { MODE: "full" } }] })));

      assert.strictEqual(failure._tag, "TransientTransportError");
    }),
  );

  it.effect("accepts a committed Roborev toggle after its response is lost", () =>
    Effect.gen(function* () {
      const original = makeSettings();
      const saved = { ...original, roborev: { init_managed_clones: true } };
      const fetch: typeof globalThis.fetch = (input, init) => {
        const request = input instanceof Request ? input : new Request(input, init);
        return request.method === "PUT"
          ? Promise.reject(new TypeError("response lost after commit"))
          : Promise.resolve(Response.json(saved));
      };
      vi.stubGlobal("fetch", fetch);

      const workflow = yield* SettingsWorkflow;
      const result = yield* workflow.persist(() => ({ roborev: saved.roborev }));

      assert.isTrue(result.roborev.init_managed_clones);
    }),
  );

  it.effect("reports a Roborev toggle that was not committed after its response is lost", () =>
    Effect.gen(function* () {
      const original = makeSettings();
      const fetch: typeof globalThis.fetch = (input, init) => {
        const request = input instanceof Request ? input : new Request(input, init);
        return request.method === "PUT"
          ? Promise.reject(new TypeError("response lost before commit"))
          : Promise.resolve(Response.json(original));
      };
      vi.stubGlobal("fetch", fetch);

      const workflow = yield* SettingsWorkflow;
      const failure = yield* Effect.flip(workflow.persist(() => ({ roborev: { init_managed_clones: true } })));

      assert.strictEqual(failure._tag, "TransientTransportError");
    }),
  );

  it.effect("shares retained repository uncertainty between bulk add and regular settings", () =>
    Effect.gen(function* () {
      const configured = makeSettings([
        {
          provider: "github",
          platform_host: "github.com",
          owner: "acme",
          name: "api",
          repo_path: "acme/api",
          is_glob: false,
          issue_pr_references: false,
          matched_repo_count: 0,
          hidden_from_ui: false,
        },
      ]);
      let bulkRequests = 0;
      let regularRequests = 0;
      let settingsReads = 0;
      const fetch: typeof globalThis.fetch = (input, init) => {
        const request = input instanceof Request ? input : new Request(input, init);
        const path = new URL(request.url).pathname;
        if (request.method === "POST" && path.endsWith("/repos/bulk")) {
          bulkRequests += 1;
          return Promise.reject(new TypeError("bulk add response lost after commit"));
        }
        if (request.method === "POST" && path.endsWith("/repos")) {
          regularRequests += 1;
          return Promise.resolve(Response.json(configured));
        }
        settingsReads += 1;
        return settingsReads === 1
          ? Promise.resolve(
              Response.json(
                { code: "upstreamError", detail: "settings unavailable", type: "about:blank" },
                { status: 502 },
              ),
            )
          : Promise.resolve(Response.json(configured));
      };
      vi.stubGlobal("fetch", fetch);

      const workflow = yield* SettingsWorkflow;
      const first = yield* workflow
        .bulkAddRepos([{ provider: "gh", host: "github.com", owner: "acme", name: "api", repo_path: "acme/api" }])
        .pipe(Effect.exit);
      const recovered = yield* workflow.addRepo("acme", "api", {
        provider: "github",
        host: "github.com",
      });

      assert.strictEqual(first._tag, "Failure");
      assert.strictEqual(recovered.repos[0]?.name, "api");
      assert.strictEqual(bulkRequests, 1);
      assert.strictEqual(regularRequests, 0);
    }),
  );

  it.effect("preserves a definite repository refresh rejection", () =>
    Effect.gen(function* () {
      const observedRequests: string[] = [];
      const fetch: typeof globalThis.fetch = (input, init) => {
        const request = input instanceof Request ? input : new Request(input, init);
        const path = new URL(request.url).pathname;
        observedRequests.push(`${request.method} ${path}`);
        return request.method === "POST"
          ? Promise.resolve(
              Response.json(
                { code: "upstreamError", detail: "refresh rejected", type: "about:blank" },
                { status: 502 },
              ),
            )
          : Promise.resolve(Response.json(makeSettings()));
      };
      vi.stubGlobal("fetch", fetch);

      const workflow = yield* SettingsWorkflow;
      const failure = yield* workflow
        .refreshRepo("acme", "api", { provider: "github", host: "github.com" })
        .pipe(Effect.flip);

      assert.strictEqual(failure._tag, "ApiProblemError");
      assert.deepStrictEqual(observedRequests, ["POST /api/v1/repo/github/acme/api/refresh"]);
    }),
  );

  it.effect("saves repository UI visibility through the provider route", () =>
    Effect.gen(function* () {
      const repo = {
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "api",
        repo_path: "acme/api",
        is_glob: false,
        issue_pr_references: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      };
      const saved = makeSettings([{ ...repo, hidden_from_ui: true }]);
      const observedRequests: string[] = [];
      const observedBodies: unknown[] = [];
      const fetch: typeof globalThis.fetch = async (input, init) => {
        const request = input instanceof Request ? input : new Request(input, init);
        observedRequests.push(`${request.method} ${new URL(request.url).pathname}`);
        observedBodies.push(JSON.parse(await request.text()));
        return Response.json(saved);
      };
      vi.stubGlobal("fetch", fetch);

      const workflow = yield* SettingsWorkflow;
      const result = yield* workflow.updateRepoUIVisibility(
        "acme",
        "api",
        { provider: "github", host: "github.com" },
        true,
      );

      assert.strictEqual(result.repos[0]?.hidden_from_ui, true);
      assert.deepStrictEqual(observedRequests, ["PUT /api/v1/repo/github/acme/api/ui-visibility"]);
      assert.deepStrictEqual(observedBodies, [{ hidden: true }]);
    }),
  );
});
