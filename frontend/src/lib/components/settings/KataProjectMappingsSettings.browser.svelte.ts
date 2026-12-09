import { Effect } from "effect";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { cleanup, render } from "vitest-browser-svelte";

import "../../../app.css";
import KataProjectMappingsSettings from "./KataProjectMappingsSettingsRuntimeHarness.svelte";

vi.mock("../../api/kata/integration.js", () => ({
  fetchKataDaemons: () =>
    Effect.runPromise(
      Effect.succeed([{ id: "work", url: "http://127.0.0.1:7777", default: true, auth: "none", health: "connected" }]),
    ),
  getKataProjectMappings: () => Effect.runPromise(Effect.succeed({ daemon_id: "work", projects: [], targets: [] })),
}));

describe("KataProjectMappingsSettings manual mappings (browser)", () => {
  afterEach(() => {
    cleanup();
  });

  it("lines up the daemon and Project UID inputs with the repository picker", async () => {
    await render(KataProjectMappingsSettings, {
      props: {
        mappings: [
          {
            daemon_id: "work",
            project_uid: "project-old",
            provider: "github",
            platform_host: "github.com",
            repo_path: "acme/old",
          },
        ],
        onUpdate: vi.fn(),
      },
    });

    const daemon = page.getByRole("textbox", { name: "Kata project project-old daemon ID" });
    const project = page.getByRole("textbox", { name: "Kata project project-old UID" });
    const repo = page.getByRole("button", { name: /project-old repository target/ });
    await expect.element(repo).toBeVisible();

    const repoTop = repo.element().getBoundingClientRect().top;
    expect(daemon.element().getBoundingClientRect().top).toBeCloseTo(repoTop, 0);
    expect(project.element().getBoundingClientRect().top).toBeCloseTo(repoTop, 0);
  });
});
