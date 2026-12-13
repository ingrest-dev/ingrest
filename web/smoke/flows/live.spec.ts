import type { WebSocketRoute } from "@playwright/test";
import {
  allow,
  confirm,
  expect,
  jobDone,
  modal,
  onHost,
  type Page,
  setCode,
  settled,
  test,
  unique,
} from "../lib";

function row(page: Page, text: string) {
  return page.getByRole("row").filter({ hasText: text });
}

function sentFrames(page: Page) {
  const frames: string[] = [];
  page.on("websocket", (ws) => ws.on("framesent", (e) => frames.push(String(e.payload))));
  return frames;
}

async function mark(page: Page) {
  await page.evaluate(() => {
    document.documentElement.dataset.stay = "1";
  });
}

async function stayed(page: Page) {
  await expect(page.locator("html")).toHaveAttribute("data-stay", "1");
}

async function newJob(page: Page, name: string) {
  await page.getByRole("button", { name: "New job" }).first().click();
  const sheet = modal(page, { name: "New job" });
  await page.locator("#cron-name").fill(name);
  await page.locator("#cron-cmd").fill("true");
  await sheet.getByRole("button", { name: "Save" }).click();
  await expect(sheet).toBeHidden();
}

async function dropJob(page: Page, name: string) {
  await row(page, name).getByRole("cell").first().click();
  const detail = modal(page, { name });
  await detail.getByRole("button", { name: "Delete" }).click();
  await confirm(page, "Delete");
  await expect(detail).toBeHidden();
}

test("live: an edit in a second tab appears without reload", async ({ page, context }) => {
  const name = unique("tab");
  const renamed = `${name}-renamed`;
  const other = await context.newPage();
  await page.goto("/cron");
  await other.goto("/cron");
  await expect(page.getByRole("button", { name: "New job" }).first()).toBeVisible();
  await mark(page);

  await newJob(other, name);
  await expect(row(page, name)).toBeVisible();

  await row(other, name).getByRole("cell").first().click();
  const detail = modal(other, { name });
  await detail.getByRole("button", { name: "Edit" }).click();
  await other.locator("#cron-name").fill(renamed);
  await modal(other, { name: "Edit job" }).getByRole("button", { name: "Save" }).click();
  await expect(row(page, renamed)).toBeVisible();
  await other.keyboard.press("Escape");

  await other.reload();
  await dropJob(other, renamed);
  await expect(row(page, renamed)).toHaveCount(0);
  await stayed(page);
  await other.close();
});

test("live: job progress", async ({ page, context }) => {
  const name = unique("slow");
  const frames = sentFrames(page);
  const other = await context.newPage();
  await other.goto("/jobs");

  await page.goto("/stacks");
  await page.getByRole("button", { name: "New stack" }).click();
  const sheet = modal(page);
  await page.locator("#stack-name").fill(name);
  await setCode(
    page,
    `services:
  slow:
    image: busybox:1.37.0
    stop_grace_period: 8s
    command: sh -c "trap '' TERM; while true; do sleep 1; done"
`,
    sheet,
  );
  await sheet.getByRole("button", { name: "Create and start" }).click();
  await jobDone(sheet);
  await sheet.getByRole("button", { name: "Close" }).first().click();
  await expect(page.getByRole("heading", { name })).toBeVisible();

  const stack = page.url();
  await page.getByRole("button", { name: "Down" }).click();
  const ask = page.getByRole("alertdialog");
  await ask.getByRole("button", { name: "Down" }).click();
  await expect(ask).toBeHidden();
  await expect(row(other, "Running").first()).toBeVisible();

  const open = page.getByRole("link", { name: "Open" });
  await open.click();
  await page.waitForURL(/\/jobs\/[0-9a-f-]+/);
  const job = page.url().split("/").pop()!;
  await expect(page.getByText("Running", { exact: true })).toBeVisible();
  await expect.poll(() => frames.filter((f) => f.includes(`job:${job}`)).length).toBeGreaterThan(0);
  const log = page.locator("[data-slot=code-block-line]");
  await expect(log.filter({ hasText: /Stopping/ }).first()).toBeVisible();
  await expect(log.filter({ hasText: /Removed/ })).toHaveCount(0);
  await expect(log.filter({ hasText: /Removed/ }).first()).toBeVisible({ timeout: 20_000 });
  await expect(page.getByText("Succeeded", { exact: true })).toBeVisible({ timeout: 20_000 });
  await expect(page.getByRole("button", { name: "Cancel" })).toHaveCount(0);
  await expect(row(other, "Running")).toHaveCount(0);
  await other.close();

  await page.goto(stack);
  await page.getByRole("button", { name: "Actions" }).click();
  await page.getByRole("menuitem", { name: "Delete stack" }).click();
  allow(page, /^404 GET \/api\/v1\/stacks\/[0-9a-f-]+(\/.*)?$/);
  await ask.getByRole("textbox").fill(name);
  await ask.getByRole("button", { name: "Delete", exact: false }).click();
  await expect(ask).toBeHidden();
  await expect(page.getByRole("main").getByText(name)).toHaveCount(0, { timeout: 30_000 });
});

test("live: a dropped WebSocket reconnects and refreshes data", async ({ page, context }) => {
  const name = unique("drop");
  const sockets: WebSocketRoute[] = [];
  let down = false;
  let sent = 0;
  await page.routeWebSocket(/\/api\/v1\/ws/, (ws) => {
    if (down) {
      void ws.close();
      return;
    }
    const server = ws.connectToServer();
    ws.onMessage((message) => {
      sent++;
      server.send(message);
    });
    sockets.push(ws);
  });
  const other = await context.newPage();
  await other.goto("/cron");
  await page.goto("/cron");
  await expect(page.getByRole("button", { name: "New job" }).first()).toBeVisible();
  await expect.poll(() => sent).toBeGreaterThan(0);
  await mark(page);

  down = true;
  await sockets.at(-1)!.close();
  await newJob(other, name);
  await expect(row(other, name)).toBeVisible();
  await expect(row(page, name)).toHaveCount(0);

  down = false;
  await expect(row(page, name)).toBeVisible({ timeout: 20_000 });
  await stayed(page);

  await dropJob(other, name);
  await expect(row(page, name)).toHaveCount(0);
  await other.close();
});

test("live: a finished long job shows its whole log at once", async ({ page }) => {
  const name = unique("long");
  const dir = `/srv/${name}`;
  const total = 5100;
  onHost(`mkdir -p ${dir}/src
python3 -c "
import os
for i in range(${total}):
    os.symlink('/etc/hostname', '${dir}/src/l%05d' % i)
"
tar -C ${dir}/src -cf ${dir}/links.tar .
find ${dir}/src -delete`);

  await page.goto(`/files?path=${dir}`);
  await row(page, "links.tar").hover();
  await row(page, "links.tar").getByRole("button", { name: "Actions" }).click();
  await page.getByRole("menuitem", { name: "Extract" }).click();
  const dialog = modal(page, { name: "Extract links.tar" });
  await dialog.getByRole("button", { name: "Extract" }).click();
  await page.getByRole("button", { name: "Open job" }).click();
  await page.waitForURL(/\/jobs\/[0-9a-f-]+/);
  const url = page.url();
  const job = url.split("/").pop()!;
  await expect(page.getByText("Succeeded", { exact: true })).toBeVisible({ timeout: 60_000 });

  const frames = sentFrames(page);
  const pages: string[] = [];
  page.on("response", (r) => {
    if (r.url().includes(`/jobs/${job}/logs`)) pages.push(r.url());
  });
  await page.goto(url);
  const log = page.locator("[data-slot=code-block-line]");
  await expect(page.getByText("Succeeded", { exact: true })).toBeVisible();
  await expect(log).toHaveCount(5000);
  await expect(log.last()).toContainText(/Skipped \d+ entries/);
  await expect(log.first()).toContainText("skip link");
  expect(pages.length).toBeGreaterThan(1);
  expect(frames.filter((f) => f.includes('"op":"sub"')).length).toBeGreaterThan(0);
  expect(frames.filter((f) => f.includes(`job:${job}`))).toEqual([]);
  onHost(`find ${dir} -delete`);
});

test("live: a Panel change refreshes the open page", async ({ page, context }) => {
  const other = await context.newPage();
  await page.goto("/updates?settings=panel");
  await other.goto("/updates?settings=panel");
  const beta = page.getByRole("tab", { name: "Beta" });
  await expect(beta).toHaveAttribute("aria-selected", "false");
  await mark(page);

  await settled(other, /\/panel\/update$/, () => other.getByRole("tab", { name: "Beta" }).click());
  await expect(beta).toHaveAttribute("aria-selected", "true");

  await settled(other, /\/panel\/update$/, () =>
    other.getByRole("tab", { name: "Stable" }).click(),
  );
  await expect(page.getByRole("tab", { name: "Stable" })).toHaveAttribute("aria-selected", "true");
  await stayed(page);
  await other.close();
});

test("live: a fail2ban change refreshes the open page", async ({ page, context }) => {
  test.setTimeout(240_000);
  const other = await context.newPage();
  await other.goto("/firewall#fail2ban");
  await other.getByRole("button", { name: "Install fail2ban" }).click();
  await expect(other.getByRole("button", { name: "Stop" })).toBeVisible({ timeout: 180_000 });

  await page.goto("/firewall#fail2ban");
  await expect(page.getByRole("button", { name: "Stop" })).toBeVisible();
  await mark(page);

  await settled(other, /\/fail2ban\/service$/, () =>
    other.getByRole("button", { name: "Stop" }).click(),
  );
  await expect(page.getByRole("button", { name: "Start", exact: true })).toBeVisible({
    timeout: 4000,
  });
  await settled(other, /\/fail2ban\/service$/, () =>
    other.getByRole("button", { name: "Start", exact: true }).click(),
  );
  await expect(page.getByRole("button", { name: "Stop" })).toBeVisible({ timeout: 4000 });
  await stayed(page);
  await other.close();
  onHost(
    "DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=120 purge -y -qq fail2ban >/dev/null 2>&1",
  );
});
