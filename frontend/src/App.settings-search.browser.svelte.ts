// Settings sidebar search on kit SettingsLayout's sidebarHeader snippet: the
// host owns filtering (kit just renders the category list it is given), so
// this covers the app-side contract — keyword matches, the empty-state
// notice, and that clearing the query restores the full grouped nav and the
// prior selection.

import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";

import { mountBrowserApp, resetKeyboardModuleState, type MountedBrowserApp } from "./test/browserAppHarness.js";
import { SEARCH_MODE_KEY } from "./lib/stores/keyboard/palette-semantic.js";
import { mockSettings } from "./test/mockApiFetch.js";

const WAIT = 10_000;

function navLabels(): string[] {
  return Array.from(document.querySelectorAll<HTMLElement>(".kit-settings__nav-label")).map(
    (el) => el.textContent?.trim() ?? "",
  );
}

describe("settings sidebar search", () => {
  let mounted: MountedBrowserApp | null = null;

  afterEach(async () => {
    mounted?.unmount();
    mounted = null;
    localStorage.clear();
    await resetKeyboardModuleState();
  });

  it("opens search by meaning settings from the palette's Set up", async () => {
    await page.viewport(1280, 900);
    localStorage.setItem(SEARCH_MODE_KEY, "meaning");
    const off = () =>
      Response.json(
        {
          status: 503,
          code: "serviceUnavailable",
          title: "Service Unavailable",
          detail: "Search by meaning is off. Turn it on in Settings.",
          details: { reason: "semanticSearchOff" },
        },
        { status: 503, headers: { "content-type": "application/problem+json" } },
      );
    mounted = await mountBrowserApp("/pulls", {
      overrides: [
        (req) => (req.url.searchParams.get("semantic") === "true" ? off() : null),
        (req) =>
          req.url.pathname === "/api/v1/settings/search-by-meaning"
            ? Response.json({
                state: "off",
                download_bytes: 295_000_000,
                ollama_available: false,
                repairable: false,
                downloaded: 0,
                total: 0,
              })
            : null,
      ],
    });
    await page.getByRole("button", { name: "Open command palette" }).click();
    await page.getByRole("textbox", { name: "Search command palette" }).fill("flaky ci");
    await page.getByRole("button", { name: "Set up" }).click();

    await expect.element(page.getByRole("heading", { name: "Search by meaning", exact: true })).toBeVisible();
    await expect
      .element(page.getByText("Downloads 295 MB once, shared with other apps that search by meaning"))
      .toBeVisible();
  });

  it("opens repository settings from the pull list", async () => {
    await page.viewport(1280, 900);
    mounted = await mountBrowserApp("/pulls");
    await page.getByRole("button", { name: "+ Add repository" }).click();
    await expect.element(page.getByRole("heading", { name: "Repositories", exact: true })).toBeVisible();
  });

  it("puts general settings first and opens the existing section links", async () => {
    await page.viewport(1280, 900);
    mounted = await mountBrowserApp("/settings");
    await vi.waitFor(() => expect(navLabels()).toHaveLength(16), WAIT);
    expect(document.querySelector(".kit-settings__group-title")?.textContent?.trim()).toBe("General");
    expect(navLabels().slice(0, 2)).toEqual(["Appearance", "Visible modes"]);
    await expect.element(page.getByRole("heading", { name: "Appearance", exact: true })).toBeVisible();

    const search = document.querySelector<HTMLInputElement>(".kit-settings__sidebar-header input[type='search']")!;
    search.value = "visible modes";
    search.dispatchEvent(new Event("input", { bubbles: true }));
    await vi.waitFor(() => expect(navLabels()).toEqual(["Visible modes"]), WAIT);
    await expect.element(page.getByRole("heading", { name: "Visible modes", exact: true })).toBeVisible();

    search.value = "navigation";
    search.dispatchEvent(new Event("input", { bubbles: true }));
    await vi.waitFor(() => expect(navLabels()).toEqual(["Appearance", "Visible modes"]), WAIT);

    for (const [section, title] of [
      ["settings-modes", "Visible modes"],
      ["settings-appearance", "Appearance"],
    ] as const) {
      mounted.unmount();
      mounted = await mountBrowserApp(`/settings?section=${section}`);
      await expect.element(page.getByRole("heading", { name: title, exact: true })).toBeVisible();
    }
  });

  it("opens workspace behavior and terminal controls together", async () => {
    await page.viewport(1280, 900);
    mounted = await mountBrowserApp("/settings?section=settings-workspaces");

    await expect.element(page.getByRole("heading", { name: "Workspaces", exact: true })).toBeVisible();
    await expect.element(page.getByRole("button", { name: "Assign new workspace items to me" })).toBeVisible();
    await expect.element(page.getByLabelText("Monospace font family", { exact: false })).toBeVisible();
    await expect.element(page.getByLabelText("Retained terminal sessions", { exact: false })).toBeVisible();
  });

  it("filters categories by keywords, shows an empty notice, and restores on clear", async () => {
    await page.viewport(1280, 900);
    mounted = await mountBrowserApp("/settings");
    await vi.waitFor(() => expect(navLabels()).toHaveLength(16), WAIT);

    const search = document.querySelector<HTMLInputElement>(".kit-settings__sidebar-header input[type='search']");
    expect(search).not.toBeNull();

    const setQuery = async (value: string) => {
      search!.value = value;
      search!.dispatchEvent(new Event("input", { bubbles: true }));
      await Promise.resolve();
    };

    // "ligatures" is a search-only keyword: it appears in no label, group,
    // or summary, so a hit proves keyword matching.
    await setQuery("ligatures");
    await vi.waitFor(() => expect(navLabels()).toEqual(["Workspaces"]), WAIT);
    await expect.element(page.getByLabelText("Monospace font family", { exact: false })).toBeVisible();
    // The Workspace group heading survives for its remaining item.
    expect(
      Array.from(document.querySelectorAll(".kit-settings__group-title")).map((el) => el.textContent?.trim()),
    ).toEqual(["Workspace"]);

    await setQuery("no such setting anywhere");
    await vi.waitFor(() => expect(navLabels()).toEqual([]), WAIT);
    expect(document.querySelector(".settings-page")?.textContent).toContain("No matching settings");

    await setQuery("");
    await vi.waitFor(() => expect(navLabels()).toHaveLength(16), WAIT);
    expect(document.querySelector(".settings-page")?.textContent).not.toContain("No matching settings");
  });

  it("keeps the selected category while it is filtered out and restores it on clear", async () => {
    await page.viewport(1280, 900);
    mounted = await mountBrowserApp("/settings");
    await vi.waitFor(() => expect(navLabels()).toHaveLength(16), WAIT);

    const workspacesButton = Array.from(document.querySelectorAll<HTMLButtonElement>(".kit-settings__nav-item")).find(
      (btn) => btn.textContent?.includes("Workspaces"),
    );
    workspacesButton!.click();
    await vi.waitFor(() => {
      expect(document.querySelector(".kit-settings__nav-item--active")?.textContent).toContain("Workspaces");
    }, WAIT);

    const search = document.querySelector<HTMLInputElement>(".kit-settings__sidebar-header input[type='search']")!;
    search.value = "fleet";
    search.dispatchEvent(new Event("input", { bubbles: true }));
    // Workspaces is filtered out; kit's display falls back to the first
    // visible category without committing it to the bound selection.
    await vi.waitFor(() => expect(navLabels()).toEqual(["Fleet federation"]), WAIT);

    search.value = "";
    search.dispatchEvent(new Event("input", { bubbles: true }));
    await vi.waitFor(() => {
      expect(document.querySelector(".kit-settings__nav-item--active")?.textContent).toContain("Workspaces");
    }, WAIT);
  });

  it("'Back to app' routes to an in-app view rather than browser history", async () => {
    await page.viewport(1280, 900);
    mounted = await mountBrowserApp("/settings");
    await vi.waitFor(() => expect(navLabels()).toHaveLength(16), WAIT);

    // The fix's contract is that this control must not fall back to
    // window.history.back(): on a direct or bookmarked /settings entry the
    // previous history entry can be an unrelated site, so history.back() would
    // navigate out of kenn-forge. Asserting the resulting route alone is not a
    // reliable guard here — the harness's leftover history can make back() land
    // on "/" by coincidence — so stub back() (also keeps a regressed impl from
    // navigating the test page away) and assert it is never reached.
    const backSpy = vi.spyOn(window.history, "back").mockImplementation(() => {});
    const back = document.querySelector<HTMLButtonElement>(".settings-page .back-button");
    expect(back).not.toBeNull();
    back!.click();
    // backToApp runs synchronously on click, so this fails fast on a regression.
    expect(backSpy).not.toHaveBeenCalled();

    await vi.waitFor(() => expect(document.querySelector(".activity-feed")).not.toBeNull(), WAIT);
    expect(document.querySelector(".settings-page")).toBeNull();
    expect(new URL(window.location.href).pathname).toBe("/");
    backSpy.mockRestore();
  });

  it("keeps Kata mapping settings available without a full Kata mode", async () => {
    await page.viewport(1280, 900);
    mounted = await mountBrowserApp("/settings", {
      overrides: [
        (req) => {
          if (req.method !== "GET" || req.url.pathname !== "/api/v1/settings") return null;
          return new Response(
            JSON.stringify({
              ...mockSettings,
              modes: { ...mockSettings.modes },
            }),
            { headers: { "content-type": "application/json" } },
          );
        },
        (req) => {
          if (req.method !== "GET" || req.url.pathname !== "/api/v1/kata/daemons") return null;
          return Response.json({
            daemons: [{ id: "work", url: "http://127.0.0.1:7777", default: true, auth: "none", health: "connected" }],
          });
        },
        (req) => {
          if (req.method !== "GET" || req.url.pathname !== "/api/v1/kata/project-mappings") return null;
          return Response.json({ daemon_id: "work", projects: [], targets: [] });
        },
      ],
    });

    await vi.waitFor(() => expect(navLabels()).toHaveLength(16), WAIT);
    expect(navLabels()).toContain("Kata mappings");
    expect(mounted.api.requests.filter((req) => req.url.pathname.includes("/kata/daemons"))).toHaveLength(1);
    await vi.waitFor(
      () => expect(mounted!.api.requests.some((req) => req.url.pathname.includes("/kata/project-mappings"))).toBe(true),
      WAIT,
    );
  });
});
