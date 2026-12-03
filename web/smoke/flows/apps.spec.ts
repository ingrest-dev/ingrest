import {
  confirm,
  expect,
  failNext,
  modal,
  onHost,
  type Page,
  test,
  unique,
  waitJobs,
} from "../lib";

const dockerfile = `FROM busybox:1.37.0
COPY index.html /www/index.html
CMD ["httpd", "-f", "-v", "-p", "8080", "-h", "/www"]
`;

function forgejo(path: string, body: string) {
  return `curl -fsS -X POST -H "Authorization: token $(cat /opt/forgejo/etc/vm-token)" -H 'Content-Type: application/json' -d '${body}' http://127.0.0.1:3000/api/v1${path}`;
}

function commit(name: string, version: string) {
  return `cd /root/repos/${name}
echo ${version} > index.html
git add -A
git -c user.name=vm -c user.email=vm@test.lan commit -q -m ${version}
git push -q origin main`;
}

function newRepo(name: string) {
  onHost(`${forgejo("/user/repos", `{"name":"${name}","default_branch":"main"}`)} >/dev/null
mkdir -p /root/repos/${name}
cd /root/repos/${name}
git init -q -b main
git remote add origin http://vm:vm-forgejo-password-1@127.0.0.1:3000/vm/${name}.git
cat > Dockerfile <<'EOF'
${dockerfile}EOF
${commit(name, "app-v1")}`);
}

function served(domain: string) {
  return onHost(`curl -s -H 'Host: ${domain}' http://127.0.0.1/`);
}

function section(page: Page, name: string) {
  return page
    .getByRole("main")
    .locator("nav")
    .getByRole("button", { name: new RegExp(`^${name}`) });
}

async function waitCurrent(page: Page, seq: number) {
  await section(page, "Releases").click();
  const row = page.getByRole("main").locator("div", { hasText: new RegExp(`current\\s*#${seq}`) });
  await expect(row.first()).toBeVisible({ timeout: 90_000 });
  await expect(page.getByRole("button", { name: "Deploy" })).toBeEnabled({ timeout: 90_000 });
}

function containerEnv(name: string) {
  return onHost(
    `docker ps --filter name=^${name}- --format '{{.Names}}' | head -1 | xargs docker inspect --format '{{json .Config.Env}}'`,
  );
}

test("apps: create, deploy, env, rollback, delete", async ({ page }) => {
  const name = unique("app");
  const domain = `${name}.test.lan`;
  const url = `ssh://git@127.0.0.1:2222/vm/${name}.git`;
  newRepo(name);

  await page.goto("/deploy");
  await page.getByRole("button", { name: "New app" }).first().click();
  await page.getByRole("radio", { name: /Gitea/ }).click();
  await page.locator("#app-url").fill(url);
  const sheet = modal(page);
  const key = sheet.locator("input[readonly]");
  await expect(key).toHaveValue(/^ssh-/);
  onHost(
    forgejo(
      `/repos/vm/${name}/keys`,
      JSON.stringify({ title: "panel", key: await key.inputValue(), read_only: true }),
    ) + " >/dev/null",
  );
  await sheet.getByRole("button", { name: "Next" }).click();
  await expect(sheet.getByText(/Dockerfile/).first()).toBeVisible();
  await sheet.getByRole("button", { name: "Next" }).click();
  await page.locator("#app-port").fill("8080");
  await page.locator("#app-health").fill("/");
  await page.locator("#app-domain").fill(domain);
  await sheet.getByRole("button", { name: "Next" }).click();
  await page
    .locator("#app-env")
    .fill(
      `GREETING="hello big world"\nSINGLE='it "works"'\nPLAIN=a=b c\nSPACED=" padded "\nAPI_TOKEN=s3cr3t value`,
    );
  await expect(sheet.getByText("hello big world", { exact: true })).toBeVisible();

  await failNext(page, "POST", "/apps");
  await sheet.getByRole("button", { name: "Create and deploy" }).click();
  await expect(sheet.getByText("injected failure")).toBeVisible();
  await expect(page.locator("#app-env")).toHaveValue(/hello big world/);
  await sheet.getByRole("button", { name: "Create and deploy" }).click();
  await page.waitForURL(/\/deploy\/[0-9a-f-]+/);
  const detail = page.url().split("#")[0]!;

  await waitCurrent(page, 1);
  expect(served(domain)).toContain("app-v1");
  const running = JSON.parse(containerEnv(name)) as string[];
  expect(running).toEqual(
    expect.arrayContaining([
      "GREETING=hello big world",
      'SINGLE=it "works"',
      "PLAIN=a=b c",
      "SPACED= padded ",
      "API_TOKEN=s3cr3t value",
    ]),
  );

  await page.goto("/deploy");
  await expect(page.getByRole("main").getByText(name).first()).toBeVisible();
  await page.goto(detail);
  await expect(section(page, "Variables")).toHaveText(/Variables\s*5$/);
  const unsaved = page.getByText(/unsaved change/);

  await section(page, "Source").click();
  await expect(page.locator("#app-name")).toHaveValue(name);
  await expect(page.locator("#app-url")).toHaveValue(url);
  await section(page, "Run").click();
  await expect(page.locator("#app-port")).toHaveValue("8080");
  await section(page, "Domain").click();
  await expect(page.locator("#app-domain")).toHaveValue(domain);
  await section(page, "Variables").click();
  const main = page.getByRole("main");
  await expect(main.getByText("hello big world")).toBeVisible();
  await expect(main.getByText('it "works"')).toBeVisible();
  await expect(main.getByText("s3cr3t value")).toHaveCount(0);
  await expect(unsaved).toHaveCount(0);

  await page.getByRole("button", { name: "Variable", exact: true }).click();
  const dialog = modal(page);
  await page.locator("#env-key").fill("ADDED");
  await page.locator("#env-value").fill('two "quoted" words');
  await dialog.getByRole("button", { name: "Apply" }).click();
  await expect(dialog).toBeHidden();
  await expect(section(page, "Variables")).toHaveText(/Variables\s*6$/);
  await expect(unsaved).toHaveText(/^1 unsaved change$/);
  await failNext(page, "PUT", /\/api\/v1\/apps\/[0-9a-f-]+$/);
  await page.getByRole("button", { name: "Save", exact: true }).click();
  await expect(page.getByText("injected failure").first()).toBeVisible();
  await expect(unsaved).toBeVisible();
  await page.getByRole("button", { name: "Save", exact: true }).click();
  await expect(unsaved).toHaveCount(0);
  await page.reload();
  await expect(main.getByText('two "quoted" words')).toBeVisible();
  await section(page, "Releases").click();
  await expect(main.getByText(/#2/)).toHaveCount(0);

  onHost(commit(name, "app-v2"));
  await failNext(page, "POST", /\/api\/v1\/apps\/[0-9a-f-]+\/deploy$/);
  await page.getByRole("button", { name: "Deploy" }).click();
  await expect(page.getByText("injected failure").first()).toBeVisible();
  await page.getByRole("button", { name: "Deploy" }).click();
  await expect(page.getByRole("main").locator("nav button[aria-current=page]")).toHaveText(
    /^Build log/,
  );
  await waitCurrent(page, 2);
  expect(served(domain)).toContain("app-v2");
  expect(containerEnv(name)).toContain('ADDED=two \\"quoted\\" words');

  await page.getByRole("button", { name: "Roll back" }).click();
  await confirm(page, "Roll back");
  await waitCurrent(page, 3);
  await expect(page.getByRole("main").getByText("rollback", { exact: true })).toBeVisible();
  expect(served(domain)).toContain("app-v1");
  expect(containerEnv(name)).toContain("API_TOKEN=s3cr3t value");

  await page.getByRole("button", { name: "Actions" }).click();
  await page.getByRole("menuitem", { name: "Delete" }).click();
  const ask = page.getByRole("alertdialog").or(modal(page)).last();
  await ask.getByRole("textbox").fill(name);
  await failNext(page, "DELETE", /\/api\/v1\/apps\/[0-9a-f-]+(\?.*)?$/);
  await ask.getByRole("button", { name: "Delete" }).click();
  await expect(ask.getByText("injected failure")).toBeVisible();
  await confirm(page, "Delete", name);
  await page.waitForURL("**/deploy");
  await waitJobs(page);
  await expect(page.getByRole("main").getByText(name)).toHaveCount(0);
  await page.goto("/sites");
  await expect(page.getByRole("main").getByText(domain)).toHaveCount(0);
  await expect
    .poll(() => onHost(`docker ps -a --filter name=^${name}- --format '{{.Names}}'`), {
      timeout: 30_000,
    })
    .toBe("");
});
