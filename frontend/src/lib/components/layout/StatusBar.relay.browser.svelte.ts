import { afterEach, expect, it } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import {
  mountBrowserApp,
  emitBrowserEventSource,
  pressKey,
  resetKeyboardModuleState,
  type MountedBrowserApp,
} from "../../../test/browserAppHarness.js";
import { jsonResponse } from "../../../test/mockApiFetch.js";

let mounted: MountedBrowserApp | undefined;

afterEach(async () => {
  mounted?.unmount();
  mounted = undefined;
  localStorage.clear();
  await resetKeyboardModuleState();
});

it("hides relay controls when the relay is off", async () => {
  await page.viewport(1280, 900);
  mounted = await mountBrowserApp("/pulls");
  await expect.element(page.getByRole("button", { name: "Show provider quota details" })).toBeVisible();
  await expect.element(page.getByRole("button", { name: "Show relay activity" })).not.toBeInTheDocument();
});

it("opens recent relay activity and returns focus on Escape", async () => {
  await page.viewport(1280, 900);
  mounted = await mountBrowserApp("/pulls", {
    overrides: [
      (req) =>
        req.url.pathname === "/api/v1/sync/status"
          ? jsonResponse({
              running: false,
              relay: {
                connected: true,
                recent: [
                  {
                    id: 1,
                    repository: "team/project",
                    target: "pull_request_checks",
                    number: 7,
                    received_at: new Date().toISOString(),
                  },
                ],
              },
            })
          : null,
    ],
  });
  const trigger = page.getByRole("button", { name: "Show relay activity" });
  await trigger.click();
  const dialog = page.getByRole("dialog", { name: "Recent relay activity" });
  await expect.element(dialog).toBeVisible();
  await expect.element(dialog.getByText("team/project")).toBeVisible();
  await expect.element(dialog.getByText("PR #7 checks")).toBeVisible();
  const bounds = dialog.element().getBoundingClientRect();
  expect(bounds.bottom).toBeLessThanOrEqual(trigger.element().getBoundingClientRect().top);
  expect(bounds.left).toBeGreaterThanOrEqual(0);
  emitBrowserEventSource("sync_status", {
    running: false,
    relay: {
      connected: true,
      recent: [
        {
          id: 2,
          repository: "team/project",
          target: "issue",
          number: 9,
          received_at: new Date().toISOString(),
        },
      ],
    },
  });
  await expect.element(dialog.getByText("Issue #9")).toBeVisible();
  await pressKey("Escape");
  await expect.element(dialog).not.toBeInTheDocument();
  await expect.element(trigger).toHaveFocus();
});

it("keeps the control visible while disconnected with no recent activity", async () => {
  await page.viewport(1280, 900);
  mounted = await mountBrowserApp("/pulls", {
    overrides: [
      (req) =>
        req.url.pathname === "/api/v1/sync/status"
          ? jsonResponse({
              running: false,
              relay: { connected: false, recent: [] },
            })
          : null,
    ],
  });
  await page.getByRole("button", { name: "Show relay activity" }).click();
  const dialog = page.getByRole("dialog", { name: "Recent relay activity" });
  await expect
    .element(dialog.getByText("Not connected to the relay. Reconnecting; normal syncing continues."))
    .toBeVisible();
  await expect.element(dialog.getByText("No recent activity for your repositories.")).toBeVisible();
  await page.getByRole("button", { name: "Show provider quota details" }).click();
  await expect.element(dialog).not.toBeInTheDocument();
});

it("shows an incompatible relay warning through reconnects until decoding recovers", async () => {
  mounted = await mountBrowserApp("/pulls", {
    overrides: [
      (req) =>
        req.url.pathname === "/api/v1/sync/status"
          ? jsonResponse({ running: false, relay: { connected: false, incompatible: true, recent: [] } })
          : null,
    ],
  });
  const trigger = page.getByRole("button", { name: "Show relay activity" });
  await expect.element(trigger).toMatchTextContent("Relay incompatible");
  await trigger.click();
  const dialog = page.getByRole("dialog", { name: "Recent relay activity" });
  await expect.element(dialog.getByRole("alert")).toMatchTextContent("Forge cannot read the relay's message format");
  emitBrowserEventSource("sync_status", {
    running: false,
    relay: {
      connected: true,
      incompatible: true,
      recent: [
        { id: 1, repository: "team/project", target: "issue", number: 9, received_at: new Date().toISOString() },
      ],
    },
  });
  await expect.element(dialog.getByText("Issue #9")).toBeVisible();
  await expect.element(trigger).toMatchTextContent("Relay incompatible");
  await expect.element(dialog.getByText("Connected. Changes arrive as GitHub reports them.")).not.toBeInTheDocument();
  emitBrowserEventSource("sync_status", {
    running: false,
    relay: { connected: true, recent: [] },
  });
  await expect.element(dialog.getByRole("alert")).not.toBeInTheDocument();
  await expect.element(dialog.getByText("Connected. Changes arrive as GitHub reports them.")).toBeVisible();
});

it("shows per-org relay partitions and partial outage status", async () => {
  await page.viewport(1280, 900);
  mounted = await mountBrowserApp("/pulls", {
    overrides: [
      (req) =>
        req.url.pathname === "/api/v1/sync/status"
          ? jsonResponse({
              running: false,
              relay: {
                connected: true,
                endpoints: [
                  { url: "https://relay-acme.example.com", owners: ["acme"], connected: true },
                  { url: "https://relay-widgets.example.com", owners: ["widgets", "gadgets"], connected: true },
                  { url: "https://relay-default.example.com", connected: true },
                ],
                recent: [
                  {
                    id: 1,
                    repository: "acme/api",
                    target: "pull_request",
                    number: 4,
                    received_at: new Date().toISOString(),
                  },
                ],
              },
            })
          : null,
    ],
  });
  const trigger = page.getByRole("button", { name: "Show relay activity" });
  await expect.element(trigger).toMatchTextContent("Relays");
  await trigger.click();
  const dialog = page.getByRole("dialog", { name: "Recent relay activity" });
  const endpointsList = dialog.getByRole("list", { name: "Configured relays" });
  await expect.element(endpointsList.getByText("acme")).toBeVisible();
  await expect.element(endpointsList.getByText("relay-acme.example.com")).toBeVisible();
  await expect.element(endpointsList.getByText("widgets, gadgets")).toBeVisible();
  await expect.element(endpointsList.getByText("Other orgs")).toBeVisible();

  emitBrowserEventSource("sync_status", {
    running: false,
    relay: {
      connected: false,
      endpoints: [
        { url: "https://relay-acme.example.com", owners: ["acme"], connected: true },
        { url: "https://relay-widgets.example.com", owners: ["widgets", "gadgets"], connected: false },
        { url: "https://relay-default.example.com", connected: true },
      ],
      recent: [],
    },
  });
  await expect.element(trigger).toMatchTextContent("Relays (2/3)");
  await expect
    .element(dialog.getByText("2 of 3 relays connected. Reconnecting; normal syncing continues."))
    .toBeVisible();
  await expect.element(endpointsList.getByText("disconnected")).toBeVisible();

  emitBrowserEventSource("sync_status", {
    running: false,
    relay: {
      connected: false,
      incompatible: true,
      endpoints: [
        { url: "https://relay-acme.example.com", owners: ["acme"], connected: true },
        {
          url: "https://relay-widgets.example.com",
          owners: ["widgets", "gadgets"],
          connected: false,
          incompatible: true,
        },
        { url: "https://relay-default.example.com", connected: true },
      ],
      recent: [],
    },
  });
  await expect.element(trigger).toMatchTextContent("Relay incompatible");
  await expect.element(dialog.getByRole("alert")).toBeVisible();
  await expect.element(endpointsList.getByText("incompatible")).toBeVisible();
});
