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

for (const [label, host, saved, expected, dark, background, lightBackground] of [
  ["host theme", "manila", "quiet", "manila", true, "rgb(33, 30, 26)", null],
  ["host quiet", "quiet", "quiet", "quiet", true, "host-primary", "host-primary"],
  ["e-reader", "manila", "e-reader", "e-reader", false, "rgb(255, 255, 255)", null],
  ["standalone", "", "quiet", "quiet", true, "rgb(12, 13, 16)", "rgb(232, 232, 228)"],
] as const) {
  test(`selects ${label} before the app loads`, async ({ page }) => {
    await page.emulateMedia({ colorScheme: "dark" });
    await page.goto("/");
    await expect(page.getByTitle("Toggle theme")).toBeVisible();
    await page.addInitScript(
      ({ host, saved }) => {
        const key = Object.keys(localStorage).find((item) => item.endsWith("-theme-name"));
        if (!key) throw new Error("Theme name was not saved");
        localStorage.setItem(key, saved);
        (globalThis as { __KIT_UI_HOST_THEME__?: string }).__KIT_UI_HOST_THEME__ = host;
      },
      { host, saved },
    );
    await page.route(/\/assets\/.*\.js(?:\?.*)?$/, (route) => route.abort());
    await page.reload();
    const root = page.locator("html");
    await expect(root).toHaveAttribute("data-kit-theme", expected);
    if (host) await expect(root).toHaveAttribute("data-host-theme", "");
    if (dark) await expect(root).toHaveClass(/dark/);
    else await expect(root).not.toHaveClass(/dark/);
    const expectedBackground = async (value: string) => {
      if (value !== "host-primary") return value;
      return page.evaluate(() => {
        const probe = document.createElement("div");
        probe.style.backgroundColor = "var(--bg-primary)";
        document.body.append(probe);
        const color = getComputedStyle(probe).backgroundColor;
        probe.remove();
        return color;
      });
    };
    await expect(root).toHaveCSS("background-color", await expectedBackground(background));
    if (!host) await expect(root).not.toHaveAttribute("data-host-theme");
    if (lightBackground) {
      await page.emulateMedia({ colorScheme: "light" });
      await page.reload();
      await expect(root).toHaveCSS("background-color", await expectedBackground(lightBackground));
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

for (const [label, hostTheme, expectedSurface, expectedInset, expectedTerminal] of [
  ["standalone quiet", "", "rgb(12, 13, 16)", "rgb(20, 21, 26)", "rgb(8, 9, 12)"],
  ["host quiet", "quiet", "rgb(21, 22, 24)", "rgb(28, 29, 32)", "rgb(8, 9, 12)"],
  ["host kenn", "kenn", "rgb(12, 13, 16)", "rgb(20, 21, 26)", "rgb(20, 21, 26)"],
  ["host slate", "slate", "rgb(29, 34, 43)", "rgb(38, 44, 55)", "rgb(23, 27, 34)"],
  ["host manila", "manila", "rgb(33, 30, 26)", "rgb(42, 39, 34)", "rgb(26, 24, 21)"],
  ["host evergreen", "evergreen", "rgb(21, 28, 24)", "rgb(30, 40, 34)", "rgb(16, 22, 18)"],
] as const) {
  test(`dark relief lifts above the surface in ${label}`, async ({ page }) => {
    await page.emulateMedia({ colorScheme: "dark" });
    if (hostTheme) {
      await page.addInitScript((name) => {
        if (name === "kenn") {
          (globalThis as { __KIT_UI_HOST_THEME_CHOICE__?: unknown }).__KIT_UI_HOST_THEME_CHOICE__ = {
            subscribe(run: (value: unknown) => void) {
              run({
                name: "kenn",
                tokens: {
                  light: { "--bg-primary": "#f7f8fa", "--bg-surface": "#ffffff" },
                  dark: { "--bg-primary": "#0c0d10", "--bg-surface": "#14151a" },
                },
              });
              return () => {};
            },
          };
        } else {
          (globalThis as { __KIT_UI_HOST_THEME__?: string }).__KIT_UI_HOST_THEME__ = name;
        }
      }, hostTheme);
    }
    await page.goto("/pulls/github/acme/widgets/55");
    await expect(page.getByText("Add browser regression coverage").first()).toBeVisible();

    const resolved = await page.evaluate(() => {
      const resolveColor = (token: string): string => {
        const probe = document.createElement("div");
        probe.style.backgroundColor = `var(${token})`;
        document.body.append(probe);
        const value = getComputedStyle(probe).backgroundColor;
        probe.remove();
        return value;
      };
      const luminance = (rgb: string): number => {
        const match = rgb.match(/\d+/g);
        if (!match || match.length < 3) return -1;
        return Number(match[0]) * 0.2126 + Number(match[1]) * 0.7152 + Number(match[2]) * 0.0722;
      };
      const surface = resolveColor("--bg-surface");
      const inset = resolveColor("--bg-inset");
      const terminal = resolveColor("--terminal-bg");
      return {
        surface,
        inset,
        terminal,
        diff: resolveColor("--diff-bg"),
        surfaceLum: luminance(surface),
        insetLum: luminance(inset),
        terminalLum: luminance(terminal),
      };
    });

    expect(resolved.surface).toBe(expectedSurface);
    expect(resolved.inset).toBe(expectedInset);
    expect(resolved.diff).toBe(resolved.surface);
    if (hostTheme === "quiet" || hostTheme === "kenn") {
      await expect(page.locator(".kit-top-bar")).toHaveCSS("background-color", expectedInset);
    }
    expect(resolved.terminal).toBe(expectedTerminal);
    expect(resolved.insetLum).toBeGreaterThan(resolved.surfaceLum);
    if (hostTheme === "kenn") expect(resolved.terminal).toBe(resolved.inset);
    else expect(resolved.terminalLum).toBeLessThan(resolved.surfaceLum);
  });
}

for (const [hostTheme, mode, expected] of [
  ["quiet", "dark", "rgb(28, 29, 32)"],
  ["kenn", "dark", "rgb(20, 21, 26)"],
  ["quiet", "light", "rgb(255, 255, 255)"],
  ["", "dark", "rgb(12, 13, 16)"],
] as const) {
  test(`phone detail header uses the ${hostTheme || "standalone"} ${mode} palette`, async ({ page }) => {
    await page.emulateMedia({ colorScheme: mode });
    await page.addInitScript((name) => {
      (globalThis as { __KENN_FORGE_FORCE_MOBILE_ROUTES__?: boolean }).__KENN_FORGE_FORCE_MOBILE_ROUTES__ = true;
      if (name === "kenn") {
        (globalThis as { __KIT_UI_HOST_THEME_CHOICE__?: unknown }).__KIT_UI_HOST_THEME_CHOICE__ = {
          subscribe(run: (value: unknown) => void) {
            run({
              name: "kenn",
              tokens: {
                light: { "--bg-primary": "#f7f8fa", "--bg-surface": "#ffffff" },
                dark: { "--bg-primary": "#0c0d10", "--bg-surface": "#14151a" },
              },
            });
            return () => {};
          },
        };
      } else if (name) {
        (globalThis as { __KIT_UI_HOST_THEME__?: string }).__KIT_UI_HOST_THEME__ = name;
      }
    }, hostTheme);
    await page.goto("/pulls/github/acme/widgets/42");
    await expect(page.locator(".mobile-detail-header")).toHaveCSS("background-color", expected);
  });
}

for (const [label, hostTheme] of [
  ["standalone dark quiet", ""],
  ["host dark quiet", "quiet"],
] as const) {
  test(`high contrast in ${label} keeps lifted relief and kit-ui high-contrast ink, borders, and accent`, async ({
    page,
  }) => {
    await page.emulateMedia({ colorScheme: "dark" });
    await page.addInitScript((name) => {
      localStorage.setItem("kenn-forge-theme-high-contrast", "true");
      if (name) {
        (globalThis as { __KIT_UI_HOST_THEME__?: string }).__KIT_UI_HOST_THEME__ = name;
      }
    }, hostTheme);
    await page.goto("/pulls/github/acme/widgets/55");
    await expect(page.getByText("Add browser regression coverage").first()).toBeVisible();
    await expect(page.locator("html")).toHaveClass(/high-contrast/);
    await expect(page.locator("html")).toHaveClass(/dark/);

    const resolved = await page.evaluate(() => {
      const resolveColor = (token: string): string => {
        const probe = document.createElement("div");
        probe.style.backgroundColor = `var(${token})`;
        document.body.append(probe);
        const value = getComputedStyle(probe).backgroundColor;
        probe.remove();
        return value;
      };
      const luminance = (rgb: string): number => {
        const match = rgb.match(/\d+/g);
        if (!match || match.length < 3) return -1;
        return Number(match[0]) * 0.2126 + Number(match[1]) * 0.7152 + Number(match[2]) * 0.0722;
      };
      const panelEl = document.querySelector<HTMLElement>(".pull-item");
      const headerEl = document.querySelector<HTMLElement>(".tabbed-panel-tabs");
      const panelBg = panelEl ? getComputedStyle(panelEl).backgroundColor : "";
      const headerBg = headerEl ? getComputedStyle(headerEl).backgroundColor : "";
      const surface = resolveColor("--bg-surface");
      const inset = resolveColor("--bg-inset");
      const terminal = resolveColor("--terminal-bg");
      return {
        panelBg,
        headerBg,
        panelLum: luminance(panelBg),
        headerLum: luminance(headerBg),
        surface,
        inset,
        terminal,
        surfaceLum: luminance(surface),
        insetLum: luminance(inset),
        terminalLum: luminance(terminal),
        textPrimary: resolveColor("--text-primary"),
        textSecondary: resolveColor("--text-secondary"),
        textMuted: resolveColor("--text-muted"),
        borderDefault: resolveColor("--border-default"),
        borderMuted: resolveColor("--border-muted"),
        accentBlue: resolveColor("--accent-blue"),
      };
    });

    expect(resolved.panelBg).toBe(resolved.surface);
    expect(resolved.headerBg).toBe(resolved.inset);
    if (!hostTheme) {
      expect(resolved.surface).toBe("rgb(12, 13, 16)");
      expect(resolved.inset).toBe("rgb(20, 21, 26)");
    }
    expect(resolved.headerLum).toBeGreaterThan(resolved.panelLum);
    expect(resolved.terminal).toBe("rgb(8, 9, 12)");
    expect(resolved.insetLum).toBeGreaterThan(resolved.surfaceLum);
    expect(resolved.terminalLum).toBeLessThan(resolved.surfaceLum);
    expect(resolved.textPrimary).toBe("rgb(255, 255, 255)");
    expect(resolved.textSecondary).toBe("rgb(212, 216, 224)");
    expect(resolved.textMuted).toBe("rgb(184, 189, 201)");
    expect(resolved.borderDefault).toBe("rgb(138, 143, 158)");
    expect(resolved.borderMuted).toBe("rgb(110, 114, 130)");
    expect(resolved.accentBlue).toBe("rgb(138, 184, 255)");
  });
}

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
