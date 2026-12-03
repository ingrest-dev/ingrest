import { expect, modal, test } from "../lib";

test("vulns: engine dialog explains both choices and cancels cleanly", async ({ page }) => {
  await page.goto("/vulns");
  await page.getByRole("button", { name: "Settings" }).click();
  await page.getByRole("button", { name: /^(Change|Choose)$/ }).click();
  const dialog = modal(page, { name: "How to check dependencies" });
  await expect(dialog.getByText("Space on disk")).toBeVisible();
  await expect(dialog.getByText("Data leaves this server")).toHaveCount(0);

  await dialog.getByRole("radio", { name: /OSV\.dev API/ }).click();
  await expect(dialog.getByText("Data leaves this server")).toBeVisible();
  await expect(dialog.getByText(/api\.osv\.dev/).first()).toBeVisible();
  await expect(dialog.getByText("Also ask OSV.dev")).toHaveCount(0);

  await dialog.getByRole("button", { name: "Cancel" }).click();
  await expect(dialog).toBeHidden();
  await page.getByRole("button", { name: /^(Change|Choose)$/ }).click();
  await expect(dialog.getByText("Data leaves this server")).toHaveCount(0);
});
