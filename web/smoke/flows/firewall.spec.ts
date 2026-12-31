import { connect } from "node:net";
import { env } from "node:process";
import { allow, expect, failNext, modal, onHost, type Page, test, unique } from "../lib";

const apply = "Check and apply";
const firewallPut = /\/api\/v1\/firewall(\?.*)?$/;

function table() {
  return onHost("nft list table inet ingrest 2>/dev/null || true");
}

function reachable(port: number) {
  return new Promise<boolean>((resolve) => {
    const socket = connect({ host: new URL(env.INGREST_URL!).hostname, port, timeout: 1000 });
    const done = (open: boolean) => {
      socket.destroy();
      resolve(open);
    };
    socket.on("connect", () => done(true));
    socket.on("timeout", () => done(false));
    socket.on("error", () => done(false));
  });
}

async function setEnabled(page: Page, on: boolean) {
  await page.getByRole("button", { name: "Settings" }).click();
  const sheet = modal(page, { name: "Firewall settings" });
  const toggle = sheet.getByRole("switch").first();
  await expect(toggle).toBeVisible();
  if ((await toggle.isChecked()) !== on) await toggle.click();
  await expect(toggle).toBeChecked({ checked: on });
  await sheet.getByRole("button", { name: "Add to draft" }).click();
  await expect(sheet).toBeHidden();
}

async function addRule(page: Page, port: number, comment: string) {
  await page.getByRole("button", { name: "Rule", exact: true }).click();
  const dialog = modal(page, { name: "New rule" });
  await dialog.getByRole("tab", { name: "Drop" }).click();
  await page.locator("#fw-ports").fill(String(port));
  await page.locator("#fw-comment").fill(comment);
  await dialog.getByRole("button", { name: "Add to draft" }).click();
  await expect(dialog).toBeHidden();
}

async function review(page: Page, text?: string) {
  await page.getByRole("button", { name: apply }).click();
  const dialog = modal(page, { name: /review|apply/i });
  if (text) await expect(dialog.getByText(text).first()).toBeVisible();
  await dialog.getByRole("button", { name: "Apply with auto-rollback" }).click();
  await expect(page.getByText(/^Applied\. Confirm access/)).toBeVisible();
}

async function applyAndConfirm(page: Page, text?: string) {
  await review(page, text);
  await page.getByRole("button", { name: "Access works" }).click();
  await expect(page.getByText("Rules applied and confirmed").first()).toBeVisible();
  await expect(page.getByRole("button", { name: "Access works" })).toHaveCount(0);
}

test("firewall: rule, check, confirm, delete", async ({ page }) => {
  const port = 18095;
  const comment = unique("fw");
  onHost(`docker run -d --rm --name ${comment} --network host busybox:1.37.0 httpd -f -p ${port}`);
  await expect.poll(() => reachable(port)).toBe(true);

  await page.goto("/firewall");
  await setEnabled(page, true);
  await addRule(page, port, comment);

  await failNext(page, "PUT", firewallPut);
  await page.getByRole("button", { name: apply }).click();
  await expect(page.getByText("injected failure").first()).toBeVisible();
  await expect(page.getByRole("row").filter({ hasText: comment })).toBeVisible();
  expect(table()).toBe("");

  await review(page, String(port));
  await failNext(page, "POST", "/firewall/confirm");
  await page.getByRole("button", { name: "Access works" }).click();
  await expect(page.getByText("injected failure").first()).toBeVisible();
  await page.getByRole("button", { name: "Access works" }).click();
  await expect(page.getByText("Rules applied and confirmed").first()).toBeVisible();

  await page.reload();
  const row = page.getByRole("row").filter({ hasText: comment });
  await expect(row.getByText(String(port))).toBeVisible();
  await expect(row.getByText("drop", { exact: true })).toBeVisible();
  await expect(page.getByRole("button", { name: apply })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Access works" })).toHaveCount(0);
  expect(table()).toContain(String(port));
  await expect.poll(() => reachable(port)).toBe(false);

  await row.click();
  const edit = modal(page, { name: "Rule", exact: true });
  await expect(page.locator("#fw-ports")).toHaveValue(String(port));
  await expect(page.locator("#fw-comment")).toHaveValue(comment);
  await page.keyboard.press("Escape");
  await expect(edit).toBeHidden();
  await expect(page.getByRole("button", { name: apply })).toHaveCount(0);

  await row.getByRole("button", { name: "Delete" }).click();
  await setEnabled(page, false);
  await applyAndConfirm(page);
  await page.reload();
  await expect(page.getByRole("row").filter({ hasText: comment })).toHaveCount(0);
  expect(table()).toBe("");
  await expect.poll(() => reachable(port)).toBe(true);
  onHost(`docker rm -f ${comment} >/dev/null`);
});

test("firewall: a change without confirmation rolls back", async ({ page }) => {
  const port = 18096;
  const comment = unique("fw");

  await page.goto("/firewall");
  await setEnabled(page, true);
  await applyAndConfirm(page);
  const before = table();

  await addRule(page, port, comment);
  await review(page, String(port));
  expect(table()).toContain(String(port));
  await expect(page.getByText(/not confirmed within/).first()).toBeVisible({ timeout: 15_000 });
  await expect(page.getByRole("button", { name: "Access works" })).toHaveCount(0);
  await expect.poll(() => table()).toBe(before);
  await expect(page.getByText("Draft: 1 change")).toBeVisible();
  await page.reload();
  await expect(page.getByRole("button", { name: apply })).toHaveCount(0);
  await expect(page.getByRole("row").filter({ hasText: comment })).toHaveCount(0);
  expect(table()).toBe(before);

  await addRule(page, port, comment);
  await review(page);
  await page.getByRole("button", { name: "Revert" }).click();
  await expect(page.getByText("Previous rules restored").first()).toBeVisible();
  await expect(page.getByRole("row").filter({ hasText: comment })).toHaveCount(0);
  expect(table()).toBe(before);

  await setEnabled(page, false);
  await applyAndConfirm(page);
  expect(table()).toBe("");
});

test("forward: add by clicks, refuse a bad one, remove", async ({ page }) => {
  const nft = () => onHost("nft list table inet ingrest-forward 2>/dev/null || true");
  allow(page, /422 PUT \/api\/v1\/firewall/);
  await page.goto("/firewall#forwarding");
  await expect(page.getByText("No port forwards.")).toBeVisible();

  await page.getByRole("button", { name: "Forward", exact: true }).click();
  const dialog = modal(page, { name: "New port forward" });
  await page.locator("#fwd-port").fill("18110");
  await page.locator("#fwd-target-port").fill("18110");
  await expect(dialog.getByText("A local forward needs a different port")).toBeVisible();
  await page.locator("#fwd-target-port").fill("18111");
  await dialog.getByRole("button", { name: "Add to draft" }).click();
  await expect(dialog).toBeHidden();
  await applyAndConfirm(page, "redirect to :18111");
  await expect.poll(nft).toContain("redirect to :18111");

  await page.getByRole("button", { name: "Forward", exact: true }).click();
  await page.locator("#fwd-port").fill("22");
  await page.locator("#fwd-target-port").fill("18112");
  await dialog.getByRole("button", { name: "Add to draft" }).click();
  await page.getByRole("button", { name: apply }).click();
  await expect(page.getByText(/already in use/).first()).toBeVisible();
  await page.getByRole("button", { name: "Delete" }).nth(1).click();

  await page.getByRole("button", { name: "Delete" }).first().click();
  await applyAndConfirm(page);
  await expect.poll(nft).not.toContain("18111");
  await expect(page.getByText("No port forwards.")).toBeVisible();
});

test("outbound deny: preset by clicks, refused host rule, remove", async ({ page }) => {
  const nft = () => onHost("nft list table inet ingrest 2>/dev/null || true");
  allow(page, /422 PUT \/api\/v1\/firewall/);
  await page.goto("/firewall");
  await setEnabled(page, true);
  await applyAndConfirm(page);
  await page.goto("/firewall#outbound");
  await expect(page.getByText("No outbound rules.")).toBeVisible();

  await page.getByRole("button", { name: "Deny", exact: true }).click();
  const dialog = modal(page, { name: "New outbound rule" });
  await expect(dialog.getByText("Set a destination or a port")).toBeVisible();
  await dialog.getByRole("button", { name: "Cloud metadata" }).click();
  await dialog.getByRole("button", { name: "Add to draft" }).click();
  await expect(dialog).toBeHidden();
  await applyAndConfirm(page, "169.254.169.254");
  await expect.poll(nft).toContain("ip daddr 169.254.169.254");

  await page.getByRole("button", { name: "Deny", exact: true }).click();
  await dialog.getByRole("combobox", { name: "Who" }).click();
  await page.getByRole("option", { name: "This server" }).click();
  await expect(dialog.getByRole("button", { name: "Private networks" })).toHaveCount(0);
  await page.locator("#deny-ports").fill("53");
  await dialog.getByRole("tab", { name: "UDP" }).click();
  await dialog.getByRole("button", { name: "Add to draft" }).click();
  await page.getByRole("button", { name: apply }).click();
  await expect(page.getByText(/cuts the server off/).first()).toBeVisible();

  await page.getByRole("button", { name: "Delete" }).nth(1).click();
  await page.getByRole("button", { name: "Delete" }).first().click();
  await applyAndConfirm(page);
  await expect.poll(nft).not.toContain("169.254.169.254");
  await page.goto("/firewall");
  await setEnabled(page, false);
  await applyAndConfirm(page);
});

test("firewall: only rule warns and goes to the draft", async ({ page }) => {
  await page.goto("/firewall#inbound");
  await page.getByRole("button", { name: "Rule", exact: true }).click();
  const dialog = modal(page);
  await dialog.getByRole("tab", { name: "only" }).click();
  await expect(dialog.getByText(/everyone else is dropped/)).toBeVisible();
  await dialog.getByPlaceholder("5432 or 8000-8100").fill("22");
  await dialog.getByPlaceholder("any").first().fill("@country:AQ");
  await dialog.getByPlaceholder("any").first().press("Enter");
  await expect(dialog.getByText("tcp dport 22 drop")).toBeVisible();
  await dialog.getByRole("tab", { name: "accept" }).click();
  await expect(dialog.getByText(/system ports are accepted after the rules/)).toBeVisible();
  await dialog.getByRole("tab", { name: "only" }).click();
  await expect(dialog.getByText(/system ports are accepted after the rules/)).toHaveCount(0);
  await dialog.getByRole("button", { name: "Cancel" }).click();
  await expect(dialog).toBeHidden();
});

test("firewall: sources suggest countries and keep free values", async ({ page }) => {
  await page.goto("/firewall#inbound");
  await page.getByRole("button", { name: "Rule", exact: true }).click();
  const dialog = modal(page, { name: "New rule" });
  await dialog.getByPlaceholder("5432 or 8000-8100").fill("8080");
  const input = dialog.getByRole("combobox", { name: "Sources" });
  await input.pressSequentially("new zea");
  await page.getByRole("option", { name: /New Zealand/ }).click();
  await expect(dialog.getByText("@country_nz")).not.toHaveCount(0);
  await input.pressSequentially("finl");
  await input.press("Enter");
  await input.pressSequentially("10.1.2.3");
  await input.press("Enter");
  await input.pressSequentially("AS15169,");
  const tags = dialog.locator("[data-slot=tags-input-item]");
  await expect(tags.getByText("New Zealand")).toBeVisible();
  await expect(tags.getByText("Finland")).toBeVisible();
  await expect(tags.getByText("10.1.2.3")).toBeVisible();
  await expect(tags.getByText("@asn:15169")).toBeVisible();
  await expect(page.getByRole("option")).toHaveCount(0);
  await page.keyboard.press("Escape");
  await expect(dialog).toBeHidden();
});

test("outbound deny: a network is chosen from the list with its range", async ({ page }) => {
  await page.goto("/firewall#outbound");
  await page.getByRole("button", { name: "Deny", exact: true }).click();
  const dialog = modal(page, { name: "New outbound rule" });
  await dialog.getByRole("combobox", { name: "Who" }).click();
  await page.getByRole("option", { name: "Docker network" }).click();
  const name = dialog.getByRole("combobox", { name: "Name" });
  await name.click();
  await expect(page.getByRole("option", { name: "host" })).toHaveCount(0);
  await page.getByPlaceholder("Search").fill("brid");
  await page.getByRole("option", { name: /^bridge .*\/\d+/ }).click();
  await expect(name).toHaveText("bridge");
  await expect(page.getByRole("listbox")).toHaveCount(0);
  await page.keyboard.press("Escape");
  await expect(dialog).toBeHidden();
});

test("outbound only: offered for a named target and needs a destination", async ({ page }) => {
  await page.goto("/firewall#outbound");
  await page.getByRole("button", { name: "Deny", exact: true }).click();
  const dialog = modal(page, { name: "New outbound rule" });
  const save = dialog.getByRole("button", { name: "Add to draft" });
  await expect(dialog.getByRole("tab", { name: "only" })).toHaveCount(0);

  await dialog.getByRole("combobox", { name: "Who" }).click();
  await page.getByRole("option", { name: "Docker network" }).click();
  await dialog.getByRole("combobox", { name: "Name" }).click();
  await page.getByRole("option", { name: /^bridge/ }).click();
  await expect(page.getByRole("listbox")).toHaveCount(0);
  await dialog.getByRole("tab", { name: "only" }).click();
  await expect(dialog.getByText("Ready-made")).toHaveCount(0);
  await expect(dialog.getByText("List at least one destination")).toBeVisible();
  await expect(save).toBeDisabled();

  const input = dialog.getByRole("combobox", { name: "Allowed destinations" });
  await input.pressSequentially("10.1.2.3");
  await input.press("Enter");
  await expect(save).toBeEnabled();

  await dialog.getByRole("combobox", { name: "Who" }).click();
  await page.getByRole("option", { name: "All workloads" }).click();
  await expect(dialog.getByRole("tab", { name: "only" })).toHaveCount(0);
  await expect(dialog.getByRole("tab", { name: "drop" })).toHaveAttribute("aria-selected", "true");

  await dialog.getByRole("combobox", { name: "Who" }).click();
  await page.getByRole("option", { name: "Docker network" }).click();
  await dialog.getByRole("tab", { name: "only" }).click();
  await dialog.getByRole("combobox", { name: "Name" }).click();
  await page.getByRole("option", { name: /^bridge/ }).click();
  await expect(page.getByRole("listbox")).toHaveCount(0);
  await save.click();
  await expect(
    page.getByRole("row").filter({ hasText: "10.1.2.3" }).getByText("only"),
  ).toBeVisible();
});

test("panel access: Settings shows the sources, the firewall panel row edits them", async ({
  page,
}) => {
  await page.goto("/firewall#panel");
  await expect(page).toHaveURL(/\/settings#panel$/);
  await expect(page.getByText("Every address (with the password and 2FA)")).toBeVisible();
  await page.getByRole("link", { name: "Change in the firewall" }).click();
  const sheet = modal(page, { name: /^Access:/ });
  const sources = sheet.getByRole("combobox", { name: "Allowed sources" });
  await sources.pressSequentially("203.0.113.7");
  await sources.press("Enter");
  await expect(sheet.locator("[data-slot=tags-input-item]").getByText("203.0.113.7")).toBeVisible();
  await sheet.getByRole("button", { name: /^Add my address/ }).click();
  await sheet.getByRole("button", { name: "Add to draft" }).click();
  await expect(sheet).toBeHidden();
  await applyAndConfirm(page, "203.0.113.7");

  await page.goto("/settings#panel");
  await expect(page.getByText("203.0.113.7")).toBeVisible();
  await expect(page.getByText("Every address (with the password and 2FA)")).toHaveCount(0);
  await page.getByRole("link", { name: "Change in the firewall" }).click();
  const again = modal(page, { name: /^Access:/ });
  await again.getByRole("button", { name: "Open to everyone" }).click();
  await expect(again).toBeHidden();
  await applyAndConfirm(page);
  await page.goto("/settings#panel");
  await expect(page.getByText("Every address (with the password and 2FA)")).toBeVisible();
});

test("fail2ban: a ban shows under Addresses and lifts from there", async ({ page }) => {
  const ip = "203.0.113.77";
  test.setTimeout(180_000);
  const api = "--unix-socket /run/ingrest/ingrest.sock http://x/api/v1";
  const { job_id } = JSON.parse(onHost(`curl -s -X POST ${api}/fail2ban/install`));
  const state = () => JSON.parse(onHost(`curl -s ${api}/jobs/${job_id}`)).status;
  await expect.poll(state, { timeout: 150_000 }).toBe("succeeded");
  expect(onHost("fail2ban-client status sshd")).toContain("Banned IP list");
  onHost(`fail2ban-client set sshd banip ${ip}`);
  await page.goto("/firewall#addresses");
  const row = page.getByRole("row").filter({ hasText: ip });
  await expect(row.getByText("SSH only")).toBeVisible();
  await row.getByRole("button", { name: "Unban" }).click();
  await expect(row).toHaveCount(0);
  expect(onHost(`fail2ban-client get sshd banip`)).not.toContain(ip);
  await page.goto("/firewall#fail2ban");
  await expect(page.getByText("Never ban", { exact: true })).toHaveCount(0);
  onHost(
    "DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=120 purge -y -qq fail2ban >/dev/null 2>&1",
  );
});

test("firewall: the order explains what an address gets", async ({ page }) => {
  await page.goto("/firewall");
  allow(page, /firewall\/trace/);
  const sheet = modal(page, { name: "Order of checks" });
  const open = () => page.getByRole("button", { name: "Check address" }).click();
  const check = sheet.getByRole("button", { name: "Check", exact: true });

  await open();
  await sheet.getByLabel("Address").fill("not an address");
  await check.click();
  await expect(sheet.getByText("IP address expected").first()).toBeVisible();

  await sheet.getByLabel("Address").fill("203.0.113.5");
  await check.click();
  await expect(sheet.getByText("The firewall is off for this traffic")).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(sheet).toBeHidden();

  const comment = unique("order");
  await setEnabled(page, true);
  await addRule(page, 18096, comment);
  await applyAndConfirm(page);

  await open();
  await sheet.getByLabel("Address").fill("203.0.113.5");
  await check.click();
  await expect(sheet.getByText("Passes", { exact: true })).toBeVisible();
  await sheet.getByLabel("Port", { exact: true }).fill("18096");
  await check.click();
  await expect(sheet.getByText("Dropped", { exact: true }).first()).toBeVisible();
  await expect(sheet.getByText(comment)).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(sheet).toBeHidden();

  await page
    .getByRole("row")
    .filter({ hasText: comment })
    .getByRole("button", { name: "Delete" })
    .click();
  await setEnabled(page, false);
  await applyAndConfirm(page);

  await open();
  await sheet.getByRole("link", { name: /Bans/ }).click();
  await expect(sheet).toBeHidden();
  await expect(page).toHaveURL(/#addresses$/);
});
