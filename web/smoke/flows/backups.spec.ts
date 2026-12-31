import {
  allow,
  confirm,
  expect,
  failNext,
  settled,
  modal,
  onHost,
  type Page,
  test,
  unique,
} from "../lib";

const id = "[0-9a-f-]+";

function row(page: Page, name: string) {
  return page.getByRole("row").filter({ hasText: name });
}

async function openSet(page: Page, name: string) {
  await row(page, name).getByText(name).first().click();
  return modal(page, { name });
}

test("backups: storage, test, set, run, restore", async ({ page }) => {
  const storage = unique("repo");
  const set = unique("set");
  const repo = `/srv/${storage}`;
  const data = `/srv/${set}-data`;
  onHost(`mkdir -p ${repo} ${data}\necho original > ${data}/a.txt`);

  await page.goto("/backups");
  await page.getByRole("button", { name: "Add storage" }).first().click();
  const dialog = modal(page, { name: "New storage" });
  await dialog.getByRole("combobox", { name: "Provider" }).click();
  await page.getByRole("option", { name: /Local directory/ }).click();
  await page.locator("#bs-name").fill(storage);
  await page.locator("#bs-lpath").fill(repo);
  await failNext(page, "POST", "/backups/storages/test");
  await dialog.getByRole("button", { name: "Test" }).click();
  await expect(dialog.getByText("injected failure")).toBeVisible();
  await expect(page.locator("#bs-lpath")).toHaveValue(repo);
  await dialog.getByRole("button", { name: "Test" }).click();
  await expect(dialog.getByText("Connected")).toBeVisible();
  await failNext(page, "POST", "/backups/storages");
  await dialog.getByRole("button", { name: "Save" }).click();
  await expect(dialog.getByText("injected failure")).toBeVisible();
  await expect(page.locator("#bs-name")).toHaveValue(storage);
  await dialog.getByRole("button", { name: "Save" }).click();
  await expect(dialog).toBeHidden();

  await page.getByRole("tab", { name: /^Storages/ }).click();
  await page.reload();
  await page.getByRole("tab", { name: /^Storages/ }).click();
  await row(page, storage).getByRole("button", { name: "Actions" }).click();
  await page.getByRole("menuitem", { name: "Edit" }).click();
  const edit = modal(page, { name: `Storage ${storage}` });
  await expect(page.locator("#bs-name")).toHaveValue(storage);
  await expect(page.locator("#bs-lpath")).toHaveValue(repo);
  await edit.getByRole("button", { name: "Save" }).click();
  await expect(edit).toBeHidden();

  await page.getByRole("tab", { name: /^Backup sets/ }).click();
  await page.getByRole("button", { name: "New set" }).first().click();
  const sheet = modal(page, { name: "New set" });
  await page.locator("#set-name").fill(set);
  await sheet.getByPlaceholder("/srv/sites").fill(data);
  await sheet.getByRole("button", { name: "Add", exact: true }).click();
  await expect(sheet.getByRole("checkbox", { name: new RegExp(data) })).toBeChecked();
  await sheet.getByRole("tab", { name: "Manual" }).click();
  await failNext(page, "POST", "/backups/sets");
  await sheet.getByRole("button", { name: "Create set" }).click();
  await expect(sheet.getByText("injected failure")).toBeVisible();
  await expect(page.locator("#set-name")).toHaveValue(set);
  await expect(sheet.getByRole("checkbox", { name: new RegExp(data) })).toBeChecked();
  await sheet.getByRole("button", { name: "Create set" }).click();
  await expect(sheet).toBeHidden();

  await page.reload();
  let panel = modal(page, { name: set });
  await panel.getByRole("button", { name: "Edit" }).click();
  const editSet = modal(page, { name: `Set ${set}` });
  await expect(page.locator("#set-name")).toHaveValue(set);
  await expect(editSet.getByRole("checkbox", { name: new RegExp(data) })).toBeChecked();
  await expect(editSet.getByRole("tab", { name: "Manual" })).toHaveAttribute(
    "aria-selected",
    "true",
  );
  await failNext(page, "PUT", new RegExp(`/api/v1/backups/sets/${id}$`));
  await editSet.getByRole("button", { name: "Save" }).click();
  await expect(editSet.getByText("injected failure")).toBeVisible();
  await editSet.getByRole("button", { name: "Save" }).click();
  await expect(editSet).toBeHidden();

  await failNext(page, "POST", new RegExp(`/api/v1/backups/sets/${id}/run$`));
  await page.goto("/backups");
  await row(page, set).getByRole("button", { name: "Run now" }).click();
  await expect(page.getByText("injected failure").first()).toBeVisible();
  await row(page, set).getByRole("button", { name: "Run now" }).click();
  panel = await openSet(page, set);
  await expect(panel.getByRole("button", { name: "Restore" }).first()).toBeVisible({
    timeout: 60_000,
  });
  expect(onHost(`ls ${repo}`)).not.toBe("");

  onHost(`echo damaged > ${data}/a.txt\necho extra > ${data}/b.txt`);
  await panel.getByRole("button", { name: "Restore" }).first().click();
  const view = modal(page, { name: "Restore" });
  await expect(view.getByRole("checkbox", { name: new RegExp(data) })).toBeChecked();
  await view.getByRole("tab", { name: "Over the current" }).click();
  const plan = view.getByRole("list", { name: "What happens" });
  await expect(plan.getByText(`Replaces ${data}; a snapshot of it is taken first`)).toBeVisible();
  await view.getByRole("button", { name: "Restore", exact: true }).click();
  const ask = page.getByRole("alertdialog", { name: "Replace current data?" });
  await expect(ask.getByText(`${data} (a snapshot of it is kept)`)).toBeVisible();
  await failNext(page, "POST", new RegExp(`/api/v1/backups/sets/${id}/restore$`));
  await ask.getByRole("button", { name: "Replace" }).click();
  await expect(ask.getByText("injected failure")).toBeVisible();
  const restore = await settled(page, /\/restore$/, () =>
    ask.getByRole("button", { name: "Replace" }).click(),
  );
  await expect(ask).toBeHidden();
  const setID = new URL(restore.url()).pathname.split("/").at(-2);
  await expect(view.getByText("Restored", { exact: true })).toBeVisible({ timeout: 60_000 });
  await expect(view.getByText(`Replaced ${data}`)).toBeVisible();
  await expect(view.getByRole("link", { name: "Open copies" })).toHaveAttribute(
    "href",
    "/backups#safety",
  );
  expect(onHost(`cat ${data}/a.txt; ls ${data}`)).toBe("original\na.txt");
  const secret = (await page.evaluate(() => localStorage.getItem("ingrest.session"))) ?? "";
  const runs = await page.request.get(`/api/v1/backups/sets/${setID}/runs`, {
    headers: { "X-CSRF-Token": secret },
  });
  const last = ((await runs.json()) as { items: { kind: string; status: string }[] }).items.find(
    (r) => r.kind === "restore",
  );
  expect(last?.status).toBe("succeeded");

  await view.getByRole("button", { name: "Back" }).click();
  panel = modal(page, { name: set });
  await panel.getByRole("button", { name: "Restore" }).first().click();
  await expect(view.getByRole("tab", { name: "As a copy" })).toHaveAttribute(
    "aria-selected",
    "true",
  );
  await view.getByRole("button", { name: "Back" }).click();
  await panel.getByRole("button", { name: "Actions" }).click();
  await page.getByRole("menuitem", { name: "Delete" }).click();
  allow(page, new RegExp(`^404 GET /api/v1/backups/sets/${id}/snapshots$`));
  await confirm(page, "Delete", set);
  await page.goto("/backups");
  await expect(row(page, set)).toHaveCount(0);

  await page.getByRole("tab", { name: /^Storages/ }).click();
  await row(page, storage).getByRole("button", { name: "Actions" }).click();
  await page.getByRole("menuitem", { name: "Delete" }).click();
  await confirm(page, "Delete");
  await expect(page.getByRole("main").getByText(storage)).toHaveCount(0);
});
