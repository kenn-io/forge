// Browser-tier analog of StatusBar.budget.test.ts. The budget bars and popover
// are exercised through the real app shell with rate-limit data mocked at the
// fetch boundary. A real Chromium page provides
// matchMedia/ResizeObserver/IntersectionObserver/canvas natively, so the jsdom
// installAppDomGlobals() shim is gone; the browser harness stubs only
// EventSource.
//
// Color expectations are asserted on the inline style values the components set
// (`var(--budget-red)`), not on computed rgb pixels: element.style.background
// reads the raw inline attribute the component wrote, and the token is the
// semantic contract. DOM-shape assertions (.budget-bars/.budget-fill/.budget-
// popover/.host-section/.health-dot/.row-unit/.budget-spent textContent and
// classList) stay as querySelector against the real DOM, since the page locator
// API only exposes getByText/getByRole/getByTitle/getByTestId.

import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";

import {
  emitBrowserEventSource,
  mountBrowserApp,
  pressKey,
  resetKeyboardModuleState,
  type MountedBrowserApp,
} from "../../../test/browserAppHarness.js";
import { jsonResponse, type MockRouteOverride } from "../../../test/mockApiFetch.js";

function rateLimits(
  providerPools: Record<string, unknown>,
  localCeilings: Record<string, unknown> = {},
): MockRouteOverride {
  return (req) => {
    if (req.method !== "GET" || req.url.pathname !== "/api/v1/rate-limits") return null;
    const normalizedPools = Object.fromEntries(
      Object.entries(providerPools).map(([key, value]) => [
        key,
        { ...(value as Record<string, unknown>), platform_host: key },
      ]),
    );
    return jsonResponse({ provider_pools: normalizedPools, local_ceilings: localCeilings });
  };
}

function syncStatus(status: Record<string, unknown>): MockRouteOverride {
  return (req) => {
    if (req.method !== "GET" || req.url.pathname !== "/api/v1/sync/status") return null;
    return jsonResponse(status);
  };
}

function credentialAwareRateLimits(
  localCeilings: Record<string, unknown> = {
    "github.com": {
      provider: "github",
      platform_host: "github.com",
      rate_principal: "host",
      principal_label: "Host credential",
      limit: 50000,
      spent: 42,
      remaining: 49958,
    },
  },
): MockRouteOverride {
  return (req) => {
    if (req.method !== "GET" || req.url.pathname !== "/api/v1/rate-limits") return null;
    const reset = new Date(Date.now() + 30 * 60_000).toISOString();
    return jsonResponse({
      provider_pools: {
        "github:github.com:installation:42": {
          provider: "github",
          platform_host: "github.com",
          rate_principal: "installation:42",
          principal_label: "GitHub App installation 42",
          reserve_buffer: 200,
          sync_throttle_factor: 1,
          sync_paused: false,
          rest: { remaining: 14900, limit: 15000, reset_at: reset, known: true, requests: 100 },
          graphql: { remaining: 9900, limit: 10000, reset_at: reset, known: true, requests: 25 },
        },
        "github:github.com:user:7": {
          provider: "github",
          platform_host: "github.com",
          rate_principal: "user:7",
          principal_label: "GitHub user maintainer",
          reserve_buffer: 200,
          sync_throttle_factor: 1,
          sync_paused: false,
          rest: { remaining: 4900, limit: 5000, reset_at: reset, known: true, requests: 10 },
          graphql: { remaining: -1, limit: -1, reset_at: "", known: false, requests: 0 },
        },
      },
      local_ceilings: localCeilings,
    });
  };
}

const unknownResource = {
  remaining: -1,
  limit: -1,
  reset_at: "",
  known: false,
  requests: 0,
};

function providerHost(rest: Record<string, unknown>, graphql: Record<string, unknown> = unknownResource) {
  return {
    provider: "github",
    platform_host: "github.com",
    rate_principal: "host",
    principal_label: "Host credential",
    reserve_buffer: 200,
    sync_throttle_factor: 1,
    sync_paused: false,
    rest,
    graphql,
  };
}

const knownHost = providerHost(
  {
    remaining: 4500,
    limit: 5000,
    reset_at: new Date(Date.now() + 30 * 60_000).toISOString(),
    known: true,
    requests: 100,
  },
  {
    remaining: 4900,
    limit: 5000,
    reset_at: new Date(Date.now() + 25 * 60_000).toISOString(),
    known: true,
    requests: 25,
  },
);

const unknownHost = providerHost(unknownResource);

const pausedHost = providerHost(
  {
    remaining: 50,
    limit: 5000,
    reset_at: new Date(Date.now() + 10 * 60_000).toISOString(),
    known: true,
    requests: 500,
  },
  {
    remaining: 100,
    limit: 5000,
    reset_at: new Date(Date.now() + 10 * 60_000).toISOString(),
    known: true,
    requests: 100,
  },
);

// Real Chromium drives the genuine async render/network chain, which is slower
// than jsdom's synchronous fixtures, so each poll gets a generous window. The
// outer testTimeout still caps the whole case.
const WAIT = 10_000;

let mounted: MountedBrowserApp | null = null;

async function mountStatusBar(overrides: MockRouteOverride[] = []): Promise<HTMLElement> {
  mounted = await mountBrowserApp("/pulls", { overrides });
  await vi.waitFor(() => expect(document.querySelector(".budget-bars")).not.toBeNull(), WAIT);
  return document.querySelector<HTMLElement>(".budget-bars")!;
}

async function openPopover(bars: HTMLElement): Promise<HTMLElement> {
  await page.elementLocator(bars).click();
  await vi.waitFor(() => expect(document.querySelector(".budget-popover")).not.toBeNull(), WAIT);
  return document.querySelector<HTMLElement>(".budget-popover")!;
}

function healthDot(popover: HTMLElement, hostname: string): HTMLElement {
  const section = Array.from(popover.querySelectorAll<HTMLElement>(".host-section")).find((s) =>
    s.textContent?.includes(hostname),
  );
  expect(section).toBeTruthy();
  const dot = section!.querySelector<HTMLElement>(".health-dot");
  expect(dot).toBeTruthy();
  return dot!;
}

describe("budget display", () => {
  vi.setConfig({ testTimeout: 30_000 });

  beforeEach(async () => {
    // The status bar lives in the desktop app shell; size the real Chromium
    // viewport to a desktop width so the standard layout (and the budget area
    // in the status bar right section) renders deterministically.
    await page.viewport(1280, 900);
  });

  afterEach(async () => {
    mounted?.unmount();
    mounted = null;
    localStorage.clear();
    await resetKeyboardModuleState();
  });

  it("status bar shows budget bars with known data", async () => {
    const bars = await mountStatusBar();
    expect(bars.textContent).toContain("REST");
    expect(bars.textContent).toContain("GQL");
  });

  it("shows credential-specific provider quota separately from the local sync ceiling", async () => {
    const bars = await mountStatusBar([credentialAwareRateLimits()]);
    const popover = await openPopover(bars);
    expect(popover.textContent).toContain("Provider quota");
    expect(popover.textContent).toContain("GitHub App installation 42");
    expect(popover.textContent).toContain("@maintainer");
    expect(popover.textContent).toContain("App sync limit");
    expect(popover.textContent).toContain("42 / 50k requests");
    expect(popover.textContent).not.toContain("Eager refresh");
    expect(popover.textContent).not.toContain("budgeted req/hr");
    expect(popover.querySelector(".ceiling-identity")).toBeNull();
  });

  it("labels each app sync limit when multiple credentials have local ceilings", async () => {
    const reset = new Date(Date.now() + 30 * 60_000).toISOString();
    const bars = await mountStatusBar([
      credentialAwareRateLimits({
        "github:github.com:installation:42": {
          provider: "github",
          platform_host: "github.com",
          rate_principal: "installation:42",
          principal_label: "GitHub App installation 42",
          limit: 1500,
          background_limit: 1200,
          spent: 400,
          remaining: 1100,
          reset_at: reset,
        },
        "github:github.com:user:7": {
          provider: "github",
          platform_host: "github.com",
          rate_principal: "user:7",
          principal_label: "GitHub user maintainer",
          limit: 500,
          background_limit: 400,
          spent: 400,
          remaining: 100,
          reset_at: reset,
        },
      }),
    ]);

    const popover = await openPopover(bars);
    const identities = Array.from(popover.querySelectorAll<HTMLElement>(".ceiling-identity")).map((identity) =>
      identity.textContent?.replace(/\s+/g, " ").trim(),
    );
    expect(identities).toEqual(["github.com: GitHub App installation 42", "github.com: @maintainer"]);
    expect(popover.scrollWidth).toBeLessThanOrEqual(popover.clientWidth);
  });

  it("keeps provider quota and app sync limit rows in the same stable order across live updates", async () => {
    const reset = new Date(Date.now() + 30 * 60_000).toISOString();
    let requestCount = 0;

    const appPool = {
      provider: "github",
      platform_host: "github.com",
      rate_principal: "installation:42",
      principal_label: "GitHub App installation 42",
      reserve_buffer: 200,
      sync_throttle_factor: 1,
      sync_paused: false,
      rest: { remaining: 14900, limit: 15000, reset_at: reset, known: true, requests: 100 },
      graphql: { remaining: 9900, limit: 10000, reset_at: reset, known: true, requests: 25 },
    };
    const userPool = {
      provider: "github",
      platform_host: "github.com",
      rate_principal: "user:7",
      principal_label: "GitHub user maintainer",
      reserve_buffer: 200,
      sync_throttle_factor: 1,
      sync_paused: false,
      rest: { remaining: 4900, limit: 5000, reset_at: reset, known: true, requests: 10 },
      graphql: { remaining: 4800, limit: 5000, reset_at: reset, known: true, requests: 5 },
    };
    const makeAppCeiling = (spent: number) => ({
      provider: "github",
      platform_host: "github.com",
      rate_principal: "installation:42",
      principal_label: "GitHub App installation 42",
      limit: 14000,
      background_limit: 12000,
      spent,
      remaining: 14000 - spent,
      reset_at: reset,
    });
    const makeUserCeiling = (spent: number) => ({
      provider: "github",
      platform_host: "github.com",
      rate_principal: "user:7",
      principal_label: "GitHub user maintainer",
      limit: 14000,
      background_limit: 12000,
      spent,
      remaining: 14000 - spent,
      reset_at: reset,
    });

    const flippingRateLimits: MockRouteOverride = (req) => {
      if (req.method !== "GET" || req.url.pathname !== "/api/v1/rate-limits") return null;
      requestCount += 1;
      if (requestCount === 1) {
        // Provider pools arrive installation-first, while local ceilings arrive
        // user-first (mismatched order between sections).
        return jsonResponse({
          provider_pools: {
            "github:github.com:installation:42": appPool,
            "github:github.com:user:7": userPool,
          },
          local_ceilings: {
            "github:github.com:user:7": makeUserCeiling(746),
            "github:github.com:installation:42": makeAppCeiling(3200),
          },
        });
      }
      // Subsequent refresh flips both maps' key order and advances spend.
      return jsonResponse({
        provider_pools: {
          "github:github.com:user:7": userPool,
          "github:github.com:installation:42": appPool,
        },
        local_ceilings: {
          "github:github.com:installation:42": makeAppCeiling(3300),
          "github:github.com:user:7": makeUserCeiling(750),
        },
      });
    };

    const bars = await mountStatusBar([flippingRateLimits]);
    const popover = await openPopover(bars);

    const expectedOrder = ["github.com: GitHub App installation 42", "github.com: @maintainer"];
    const poolIdentities = () =>
      Array.from(popover.querySelectorAll<HTMLElement>(".host-identity")).map((el) =>
        el.textContent?.replace(/\s+/g, " ").trim(),
      );
    const ceilingIdentities = () =>
      Array.from(popover.querySelectorAll<HTMLElement>(".ceiling-identity")).map((el) =>
        el.textContent?.replace(/\s+/g, " ").trim(),
      );

    expect(poolIdentities()).toEqual(expectedOrder);
    expect(ceilingIdentities()).toEqual(expectedOrder);
    expect(
      Array.from(popover.querySelectorAll<HTMLElement>(".budget-spent")).map((el) => el.textContent?.trim()),
    ).toEqual(["3.2k", "746"]);

    emitBrowserEventSource("hub_connection_changed", { connected: true });
    await vi.waitFor(
      () =>
        expect(
          Array.from(popover.querySelectorAll<HTMLElement>(".budget-spent")).map((el) => el.textContent?.trim()),
        ).toEqual(["3.3k", "750"]),
      WAIT,
    );

    expect(poolIdentities()).toEqual(expectedOrder);
    expect(ceilingIdentities()).toEqual(expectedOrder);
  });

  it("distinguishes provider capacity from a paused local background boundary", async () => {
    const reset = new Date(Date.now() + 30 * 60_000).toISOString();
    const bars = await mountStatusBar([
      rateLimits(
        {
          "github.com": {
            provider: "github",
            rate_principal: "user:7",
            principal_label: "GitHub user maintainer",
            reserve_buffer: 200,
            sync_throttle_factor: 1,
            sync_paused: true,
            rest: {
              remaining: 3800,
              limit: 5000,
              reset_at: reset,
              known: true,
              requests: 1200,
            },
            graphql: {
              remaining: 4800,
              limit: 5000,
              reset_at: reset,
              known: true,
              requests: 200,
            },
          },
        },
        {
          "github:github.com:user:7": {
            provider: "github",
            platform_host: "github.com",
            rate_principal: "user:7",
            principal_label: "GitHub user maintainer",
            limit: 3000,
            background_limit: 2700,
            spent: 2800,
            remaining: 200,
            reset_at: reset,
          },
        },
      ),
    ]);

    const popover = await openPopover(bars);
    expect(popover.textContent).not.toContain("sync paused");
    expect(popover.textContent).toContain("background refresh paused");
    expect(popover.textContent?.replace(/\s+/g, " ")).toContain("200 requests left before app sync pauses");
    const pausedNote = popover.querySelector<HTMLElement>(".budget-row--ceiling .row-note");
    expect(pausedNote).not.toBeNull();
    const noteLineHeight = Number.parseFloat(getComputedStyle(pausedNote!).lineHeight);
    expect(pausedNote!.getBoundingClientRect().height).toBeGreaterThan(noteLineHeight * 1.5);
    expect(popover.textContent).not.toMatch(/\b(?:remaining|used|rem)\b/i);
    expect(popover.textContent).not.toContain("GitHub user maintainer");
    const identities = popover.querySelectorAll<HTMLElement>(".host-identity");
    expect(identities).toHaveLength(1);
    expect(identities[0]?.textContent?.replace(/\s+/g, " ").trim()).toBe("github.com: @maintainer");
    const principal = popover.querySelector<HTMLElement>(".principal-label--user");
    expect(principal?.textContent).toBe("@maintainer");
    expect(getComputedStyle(principal!).fontFamily).toBe(
      getComputedStyle(document.documentElement).getPropertyValue("--font-mono").trim(),
    );
    const secondaryTextProbe = document.createElement("span");
    secondaryTextProbe.style.color = "var(--text-secondary)";
    document.body.append(secondaryTextProbe);
    expect(getComputedStyle(principal!).color).toBe(getComputedStyle(secondaryTextProbe).color);
    secondaryTextProbe.remove();
    expect(healthDot(popover, "github.com").style.background).toBe("var(--budget-green)");

    const providerMeters = popover.querySelectorAll<HTMLElement>('.bar-track--provider[role="meter"]');
    expect(providerMeters).toHaveLength(2);
    expect(providerMeters[0]?.getAttribute("aria-label")).toContain("REST capacity remaining");
    expect(providerMeters[0]?.getAttribute("aria-valuenow")).toBe("3800");
    expect(providerMeters[0]?.getAttribute("aria-valuemax")).toBe("5000");
    for (const meter of providerMeters) {
      const fill = meter.querySelector<HTMLElement>(".bar-fill");
      expect(fill).not.toBeNull();
      expect(Math.abs(fill!.getBoundingClientRect().right - meter.getBoundingClientRect().right)).toBeLessThan(1);
    }

    const localMeter = popover.querySelector<HTMLElement>('.bar-track--local[role="meter"]');
    expect(localMeter).not.toBeNull();
    expect(localMeter?.getAttribute("aria-label")).toContain("Local requests used");
    expect(localMeter?.getAttribute("aria-valuenow")).toBe("2800");
    expect(localMeter?.getAttribute("aria-valuemax")).toBe("3000");
    const localFill = localMeter!.querySelector<HTMLElement>(".bar-fill");
    expect(localFill).not.toBeNull();
    expect(Math.abs(localFill!.getBoundingClientRect().left - localMeter!.getBoundingClientRect().left)).toBeLessThan(
      1,
    );
    const threshold = localMeter!.querySelector<HTMLElement>(".background-limit-marker");
    expect(threshold).not.toBeNull();
    const expectedThreshold =
      localMeter!.getBoundingClientRect().left + localMeter!.getBoundingClientRect().width * 0.9;
    expect(Math.abs(threshold!.getBoundingClientRect().left - expectedThreshold)).toBeLessThan(1);

    expect(popover.scrollWidth).toBeLessThanOrEqual(popover.clientWidth);
  });

  it("budget bars keep eager refresh budget out of the compact status", async () => {
    const bars = await mountStatusBar();
    expect(bars.textContent).not.toContain("Refresh");
    expect(bars.textContent).not.toContain("42 / 500");
    expect(bars.querySelector(".budget-count")).toBeNull();
  });

  // The popover dialog exposes provider REST/GraphQL pools and the separate
  // local process ceiling from the same payload.
  it("clicking budget area opens popover with per-host breakdown", async () => {
    const bars = await mountStatusBar();
    const popover = await openPopover(bars);
    const units = Array.from(popover.querySelectorAll(".row-unit")).map((el) => el.textContent?.trim());
    expect(units).toContain("req");
    expect(units).toContain("pts");
    expect(popover.textContent).toContain("Provider quota");
    expect(popover.textContent).toContain("App sync limit");
    expect(popover.textContent).toContain("42 / 50k requests");
    expect(popover.textContent).not.toContain("provider quota above is separate");
    expect(popover.querySelector(".budget-spent")?.textContent).toBe("42");

    expect(popover.querySelector(".budget-row--ceiling .row-note")).toBeNull();
    const ceilingRow = popover.querySelector<HTMLElement>(".budget-row--ceiling");
    expect(ceilingRow).not.toBeNull();
    expect(ceilingRow!.title).toBe("Local guard for background refresh; provider quota above is separate.");

    const ceilingLabel = popover.querySelector<HTMLElement>(".budget-row--ceiling .row-label");
    const ceilingMeter = popover.querySelector<HTMLElement>(".budget-row--ceiling .bar-track");
    const ceilingValue = popover.querySelector<HTMLElement>(".budget-row--ceiling .row-value");
    expect(ceilingLabel).not.toBeNull();
    expect(ceilingMeter).not.toBeNull();
    expect(ceilingValue).not.toBeNull();
    expect(
      Math.abs(ceilingLabel!.getBoundingClientRect().top - ceilingValue!.getBoundingClientRect().top),
    ).toBeLessThan(2);
    const meterRect = ceilingMeter!.getBoundingClientRect();
    const valueRect = ceilingValue!.getBoundingClientRect();
    expect(Math.abs(meterRect.top + meterRect.height / 2 - (valueRect.top + valueRect.height / 2))).toBeLessThan(1);

    // The bar runs with overflow="visible" so the popover's absolute
    // bottom-anchored panel can open fully above the 24px bar rather than
    // being cut to the section's height.
    const popoverRect = popover.getBoundingClientRect();
    const barRect = document.querySelector(".kit-status-bar")!.getBoundingClientRect();
    expect(popoverRect.height).toBeGreaterThan(100);
    // Subpixel tolerance: with the real app.css tokens loaded the inline
    // wrapper's box can sit a fraction of a px off the bar edge; the
    // invariant is that the panel opens above the bar, not into it.
    expect(popoverRect.bottom).toBeLessThanOrEqual(barRect.top + 1);
  });

  it("marks a local ceiling that has been fully spent", async () => {
    const bars = await mountStatusBar([
      rateLimits(
        { "github.com": knownHost },
        {
          "github.com": {
            provider: "github",
            platform_host: "github.com",
            limit: 500,
            background_limit: 450,
            spent: 500,
            remaining: 0,
          },
        },
      ),
    ]);

    expect(bars.textContent).not.toContain("Refresh");
    expect(bars.textContent).not.toContain("500 / 500");
    expect(bars.querySelector(".budget-count")).toBeNull();

    const popover = await openPopover(bars);
    const spent = popover.querySelector<HTMLElement>(".budget-spent");
    expect(spent?.textContent).toBe("500");
    expect(spent?.style.color).toBe("var(--budget-red)");
    expect(popover.textContent).toContain("App sync limit");
    expect(popover.textContent).toContain("app sync paused");
    expect(popover.textContent).toContain("request limit reached");
    expect(popover.textContent).not.toContain("background refresh paused");
  });

  it("identifies a local ceiling failure while provider quota remains healthy", async () => {
    const failedAt = new Date(Date.now() - 5 * 60_000).toISOString();
    const failedResetAt = new Date(Date.now() + 30 * 60_000).toISOString();
    const unrelatedResetAt = new Date(Date.now() + 5 * 60_000).toISOString();
    await mountStatusBar([
      rateLimits(
        { "github.com": knownHost },
        {
          "github:github.com:user:7": {
            provider: "github",
            platform_host: "github.com",
            rate_principal: "user:7",
            principal_label: "GitHub user maintainer",
            limit: 500,
            spent: 450,
            remaining: 50,
            reset_at: failedResetAt,
          },
          "gitlab:gitlab.example.com": {
            provider: "gitlab",
            platform_host: "gitlab.example.com",
            rate_principal: "host",
            principal_label: "Unrelated host credential",
            limit: 900,
            spent: 900,
            remaining: 0,
            reset_at: unrelatedResetAt,
          },
        },
      ),
      syncStatus({
        running: false,
        last_run_at: failedAt,
        last_error: "list open PRs: local sync emergency ceiling exhausted",
        last_error_code: "localSyncCeilingExhausted",
        last_error_ceiling_key: "github:github.com:user:7",
        last_error_ceiling_reset_at: failedResetAt,
      }),
    ]);

    const failure = document.querySelector<HTMLElement>(".status-item--local-ceiling");
    expect(failure).not.toBeNull();
    expect(failure?.textContent).toContain("local sync ceiling reached");
    expect(failure?.textContent).toContain("450 / 500");
    expect(failure?.textContent).not.toContain("900 / 900");
    expect(failure?.title).toContain("resets in 30m");
    expect(failure?.title).not.toContain("resets in 5m");

    const restFill = document.querySelector<HTMLElement>(".budget-fill");
    expect(restFill?.style.background).toBe("var(--budget-green)");
  });

  it("does not pair a long-running prior-window failure with the next live ceiling", async () => {
    const failedResetAt = new Date(Date.now() - 5 * 60_000).toISOString();
    const completedAt = new Date(Date.now()).toISOString();
    const liveResetAt = new Date(Date.now() + 55 * 60_000).toISOString();
    await mountStatusBar([
      rateLimits(
        { "github.com": knownHost },
        {
          "github:github.com:user:7": {
            provider: "github",
            platform_host: "github.com",
            rate_principal: "user:7",
            principal_label: "GitHub user maintainer",
            limit: 500,
            spent: 0,
            remaining: 500,
            reset_at: liveResetAt,
          },
        },
      ),
      syncStatus({
        running: false,
        last_run_at: completedAt,
        last_error: "list open PRs: local sync emergency ceiling exhausted",
        last_error_code: "localSyncCeilingExhausted",
        last_error_ceiling_key: "github:github.com:user:7",
        last_error_ceiling_reset_at: failedResetAt,
      }),
    ]);

    const failure = document.querySelector<HTMLElement>(".status-item--local-ceiling");
    expect(failure).not.toBeNull();
    expect(failure?.textContent).toBe("local sync ceiling reached");
    expect(failure?.textContent).not.toContain("0 / 500");
    expect(failure?.title).not.toContain("resets in");
  });

  it("keeps the popover on screen when the meters wrap on a phone", async () => {
    await page.viewport(320, 700);
    mounted = await mountBrowserApp("/repos", {
      overrides: [
        rateLimits({ "github.com": knownHost }),
        syncStatus({ running: false, last_run_at: new Date().toISOString(), last_error: "" }),
        (req) =>
          req.method === "GET" && req.url.pathname === "/api/v1/version" ? jsonResponse({ version: "v1.2.3" }) : null,
      ],
    });
    await vi.waitFor(() => expect(document.querySelector(".budget-bars")).not.toBeNull(), WAIT);
    const bars = document.querySelector<HTMLElement>(".budget-bars")!;
    const bar = document.querySelector(".kit-status-bar")!;
    await vi.waitFor(() => expect(bar.textContent).toContain("v1.2.3"), WAIT);
    expect(bars.getBoundingClientRect().left).toBeLessThan(160);

    const popover = await openPopover(bars);
    const rect = popover.getBoundingClientRect();
    expect(rect.left).toBeGreaterThanOrEqual(0);
    expect(rect.right).toBeLessThanOrEqual(320);
    expect(rect.bottom).toBeLessThanOrEqual(bar.getBoundingClientRect().top);
  });

  it("popover dismisses on Escape and restores focus to the trigger", async () => {
    const bars = await mountStatusBar();
    await openPopover(bars);

    pressKey("Escape", {}, document);
    await vi.waitFor(() => expect(document.querySelector(".budget-popover")).toBeNull(), WAIT);
    expect(document.activeElement).toBe(bars);
  });

  it("popover dismisses on press outside", async () => {
    const bars = await mountStatusBar();
    await openPopover(bars);

    // kit's dismissable helper listens for mousedown outside the wrapper;
    // the opening interaction happened before mount, so no settling delay
    // is needed.
    await page.elementLocator(document.querySelector<HTMLElement>(".app-main")!).click();
    await vi.waitFor(() => expect(document.querySelector(".budget-popover")).toBeNull(), WAIT);
  });

  // Merges the Enter/Space keyboard cases from both original suites: a native
  // <button> trigger is activated by Enter/Space through the browser's native
  // button activation, so the conversion asserts the platform guarantee
  // directly — the trigger is a real <button>, whose activation (click) opens
  // the popover and Escape closes it.
  it("popover trigger is a native button so Enter/Space activate it", async () => {
    const bars = await mountStatusBar();
    expect(bars.tagName).toBe("BUTTON");
    expect(bars.getAttribute("aria-haspopup")).toBe("dialog");
    expect(bars.getAttribute("aria-expanded")).toBe("false");

    bars.focus();
    expect(document.activeElement).toBe(bars);
    await page.elementLocator(bars).click();
    await vi.waitFor(() => expect(document.querySelector(".budget-popover")).not.toBeNull(), WAIT);
    expect(bars.getAttribute("aria-expanded")).toBe("true");

    pressKey("Escape", {}, document);
    await vi.waitFor(() => expect(document.querySelector(".budget-popover")).toBeNull(), WAIT);
  });

  it("mixed known/unknown hosts show worst-case from known only", async () => {
    const bars = await mountStatusBar([
      rateLimits({
        "github.com": knownHost,
        "ghe.corp.example.com": unknownHost,
      }),
    ]);

    // Should show REST/GQL labels (not --) because github.com is known
    expect(bars.textContent).toContain("REST");
    expect(bars.textContent).toContain("GQL");

    // REST bar fill should reflect github.com's known ratio
    expect(bars.querySelector(".budget-fill")).not.toBeNull();

    // Popover should show both hosts
    const popover = await openPopover(bars);
    expect(popover.textContent).toContain("github.com");
    expect(popover.textContent).toContain("ghe.corp.example.com");
    // Known host shows compact ratio + abbreviated unit
    expect(popover.textContent).toMatch(/4\.5k\s*\/\s*5k\s+req\b/);
    expect(popover.textContent).toContain("quota unavailable");

    // Unknown host's health dot must be tagged unknown so it renders
    // with the muted color token instead of a budget color.
    expect(healthDot(popover, "github.com").classList.contains("health-dot--unknown")).toBe(false);
    expect(healthDot(popover, "ghe.corp.example.com").classList.contains("health-dot--unknown")).toBe(true);
  });

  it("budget bars show unknown state when host not known", async () => {
    const bars = await mountStatusBar([rateLimits({ "github.com": unknownHost })]);

    // Unknown state: labels show -- instead of REST/GQL
    expect(bars.textContent).toContain("--");
    expect(bars.textContent).not.toContain("REST");
    expect(bars.textContent).not.toContain("GQL");
    // No budget count when budget disabled
    expect(bars.textContent).not.toContain("req/hr");
  });

  it("paused host shows red bars and sync paused indicator", async () => {
    const bars = await mountStatusBar([rateLimits({ "github.com": pausedHost })]);

    expect(bars.textContent).toContain("REST");
    // Bar fill should use the budget-red token when paused
    const restFill = bars.querySelector<HTMLElement>(".budget-fill");
    expect(restFill).not.toBeNull();
    expect(restFill!.style.background).toBe("var(--budget-red)");

    // Open popover — should identify the actual provider reserve.
    const popover = await openPopover(bars);
    expect(popover.textContent).toContain("provider reserve reached");
  });

  it("paused multi-host shows red health dot in popover", async () => {
    const freshSecondHost = providerHost({
      remaining: 4900,
      limit: 5000,
      reset_at: new Date(Date.now() + 50 * 60_000).toISOString(),
      known: true,
      requests: 10,
    });
    const bars = await mountStatusBar([
      rateLimits({
        "github.com": pausedHost,
        "ghe.example.com": freshSecondHost,
      }),
    ]);

    const popover = await openPopover(bars);
    // Paused host (github.com) health dot should be the red token
    expect(healthDot(popover, "github.com").style.background).toBe("var(--budget-red)");
  });

  it("GQL known but REST unknown still hides eager refresh budget from compact status", async () => {
    const bars = await mountStatusBar([
      rateLimits({
        "github.com": providerHost(unknownResource, {
          remaining: 4800,
          limit: 5000,
          reset_at: new Date(Date.now() + 30 * 60_000).toISOString(),
          known: true,
          requests: 10,
        }),
      }),
    ]);

    // GQL bar should show (known), REST should show -- placeholder
    expect(bars.textContent).toContain("GQL");
    expect(bars.textContent).not.toContain("REST");
    expect(bars.textContent).toContain("--");
    // The compact status remains provider-only.
    expect(bars.textContent).not.toContain("Refresh");
    expect(bars.textContent).not.toContain("10 / 500");
    expect(bars.querySelector(".budget-count")).toBeNull();

    const popover = await openPopover(bars);
    expect(popover.textContent).toContain("Provider quota");
    expect(popover.textContent).not.toContain("App sync limit");
  });

  it("stale host excluded from compact bars, fresh host drives ratio", async () => {
    const staleHost = providerHost({ ...unknownResource, limit: 5000, known: true });
    const bars = await mountStatusBar([
      rateLimits({
        "github.com": knownHost,
        "ghe.example.com": staleHost,
      }),
    ]);

    // Compact bars should show REST/GQL from the fresh host (github.com)
    expect(bars.textContent).toContain("REST");
    expect(bars.textContent).toContain("GQL");
    // Bar fill should be present (driven by fresh host, not stale)
    const restFill = bars.querySelector<HTMLElement>(".budget-fill");
    expect(restFill).not.toBeNull();
    expect(restFill?.style.background).toBe("var(--budget-green)");

    // Popover: stale host health dot should be muted
    const popover = await openPopover(bars);
    expect(healthDot(popover, "ghe.example.com").classList.contains("health-dot--unknown")).toBe(true);
  });
});
