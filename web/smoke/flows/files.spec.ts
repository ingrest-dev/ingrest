import {
  allow,
  code,
  expect,
  failNext,
  modal,
  onHost,
  type Page,
  setCode,
  test,
  unique,
} from "../lib";

function row(page: Page, text: string) {
  return page.getByRole("row").filter({ hasText: text });
}

function cat(path: string) {
  return onHost(`cat ${path}`);
}

function mode(path: string) {
  return onHost(`stat -c %a ${path}`);
}

function exists(path: string) {
  return onHost(`test -e ${path} && echo yes || echo no`);
}

async function create(page: Page, title: string, name: string, path: string) {
  await page.getByRole("button", { name: title }).click();
  const dialog = modal(page, { name: title });
  await page.locator("#path-dialog-input").fill(name);
  await failNext(page, title === "New folder" ? "POST" : "PUT", path);
  await dialog.getByRole("button", { name: "Create" }).click();
  await expect(dialog.getByText("injected failure")).toBeVisible();
  await expect(page.locator("#path-dialog-input")).toHaveValue(name);
  await dialog.getByRole("button", { name: "Create" }).click();
  await expect(dialog).toBeHidden();
}

async function rowAction(page: Page, name: string, item: string) {
  await row(page, name).hover();
  await row(page, name).getByRole("button", { name: "Actions" }).click();
  await page.getByRole("menuitem", { name: item, exact: true }).click();
}

test("files: create, edit, permissions, upload, delete", async ({ page }) => {
  const name = unique("files");
  const dir = `/srv/${name}`;
  onHost(`mkdir ${dir}`);

  await page.goto(`/files?path=${dir}`);
  await expect(page.getByText("The folder is empty")).toBeVisible();

  await create(page, "New folder", "sub", "/files/mkdir");
  await expect(row(page, "sub")).toBeVisible();
  expect(onHost(`stat -c %F ${dir}/sub`)).toBe("directory");

  await create(page, "New file", "note.txt", "/files/content");
  expect(exists(`${dir}/note.txt`)).toBe("yes");
  await page.waitForURL(/open=/);
  const save = page.getByRole("button", { name: "Save", exact: true });
  await expect(save).toBeDisabled();
  await setCode(page, "first line");
  await expect(save).toBeEnabled();
  await failNext(page, "PUT", "/files/content");
  await save.click();
  await expect(page.getByText("injected failure").first()).toBeVisible();
  expect(await code(page)).toBe("first line");
  await expect(save).toBeEnabled();
  await save.click();
  await expect(page.getByText("File saved").first()).toBeVisible();
  await expect(save).toBeDisabled();
  expect(cat(`${dir}/note.txt`)).toBe("first line");

  await page.reload();
  await expect(page.locator(".cm-content")).toContainText("first line");
  await expect(save).toBeDisabled();

  onHost(`printf 'from disk' > ${dir}/note.txt`);
  await setCode(page, "from browser");
  allow(page, /^409 PUT \/api\/v1\/files\/content$/);
  await save.click();
  const conflict = page.getByRole("alertdialog", { name: "The file changed on disk" });
  await expect(conflict).toBeVisible();
  expect(cat(`${dir}/note.txt`)).toBe("from disk");
  await conflict.getByRole("button", { name: "Overwrite" }).click();
  await expect(conflict).toBeHidden();
  await expect(save).toBeDisabled();
  expect(cat(`${dir}/note.txt`)).toBe("from browser");
  await page.getByRole("button", { name: "Close" }).click();
  await expect(page.locator(".cm-content")).toHaveCount(0);

  await rowAction(page, "note.txt", "Permissions and owner");
  const perm = modal(page, { name: "Permissions and owner" });
  await page.locator("#perm-octal").fill("0640");
  await failNext(page, "POST", "/files/chmod");
  await perm.getByRole("button", { name: "Save" }).click();
  await expect(perm.getByText("injected failure")).toBeVisible();
  await expect(page.locator("#perm-octal")).toHaveValue("0640");
  expect(mode(`${dir}/note.txt`)).not.toBe("640");
  await perm.getByRole("button", { name: "Save" }).click();
  await expect(perm).toBeHidden();
  await expect.poll(() => mode(`${dir}/note.txt`)).toBe("640");
  await page.reload();
  await rowAction(page, "note.txt", "Permissions and owner");
  await expect(page.locator("#perm-octal")).toHaveValue("0640");
  await expect(perm.getByRole("checkbox", { name: "Group · Write" })).not.toBeChecked();
  await expect(perm.getByRole("checkbox", { name: "Group · Read" })).toBeChecked();
  await perm.getByRole("button", { name: "Save" }).click();
  await expect(perm).toBeHidden();
  expect(mode(`${dir}/note.txt`)).toBe("640");

  const body = `uploaded ${name}`;
  const picker = page.locator("input[type=file]").first();
  await failNext(page, "POST", "/files/uploads");
  await picker.setInputFiles({ name: "up.txt", mimeType: "text/plain", buffer: Buffer.from(body) });
  await expect(row(page, "up.txt")).toBeVisible({ timeout: 30_000 });
  await expect.poll(() => cat(`${dir}/up.txt`)).toBe(body);

  allow(page, /^409 (POST|PATCH) \/api\/v1\/files\/uploads/);
  await picker.setInputFiles({
    name: "up.txt",
    mimeType: "text/plain",
    buffer: Buffer.from("second upload"),
  });
  await expect(page.getByText("A file with this name exists")).toBeVisible();
  expect(cat(`${dir}/up.txt`)).toBe(body);
  await page.getByRole("button", { name: "Replace" }).click();
  await expect.poll(() => cat(`${dir}/up.txt`)).toBe("second upload");

  await rowAction(page, "up.txt", "Delete");
  const ask = page.getByRole("alertdialog", { name: "Delete up.txt?" });
  await failNext(page, "POST", "/files/delete");
  await ask.getByRole("button", { name: "Move to trash" }).click();
  await expect(ask.getByText("injected failure")).toBeVisible();
  expect(exists(`${dir}/up.txt`)).toBe("yes");
  await ask.getByRole("button", { name: "Move to trash" }).click();
  await expect(ask).toBeHidden();
  await expect(row(page, "up.txt")).toHaveCount(0);
  expect(exists(`${dir}/up.txt`)).toBe("no");

  await page.goto("/files?view=trash");
  const trashed = page.getByRole("row").filter({ hasText: dir });
  await failNext(page, "POST", /\/api\/v1\/files\/trash\/[^/]+\/restore$/);
  await trashed.getByRole("button", { name: "Restore" }).click();
  await expect(page.getByText("injected failure").first()).toBeVisible();
  expect(exists(`${dir}/up.txt`)).toBe("no");
  await trashed.getByRole("button", { name: "Restore" }).click();
  await expect(page.getByText(`Restored: ${dir}/up.txt`).first()).toBeVisible();
  await expect(trashed).toHaveCount(0);
  expect(cat(`${dir}/up.txt`)).toBe("second upload");

  await page.goto(`/files?path=${dir}`);
  await rowAction(page, "up.txt", "Delete");
  await page.getByText("Delete permanently, skipping the trash").click();
  await ask.getByRole("button", { name: "Delete permanently" }).click();
  await expect(ask).toBeHidden();
  await expect(row(page, "up.txt")).toHaveCount(0);
  expect(exists(`${dir}/up.txt`)).toBe("no");
  await page.goto("/files?view=trash");
  await expect(
    page
      .getByRole("heading", { name: "Trash" })
      .or(page.getByText("Trash", { exact: true }))
      .first(),
  ).toBeVisible();
  await expect(trashed).toHaveCount(0);

  onHost(`find ${dir} -delete`);
});
