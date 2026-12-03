import { createHmac } from "node:crypto";
import { env } from "node:process";
import { expect, type Page, test } from "@playwright/test";

const modal = (page: Page, options?: Parameters<Page["getByRole"]>[1]) =>
  page.getByRole("dialog", options).and(page.locator(":not([data-slot=toast])"));

const domain = "smoke.test.lan";

const step = 30_000;
let lastStep = Number(env.INGREST_TOTP_STEP);

function base32(input: string) {
  const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567";
  let bits = "";
  for (const c of input) bits += alphabet.indexOf(c).toString(2).padStart(5, "0");
  const bytes = bits.match(/.{8}/g) ?? [];
  return Buffer.from(bytes.map((b) => Number.parseInt(b, 2)));
}

function totp(at: number) {
  const counter = Buffer.alloc(8);
  counter.writeBigUInt64BE(BigInt(at));
  const hash = createHmac("sha1", base32(env.INGREST_TOTP!)).update(counter).digest();
  const offset = hash[hash.length - 1]! & 15;
  return String((hash.readUInt32BE(offset) & 0x7fffffff) % 1_000_000).padStart(6, "0");
}

async function typeCode(page: Page) {
  while (Math.floor(Date.now() / step) <= lastStep) await page.waitForTimeout(500);
  lastStep = Math.floor(Date.now() / step);
  await page.keyboard.type(totp(lastStep));
}

test("create a site, change Shield, restore the configuration", async ({ page }) => {
  await page.goto(env.INGREST_ENTRY!);
  await page.getByRole("textbox", { name: "Username" }).fill(env.INGREST_USER!);
  await page.getByRole("textbox", { name: "Password" }).fill(env.INGREST_PASSWORD!);
  await page.getByRole("button", { name: "Sign in" }).click();
  await page.getByRole("button", { name: "Verify" }).waitFor();
  await typeCode(page);
  await page.waitForURL((url) => url.pathname !== "/login");

  await page.goto("/sites");
  await page.getByRole("button", { name: "Add site" }).first().click();
  await page.locator("#w-domain").fill(domain);
  await page.getByRole("button", { name: "Next" }).click();
  await modal(page).getByText("Static files", { exact: true }).first().click();
  await page.getByRole("button", { name: "Next" }).click();
  await page.getByText("No TLS", { exact: true }).first().click();
  await page.getByRole("button", { name: "Next" }).click();
  await page.getByRole("button", { name: "Create site" }).click();
  await expect(page.getByText(`Site ${domain} created`).first()).toBeVisible();

  await page.waitForURL(/\/sites\/[0-9a-f-]+/);
  const site = page.url();
  await page.goto(`${site.split("#")[0]}#security`);
  const mode = page.getByRole("tab", { name: "Rules", exact: true });
  await mode.click();
  await expect(mode).toHaveAttribute("aria-selected", "true");
  await page.reload();
  await expect(page.getByRole("tab", { name: "Rules", exact: true })).toHaveAttribute(
    "aria-selected",
    "true",
  );

  const applyEdit = async (target: Page) => {
    await target.getByRole("switch", { name: "Compression", exact: true }).click();
    await target.getByRole("button", { name: "Check and apply" }).click();
    await modal(target).getByRole("button", { name: "Apply" }).click();
  };
  const performance = `${site.split("#")[0]}#performance`;
  await page.goto(performance);
  await page.getByRole("switch", { name: "Compression", exact: true }).waitFor();

  await page.route("**/api/v1/sites/*", (route) =>
    route.request().method() === "PUT" ? route.abort() : route.continue(),
  );
  await page.getByRole("switch", { name: "Compression", exact: true }).click();
  await page.getByRole("button", { name: "Check and apply" }).click();
  await modal(page).getByRole("button", { name: "Close" }).first().click();
  await expect(page.getByRole("button", { name: "Check and apply" })).toBeVisible();
  await page.unroute("**/api/v1/sites/*");
  await page.reload();
  await page.getByPlaceholder("1m").fill("2m");

  const other = await page.context().newPage();
  await other.goto(performance);
  await other.getByRole("switch", { name: "Compression", exact: true }).waitFor();
  await applyEdit(other);
  await expect(modal(other)).toBeHidden();
  await expect(other.getByRole("button", { name: "Check and apply" })).toBeHidden();
  await other.close();
  await expect(page.getByText("The site was changed elsewhere")).toBeVisible();

  await page.goto("/deploy");
  await page.getByRole("button", { name: "New app" }).first().click();
  await modal(page).getByRole("textbox").first().fill("smoke-draft");
  await page.keyboard.press("Escape");
  await expect(page.getByText("Close without saving?")).toBeVisible();
  await page.getByRole("button", { name: "Don't save" }).click();
  await expect(modal(page)).toBeHidden();

  await page.goto("/webserver#history");
  await page.getByRole("button", { name: "Restore" }).last().click();
  const sudo = page.getByText("Confirm it is you");
  const restore = modal(page).getByRole("button", { name: "Restore" });
  await expect(sudo.or(restore)).toBeVisible();
  if (await sudo.isVisible()) {
    await typeCode(page);
    await expect(sudo).toBeHidden();
  }
  await restore.click();
  await expect(modal(page)).toBeHidden();

  await page.goto("/sites");
  await expect(page.getByText(domain)).toHaveCount(0);
});
