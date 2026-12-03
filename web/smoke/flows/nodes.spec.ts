import { env } from "node:process";
import {
  addSite,
  allow,
  expect,
  onHost,
  onSecondHost,
  type Page,
  removeSite,
  test,
  unique,
} from "../lib";

const node = env.INGREST_NODE2 ?? "second";
const cut =
  "nft add table inet vmcut && nft 'add chain inet vmcut out { type filter hook output priority -10; }' && nft add rule inet vmcut out tcp dport 42010 drop";
const heal = "nft delete table inet vmcut 2>/dev/null || true";

function row(page: Page, text: string) {
  return page.getByRole("row").filter({ hasText: text });
}

function switcher(page: Page, name: string) {
  return page.getByRole("button", { name, exact: true });
}

async function switchTo(page: Page, from: string, to: string) {
  await switcher(page, from).click();
  await page.getByRole("menuitem").filter({ hasText: to }).click();
  await expect(switcher(page, to)).toBeVisible();
}

test.skip(!env.INGREST_HOST2, "needs a second node: set VM_HOST2");

test.afterEach(() => {
  onSecondHost(`${heal}; systemctl start ingrest`);
});

test("nodes: switching, data of the other node, losing the node", async ({ page }) => {
  test.setTimeout(300_000);
  const local = onHost("hostname");
  const domain = `${unique("far")}.test.lan`;

  await page.goto("/sites");
  await expect(switcher(page, local)).toBeVisible();
  await switchTo(page, local, node);
  await page.reload();
  await expect(switcher(page, node)).toBeVisible();

  const site = await addSite(page, domain, "Static files");
  expect(onSecondHost(`ls /srv/sites | grep -c ${site.name} || true`)).toBe("1");
  expect(onHost(`ls /srv/sites | grep -c ${site.name} || true`)).toBe("0");
  await page.goto("/sites");
  await expect(page.getByRole("main").getByText(domain).first()).toBeVisible();

  await switchTo(page, node, local);
  await page.goto("/sites");
  await expect(page.getByRole("button", { name: "Add site" }).first()).toBeVisible();
  await expect(page.getByRole("main").getByText(domain)).toHaveCount(0);

  await page.goto("/nodes");
  await expect(row(page, node).getByText(/^Online/)).toBeVisible();
  await row(page, node).getByRole("button", { name: "Open" }).click();
  await expect(switcher(page, node)).toBeVisible();
  await page.goto("/sites");
  await expect(page.getByRole("main").getByText(domain).first()).toBeVisible();

  allow(page, /^50[234] [A-Z]+ \/api\/v1\//);
  allow(page, /^console: WebSocket connection to .*\/api\/v1\/ws\?node=/);
  onSecondHost(cut);
  await page.reload();
  await expect(page.getByRole("main").getByRole("alert").first()).toBeVisible({ timeout: 45_000 });
  await expect(page.getByRole("main").getByText(domain)).toHaveCount(0);

  await switcher(page, node).click();
  const local2 = page.getByRole("menuitem").filter({ hasText: local });
  await expect(local2).toBeVisible();
  await expect(page.getByRole("menuitem").filter({ hasText: node })).toBeVisible();
  await local2.click();
  await page.goto("/nodes");
  await expect(row(page, node).getByText("Offline")).toBeVisible({ timeout: 45_000 });
  await page.goto("/sites");
  await expect(page.getByRole("button", { name: "Add site" }).first()).toBeVisible();

  onSecondHost(heal);
  await expect(async () => {
    await page.goto("/nodes");
    await expect(row(page, node).getByText(/^Online/)).toBeVisible({ timeout: 3000 });
  }).toPass({ timeout: 150_000 });

  await switchTo(page, local, node);
  await page.goto("/sites");
  await expect(page.getByRole("main").getByText(domain).first()).toBeVisible();
  await removeSite(page, site);
  await page.goto("/sites");
  await expect(page.getByRole("main").getByText(domain)).toHaveCount(0);
  expect(
    onSecondHost(`ls /opt/ingrest/edge/conf/current/http.d | grep -c ${site.name} || true`),
  ).toBe("0");
  await switchTo(page, node, local);
});
