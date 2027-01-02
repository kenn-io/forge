import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/svelte";
import { Effect } from "effect";
import { tick } from "svelte";
import { afterAll, afterEach, beforeEach, describe, expect, it, onTestFinished, vi } from "vite-plus/test";

import Palette from "./PaletteRuntimeHarness.svelte";
import { dispatchKeydown as dispatchKeydownWithRuntime } from "../../stores/keyboard/dispatch.svelte.js";
import { makeAppRuntime } from "../../app/runtime.js";
import { STORES_KEY } from "../../context.js";
import { closePalette, openPalette, resetPaletteState } from "../../stores/keyboard/palette-state.svelte.js";
import { getGlobalRepo, setGlobalRepo } from "../../stores/filter.svelte.js";
import { registerScopedActions, resetRegistry } from "../../stores/keyboard/registry.svelte.js";
import { RECENTS_KEY } from "../../stores/keyboard/recents.svelte.js";
import type { Action, Context } from "../../stores/keyboard/types.js";
import { resetModalStack } from "../../stores/keyboard/modal-stack.svelte.js";
import { SEARCH_MODE_KEY } from "../../stores/keyboard/palette-semantic.js";
import { GeneratedProblemResponse } from "../../api/runtime.js";
import type { ListWorkspacesOutputBody } from "../../api/generated/models/index.js";
import type { Issue, PullRequest } from "../../api/types.js";
import { makeGeneratedClient } from "../../testing/generated-client.js";
import { mockIssueFixture, mockPullFixture } from "../../../test/mockApiFetch.js";

const noop = (): void => {};
const trueWhen = (): boolean => true;
const keyboardRuntime = makeAppRuntime();

function dispatchKeydown(event: KeyboardEvent, contextProvider: () => Context): void {
  dispatchKeydownWithRuntime(event, contextProvider, keyboardRuntime);
}

afterAll(async () => {
  await Effect.runPromise(keyboardRuntime.disposeEffect);
});

function action(id: string, label = id, scope: Action["scope"] = "global"): Action {
  return {
    id,
    label,
    scope,
    binding: null,
    priority: 0,
    when: trueWhen,
    handler: noop,
  };
}

describe("Palette", () => {
  beforeEach(() => {
    localStorage.clear();
  });

  afterEach(() => {
    cleanup();
    vi.useRealTimers();
    vi.restoreAllMocks();
    resetPaletteState();
    resetModalStack();
    resetRegistry();
    setGlobalRepo(undefined);
    localStorage.clear();
  });

  it("renders only when isPaletteOpen is true", async () => {
    const { rerender } = render(Palette, { props: {} });
    expect(screen.queryByRole("dialog")).toBeNull();
    openPalette();
    await rerender({});
    const dialog = screen.getByRole("dialog", {
      name: "Command palette",
    });
    expect(dialog).not.toBeNull();
    expect(dialog.getAttribute("aria-modal")).toBe("true");
    closePalette();
    await rerender({});
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("closes with Cmd-Shift-K", async () => {
    const { rerender } = render(Palette, { props: {} });
    openPalette();
    await rerender({});
    const input = screen.getByRole("textbox", { name: "Search command palette" });
    const event = new KeyboardEvent("keydown", {
      key: "k",
      metaKey: true,
      shiftKey: true,
      cancelable: true,
    });
    Object.defineProperty(event, "target", { value: input });

    dispatchKeydown(event, () => ({}) as Context);

    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Command palette" })).toBeNull());
  });

  it("renders empty state when no results exist", async () => {
    const { rerender } = render(Palette, { props: {} });
    openPalette();
    await rerender({});
    const dialog = screen.getByRole("dialog", { name: "Command palette" });
    expect(dialog.textContent ?? "").toContain("No results");
  });

  it("highlights the first result and exposes aria-activedescendant", async () => {
    registerScopedActions("test", [
      action("test.first", "First Action", "view-pulls"),
      action("test.second", "Second Action", "global"),
    ]);
    const { rerender } = render(Palette, { props: {} });
    openPalette();
    await rerender({});
    const dialog = screen.getByRole("dialog", { name: "Command palette" });
    const input = screen.getByRole("textbox", { name: "Search command palette" });
    const highlighted = dialog.querySelector(".palette-row-highlight");
    expect(highlighted?.textContent ?? "").toContain("First Action");
    expect(input.getAttribute("aria-activedescendant")).toBe(highlighted?.id);
  });

  it("ArrowDown and Ctrl+N move highlight forward; ArrowUp and Ctrl+P move back", async () => {
    registerScopedActions("test", [
      action("test.first", "First Action", "view-pulls"),
      action("test.second", "Second Action", "global"),
    ]);
    const { rerender } = render(Palette, { props: {} });
    openPalette();
    await rerender({});
    const dialog = screen.getByRole("dialog", { name: "Command palette" });
    const input = screen.getByRole("textbox", { name: "Search command palette" });

    await fireEvent.keyDown(input, { key: "ArrowDown" });
    await rerender({});
    expect(dialog.querySelector(".palette-row-highlight")?.textContent ?? "").toContain("Second Action");

    await fireEvent.keyDown(input, { key: "p", ctrlKey: true });
    await rerender({});
    expect(dialog.querySelector(".palette-row-highlight")?.textContent ?? "").toContain("First Action");

    await fireEvent.keyDown(input, { key: "n", ctrlKey: true });
    await rerender({});
    expect(dialog.querySelector(".palette-row-highlight")?.textContent ?? "").toContain("Second Action");

    // Non-Latin layout (Russian: з=KeyP, т=KeyN).
    await fireEvent.keyDown(input, { key: "з", code: "KeyP", ctrlKey: true });
    await rerender({});
    expect(dialog.querySelector(".palette-row-highlight")?.textContent ?? "").toContain("First Action");

    await fireEvent.keyDown(input, { key: "т", code: "KeyN", ctrlKey: true });
    await rerender({});
    expect(dialog.querySelector(".palette-row-highlight")?.textContent ?? "").toContain("Second Action");
  });

  it("ArrowUp at the top is a no-op", async () => {
    registerScopedActions("test", [
      action("test.first", "First Action", "view-pulls"),
      action("test.second", "Second Action", "global"),
    ]);
    const { rerender } = render(Palette, { props: {} });
    openPalette();
    await rerender({});
    const dialog = screen.getByRole("dialog", { name: "Command palette" });
    const input = screen.getByRole("textbox", { name: "Search command palette" });
    await fireEvent.keyDown(input, { key: "ArrowUp" });
    await rerender({});
    expect(dialog.querySelector(".palette-row-highlight")?.textContent ?? "").toContain("First Action");
  });

  it("Enter runs the highlighted command's handler and closes the palette", async () => {
    let ran = false;
    registerScopedActions("test-run-enter", [
      {
        id: "test.run",
        label: "Test run",
        scope: "global",
        binding: null,
        priority: 0,
        when: trueWhen,
        handler: () => {
          ran = true;
        },
      },
    ]);
    const { rerender } = render(Palette, { props: {} });
    openPalette();
    await rerender({});
    const dialog = screen.getByRole("dialog", {
      name: "Command palette",
    });
    const input = screen.getByRole("textbox", { name: "Search command palette" });
    await fireEvent.keyDown(input, { key: "Enter" });
    await rerender({});
    expect(ran).toBe(true);
    expect(screen.queryByRole("dialog", { name: "Command palette" })).toBeNull();
  });

  // Chrome flags the keydown; Safari only sends key code 229.
  it.each([{ isComposing: true }, { keyCode: 229 }])("leaves Enter to an input method (%o)", async (ime) => {
    const handler = vi.fn();
    registerScopedActions("test-ime", [
      { id: "test.ime", label: "Test IME", scope: "global", binding: null, priority: 0, when: trueWhen, handler },
    ]);
    const { rerender } = render(Palette, { props: {} });
    openPalette();
    await rerender({});
    const input = screen.getByRole("textbox", { name: "Search command palette" });

    await fireEvent.keyDown(input, { key: "Enter", ...ime });
    await rerender({});

    expect(handler).not.toHaveBeenCalled();
    expect(screen.getByRole("dialog", { name: "Command palette" })).toBeTruthy();
  });

  it("runs an Effect-valued command selected from the palette", async () => {
    let ran = false;
    registerScopedActions("test-run-effect", [
      {
        id: "test.effect",
        label: "Test Effect",
        scope: "global",
        binding: null,
        priority: 0,
        when: trueWhen,
        handler: () =>
          Effect.sync(() => {
            ran = true;
          }),
      },
    ]);
    const { rerender } = render(Palette, { props: {} });
    openPalette();
    await rerender({});

    await fireEvent.keyDown(screen.getByRole("textbox", { name: "Search command palette" }), { key: "Enter" });

    await waitFor(() => expect(ran).toBe(true));
  });

  it("clicking a command row runs its handler and closes the palette", async () => {
    let ran = false;
    registerScopedActions("test-run-click", [
      {
        id: "test.click",
        label: "Test click",
        scope: "global",
        binding: null,
        priority: 0,
        when: trueWhen,
        handler: () => {
          ran = true;
        },
      },
    ]);
    const { rerender } = render(Palette, { props: {} });
    openPalette();
    await rerender({});
    const dialog = screen.getByRole("dialog", {
      name: "Command palette",
    });
    const row = dialog.querySelector(".palette-row");
    expect(row).not.toBeNull();
    await fireEvent.click(row!);
    await rerender({});
    expect(ran).toBe(true);
    expect(screen.queryByRole("dialog", { name: "Command palette" })).toBeNull();
  });

  it("keeps focus claimed by a command after the palette closes", async () => {
    const previous = document.createElement("button");
    const destination = document.createElement("button");
    document.body.append(previous, destination);
    previous.focus();
    registerScopedActions("test-focus-command", [
      {
        id: "test.focus",
        label: "Focus destination",
        scope: "global",
        binding: null,
        priority: 0,
        when: trueWhen,
        handler: () => destination.focus(),
      },
    ]);

    try {
      const { rerender } = render(Palette, { props: {} });
      openPalette();
      await rerender({});
      await fireEvent.click(screen.getByRole("option", { name: /Focus destination/ }));
      await rerender({});

      await waitFor(() => expect(screen.queryByRole("dialog", { name: "Command palette" })).toBeNull());
      expect(document.activeElement).toBe(destination);
    } finally {
      previous.remove();
      destination.remove();
    }
  });

  it("renders no Recently used header when localStorage is empty", async () => {
    const { rerender } = render(Palette, { props: {} });
    openPalette();
    await rerender({});
    const dialog = screen.getByRole("dialog", {
      name: "Command palette",
    });
    const headers = Array.from(dialog.querySelectorAll(".palette-group-header")).map((el) => el.textContent ?? "");
    expect(headers).not.toContain("Recently used");
  });

  it("hides recents section when query is non-empty", async () => {
    localStorage.setItem(
      RECENTS_KEY,
      JSON.stringify({
        version: 1,
        items: [
          {
            kind: "pr",
            ref: {
              itemType: "pr",
              provider: "github",
              platformHost: "github.com",
              owner: "acme",
              name: "widgets",
              repoPath: "acme/widgets",
              number: 42,
            },
            lastSelectedAt: new Date().toISOString(),
          },
        ],
      }),
    );
    const { rerender } = render(Palette, { props: {} });
    openPalette();
    await rerender({});
    const dialog = screen.getByRole("dialog", {
      name: "Command palette",
    });
    const headersBefore = Array.from(dialog.querySelectorAll(".palette-group-header")).map(
      (el) => el.textContent ?? "",
    );
    expect(headersBefore).toContain("Recently used");

    const input = screen.getByRole("textbox", { name: "Search command palette" });
    await fireEvent.input(input, { target: { value: "x" } });
    await rerender({});
    const headersAfter = Array.from(dialog.querySelectorAll(".palette-group-header")).map((el) => el.textContent ?? "");
    expect(headersAfter).not.toContain("Recently used");
  });

  it("clicking a recent row writes a fresh recent and triggers navigation", async () => {
    // Use a recent timestamp so pruneStale (30-day cutoff) doesn't drop the
    // seeded entry before the row renders.
    const seedAt = new Date(Date.now() - 60_000).toISOString();
    localStorage.setItem(
      RECENTS_KEY,
      JSON.stringify({
        version: 1,
        items: [
          {
            kind: "pr",
            ref: {
              itemType: "pr",
              provider: "github",
              platformHost: "github.com",
              owner: "acme",
              name: "widgets",
              repoPath: "acme/widgets",
              number: 42,
            },
            lastSelectedAt: seedAt,
          },
        ],
      }),
    );
    const { rerender } = render(Palette, { props: {} });
    openPalette();
    await rerender({});
    const dialog = screen.getByRole("dialog", {
      name: "Command palette",
    });
    const recentGroup = Array.from(dialog.querySelectorAll(".palette-group")).find((g) =>
      (g.querySelector(".palette-group-header")?.textContent ?? "").includes("Recently used"),
    );
    expect(recentGroup).toBeTruthy();
    const row = recentGroup!.querySelector(".palette-row");
    expect(row).not.toBeNull();
    await fireEvent.click(row!);
    await rerender({});

    // We can't assert navigation because the router store is not mocked in
    // this fixture; instead assert the localStorage side effect: the same PR
    // is still at the front and its lastSelectedAt has advanced past the
    // seed timestamp.
    const persisted = JSON.parse(localStorage.getItem(RECENTS_KEY) ?? "{}");
    expect(persisted.items).toBeTruthy();
    expect(persisted.items[0].kind).toBe("pr");
    expect(persisted.items[0].ref.number).toBe(42);
    expect(Date.parse(persisted.items[0].lastSelectedAt)).toBeGreaterThan(Date.parse(seedAt));
  });

  it("Meaning mode lists the server's ranking of pull requests and issues", async () => {
    const lowRanked = { ...mockPullFixture(42), Title: "Speed up cache warmup" };
    const topRanked = { ...mockPullFixture(84), Title: "Fix login redirect" };
    const issue = { ...mockIssueFixture(7), Title: "CI keeps timing out" };
    const listPulls = vi.fn(async () => [topRanked, lowRanked]);
    const listIssues = vi.fn(async () => [issue]);
    const client = makeGeneratedClient({
      PullRequestsService: { listPulls },
      IssuesService: { listIssues },
    });
    const { rerender } = render(Palette, { props: { client } });
    openPalette();
    await rerender({ client });
    const dialog = screen.getByRole("dialog", { name: "Command palette" });

    await fireEvent.click(within(dialog).getByRole("radio", { name: "Meaning" }));
    expect(localStorage.getItem(SEARCH_MODE_KEY)).toBe("meaning");
    const input = screen.getByRole("textbox", { name: "Search command palette" });
    expect(document.activeElement).toBe(input);
    await fireEvent.input(input, { target: { value: "flaky ci" } });

    const params = { q: "flaky ci", semantic: true, state: "all", limit: 10 };
    await waitFor(() => {
      expect(listPulls).toHaveBeenCalledWith(params, { signal: expect.any(AbortSignal) });
      expect(listIssues).toHaveBeenCalledWith(params, { signal: expect.any(AbortSignal) });
      expect(within(dialog).getByText("CI keeps timing out")).toBeTruthy();
    });
    const pullLabels = [...dialog.querySelectorAll(".palette-group")]
      .find((group) => group.textContent?.startsWith("Pull requests"))
      ?.querySelectorAll(".palette-row-label");
    expect([...(pullLabels ?? [])].map((label) => label.textContent)).toEqual([
      "Fix login redirect",
      "Speed up cache warmup",
    ]);
  });

  it("Meaning mode lists same-numbered items from different hosts", async () => {
    localStorage.setItem(SEARCH_MODE_KEY, "meaning");
    const onGitHub = { ...mockPullFixture(42), Title: "Retry budget on github.com" };
    const onMirror = {
      ...onGitHub,
      Title: "Retry budget on the mirror",
      repo: { ...onGitHub.repo, platform_host: "git.example.test" },
    } as unknown as PullRequest;
    const client = makeGeneratedClient({
      PullRequestsService: { listPulls: vi.fn(async () => [onGitHub, onMirror]) },
      IssuesService: { listIssues: vi.fn(async () => []) },
    });
    const { rerender } = render(Palette, { props: { client } });
    openPalette();
    await rerender({ client });
    const input = screen.getByRole("textbox", { name: "Search command palette" });
    await fireEvent.input(input, { target: { value: "retry budget" } });

    const list = screen.getByRole("dialog", { name: "Command palette" }).querySelector<HTMLElement>(".palette-list");
    expect(list).not.toBeNull();
    await waitFor(() => {
      expect(within(list!).getByText("Retry budget on github.com")).toBeTruthy();
      expect(within(list!).getByText("Retry budget on the mirror")).toBeTruthy();
    });
  });

  it("Meaning mode aborts a superseded search and stops when the mode changes", async () => {
    localStorage.setItem(SEARCH_MODE_KEY, "meaning");
    const signals = new Map<string, AbortSignal>();
    const listPulls = vi.fn((params?: { q?: string }, options?: { signal?: AbortSignal | null }) => {
      if (options?.signal) signals.set(params?.q ?? "", options.signal);
      return new Promise<PullRequest[]>(() => {});
    });
    const client = makeGeneratedClient({
      PullRequestsService: { listPulls },
      IssuesService: { listIssues: vi.fn(() => new Promise<Issue[]>(() => {})) },
    });
    const { rerender } = render(Palette, { props: { client } });
    openPalette();
    await rerender({ client });
    const dialog = screen.getByRole("dialog", { name: "Command palette" });
    const input = screen.getByRole("textbox", { name: "Search command palette" });

    await fireEvent.input(input, { target: { value: "flaky" } });
    await waitFor(() => expect(signals.get("flaky")).toBeDefined());
    await fireEvent.input(input, { target: { value: "flaky ci" } });
    await waitFor(() => expect(signals.get("flaky ci")).toBeDefined());
    expect(signals.get("flaky")?.aborted).toBe(true);
    expect(listPulls).toHaveBeenCalledTimes(2);

    await fireEvent.click(within(dialog).getByRole("radio", { name: "Title" }));
    await waitFor(() => expect(signals.get("flaky ci")?.aborted).toBe(true));
    expect(within(dialog).queryByText("Ranking by meaning...")).toBeNull();
  });

  it("switching search modes highlights the first result again", async () => {
    localStorage.setItem(SEARCH_MODE_KEY, "meaning");
    registerScopedActions("test", [action("test.flaky-one", "Flaky one"), action("test.flaky-two", "Flaky two")]);
    const topRanked = { ...mockPullFixture(84), Title: "Fix login redirect" };
    const lowRanked = { ...mockPullFixture(42), Title: "Speed up cache warmup" };
    const client = makeGeneratedClient({
      PullRequestsService: { listPulls: vi.fn(async () => [topRanked, lowRanked]) },
      IssuesService: { listIssues: vi.fn(async () => []) },
    });
    const { rerender } = render(Palette, { props: { client } });
    openPalette();
    await rerender({ client });
    const dialog = screen.getByRole("dialog", { name: "Command palette" });
    const highlighted = (): string => dialog.querySelector(".palette-row-highlight")?.textContent ?? "";
    const input = screen.getByRole("textbox", { name: "Search command palette" });
    await fireEvent.input(input, { target: { value: "flaky" } });
    await waitFor(() => expect(dialog.querySelectorAll(".palette-row")).toHaveLength(4));
    for (let i = 0; i < 3; i++) await fireEvent.keyDown(input, { key: "ArrowDown" });
    await waitFor(() => expect(highlighted()).toContain("Speed up cache warmup"));

    await fireEvent.click(within(dialog).getByRole("radio", { name: "Title" }));
    await waitFor(() => expect(highlighted()).toContain("Flaky one"));

    await fireEvent.keyDown(input, { key: "ArrowDown" });
    await waitFor(() => expect(highlighted()).toContain("Flaky two"));
    await fireEvent.click(within(dialog).getByRole("radio", { name: "Meaning" }));
    await waitFor(() => expect(dialog.querySelectorAll(".palette-row")).toHaveLength(4));
    expect(highlighted()).toContain("Flaky one");
  });

  it("Meaning mode waits for a pause in typing and never shows a superseded result", async () => {
    localStorage.setItem(SEARCH_MODE_KEY, "meaning");
    const pending = new Map<string, { resolve: (rows: PullRequest[]) => void; signal: AbortSignal }>();
    const listPulls = vi.fn(
      (params?: { q?: string }, options?: { signal?: AbortSignal | null }) =>
        new Promise<PullRequest[]>((resolve) => {
          pending.set(params?.q ?? "", { resolve, signal: options!.signal! });
        }),
    );
    const client = makeGeneratedClient({
      PullRequestsService: { listPulls },
      IssuesService: { listIssues: vi.fn(async () => []) },
    });
    const { rerender } = render(Palette, { props: { client } });
    openPalette();
    await rerender({ client });
    const list = screen.getByRole("dialog", { name: "Command palette" }).querySelector<HTMLElement>(".palette-list")!;
    const input = screen.getByRole("textbox", { name: "Search command palette" });

    await fireEvent.input(input, { target: { value: "fla" } });
    await fireEvent.input(input, { target: { value: "flaky" } });
    await waitFor(() => expect(pending.has("flaky")).toBe(true));
    expect(listPulls).toHaveBeenCalledTimes(1);

    await fireEvent.input(input, { target: { value: "flaky ci" } });
    await waitFor(() => expect(pending.has("flaky ci")).toBe(true));
    pending.get("flaky ci")!.resolve([{ ...mockPullFixture(84), Title: "Current result" }]);
    await waitFor(() => expect(within(list).getByText("Current result")).toBeTruthy());
    pending.get("flaky")!.resolve([{ ...mockPullFixture(42), Title: "Superseded result" }]);
    await new Promise((resolve) => setTimeout(resolve, 0));
    await tick();
    expect(within(list).queryByText("Superseded result")).toBeNull();
    expect(within(list).getByText("Current result")).toBeTruthy();

    await fireEvent.input(input, { target: { value: "flaky tests" } });
    await waitFor(() => expect(pending.has("flaky tests")).toBe(true));
    closePalette();
    await waitFor(() => expect(pending.get("flaky tests")!.signal.aborted).toBe(true));
  });

  it("Meaning mode shows why semantic search is unavailable", async () => {
    localStorage.setItem(SEARCH_MODE_KEY, "meaning");
    const detail = "Search by meaning couldn't start. Check Forge's log.";
    const unavailable = new GeneratedProblemResponse(
      { status: 503, code: "serviceUnavailable", title: "Service Unavailable", detail },
      new Response(null, { status: 503 }),
    );
    const client = makeGeneratedClient({
      PullRequestsService: { listPulls: vi.fn(async () => Promise.reject(unavailable)) },
      IssuesService: { listIssues: vi.fn(async () => Promise.reject(unavailable)) },
    });
    const { rerender } = render(Palette, { props: { client } });
    openPalette();
    await rerender({ client });
    const input = screen.getByRole("textbox", { name: "Search command palette" });
    await fireEvent.input(input, { target: { value: "flaky ci" } });

    await waitFor(() => expect(screen.getByText(detail)).toBeTruthy());
  });

  it.each([
    ["off", "flaky ci", [{ ...mockPullFixture(42), Title: "Flaky CI on retries" }], "Showing keyword results."],
    ["unavailable", "flaky ci", [{ ...mockPullFixture(42), Title: "Flaky CI on retries" }], "Showing keyword results."],
    ["unavailable", "flaky ci", [], "No pull requests or issues match these keywords."],
    ["unavailable", "pr:flaky ci", [], "No pull requests match these keywords."],
    ["unavailable", "issue:flaky ci", [], "No issues match these keywords."],
  ])("Meaning mode is %s: searches %s by keyword and says why", async (state, typed, pulls, outcome) => {
    registerScopedActions("test", [action("test.flaky-ci", "Flaky CI command")]);
    localStorage.setItem(SEARCH_MODE_KEY, "meaning");
    const off = state === "off";
    const detail = off
      ? "Search by meaning is off. Turn it on in Settings."
      : "Search by meaning needs Ollama running with the nomic-embed-text model.";
    const problem = new GeneratedProblemResponse(
      {
        status: 503,
        code: "serviceUnavailable",
        title: "Service Unavailable",
        detail,
        details: { reason: off ? "semanticSearchOff" : "semanticSearchUnavailable" },
      },
      new Response(null, { status: 503 }),
    );
    const listPulls = vi.fn(async (params?: { semantic?: boolean }) => {
      if (params?.semantic) throw problem;
      return pulls;
    });
    const listIssues = vi.fn(async (params?: { semantic?: boolean }) => {
      if (params?.semantic) throw problem;
      return [];
    });
    const client = makeGeneratedClient({ PullRequestsService: { listPulls }, IssuesService: { listIssues } });
    const { rerender } = render(Palette, { props: { client } });
    openPalette();
    await rerender({ client });
    // Screen readers only announce changes to a live region that already exists.
    const announcer = screen.getByRole("status");
    expect(announcer.textContent).toBe("");
    await fireEvent.input(screen.getByRole("textbox", { name: "Search command palette" }), {
      target: { value: typed },
    });

    const list = screen.getByRole("listbox", { name: "Search results" });
    const message = `${off ? "Search by meaning is off." : detail} ${outcome}`;
    const notice = off
      ? await within(list).findByRole("button", { name: "Set up" })
      : await within(list).findByText(message);
    expect(announcer.textContent).toBe(message);
    expect(list.contains(announcer)).toBe(false);
    expect(typed.startsWith("issue:") ? listIssues : listPulls).toHaveBeenLastCalledWith(
      { q: "flaky ci", state: "all", limit: 10 },
      { signal: expect.any(AbortSignal) },
    );
    expect(screen.queryByText("No results")).toBeNull();
    for (const pull of pulls) {
      const row = within(list).getByText(pull.Title);
      expect(notice.compareDocumentPosition(row) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    }
    if (off) {
      expect(screen.queryByText(detail)).toBeNull();
      await fireEvent.click(notice);
      expect(window.location.pathname + window.location.search).toBe("/settings?section=settings-search-by-meaning");
      await waitFor(() => expect(screen.queryByRole("dialog", { name: "Command palette" })).toBeNull());
    } else {
      expect(screen.queryByRole("button", { name: "Set up" })).toBeNull();
    }
  });

  it("searches unloaded PRs and issues on the server for short Meaning queries", async () => {
    localStorage.setItem(SEARCH_MODE_KEY, "meaning");
    const pull = { ...mockPullFixture(42), Title: "UI repair" } as unknown as PullRequest;
    const listPulls = vi.fn(async () => [pull]);
    const listIssues = vi.fn(async () => []);
    const client = makeGeneratedClient({
      PullRequestsService: { listPulls },
      IssuesService: { listIssues },
    });
    const { rerender } = render(Palette, { props: { client } });
    openPalette();
    await rerender({ client });
    await fireEvent.input(screen.getByRole("textbox", { name: "Search command palette" }), { target: { value: "ui" } });
    await waitFor(() =>
      expect(listPulls).toHaveBeenCalledWith({ q: "ui", state: "all", limit: 10 }, { signal: expect.any(AbortSignal) }),
    );
    expect((await screen.findAllByText("UI repair")).length).toBeGreaterThan(0);
  });

  it("jumps directly to a PR or issue by number across all states even without loaded lists", async () => {
    const openPR = {
      ...mockPullFixture(42),
      ID: 1234,
      Number: 1234,
      State: "open",
      Title: "fix(sync): restore deleted rows",
    } as unknown as PullRequest;
    const mergedPR = {
      ...mockPullFixture(42),
      ID: 425,
      Number: 425,
      State: "merged",
      Title: "Advance pin to a1234b56",
    } as unknown as PullRequest;
    const closedIssue = {
      ...mockIssueFixture(7),
      ID: 9234,
      Number: 1234,
      State: "closed",
      Title: "parser line break issue",
    } as unknown as Issue;
    const listPulls = vi.fn(async (params?: { numbers?: number[]; q?: string }) => {
      if (params?.numbers?.includes(1234)) return [openPR];
      return [mergedPR, openPR];
    });
    const listIssues = vi.fn(async (params?: { numbers?: number[]; q?: string }) => {
      if (params?.numbers?.includes(1234)) return [closedIssue];
      return [];
    });
    const onOpenItem = vi.fn();
    const client = makeGeneratedClient({
      PullRequestsService: { listPulls },
      IssuesService: { listIssues },
    });
    const { rerender } = render(Palette, { props: { client, onOpenItem } });
    openPalette();
    await rerender({ client, onOpenItem });
    const dialog = screen.getByRole("dialog", { name: "Command palette" });
    const input = screen.getByRole("textbox", { name: "Search command palette" });

    const list = dialog.querySelector<HTMLElement>(".palette-list")!;
    await fireEvent.input(input, { target: { value: "1234" } });
    await waitFor(() => {
      expect(within(list).getByText("fix(sync): restore deleted rows")).toBeTruthy();
      expect(within(list).getByText("parser line break issue")).toBeTruthy();
    });
    expect(listPulls).toHaveBeenCalledWith(
      { numbers: [1234], state: "all", limit: 50 },
      { signal: expect.any(AbortSignal) },
    );
    expect(listIssues).toHaveBeenCalledWith(
      { numbers: [1234], state: "all", limit: 50 },
      { signal: expect.any(AbortSignal) },
    );

    // Exact #1234 open PR is highlighted first; Enter opens it via onOpenItem.
    await fireEvent.keyDown(input, { key: "Enter" });
    expect(onOpenItem).toHaveBeenCalledWith(
      expect.objectContaining({ itemType: "pr", number: 1234, owner: "acme", name: "widgets" }),
    );
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Command palette" })).toBeNull());
  });

  it("opens an exact number match while the title search is still running, and keeps it for the next search", async () => {
    const pull = (number: number, title: string) =>
      ({ ...mockPullFixture(42), ID: number, Number: number, Title: title }) as unknown as PullRequest;
    const titleSearch = Promise.withResolvers<PullRequest[]>();
    let exactLookup = Promise.resolve([pull(1234, "Exact match")]);
    const listPulls = vi.fn((params?: { numbers?: number[] }) => (params?.numbers ? exactLookup : titleSearch.promise));
    const onOpenItem = vi.fn();
    const client = makeGeneratedClient({
      PullRequestsService: { listPulls },
      IssuesService: { listIssues: vi.fn(async () => []) },
    });
    const stores = {
      pulls: { getPulls: () => [pull(7, "Loaded 1234 mention")], getSelectedPR: () => null },
      issues: { getIssues: () => [], getSelectedIssue: () => null },
    };
    const { rerender } = render(Palette, { props: { client, onOpenItem }, context: new Map([[STORES_KEY, stores]]) });
    openPalette();
    await rerender({ client, onOpenItem });
    const input = screen.getByRole("textbox", { name: "Search command palette" });
    const list = screen.getByRole("listbox", { name: "Search results" });
    await fireEvent.input(input, { target: { value: "1234" } });

    await waitFor(() => expect(within(list).getByText("Exact match")).toBeTruthy());
    expect(within(list).getByText("Loaded 1234 mention")).toBeTruthy();
    expect(within(list).getByText("Searching...")).toBeTruthy();

    await fireEvent.keyDown(input, { key: "Enter" });
    expect(onOpenItem).toHaveBeenCalledWith(expect.objectContaining({ itemType: "pr", number: 1234 }));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Command palette" })).toBeNull());

    exactLookup = Promise.withResolvers<PullRequest[]>().promise;
    openPalette();
    await rerender({ client, onOpenItem });
    await fireEvent.input(screen.getByRole("textbox", { name: "Search command palette" }), {
      target: { value: "1234" },
    });
    expect(within(screen.getByRole("listbox", { name: "Search results" })).getByText("Exact match")).toBeTruthy();
  });

  it("previews a pull request while it is highlighted, and at once when it is chosen before that", async () => {
    vi.useFakeTimers();
    onTestFinished(() => void vi.useRealTimers());
    const pulls = [7, 8].map((number) => ({
      ...mockPullFixture(42),
      ID: number,
      Number: number,
      Title: `Fix ${number}`,
    }));
    const previewPull = vi.fn();
    const stores = {
      pulls: { getPulls: () => pulls, getSelectedPR: () => null },
      issues: { getIssues: () => [], getSelectedIssue: () => null },
      detail: { previewPull },
    };
    const client = makeGeneratedClient({
      PullRequestsService: { listPulls: vi.fn(async () => pulls as unknown as PullRequest[]) },
      IssuesService: { listIssues: vi.fn(async () => []) },
    });
    render(Palette, { props: { client, onOpenItem: vi.fn() }, context: new Map([[STORES_KEY, stores]]) });
    openPalette();
    await vi.advanceTimersByTimeAsync(0);
    const input = screen.getByRole("textbox", { name: "Search command palette" });
    await fireEvent.input(input, { target: { value: "pr:Fix" } });
    const previewed = () => previewPull.mock.calls.map(([pull]) => pull.Number);

    await fireEvent.keyDown(input, { key: "ArrowDown" });
    expect(previewed()).toEqual([]);
    await vi.advanceTimersByTimeAsync(1_000);
    const highlighted = previewed();
    expect(new Set(highlighted).size).toBe(1);

    await fireEvent.keyDown(input, { key: "ArrowUp" });
    await fireEvent.keyDown(input, { key: "Enter" });
    expect(previewed().length).toBe(highlighted.length + 1);
    expect(previewed().at(-1)).not.toBe(highlighted[0]);
  });

  it("shows a repeated search's last results at once, then the server's current ones", async () => {
    const titled = (title: string) =>
      ({ ...mockPullFixture(42), Number: 1234, Title: title }) as unknown as PullRequest;
    let respond = (): Promise<PullRequest[]> => Promise.resolve([titled("First title")]);
    const client = makeGeneratedClient({
      PullRequestsService: { listPulls: vi.fn(() => respond()) },
      IssuesService: { listIssues: vi.fn(async () => []) },
    });
    const { rerender } = render(Palette, { props: { client } });
    const search = async (value: string) => {
      openPalette();
      await rerender({ client });
      await fireEvent.input(screen.getByRole("textbox", { name: "Search command palette" }), { target: { value } });
      return screen.getByRole("listbox", { name: "Search results" });
    };
    const close = async () => {
      closePalette();
      await rerender({ client });
    };
    const list = await search("#1234");
    await waitFor(() => expect(within(list).getByText("First title")).toBeTruthy());
    await waitFor(() => expect(within(list).queryByText("Searching...")).toBeNull());
    await close();

    const refreshed = Promise.withResolvers<PullRequest[]>();
    respond = () => refreshed.promise;
    const reopened = await search("#1234");
    expect(within(reopened).getByText("First title")).toBeTruthy();
    expect(within(reopened).getByText("Searching...")).toBeTruthy();
    refreshed.resolve([titled("Renamed title")]);
    await waitFor(() => expect(within(reopened).getByText("Renamed title")).toBeTruthy());
    expect(within(reopened).queryByText("First title")).toBeNull();
    await close();

    respond = () => Promise.reject(new TypeError("offline"));
    const offline = await search("#1234");
    await waitFor(() => expect(within(offline).getByText("Could not reach Forge")).toBeTruthy());
    expect(within(offline).getByText("Renamed title")).toBeTruthy();

    // Another query never borrows these rows.
    await fireEvent.input(screen.getByRole("textbox", { name: "Search command palette" }), {
      target: { value: "#999" },
    });
    expect(within(offline).queryByText("Renamed title")).toBeNull();
  });

  it("uses exact number lookup only for #number and repo#number queries and invokes onOpenItem for issues", async () => {
    const baseIssue = mockIssueFixture(7);
    const issueA = {
      ...baseIssue,
      ID: 1,
      Number: 1234,
      State: "open",
      Title: "Alpha issue",
      repo_owner: "acme",
      repo_name: "alpha",
      repo: { ...baseIssue.repo, owner: "acme", name: "alpha", repo_path: "acme/alpha" },
    } as unknown as Issue;
    const issueB = {
      ...baseIssue,
      ID: 2,
      Number: 1234,
      State: "closed",
      Title: "Beta issue",
      repo_owner: "acme",
      repo_name: "beta",
      repo: { ...baseIssue.repo, owner: "acme", name: "beta", repo_path: "acme/beta" },
    } as unknown as Issue;
    const listPulls = vi.fn(async () => []);
    const listIssues = vi.fn(async () => [issueA, issueB]);
    const onOpenItem = vi.fn();
    const client = makeGeneratedClient({
      PullRequestsService: { listPulls },
      IssuesService: { listIssues },
    });
    const { rerender } = render(Palette, { props: { client, onOpenItem } });
    openPalette();
    await rerender({ client, onOpenItem });
    const input = screen.getByRole("textbox", { name: "Search command palette" });

    await fireEvent.input(input, { target: { value: "issue:beta#1234" } });
    await waitFor(() => expect(screen.getAllByText("Beta issue").length).toBeGreaterThan(0));
    expect(listPulls).not.toHaveBeenCalled();
    expect(listIssues).toHaveBeenCalledTimes(2);
    expect(listIssues).toHaveBeenCalledWith(
      { numbers: [1234], state: "open", limit: 50 },
      { signal: expect.any(AbortSignal) },
    );
    expect(listIssues).toHaveBeenCalledWith(
      { numbers: [1234], state: "all", limit: 50 },
      { signal: expect.any(AbortSignal) },
    );
    expect(screen.queryByText("Alpha issue")).toBeNull();

    await fireEvent.keyDown(input, { key: "Enter" });
    expect(onOpenItem).toHaveBeenCalledWith(
      expect.objectContaining({ itemType: "issue", number: 1234, owner: "acme", name: "beta" }),
    );
  });

  it("Title mode keeps loaded matches until the server answers", async () => {
    const titled = (number: number, title: string) =>
      ({ ...mockPullFixture(42), ID: number, Number: number, Title: title }) as unknown as PullRequest;
    const loaded = [titled(1, "Cache warmup"), titled(2, "Login redirect")];
    const pending = new Map<
      string,
      Array<{ resolve: (rows: PullRequest[]) => void; reject: (error: Error) => void }>
    >();
    const resolveAll = (key: string, rows: PullRequest[]) => {
      for (const deferred of pending.get(key) ?? []) deferred.resolve(rows);
    };
    const rejectAll = (key: string, error: Error) => {
      for (const deferred of pending.get(key) ?? []) deferred.reject(error);
    };
    const listPulls = vi.fn(
      (params?: { q?: string; title_contains?: string }) =>
        new Promise<PullRequest[]>((resolve, reject) => {
          const key = params?.title_contains ?? params?.q ?? "";
          const list = pending.get(key) ?? [];
          list.push({ resolve, reject });
          pending.set(key, list);
        }),
    );
    const client = makeGeneratedClient({
      PullRequestsService: { listPulls },
      IssuesService: { listIssues: vi.fn(async () => []) },
    });
    const stores = {
      pulls: {
        getPulls: () => loaded,
        getSelectedPR: () => null,
      },
      issues: { getIssues: () => [], getSelectedIssue: () => null },
    };
    const { rerender } = render(Palette, { props: { client }, context: new Map([[STORES_KEY, stores]]) });
    openPalette();
    await rerender({ client });
    const dialog = screen.getByRole("dialog", { name: "Command palette" });
    const input = screen.getByRole("textbox", { name: "Search command palette" });
    const pullGroup = () =>
      [...dialog.querySelectorAll(".palette-group")].find(
        (group) => group.querySelector(".palette-group-header > span")?.textContent === "Pull requests",
      );
    const pullStatus = () => pullGroup()?.querySelector(".palette-group-status")?.textContent ?? null;
    const pullRows = () =>
      [...(pullGroup()?.querySelectorAll(".palette-row-label") ?? [])].map((row) => row.textContent);

    await fireEvent.input(input, { target: { value: "cache" } });
    await waitFor(() => expect(pending.get("cache")?.length).toBe(2));
    expect(pullStatus()).toBe("Searching...");
    expect(pullRows()).toEqual(["Cache warmup"]);

    resolveAll("cache", [titled(3, "Older cache repair")]);
    await waitFor(() => expect(pullRows()).toEqual(["Older cache repair"]));
    expect(pullStatus()).toBeNull();

    await fireEvent.input(input, { target: { value: "cache w" } });
    expect(pullStatus()).toBe("Searching...");
    expect(pullRows()).toEqual(["Cache warmup"]);
    await waitFor(() => expect(pending.get("cache w")?.length).toBe(2));
    rejectAll(
      "cache w",
      new GeneratedProblemResponse(
        { status: 503, code: "serviceUnavailable", title: "Service Unavailable" },
        new Response(null, { status: 503 }),
      ),
    );
    await waitFor(() => expect(pullStatus()).toBe("Service Unavailable"));
    expect(pullRows()).toEqual(["Cache warmup"]);
  });

  it.each([
    {
      name: "opens the first found pull when the default highlight was untouched",
      loaded: [],
      down: 0,
      rows: [3],
      opens: ["pr", 3],
    },
    { name: "keeps the highlighted pull when the response moves it", down: 1, rows: [3, 1, 2], opens: ["pr", 2] },
    { name: "keeps the first pull after moving down and back up", down: 1, up: 1, rows: [3, 1, 2], opens: ["pr", 1] },
    {
      name: "falls back to the first result when the highlighted pull is gone",
      down: 1,
      rows: [3, 4],
      opens: ["pr", 3],
    },
    {
      name: "keeps a highlighted issue when the response adds pulls",
      down: 2,
      rows: [3, 4, 1, 2],
      opens: ["issue", 9],
    },
    { name: "keeps a highlighted issue when the search fails", down: 2, rows: null, opens: ["issue", 9] },
  ])("Title mode $name", async ({ loaded: loadedNumbers = [1, 2], down, up, rows, opens }) => {
    // Fresh objects per call, as a server response never shares the loaded rows.
    const pull = (number: number) =>
      ({ ...mockPullFixture(42), ID: number, Number: number, Title: `Cache ${number}` }) as unknown as PullRequest;
    const issues = [9, 10].map(
      (number) => ({ ...mockIssueFixture(7), ID: number, Number: number, Title: "Cache issue" }) as unknown as Issue,
    );
    const loaded = loadedNumbers.map(pull);
    const response = Promise.withResolvers<PullRequest[]>();
    const request = vi.fn(() => response.promise);
    const client = makeGeneratedClient({
      PullRequestsService: { listPulls: request },
      IssuesService: { listIssues: vi.fn(async () => issues) },
    });
    const stores = {
      pulls: {
        getPulls: () => loaded,
        getSelectedPR: () => null,
      },
      issues: { getIssues: () => issues, getSelectedIssue: () => null },
    };
    const { rerender } = render(Palette, { props: { client }, context: new Map([[STORES_KEY, stores]]) });
    openPalette();
    await rerender({ client });
    const input = screen.getByRole("textbox", { name: "Search command palette" });
    await fireEvent.input(input, { target: { value: "cache" } });
    for (let i = 0; i < down; i++) await fireEvent.keyDown(input, { key: "ArrowDown" });
    for (let i = 0; i < (up ?? 0); i++) await fireEvent.keyDown(input, { key: "ArrowUp" });
    await waitFor(() => expect(request).toHaveBeenCalled());

    if (rows) response.resolve(rows.map(pull));
    else response.reject(new TypeError("offline"));
    await waitFor(() => expect(screen.queryByText("Searching...")).toBeNull());
    await fireEvent.keyDown(input, { key: "Enter" });

    const [recent] = JSON.parse(localStorage.getItem(RECENTS_KEY)!).items;
    expect([recent.kind, recent.ref.number]).toEqual(opens);
  });

  it("renders Docs search results without a global Kata section", async () => {
    const docsSearch = vi.fn(async () => ({
      query: "budget",
      truncated: false,
      hits: [
        {
          folder: "notes",
          folder_name: "Notes",
          name: "budget.md",
          rel_path: "finance/budget.md",
          score: 12,
          hit_type: "body" as const,
          line: 4,
          snippet: { text: "monthly budget", matches: [{ start: 8, end: 14 }] },
        },
      ],
    }));

    const { rerender } = render(Palette, { props: { docsSearch } });
    openPalette();
    await rerender({ docsSearch });
    const dialog = screen.getByRole("dialog", { name: "Command palette" });
    const input = screen.getByRole("textbox", { name: "Search command palette" });
    await fireEvent.input(input, { target: { value: "budget" } });
    const list = dialog.querySelector<HTMLElement>(".palette-list");
    expect(list).not.toBeNull();

    await waitFor(() => {
      expect(docsSearch).toHaveBeenCalledWith("budget", 11, expect.any(AbortSignal));
      expect(within(list!).queryByText("Kata tasks")).toBeNull();
      expect(within(list!).getByText("Docs")).toBeTruthy();
      expect(within(list!).getByText("finance/budget.md")).toBeTruthy();
    });
  });

  it("aborts a superseded Docs search", async () => {
    let firstSignal: AbortSignal | undefined;
    const docsSearch = vi.fn((query: string, _limit: number, signal?: AbortSignal) => {
      if (query === "first") {
        firstSignal = signal;
        return new Promise<never>(() => {});
      }
      return Promise.resolve({
        query,
        truncated: false,
        hits: [
          {
            folder: "notes",
            folder_name: "Notes",
            name: "second.md",
            rel_path: "second.md",
            score: 1,
            hit_type: "filename" as const,
          },
        ],
      });
    });
    const props = { docsSearch };
    const { rerender } = render(Palette, { props });
    openPalette();
    await rerender(props);
    const input = screen.getByRole("textbox", { name: "Search command palette" });

    await fireEvent.input(input, { target: { value: "first" } });
    await waitFor(() => expect(docsSearch).toHaveBeenCalledWith("first", 11, expect.any(AbortSignal)));
    await fireEvent.input(input, { target: { value: "second" } });
    await waitFor(() => expect(screen.getAllByText("second.md")).toHaveLength(1));
    await waitFor(() => expect(firstSignal?.aborted).toBe(true));
    expect(screen.queryAllByText("first.md")).toHaveLength(0);
    expect(screen.getAllByText("second.md")).toHaveLength(1);
  });

  it("selects injected Docs results with their callback", async () => {
    const onOpenDoc = vi.fn();
    const docsSearch = vi.fn(async () => ({
      query: "budget",
      truncated: false,
      hits: [
        {
          folder: "notes",
          folder_name: "Notes",
          name: "budget.md",
          rel_path: "finance/budget.md",
          score: 12,
          hit_type: "filename" as const,
        },
      ],
    }));

    const props = { docsSearch, onOpenDoc };
    const { rerender } = render(Palette, { props });
    openPalette();
    await rerender(props);
    let dialog = screen.getByRole("dialog", { name: "Command palette" });
    let input = screen.getByRole("textbox", { name: "Search command palette" });
    await fireEvent.input(input, { target: { value: "budget" } });
    let list = dialog.querySelector<HTMLElement>(".palette-list");
    expect(list).not.toBeNull();
    await waitFor(() => expect(within(list!).getByText("finance/budget.md")).toBeTruthy());
    await fireEvent.click(within(list!).getByText("finance/budget.md"));
    expect(onOpenDoc).toHaveBeenCalledWith("notes", "finance/budget.md");
  });

  it("matches loaded Activity subjects in 0ms before the server answers", async () => {
    const base = mockPullFixture(42);
    const listPulls = vi.fn(() => new Promise<PullRequest[]>(() => {}));
    const listIssues = vi.fn(() => new Promise<Issue[]>(() => {}));
    const client = makeGeneratedClient({
      PullRequestsService: { listPulls },
      IssuesService: { listIssues },
    });
    const stores = {
      pulls: { getPulls: () => [], getSelectedPR: () => null },
      issues: { getIssues: () => [], getSelectedIssue: () => null },
      activity: {
        getActivityItems: () => [],
        getWorkspaceActivity: () => [],
        getItemActivity: () => [
          {
            activity_at: "2026-04-27T12:00:00Z",
            event_ledger_revision: "",
            item_author: "alice",
            item_number: 1482,
            item_state: "open",
            item_title: "Restore deleted rows on sync",
            item_type: "pr",
            item_url: "https://github.com/acme/widgets/pull/1482",
            platform_host: "github.com",
            repo_owner: "acme",
            repo_name: "widgets",
            repo: base.repo,
          },
        ],
      },
    };
    const { rerender } = render(Palette, { props: { client }, context: new Map([[STORES_KEY, stores]]) });
    openPalette();
    await rerender({ client });
    const input = screen.getByRole("textbox", { name: "Search command palette" });

    await fireEvent.input(input, { target: { value: "1482" } });
    // Available immediately from Activity without waiting for the pending server call.
    expect(screen.getByText("Restore deleted rows on sync")).toBeTruthy();
  });

  it("filters repositories with @ and updates the global repo filter", async () => {
    const stores = {
      pulls: { getPulls: () => [], getSelectedPR: () => null },
      issues: { getIssues: () => [], getSelectedIssue: () => null },
      settings: {
        getConfiguredRepos: () => [
          {
            provider: "github",
            platform_host: "github.com",
            owner: "acme",
            name: "alpha",
            repo_path: "acme/alpha",
            is_glob: false,
            matched_repo_count: 1,
          },
          {
            provider: "github",
            platform_host: "github.com",
            owner: "acme",
            name: "widgets",
            repo_path: "acme/widgets",
            is_glob: false,
            matched_repo_count: 1,
          },
        ],
      },
    };
    const { rerender } = render(Palette, { props: {}, context: new Map([[STORES_KEY, stores]]) });
    openPalette();
    await rerender({});
    const input = screen.getByRole("textbox", { name: "Search command palette" });

    await fireEvent.input(input, { target: { value: "@wid" } });
    expect(screen.getByText("acme/widgets")).toBeTruthy();
    expect(screen.queryByText("acme/alpha")).toBeNull();

    await fireEvent.keyDown(input, { key: "Enter" });
    expect(getGlobalRepo()).toBe("github|github.com/acme/widgets");
  });

  it("searches workspaces with ws: and navigates on Enter", async () => {
    const listWorkspaces = vi.fn(
      async () =>
        ({
          workspaces: [
            {
              id: "ws-auth",
              status: "ready",
              repo_owner: "acme",
              repo_name: "widgets",
              item_type: "pr",
              item_number: 42,
              mr_title: "Auth token refresh",
              git_head_ref: "fix/auth-refresh",
              repo: mockPullFixture(42).repo,
            },
          ],
        }) as unknown as ListWorkspacesOutputBody,
    );
    const client = makeGeneratedClient({
      WorkspacesService: { listWorkspaces },
    });
    const { rerender } = render(Palette, { props: { client } });
    openPalette();
    await rerender({ client });
    const input = screen.getByRole("textbox", { name: "Search command palette" });

    await fireEvent.input(input, { target: { value: "ws:auth" } });
    await waitFor(() => expect(screen.getByText("Auth token refresh")).toBeTruthy());

    await fireEvent.keyDown(input, { key: "Enter" });
    expect(window.location.pathname).toBe("/terminal/ws-auth");
  });

  it("refreshes a merged recent by repository identity and opens its renamed route", async () => {
    const lastSelectedAt = new Date(Date.now() - 60_000).toISOString();
    const ref = {
      itemType: "pr",
      provider: "github",
      platformHost: "github.com",
      repositoryKey: { kind: "id", id: 12 },
      owner: "acme",
      name: "widgets",
      repoPath: "acme/widgets",
      number: 42,
    };
    localStorage.setItem(
      RECENTS_KEY,
      JSON.stringify({ version: 1, items: [{ kind: "pr", ref, title: "Old title", state: "open", lastSelectedAt }] }),
    );
    const pull = mockPullFixture(42);
    const replacement = { ...pull, repo: { ...pull.repo, platform_repo_id: 13 } };
    const merged: PullRequest = {
      ...pull,
      Title: "Updated title",
      State: "merged",
      repo: { ...pull.repo, platform_repo_id: 12, owner: "team", name: "tools", repo_path: "team/tools" },
    };
    const listPulls = vi.fn(async () => [replacement, merged]);
    const client = makeGeneratedClient({ PullRequestsService: { listPulls } });
    const onOpenItem = vi.fn();
    render(Palette, { props: { client, onOpenItem } });
    openPalette();
    const title = await screen.findByText("Updated title");
    expect(listPulls).toHaveBeenCalledWith({ numbers: [42], state: "all" }, { signal: expect.any(AbortSignal) });
    expect(screen.getByText(/merged/i)).toBeTruthy();
    expect(screen.getByText(/team\/tools #42/)).toBeTruthy();
    const renamed = { ...ref, owner: "team", name: "tools", repoPath: "team/tools" };
    expect(JSON.parse(localStorage.getItem(RECENTS_KEY)!).items).toEqual([
      { kind: "pr", ref: renamed, title: "Updated title", state: "merged", lastSelectedAt },
    ]);
    await fireEvent.click(title);
    expect(onOpenItem).toHaveBeenCalledWith(renamed);
  });

  it("keeps both recents when a renamed repository takes over another repository's path", async () => {
    const pull = mockPullFixture(42);
    const repo = { ...pull.repo, platform_repo_id: 12 };
    const ref = {
      itemType: "pr",
      provider: repo.provider,
      platformHost: repo.platform_host,
      repositoryKey: { kind: "id", id: 11 },
      owner: repo.owner,
      name: repo.name,
      repoPath: repo.repo_path,
      number: pull.Number,
    };
    const previous = { kind: "pr", ref, title: "Previous repository", lastSelectedAt: new Date().toISOString() };
    const live = {
      kind: "pr",
      ref: { ...ref, repositoryKey: { kind: "id", id: 12 }, name: "old", repoPath: "acme/old" },
      lastSelectedAt: new Date(Date.now() - 60_000).toISOString(),
    };
    localStorage.setItem(RECENTS_KEY, JSON.stringify({ version: 1, items: [previous, live] }));
    const client = makeGeneratedClient({ PullRequestsService: { listPulls: async () => [{ ...pull, repo }] } });
    render(Palette, { props: { client } });
    openPalette();
    await screen.findByText(pull.Title);
    expect(screen.getByText(previous.title)).toBeTruthy();
    expect(screen.getAllByText(/acme\/widgets #42/)).toHaveLength(2);
    expect(JSON.parse(localStorage.getItem(RECENTS_KEY)!).items).toEqual([
      previous,
      expect.objectContaining({ ref: { ...ref, repositoryKey: live.ref.repositoryKey } }),
    ]);
  });

  it("keeps the newest selection when two recent paths resolve to the same pull after a rename", async () => {
    const pull = mockPullFixture(42);
    const repo = { ...pull.repo, platform_repo_id: 12 };
    const ref = {
      itemType: "pr",
      provider: repo.provider,
      platformHost: repo.platform_host,
      repositoryKey: { kind: "id", id: 12 },
      owner: repo.owner,
      name: repo.name,
      repoPath: repo.repo_path,
      number: pull.Number,
    };
    const newest = { kind: "pr", ref, lastSelectedAt: new Date().toISOString() };
    const older = {
      kind: "pr",
      ref: { ...ref, name: "old", repoPath: "acme/old" },
      lastSelectedAt: new Date(Date.now() - 60_000).toISOString(),
    };
    const third = { ...older, ref: { ...older.ref, number: 43 } };
    const unkeyed = { ...newest, ref: { ...ref, repositoryKey: undefined } };
    localStorage.setItem(RECENTS_KEY, JSON.stringify({ version: 1, items: [unkeyed, older, third] }));
    const stores = {
      pulls: { getPulls: () => [{ ...pull, repo }], getSelectedPR: () => null },
      issues: { getIssues: () => [], getSelectedIssue: () => null },
    };
    const response = Promise.withResolvers<PullRequest[]>();
    const client = makeGeneratedClient({ PullRequestsService: { listPulls: () => response.promise } });
    const onOpenItem = vi.fn();
    render(Palette, { props: { client, onOpenItem }, context: new Map([[STORES_KEY, stores]]) });
    openPalette();
    const input = await screen.findByRole("textbox", { name: "Search command palette" });
    expect(screen.getByText("acme/old #42")).toBeTruthy();
    await fireEvent.keyDown(input, { key: "ArrowDown" });
    await fireEvent.keyDown(input, { key: "ArrowDown" });
    response.resolve([
      { ...pull, repo },
      { ...pull, repo, Number: 43, Title: "Closed draft", IsDraft: true, State: "closed" },
    ]);
    await screen.findByText("Closed draft");
    const group = screen.getByText("Recently used").closest<HTMLElement>(".palette-group")!;
    expect(within(group).getAllByText(/acme\/widgets #42/)).toHaveLength(1);
    expect(screen.getByText(/^closed$/i)).toBeTruthy();
    expect(JSON.parse(localStorage.getItem(RECENTS_KEY)!).items).toEqual([
      expect.objectContaining(newest),
      expect.objectContaining({ state: "closed" }),
    ]);
    await fireEvent.keyDown(input, { key: "Enter" });
    expect(onOpenItem).toHaveBeenCalledWith({ ...ref, number: 43 });
  });

  it("opens a renamed issue at its saved path while the recent lookup is pending", async () => {
    const issue = mockIssueFixture(7);
    const repo = { ...issue.repo, platform_repo_id: 12 };
    const ref = {
      itemType: "issue",
      provider: repo.provider,
      platformHost: repo.platform_host,
      repositoryKey: { kind: "id", id: 12 },
      owner: "old",
      name: "tools",
      repoPath: "old/tools",
      number: issue.Number,
    };
    const recent = { kind: "issue", ref, lastSelectedAt: new Date().toISOString() };
    localStorage.setItem(RECENTS_KEY, JSON.stringify({ version: 1, items: [recent] }));
    const client = makeGeneratedClient({ IssuesService: { listIssues: () => new Promise<Issue[]>(() => {}) } });
    const stores = {
      pulls: { getPulls: () => [], getSelectedPR: () => null },
      issues: { getIssues: () => [{ ...issue, repo }], getSelectedIssue: () => null },
    };
    const onOpenItem = vi.fn();
    render(Palette, { props: { client, onOpenItem }, context: new Map([[STORES_KEY, stores]]) });
    openPalette();
    const group = (await screen.findByText("Recently used")).closest<HTMLElement>(".palette-group")!;
    await fireEvent.click(within(group).getByText("old/tools #7"));
    expect(onOpenItem).toHaveBeenCalledWith(ref);
    expect(JSON.parse(localStorage.getItem(RECENTS_KEY)!).items).toEqual([expect.objectContaining({ ref })]);
  });

  it("shows and saves a closed draft as closed when selected from search", async () => {
    const pull = { ...mockPullFixture(42), Title: "Retired feature", State: "closed", IsDraft: true };
    const client = makeGeneratedClient({
      PullRequestsService: { listPulls: async () => [pull] as unknown as PullRequest[] },
      IssuesService: { listIssues: async () => [] },
    });
    render(Palette, { props: { client } });
    openPalette();
    const input = await screen.findByRole("textbox", { name: "Search command palette" });
    await fireEvent.input(input, { target: { value: "Retired" } });
    const row = await screen.findByRole("option", { name: /Retired feature/ });
    expect.soft(row.textContent).toMatch(/closed/i);
    await fireEvent.click(row);
    expect(JSON.parse(localStorage.getItem(RECENTS_KEY)!).items[0].state).toBe("closed");
  });

  it("copies the saved pull route when Bitbucket has no self link and refresh is pending", async () => {
    const writeText = vi.fn(async () => {});
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
    const pull = mockPullFixture(42);
    const repo = { ...pull.repo, provider: "bitbucket", platform_host: "code.example.com", platform_repo_id: 12 };
    const ref = {
      itemType: "pr",
      provider: repo.provider,
      platformHost: repo.platform_host,
      repositoryKey: { kind: "id", id: 12 },
      owner: "old",
      name: "tools",
      repoPath: "old/tools",
      number: pull.Number,
    };
    const recent = { kind: "pr", ref, lastSelectedAt: new Date().toISOString() };
    const mirror = {
      ...recent,
      ref: {
        ...ref,
        provider: "gitlab",
        platformHost: "gitlab.example.com",
      },
    };
    localStorage.setItem(RECENTS_KEY, JSON.stringify({ version: 1, items: [recent, mirror] }));
    const client = makeGeneratedClient({
      PullRequestsService: { listPulls: () => new Promise<PullRequest[]>(() => {}) },
    });
    const stores = {
      pulls: { getPulls: () => [{ ...pull, repo, URL: "" }], getSelectedPR: () => null },
      issues: { getIssues: () => [], getSelectedIssue: () => null },
    };
    render(Palette, { props: { client }, context: new Map([[STORES_KEY, stores]]) });
    openPalette();
    const input = await screen.findByRole("textbox", { name: "Search command palette" });
    expect(screen.getByRole("option", { name: /gitlab.*old\/tools #42/ })).toBeTruthy();
    await fireEvent.keyDown(input, { key: "c", metaKey: true });
    expect(writeText).toHaveBeenCalledWith(expect.stringContaining("old/tools"));
  });

  it("shows cached title and state for recents even when item lists are unloaded", async () => {
    localStorage.setItem(
      RECENTS_KEY,
      JSON.stringify({
        version: 1,
        items: [
          {
            kind: "pr",
            ref: {
              itemType: "pr",
              provider: "github",
              platformHost: "github.com",
              owner: "acme",
              name: "widgets",
              repoPath: "acme/widgets",
              number: 91,
            },
            title: "Cached PR title",
            state: "merged",
            lastSelectedAt: new Date().toISOString(),
          },
        ],
      }),
    );
    const { rerender } = render(Palette, { props: {} });
    openPalette();
    await rerender({});
    expect(screen.getByText("Cached PR title")).toBeTruthy();
    expect(screen.getByText(/merged/i)).toBeTruthy();
  });

  it("supports opening with an initial > prefix and copying the highlighted URL with Cmd+C", async () => {
    const writeText = vi.fn(async () => {});
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: { writeText },
    });
    const pull = { ...mockPullFixture(42), Title: "Copyable PR" } as unknown as PullRequest;
    const stores = {
      pulls: { getPulls: () => [pull], getSelectedPR: () => null },
      issues: { getIssues: () => [], getSelectedIssue: () => null },
    };
    const { rerender } = render(Palette, { props: {}, context: new Map([[STORES_KEY, stores]]) });
    openPalette(">");
    await rerender({});
    const input = screen.getByRole("textbox", { name: "Search command palette" }) as HTMLInputElement;
    expect(input.value).toBe(">");

    await fireEvent.input(input, { target: { value: "pr:" } });
    input.setSelectionRange(3, 3);
    await fireEvent.keyDown(input, { key: "c", metaKey: true });
    expect(writeText).toHaveBeenCalledWith(pull.URL);
  });

  it("uses direct indexed number lookup even when Meaning mode is remembered", async () => {
    localStorage.setItem(SEARCH_MODE_KEY, "meaning");
    const openPR = {
      ...mockPullFixture(42),
      ID: 1234,
      Number: 1234,
      Title: "Direct number hit",
    } as unknown as PullRequest;
    const listPulls = vi.fn(async () => [openPR]);
    const listIssues = vi.fn(async () => []);
    const client = makeGeneratedClient({
      PullRequestsService: { listPulls },
      IssuesService: { listIssues },
    });
    const { rerender } = render(Palette, { props: { client } });
    openPalette();
    await rerender({ client });
    const input = screen.getByRole("textbox", { name: "Search command palette" });

    await fireEvent.input(input, { target: { value: "#1234" } });
    await waitFor(() => expect(screen.getByText("Direct number hit")).toBeTruthy());
    expect(listPulls).toHaveBeenCalledWith(
      { numbers: [1234], state: "all", limit: 50 },
      { signal: expect.any(AbortSignal) },
    );
  });

  it("ranks an open exact-number issue above a merged or title-only PR so Enter opens the open issue", async () => {
    const titleOnlyPR = {
      ...mockPullFixture(42),
      ID: 425,
      Number: 425,
      State: "open",
      Title: "bump pin to a1234b56",
    } as unknown as PullRequest;
    const mergedPR = {
      ...mockPullFixture(42),
      ID: 1234,
      Number: 1234,
      State: "merged",
      Title: "Old merged PR",
    } as unknown as PullRequest;
    const openIssue = {
      ...mockIssueFixture(7),
      ID: 9234,
      Number: 1234,
      State: "open",
      Title: "Active exact issue",
    } as unknown as Issue;
    const onOpenItem = vi.fn();
    const client = makeGeneratedClient({
      PullRequestsService: { listPulls: vi.fn(async () => [titleOnlyPR, mergedPR]) },
      IssuesService: { listIssues: vi.fn(async () => [openIssue]) },
    });
    const { rerender } = render(Palette, { props: { client, onOpenItem } });
    openPalette();
    await rerender({ client, onOpenItem });
    const input = screen.getByRole("textbox", { name: "Search command palette" });

    await fireEvent.input(input, { target: { value: "1234" } });
    await waitFor(() => expect(screen.getByText("Active exact issue")).toBeTruthy());

    await fireEvent.keyDown(input, { key: "Enter" });
    expect(onOpenItem).toHaveBeenCalledWith(expect.objectContaining({ itemType: "issue", number: 1234 }));
  });

  it("returns no results when repo#number does not match any returned repository", async () => {
    const betaPR = {
      ...mockPullFixture(42),
      ID: 42,
      Number: 42,
      Title: "Beta change",
      repo_owner: "acme",
      repo_name: "beta",
      repo: { ...mockPullFixture(42).repo, owner: "acme", name: "beta", repo_path: "acme/beta" },
    } as unknown as PullRequest;
    const client = makeGeneratedClient({
      PullRequestsService: { listPulls: vi.fn(async () => [betaPR]) },
      IssuesService: { listIssues: vi.fn(async () => []) },
    });
    const { rerender } = render(Palette, { props: { client } });
    openPalette();
    await rerender({ client });
    const input = screen.getByRole("textbox", { name: "Search command palette" });

    await fireEvent.input(input, { target: { value: "nonexistent#42" } });
    await waitFor(() => expect(screen.getByText("No results")).toBeTruthy());
    expect(screen.queryByText("Beta change")).toBeNull();
  });

  it("uses tracked_repo_path for renamed configured repos, passes repo filter on repo#number, and updates footer hints", async () => {
    registerScopedActions("test-footer", [action("test.settings", "Open settings", "global")]);
    const listPulls = vi.fn(async () => []);
    const listIssues = vi.fn(async () => []);
    const client = makeGeneratedClient({
      PullRequestsService: { listPulls },
      IssuesService: { listIssues },
    });
    const stores = {
      pulls: { getPulls: () => [], getSelectedPR: () => null },
      issues: { getIssues: () => [], getSelectedIssue: () => null },
      settings: {
        getConfiguredRepos: () => [
          {
            provider: "github",
            platform_host: "github.com",
            owner: "acme",
            name: "old-name",
            repo_path: "acme/old-name",
            tracked_repo_path: "acme/new-name",
            is_glob: false,
            matched_repo_count: 1,
          },
        ],
      },
    };
    const { rerender } = render(Palette, { props: { client }, context: new Map([[STORES_KEY, stores]]) });
    openPalette();
    await rerender({ client });
    const dialog = screen.getByRole("dialog", { name: "Command palette" });
    const footer = dialog.querySelector(".palette-footer")!;
    expect(dialog.querySelector('[role="listbox"]')).not.toBeNull();
    // Command row highlighted: shows "run", omits "new tab" and "copy".
    expect(footer.textContent).toContain("↵ run");
    expect(footer.textContent).not.toContain("new tab");
    expect(footer.textContent).not.toContain("copy");

    const input = screen.getByRole("textbox", { name: "Search command palette" });
    await fireEvent.input(input, { target: { value: "new-name#77" } });
    await waitFor(() =>
      expect(listPulls).toHaveBeenCalledWith(
        { numbers: [77], repo: "github|github.com/acme/new-name", state: "all", limit: 50 },
        { signal: expect.any(AbortSignal) },
      ),
    );

    await fireEvent.input(input, { target: { value: "@new-name" } });
    expect(screen.getByText("acme/new-name")).toBeTruthy();
    expect(footer.textContent).toContain("↵ filter");
    expect(footer.textContent).toMatch(/(?:⌘|Ctrl\+)↵ source/);

    await fireEvent.keyDown(input, { key: "Enter" });
    expect(getGlobalRepo()).toBe("github|github.com/acme/new-name");
  });

  it("requests title_contains alongside q for both pulls and issues so Unicode-folded hits survive server responses", async () => {
    const unicodePR = {
      ...mockPullFixture(42),
      ID: 70,
      Number: 70,
      Title: "ÉQUIPE PR dashboard",
    } as unknown as PullRequest;
    const unicodeIssue = {
      ...mockIssueFixture(7),
      ID: 71,
      Number: 71,
      Title: "ÉQUIPE issue tracker",
    } as unknown as Issue;
    const listPulls = vi.fn(async (params?: { title_contains?: string; q?: string }) =>
      params?.title_contains ? [unicodePR] : [],
    );
    const listIssues = vi.fn(async (params?: { title_contains?: string; q?: string }) =>
      params?.title_contains ? [unicodeIssue] : [],
    );
    const client = makeGeneratedClient({
      PullRequestsService: { listPulls },
      IssuesService: { listIssues },
    });
    const stores = {
      pulls: { getPulls: () => [unicodePR], getSelectedPR: () => null },
      issues: { getIssues: () => [unicodeIssue], getSelectedIssue: () => null },
    };
    const { rerender } = render(Palette, { props: { client }, context: new Map([[STORES_KEY, stores]]) });
    openPalette();
    await rerender({ client });
    const input = screen.getByRole("textbox", { name: "Search command palette" });

    await fireEvent.input(input, { target: { value: "équipe" } });
    await waitFor(() =>
      expect(listPulls).toHaveBeenCalledWith(
        { title_contains: "équipe", state: "all", limit: 10 },
        { signal: expect.any(AbortSignal) },
      ),
    );
    await waitFor(() =>
      expect(listIssues).toHaveBeenCalledWith(
        { title_contains: "équipe", state: "all", limit: 10 },
        { signal: expect.any(AbortSignal) },
      ),
    );
    expect(screen.getByText("ÉQUIPE PR dashboard")).toBeTruthy();
    expect(screen.getByText("ÉQUIPE issue tracker")).toBeTruthy();
  });

  it("does not abort workspace fetches per keystroke and retries ws: after a failed background load", async () => {
    type WorkspacesResponse = Awaited<
      ReturnType<ReturnType<typeof makeGeneratedClient>["WorkspacesService"]["listWorkspaces"]>
    >;
    const firstPending = Promise.withResolvers<WorkspacesResponse>();
    let firstSignal: AbortSignal | null | undefined;
    let calls = 0;
    const listWorkspaces = vi.fn(async (options?: { signal?: AbortSignal | null | undefined }) => {
      calls++;
      if (calls === 1) {
        firstSignal = options?.signal;
        return firstPending.promise;
      }
      return {
        workspaces: [
          {
            id: "ws-retry",
            repo_owner: "acme",
            repo_name: "widgets",
            mr_title: "Recovered workspace",
            git_head_ref: "feat/retry",
            status: "ready",
            repo: { repo_path: "acme/widgets" },
          },
        ],
      } as unknown as WorkspacesResponse;
    });
    const client = makeGeneratedClient({
      PullRequestsService: { listPulls: vi.fn(async () => []) },
      IssuesService: { listIssues: vi.fn(async () => []) },
      WorkspacesService: { listWorkspaces },
    });
    const stores = {
      pulls: { getPulls: () => [], getSelectedPR: () => null },
      issues: { getIssues: () => [], getSelectedIssue: () => null },
    };
    const { rerender } = render(Palette, { props: { client }, context: new Map([[STORES_KEY, stores]]) });
    openPalette();
    await rerender({ client });
    const input = screen.getByRole("textbox", { name: "Search command palette" });

    // Rapid typing while the first background workspace load is still in flight
    // must keep it running without aborting or issuing duplicate requests.
    await fireEvent.input(input, { target: { value: "re" } });
    await waitFor(() => expect(listWorkspaces).toHaveBeenCalledTimes(1));
    await fireEvent.input(input, { target: { value: "rec" } });
    await fireEvent.input(input, { target: { value: "reco" } });
    expect(listWorkspaces).toHaveBeenCalledTimes(1);
    expect(firstSignal?.aborted).toBe(false);

    // Reject the in-flight background load, then enter explicit `ws:` to verify retry.
    firstPending.reject(new Error("temporary failure"));
    await waitFor(() => expect(listWorkspaces).toHaveBeenCalledTimes(1));

    await fireEvent.input(input, { target: { value: "ws:rec" } });
    await waitFor(() => expect(screen.getByText("Recovered workspace")).toBeTruthy());
    expect(listWorkspaces).toHaveBeenCalledTimes(2);
  });

  it("queries open and active-repo matches before pagination on numeric lookup", async () => {
    setGlobalRepo("github|github.com/acme/alpha");
    const activeMatch = {
      ...mockPullFixture(42),
      ID: 700,
      Number: 42,
      State: "open",
      Title: "Alpha exact hit",
      repo_owner: "acme",
      repo_name: "alpha",
      repo: { ...mockPullFixture(42).repo, owner: "acme", name: "alpha", repo_path: "acme/alpha" },
    } as unknown as PullRequest;
    const listPulls = vi.fn(async (params?: { repo?: string; state?: string }) =>
      params?.repo === "github|github.com/acme/alpha" ? [activeMatch] : [],
    );
    const listIssues = vi.fn(async () => []);
    const client = makeGeneratedClient({
      PullRequestsService: { listPulls },
      IssuesService: { listIssues },
    });
    const { rerender } = render(Palette, { props: { client } });
    openPalette();
    await rerender({ client });
    const input = screen.getByRole("textbox", { name: "Search command palette" });

    await fireEvent.input(input, { target: { value: "#42" } });
    await waitFor(() => expect(screen.getByText("Alpha exact hit")).toBeTruthy());
    expect(listPulls).toHaveBeenCalledWith(
      { numbers: [42], repo: "github|github.com/acme/alpha", state: "all", limit: 50 },
      { signal: expect.any(AbortSignal) },
    );
    expect(listPulls).toHaveBeenCalledWith(
      { numbers: [42], state: "open", limit: 50 },
      { signal: expect.any(AbortSignal) },
    );
  });

  it("disambiguates mirrored recent items sharing owner/repo#number across hosts", async () => {
    localStorage.setItem(
      RECENTS_KEY,
      JSON.stringify({
        version: 1,
        items: [
          {
            kind: "pr",
            ref: {
              itemType: "pr",
              provider: "github",
              platformHost: "github.com",
              owner: "acme",
              name: "widgets",
              repoPath: "acme/widgets",
              number: 42,
            },
            title: "Shared title",
            state: "open",
            lastSelectedAt: new Date().toISOString(),
          },
          {
            kind: "pr",
            ref: {
              itemType: "pr",
              provider: "gitlab",
              platformHost: "gitlab.example.com",
              owner: "acme",
              name: "widgets",
              repoPath: "acme/widgets",
              number: 42,
            },
            title: "Shared title",
            state: "open",
            lastSelectedAt: new Date().toISOString(),
          },
        ],
      }),
    );
    const { rerender } = render(Palette, { props: {} });
    openPalette();
    await rerender({});
    expect(screen.getByRole("option", { name: /github · github\.com\/acme\/widgets #42/ })).toBeTruthy();
    expect(screen.getByRole("option", { name: /gitlab · gitlab\.example\.com\/acme\/widgets #42/ })).toBeTruthy();
  });
});
