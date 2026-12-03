import { existsSync } from "node:fs";
import { loadEnvFile } from "node:process";
import { defineConfig } from "@playwright/test";

const envFile = "../.dev/e2e.env";
if (existsSync(envFile)) loadEnvFile(envFile);

export default defineConfig({
  testDir: "e2e",
  testIgnore: "audit.spec.ts",
  outputDir: ".e2e/results",
  globalSetup: "./e2e/setup.ts",
  fullyParallel: true,
  workers: 2,
  timeout: 150_000,
  reporter: [["list"], ["json", { outputFile: ".e2e/report.json" }]],
  use: {
    baseURL: process.env.INGREST_URL,
    ignoreHTTPSErrors: true,
    storageState: ".e2e/auth.json",
    serviceWorkers: "block",
    permissions: ["clipboard-write"],
    actionTimeout: 2000,
  },
  projects: [
    {
      name: "wide-en",
      metadata: { locale: "en", theme: "light" },
      use: { viewport: { width: 1440, height: 900 } },
    },
    {
      name: "narrow-ru",
      metadata: { locale: "ru", theme: "dark" },
      use: { viewport: { width: 400, height: 800 } },
    },
  ],
});
