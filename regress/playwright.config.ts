import { defineConfig, devices } from "@playwright/test";
import { ensureE2EServerBinary } from "../frontend/tests/e2e-full/support/e2eServer";

await ensureE2EServerBinary();

// From the repository root: ./node_modules/.bin/vp exec -- playwright test --config=regress/playwright.config.ts
export default defineConfig({
  testDir: ".",
  testMatch: "*.spec.ts",
  timeout: 60_000,
  workers: 1,
  globalTeardown: "../frontend/tests/e2e-full/support/e2eServerTeardown.ts",
  use: {
    ...devices[process.env.REGRESS_PHONE ? "iPhone 13" : "Desktop Chrome"],
    browserName: "chromium",
    colorScheme: "dark",
    deviceScaleFactor: 2,
  },
});
