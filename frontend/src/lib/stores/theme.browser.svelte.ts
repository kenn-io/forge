import { afterEach, beforeEach, describe, expect, it } from "vite-plus/test";
import { Chip, CopyCommand, setHighContrast, type KitHostTheme } from "@kenn-io/kit-ui";
import { createRawSnippet } from "svelte";
import { cleanup, render } from "vitest-browser-svelte";
import "../../app.css";
import { cleanupTheme, initTheme, setAppearanceMode } from "./theme.svelte.js";

type HostChoiceValue = string | KitHostTheme | null;

function installHostChoice(initial: HostChoiceValue): (next: HostChoiceValue) => void {
  let listener: ((value: HostChoiceValue) => void) | null = null;
  (globalThis as { __KIT_UI_HOST_THEME_CHOICE__?: unknown }).__KIT_UI_HOST_THEME_CHOICE__ = {
    subscribe(run: (value: HostChoiceValue) => void) {
      listener = run;
      run(initial);
      return () => {
        listener = null;
      };
    },
  };
  return (next: HostChoiceValue) => {
    listener?.(next);
  };
}

const chipLabel = createRawSnippet(() => ({ render: () => "<span>Roborev</span>" }));

function token(name: string): string {
  return getComputedStyle(document.documentElement).getPropertyValue(name).trim();
}

function bodyToken(name: string): string {
  return getComputedStyle(document.body).getPropertyValue(name).trim();
}

describe("theme cascade layers (browser)", () => {
  beforeEach(() => {
    localStorage.setItem("kenn-forge-theme", "light");
    initTheme();
  });

  afterEach(() => {
    cleanup();
    setHighContrast(false);
    cleanupTheme();
    delete (globalThis as { __KIT_UI_HOST_THEME__?: string }).__KIT_UI_HOST_THEME__;
    delete (globalThis as { __KIT_UI_HOST_THEME_CHOICE__?: unknown }).__KIT_UI_HOST_THEME_CHOICE__;
    // kit-ui-check-ignore: test harness resets root theme classes between cases
    document.documentElement.classList.remove("dark", "high-contrast", "kit-type-touch");
    document.documentElement.removeAttribute("data-kit-theme");
    document.documentElement.removeAttribute("data-host-theme");
    localStorage.removeItem("kenn-forge-theme");
    localStorage.removeItem("kenn-forge-theme-name");
    localStorage.removeItem("kenn-forge-theme-high-contrast");
  });

  it("keeps light-only app tokens out of dark mode and applies dark tokens cleanly", () => {
    expect(token("--bg-primary")).toBe("#e8e8e4");
    expect(token("--bg-surface")).toBe("#f7f7f4");
    expect(token("--terminal-bg")).toBe("#f7f7f4");

    setAppearanceMode("dark");
    expect(document.documentElement.classList.contains("dark")).toBe(true);
    expect(token("--bg-primary")).toBe("#0c0d10");
    expect(token("--bg-surface")).toBe("#0c0d10");
    expect(token("--terminal-bg")).toBe("#08090c");
    expect(token("--diff-stale-text")).toBe("#f5b547");
    expect(token("--bg-table-header")).toBe("#181a20");
    expect(token("--bg-card-raised")).toBe("#181a20");
    expect(token("--selected-list-bg")).toBe("#1d1f28");
    expect(token("--bg-sidebar")).toBe("#0c0d10");
    expect(token("--shadow-sidebar")).toBe("none");
    expect(token("--selected-nav-ring")).toBe("1px");
  });

  it("preserves kit-ui high-contrast overrides over standalone quiet in light and dark", () => {
    setHighContrast(true);
    expect(token("--text-primary")).toBe("#000000");
    expect(token("--accent-blue")).toBe("#0a47c2");

    setAppearanceMode("dark");
    expect(token("--bg-primary")).toBe("#0c0d10");
    expect(token("--bg-surface")).toBe("#0c0d10");
    expect(token("--bg-inset")).toBe("#14151a");
    expect(token("--terminal-bg")).toBe("#08090c");
    expect(token("--text-primary")).toBe("#ffffff");
    expect(token("--border-default")).toBe("#8a8f9e");
    expect(token("--border-muted")).toBe("#6e7282");
    expect(token("--accent-blue")).toBe("#8ab8ff");
  });

  it("applies Forge's denser phone font scale on kit-type-touch over kit.tokens", () => {
    expect(token("--font-size-md")).toBe("0.8125rem");
    document.documentElement.classList.add("kit-type-touch");
    expect(token("--font-size-md")).toBe("0.9375rem");
    expect(token("--font-size-xl")).toBe("1.0625rem");
  });

  it("lets a KitHostTheme in kit.host override kit.tokens and kit.app while high contrast still wins", () => {
    const publish = installHostChoice({
      name: "harbor",
      tokens: {
        light: {
          "--bg-primary": "#e9eef2",
          "--bg-surface": "#f5f8fa",
          "--text-primary": "#102030",
          "--accent-blue": "#1248a0",
          "--terminal-bg": "#f0f4f8",
          "--font-size-md": "0.875rem",
        },
        dark: {
          "--bg-primary": "#1a2128",
          "--bg-surface": "#222b34",
          "--text-primary": "#eef1f4",
          "--accent-blue": "#72b6ff",
          "--terminal-bg": "#151b22",
          "--font-size-md": "0.875rem",
        },
      },
    });
    initTheme();

    expect(document.documentElement.dataset["kitTheme"]).toBe("harbor");
    expect(document.documentElement.hasAttribute("data-host-theme")).toBe(true);
    expect(token("--bg-primary")).toBe("#e9eef2");
    expect(token("--bg-surface")).toBe("#f5f8fa");
    expect(token("--terminal-bg")).toBe("#f0f4f8");
    expect(token("--font-size-md")).toBe("0.875rem");

    // Touch scale in kit.app yields to host font scale in kit.host.
    document.documentElement.classList.add("kit-type-touch");
    expect(token("--font-size-md")).toBe("0.875rem");

    setAppearanceMode("dark");
    expect(token("--bg-primary")).toBe("#1a2128");
    expect(token("--bg-surface")).toBe("#222b34");
    expect(token("--terminal-bg")).toBe("#151b22");
    expect(token("--text-primary")).toBe("#eef1f4");

    // Unlayered high-contrast still beats @layer kit.host.
    setHighContrast(true);
    expect(token("--text-primary")).toBe("#ffffff");
    expect(token("--accent-blue")).toBe("#8ab8ff");
    expect(token("--bg-primary")).toBe("#1a2128");

    // Switching to host quiet uses kit-ui's palette in both modes.
    setHighContrast(false);
    publish("quiet");
    expect(document.documentElement.dataset["kitTheme"]).toBe("quiet");
    expect(bodyToken("--bg-surface")).toBe(token("--bg-primary"));
    expect(token("--bg-inset")).toBe(token("--bg-surface"));
    expect(token("--text-primary")).toBe("#ececee");
    expect(token("--terminal-bg")).toBe("#08090c");
    setAppearanceMode("light");
    expect(token("--bg-primary")).toBe("#f7f8fa");
    expect(token("--bg-surface")).toBe("#ffffff");
  });

  it("applies Forge's relief order to a host kenn theme in dark only", () => {
    const hostTheme: KitHostTheme = {
      name: "kenn",
      tokens: {
        light: { "--bg-surface": "#fafafa", "--bg-inset": "#eeeeee" },
        dark: {
          "--bg-primary": "#0c0d10",
          "--bg-surface": "#14151a",
          "--bg-inset": "#08090b",
          "--text-primary": "#f2f2f4",
          "--accent-blue": "#8ec0c5",
          "--border-default": "#2a2c35",
          "--bg-raised": "#1d1f26",
          "--shadow-sm": "0 1px 2px #000000",
        },
      },
    };
    const publish = installHostChoice(hostTheme);
    initTheme();
    expect(token("--bg-surface")).toBe("#fafafa");
    expect(token("--bg-inset")).toBe("#eeeeee");

    setAppearanceMode("dark");
    expect(bodyToken("--bg-surface")).toBe("#0c0d10");
    expect(token("--bg-inset")).toBe("#14151a");

    publish({
      ...hostTheme,
      tokens: {
        ...hostTheme.tokens,
        dark: {
          ...hostTheme.tokens.dark,
          "--bg-primary": "#202124",
          "--bg-surface": "#303134",
        },
      },
    });
    expect(bodyToken("--bg-surface")).toBe("#202124");
    expect(token("--bg-inset")).toBe("#303134");
    expect(bodyToken("--diff-bg")).toBe("#202124");
  });

  it("keeps Quiet's sentence-case labels under a host token theme unless the host sets them", async () => {
    const hostTheme: KitHostTheme = {
      name: "kenn",
      tokens: {
        light: { "--bg-surface": "#fafafa" },
        dark: { "--bg-surface": "#14151a" },
      },
    };
    const publish = installHostChoice(hostTheme);
    initTheme();
    const { container } = await render(Chip, { props: { size: "sm", children: chipLabel } });
    const chip = container.querySelector<HTMLElement>(".kit-chip");
    expect(chip).not.toBeNull();
    expect(document.documentElement.dataset["kitTheme"]).toBe("kenn");
    expect(getComputedStyle(chip!).textTransform).toBe("none");
    expect(token("--letter-spacing-label")).toBe("normal");

    setAppearanceMode("dark");
    expect(getComputedStyle(chip!).textTransform).toBe("none");

    publish({
      ...hostTheme,
      tokens: {
        light: { ...hostTheme.tokens.light, "--label-transform": "uppercase" },
        dark: { ...hostTheme.tokens.dark, "--label-transform": "uppercase" },
      },
    });
    expect(getComputedStyle(chip!).textTransform).toBe("uppercase");
  });

  it("sets copy commands in Forge's bundled monospace face with or without a theme name", async () => {
    const { container } = await render(CopyCommand, { props: { command: "gh auth login" } });
    const box = container.querySelector<HTMLElement>(".kit-copy-command")!;
    expect(document.documentElement.getAttribute("data-kit-theme")).toBe("quiet");
    expect(getComputedStyle(box).fontFamily).toMatch(/^"MesloLGS NF"/);

    // A host subscription that publishes no theme leaves data-kit-theme unset.
    installHostChoice(null);
    initTheme();
    expect(document.documentElement.hasAttribute("data-kit-theme")).toBe(false);
    expect(document.documentElement.hasAttribute("data-host-theme")).toBe(true);
    expect(getComputedStyle(box).fontFamily).toMatch(/^"MesloLGS NF"/);
  });
});
