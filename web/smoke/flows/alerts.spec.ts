import { env } from "node:process";
import {
  closeToasts,
  expect,
  failNext,
  modal,
  onHost,
  type Page,
  settled,
  test,
  unique,
} from "../lib";

const id = "[0-9a-f-]+";
const hookPort = 18181;

function row(page: Page, text: string) {
  return page.getByRole("row").filter({ hasText: text });
}

function listen(file: string) {
  onHost(
    `nohup timeout 120 python3 -c "
import http.server, sys
class H(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        open('${file}', 'ab').write(self.rfile.read(int(self.headers['Content-Length'])) + b'\\n')
        self.send_response(200)
        self.end_headers()
    def log_message(self, *a):
        pass
http.server.HTTPServer(('127.0.0.1', ${hookPort}), H).serve_forever()
" >/dev/null 2>&1 &`,
  );
}

async function rowMenu(page: Page, text: string, item: string) {
  const more = row(page, text).getByRole("button", { name: "More" });
  await expect(more).toHaveCount(1);
  await more.click();
  await page.getByRole("menuitem", { name: item, exact: true }).click();
}

test("alerts: channel and rule", async ({ page }) => {
  const channel = unique("hook");
  const rule = unique("cpu");
  const edited = `${rule}-edited`;
  const url = `http://127.0.0.1:${hookPort}/${channel}`;
  const got = `/tmp/${channel}`;

  await page.goto("/alerts#channels");
  await page.getByRole("button", { name: "Add channel" }).first().click();
  const dialog = modal(page, { name: "New channel" });
  await dialog.getByRole("combobox", { name: "Service" }).click();
  await page.getByRole("option", { name: /^Webhook/ }).click();
  await page.locator("#ac-name").fill(channel);
  await page.locator("#ac-f-url").fill(url);
  await failNext(page, "POST", "/alerts/channels");
  await dialog.getByRole("button", { name: "Save" }).click();
  await expect(dialog.getByText("injected failure")).toBeVisible();
  await expect(page.locator("#ac-f-url")).toHaveValue(url);
  await dialog.getByRole("button", { name: "Save" }).click();
  await expect(dialog).toBeHidden();
  await expect(page.getByText(`Channel “${channel}” added`).first()).toBeVisible();
  await expect(row(page, channel)).toBeVisible();

  listen(got);
  await expect.poll(() => onHost(`ss -ltn | grep -c ':${hookPort} ' || true`)).toBe("1");
  await row(page, channel).getByRole("button", { name: "Test" }).click();
  await expect(page.getByText(`Test sent to “${channel}”`).first()).toBeVisible();
  await expect.poll(() => onHost(`cat ${got} 2>/dev/null || true`)).toContain("Test notification");

  await page.reload();
  await row(page, channel).click();
  const editChannel = modal(page, { name: `Channel “${channel}”` });
  await expect(page.locator("#ac-name")).toHaveValue(channel);
  await expect(editChannel.getByRole("combobox", { name: "Service" })).toHaveText(/Webhook/);
  await page.locator("#ac-name").fill(`${channel}-x`);
  await failNext(page, "PUT", new RegExp(`/api/v1/alerts/channels/${id}$`));
  await editChannel.getByRole("button", { name: "Save" }).click();
  await expect(editChannel.getByText("injected failure")).toBeVisible();
  await expect(page.locator("#ac-name")).toHaveValue(`${channel}-x`);
  await page.locator("#ac-name").fill(channel);
  await editChannel.getByRole("button", { name: "Save" }).click();
  await expect(editChannel).toBeHidden();

  await page.getByRole("tab", { name: /^Rules/ }).click();
  await page.getByRole("button", { name: "New rule" }).first().click();
  const create = modal(page, { name: "New rule" });
  await create.getByRole("combobox", { name: "Kind" }).click();
  await page.getByRole("option", { name: "Server CPU" }).click();
  await page.locator("#ar-threshold").fill("97");
  await create.getByRole("tab", { name: "Critical" }).click();
  await page.locator("#ar-name").fill(rule);
  await failNext(page, "POST", "/alerts/rules");
  await create.getByRole("button", { name: "Create rule" }).click();
  await expect(create.getByText("injected failure")).toBeVisible();
  await expect(page.locator("#ar-threshold")).toHaveValue("97");
  await expect(page.locator("#ar-name")).toHaveValue(rule);
  await create.getByRole("button", { name: "Create rule" }).click();
  await expect(create).toBeHidden();
  await expect(page.getByText(`Rule “${rule}” created`).first()).toBeVisible();
  await expect(row(page, rule).getByText(channel)).toBeVisible();

  await page.reload();
  await row(page, rule).getByRole("button", { name: rule }).click();
  const edit = modal(page, { name: "Rule", exact: true });
  await expect(page.locator("#ar-threshold")).toHaveValue("97");
  await expect(page.locator("#ar-name")).toHaveValue(rule);
  await expect(edit.getByRole("tab", { name: "Critical" })).toHaveAttribute(
    "aria-selected",
    "true",
  );
  await page.locator("#ar-threshold").fill("96");
  await page.locator("#ar-name").fill(edited);
  await failNext(page, "PUT", new RegExp(`/api/v1/alerts/rules/${id}$`));
  await edit.getByRole("button", { name: "Save" }).click();
  await expect(edit.getByText("injected failure")).toBeVisible();
  await expect(page.locator("#ar-threshold")).toHaveValue("96");
  await edit.getByRole("button", { name: "Save" }).click();
  await expect(edit).toBeHidden();

  await page.reload();
  await row(page, edited).getByRole("button", { name: edited }).click();
  await expect(page.locator("#ar-threshold")).toHaveValue("96");
  await expect(page.locator("#ar-name")).toHaveValue(edited);
  await edit.getByRole("button", { name: "Save" }).click();
  await expect(edit).toBeHidden();
  await expect(row(page, edited).getByText(channel)).toBeVisible();

  const toggle = row(page, edited).getByRole("switch");
  await failNext(page, "PUT", new RegExp(`/api/v1/alerts/rules/${id}/enabled$`));
  await closeToasts(page);
  await toggle.click();
  await expect(page.getByText("injected failure").first()).toBeVisible();
  await expect(toggle).toBeChecked();
  await closeToasts(page);
  await settled(page, /\/enabled$/, () => toggle.click());
  await expect(toggle).not.toBeChecked();
  await page.reload();
  await expect(row(page, edited).getByRole("switch")).not.toBeChecked();

  await page.getByRole("tab", { name: /^Channels/ }).click();
  await rowMenu(page, channel, "Delete");
  const askChannel = page.getByRole("alertdialog", { name: `Delete channel “${channel}”?` });
  await failNext(page, "DELETE", new RegExp(`/api/v1/alerts/channels/${id}$`));
  await askChannel.getByRole("button", { name: "Delete", exact: true }).click();
  await expect(askChannel.getByText("injected failure")).toBeVisible();
  await askChannel.getByRole("button", { name: "Delete", exact: true }).click();
  await expect(askChannel).toBeHidden();
  await expect(row(page, channel)).toHaveCount(0);

  await page.getByRole("tab", { name: /^Rules/ }).click();
  await expect(row(page, edited).getByText(channel)).toHaveCount(0);
  await rowMenu(page, edited, "Delete");
  const askRule = page.getByRole("alertdialog", { name: `Delete rule “${edited}”?` });
  await failNext(page, "DELETE", new RegExp(`/api/v1/alerts/rules/${id}$`));
  await askRule.getByRole("button", { name: "Delete", exact: true }).click();
  await expect(askRule.getByText("injected failure")).toBeVisible();
  await askRule.getByRole("button", { name: "Delete", exact: true }).click();
  await expect(askRule).toBeHidden();
  await expect(row(page, edited)).toHaveCount(0);
  await page.reload();
  await expect(page.getByRole("tab", { name: /^Rules/ })).toBeVisible();
  await expect(page.getByText(edited)).toHaveCount(0);
  onHost(`find ${got} -delete`);
});

test.afterEach(async ({ page }, info) => {
  if (info.status === info.expectedStatus) return;
  if (!info.annotations.some((a) => a.type === "cleanup")) return;
  await page.unrouteAll({ behavior: "ignoreErrors" });
  await page.goto("/settings#profile");
  await page.locator("#profile-username").fill("admin");
  const save = page.locator("button[form=settings-profile]");
  if (await save.isEnabled()) await settled(page, /\/account\/username$/, () => save.click());
});

let tokenBase = env.INGREST_PUBLIC_URL?.replace(/\/+$/, "");

function apiBase() {
  if (tokenBase) return tokenBase;
  const access = JSON.parse(
    onHost("curl -s --unix-socket /run/ingrest/ingrest.sock http://x/api/v1/panel/access"),
  ) as { public_url?: string };
  const main = `https://127.0.0.1:${new URL(env.INGREST_URL!).port || "443"}`;
  tokenBase = access.public_url?.replace(/\/+$/, "") || main;
  return tokenBase;
}

function bearer(token: string) {
  return onHost(
    `curl -sk -o /dev/null -w '%{http_code}' -H 'Authorization: Bearer ${token}' ${apiBase()}/api/v1/sites || true`,
  );
}

test("tokens: shown once, then gone", async ({ page }) => {
  const name = unique("token");
  const edited = `${name}-edited`;

  await page.goto("/tokens");
  await page.getByRole("button", { name: "New token" }).click();
  const dialog = modal(page, { name: "New token" });
  await page.locator("#tk-name").fill(name);
  await dialog.getByRole("button", { name: "Read only", exact: true }).click();
  await failNext(page, "POST", "/tokens");
  await dialog.getByRole("button", { name: "Create token" }).click();
  await expect(dialog.getByText("injected failure")).toBeVisible();
  await expect(page.locator("#tk-name")).toHaveValue(name);
  await dialog.getByRole("button", { name: "Create token" }).click();

  const created = modal(page, { name: "Token created" });
  const code = created.getByText(/^igt_/);
  await expect(code).toBeVisible();
  const secret = (await code.textContent())!;
  await expect(created.getByText("The token is shown once.")).toBeVisible();
  expect(bearer(secret)).toBe("200");
  await created.getByRole("button", { name: "Close" }).first().click();
  await expect(created).toBeHidden();
  await expect(row(page, name)).toBeVisible();
  expect(await page.content()).not.toContain(secret);

  await page.reload();
  await expect(row(page, name)).toBeVisible();
  expect(await page.content()).not.toContain(secret);
  await row(page, name).click();
  const edit = modal(page, { name: "Edit token" });
  await expect(page.locator("#tk-name")).toHaveValue(name);
  expect(await page.content()).not.toContain(secret);
  await page.locator("#tk-name").fill(edited);
  await failNext(page, "PUT", new RegExp(`/api/v1/tokens/${id}$`));
  await edit.getByRole("button", { name: "Save" }).click();
  await expect(edit.getByText("injected failure")).toBeVisible();
  await expect(page.locator("#tk-name")).toHaveValue(edited);
  await edit.getByRole("button", { name: "Save" }).click();
  await expect(edit).toBeHidden();
  await expect(row(page, edited)).toBeVisible();

  await page.reload();
  await row(page, edited).click();
  await expect(page.locator("#tk-name")).toHaveValue(edited);
  await edit.getByRole("button", { name: "Save" }).click();
  await expect(edit).toBeHidden();
  expect(bearer(secret)).toBe("200");

  await row(page, edited).getByRole("button", { name: "Actions" }).click();
  await page.getByRole("menuitem", { name: "Revoke" }).click();
  const ask = page.getByRole("alertdialog", { name: "Revoke token?" });
  await failNext(page, "DELETE", new RegExp(`/api/v1/tokens/${id}$`));
  await ask.getByRole("button", { name: /Revoke|Delete/ }).click();
  await expect(page.getByText("injected failure").first()).toBeVisible();
  expect(bearer(secret)).toBe("200");
  await ask.getByRole("button", { name: /Revoke|Delete/ }).click();
  await expect(ask).toBeHidden();
  await expect(row(page, edited)).toHaveCount(0);
  await page.reload();
  await expect(page.getByRole("button", { name: "New token" })).toBeVisible();
  await expect(row(page, edited)).toHaveCount(0);
  expect(bearer(secret)).toBe(bearer("igt_unknown"));
  expect(bearer(secret)).not.toBe("200");
});

test("settings: profile and language persist", async ({ page }) => {
  const name = unique("admin");
  test.info().annotations.push({ type: "cleanup", description: "username" });

  await page.goto("/settings#profile");
  const input = page.locator("#profile-username");
  await expect(input).toHaveValue("admin");
  const save = page.getByRole("button", { name: "Save" });
  await expect(save).toBeDisabled();
  await input.fill(name);
  await failNext(page, "PUT", "/account/username");
  await save.click();
  await expect(page.getByText("injected failure").first()).toBeVisible();
  await expect(input).toHaveValue(name);
  await expect(save).toBeEnabled();
  await settled(page, /\/account\/username$/, () => save.click());
  await expect(save).toBeDisabled();
  await expect
    .poll(() => page.evaluate(() => localStorage.getItem("ingrest.cache")))
    .toContain(name);

  await page.reload();
  await expect(input).toHaveValue(name);
  await expect(save).toBeDisabled();
  await expect(page.getByRole("main").getByText(name, { exact: true })).toBeVisible();
  await input.fill("admin");
  await settled(page, /\/account\/username$/, () => save.click());
  await expect(save).toBeDisabled();
  await expect(page.getByRole("main").getByText("admin", { exact: true })).toBeVisible();

  await page.locator("#profile-locale").click();
  await page.getByRole("option", { name: "Русский" }).click();
  await expect(page.getByRole("link", { name: "Сайты" }).first()).toBeVisible();
  await page.reload();
  await expect(page.getByRole("link", { name: "Сайты" }).first()).toBeVisible();
  await expect(page.locator("html")).toHaveAttribute("lang", "ru");
  await page.goto("/sites");
  await expect(page.getByRole("link", { name: "Сайты" }).first()).toBeVisible();
  await page.goto("/settings#profile");
  await page.locator("#profile-locale").click();
  await page.getByRole("option", { name: "English" }).click();
  await expect(page.getByRole("link", { name: "Sites" }).first()).toBeVisible();
  await page.reload();
  await expect(page.getByRole("link", { name: "Sites" }).first()).toBeVisible();
});
