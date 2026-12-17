import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import type { Site } from "@/api/gen";
import { render } from "../../../test/render";
import SiteEditPage from "@/pages/SiteEditPage";
import { clickStill } from "../../../test/clickStill";

const ID = "01960000-0000-7000-8000-0000000000c1";
const API_TEXT = "location /api/ {\n    proxy_pass http://web_app;\n}";

const site = {
  id: ID,
  node_id: "local",
  name: "web",
  type: "proxy",
  enabled: true,
  spec: {
    domains: ["web.test"],
    upstreams: [
      { name: "app", servers: [{ address: "127.0.0.1:8080" }] },
      { name: "app-r1", servers: [{ address: "127.0.0.1:9100" }] },
    ],
    proxy: { upstream: "app" },
    locations: [
      { path: "/api/", action: "proxy", upstream: "app" },
      { path: "/admin/", action: "inherit", access: { auth: true } },
      { path: "/hook/", action: "proxy", upstream: "app-r1", no_buffering: true },
    ],
    raw: "add_header X-Own 1;",
  },
  created_at: "2026-11-01T00:00:00Z",
  updated_at: "2026-11-01T00:00:00Z",
} as unknown as Site;

let current: Site = site;
let configGate: Promise<void> | null = null;
let puts: { dryRun: boolean; body: { match: string; path: string; text: string } }[] = [];

beforeEach(() => {
  current = site;
  puts = [];
  configGate = null;
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
    const path = url.pathname.replace(/^\/api\/v1/, "");
    if (input.method === "PUT" && path === `/sites/${ID}`)
      return Response.json(
        {
          status: 422,
          title: "Unprocessable Entity",
          errors: [
            { location: "body.spec.upstreams[0].servers[0].address", message: "bad address" },
          ],
        },
        { status: 422 },
      );
    if (input.method === "PUT" && path === `/sites/${ID}/routes/text`) {
      const dryRun = url.searchParams.get("dry_run") === "true";
      puts.push({ dryRun, body: await input.json() });
      return Response.json({
        changed: true,
        diff: "+    proxy_ssl_verify off;",
        site: dryRun ? undefined : { ...site, updated_at: "2026-11-02T00:00:00Z" },
      });
    }
    if (path === `/sites/${ID}`) return Response.json(current);
    if (path === "/sites") return Response.json({ items: [current] });
    if (path === "/certificates") return Response.json({ items: [] });
    if (path.endsWith("/config")) {
      if (configGate) await configGate;
      return Response.json({
        applied: true,
        content: "",
        drift: [],
        extra: [],
        path: "http.d/web.conf",
        generator_update: false,
        routes: [
          { match: "prefix", path: "/api/", text: API_TEXT },
          { match: "prefix", path: "/admin/", text: "location /admin/ {}" },
          { match: "prefix", path: "/hook/", text: "location /hook/ {}" },
        ],
      });
    }
    return Response.json({}, { status: 404 });
  });
});
afterEach(() => vi.unstubAllGlobals());

it("adds, views, rewrites by hand and deletes routes as one draft", async () => {
  await page.viewport(1440, 900);
  await using screen = await render(
    <div className="flex h-[900px] flex-col">
      <SiteEditPage id={ID} />
    </div>,
    { path: `/sites/${ID}#routes` },
  );
  const rows = () =>
    [...screen.container.querySelectorAll<HTMLElement>("[data-slot=row-button] .font-mono")].map(
      (r) => r.textContent,
    );
  const raw = () => screen.container.querySelector(".cm-content")?.textContent ?? "";
  const changes = () =>
    [...document.querySelectorAll("p,span")].find((e) => /^\d+ changes?$/.test(e.textContent ?? ""))
      ?.textContent;
  const menu = async (path: string, item: string) => {
    const row = [...screen.container.querySelectorAll<HTMLElement>("[data-slot=row-button]")].find(
      (r) => r.querySelector(".font-mono")?.textContent === path,
    )!;
    await page.elementLocator(row.parentElement!).getByRole("button", { name: "Actions" }).click();
    await clickStill(page.getByRole("menuitem", { name: item }));
  };

  await expect.poll(rows).toEqual(["/", "/api/", "/hook/"]);
  await expect.poll(raw).toContain("add_header X-Own 1;");
  await expect.element(screen.getByText("deploy", { exact: true })).toBeVisible();
  expect(changes()).toBeUndefined();

  await screen.getByRole("button", { name: "Route" }).click();
  await clickStill(page.getByRole("menuitem", { name: "Proxy" }));
  const sheet = page.getByRole("dialog", { name: "New proxy route" });
  await expect.element(sheet).toBeVisible();
  await sheet.getByLabelText("Path").fill("/v2/");
  await clickStill(sheet.getByRole("switch", { name: "HTTPS to the backend" }));
  await sheet.getByLabelText("Host header").fill("api.test");
  await clickStill(sheet.getByRole("switch", { name: "Drop the prefix" }));
  await clickStill(sheet.getByRole("button", { name: "Add" }));
  await expect.element(sheet).not.toBeInTheDocument();
  await expect.poll(rows).toEqual(["/", "/api/", "/hook/", "/v2/"]);
  await expect.element(screen.getByText("HTTPS", { exact: true })).toBeVisible();
  await expect.element(screen.getByText("no prefix", { exact: true })).toBeVisible();
  await expect.poll(changes).toBe("1 change");

  await page
    .elementLocator(
      [...screen.container.querySelectorAll<HTMLElement>("[data-slot=row-button]")].find(
        (r) => r.querySelector(".font-mono")?.textContent === "/api/",
      )!.parentElement!,
    )
    .getByRole("button", { name: "Config" })
    .click();
  const view = page.getByRole("dialog", { name: "location /api/" });
  await expect.element(view.getByText("proxy_pass http://web_app;")).toBeVisible();
  await clickStill(view.getByRole("button", { name: "Close" }).first());
  await expect.element(view).not.toBeInTheDocument();

  await menu("/api/", "Rewrite by hand");
  await expect.poll(rows).toEqual(["/", "/hook/", "/v2/"]);
  await expect.poll(raw).toContain("location /api/ {");
  expect(raw()).toContain("add_header X-Own 1;");
  await expect.poll(changes).toMatch(/changes$/);

  await menu("/v2/", "Delete");
  await expect.poll(rows).toEqual(["/", "/hook/"]);
  await expect.poll(changes).toMatch(/changes$/);

  await clickStill(screen.getByRole("button", { name: "Discard" }));
  await expect.poll(rows).toEqual(["/", "/api/", "/hook/"]);
  await expect.poll(raw).not.toContain("location /api/");
  expect(changes()).toBeUndefined();
});

it("fits the tuning labels inside the route sheet", async () => {
  await page.viewport(1440, 900);
  await using screen = await render(
    <div className="flex h-[900px] flex-col">
      <SiteEditPage id={ID} />
    </div>,
    { path: `/sites/${ID}#routes` },
  );
  await screen.getByRole("button", { name: /^\/api\// }).click();
  const sheet = page.getByRole("dialog", { name: "Proxy route" });
  await clickStill(sheet.getByRole("button", { name: "Body size, timeouts and cache" }));
  await expect.element(sheet.getByText("proxy_connect_timeout")).toBeVisible();
  const labels = [...document.querySelectorAll<HTMLElement>("label")].filter((l) =>
    /^proxy_/.test(l.textContent ?? ""),
  );
  expect(labels.length).toBe(4);
  expect(labels.filter((l) => l.scrollWidth > l.clientWidth).map((l) => l.textContent)).toEqual([]);
});

it("keeps deploy routes read-only and refuses rewriting an edited route", async () => {
  await page.viewport(1440, 900);
  await using screen = await render(
    <div className="flex h-[900px] flex-col">
      <SiteEditPage id={ID} />
    </div>,
    { path: `/sites/${ID}#routes` },
  );
  const row = (path: string) =>
    [...screen.container.querySelectorAll<HTMLElement>("[data-slot=row-button]")].find(
      (r) => r.querySelector(".font-mono")?.textContent === path,
    );
  await expect.poll(() => row("/hook/")).toBeTruthy();
  expect(row("/hook/")!.hasAttribute("disabled")).toBe(true);
  const hook = page.elementLocator(row("/hook/")!.parentElement!);
  expect(hook.getByRole("button", { name: "Actions" }).elements()).toHaveLength(0);
  expect(hook.getByRole("button", { name: "Edit" }).elements()).toHaveLength(0);
  await hook.getByRole("button", { name: "Config" }).click();
  const view = page.getByRole("dialog", { name: "location /hook/" });
  await expect.element(view.getByText("The block as the site file has it now.")).toBeVisible();
  expect(view.getByRole("button", { name: "Check and apply" }).elements()).toHaveLength(0);
  await clickStill(view.getByRole("button", { name: "Close" }).first());
  await expect.element(view).not.toBeInTheDocument();

  await page.elementLocator(row("/api/")!).click();
  const sheet = page.getByRole("dialog", { name: "Proxy route" });
  await sheet.getByLabelText("Path").fill("/api/v1/");
  await clickStill(sheet.getByRole("button", { name: "Done" }));
  await expect.element(sheet).not.toBeInTheDocument();
  await expect.poll(() => row("/api/v1/")).toBeTruthy();
  await page
    .elementLocator(row("/api/v1/")!.parentElement!)
    .getByRole("button", { name: "Actions" })
    .click();
  await expect
    .element(page.getByRole("menuitem", { name: "Rewrite by hand" }))
    .toHaveAttribute("data-disabled");
});

it("edits a route block in place and applies it", async () => {
  await page.viewport(1440, 900);
  await using screen = await render(
    <div className="flex h-[900px] flex-col">
      <SiteEditPage id={ID} />
    </div>,
    { path: `/sites/${ID}#routes` },
  );
  const apiRow = () =>
    page.elementLocator(
      [...screen.container.querySelectorAll<HTMLElement>("[data-slot=row-button]")].find(
        (r) => r.querySelector(".font-mono")?.textContent === "/api/",
      )!.parentElement!,
    );
  await expect
    .poll(() =>
      [...screen.container.querySelectorAll("[data-slot=row-button] .font-mono")].map(
        (e) => e.textContent,
      ),
    )
    .toContain("/api/");
  await apiRow().getByRole("button", { name: "Config" }).click();
  const view = page.getByRole("dialog", { name: "location /api/" });
  const check = view.getByRole("button", { name: "Check and apply" });
  const editor = () => document.querySelector<HTMLElement>("[role=dialog] .cm-content");
  await expect.poll(() => editor()?.textContent).toContain("proxy_pass http://web_app;");
  await expect.element(check).toBeDisabled();
  await clickStill(page.elementLocator(editor()!));
  await userEvent.keyboard("{Control+End}{ArrowUp}{End}{Enter}proxy_ssl_verify off;");
  await expect.element(check).toBeEnabled();
  await check.click();
  await expect.element(view.getByRole("button", { name: "Apply" })).toBeEnabled();
  expect(document.querySelector("[role=dialog] .cm-content")).toBeNull();
  expect(document.querySelector("[role=dialog]")?.textContent).toContain("proxy_ssl_verify off;");
  await clickStill(view.getByRole("button", { name: "Apply" }));
  await expect.element(view).not.toBeInTheDocument();
  expect(puts.map((p) => p.dryRun)).toEqual([true, false]);
  expect(puts[1].body).toMatchObject({ match: "prefix", path: "/api/" });
  expect(puts[1].body.text).toContain("proxy_ssl_verify off;");
  expect(puts[1].body.text).toContain("location /api/ {");

  await screen.getByRole("button", { name: "Route" }).click();
  await clickStill(page.getByRole("menuitem", { name: "Proxy" }));
  const sheet = page.getByRole("dialog", { name: "New proxy route" });
  await clickStill(sheet.getByRole("button", { name: "Add" }));
  await expect.element(sheet).not.toBeInTheDocument();
  await apiRow().getByRole("button", { name: "Config" }).click();
  await expect
    .element(
      view.getByText(
        "Apply or discard the pending changes on the other pages before editing the file.",
      ),
    )
    .toBeVisible();
  expect(view.getByRole("button", { name: "Check and apply" }).elements()).toHaveLength(0);
});

it("edits the site root and its shared servers from the routes page", async () => {
  await page.viewport(1440, 900);
  await using screen = await render(
    <div className="flex h-[900px] flex-col">
      <SiteEditPage id={ID} />
    </div>,
    { path: `/sites/${ID}#routes` },
  );
  const row = (path: string) =>
    [...screen.container.querySelectorAll<HTMLElement>("[data-slot=row-button]")].find(
      (r) => r.querySelector(".font-mono")?.textContent === path,
    );
  const summaryOf = (path: string) => row(path)?.querySelectorAll("span")[1]?.textContent;
  await expect.poll(() => summaryOf("/")).toBe("Proxy → app (127.0.0.1:8080)");

  await page.elementLocator(row("/")!).click();
  const sheet = page.getByRole("dialog", { name: "Site root" });
  await expect.element(sheet).toBeVisible();
  expect(sheet.getByLabelText("Path").elements()).toHaveLength(0);
  expect(sheet.getByRole("switch", { name: "Drop the prefix" }).elements()).toHaveLength(0);
  await clickStill(sheet.getByRole("switch", { name: "HTTPS to the backend" }));
  await clickStill(sheet.getByRole("button", { name: /Servers and balancing/ }));
  await expect
    .element(
      sheet.getByText(
        "Other routes use this backend too (1): server changes apply to them as well.",
      ),
    )
    .toBeVisible();
  const address = sheet.getByRole("textbox", { name: "Address" }).first();
  await address.fill("127.0.0.1:8081");
  await clickStill(sheet.getByRole("button", { name: "Done" }));
  await expect.element(sheet).not.toBeInTheDocument();
  await expect.poll(() => summaryOf("/")).toBe("Proxy → app (127.0.0.1:8081)");
  await expect.poll(() => summaryOf("/api/")).toBe("Proxy → app (127.0.0.1:8081)");
  await expect.element(screen.getByText("HTTPS", { exact: true })).toBeVisible();

  await page.elementLocator(row("/")!).click();
  const again = page.getByRole("dialog", { name: "Site root" });
  await clickStill(again.getByRole("combobox", { name: "Backend" }));
  await clickStill(page.getByRole("option", { name: "None: answer 404" }));
  expect(again.getByRole("switch", { name: "HTTPS to the backend" }).elements()).toHaveLength(0);
  await clickStill(again.getByRole("button", { name: "Done" }));
  await expect.poll(() => summaryOf("/")).toBe("None: answers 404");
  expect(screen.getByText("HTTPS", { exact: true }).elements()).toHaveLength(0);
});

it("adds a route with a new backend and changes the site type from the routes page", async () => {
  await page.viewport(1440, 900);
  await using screen = await render(
    <div className="flex h-[900px] flex-col">
      <SiteEditPage id={ID} />
    </div>,
    { path: `/sites/${ID}#routes` },
  );
  const row = (path: string) =>
    [...screen.container.querySelectorAll<HTMLElement>("[data-slot=row-button]")].find(
      (r) => r.querySelector(".font-mono")?.textContent === path,
    );
  const summaryOf = (path: string) => row(path)?.querySelectorAll("span")[1]?.textContent;
  const upstreams = () => {
    const dts = [...screen.container.querySelectorAll("dt")].map((d) => d.textContent ?? "");
    return dts.find((d) => d.startsWith("web_")) ?? "";
  };
  await expect.poll(() => summaryOf("/")).toBe("Proxy → app (127.0.0.1:8080)");
  await screen.getByRole("button", { name: "Variables and names" }).click();
  await expect.poll(upstreams).toBe("web_app, web_app-r1");

  await screen.getByRole("button", { name: "Route" }).click();
  await clickStill(page.getByRole("menuitem", { name: "Proxy" }));
  const fresh = page.getByRole("dialog", { name: "New proxy route" });
  await fresh.getByLabelText("Path").fill("/new/");
  await clickStill(fresh.getByRole("combobox", { name: "Backend" }));
  await clickStill(page.getByRole("option", { name: "New address" }));
  await fresh.getByLabelText("Address").fill("127.0.0.1:9200");
  await clickStill(fresh.getByRole("button", { name: "Add" }));
  await expect.poll(() => summaryOf("/new/")).toBe("Proxy → app3 (127.0.0.1:9200)");
  expect(upstreams()).toBe("web_app, web_app-r1, web_app3");
  await page
    .elementLocator(row("/new/")!.parentElement!)
    .getByRole("button", { name: "Actions" })
    .click();
  await clickStill(page.getByRole("menuitem", { name: "Delete" }));
  await expect.poll(() => row("/new/")).toBeUndefined();
  await expect.poll(upstreams).toBe("web_app, web_app-r1");

  await screen.getByRole("combobox", { name: "Site type" }).click();
  await clickStill(page.getByRole("option", { name: /Static/ }));
  const confirm = page.getByRole("alertdialog");
  if (confirm.elements().length) await confirm.getByRole("button", { name: /Change/ }).click();
  await expect.poll(() => summaryOf("/")).toBe("Site files");
});

it("switches what a static site answers for unknown paths from the routes page", async () => {
  current = {
    ...site,
    type: "static",
    spec: { ...site.spec, proxy: undefined, static: {} },
  } as Site;
  await page.viewport(1440, 900);
  await using screen = await render(
    <div className="flex h-[900px] flex-col">
      <SiteEditPage id={ID} />
    </div>,
    { path: `/sites/${ID}#routes` },
  );
  const row = (path: string) =>
    [...screen.container.querySelectorAll<HTMLElement>("[data-slot=row-button]")].find(
      (r) => r.querySelector(".font-mono")?.textContent === path,
    );
  const summaryOf = (path: string) => row(path)?.querySelectorAll("span")[1]?.textContent;
  await expect.poll(() => summaryOf("/")).toBe("Site files");
  const files = page.getByRole("dialog", { name: "Site root" });
  const badges = () =>
    ["SPA", "index.php"].filter((b) => screen.getByText(b, { exact: true }).elements().length);
  const fallback = async (option: RegExp) => {
    await page.elementLocator(row("/")!).click();
    await clickStill(files.getByRole("combobox", { name: "Unknown paths" }));
    await clickStill(page.getByRole("option", { name: option }));
    await clickStill(files.getByRole("button", { name: "Done" }));
    await expect.element(files).not.toBeInTheDocument();
  };

  await page.elementLocator(row("/")!).click();
  await clickStill(files.getByRole("combobox", { name: "Unknown paths" }));
  await expect
    .element(page.getByRole("option", { name: /index\.php/ }))
    .toHaveAttribute("aria-disabled", "true");
  expect(page.getByRole("option", { name: /index\.php/ }).element().textContent).toContain(
    "needs a PHP-FPM route",
  );
  await clickStill(page.getByRole("option", { name: /index\.html/ }));
  await clickStill(files.getByRole("button", { name: "Done" }));
  await expect.poll(badges).toEqual(["SPA"]);

  await screen.getByRole("button", { name: "Route" }).click();
  await clickStill(page.getByRole("menuitem", { name: "PHP-FPM" }));
  const php = page.getByRole("dialog", { name: "New PHP-FPM route" });
  await clickStill(php.getByRole("button", { name: "Add" }));
  await expect.poll(() => row("~ \\.php$")).toBeTruthy();
  expect(badges()).toEqual(["SPA"]);

  await fallback(/index\.php/);
  await expect.poll(badges).toEqual(["index.php"]);
  await page.elementLocator(row("/")!).click();
  await expect
    .element(files.getByText(/go to \/index\.php through the PHP-FPM route/))
    .toBeVisible();
  await clickStill(files.getByRole("button", { name: "Done" }));
  await expect.element(files).not.toBeInTheDocument();

  await fallback(/index\.html/);
  await expect.poll(badges).toEqual(["SPA"]);
  await fallback(/Not found/);
  await expect.poll(badges).toEqual([]);
});

it("shows backend errors on the rows that use the backend", async () => {
  await page.viewport(1440, 900);
  await using screen = await render(
    <div className="flex h-[900px] flex-col">
      <SiteEditPage id={ID} />
    </div>,
    { path: `/sites/${ID}#routes` },
  );
  const row = (path: string) =>
    [...screen.container.querySelectorAll<HTMLElement>("[data-slot=row-button]")].find(
      (r) => r.querySelector(".font-mono")?.textContent === path,
    );
  await expect.poll(() => row("/")).toBeTruthy();
  await page.elementLocator(row("/")!).click();
  const sheet = page.getByRole("dialog", { name: "Site root" });
  await clickStill(sheet.getByRole("switch", { name: "HTTPS to the backend" }));
  await clickStill(sheet.getByRole("button", { name: "Done" }));
  await expect.element(sheet).not.toBeInTheDocument();
  await clickStill(screen.getByRole("button", { name: "Check and apply" }));
  await expect.poll(() => row("/")?.textContent).toContain("bad address");
  expect(row("/api/")?.textContent).toContain("bad address");
  expect(row("/hook/")?.textContent).not.toContain("bad address");
});

it("loads the block text into a dialog opened before the config arrived", async () => {
  let release = () => {};
  configGate = new Promise<void>((r) => (release = r));
  await page.viewport(1440, 900);
  await using screen = await render(
    <div className="flex h-[900px] flex-col">
      <SiteEditPage id={ID} />
    </div>,
    { path: `/sites/${ID}#routes` },
  );
  const row = () =>
    [...screen.container.querySelectorAll<HTMLElement>("[data-slot=row-button]")].find(
      (r) => r.querySelector(".font-mono")?.textContent === "/api/",
    );
  await expect.poll(row).toBeTruthy();
  await page.elementLocator(row()!.parentElement!).getByRole("button", { name: "Config" }).click();
  const view = page.getByRole("dialog", { name: "location /api/" });
  await expect.element(view).toBeVisible();
  release();
  const editor = () => document.querySelector<HTMLElement>("[role=dialog] .cm-content");
  await expect.poll(() => editor()?.textContent).toContain("proxy_pass http://web_app;");
  await expect.element(view.getByRole("button", { name: "Check and apply" })).toBeDisabled();
});

it("shows the FastCGI keepalive field on PHP-FPM routes and the reuse switch on proxy ones", async () => {
  current = {
    ...site,
    spec: {
      ...site.spec,
      upstreams: [
        ...(site.spec.upstreams ?? []),
        { name: "php", servers: [{ address: "127.0.0.1:9000" }] },
      ],
      locations: [
        ...(site.spec.locations ?? []),
        { path: "/php/", action: "fastcgi", upstream: "php", script_root: "/srv/app" },
      ],
    },
  } as Site;
  await page.viewport(1440, 900);
  await using screen = await render(
    <div className="flex h-[900px] flex-col">
      <SiteEditPage id={ID} />
    </div>,
    { path: `/sites/${ID}#routes` },
  );
  const row = (path: string) =>
    [...screen.container.querySelectorAll<HTMLElement>("[data-slot=row-button]")].find(
      (r) => r.querySelector(".font-mono")?.textContent === path,
    );
  const servers = async (path: string, title: string) => {
    await expect.poll(() => row(path)).toBeTruthy();
    await page.elementLocator(row(path)!).click();
    const sheet = page.getByRole("dialog", { name: title });
    await expect.element(sheet).toBeVisible();
    await clickStill(sheet.getByRole("button", { name: /Servers and balancing/ }));
    return sheet;
  };

  const php = await servers("/php/", "PHP-FPM route");
  const field = php.getByRole("spinbutton", { name: "Idle connections per worker" });
  await expect.element(field).toBeVisible();
  expect(field.element().getAttribute("placeholder")).toBeNull();
  expect(php.getByRole("switch", { name: "Reuse connections" }).elements()).toHaveLength(0);
  await clickStill(php.getByRole("button", { name: "Cancel" }));
  await expect.element(php).not.toBeInTheDocument();

  const api = await servers("/api/", "Proxy route");
  await expect.element(api.getByRole("switch", { name: "Reuse connections" })).toBeChecked();
  expect(
    api
      .getByRole("spinbutton", { name: "Idle connections per worker" })
      .element()
      .getAttribute("placeholder"),
  ).toBe("32");
});
