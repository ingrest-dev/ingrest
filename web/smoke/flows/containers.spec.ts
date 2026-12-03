import { allow, confirm, expect, failNext, modal, onHost, type Page, test, unique } from "../lib";

const image = "busybox:1.37.0";

interface Inspect {
  Config: { Cmd: string[]; Env: string[] };
  HostConfig: { PortBindings: unknown; RestartPolicy: { Name: string }; Memory: number };
  Mounts: { Name?: string; Destination: string }[];
}

function inspect(name: string) {
  return (JSON.parse(onHost(`docker inspect ${name}`)) as Inspect[])[0]!;
}

function idOf(name: string) {
  return onHost(`docker inspect --format '{{.Id}}' ${name}`);
}

function stateOf(name: string) {
  return onHost(`docker inspect --format '{{.State.Status}}' ${name}`);
}

function exists(name: string) {
  return onHost(`docker ps -a --filter name=^${name}$ --format '{{.Names}}'`);
}

function action(name: string, verb: string) {
  return new RegExp(`/api/v1/containers/${idOf(name)}/${verb}$`);
}

function row(page: Page, name: string) {
  return page.getByRole("row").filter({ has: page.getByRole("button", { name, exact: true }) });
}

async function recreate(page: Page, name: string) {
  await page.goto(`/containers?c=${name}`);
  await modal(page).getByRole("button", { name: "Recreate" }).click();
  await expect(modal(page).locator("#ctr-image")).toHaveValue(image);
}

async function expectForm(page: Page, name: string) {
  await expect(page.locator("#ctr-name")).toHaveValue(name);
  await expect(page.locator("#ctr-image")).toHaveValue(image);
  await expect(page.locator("#ctr-cmd")).toHaveValue("httpd -f -p 8080 -h /data");
  await expect(page.getByLabel("host (empty — not published)")).toHaveValue("18090");
  await expect(page.getByLabel("container port")).toHaveValue("8080");
  await expect(page.getByLabel("variable name").first()).toHaveValue("GREETING");
  await expect(page.getByLabel("variable value").first()).toHaveValue('hello "big" world');
  await expect(page.getByLabel("variable name").nth(1)).toHaveValue("API_SECRET");
  await expect(page.getByLabel("volume name or /path")).toHaveValue(`${name}-data`);
  await expect(page.getByLabel("path in the container")).toHaveValue("/data");
}

function expectKept(name: string) {
  const c = inspect(name);
  expect(c.Config.Cmd).toEqual(["httpd", "-f", "-p", "8080", "-h", "/data"]);
  expect(c.Config.Env).toEqual(
    expect.arrayContaining(['GREETING=hello "big" world', "API_SECRET=s3cr3t value"]),
  );
  expect(c.HostConfig.PortBindings).toMatchObject({ "8080/tcp": [{ HostPort: "18090" }] });
  expect(c.HostConfig.RestartPolicy.Name).toBe("unless-stopped");
  expect(c.Mounts).toEqual([
    expect.objectContaining({ Name: `${name}-data`, Destination: "/data" }),
  ]);
}

test("containers: ports, volumes, env survive replace", async ({ page }) => {
  const name = unique("ctr");

  await page.goto("/containers");
  await page.getByRole("button", { name: "Create container" }).click();
  const sheet = modal(page);
  await page.locator("#ctr-image").fill(image);
  await page.locator("#ctr-name").fill(name);
  await page.getByLabel("host (empty — not published)").fill("18090");
  await page.getByLabel("container port").fill("8080");
  await page.getByLabel("variable name").fill("GREETING");
  await page.getByLabel("variable value").fill('hello "big" world');
  await sheet.getByRole("button", { name: "Variable" }).click();
  await page.getByLabel("variable name").nth(1).fill("API_SECRET");
  await page.getByLabel("variable value").nth(1).fill("s3cr3t value");
  await page.getByLabel("Secret (stored encrypted)").nth(1).click();
  await page.getByLabel("volume name or /path").fill(`${name}-data`);
  await page.getByLabel("path in the container").fill("/data");
  await page.locator("#ctr-cmd").fill("httpd -f -p 8080 -h /data");

  await failNext(page, "POST", "/containers");
  await sheet.getByRole("button", { name: "Create and start" }).click();
  await expect(sheet.getByText("injected failure")).toBeVisible();
  await expectForm(page, name);
  await sheet.getByRole("button", { name: "Create and start" }).click();
  await page.waitForURL(new RegExp(`c=${name}`));
  expectKept(name);
  onHost(`docker exec ${name} sh -c 'echo marker > /data/index.html'`);
  await expect.poll(() => onHost(`curl -s 127.0.0.1:18090/`)).toBe("marker");

  await page.goto("/containers");
  await expect(row(page, name).getByText("Running")).toBeVisible();
  await expect(row(page, name).getByText(/18090/)).toBeVisible();

  await recreate(page, name);
  await expectForm(page, name);
  await page.keyboard.press("Escape");
  await expect(page.locator("#ctr-image")).toBeHidden();

  allow(page, new RegExp(`^404 GET /api/v1/containers/${name}$`));
  const before = idOf(name);
  await recreate(page, name);
  await page.getByRole("button", { name: "Recreate" }).last().click();
  await expect(page.getByText(`Recreate ${name}`)).toBeHidden({ timeout: 30_000 });
  await expect(modal(page).getByRole("button", { name: "Recreate" })).toBeVisible();
  expect(idOf(name)).not.toBe(before);
  expectKept(name);
  await expect.poll(() => onHost(`curl -s 127.0.0.1:18090/`)).toBe("marker");

  await recreate(page, name);
  await page.locator("#ctr-mem").fill("64m");
  await failNext(page, "PUT", new RegExp(`/api/v1/containers/[0-9a-f]+$`));
  await page.getByRole("button", { name: "Recreate" }).last().click();
  await expect(page.getByText("injected failure")).toBeVisible();
  await expect(page.locator("#ctr-mem")).toHaveValue("64m");
  await expectForm(page, name);
  await page.getByRole("button", { name: "Recreate" }).last().click();
  await expect(page.getByText(`Recreate ${name}`)).toBeHidden({ timeout: 30_000 });
  expect(inspect(name).HostConfig.Memory).toBe(64 * 1024 * 1024);
  expectKept(name);

  await page.goto("/containers");
  await row(page, name).getByRole("button", { name: "Actions" }).click();
  await page.getByRole("menuitem", { name: "Delete" }).click();
  await page.getByRole("alertdialog").getByRole("checkbox").click();
  await confirm(page, "Delete");
  await expect(row(page, name)).toHaveCount(0);
  expect(exists(name)).toBe("");
  expect(onHost(`docker volume ls -q --filter name=^${name}-data$`)).toBe(`${name}-data`);
  onHost(`docker volume rm ${name}-data`);
});

test("containers: bulk action names the item that failed", async ({ page }) => {
  const a = unique("bulk-a");
  const b = unique("bulk-b");
  onHost(
    [a, b].map((n) => `docker run -d --stop-timeout 1 --name ${n} ${image} sleep 600`).join("\n"),
  );

  await page.goto("/containers");
  await page.getByLabel(a, { exact: true }).click();
  await page.getByLabel(b, { exact: true }).click();
  await expect(page.getByText("Selected: 2")).toBeVisible();

  await failNext(page, "POST", action(a, "stop"));
  await page.getByRole("button", { name: "Stop" }).click();
  await expect(page.getByText(`${a}: injected failure`)).toBeVisible();
  await expect(page.getByText(`Stopped: ${b}`)).toBeVisible();
  await expect(page.getByLabel(a, { exact: true })).toBeChecked();
  await expect(page.getByLabel(b, { exact: true })).not.toBeChecked();
  await expect(page.getByText("Selected: 1")).toBeVisible();
  await expect(row(page, b).getByText(/^(Stopped|Killed|Finished)/)).toBeVisible();
  await expect(row(page, a).getByText("Running")).toBeVisible();
  expect(stateOf(a)).toBe("running");
  expect(stateOf(b)).toBe("exited");

  await page.getByRole("button", { name: "Stop" }).click();
  await expect(page.getByText(`Stopped: ${a}`)).toBeVisible();
  await expect(page.getByText(/^Selected:/)).toHaveCount(0);
  await expect(row(page, a).getByText(/^(Stopped|Killed|Finished)/)).toBeVisible();
  expect(stateOf(a)).toBe("exited");

  await page.getByLabel(a, { exact: true }).click();
  await page.getByLabel(b, { exact: true }).click();
  await failNext(page, "DELETE", new RegExp(`/api/v1/containers/${idOf(b)}(\\?.*)?$`));
  await page.getByRole("button", { name: "Delete" }).click();
  const dialog = page.getByRole("alertdialog");
  await dialog.getByRole("button", { name: "Delete" }).click();
  await expect(dialog.getByText("injected failure")).toContainText(b);
  await expect(dialog.getByRole("heading")).toContainText(b);
  expect(exists(a)).toBe("");
  expect(exists(b)).toBe(b);
  await expect(page.getByText("Selected: 1")).toBeVisible();
  await confirm(page, "Delete");
  await expect(row(page, b)).toHaveCount(0);
  await expect(page.getByText(/^Selected:/)).toHaveCount(0);
  expect(exists(b)).toBe("");
});
