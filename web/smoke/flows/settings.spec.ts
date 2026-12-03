import { expect, onHost, test } from "../lib";

const FILE = "/ingrest.swap";

async function active() {
  const out = await onHost(
    `swapon --show=NAME --noheadings --bytes; ls ${FILE} 2>/dev/null || true`,
  );
  return out.includes(FILE);
}

test("swap: create, change the size and remove by clicks", async ({ page }) => {
  await page.goto("/settings#swap");
  await expect(page.getByText("No swap")).toBeVisible();
  await expect(page.getByRole("button", { name: "Remove", exact: true })).toHaveCount(0);

  await page.getByRole("tab", { name: "Custom" }).click();
  await page.getByLabel("Size in MB").fill("256");
  await page.getByRole("button", { name: "Create", exact: true }).click();

  await expect(page.getByText("Swap file created")).toBeVisible();
  await expect(page.getByText(FILE, { exact: true })).toBeVisible();
  await expect(page.getByText("No swap")).toHaveCount(0);
  await expect(page.getByText(/fits on the disk/)).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Change size" })).toBeDisabled();
  expect(await active()).toBe(true);

  await page.getByLabel("Size in MB").fill("300");
  await page.getByRole("button", { name: "Change size" }).click();
  await expect(page.getByText("Swap file size changed")).toBeVisible();
  await expect(page.getByText(/of 300 MB in use/).first()).toBeVisible();

  await page.getByRole("button", { name: "Remove", exact: true }).click();
  const dialog = page.getByRole("alertdialog", { name: "Remove the swap file?" });
  await dialog.getByRole("button", { name: "Remove", exact: true }).click();
  await expect(dialog).toBeHidden();
  await expect(page.getByText("Swap file removed")).toBeVisible();
  await expect(page.getByText("No swap")).toBeVisible();
  await expect(page.getByLabel("Size in MB")).toHaveCount(0);
  expect(await active()).toBe(false);
});
