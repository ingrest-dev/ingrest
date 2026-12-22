import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { enableMapSet } from "immer";
import type { BackupSource, PgInstance } from "@/api/gen";
import { render } from "../../../test/render";
import { setServerZone } from "@/composables/datetime";
import { updateSession } from "@/session";
import PgDatabases from "@/components/postgres/PgDatabases";
import VolumesPage from "@/pages/VolumesPage";
import ObjectBackups from "./ObjectBackups";

enableMapSet();

const snap = {
  id: `aa11${"0".repeat(60)}`,
  short_id: "aa110000",
  time: "2026-12-18T03:00:00Z",
  storage_id: "s1",
  added: 10,
};

const set = (id: string, sources: BackupSource[], snapshots: number, last?: string) => ({
  id,
  name: id,
  enabled: true,
  spec: { format: "restic", sources, storages: ["s1"] },
  repos: [{ storage_id: "s1", storage_name: "local", snapshots }],
  last_run: last ? { kind: "backup", status: "succeeded", finished_at: last } : undefined,
});

const contents: Record<string, unknown[]> = {
  exact: [
    {
      key: "path:/srv/sites/demo",
      kind: "path",
      label: "/srv/sites/demo",
      paths: ["/srv/sites/demo"],
    },
  ],
  parent: [
    { key: "path:/srv/sites", kind: "path", label: "/srv/sites", paths: ["/srv/sites"] },
    { key: "volume:docker/appdata", kind: "volume", label: "appdata", paths: [] },
  ],
  data: [
    { key: "volume:docker/appdata", kind: "volume", label: "appdata", paths: [] },
    { key: "pg:i1/shop", kind: "pg", label: "main/shop", paths: [] },
    { key: "pg:i1/blog", kind: "pg", label: "main/blog", paths: [] },
  ],
};

type Call = { method: string; path: string; body?: Record<string, unknown> };

function api(sets: unknown[], status = 200) {
  const calls: Call[] = [];
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
    const path = url.pathname.replace(/^\/api\/v1/, "");
    const body =
      input.method === "GET"
        ? undefined
        : ((await input
            .clone()
            .json()
            .catch(() => undefined)) as Record<string, unknown>);
    calls.push({ method: input.method, path, body });
    const json = (out: unknown, code = 200) =>
      new Response(JSON.stringify(out), {
        status: code,
        headers: { "Content-Type": "application/json" },
      });
    if (path === "/backups")
      return status === 200
        ? json({ sets, storages: [], timezone: "Pacific/Honolulu" })
        : json({ status, title: "Forbidden" }, status);
    const m = /^\/backups\/sets\/([^/]+)\/(.+)$/.exec(path);
    if (m) {
      if (m[2] === "snapshots") return json({ items: [snap] });
      if (m[2] === "restore/plan") return json({ blockers: [], items: [] });
      return json({ items: contents[m[1]!] ?? [] });
    }
    if (path === "/volumes")
      return json({
        items: [
          {
            name: "appdata",
            runtime: "docker",
            containers: [],
            backups: ["data"],
            size: 1,
            mountpoint: "/v/appdata",
          },
          {
            name: "cache",
            runtime: "docker",
            containers: [],
            backups: [],
            size: 1,
            mountpoint: "/v/cache",
          },
        ],
      });
    if (path === "/postgres/i1/databases")
      return json({
        items: ["shop", "blog", "logs"].map((name) => ({
          name,
          owner: name,
          size: 1,
          collate: "C",
          encoding: "UTF8",
          connection_limit: -1,
          connections: 0,
          extensions: [],
          system: false,
        })),
      });
    if (path.startsWith("/nodes/")) return json({ runtimes: [{ name: "docker" }] });
    return json({ items: [] });
  });
  return calls;
}

const sheet = () => document.querySelector<HTMLElement>('[data-slot="sheet-content"]');
const checked = (name: string) =>
  [...sheet()!.querySelectorAll("label")]
    .find((l) => l.textContent?.includes(name))
    ?.querySelector('[role="checkbox"]')
    ?.getAttribute("aria-checked") === "true";
const plans = (calls: Call[]) => calls.filter((c) => c.path.endsWith("/restore/plan"));

afterEach(() => {
  setServerZone("");
  vi.unstubAllGlobals();
  updateSession({ sudoUntil: 0 });
});

describe("ObjectBackups", () => {
  it("lists the sets that hold a folder and opens the restore with it chosen", async () => {
    const calls = api([
      set("parent", [{ kind: "path", path: "/srv/sites" }], 2, "2026-12-17T03:00:00Z"),
      set("exact", [{ kind: "path", path: "/srv/sites/demo" }], 3, "2026-12-18T03:00:00Z"),
      set("empty", [{ kind: "path", path: "/srv/sites/demo" }], 0),
      set("other", [{ kind: "path", path: "/srv/sites/demo2" }], 5, "2026-12-19T03:00:00Z"),
    ]);
    updateSession({ sudoUntil: Date.now() + 600_000 });
    await using screen = await render(
      <ObjectBackups targets={[{ kind: "path", path: "/srv/sites/demo" }]} />,
    );
    const rows = await vi.waitFor(() => {
      const r = [...screen.container.querySelectorAll("li")];
      expect(r).toHaveLength(3);
      return r;
    });
    expect(rows.map((r) => r.querySelector("a")?.textContent)).toEqual([
      "exact",
      "parent",
      "empty",
    ]);
    expect(rows[1]!.textContent).toContain("/srv/sites · Only 1 path: demo");
    expect(rows[0]!.textContent).toMatch(/last backup .*17:00:00 UTC−10/);
    expect(rows[1]!.textContent).toMatch(/last backup .*17:00:00 UTC−10/);
    expect(rows[2]!.querySelector("button")!.disabled).toBe(true);
    expect(screen.container.textContent).not.toContain("other");

    for (const round of [1, 0, 1]) {
      rows[round]!.querySelector("button")!.click();
      await vi.waitFor(() =>
        expect(sheet()?.textContent).toContain(`${round ? "parent" : "exact"} · snapshot aa110000`),
      );
      await vi.waitFor(() => expect(checked(round ? "Folder" : "Site demo")).toBe(true));
      if (round) {
        expect(checked("Volume appdata")).toBe(false);
        expect(sheet()!.textContent).toContain("Only 1 path: demo");
        await vi.waitFor(() =>
          expect(plans(calls).at(-1)?.body).toMatchObject({
            items: ["path:/srv/sites"],
            subpaths: { "path:/srv/sites": ["demo"] },
          }),
        );
      } else {
        expect(sheet()!.textContent).not.toContain("Only");
        await vi.waitFor(() =>
          expect(plans(calls).at(-1)?.body).toMatchObject({ items: ["path:/srv/sites/demo"] }),
        );
        expect(plans(calls).at(-1)?.body?.subpaths).toBeUndefined();
      }
      [...sheet()!.querySelectorAll("button")].find((b) => b.textContent === "Cancel")!.click();
      await vi.waitFor(() =>
        expect(document.querySelector('[data-slot="sheet-content"]:not([data-closed])')).toBeNull(),
      );
    }
  });

  it("points to Backups when nothing holds the data, and stays out of the way without access", async () => {
    api([set("other", [{ kind: "path", path: "/srv/apps" }], 1)]);
    {
      await using screen = await render(
        <ObjectBackups targets={[{ kind: "path", path: "/srv/sites/demo" }]} />,
      );
      await vi.waitFor(() =>
        expect(screen.container.textContent).toContain("No backup set holds this data yet."),
      );
      const link = screen.container.querySelector<HTMLAnchorElement>("a")!;
      expect(new URL(link.href).pathname).toBe("/backups");
    }
    vi.unstubAllGlobals();
    const calls = api([], 403);
    await using screen = await render(
      <ObjectBackups targets={[{ kind: "path", path: "/srv/sites/demo" }]} />,
    );
    await vi.waitFor(() => expect(calls.some((c) => c.path === "/backups")).toBe(true));
    await new Promise((r) => setTimeout(r, 300));
    expect(screen.container.textContent).toBe("");
  });
});

describe("restore from backup in row menus", () => {
  const sets = [
    set(
      "data",
      [
        { kind: "volume", runtime: "docker", volume: "appdata" },
        { kind: "pg", instance: "i1", database: "shop" },
        { kind: "pg", instance: "i1", database: "blog" },
      ],
      4,
      "2026-12-18T03:00:00Z",
    ),
  ];

  it("offers a volume restore only for a volume a set holds", async () => {
    const calls = api(sets);
    updateSession({ sudoUntil: Date.now() + 600_000 });
    await using screen = await render(<VolumesPage />, { path: "/volumes" });
    const menu = async (name: string) => {
      const row = await vi.waitFor(() => {
        const r = [...document.querySelectorAll("tr")].find((x) => x.textContent?.includes(name));
        expect(r).toBeDefined();
        return r!;
      });
      row.querySelector<HTMLElement>('button[aria-haspopup="menu"]')!.click();
      return vi.waitFor(() => {
        const m = document.querySelector<HTMLElement>("[role=menu]");
        expect(m?.textContent).toContain("Copy path");
        return m!;
      });
    };
    await vi.waitFor(() => expect(calls.some((c) => c.path === "/backups")).toBe(true));
    const cache = await menu("cache");
    expect(cache.textContent).not.toContain("Restore from backup");
    document.body.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    await vi.waitFor(() => expect(document.querySelector("[role=menu]")).toBeNull());
    const app = await menu("appdata");
    [...app.querySelectorAll<HTMLElement>("[role=menuitem]")]
      .find((i) => i.textContent === "Restore from backup")!
      .click();
    await vi.waitFor(() => expect(checked("Volume appdata")).toBe(true));
    expect(checked("Database shop")).toBe(false);
    await vi.waitFor(() =>
      expect(plans(calls).at(-1)?.body).toMatchObject({ items: ["volume:docker/appdata"] }),
    );
    expect(screen.container).toBeDefined();
  });

  it("offers a database restore only for a database a set holds", async () => {
    const calls = api(sets);
    updateSession({ sudoUntil: Date.now() + 600_000 });
    const instance = { id: "i1", name: "main", state: "running" } as unknown as PgInstance;
    await using _screen = await render(<PgDatabases instance={instance} extensions={[]} />);
    const menu = async (name: string) => {
      const row = await vi.waitFor(() => {
        const r = [...document.querySelectorAll("tr")].find((x) =>
          x.querySelector("td")?.textContent?.includes(name),
        );
        expect(r).toBeDefined();
        return r!;
      });
      row.querySelector<HTMLElement>('button[aria-haspopup="menu"]')!.click();
      return vi.waitFor(() => {
        const m = document.querySelector<HTMLElement>("[role=menu]");
        expect(m).not.toBeNull();
        return m!;
      });
    };
    await vi.waitFor(() => expect(calls.some((c) => c.path === "/backups")).toBe(true));
    const logs = await menu("logs");
    expect(logs.textContent).not.toContain("Restore from backup");
    document.body.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    await vi.waitFor(() => expect(document.querySelector("[role=menu]")).toBeNull());
    const blog = await menu("blog");
    [...blog.querySelectorAll<HTMLElement>("[role=menuitem]")]
      .find((i) => i.textContent === "Restore from backup")!
      .click();
    await vi.waitFor(() => expect(checked("Database blog")).toBe(true));
    expect(checked("Database shop")).toBe(false);
    expect(checked("Volume appdata")).toBe(false);
    await vi.waitFor(() =>
      expect(plans(calls).at(-1)?.body).toMatchObject({ items: ["pg:i1/blog"] }),
    );
  });
});
