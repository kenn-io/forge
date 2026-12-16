import { defineConfig, devices } from "@playwright/test";

export default defineConfig({
  testDir: ".",
  testMatch: "*.spec.ts",
  timeout: 60_000,
  workers: 1,
  use: {
    ...devices[process.env.REGRESS_PHONE ? "iPhone 13" : "Desktop Chrome"],
    browserName: "chromium",
    colorScheme: "dark",
    deviceScaleFactor: 2,
  },
});
