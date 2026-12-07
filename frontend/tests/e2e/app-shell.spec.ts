import { expect, test } from "@playwright/test";

import { mockApi } from "./support/mockApi";

// Live-header theme-toggle wiring and bundled-font startup behavior.
//
// Detailed toggle render assertions live in the browser tier
// (src/lib/components/layout/ThemeToggle.browser.svelte.ts). This spec keeps
// the route-level wiring that mounts ThemeToggle inside AppHeader and the
// bundled-font loading/first-paint checks.

test.beforeEach(async ({ page }) => {
  await mockApi(page);
});

test("selects the host quiet canvas before the app loads", async ({ page }) => {
  await page.goto("/");
  await expect(page.getByTitle("Toggle theme")).toBeVisible();
  await page.addInitScript(() => {
    (globalThis as { __KIT_UI_HOST_THEME__?: string }).__KIT_UI_HOST_THEME__ = "quiet";
  });
  await page.route(/\/assets\/.*\.js(?:\?.*)?$/, (route) => route.abort());
  for (const [mode, background] of [
    ["light", "rgb(247, 248, 250)"],
    ["dark", "rgb(21, 22, 24)"],
  ] as const) {
    await page.emulateMedia({ colorScheme: mode });
    await page.reload();
    await expect(page.locator("html")).toHaveAttribute("data-host-theme", "");
    await expect(page.locator("html")).toHaveCSS("background-color", background);
  }
});

for (const scenario of [
  { label: "host theme", host: "manila", saved: "quiet", expected: "manila", dark: true },
  { label: "e-reader", host: "manila", saved: "e-reader", expected: "e-reader", dark: false },
  { label: "color e-reader", host: "manila", saved: "e-reader-color", expected: "e-reader-color", dark: false },
  { label: "standalone", host: "", saved: "quiet", expected: "quiet", dark: true },
] as const) {
  test(`selects ${scenario.label} before the app loads`, async ({ page }) => {
    await page.emulateMedia({ colorScheme: "dark" });
    await page.goto("/");
    await expect(page.getByTitle("Toggle theme")).toBeVisible();
    await page.evaluate((saved) => {
      const key = Object.keys(localStorage).find((item) => item.endsWith("-theme-name"));
      if (!key) throw new Error("Theme name was not saved");
      localStorage.setItem(key, saved);
    }, scenario.saved);
    await page.addInitScript((host) => {
      (globalThis as { __KIT_UI_HOST_THEME__?: string }).__KIT_UI_HOST_THEME__ = host;
    }, scenario.host);
    await page.route(/\/assets\/.*\.js(?:\?.*)?$/, (route) => route.abort());
    await page.reload();
    const root = page.locator("html");
    await expect(root).toHaveAttribute("data-kit-theme", scenario.expected);
    if (scenario.host) await expect(root).toHaveAttribute("data-host-theme", "");
    if (scenario.dark) await expect(root).toHaveClass(/dark/);
    else await expect(root).not.toHaveClass(/dark/);
    if (scenario.label === "host theme") await expect(root).toHaveCSS("background-color", "rgb(33, 30, 26)");
    if (scenario.label === "standalone") {
      await expect(root).not.toHaveAttribute("data-host-theme");
      await expect(root).toHaveCSS("background-color", "rgb(12, 13, 16)");
      await page.emulateMedia({ colorScheme: "light" });
      await page.reload();
      await expect(root).toHaveCSS("background-color", "rgb(232, 232, 228)");
    }
  });
}

test("header theme toggle flips dark mode in the live shell", async ({ page }) => {
  await page.emulateMedia({ colorScheme: "light" });
  await page.goto("/");

  const root = page.locator("html");
  const button = page.getByTitle("Toggle theme");

  // Detailed computed-style / icon-fill / icon-swap assertions live in the
  // browser-tier ThemeToggle test. Here we only verify the integration it
  // cannot: AppHeader mounts the real toggle, and clicking it flips html.dark
  // through the shipped shell.
  await expect(button).toBeVisible();
  await expect(root).not.toHaveClass(/dark/);

  await button.click();
  await expect(root).toHaveClass(/dark/);

  await button.click();
  await expect(root).not.toHaveClass(/dark/);
});

test("dark canvas and sidebar use the approved color", async ({ page }) => {
  await page.emulateMedia({ colorScheme: "dark" });
  await page.goto("/pulls/github/acme/widgets/55");

  await expect(page.locator("body")).toHaveCSS("background-color", "rgb(12, 13, 16)");
  await expect(page.locator(".pull-item").filter({ hasText: "Add browser regression coverage" })).toHaveCSS(
    "background-color",
    "rgb(12, 13, 16)",
  );
});

// The root canvas shows wherever the body has not painted yet (resizes,
// view switches, repaints). If index.html's pre-paint color outranks or
// drifts from the theme canvas, those moments flash a second shade.
test("root canvas matches the body background in every theme", async ({ page }) => {
  const backgrounds = () =>
    page.evaluate(() => ({
      root: getComputedStyle(document.documentElement).backgroundColor,
      body: getComputedStyle(document.body).backgroundColor,
    }));
  const themes = [
    { label: "light", colorScheme: "light", stored: {} },
    { label: "dark", colorScheme: "dark", stored: {} },
    { label: "high-contrast dark", colorScheme: "dark", stored: { "kenn-forge-theme-high-contrast": "true" } },
    { label: "e-reader", colorScheme: "dark", stored: { "kenn-forge-theme-name": "e-reader" } },
  ] as const;

  for (const theme of themes) {
    await page.emulateMedia({ colorScheme: theme.colorScheme });
    await page.goto("/");
    await page.evaluate((stored) => {
      localStorage.clear();
      for (const [key, value] of Object.entries(stored)) localStorage.setItem(key, value);
    }, theme.stored);
    await page.reload();
    await expect(page.getByTitle("Toggle theme")).toBeVisible();

    const { root, body } = await backgrounds();
    expect(body, theme.label).not.toBe("rgba(0, 0, 0, 0)");
    expect(root, theme.label).toBe(body);
  }

  await page.emulateMedia({ colorScheme: "light" });
  await page.evaluate(() => localStorage.clear());
  await page.reload();
  await page.getByTitle("Toggle theme").click();
  await expect(page.locator("html")).toHaveClass(/dark/);
  const toggled = await backgrounds();
  expect(toggled.root).toBe(toggled.body);
});

test("loads bundled Inter and MesloLGS NF fonts across themes", async ({ page }) => {
  await page.goto("/pulls");
  await expect(page.getByText("Add browser regression coverage")).toBeVisible();

  const fontState = await page.evaluate(async () => {
    await document.fonts.ready;
    const bodyFont = getComputedStyle(document.body).fontFamily;
    const monoToken = getComputedStyle(document.documentElement).getPropertyValue("--font-mono").trim();
    const loadedFamilies = [...document.fonts]
      .filter((face) => face.status === "loaded")
      .map((face) => face.family.replace(/^["']|["']$/g, ""));
    return {
      theme: document.documentElement.dataset.kitTheme ?? "",
      bodyFont,
      monoToken,
      loadedFamilies: [...new Set(loadedFamilies)],
    };
  });

  expect(fontState.theme).toBe("quiet");
  expect(fontState.bodyFont).toMatch(/^"?Inter"?\b/);
  expect(fontState.monoToken).toMatch(/^"?MesloLGS NF"?\b/);
  expect(fontState.loadedFamilies).toContain("Inter");
  expect(fontState.loadedFamilies).toContain("MesloLGS NF");
});

test("holds first paint until bundled fonts decode", async ({ page }) => {
  const startTime = new Date("2026-11-20T12:00:00Z");
  await page.clock.install({ time: startTime });
  await page.clock.pauseAt(startTime);
  await page.addInitScript(() => {
    const pending: string[] = [];
    let release!: () => void;
    const gate = new Promise<void>((resolve) => {
      release = resolve;
    });
    const originalLoad = Object.getOwnPropertyDescriptor(FontFace.prototype, "load")?.value as FontFace["load"];
    FontFace.prototype.load = function (this: FontFace) {
      const family = this.family.replace(/^["']|["']$/g, "");
      if (family === "Inter" || family === "MesloLGS NF") {
        pending.push(family);
        return gate.then(() => originalLoad.call(this));
      }
      return originalLoad.call(this);
    };
    Object.assign(window, {
      __pendingFontLoads: pending,
      __releaseFontLoads: release,
    });
  });

  await page.goto("/pulls", { waitUntil: "domcontentloaded" });

  await expect
    .poll(async () =>
      page.evaluate(() => [...new Set((window as unknown as { __pendingFontLoads: string[] }).__pendingFontLoads)]),
    )
    .toEqual(expect.arrayContaining(["Inter", "MesloLGS NF"]));
  // Advance part of the hold window while staying short of the 3000ms fallback
  // timer; the page must remain hidden until both bundled fonts finish loading.
  await page.clock.runFor(1_000);
  expect(await page.evaluate(() => getComputedStyle(document.documentElement).opacity)).toBe("0");

  await page.evaluate(() => {
    (window as unknown as { __releaseFontLoads: () => void }).__releaseFontLoads();
  });

  // Virtual time stays paused at 1000ms (< 3000ms), so revealing here proves
  // font decoding, not the fallback timer, made the page visible.
  await expect.poll(async () => page.evaluate(() => getComputedStyle(document.documentElement).opacity)).toBe("1");
  expect(await page.evaluate(() => Date.now())).toBe(startTime.getTime() + 1_000);
  const loadedFamilies = await page.evaluate(async () => {
    await document.fonts.ready;
    return [
      ...new Set(
        [...document.fonts]
          .filter((face) => face.status === "loaded")
          .map((face) => face.family.replace(/^["']|["']$/g, "")),
      ),
    ];
  });
  expect(loadedFamilies).toEqual(expect.arrayContaining(["Inter", "MesloLGS NF"]));

  await page.clock.resume();
  await expect(page.getByText("Add browser regression coverage")).toBeVisible();
});
