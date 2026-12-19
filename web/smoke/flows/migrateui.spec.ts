import { readFileSync } from "node:fs";
import { env } from "node:process";
import { allow, expect, test } from "../lib";

const keysFile = env.MV_KEYS ?? "";
const site = env.MV_SITE ?? "";
const app = env.MV_APP ?? "";
const pg = env.MV_PG ?? "";

test.skip(!keysFile, "run by TestMigrateUI with a backup of another server");

test("mv-ui: moves a site, an app and a database from another server", async ({ page }) => {
  test.setTimeout(600_000);
  allow(page, /^404 GET \/api\/v1\/backups\/panel-restore$/);
  await page.goto("/backups/restore");
  await page.getByRole("textbox", { name: "Recovery keys" }).fill(readFileSync(keysFile, "utf8"));
  await page.getByRole("button", { name: "Find backups" }).click();
  const move = page.getByRole("button", { name: "Move sites and apps here" });
  await expect(move).toBeEnabled({ timeout: 60_000 });
  await move.click();

  const box = (name: string) => page.getByRole("checkbox", { name, exact: true });
  await expect(box(site)).toBeVisible({ timeout: 180_000 });
  await expect(box(site)).toHaveAttribute("aria-checked", "true");
  await expect(page.getByRole("combobox", { name: `Files of ${site}` })).toHaveText(/^mvdata · /);
  await expect(box(app)).toHaveAttribute("aria-checked", "true");
  await expect(page.getByRole("combobox", { name: `Data of ingrest-app-${app}-data` })).toHaveText(
    /^mvdata · /,
  );
  await expect(box(`Deploy ${app} after the move`)).toHaveAttribute("aria-checked", "true");
  const db = box(`shop · ${pg}`);
  await expect(db).toHaveAttribute("aria-checked", "true");
  await expect(page.getByText(`instance ${pg} is created`, { exact: false })).toBeVisible();

  await page.getByRole("button", { name: "Move here (3)" }).click();
  const ask = page.getByRole("alertdialog", { name: "Move sites, apps and databases here?" });
  for (const n of [site, app, `shop · ${pg}`])
    await expect(ask.getByText(n, { exact: true })).toBeVisible();
  await ask.getByRole("button", { name: "Move here (3)" }).click();
  await expect(page.getByText("Moved", { exact: true })).toBeVisible({ timeout: 480_000 });
  await expect(page.getByRole("link", { name: "Open site" })).toBeVisible();
  await expect(page.getByRole("link", { name: "Open app" })).toBeVisible();
  await expect(page.getByRole("link", { name: "Deploy log" })).toBeVisible();
  await expect(page.getByRole("link", { name: "Open instance" }).first()).toBeVisible();
  await expect(page.getByText(/point the DNS of the moved domains/)).toBeVisible();
  await expect(page.getByText(/set the new webhook URL from their notes/)).toBeVisible();
});
