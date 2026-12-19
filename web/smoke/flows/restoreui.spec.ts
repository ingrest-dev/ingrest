import { env } from "node:process";
import { confirm, expect, type Locator, modal, onHost, type Page, test } from "../lib";

const set = env.RS_SET ?? "";
const data = env.RS_DATA ?? "";
const pg = env.RS_PG ?? "";
const site = env.RS_SITE ?? "";
const vol = env.RS_VOL ?? "";

test.skip(!set, "run by TestRestoreUI with its fixtures");

function sql(database: string, query: string) {
  return onHost(
    `docker exec -u postgres ingrest-pg-${pg} psql -v ON_ERROR_STOP=1 -qtA -d ${database} -c "${query}"`,
  );
}

function api<T>(path: string): T {
  return JSON.parse(
    onHost(`curl -sS --unix-socket /run/ingrest/ingrest.sock http://local/api/v1${path}`),
  ) as T;
}

function copiesNow() {
  return api<{ copies: unknown[] | null }>("/backups/restore-copies").copies?.length ?? 0;
}

async function openRestore(page: Page, snapshot = 0) {
  await page.goto("/backups");
  await page.getByRole("row").filter({ hasText: set }).getByText(set).first().click();
  const panel = modal(page, { name: set });
  await panel.getByRole("button", { name: "Restore" }).nth(snapshot).click();
  const view = modal(page, { name: "Restore" });
  await expect(view.getByRole("checkbox").first()).toBeVisible();
  return view;
}

async function only(view: Locator, item: RegExp) {
  const boxes = view.getByRole("checkbox");
  const count = await boxes.count();
  for (let i = 0; i < count; i++) {
    const box = boxes.nth(i);
    const name = /checkbox "([^"]*)"/.exec(await box.ariaSnapshot())?.[1] ?? "";
    const want = item.test(name);
    if ((await box.getAttribute("aria-checked")) !== String(want)) await box.click();
    await expect(box).toHaveAttribute("aria-checked", String(want));
  }
}

async function restored(view: Locator) {
  await expect(view.getByText("Restored", { exact: true })).toBeVisible({ timeout: 120_000 });
}

test("rs-ui: one file and a subfolder over the current, the rest untouched", async ({ page }) => {
  let view = await openRestore(page);
  await only(view, new RegExp(data));
  await view
    .getByRole("listitem")
    .filter({ hasText: data })
    .getByRole("button", { name: "Choose files" })
    .click();
  const files = modal(page, { name: "Choose files" });
  await files.getByRole("checkbox", { name: "a.txt", exact: true }).click();
  await files.getByRole("checkbox", { name: "sub", exact: true }).click();
  await expect(files.getByText("2 picked")).toBeVisible();
  await files.getByRole("button", { name: "Done" }).click();
  view = modal(page, { name: "Restore" });
  await expect(view.getByText("Only 2 paths: a.txt, sub")).toBeVisible();
  await view.getByRole("tab", { name: "Over the current" }).click();
  await expect(view.getByRole("list", { name: "What happens" })).toBeVisible();
  await view.getByRole("button", { name: "Restore", exact: true }).click();
  const ask = page.getByRole("alertdialog", { name: "Replace current data?" });
  await ask.getByRole("button", { name: "Replace" }).click();
  await restored(view);
  expect(onHost(`cat ${data}/a.txt ${data}/sub/x.txt ${data}/keep.txt; ls ${data}/sub`)).toBe(
    "one\nx\nchanged\nx.txt",
  );
});

test("rs-ui: database copies are owned by the role and a taken copy name blocks", async ({
  page,
}) => {
  const copies = () =>
    sql(
      "postgres",
      "SELECT datname FROM pg_database WHERE datname LIKE 'shop_restored_%' ORDER BY 1",
    )
      .split("\n")
      .filter(Boolean);
  let view = await openRestore(page, 1);
  await only(view, /^Database shop/);
  const plan = view.getByRole("list", { name: "What happens" });
  await expect(
    plan.getByText(/^Creates database shop_restored_\w+ on .+, owned by shop$/),
  ).toBeVisible();
  await view.getByRole("button", { name: "Restore", exact: true }).click();
  await restored(view);
  await expect(view.getByText(/owner shop/)).toBeVisible();
  const first = copies();
  expect(first).toHaveLength(1);
  expect(sql(first[0]!, "SET ROLE shop; SELECT count(*) FROM orders")).toBe("2");

  await view.getByRole("button", { name: "Back" }).click();
  view = await openRestore(page, 1);
  await only(view, /^Database shop/);
  await expect(view.getByText(/database shop_restored_\w+ already exists/)).toBeVisible();
  await expect(view.getByRole("button", { name: "Restore", exact: true })).toBeDisabled();

  await view.getByRole("button", { name: "Back" }).click();
  view = await openRestore(page, 0);
  await only(view, /^Database shop/);
  await view.getByRole("button", { name: "Restore", exact: true }).click();
  await restored(view);
  const both = copies();
  expect(both).toHaveLength(2);
  const second = both.find((c) => c !== first[0])!;
  expect(sql(second, "SET ROLE shop; SELECT count(*) FROM orders")).toBe("3");
});

test("rs-ui: database over the current keeps a dump", async ({ page }) => {
  const view = await openRestore(page);
  await only(view, /^Database shop/);
  await view.getByRole("tab", { name: "Over the current" }).click();
  await expect(
    view.getByRole("list", { name: "What happens" }).getByText(/^Replaces database shop on /),
  ).toBeVisible();
  await view.getByRole("button", { name: "Restore", exact: true }).click();
  const ask = page.getByRole("alertdialog", { name: "Replace current data?" });
  await expect(ask.getByText("Database shop (a dump of it is kept)")).toBeVisible();
  await ask.getByRole("button", { name: "Replace" }).click();
  await restored(view);
  await expect(view.getByRole("link", { name: "Open dumps" })).toBeVisible();
  expect(sql("shop", "SELECT count(*) FROM orders")).toBe("3");
});

test("rs-ui: volume over the current stops and starts its container", async ({ page }) => {
  const view = await openRestore(page);
  await only(view, new RegExp(`^Volume ${vol}`));
  await view.getByRole("tab", { name: "Over the current" }).click();
  const plan = view.getByRole("list", { name: "What happens" });
  await expect(
    plan.getByText(`Replaces volume ${vol}; a snapshot of it is taken first`),
  ).toBeVisible();
  await expect(plan.getByText(/Stopped meanwhile: .*rsbox/)).toBeVisible();
  await view.getByRole("button", { name: "Restore", exact: true }).click();
  await page
    .getByRole("alertdialog", { name: "Replace current data?" })
    .getByRole("button", { name: "Replace" })
    .click();
  await restored(view);
  expect(onHost("docker exec rsbox cat /d/v.txt")).toBe("vol");
});

test("rs-ui: restore copies keep the three newest", async ({ page }) => {
  for (let i = 0; i < 4; i++) {
    const view = await openRestore(page);
    await only(view, new RegExp(data));
    await expect(view.getByRole("tab", { name: "As a copy" })).toHaveAttribute(
      "aria-selected",
      "true",
    );
    await view.getByRole("button", { name: "Restore", exact: true }).click();
    await restored(view);
    await view.getByRole("button", { name: "Back" }).click();
  }
  await expect.poll(copiesNow, { timeout: 30_000 }).toBe(3);
  await page.goto("/backups#safety");
  await expect(page.getByText("Restore copies", { exact: true })).toBeVisible();
  await page
    .getByRole("row")
    .filter({ hasText: "/backups/restores/" })
    .last()
    .getByRole("button", { name: "Actions" })
    .click();
  await page.getByRole("menuitem", { name: "Delete" }).click();
  await expect(page.getByRole("alertdialog", { name: "Delete restore copy?" })).toBeVisible();
  await confirm(page, "Delete");
  await expect.poll(copiesNow, { timeout: 30_000 }).toBe(2);
});

test("rs-ui: a site page and a database row open the restore with their item", async ({ page }) => {
  await page.goto("/sites");
  await page.getByRole("row").filter({ hasText: site }).getByText(site, { exact: true }).click();
  await page.waitForURL(/\/sites\/[0-9a-f-]+/);
  await page
    .getByRole("main")
    .getByRole("button", { name: /^Backups/ })
    .click();
  await expect(page.getByText(/Backup sets that hold this data/)).toBeVisible();
  await page.getByRole("button", { name: "Restore", exact: true }).first().click();
  let view = modal(page, { name: "Restore" });
  await expect(view.getByRole("checkbox", { name: new RegExp(`Site ${site}`) })).toBeChecked();
  await expect(view.getByRole("checkbox", { name: /^Database shop/ })).not.toBeChecked();
  await page.keyboard.press("Escape");
  await expect(view).toBeHidden();

  await page.goto("/database");
  await page.getByRole("row").filter({ hasText: pg }).getByText(pg).first().click();
  await page.waitForURL(/\/database\/[0-9a-f-]+/);
  await page
    .getByRole("row")
    .filter({ hasText: /^shop(?!_)/ })
    .getByRole("button", { name: "Actions" })
    .click();
  await page.getByRole("menuitem", { name: "Restore from backup" }).click();
  view = modal(page, { name: "Restore" });
  await expect(view.getByRole("checkbox", { name: /^Database shop/ })).toBeChecked();
  await expect(view.getByRole("checkbox", { name: new RegExp(`Site ${site}`) })).not.toBeChecked();
});
