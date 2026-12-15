import { cleanup, render, screen, waitFor } from "@testing-library/svelte";
import { Effect } from "effect";
import { afterEach, expect, it, vi } from "vite-plus/test";
import { makeAppRuntime } from "../../app/runtime.js";
import { createAppStores } from "../../app-stores.svelte.js";
import { STORES_KEY, NAVIGATE_KEY } from "../../context.js";
import { startTestTelemetry } from "../../testing/telemetry.js";
import { createMockApiFetch } from "../../../test/mockApiFetch.js";
import Harness from "./PullDetailPaneTelemetryHarness.svelte";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

it.each(["initial", "refresh", "mismatch"])("counts rendered PR failures for %s reads", async (mode) => {
  let denied = mode === "initial";
  const api = createMockApiFetch([
    ({ url }) =>
      denied && /\/pulls\/github\/acme\/widgets\/\d+(?:\/diff)?$/.test(url.pathname)
        ? Response.json({ code: "forbidden", title: "Read denied", status: 403 }, { status: 403 })
        : undefined,
  ]);
  vi.stubGlobal("fetch", api.fetch);
  const runtime = makeAppRuntime();
  const { stores } = createAppStores({ runtime });
  const sent = vi.fn();
  await startTestTelemetry(runtime, sent).ready;
  let paneProps = {
    tabKey: "conversation",
    visible: false,
    keyboardActive: false,
    detail: null,
    pr: { provider: "github", repoPath: "acme/widgets", owner: "acme", name: "widgets", number: 42 },
    autoSync: false as const,
  };
  const view = render(Harness, {
    props: { runtime, paneProps, keepConversationMounted: true },
    context: new Map<symbol, unknown>([
      [STORES_KEY, stores],
      [NAVIGATE_KEY, vi.fn()],
    ]),
  });
  const errors = () => sent.mock.calls.filter(([event]) => event.event === "error_shown");
  try {
    await waitFor(() => expect(stores.detail.isDetailLoading()).toBe(false));
    if (mode !== "initial") {
      await waitFor(() => expect(stores.detail.getDetail()).not.toBeNull());
      denied = true;
      if (mode === "mismatch") {
        paneProps = { ...paneProps, pr: { ...paneProps.pr, number: 43 } };
        await view.rerender({ runtime, paneProps });
      } else {
        stores.detail.loadDetail("acme", "widgets", 42, { provider: "github", repoPath: "acme/widgets", sync: false });
      }
    }
    await screen.findByText(/Read denied/);
    expect(errors()).toHaveLength(0);
    await view.rerender({ runtime, paneProps: { ...paneProps, visible: true } });
    if (mode === "refresh") {
      expect(screen.getByTestId("detail-load-error").textContent).toContain("Showing previously loaded content");
      expect(errors()).toHaveLength(0);
    } else {
      await waitFor(() => expect(errors()).toHaveLength(1));
      if (mode === "mismatch") {
        await view.rerender({ runtime, paneProps: { ...paneProps, visible: true, hideStaleWhileLoading: true } });
        await screen.findByText(/Error:.*Read denied/);
        await view.rerender({ runtime, paneProps: { ...paneProps, visible: true, hideStaleWhileLoading: false } });
        await screen.findByTestId("detail-load-error");
        expect(errors()).toHaveLength(1);
      }
      if (mode === "initial") {
        const conversationError = screen.getByText(/Read denied/);
        await view.rerender({ runtime, paneProps: { ...paneProps, visible: true, tabKey: "files" } });
        await waitFor(() => expect(stores.diff.getDiffError()).toContain("Read denied"));
        expect(conversationError.isConnected).toBe(true);
        await waitFor(() => expect(screen.getAllByText(/Read denied/)).toHaveLength(2));
        await waitFor(() => expect(errors()).toHaveLength(2));
        return;
      }
      stores.detail.loadDetail("acme", "widgets", paneProps.pr.number, {
        provider: "github",
        repoPath: "acme/widgets",
        sync: false,
      });
      await screen.findByText(/Read denied/);
      await waitFor(() => expect(errors()).toHaveLength(2));
    }
  } finally {
    cleanup();
    await Effect.runPromise(runtime.disposeEffect);
  }
});

it("does not offer to add the shown PR's repository when a different PR's load found it untracked", async () => {
  const api = createMockApiFetch([
    ({ url }) =>
      url.pathname.includes("/acme/unknown/")
        ? Response.json({ code: "repoNotFound", title: "Not found", status: 404 }, { status: 404 })
        : undefined,
  ]);
  vi.stubGlobal("fetch", api.fetch);
  const runtime = makeAppRuntime();
  const { stores } = createAppStores({ runtime });
  const options = { provider: "github", repoPath: "acme/widgets", sync: false as const };
  try {
    stores.detail.loadDetail("acme", "widgets", 42, options);
    await waitFor(() => expect(stores.detail.getDetail()).not.toBeNull());
    stores.detail.loadDetail("acme", "unknown", 1, { ...options, repoPath: "acme/unknown" });
    await waitFor(() => expect(stores.detail.getDetailError()).not.toBeNull());
    const paneProps = {
      tabKey: "files",
      visible: true,
      keyboardActive: false,
      detail: stores.detail.getDetail(),
      pr: { provider: "github", repoPath: "acme/widgets", owner: "acme", name: "widgets", number: 42 },
      autoSync: false as const,
    };
    const view = render(Harness, {
      props: { runtime, paneProps },
      context: new Map<symbol, unknown>([
        [STORES_KEY, stores],
        [NAVIGATE_KEY, vi.fn()],
      ]),
    });
    expect(screen.queryByRole("button", { name: "Add acme/widgets" })).toBeNull();
    await view.rerender({
      runtime,
      paneProps: {
        ...paneProps,
        pr: { provider: "github", repoPath: "acme/unknown", owner: "acme", name: "unknown", number: 1 },
      },
    });
    expect(await screen.findByRole("button", { name: "Add acme/unknown" })).toBeTruthy();
  } finally {
    cleanup();
    await Effect.runPromise(runtime.disposeEffect);
  }
});
