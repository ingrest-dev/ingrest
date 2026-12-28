import {
  allow,
  code,
  expect,
  failNext,
  jobDone,
  modal,
  onHost,
  type Page,
  setCode,
  test,
  unique,
} from "../lib";

const compose = (port: number) => `services:
  web:
    image: busybox:1.37.0
    init: true
    stop_grace_period: 1s
    command: httpd -f -p 8080 -h /tmp
    environment:
      GREETING: \${GREETING}
    ports:
      - "127.0.0.1:${port}:8080"
`;

function service(name: string, format: string) {
  return onHost(
    `docker ps --filter label=com.docker.compose.project=${name} --format '{{.ID}}' | xargs -r docker inspect --format '${format}'`,
  );
}

function running(name: string) {
  return onHost(`docker ps -q --filter label=com.docker.compose.project=${name}`);
}

async function openFile(page: Page, tab: string) {
  await page.getByRole("tab", { name: tab, exact: true }).click();
  await expect(page.locator(".cm-content")).toBeVisible();
}

test("stacks: plan, apply, edit compose and env, delete", async ({ page }) => {
  const name = unique("stack");

  await page.goto("/stacks");
  await page.getByRole("button", { name: "New stack" }).click();
  const sheet = modal(page);
  await page.locator("#stack-name").fill(name);
  await setCode(page, compose(18091), sheet);
  await setCode(page, 'GREETING="hello big world"', sheet.locator(".cm-editor").nth(1));

  await failNext(page, "POST", "/stacks");
  await sheet.getByRole("button", { name: "Create and start" }).click();
  await expect(sheet.getByText("injected failure")).toBeVisible();
  await expect(page.locator("#stack-name")).toHaveValue(name);
  expect(await code(page, sheet)).toContain("127.0.0.1:18091:8080");
  await sheet.getByRole("button", { name: "Create and start" }).click();
  await jobDone(sheet);
  expect(service(name, "{{.State.Status}}")).toBe("running");
  await sheet.getByRole("button", { name: "Close" }).first().click();

  await page.waitForURL(/[?&]s=/);
  const url = page.url();
  await expect(page.getByRole("heading", { name })).toBeVisible();
  expect(service(name, "{{json .Config.Env}}")).toContain("GREETING=hello big world");
  await page.goto("/stacks");
  await expect(page.getByRole("main").getByText(name).first()).toBeVisible();
  await page.goto(url);

  await openFile(page, "compose.yml");
  await setCode(page, compose(18092));
  await openFile(page, ".env");
  await setCode(page, 'GREETING="changed value"');
  await page.getByRole("button", { name: "Plan and apply" }).click();
  const dialog = modal(page, { name: `Apply ${name}` });
  await expect(dialog.getByText("recreate")).toBeVisible();

  await failNext(page, "POST", /\/api\/v1\/stacks\/[0-9a-f-]+\/apply$/);
  await dialog.getByRole("button", { name: "Apply" }).click();
  await expect(dialog.getByText("injected failure")).toBeVisible();
  await dialog.getByRole("button", { name: "Cancel" }).click();
  expect(await code(page)).toContain("changed value");
  await openFile(page, "compose.yml");
  expect(await code(page)).toContain("18092");

  await page.getByRole("button", { name: "Plan and apply" }).click();
  await dialog.getByRole("button", { name: "Apply" }).click();
  await jobDone(dialog);
  await dialog.getByRole("button", { name: "Close" }).first().click();
  expect(service(name, "{{json .Config.Env}}")).toContain("GREETING=changed value");
  expect(
    onHost(`docker ps --filter label=com.docker.compose.project=${name} --format '{{.Ports}}'`),
  ).toContain("18092");

  await page.reload();
  await expect(page.getByRole("heading", { name })).toBeVisible();
  await openFile(page, "compose.yml");
  expect(await code(page)).toContain("18092");
  await openFile(page, ".env");
  expect(await code(page)).toContain("changed value");
  await expect(page.getByText("no changes")).toBeVisible();
  await expect(page.getByRole("button", { name: "Reset" })).toHaveCount(0);

  const before = service(name, "{{.Id}}");
  await page.getByRole("button", { name: "Plan and apply" }).click();
  await expect(
    dialog.getByText("Files are unchanged: only docker compose up will run."),
  ).toBeVisible();
  await dialog.getByRole("button", { name: "Apply" }).click();
  await jobDone(dialog);
  await dialog.getByRole("button", { name: "Close" }).first().click();
  expect(service(name, "{{.Id}}")).toBe(before);

  await page.getByRole("button", { name: "Actions" }).click();
  await page.getByRole("menuitem", { name: "Delete stack" }).click();
  const ask = page.getByRole("alertdialog");
  await ask.getByRole("textbox").fill(name);
  await ask.getByRole("checkbox").nth(1).click();
  await failNext(page, "DELETE", /\/api\/v1\/stacks\/[0-9a-f-]+(\?.*)?$/);
  await ask.getByRole("button", { name: "Delete", exact: false }).click();
  await expect(ask.getByText("injected failure")).toBeVisible();
  allow(page, /^404 GET \/api\/v1\/stacks\/[0-9a-f-]+(\/.*)?$/);
  await ask.getByRole("button", { name: "Delete", exact: false }).click();
  await expect(ask).toBeHidden();
  await expect(page.getByRole("main").getByText(name)).toHaveCount(0, { timeout: 30_000 });
  await expect.poll(() => running(name), { timeout: 30_000 }).toBe("");
  await expect.poll(() => onHost(`ls /srv/stacks | grep -c ${name} || true`)).toBe("0");
});

test("stacks: a volume folder belongs to the service user", async ({ page }) => {
  const name = unique("stack");
  const writer = (user: number) => `services:
  writer:
    image: busybox:1.37.0
    init: true
    stop_grace_period: 1s
    user: "${user}"
    command: ["sh", "-c", "echo written > /data/out && exec sleep 600"]
    volumes:
      - ./data:/data
`;
  await page.goto("/stacks");
  await page.getByRole("button", { name: "New stack" }).click();
  const sheet = modal(page);
  await page.locator("#stack-name").fill(name);
  await setCode(page, writer(1000), sheet);
  await sheet.getByRole("button", { name: "Create and start" }).click();
  await jobDone(sheet);
  await sheet.getByRole("button", { name: "Close" }).first().click();
  await page.waitForURL(/[?&]s=/);
  await expect.poll(() => onHost(`cat /srv/stacks/${name}/data/out || true`)).toContain("written");
  expect(onHost(`stat -c %u /srv/stacks/${name}/data`).trim()).toBe("1000");

  await openFile(page, "compose.yml");
  await setCode(page, writer(1001));
  await page.getByRole("button", { name: "Plan and apply" }).click();
  const dialog = modal(page, { name: `Apply ${name}` });
  await expect(dialog.getByText("Volume folders get the service user as owner")).toBeVisible();
  await expect(dialog.getByText("1001:1001")).toBeVisible();
  await dialog.getByRole("button", { name: "Apply" }).click();
  await jobDone(dialog);
  await dialog.getByRole("button", { name: "Close" }).first().click();
  expect(onHost(`stat -c %u /srv/stacks/${name}/data/out`).trim()).toBe("1001");

  await page.getByRole("button", { name: "Actions" }).click();
  await page.getByRole("menuitem", { name: "Delete stack" }).click();
  const ask = page.getByRole("alertdialog");
  await ask.getByRole("textbox").fill(name);
  await ask.getByRole("checkbox").nth(1).click();
  allow(page, /^404 GET \/api\/v1\/stacks\/[0-9a-f-]+(\/.*)?$/);
  await ask.getByRole("button", { name: "Delete", exact: false }).click();
  await expect.poll(() => running(name), { timeout: 30_000 }).toBe("");
});
