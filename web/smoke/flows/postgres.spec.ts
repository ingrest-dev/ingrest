import {
  allow,
  confirm,
  expect,
  failNext,
  jobDone,
  type Locator,
  modal,
  onHost,
  type Page,
  test,
  unique,
} from "../lib";

const id = "[0-9a-f-]+";

function sql(instance: string, database: string, query: string) {
  return onHost(
    `docker exec -u postgres ingrest-pg-${instance} psql -v ON_ERROR_STOP=1 -tA -d ${database} -c "${query}"`,
  );
}

function row(page: Page, name: string) {
  return page.getByRole("row").filter({ hasText: name });
}

function roleRow(page: Page, name: string) {
  return page
    .locator("div")
    .filter({ hasText: name })
    .filter({ has: page.getByRole("button", { name: "Rotate" }) })
    .last();
}

async function rowAction(page: Page, target: string | Locator, item: string) {
  const line = typeof target === "string" ? row(page, target) : target;
  await line.getByRole("button", { name: "Actions" }).click();
  await page.getByRole("menuitem", { name: item, exact: true }).click();
}

async function openTab(page: Page, name: string) {
  await page
    .getByRole("navigation", { name: "Sections" })
    .getByRole("button", { name: new RegExp(`^${name}`) })
    .click();
}

test("postgres: instance, database, role, dump and restore", async ({ page }) => {
  const instance = unique("pg");
  const suffix = instance.slice(3);
  const database = `shop_${suffix}`;
  const role = `bi_${suffix}`;
  const copy = `copy_${suffix}`;

  await page.goto("/database");
  await page.getByRole("button", { name: "New instance" }).first().click();
  const sheet = modal(page);
  await page.locator("#pg-name").fill(instance);
  await failNext(page, "POST", "/postgres");
  await sheet.getByRole("button", { name: "Create instance" }).click();
  await expect(sheet.getByText("injected failure")).toBeVisible();
  await expect(page.locator("#pg-name")).toHaveValue(instance);
  await sheet.getByRole("button", { name: "Create instance" }).click();
  const creating = modal(page, { name: new RegExp(instance) });
  await jobDone(creating, 90_000);
  await creating.getByRole("button", { name: "Close" }).first().click();
  await expect(page.getByRole("main").getByText(instance).first()).toBeVisible();
  await page.reload();
  await page.getByRole("row", { name: new RegExp(instance) }).click();
  await expect(page.getByRole("button", { name: "Create database" })).toBeVisible();

  await page.getByRole("button", { name: "Create database" }).click();
  const dbDialog = modal(page, { name: "New database" });
  await page.locator("#pg-db-name").fill(database);
  await failNext(page, "POST", new RegExp(`/api/v1/postgres/${id}/databases$`));
  await dbDialog.getByRole("button", { name: "Create database" }).click();
  await expect(dbDialog.getByText("injected failure")).toBeVisible();
  await expect(page.locator("#pg-db-name")).toHaveValue(database);
  await dbDialog.getByRole("button", { name: "Create database" }).click();
  const created = modal(page, { name: `Database ${database} created` });
  await expect(created.getByText("shown once", { exact: false })).toBeVisible();
  await created.getByRole("button", { name: "Close" }).first().click();
  await expect(row(page, database)).toBeVisible();
  expect(
    sql(instance, "postgres", `select datname from pg_database where datname = '${database}'`),
  ).toBe(database);

  sql(
    instance,
    database,
    "create table items(id int primary key, title text); insert into items values (1, 'kept');",
  );

  await rowAction(page, database, "Dump now");
  await openTab(page, "Dumps");
  await expect(row(page, `${database} · custom`).getByText(/\d+ K?B/)).toBeVisible({
    timeout: 30_000,
  });
  await openTab(page, "Databases");

  sql(
    instance,
    database,
    "update items set title = 'changed'; insert into items values (2, 'later');",
  );

  await rowAction(page, database, "Restore");
  const restore = modal(page, { name: "Restore from a dump" });
  await failNext(page, "POST", new RegExp(`/api/v1/postgres/${id}/restore$`));
  await restore.getByRole("button", { name: "Restore" }).click();
  await expect(restore.getByText("injected failure")).toBeVisible();
  await restore.getByRole("button", { name: "Restore" }).click();
  await jobDone(restore);
  await restore.getByRole("button", { name: "Close" }).first().click();
  expect(sql(instance, database, "select count(*), min(title) from items")).toBe("1|kept");

  await openTab(page, "Dumps");
  await row(page, `${database} · custom`)
    .filter({ hasText: "Manual" })
    .getByRole("button", { name: "Restore" })
    .click();
  await restore.getByRole("tab", { name: "Into a new database" }).click();
  await page.locator("#pg-restore-name").fill(copy);
  await restore.getByRole("button", { name: "Restore" }).click();
  await jobDone(restore);
  await restore.getByRole("button", { name: "Close" }).first().click();
  expect(sql(instance, copy, "select title from items")).toBe("kept");
  await page.reload();
  await openTab(page, "Databases");
  await expect(row(page, copy)).toBeVisible();

  await openTab(page, "Roles");
  await page.getByRole("button", { name: "Create role" }).click();
  const roleDialog = modal(page, { name: "New role" });
  await page.locator("#pg-role-name").fill(role);
  await page.locator("#pg-role-limit").fill("3");
  await failNext(page, "POST", new RegExp(`/api/v1/postgres/${id}/roles$`));
  await roleDialog.getByRole("button", { name: "Create role" }).click();
  await expect(roleDialog.getByText("injected failure")).toBeVisible();
  await expect(page.locator("#pg-role-name")).toHaveValue(role);
  await expect(page.locator("#pg-role-limit")).toHaveValue("3");
  await roleDialog.getByRole("button", { name: "Create role" }).click();
  const shown = modal(page, { name: `Role ${role} created` });
  await shown.getByRole("button", { name: "Close" }).first().click();
  await expect(roleRow(page, role).getByText(role)).toBeVisible();

  await page.reload();
  await openTab(page, "Roles");
  await rowAction(page, roleRow(page, role), "Edit");
  const edit = modal(page, { name: `Role ${role}` });
  await expect(page.locator("#pg-role-limit")).toHaveValue("3");
  await expect(page.locator("#pg-role-login")).toBeChecked();
  await page.locator("#pg-role-limit").fill("7");
  await page.getByRole("switch", { name: "CREATEDB" }).click();
  await failNext(page, "PUT", new RegExp(`/api/v1/postgres/${id}/roles/${role}$`));
  await edit.getByRole("button", { name: "Save" }).click();
  await expect(edit.getByText("injected failure")).toBeVisible();
  await expect(page.locator("#pg-role-limit")).toHaveValue("7");
  await edit.getByRole("button", { name: "Save" }).click();
  await expect(edit).toBeHidden();
  await page.reload();
  await openTab(page, "Roles");
  await rowAction(page, roleRow(page, role), "Edit");
  await expect(page.locator("#pg-role-limit")).toHaveValue("7");
  await expect(page.getByRole("switch", { name: "CREATEDB" })).toBeChecked();
  await edit.getByRole("button", { name: "Save" }).click();
  await expect(edit).toBeHidden();
  expect(
    sql(
      instance,
      "postgres",
      `select rolconnlimit, rolcreatedb from pg_roles where rolname = '${role}'`,
    ),
  ).toBe("7|t");

  await rowAction(page, roleRow(page, role), "Delete");
  await confirm(page, "Delete");
  await expect(page.getByRole("main").getByText(role)).toHaveCount(0);
  expect(sql(instance, "postgres", `select count(*) from pg_roles where rolname = '${role}'`)).toBe(
    "0",
  );

  await openTab(page, "Databases");
  await rowAction(page, copy, "Drop");
  await confirm(page, "Drop", copy);
  await expect(row(page, copy)).toHaveCount(0, { timeout: 30_000 });

  await page.getByRole("main").getByRole("button", { name: "Actions" }).first().click();
  await page.getByRole("menuitem", { name: "Delete instance" }).click();
  const ask = page.getByRole("alertdialog");
  await ask.getByRole("textbox").fill(instance);
  await ask.getByRole("checkbox").click();
  await failNext(page, "DELETE", new RegExp(`/api/v1/postgres/${id}(\\?.*)?$`));
  await ask.getByRole("button", { name: "Delete instance" }).click();
  await expect(ask.getByText("injected failure")).toBeVisible();
  allow(page, new RegExp(`^(404|409|502) GET /api/v1/postgres/${id}/[a-z-]+$`));
  await ask.getByRole("button", { name: "Delete instance" }).click();
  await expect(ask).toBeHidden();
  await expect(page.getByRole("main").getByText(instance)).toHaveCount(0, { timeout: 30_000 });
  await expect
    .poll(
      () =>
        onHost(
          `docker ps -a --filter name=ingrest-pg-${instance} --format '{{.Names}}'; docker volume ls -q --filter name=ingrest-pg-${instance}`,
        ),
      { timeout: 30_000 },
    )
    .toBe("");
});
