import { existsSync } from "node:fs";
import { loadEnvFile } from "node:process";
import { defineConfig } from "@playwright/test";

const envFile = process.env.AUDIT_ENV ?? "../.dev/audit.env";
if (existsSync(envFile)) loadEnvFile(envFile);

export default defineConfig({
  testDir: "e2e",
  testMatch: "audit.spec.ts",
  outputDir: ".e2e/audit-results",
  globalSetup: "./e2e/setup.ts",
  fullyParallel: true,
  workers: 2,
  timeout: 240_000,
  reporter: [["list"]],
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
