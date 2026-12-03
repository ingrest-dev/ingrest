import { execFileSync } from "node:child_process";
import { env } from "node:process";
import { expect, type Locator, type Page, test as base } from "@playwright/test";

export const modal = (page: Page, options?: Parameters<Page["getByRole"]>[1]) =>
  page.getByRole("dialog", options).and(page.locator(":not([data-slot=toast])"));

export async function closeToasts(page: Page) {
  const front = page.locator(
    "[data-slot=toast]:not([data-ending-style]):has(> [data-slot=toast-content]:not([data-behind])) [data-slot=toast-close]",
  );
  for (let i = 0; i < 10 && (await front.count()) > 0; i++) await front.first().click();
  await expect(page.locator("[data-slot=toast]")).toHaveCount(0);
}

const failures = new WeakMap<Page, string[]>();
const allowed = new WeakMap<Page, RegExp[]>();

export const test = base.extend<{ watched: void }>({
  watched: [
    async ({ page }, use) => {
      const found: string[] = [];
      failures.set(page, found);
      allowed.set(page, []);
      page.on("response", (response) => {
        const url = new URL(response.url());
        if (!url.pathname.startsWith("/api/") || response.status() < 400) return;
        const line = `${response.status()} ${response.request().method()} ${url.pathname}`;
        if (!allowed.get(page)!.some((re) => re.test(line))) found.push(line);
      });
      page.on("console", (message) => {
        if (message.type() !== "error" || message.text().startsWith("Failed to load resource"))
          return;
        const line = `console: ${message.text()}`;
        if (!allowed.get(page)!.some((re) => re.test(line))) found.push(line);
      });
      page.on("pageerror", (error) => found.push(`page: ${error.message}`));
      await use();
      expect(found).toEqual([]);
    },
    { auto: true },
  ],
});

export { expect };
export type { Locator, Page };

export function allow(page: Page, re: RegExp) {
  allowed.get(page)!.push(re);
}

export async function failNext(page: Page, method: string, path: string | RegExp) {
  const url = typeof path === "string" ? `**/api/v1${path}` : path;
  allow(page, /^500 /);
  await page.route(
    url,
    async (route) => {
      if (route.request().method() !== method) return route.fallback();
      await route.fulfill({
        status: 500,
        contentType: "application/problem+json",
        json: { title: "Internal Server Error", status: 500, detail: "injected failure" },
      });
    },
    { times: 1 },
  );
}

export async function settled(page: Page, path: RegExp, action: () => Promise<unknown>) {
  const response = page.waitForResponse(
    (r) => r.request().method() !== "GET" && path.test(new URL(r.url()).pathname),
  );
  await action();
  return response;
}

export async function waitJobs(page: Page) {
  await expect(page.getByRole("progressbar")).toHaveCount(0, { timeout: 60_000 });
}

export async function jobDone(scope: Locator, timeout = 60_000) {
  await expect(scope.getByText(/^Succeeded ·/)).toBeVisible({ timeout });
}

export async function confirm(page: Page, action: string, text?: string) {
  const dialog = page.getByRole("alertdialog").or(modal(page)).last();
  if (text) await dialog.getByRole("textbox").fill(text);
  await dialog.getByRole("button", { name: action, exact: true }).click();
  await expect(dialog).toBeHidden();
}

export async function addSite(
  page: Page,
  domain: string,
  type: string,
  fill: () => Promise<void> = async () => {},
) {
  await page.goto("/sites");
  await page.getByRole("button", { name: "Add site" }).first().click();
  await page.locator("#w-domain").fill(domain);
  const name = await page.locator("#w-name").inputValue();
  await page.getByRole("button", { name: "Next" }).click();
  await modal(page).getByText(type, { exact: true }).first().click();
  await fill();
  await page.getByRole("button", { name: "Next" }).click();
  await page.getByText("No TLS", { exact: true }).first().click();
  await page.getByRole("button", { name: "Next" }).click();
  await page.getByRole("button", { name: "Create site" }).click();
  await expect(page.getByText(`Site ${domain} created`).first()).toBeVisible();
  await page.waitForURL(/\/sites\/[0-9a-f-]+/);
  return { name, url: page.url().split("#")[0]! };
}

export async function removeSite(page: Page, site: { name: string; url: string }) {
  allow(page, /^404 GET \/api\/v1\/sites\//);
  await page.goto(site.url);
  await page.getByRole("button", { name: "Actions" }).first().click();
  await page.getByRole("menuitem", { name: "Delete" }).click();
  await confirm(page, "Delete site", site.name);
  await page.waitForURL("**/sites");
}

export async function setCode(page: Page, text: string, scope = page.locator("body")) {
  const editor = scope.locator(".cm-content").first();
  await editor.click();
  await page.keyboard.press("ControlOrMeta+a");
  await page.keyboard.press("Delete");
  await page.keyboard.insertText(text);
}

export function code(page: Page, scope = page.locator("body")) {
  return scope
    .locator(".cm-content")
    .first()
    .locator(".cm-line")
    .allInnerTexts()
    .then((lines) => lines.map((l) => l.replace(/\u200b/g, "")).join("\n"));
}

function ssh(host: string, script: string) {
  return execFileSync("ssh", ["-o", "BatchMode=yes", host, "sh -es"], {
    input: script,
    encoding: "utf8",
    stdio: ["pipe", "pipe", "pipe"],
  }).trim();
}

export function onHost(script: string) {
  return ssh(`root@${new URL(env.INGREST_URL!).hostname}`, script);
}

export function onSecondHost(script: string) {
  return ssh(env.INGREST_HOST2!, script);
}

export function edgeHash() {
  return onHost(
    "cd /opt/ingrest/edge/conf/current && find . -type f | sort | xargs sha256sum | sha256sum",
  );
}

export function edgeGrep(text: string) {
  return onHost(`grep -rl '${text}' /opt/ingrest/edge/conf/current/ || true`);
}

export const unique = (prefix: string) => `${prefix}-${Date.now().toString(36)}`;
