import { devices, expect, test, type Page } from "@playwright/test";

import { mockApi } from "./support/mockApi";

test.skip(({ browserName }) => browserName === "firefox", "Firefox does not support Playwright mobile emulation");
test.use({ ...devices["Pixel 5"] });

const title = "Retry failed webhook deliveries after the provider rate limit resets";

async function openLinkDialog(page: Page, daemon: { health: string; hint?: string }): Promise<void> {
  await mockApi(page);
  await page.route("**/api/v1/kata/daemons", (route) =>
    route.fulfill({
      json: { source: "", daemons: [{ id: "local", url: "", auth: "none", default: true, ...daemon }] },
    }),
  );
  await page.route("**/api/v1/kata/daemons/local/references**", (route) =>
    route.fulfill({
      json: {
        issues: [
          {
            uid: "issue-1",
            short_id: "b456",
            qualified_id: "webhook-delivery-service#b456",
            project_uid: "project-1",
            project_name: "webhook-delivery-service",
            status: "open",
            title,
          },
        ],
      },
    }),
  );
  await page.route("**/kata-links", (route) => route.fulfill({ json: { state: "ready", links: [], diagnostics: [] } }));
  await page.goto("/pulls/github/acme/widgets/42");
  await page.getByRole("tab", { name: "Kata" }).click();
  await page.getByRole("button", { name: "Link Kata issue" }).click();
}

test("phone Kata link dialog keeps the whole Check again label when Kata is down", async ({ page }) => {
  await openLinkDialog(page, { health: "down", hint: "local daemon not running; run `kata daemon start`" });

  const label = page.getByRole("dialog").getByText("Check again", { exact: true });
  await expect(label).toBeVisible();
  expect(await label.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
});

test("phone Kata link dialog keeps Check again on screen under an unbroken error path", async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 640 });
  await mockApi(page);
  await page.route("**/api/v1/kata/daemons", (route) =>
    route.fulfill({
      status: 400,
      contentType: "application/problem+json",
      json: {
        type: "about:blank",
        title: "Bad Request",
        status: 400,
        code: "badRequest",
        detail:
          "read /home/maintainer/.config/kata/workstation_configuration_directory/daemons.toml: permission denied",
      },
    }),
  );
  await page.route("**/kata-links", (route) => route.fulfill({ json: { state: "ready", links: [], diagnostics: [] } }));
  await page.goto("/pulls/github/acme/widgets/42");
  await page.getByRole("tab", { name: "Kata" }).click();
  await page.getByRole("button", { name: "Link Kata issue" }).click();

  const dialog = page.getByRole("dialog");
  await expect(dialog.getByRole("alert")).toContainText("daemons.toml");
  const buttonBox = (await dialog.getByRole("button", { name: "Check again" }).boundingBox())!;
  const dialogBox = (await dialog.boundingBox())!;
  expect(buttonBox.x + buttonBox.width).toBeLessThanOrEqual(dialogBox.x + dialogBox.width);
});

test("phone Kata link dialog shows a long issue title whole", async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 640 });
  await openLinkDialog(page, { health: "connected" });

  const dialog = page.getByRole("dialog");
  await dialog.getByRole("searchbox", { name: "Search Kata issues" }).fill("retry");
  const shown = dialog.getByText(title);
  await expect(shown).toBeInViewport({ ratio: 1 });
  expect(await shown.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
  const titleBox = (await shown.boundingBox())!;
  const dialogBox = (await dialog.boundingBox())!;
  expect(titleBox.x + titleBox.width).toBeLessThanOrEqual(dialogBox.x + dialogBox.width);
  // A long identifier sits above the title, not beside it.
  const idBox = (await dialog.getByText("webhook-delivery-service#b456").boundingBox())!;
  expect(titleBox.x).toBeCloseTo(idBox.x, 0);
});
