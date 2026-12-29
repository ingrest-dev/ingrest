import { mkdirSync, writeFileSync } from "node:fs";
import { chromium } from "@playwright/test";
import { totp } from "./totp";

const required = ["INGREST_URL", "INGREST_ENTRY", "INGREST_USER", "INGREST_PASSWORD"];

export default async function setup() {
  const missing = required.filter((name) => !process.env[name]);
  if (missing.length) throw new Error(`set ${missing.join(", ")} in .dev/e2e.env`);
  mkdirSync(".e2e", { recursive: true });
  const browser = await chromium.launch();
  const context = await browser.newContext({
    ignoreHTTPSErrors: true,
    baseURL: process.env.INGREST_URL,
  });
  const page = await context.newPage();
  await page.goto(process.env.INGREST_ENTRY!);
  await page.getByRole("textbox", { name: "Username" }).fill(process.env.INGREST_USER!);
  await page.getByRole("textbox", { name: "Password" }).fill(process.env.INGREST_PASSWORD!);
  await page.getByRole("button", { name: "Sign in", exact: true }).click();
  const code = page.locator("input[autocomplete=one-time-code]");
  const asked = await Promise.race([
    code.waitFor({ state: "attached", timeout: 10_000 }).then(() => true),
    page.waitForURL((url) => url.pathname !== "/login", { timeout: 10_000 }).then(() => false),
  ]).catch(() => false);
  if (asked && process.env.INGREST_TOTP) {
    await code.focus();
    await page.keyboard.type(totp(process.env.INGREST_TOTP));
  }
  await page.waitForURL((url) => url.pathname !== "/login");
  const headers = {
    "X-CSRF-Token": (await page.evaluate(() => localStorage.getItem("ingrest.session"))) ?? "",
  };
  const first = async (path: string) => {
    const response = await context.request.get(`/api/v1${path}`, { headers });
    const body = await response.json();
    return (body.items ?? body)?.[0]?.id as string | undefined;
  };
  const params = {
    "sites/:id": await first("/sites"),
    "deploy/:id": await first("/apps"),
    "jobs/:id": await first("/jobs"),
  };
  writeFileSync(".e2e/params.json", JSON.stringify(params));
  await context.storageState({ path: ".e2e/auth.json" });
  await browser.close();
}
