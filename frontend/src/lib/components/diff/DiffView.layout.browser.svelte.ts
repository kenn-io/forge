import { Effect } from "effect";
import { expect, it, onTestFinished, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { render } from "vitest-browser-svelte";
import "../../../app.css";
import { STORES_KEY } from "../../context.js";
import { createDiffStore } from "../../stores/diff.svelte.js";
import { makeTestAppRuntime } from "../../testing/effect-layers.js";
import DiffView from "./DiffViewRuntimeHarness.svelte";

it.each(["pull request", "commit"])("keeps the failure message and Retry in place through %s retries", async (kind) => {
  await page.viewport(900, 600);
  const unavailable = () => ({
    error: { title: "unavailable", status: 404 },
    response: new Response(null, { status: 404 }),
  });
  const downloading = () => ({
    error: { title: "unavailable", status: 503, details: { reason: "repositoryDownloading" } },
    response: new Response(null, { status: 503 }),
  });
  let answer = unavailable;
  let held = Promise.resolve();
  let release = () => {};
  const hold = () => (held = new Promise((resolve) => (release = resolve)));
  const runtime = makeTestAppRuntime({
    POST: vi.fn(async () => {
      await held;
      return { data: undefined, response: new Response(null, { status: 202 }) };
    }),
    GET: vi.fn(async () => {
      await held;
      return answer();
    }),
  });
  onTestFinished(() => Effect.runPromise(runtime.disposeEffect));
  const diff = createDiffStore({ runtime });
  const ref = { provider: "gitlab", platformHost: "gitlab.com", owner: "acme", name: "widgets" };
  const identity = { ...ref, repoPath: "acme/widgets" };
  if (kind === "commit") diff.loadCommitDiff(identity, "abc123");
  else diff.loadDiff("acme", "widgets", 1, identity);
  await vi.waitFor(() => expect(diff.getDiffError()).not.toBeNull());
  await render(DiffView, {
    props: { runtime, ...identity, number: 1, loadOnMount: false },
    context: new Map([[STORES_KEY, { diff }]]),
  });
  await document.fonts.ready;

  const button = () => document.querySelector<HTMLButtonElement>(".kit-empty-state__actions button")!;
  const places = () => {
    const message = document.querySelector(".kit-empty-state__title")!.getBoundingClientRect();
    const retry = button().getBoundingClientRect();
    // The button sits under the message, not beside it.
    expect(retry.top).toBeGreaterThan(message.bottom);
    return { message: message.top, retry: retry.top };
  };
  const failed = places();

  hold();
  button().click();
  await vi.waitFor(() => expect(button().disabled).toBe(true));
  expect(places()).toEqual(failed);
  release();
  await vi.waitFor(() => expect(button().disabled).toBe(false));
  expect(places()).toEqual(failed);

  if (kind === "commit") return;
  answer = downloading;
  button().click();
  await vi.waitFor(() => expect(document.body.textContent).toContain("Repository is still downloading"));
  expect(button().disabled).toBe(true);
  expect(places()).toEqual(failed);
});
