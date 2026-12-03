import { afterEach, expect, it, vi } from "vite-plus/test";
import { cleanup, render } from "vitest-browser-svelte";

import "../../../app.css";
import { appRuntimeHarness } from "../../../test/appRuntimeHarness.js";
import ExternalContextCards from "./ExternalContextCards.svelte";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

it("keeps the PR layout steady while an external source determines it is not applicable", async () => {
  const initial = Promise.withResolvers<void>();
  const refresh = Promise.withResolvers<void>();
  let reads = 0;
  let responses = 0;
  vi.stubGlobal("fetch", async (request: Request) => {
    if (request.url.endsWith("/external-context/sources")) {
      return Response.json({ sources: [{ id: "checks", name: "Quality checks" }] });
    }
    if (request.url.includes("/external-context/checks")) {
      await (reads++ === 0 ? initial.promise : refresh.promise);
      responses++;
      return Response.json({ card: null });
    }
    throw new Error(`Unexpected request: ${request.url}`);
  });
  const target = document.createElement("div");
  const description = document.createElement("p");
  description.textContent = "Pull request description";
  document.body.append(target, description);
  try {
    await document.fonts.ready;
    const top = description.getBoundingClientRect().top;
    const componentProps = {
      ref: { provider: "github", owner: "example", name: "project", repoPath: "example/project" },
      repositoryKey: { kind: "id" as const, id: 123 },
      number: 42,
      headSha: "a".repeat(40),
    };
    const view = await render(appRuntimeHarness(ExternalContextCards), {
      target,
      props: { component: ExternalContextCards, componentProps },
    });
    await expect.poll(() => reads).toBe(1);
    expect(description.getBoundingClientRect().top).toBe(top);
    expect(target.querySelector(".external-context")).toBeNull();

    initial.resolve();
    await expect.poll(() => responses).toBe(1);
    expect(description.getBoundingClientRect().top).toBe(top);

    // A detail refresh rebuilds the props of the same pull request, which is
    // no reason to run the source again.
    await view.rerender({
      componentProps: {
        ...componentProps,
        ref: { ...componentProps.ref },
        repositoryKey: { ...componentProps.repositoryKey },
      },
    });
    await new Promise((resolve) => setTimeout(resolve, 100));
    expect(reads).toBe(1);

    // A new head is, and the layout holds while that read is pending.
    await view.rerender({ componentProps: { ...componentProps, headSha: "b".repeat(40) } });
    await expect.poll(() => reads).toBe(2);
    expect(description.getBoundingClientRect().top).toBe(top);
    expect(target.querySelector(".external-context")).toBeNull();
    refresh.resolve();
    await expect.poll(() => responses === reads).toBe(true);
    expect(target.querySelector(".external-context")).toBeNull();
    expect(description.getBoundingClientRect().top).toBe(top);
  } finally {
    cleanup();
    target.remove();
    description.remove();
  }
});
