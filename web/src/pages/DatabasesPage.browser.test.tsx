import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import type { PgInstance } from "@/api/gen";
import { useRoute } from "@/lib/nav";
import { legacyPostgresHref } from "@/routes";
import { render } from "../../test/render";
import DatabaseInstancePage from "./DatabaseInstancePage";
import DatabasesPage from "./DatabasesPage";

const base = {
  kind: "managed",
  state: "running",
  host: "127.0.0.1",
  user: "postgres",
  sslmode: "disable",
  dbname: "postgres",
  size: 2_400_000_000,
  connections: 34,
  max_connections: 200,
  cache_hit: 0.992,
  databases: 3,
  created_at: "2026-11-01T10:00:00Z",
};
const MAIN = "01960000-0000-7000-8000-0000000000a1";
const REPORTS = "01960000-0000-7000-8000-0000000000a2";
const LEGACY = "01960000-0000-7000-8000-0000000000a3";
const STAGING = "01960000-0000-7000-8000-0000000000a4";
const instances = [
  {
    ...base,
    id: MAIN,
    name: "main",
    major: 18,
    version: "18.1",
    port: 5432,
    replicas: 1,
    components: { pitr: "on", pooler: "running" },
  },
  {
    ...base,
    id: REPORTS,
    name: "reports",
    major: 17,
    version: "17.6",
    port: 5437,
    upgrade: "17.7",
    components: { pitr: "failing", pitr_error: "WAL upload fails: timeout", pooler: "off" },
  },
  {
    ...base,
    id: LEGACY,
    name: "legacy",
    kind: "external",
    host: "db.internal",
    major: 16,
    version: "16.4",
    port: 5432,
    sslmode: "require",
  },
  {
    ...base,
    id: STAGING,
    name: "staging",
    state: "stopped",
    major: 18,
    version: "18.1",
    port: 5436,
    components: { pitr: "off", pooler: "stopped" },
  },
] as unknown as PgInstance[];

function respond(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

let listed: PgInstance[];
let gate: Promise<void> | undefined;

beforeEach(() => {
  listed = instances;
  gate = undefined;
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    if (path === "/postgres") {
      const items = listed;
      await gate;
      return respond({
        items,
        extensions: [],
        runtimes: [{ id: "rt1" }],
        majors: [18],
        versions: [],
        default_major: 18,
      });
    }
    if (path.endsWith("/pitr"))
      return respond({ configured: false, enabled: false, backups: [], schedule: "@daily" });
    if (path.endsWith("/pooler"))
      return respond({ enabled: false, state: "off", settings: {}, pooled: [] });
    if (path.endsWith("/replication"))
      return respond({ addresses: [], blockers: [], replicas: [] });
    return respond([]);
  });
});
afterEach(() => vi.unstubAllGlobals());

function Where() {
  return <output data-testid="where">{useRoute().fullPath}</output>;
}
function where() {
  return document.querySelector("[data-testid=where]")!.textContent;
}

it("lists instances with component chips and opens an instance by its row", async () => {
  await page.viewport(1440, 900);
  await using screen = await render(
    <>
      <Where />
      <DatabasesPage />
    </>,
    { path: "/database" },
  );
  const row = (name: string) => document.querySelector<HTMLElement>(`tr[data-instance="${name}"]`)!;
  await expect.element(screen.getByText("4 instances · 3 running")).toBeVisible();
  const chips = (name: string) =>
    [...row(name).querySelectorAll<HTMLElement>("[data-component]")].map((c) => [
      c.dataset.component,
      c.textContent,
    ]);
  expect(chips("main")).toEqual([
    ["pitr", "WAL-G"],
    ["pooler", "PgBouncer"],
    ["replication", "Replicas"],
  ]);
  expect(chips("reports")).toEqual([["pitr", "WAL-G"]]);
  expect(chips("legacy")).toEqual([]);
  expect(chips("staging")).toEqual([["pooler", "PgBouncer"]]);
  const failing = row("reports").querySelector<HTMLElement>("[data-component=pitr]")!;
  expect(failing.querySelector(".bg-destructive")).not.toBeNull();
  expect(row("reports").textContent).toContain("→ 17.7");
  expect(row("staging").textContent).toContain("Stopped");
  expect(row("staging").textContent).not.toContain("GB");
  expect(row("legacy").textContent).toContain("External · db.internal:5432");

  row("reports").click();
  await expect.poll(where).toBe(`/database/${REPORTS}`);
});

it("walks the sections of an instance and keeps the URL in step", async () => {
  await page.viewport(1440, 900);
  await using screen = await render(
    <>
      <Where />
      <DatabaseInstancePage id={REPORTS} />
    </>,
    { path: `/database/${REPORTS}#roles` },
  );
  const nav = screen.getByRole("navigation", { name: "Sections" });
  const current = () =>
    nav.element().querySelector("[aria-current=page]")?.getAttribute("data-key");
  await expect.element(screen.getByRole("heading", { level: 1, name: /^reports/ })).toBeVisible();
  expect(current()).toBe("roles");
  await expect.element(screen.getByText("WAL upload fails: timeout")).toBeVisible();
  await expect.element(screen.getByText("17.7 is available")).toBeVisible();
  const marks = (key: string) =>
    nav.element().querySelector(`[data-key=${key}] span.rounded-full`)?.className ?? "";
  expect(marks("pitr")).toContain("bg-destructive");
  expect(marks("pooler")).toContain("bg-muted-foreground");

  await screen.getByRole("button", { name: "Open PITR" }).click();
  await expect.poll(where).toBe(`/database/${REPORTS}#pitr`);
  expect(current()).toBe("pitr");
  await expect
    .element(screen.getByRole("heading", { name: /Point-in-time recovery/ }))
    .toBeVisible();
  await expect.element(screen.getByRole("button", { name: "Open PITR" })).not.toBeInTheDocument();
  expect(screen.getByText("WAL upload fails: timeout").elements()).toHaveLength(0);

  await screen.getByRole("button", { name: "Configure" }).click();
  await expect.poll(where).toBe(`/database/${REPORTS}?settings=pitr#pitr`);
  await page.getByRole("dialog").getByRole("button", { name: "Close" }).first().click();
  await expect.poll(where).toBe(`/database/${REPORTS}#pitr`);

  await nav.getByRole("button", { name: /^Dumps/ }).click();
  await expect.poll(where).toBe(`/database/${REPORTS}#dumps`);
  expect(current()).toBe("dumps");

  await screen.getByRole("button", { name: "Server", exact: true }).click();
  await expect.poll(where).toBe(`/database/${REPORTS}?settings=version#dumps`);
  await page.getByRole("dialog").getByRole("button", { name: "Close" }).first().click();
  await expect.poll(where).toBe(`/database/${REPORTS}#dumps`);

  await screen.getByRole("button", { name: "Switch instance" }).click();
  await page.getByRole("menuitem", { name: /main/ }).click();
  await expect.poll(where).toBe(`/database/${MAIN}#dumps`);
});

it("disables components of an external server and falls back from their hash", async () => {
  await page.viewport(1440, 900);
  await using screen = await render(
    <>
      <Where />
      <DatabaseInstancePage id={LEGACY} />
    </>,
    { path: `/database/${LEGACY}#pitr` },
  );
  const nav = screen.getByRole("navigation", { name: "Sections" });
  await expect.element(screen.getByRole("heading", { level: 1, name: /^legacy/ })).toBeVisible();
  expect(nav.element().querySelector("[aria-current=page]")?.getAttribute("data-key")).toBe(
    "databases",
  );
  for (const name of ["PITR", "Pooler", "Replication"]) {
    const item = nav.getByRole("button", { name: new RegExp(`^${name}`) });
    await expect.element(item).toBeDisabled();
    expect(item.element().getAttribute("title")).toBe("Only for instances managed by the panel");
  }
  await screen.getByRole("button", { name: "Server", exact: true }).click();
  await expect.poll(where).toBe(`/database/${LEGACY}?settings=tuning#pitr`);
});

it("shows an unknown instance with a way back", async () => {
  await using screen = await render(<DatabaseInstancePage id="nope" />, {
    path: "/database/nope",
  });
  await expect.element(screen.getByText("Instance not found")).toBeVisible();
  expect(screen.getByRole("link", { name: "All instances" }).element().getAttribute("href")).toBe(
    "/database",
  );
});

it("maps old /postgres links to the new pages", () => {
  expect(legacyPostgresHref("", "")).toBe("/database");
  expect(legacyPostgresHref("?i=abc", "")).toBe("/database/abc");
  expect(legacyPostgresHref("?i=abc", "pooler")).toBe("/database/abc#pooler");
  expect(legacyPostgresHref("?i=abc&settings=pitr", "#pitr")).toBe(
    "/database/abc?settings=pitr#pitr",
  );
  expect(legacyPostgresHref("?settings=tuning", "")).toBe("/database?settings=tuning");
});

it("waits for the reloading list instead of calling a just-added instance missing", async () => {
  const NEW = "01960000-0000-7000-8000-0000000000a5";
  await using screen = await render(<DatabaseInstancePage id={NEW} />, {
    path: `/database/${NEW}`,
  });
  await expect.element(screen.getByText("Instance not found")).toBeVisible();
  let release = () => {};
  gate = new Promise((r) => {
    release = r;
  });
  listed = [...instances, { ...instances[0]!, id: NEW, name: "fresh" }];
  void screen.client.invalidateQueries({ queryKey: ["postgres"] });
  await expect.element(screen.getByText("Instance not found")).not.toBeInTheDocument();
  release();
  await expect.element(screen.getByRole("heading", { level: 1, name: /^fresh/ })).toBeVisible();
});

it("shows no PITR alert on a standby, where the PITR section does not apply", async () => {
  const REP = "01960000-0000-7000-8000-0000000000a6";
  listed = [
    ...instances,
    {
      ...instances[0]!,
      id: REP,
      name: "rep",
      replicas: 0,
      components: { pitr: "failing", pitr_error: "stale problem", pooler: "off" },
      standby: {
        state: "streaming",
        receiver: "streaming",
        primary_instance: MAIN,
        primary_label: "fra / main",
      },
    } as unknown as PgInstance,
  ];
  await using screen = await render(<DatabaseInstancePage id={REP} />, {
    path: `/database/${REP}#databases`,
  });
  await expect.element(screen.getByRole("heading", { level: 1, name: /^rep/ })).toBeVisible();
  await expect
    .element(
      screen.getByRole("navigation", { name: "Sections" }).getByRole("button", { name: /^PITR/ }),
    )
    .toBeDisabled();
  expect(screen.getByText("Point-in-time recovery needs attention").elements()).toHaveLength(0);
  expect(screen.getByRole("button", { name: "Open PITR" }).elements()).toHaveLength(0);
});
