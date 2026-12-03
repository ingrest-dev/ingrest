import { allow, expect, failNext, modal, onHost, type Page, test, unique } from "../lib";

const id = "[0-9a-f-]+";
const job = new RegExp(`/api/v1/cron/${id}$`);

function row(page: Page, text: string) {
  return page.getByRole("row").filter({ hasText: text });
}

function exists(path: string) {
  return onHost(`test -e ${path} && echo yes || echo no`);
}

test("cron: job, run, disable, delete", async ({ page }) => {
  const name = unique("cron");
  const edited = `${name}-edited`;
  const mark = `/tmp/${name}`;

  await page.goto("/cron");
  await page.getByRole("button", { name: "New job" }).first().click();
  const sheet = modal(page, { name: "New job" });
  await page.locator("#cron-name").fill(name);
  await page.locator("#cron-cmd").fill(`echo "$GREETING ${name}" | tee ${mark}`);
  await sheet.getByRole("button", { name: "Daily 03:00" }).click();
  await sheet.getByRole("button", { name: "Add", exact: true }).click();
  await sheet.getByPlaceholder("NAME").fill("GREETING");
  await sheet.getByPlaceholder("value").fill("hello");
  await failNext(page, "POST", "/cron");
  await sheet.getByRole("button", { name: "Save" }).click();
  await expect(sheet.getByText("injected failure")).toBeVisible();
  await expect(page.locator("#cron-name")).toHaveValue(name);
  await expect(sheet.getByPlaceholder("NAME")).toHaveValue("GREETING");
  await sheet.getByRole("button", { name: "Save" }).click();
  await expect(sheet).toBeHidden();
  await expect(page.getByText(`Job “${name}” created`).first()).toBeVisible();
  await expect(row(page, name).getByText("0 3 * * *").first()).toBeVisible();

  await failNext(page, "POST", new RegExp(`/api/v1/cron/${id}/run$`));
  await row(page, name).getByRole("button", { name: "Run now" }).click();
  await expect(page.getByText("injected failure").first()).toBeVisible();
  expect(exists(mark)).toBe("no");
  await row(page, name).getByRole("button", { name: "Run now" }).click();
  await expect.poll(() => exists(mark)).toBe("yes");
  await expect(row(page, name).getByText("never ran")).toHaveCount(0);

  await row(page, name).getByRole("cell").first().click();
  const detail = modal(page, { name });
  await expect(detail.getByText(`hello ${name}`)).toBeVisible();
  await detail.getByRole("button", { name: "Edit" }).click();
  const edit = modal(page, { name: "Edit job" });
  await expect(page.locator("#cron-name")).toHaveValue(name);
  await page.locator("#cron-name").fill(edited);
  await edit.getByRole("button", { name: "Hourly" }).click();
  await failNext(page, "PUT", job);
  await edit.getByRole("button", { name: "Save" }).click();
  await expect(edit.getByText("injected failure")).toBeVisible();
  await expect(page.locator("#cron-name")).toHaveValue(edited);
  await edit.getByRole("button", { name: "Save" }).click();
  await expect(edit).toBeHidden();
  await expect(page.getByText(`Job “${edited}” saved`).first()).toBeVisible();

  await page.reload();
  await expect(row(page, edited).getByText("0 * * * *").first()).toBeVisible();
  await row(page, edited).getByRole("cell").first().click();
  const again = modal(page, { name: edited });
  await expect(again.getByText(`hello ${name}`)).toBeVisible();
  await again.getByRole("button", { name: "Edit" }).click();
  await expect(page.locator("#cron-name")).toHaveValue(edited);
  await expect(page.locator("#cron-cmd")).toHaveValue(`echo "$GREETING ${name}" | tee ${mark}`);
  await expect(edit.getByPlaceholder("NAME")).toHaveValue("GREETING");
  await expect(edit.getByPlaceholder("value")).toHaveValue("hello");
  await expect(edit.getByRole("textbox", { name: "minute" })).toHaveValue("0");
  await expect(edit.getByRole("textbox", { name: "hour" })).toHaveValue("*");
  await edit.getByRole("button", { name: "Save" }).click();
  await expect(edit).toBeHidden();
  await page.keyboard.press("Escape");
  await expect(again).toBeHidden();
  await expect(row(page, edited).getByText("0 * * * *").first()).toBeVisible();

  const toggle = row(page, edited).getByRole("switch", { name: "Enabled" });
  await failNext(page, "PUT", new RegExp(`/api/v1/cron/${id}/enabled$`));
  await toggle.click();
  await expect(page.getByText("injected failure").first()).toBeVisible();
  await expect(toggle).toBeChecked();
  await expect(row(page, edited).getByText("paused")).toHaveCount(0);
  await toggle.click();
  await expect(row(page, edited).getByText("paused")).toBeVisible();
  await page.reload();
  await expect(row(page, edited).getByRole("switch", { name: "Enabled" })).not.toBeChecked();
  await expect(row(page, edited).getByText("paused")).toBeVisible();

  onHost(`find ${mark} -delete`);
  await row(page, edited).getByRole("button", { name: "Run now" }).click();
  await expect.poll(() => exists(mark)).toBe("yes");

  await row(page, edited).getByRole("cell").first().click();
  await again.getByRole("button", { name: "Delete" }).click();
  const ask = page.getByRole("alertdialog", { name: "Delete the job?" });
  allow(page, new RegExp(`^404 GET /api/v1/cron/(runs/)?${id}(/runs)?$`));
  await failNext(page, "DELETE", job);
  await ask.getByRole("button", { name: "Delete", exact: true }).click();
  await expect(ask.getByText("injected failure")).toBeVisible();
  await ask.getByRole("button", { name: "Delete", exact: true }).click();
  await expect(ask).toBeHidden();
  await expect(again).toBeHidden();
  await expect(row(page, edited)).toHaveCount(0);
  await page.reload();
  await expect(page.getByRole("button", { name: "New job" }).first()).toBeVisible();
  await expect(row(page, edited)).toHaveCount(0);
  onHost(`find ${mark} -delete`);
});
