import { env } from "node:process";
import { allow, expect, modal, type Page, test } from "../lib";

const shot = (name: string) => ({ path: `.e2e/updateui/${name}.png` });

async function phone(page: Page, name: string) {
  await page.evaluate(() => {
    localStorage.setItem("ingrest.locale", "ru");
    localStorage.setItem("ingrest.theme", "dark");
  });
  await page.setViewportSize({ width: 400, height: 850 });
  await page.reload();
  await expect(page.getByRole("listitem").filter({ hasText: "vm test" })).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(400);
  await page.screenshot({ ...shot(name), fullPage: true });
  await page.evaluate(() => localStorage.setItem("ingrest.locale", "en"));
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.reload();
}

test("access window: a person opens it for the agent", async ({ page }) => {
  test.skip(!env.INGREST_UPDATE_TO, "runs from TestPanelUpdateUI");
  await page.goto("/tokens#approvals");
  await expect(page.getByText("vm test of the access window")).toBeVisible();
  await page.screenshot(shot("1-request"));
  await phone(page, "1-request-phone");
  const card = page.getByRole("listitem").filter({ hasText: "vm test of the access window" });
  await card.getByRole("button", { name: "Open access" }).click();
  await expect(page.getByText(/has open access/)).toBeVisible();
  await expect(page.getByText("Close now")).toBeVisible();
  await page.screenshot(shot("2-open"));
  await phone(page, "2-open-phone");
});

test("panel update: the window follows it to the new version", async ({ page }) => {
  test.skip(!env.INGREST_UPDATE_TO, "runs from TestPanelUpdateUI");
  test.setTimeout(300_000);
  allow(page, /./);
  await page.goto("/updates");
  const row = page.locator("tr[data-key=panel]");
  await expect(row.getByText(env.INGREST_UPDATE_TO!)).toBeVisible();
  await row.getByRole("button", { name: "Update" }).click();
  const dialog = modal(page);
  await expect(dialog.getByText(`Updating to Ingrest ${env.INGREST_UPDATE_TO}`)).toBeVisible();
  await page.screenshot(shot("3-download"));
  await expect(dialog.getByText(/drops for a few seconds/)).toBeVisible({ timeout: 120_000 });
  await page.screenshot(shot("4-restart"));
  await expect(dialog.getByText(`Ingrest ${env.INGREST_UPDATE_TO} is running`)).toBeVisible({
    timeout: 120_000,
  });
  await page.screenshot(shot("5-done"));
  await dialog.getByRole("button", { name: "Reload" }).click();
  await expect(row.getByText("Up to date")).toBeVisible();
  await expect(row.getByText(env.INGREST_UPDATE_TO!)).toBeVisible();
});
