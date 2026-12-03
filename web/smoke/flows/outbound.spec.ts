import { expect, failNext, jobDone, modal, onHost, type Page, test, unique } from "../lib";

const id = "[0-9a-f-]+";
const resolver = "10.253.0.1";

function row(page: Page, text: string) {
  return page.getByRole("row").filter({ hasText: text });
}

function resolve(name: string) {
  return onHost(`docker run --rm busybox:1.37.0 nslookup ${name} ${resolver} 2>&1 || true`);
}

function dnsOn() {
  const status = onHost("curl -s --unix-socket /run/ingrest/ingrest.sock http://x/api/v1/outbound");
  return (JSON.parse(status) as { dns: { enabled: boolean } }).dns.enabled;
}

async function openTurnOff(page: Page) {
  await page.getByRole("button", { name: "Settings" }).click();
  const sheet = modal(page, { name: "DNS settings" });
  await sheet.getByRole("button", { name: "Turn off" }).first().click();
  const off = modal(page, { name: "Turn off DNS" });
  await expect(off.getByRole("button", { name: "Turn off" })).toBeEnabled();
  return off;
}

test.afterEach(async ({ page }, info) => {
  if (info.status === info.expectedStatus || !dnsOn()) return;
  await page.unrouteAll({ behavior: "ignoreErrors" });
  await page.goto("/dns");
  const off = await openTurnOff(page);
  await off.getByRole("button", { name: "Turn off" }).click();
  await jobDone(off, 60_000);
});

test("outbound: enable, block rule, disable", async ({ page }) => {
  const base = `${unique("blocked")}.example.net`;
  const edited = `edited-${base}`;

  await page.goto("/dns");
  await page.getByRole("button", { name: "Turn on" }).first().click();
  const plan = modal(page, { name: "Turn on DNS" });
  await expect(plan.getByText("What will change")).toBeVisible();
  await failNext(page, "POST", "/outbound/dns/apply");
  await plan.getByRole("button", { name: "Turn on" }).click();
  await expect(page.getByText("injected failure").first()).toBeVisible();
  await expect(plan.getByText("What will change")).toBeVisible();
  expect(dnsOn()).toBe(false);
  await plan.getByRole("button", { name: "Turn on" }).click();
  await jobDone(plan, 60_000);
  await plan.getByRole("button", { name: "Close" }).first().click();
  await expect(plan).toBeHidden();
  expect(dnsOn()).toBe(true);
  expect(onHost("systemctl is-active ingrest-dns")).toBe("active");

  await page.goto("/outbound#rules");
  await expect(page).toHaveURL(/\/dns#rules$/);
  await expect(page.getByRole("tab", { name: /^Rules/ })).toHaveAttribute("data-active");
  await page.getByRole("button", { name: "Add rule" }).click();
  const dialog = modal(page, { name: "Add rule" });
  await page.locator("#rule-name").fill(base);
  await dialog.getByRole("button", { name: "Check" }).click();
  await expect(dialog.getByText("No queries match this rule")).toBeVisible();
  await failNext(page, "POST", "/outbound/rules");
  await dialog.getByRole("button", { name: "Save" }).click();
  await expect(page.getByText("injected failure").first()).toBeVisible();
  await expect(page.locator("#rule-name")).toHaveValue(base);
  await dialog.getByRole("button", { name: "Save" }).click();
  await expect(dialog).toBeHidden();
  await expect(row(page, base).getByText("Block", { exact: true })).toBeVisible();
  await expect.poll(() => resolve(base), { timeout: 30_000 }).toContain("NXDOMAIN");

  await page.reload();
  await row(page, base).getByRole("button", { name: "Actions" }).click();
  await page.getByRole("menuitem", { name: "Edit" }).click();
  const edit = modal(page, { name: "Edit rule" });
  await expect(page.locator("#rule-name")).toHaveValue(base);
  await page.locator("#rule-name").fill(edited);
  await failNext(page, "PUT", new RegExp(`/api/v1/outbound/rules/${id}$`));
  await edit.getByRole("button", { name: "Save" }).click();
  await expect(page.getByText("injected failure").first()).toBeVisible();
  await expect(page.locator("#rule-name")).toHaveValue(edited);
  await edit.getByRole("button", { name: "Save" }).click();
  await expect(edit).toBeHidden();
  await expect(row(page, edited)).toBeVisible();

  await page.reload();
  await row(page, edited).getByRole("button", { name: "Actions" }).click();
  await page.getByRole("menuitem", { name: "Edit" }).click();
  await expect(page.locator("#rule-name")).toHaveValue(edited);
  await edit.getByRole("button", { name: "Save" }).click();
  await expect(edit).toBeHidden();

  await row(page, edited).getByRole("button", { name: "Actions" }).click();
  await page.getByRole("menuitem", { name: "Delete" }).click();
  const ask = page.getByRole("alertdialog", { name: "Delete rule?" });
  await ask.getByRole("textbox").fill("Delete");
  await failNext(page, "DELETE", new RegExp(`/api/v1/outbound/rules/${id}$`));
  await ask.getByRole("button", { name: "Delete", exact: true }).click();
  await expect(page.getByText("injected failure").first()).toBeVisible();
  await ask.getByRole("button", { name: "Delete", exact: true }).click();
  await expect(ask).toBeHidden();
  await expect(row(page, edited)).toHaveCount(0);
  await page.reload();
  await expect(page.getByRole("tab", { name: /^Rules/ })).toBeVisible();
  await page.getByRole("tab", { name: /^Rules/ }).click();
  await expect(row(page, edited)).toHaveCount(0);

  const off = await openTurnOff(page);
  await failNext(page, "POST", "/outbound/dns/apply");
  await off.getByRole("button", { name: "Turn off" }).click();
  await expect(page.getByText("injected failure").first()).toBeVisible();
  expect(dnsOn()).toBe(true);
  await off.getByRole("button", { name: "Turn off" }).click();
  await jobDone(off, 60_000);
  await off.getByRole("button", { name: "Close" }).first().click();
  await expect(off).toBeHidden();
  await page.reload();
  await expect(page.getByRole("button", { name: "Turn on" }).first()).toBeVisible();
  await expect(page.getByRole("tab", { name: /^Rules/ })).toHaveCount(0);
  expect(dnsOn()).toBe(false);
  await expect
    .poll(() => onHost("cat /etc/docker/daemon.json 2>/dev/null || true"))
    .not.toContain(resolver);
});
