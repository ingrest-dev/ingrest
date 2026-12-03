import { env } from "node:process";
import { defineConfig } from "@playwright/test";

export default defineConfig({
  testDir: "smoke",
  outputDir: ".e2e/smoke-results",
  workers: 1,
  timeout: 120_000,
  reporter: [["list"]],
  projects: [
    { name: "smoke", testMatch: /smoke\.spec\.ts/ },
    { name: "login", testMatch: /login\.setup\.ts/ },
    {
      name: "flows",
      testDir: "smoke/flows",
      dependencies: ["login"],
      use: { storageState: ".e2e/state.json" },
    },
  ],
  use: {
    baseURL: env.INGREST_URL,
    ignoreHTTPSErrors: true,
    serviceWorkers: "block",
    locale: "en-US",
    actionTimeout: 15_000,
    viewport: { width: 1440, height: 900 },
    trace: "retain-on-failure",
    screenshot: "only-on-failure",
  },
});
