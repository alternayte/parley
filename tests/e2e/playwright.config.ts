import { defineConfig } from "@playwright/test";

export default defineConfig({
  testDir: "./specs",
  globalSetup: "./global-setup.ts",
  globalTeardown: "./global-teardown.ts",
  timeout: 120_000,
  fullyParallel: true,
  workers: 4,
  reporter: [["list"], ["json", { outputFile: process.env.PARLEY_E2E_REPORT ?? "../../tmp/reports/e2e.json" }]],
  use: { trace: "retain-on-failure" },
});
