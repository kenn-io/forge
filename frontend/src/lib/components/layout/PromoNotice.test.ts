import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { afterEach, expect, it, vi } from "vite-plus/test";

const mocks = vi.hoisted(() => ({ request: vi.fn(), report: vi.fn(), runtime: {} }));
vi.mock("../../api/runtime.js", () => ({ orvalRequest: mocks.request }));
vi.mock("../../app/runtime-context.js", () => ({ getAppRuntime: (): unknown => mocks.runtime }));
vi.mock("../../app/telemetry.js", () => ({
  reportPromo: (_runtime: unknown, event: string) => {
    mocks.report(event);
  },
}));

import PromoNotice from "./PromoNotice.svelte";

async function renderClaimed() {
  mocks.request.mockResolvedValue(
    Response.json({ text: "Join the beta:", url: "https://example.com/?utm_source=app#beta" }),
  );
  render(PromoNotice);
  return screen.findByRole("link");
}

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
});

it("shows the claimed notice until it is dismissed", async () => {
  const link = await renderClaimed();
  expect(link.getAttribute("href")).toBe("https://example.com/?utm_source=app#beta");
  expect(link.textContent?.trim()).toBe("https://example.com/#beta");
  expect(mocks.report.mock.calls).toEqual([["beta_notice_shown"]]);

  await fireEvent.click(screen.getByRole("button", { name: "Dismiss" }));
  expect(screen.queryByRole("link")).toBeNull();
});

it.each([
  ["a click", new MouseEvent("click", { bubbles: true }), 1],
  ["a middle click", new MouseEvent("auxclick", { button: 1 }), 1],
  ["a right click", new MouseEvent("auxclick", { button: 2 }), 0],
])("counts %s correctly", async (_name, event, clicks) => {
  const link = await renderClaimed();
  link.dispatchEvent(event);
  expect(mocks.report.mock.calls.filter(([name]) => name === "beta_notice_clicked")).toHaveLength(clicks);
});

it.each([
  ["it was already seen", () => Promise.resolve(new Response(null, { status: 204 }))],
  ["the request fails", () => Promise.reject(new TypeError("offline"))],
])("shows nothing when %s", async (_name, respond) => {
  mocks.request.mockImplementation(respond);
  render(PromoNotice);
  await waitFor(() => expect(mocks.request).toHaveBeenCalledOnce());
  await new Promise((resolve) => setTimeout(resolve, 0));
  expect(screen.queryByRole("link")).toBeNull();
  expect(mocks.report).not.toHaveBeenCalled();
});

it("waits for a background tab to become visible", async () => {
  const visibility = vi.spyOn(document, "visibilityState", "get").mockReturnValue("hidden");
  mocks.request.mockResolvedValue(
    Response.json({ text: "Join the beta:", url: "https://example.com/?utm_source=app#beta" }),
  );
  render(PromoNotice);
  expect(mocks.request).not.toHaveBeenCalled();

  visibility.mockReturnValue("visible");
  document.dispatchEvent(new Event("visibilitychange"));
  document.dispatchEvent(new Event("visibilitychange"));
  await screen.findByRole("link");
  expect(mocks.request).toHaveBeenCalledOnce();
  visibility.mockRestore();
});
