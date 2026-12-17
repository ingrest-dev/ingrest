import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import type { Site } from "@/api/gen";
import { useRoute } from "@/lib/nav";
import { render } from "../../test/render";
import SiteEditPage from "./SiteEditPage";

const ID = "01960000-0000-7000-8000-0000000000b1";
const OTHER = "01960000-0000-7000-8000-0000000000b2";
const STREAM = "01960000-0000-7000-8000-0000000000b3";

function site(over: Partial<Site> & { id: string }): Site {
  return {
    node_id: "local",
    name: "web",
    type: "proxy",
    enabled: true,
    spec: {
      domains: ["web.test"],
      upstreams: [{ name: "app", servers: [{ address: "127.0.0.1:8080" }] }],
      proxy: { upstream: "app" },
    },
    created_at: "2026-11-01T00:00:00Z",
    updated_at: "2026-11-01T00:00:00Z",
    ...over,
  } as unknown as Site;
}

const sites = [
  site({ id: ID }),
  site({ id: OTHER, name: "blog", type: "static", spec: { domains: ["blog.test"] } }),
  site({
    id: STREAM,
    name: "tcp",
    type: "stream",
    spec: { domains: [], stream: { listen: 7000, upstream: "app" } } as unknown as Site["spec"],
  }),
];

beforeEach(() => {
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    const one = sites.find((s) => path === `/sites/${s.id}`);
    if (one) return Response.json(one);
    if (path === "/sites") return Response.json({ items: sites });
    if (path === "/certificates") return Response.json({ items: [] });
    if (path.endsWith("/config"))
      return Response.json({ applied: true, content: "", drift: [], path: "" });
    return Response.json({}, { status: 404 });
  });
});
afterEach(() => vi.unstubAllGlobals());

function Where() {
  return <output data-testid="where">{useRoute().fullPath}</output>;
}
function where() {
  return document.querySelector("[data-testid=where]")!.textContent;
}

async function open(id: string, hash: string) {
  await page.viewport(1440, 900);
  const screen = await render(
    <div className="flex h-[900px] flex-col">
      <Where />
      <SiteEditPage id={id} />
    </div>,
    { path: `/sites/${id}${hash}` },
  );
  await expect.element(screen.getByRole("navigation", { name: "Sections" })).toBeVisible();
  const nav = screen.getByRole("navigation", { name: "Sections" }).element() as HTMLElement;
  return {
    screen,
    nav,
    current: () => nav.querySelector("[aria-current=page]")?.getAttribute("data-key"),
    keys: () => [...nav.querySelectorAll<HTMLElement>("[data-key]")].map((b) => b.dataset.key),
    headings: () =>
      [...nav.querySelectorAll<HTMLElement>(":scope > span:not([aria-hidden])")].map(
        (h) => h.textContent,
      ),
  };
}

it("puts the site sections in a grouped column and keeps them in the hash", async () => {
  const { screen, nav, current, keys, headings } = await open(ID, "#general");
  await using _ = screen;
  const column = screen.container.querySelector<HTMLElement>("[data-slot=entity-column]")!;
  expect(column.getBoundingClientRect().width).toBe(248);
  expect(column.contains(nav)).toBe(true);
  expect(screen.getByRole("link", { name: "All sites" }).element().getAttribute("href")).toBe(
    "/sites",
  );
  await expect.element(screen.getByRole("heading", { level: 1, name: /web\.test/ })).toBeVisible();
  expect(current()).toBe("routes");
  expect(headings()).toEqual(["Activity", "Settings", "Files"]);
  expect(keys()).toEqual([
    "overview",
    "analytics",
    "recommendations",
    "logs",
    "domains",
    "routes",
    "performance",
    "security",
    "access",
    "tls",
    "headers",
    "config",
  ]);

  await screen.getByRole("button", { name: /^Performance/ }).click();
  await expect.poll(where).toBe(`/sites/${ID}#performance`);
  expect(current()).toBe("performance");
  await screen.getByRole("switch", { name: "Compression" }).click();
  const mark = () => nav.querySelector("[data-key=performance] .bg-warning");
  await expect.poll(mark).not.toBeNull();
  await expect.element(screen.getByText("1 change", { exact: true })).toBeVisible();

  await screen.getByRole("button", { name: /^Headers/ }).click();
  await expect.poll(where).toBe(`/sites/${ID}#headers`);
  expect(mark()).not.toBeNull();

  await screen.getByRole("button", { name: "Switch site" }).click();
  const items = page.getByRole("menuitem");
  await expect
    .poll(() => items.elements().map((i) => i.textContent?.replace(/\s+/g, " ")))
    .toEqual([
      expect.stringContaining("web.test"),
      expect.stringContaining("blog.test"),
      expect.stringContaining("tcp"),
    ]);
  await page.getByRole("menuitem", { name: /blog\.test/ }).click();
  const dialog = page.getByRole("alertdialog");
  await expect.element(dialog.getByText("Leave without applying?")).toBeVisible();
  await dialog.getByRole("button", { name: "Cancel" }).click();
  await expect.element(dialog).not.toBeInTheDocument();
  expect(where()).toBe(`/sites/${ID}#headers`);
  expect(mark()).not.toBeNull();

  await screen.getByRole("button", { name: "Switch site" }).click();
  await page.getByRole("menuitem", { name: /blog\.test/ }).click();
  await dialog.getByRole("button", { name: "Leave" }).click();
  await expect.poll(where).toBe(`/sites/${OTHER}#headers`);
});

it("shows only the sections a stream site has and falls back to the overview", async () => {
  const { screen, current, keys, headings } = await open(STREAM, "#tls");
  await using _ = screen;
  await expect.poll(current).toBe("overview");
  expect(keys()).toEqual(["overview", "backend", "config"]);
  expect(headings()).toEqual(["Activity", "Settings", "Files"]);
});

it("shows a missing site with a way back to the list", async () => {
  await using screen = await render(<SiteEditPage id="nope" />, { path: "/sites/nope" });
  await expect.element(screen.getByText("Site not found")).toBeVisible();
  expect(screen.getByRole("link", { name: "Back to sites" }).element().getAttribute("href")).toBe(
    "/sites",
  );
});

it("names the current site in the switcher when the list does not have it yet", async () => {
  const fresh = site({
    id: "01960000-0000-7000-8000-0000000000b4",
    spec: { domains: ["new.test"] },
  });
  const base = globalThis.fetch;
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    if (path === `/sites/${fresh.id}`) return Response.json(fresh);
    return base(input);
  });
  const { screen } = await open(fresh.id, "#overview");
  await using _ = screen;
  const trigger = screen.getByRole("button", { name: "Switch site" });
  await expect.poll(() => trigger.element().textContent).toContain("new.test");
  expect(trigger.element().textContent).not.toContain(fresh.id);
});

it("confirms a type change that drops settings through the shared confirm dialog", async () => {
  const { screen } = await open(ID, "#backend");
  const trigger = screen.getByRole("combobox", { name: "Site type" });
  const dialog = () => document.querySelector<HTMLElement>("[role=alertdialog]");
  const pick = async () => {
    await trigger.click();
    await page.getByRole("option", { name: /TCP\/UDP stream/ }).click();
    return vi.waitFor(() => {
      const el = dialog();
      expect(el).not.toBeNull();
      return el!;
    });
  };
  let box = await pick();
  expect(box.textContent).toContain("Change the type to TCP/UDP stream?");
  expect(box.textContent).toContain("works at the TCP/UDP level");
  expect(document.querySelectorAll("[role=dialog]")).toHaveLength(0);
  [...box.querySelectorAll("button")].find((b) => b.textContent === "Cancel")!.click();
  await vi.waitFor(() => expect(dialog()).toBeNull());
  expect(trigger.element().textContent).toContain("Reverse proxy");
  box = await pick();
  [...box.querySelectorAll("button")].find((b) => b.textContent === "Change type")!.click();
  await vi.waitFor(() => expect(dialog()).toBeNull());
  await vi.waitFor(() => expect(trigger.element().textContent).toContain("TCP/UDP stream"));
  await screen[Symbol.asyncDispose]();
});

it("sends the file hash and refuses a save over a file the panel changed", async () => {
  const puts: { dryRun: boolean; conf: string; hash?: string }[] = [];
  let server = { content: "a;\n", hash: "h1" };
  let changeOnApply = true;
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
    const path = url.pathname.replace(/^\/api\/v1/, "");
    const one = sites.find((s) => path === `/sites/${s.id}`);
    if (one) return Response.json(one);
    if (path === "/sites") return Response.json({ items: sites });
    if (path === `/sites/${ID}/config`)
      return Response.json({
        applied: true,
        ...server,
        drift: [],
        extra: [],
        routes: [],
        root: "",
        generator_update: false,
        path: "http.d/web.conf",
      });
    if (path === `/sites/${ID}/conf` && input.method === "PUT") {
      const dryRun = url.searchParams.get("dry_run") === "true";
      const body = (await input.json()) as { conf: string; base_hash?: string };
      puts.push({ dryRun, conf: body.conf, hash: body.base_hash });
      if (!dryRun && changeOnApply) {
        changeOnApply = false;
        server = { content: "a;\nguard;\n", hash: "h2" };
      }
      if (body.base_hash !== server.hash)
        return Response.json(
          { status: 409, title: "Conflict", code: "stale", detail: "the file changed" },
          { status: 409, headers: { "Content-Type": "application/problem+json" } },
        );
      if (!dryRun) server = { content: `${body.conf}\n`, hash: "h3" };
      return Response.json({ dry_run: dryRun, changed: true, diff: `+${body.conf}` });
    }
    return Response.json({ items: [] });
  });
  const { screen } = await open(ID, "#config");
  await using _ = screen;
  const editor = () => document.querySelector<HTMLElement>(".cm-content")!;
  const check = screen.getByRole("button", { name: "Check and apply" });
  const dialog = () => document.querySelector("[role=dialog]");
  await expect.poll(() => editor()?.textContent).toContain("a;");
  await userEvent.click(editor());
  await userEvent.keyboard("{Control+End}x;");
  await check.click();
  await expect.poll(() => dialog()?.textContent).toContain("x;");
  await screen.getByRole("button", { name: "Apply" }).click();
  await expect.poll(dialog).toBeNull();
  expect(server.content).toBe("a;\nguard;\n");

  await screen.getByRole("button", { name: "Discard" }).click();
  await expect.poll(() => editor()?.textContent).toContain("guard;");
  await userEvent.click(editor());
  await userEvent.keyboard("{Control+End}y;");
  await check.click();
  await expect.poll(() => dialog()?.textContent).toContain("y;");
  await screen.getByRole("button", { name: "Apply" }).click();
  await expect.poll(dialog).toBeNull();
  expect(puts).toEqual([
    { dryRun: true, conf: "a;\nx;", hash: "h1" },
    { dryRun: false, conf: "a;\nx;", hash: "h1" },
    { dryRun: true, conf: "a;\nguard;\ny;", hash: "h2" },
    { dryRun: false, conf: "a;\nguard;\ny;", hash: "h2" },
  ]);
  expect(server).toEqual({ content: "a;\nguard;\ny;\n", hash: "h3" });
  expect(document.body.textContent).not.toContain("PHP requests can stall under load");
});

it("warns when /index.php does not reach PHP-FPM, on the file and the routes pages", async () => {
  let block: { location?: string; line?: number } = { location: "= /index.php", line: 42 };
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    const one = sites.find((s) => path === `/sites/${s.id}`);
    if (one) return Response.json(one);
    if (path === "/sites") return Response.json({ items: sites });
    if (path === `/sites/${ID}/config`)
      return Response.json({
        applied: true,
        content: "a;\n",
        hash: "h1",
        drift: [],
        extra: [],
        routes: [],
        root: "",
        generator_update: false,
        front_blocked: block,
        path: "http.d/web.conf",
      });
    return Response.json({ items: [] });
  });
  const { screen } = await open(ID, "#config");
  await using _ = screen;
  await expect.element(screen.getByText("Unknown paths do not reach index.php")).toBeVisible();
  expect(document.body.textContent).toContain("location = /index.php (line 42)");
  await screen.getByRole("button", { name: "Routes" }).last().click();
  await expect.poll(where).toContain("#routes");
  await expect.element(screen.getByRole("button", { name: "Route", exact: true })).toBeVisible();
  await expect.element(screen.getByText("Unknown paths do not reach index.php")).toBeVisible();
  block = {};
  const { screen: other } = await open(ID, "#config");
  await using __ = other;
  await expect.poll(() => document.body.textContent).toContain("No location answers /index.php");
});

it("warns about keep_conn lines that stall PHP and leads to the backends", async () => {
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    const one = sites.find((s) => path === `/sites/${s.id}`);
    if (one) return Response.json(one);
    if (path === "/sites") return Response.json({ items: sites });
    if (path === `/sites/${ID}/config`)
      return Response.json({
        applied: true,
        content: "a;\n",
        hash: "h1",
        drift: [],
        extra: [],
        routes: [],
        root: "",
        generator_update: true,
        keep_conn: [
          { line: 41, upstream: "php" },
          { line: 52, upstream: "php" },
        ],
        path: "http.d/web.conf",
      });
    return Response.json({ items: [] });
  });
  const { screen } = await open(ID, "#config");
  await using _ = screen;
  await expect.element(screen.getByText("PHP requests can stall under load")).toBeVisible();
  expect(document.body.textContent).toContain("(line 41, 52) keeps connections to php open");
  await screen.getByRole("button", { name: "Routes" }).last().click();
  await expect.poll(where).toContain("#routes");
});

it("applies the panel update only over the site stamp that was reviewed", async () => {
  const posts: { dryRun: boolean; base?: string }[] = [];
  let stamp = "2026-11-01T00:00:01Z";
  let gets = 0;
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
    const path = url.pathname.replace(/^\/api\/v1/, "");
    if (path === `/sites/${ID}`) {
      gets++;
      return Response.json(site({ id: ID, updated_at: stamp }));
    }
    if (path === "/sites")
      return Response.json({
        items: sites.map((s) => (s.id === ID ? { ...s, updated_at: stamp } : s)),
      });
    if (path === `/sites/${ID}/config`)
      return Response.json({
        applied: true,
        content: "a;\n",
        hash: "h1",
        drift: [],
        extra: [],
        routes: [],
        root: "",
        generator_update: true,
        path: "http.d/web.conf",
      });
    if (path === `/sites/${ID}/generator-update` && input.method === "POST") {
      const dryRun = url.searchParams.get("dry_run") === "true";
      const base = ((await input.json()) as { base_updated_at?: string }).base_updated_at;
      posts.push({ dryRun, base });
      if (base !== stamp)
        return Response.json(
          { status: 409, title: "Conflict", code: "stale", detail: "the site changed" },
          { status: 409, headers: { "Content-Type": "application/problem+json" } },
        );
      if (dryRun) return Response.json({ dry_run: true, changed: true, diff: "+gen;" });
      stamp = "2026-11-01T00:00:03Z";
      return Response.json({
        changed: true,
        diff: "+gen;",
        site: site({ id: ID, updated_at: stamp }),
      });
    }
    return Response.json({ items: [] });
  });
  const { screen } = await open(ID, "#config");
  await using _ = screen;
  const dialog = () =>
    [...document.querySelectorAll("[role=dialog]")].find((d) =>
      d.textContent?.includes("Panel update for this file"),
    ) ?? null;
  const review = async () => {
    await screen.getByRole("button", { name: "Review the change" }).click();
    await expect.poll(() => dialog()?.textContent).toContain("gen;");
  };

  await review();
  await screen.getByRole("button", { name: "Apply" }).click();
  await expect.poll(dialog).toBeNull();
  expect(posts).toEqual([
    { dryRun: true, base: "2026-11-01T00:00:01Z" },
    { dryRun: false, base: "2026-11-01T00:00:01Z" },
  ]);

  await review();
  stamp = "2026-11-01T00:00:04Z";
  const seen = gets;
  await screen.getByRole("button", { name: "Apply" }).click();
  await expect.poll(dialog).toBeNull();
  expect(posts.slice(2)).toEqual([
    { dryRun: true, base: "2026-11-01T00:00:03Z" },
    { dryRun: false, base: "2026-11-01T00:00:03Z" },
  ]);

  await expect.poll(() => gets).toBeGreaterThan(seen);
  await review();
  expect(posts.at(-1)).toEqual({ dryRun: true, base: "2026-11-01T00:00:04Z" });
});
