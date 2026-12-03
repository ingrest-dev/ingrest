import { addSite, expect, failNext, modal, removeSite, test, unique } from "../lib";

const apply = "Check and apply";

test("sites: static site from wizard to delete", async ({ page }) => {
  const domain = `${unique("static")}.test.lan`;
  const site = await addSite(page, domain, "Static files");

  await page.goto(`${site.url}#performance`);
  await page.getByRole("switch", { name: "Compression", exact: true }).click();
  await page.getByPlaceholder("1m").fill("2m");
  await page.getByRole("button", { name: apply }).click();
  await modal(page).getByRole("button", { name: "Apply" }).waitFor();
  await failNext(page, "PUT", /\/api\/v1\/sites\/[0-9a-f-]+(\?.*)?$/);
  await modal(page).getByRole("button", { name: "Apply" }).click();
  await expect(page.getByText("injected failure").first()).toBeVisible();
  await modal(page).getByRole("button", { name: "Close" }).first().click();
  await expect(page.getByRole("button", { name: apply })).toBeVisible();
  await expect(page.getByPlaceholder("1m")).toHaveValue("2m");

  await page.getByRole("button", { name: apply }).click();
  await modal(page).getByRole("button", { name: "Apply" }).click();
  await expect(modal(page)).toBeHidden();
  await expect(page.getByRole("button", { name: apply })).toBeHidden();

  await page.reload();
  await expect(page.getByPlaceholder("1m")).toHaveValue("2m");
  await expect(page.getByRole("button", { name: apply })).toBeHidden();

  await removeSite(page, site);
  await expect(page.getByRole("row").filter({ hasText: domain })).toHaveCount(0);
});

test("sites: proxy and redirect keep their source after reopen", async ({ page }) => {
  const proxy = await addSite(page, `${unique("proxy")}.test.lan`, "Reverse proxy", async () => {
    await modal(page).getByRole("textbox").first().fill("127.0.0.1:18080");
  });
  await page.reload();
  await expect(page.getByText("127.0.0.1:18080").first()).toBeVisible();

  const redirect = await addSite(page, `${unique("redirect")}.test.lan`, "Redirect", async () => {
    await page.locator("#w-url").fill("https://example.org/landing");
  });
  await page.reload();
  await expect(page.getByText("https://example.org/landing").first()).toBeVisible();

  await removeSite(page, proxy);
  await removeSite(page, redirect);
});
