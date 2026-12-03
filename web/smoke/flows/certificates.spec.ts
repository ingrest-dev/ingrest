import { expect, failNext, modal, onHost, type Page, test, unique } from "../lib";

const id = "[0-9a-f-]+";

function row(page: Page, text: string) {
  return page.getByRole("row").filter({ hasText: text });
}

function own(domain: string) {
  const out = onHost(
    `d=$(mktemp -d)
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 30 -subj /CN=${domain} -addext subjectAltName=DNS:${domain} -keyout $d/k -out $d/c 2>/dev/null
cat $d/c $d/k
find $d -type f -delete
rmdir $d`,
  );
  const split = out.indexOf("-----BEGIN PRIVATE KEY-----");
  return { cert: out.slice(0, split).trim(), key: out.slice(split).trim() };
}

async function remove(page: Page, name: string, title: string) {
  await row(page, title).click();
  const sheet = modal(page, { name: title });
  await sheet.getByRole("button", { name: "Delete" }).click();
  const ask = page.getByRole("alertdialog", { name: "Delete certificate?" });
  await ask.getByRole("textbox").fill(name);
  await failNext(page, "DELETE", new RegExp(`/api/v1/certificates/${id}$`));
  await ask.getByRole("button", { name: "Delete", exact: true }).click();
  await expect(ask.getByText("injected failure")).toBeVisible();
  await ask.getByRole("button", { name: "Delete", exact: true }).click();
  await expect(ask).toBeHidden();
  await expect(page.getByText(`Certificate ${name} deleted`).first()).toBeVisible();
  await expect(sheet).toBeHidden();
  await expect(row(page, title)).toHaveCount(0);
  await page.reload();
  await expect(page.getByRole("button", { name: "Upload own" })).toBeVisible();
  await expect(row(page, title)).toHaveCount(0);
}

test("certificates: self-signed issue, edit, delete", async ({ page }) => {
  const name = unique("self");
  const domain = `${name}.test.lan`;
  const extra = `alt.${domain}`;

  await page.goto("/certificates");
  await page.getByRole("button", { name: "Issue" }).click();
  const dialog = modal(page, { name: "Issue a certificate" });
  await dialog.getByRole("tab", { name: "Self-signed" }).click();
  await dialog.getByPlaceholder("example.com, *.example.com").fill(domain);
  await page.keyboard.press("Enter");
  await page.locator("#ci-name").fill(name);
  await failNext(page, "POST", "/certificates");
  await dialog.getByRole("button", { name: "Create" }).click();
  await expect(dialog.getByText("injected failure")).toBeVisible();
  await expect(page.locator("#ci-name")).toHaveValue(name);
  await expect(dialog.getByText(domain)).toBeVisible();
  await dialog.getByRole("button", { name: "Create" }).click();
  await expect(dialog).toBeHidden();

  const sheet = modal(page, { name: domain });
  await expect(sheet).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(sheet).toBeHidden();
  await expect(row(page, domain).getByText("Self-signed")).toBeVisible();

  await page.reload();
  await row(page, domain).click();
  await sheet.getByRole("button", { name: "Edit" }).click();
  const edit = modal(page, { name: `Edit ${name}` });
  await expect(page.locator("#ci-name")).toHaveValue(name);
  await expect(page.locator("#ci-name")).toBeDisabled();
  await expect(edit.getByText(domain)).toBeVisible();
  await edit.locator("[data-slot=tags-input] input").fill(extra);
  await page.keyboard.press("Enter");
  await failNext(page, "PUT", new RegExp(`/api/v1/certificates/${id}$`));
  await edit.getByRole("button", { name: "Save" }).click();
  await expect(edit.getByText("injected failure")).toBeVisible();
  await expect(edit.getByText(extra)).toBeVisible();
  await edit.getByRole("button", { name: "Save" }).click();
  await expect(edit).toBeHidden();
  await expect(sheet.getByText(`${domain}, ${extra}`)).toBeVisible();
  const serial = await sheet.getByText(/^[0-9a-f]{20,}$/).textContent();

  await page.reload();
  await expect(row(page, domain).getByText(extra)).toBeVisible();
  await row(page, domain).click();
  await sheet.getByRole("button", { name: "Edit" }).click();
  await expect(edit.getByText(extra)).toBeVisible();
  await edit.getByRole("button", { name: "Save" }).click();
  await expect(edit).toBeHidden();
  await expect(sheet.getByText(serial!)).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(sheet).toBeHidden();

  await remove(page, name, domain);
});

test("certificates: upload own, replace, delete", async ({ page }) => {
  const name = unique("own");
  const domain = `${name}.test.lan`;
  const next = `next.${domain}`;
  const { cert, key } = own(domain);

  await page.goto("/certificates");
  await page.getByRole("button", { name: "Upload own" }).click();
  const dialog = modal(page, { name: "Upload a certificate" });
  await page.locator("#cu-name").fill(name);
  await page.locator("#cu-certificate").fill(cert);
  await page.locator("#cu-private_key").fill(key);
  await failNext(page, "POST", "/certificates");
  await dialog.getByRole("button", { name: "Upload", exact: true }).click();
  await expect(dialog.getByText("injected failure")).toBeVisible();
  await expect(page.locator("#cu-name")).toHaveValue(name);
  await expect(page.locator("#cu-certificate")).toHaveValue(cert);
  await expect(page.locator("#cu-private_key")).toHaveValue(key);
  await dialog.getByRole("button", { name: "Upload", exact: true }).click();
  await expect(dialog).toBeHidden();

  const sheet = modal(page, { name: domain });
  await expect(sheet).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(sheet).toBeHidden();
  await expect(row(page, domain)).toBeVisible();

  await page.reload();
  await row(page, domain).click();
  await sheet.getByRole("button", { name: "Replace files" }).click();
  const replace = modal(page, { name: `Replace ${name}` });
  await expect(page.locator("#cu-name")).toHaveValue(name);
  await expect(page.locator("#cu-certificate")).toHaveValue("");
  await replace.getByRole("button", { name: "Save" }).click();
  await expect(replace).toBeHidden();
  await expect(sheet).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(row(page, domain)).toBeVisible();

  const fresh = own(next);
  await row(page, domain).click();
  await sheet.getByRole("button", { name: "Replace files" }).click();
  await page.locator("#cu-certificate").fill(fresh.cert);
  await page.locator("#cu-private_key").fill(fresh.key);
  await failNext(page, "PUT", new RegExp(`/api/v1/certificates/${id}$`));
  await replace.getByRole("button", { name: "Save" }).click();
  await expect(replace.getByText("injected failure")).toBeVisible();
  await expect(page.locator("#cu-certificate")).toHaveValue(fresh.cert);
  await replace.getByRole("button", { name: "Save" }).click();
  await expect(replace).toBeHidden();
  await page.keyboard.press("Escape");
  await expect(row(page, next)).toBeVisible();
  await expect(row(page, domain).filter({ hasNotText: next })).toHaveCount(0);

  await remove(page, name, next);
});
