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
  // operate.spec.ts backs up the stack and restores it into a second stack whose fakes have other keys: it runs after
  // the other specs, so the backup holds no push provider or SMTP setting of a spec that runs at the same time.
  projects: [
    { name: "main", testIgnore: /operate\.spec\.ts$/ },
    { name: "restore", testMatch: /operate\.spec\.ts$/, dependencies: ["main"] },
  ],
});
