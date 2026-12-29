import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { enableMapSet } from "immer";
import type { BackupSet } from "@/api/gen";
import { render } from "../../../test/render";
import { sudoDone, sudoOpen } from "@/composables/sudo";
import { updateSession } from "@/session";
import { Sheet, SheetContent } from "@/components/kit/sheet";
import RestoreSheet from "./RestoreSheet";
import RestoreView from "./RestoreView";
import SetDetailSheet from "./SetDetailSheet";

enableMapSet();

const snapAt = (i: number) => {
  const time = new Date(Date.UTC(2026, 11, 18, 3, 0, 0) - i * 86_400_000).toISOString();
  const id = `${String(i).padStart(2, "0")}aa${"0".repeat(60)}`;
  return { id, short_id: id.slice(0, 8), time, storage_id: "s1", added: 1000 };
};
const snaps = Array.from({ length: 50 }, (_, i) => snapAt(i));
const items = [
  { key: "pg:i1/shop", kind: "pg", label: "main/shop", paths: ["/x/shop.dump"] },
  {
    key: "volume:docker/appdata",
    kind: "volume",
    label: "appdata",
    paths: ["/var/lib/docker/volumes/appdata/_data"],
  },
  {
    key: "path:/srv/sites/demo",
    kind: "path",
    label: "/srv/sites/demo",
    paths: ["/srv/sites/demo"],
  },
  { key: "panel", kind: "panel", label: "Ingrest", paths: [] },
];
const set = {
  id: "set1",
  name: "data",
  enabled: true,
  spec: { format: "restic", sources: [], storages: ["s1"] },
  repos: [{ storage_id: "s1", storage_name: "local", snapshots: 50 }],
} as unknown as BackupSet;

type Call = {
  method: string;
  path: string;
  body?: Record<string, unknown>;
  query: URLSearchParams;
};
type Reply = { status?: number; body: unknown };

function planFor(body: Record<string, unknown>) {
  const keys = (body.items as string[]) ?? [];
  const subs = (body.subpaths ?? {}) as Record<string, string[]>;
  const mode = body.mode as string;
  return {
    dir:
      mode === "original"
        ? undefined
        : (body.target as string) || "/opt/ingrest/data/backups/restores",
    blockers: [],
    items: keys.map((key) => {
      const it = items.find((i) => i.key === key)!;
      if (mode !== "original" && (it.kind === "path" || mode === "directory" || subs[key]))
        return {
          key,
          kind: it.kind,
          label: it.label,
          action: "files",
          target: it.paths[0],
          keeps: "none",
          notes: [],
          paths: subs[key],
        };
      if (it.kind === "pg")
        return mode === "original"
          ? {
              key,
              kind: "pg",
              label: it.label,
              action: "replace",
              target: "shop",
              instance: "i1",
              owner: "shop",
              keeps: "safety_dump",
              notes: [],
            }
          : {
              key,
              kind: "pg",
              label: it.label,
              action: "new",
              target: "shop_restored_00aa0000",
              instance: "i1",
              owner: "shop",
              keeps: "none",
              notes: [],
            };
      if (it.kind === "volume")
        return mode === "original"
          ? {
              key,
              kind: "volume",
              label: it.label,
              action: "replace",
              target: "appdata",
              keeps: "safety_snapshot",
              stops: ["web"],
              notes: [],
            }
          : {
              key,
              kind: "volume",
              label: it.label,
              action: "new",
              target: "appdata-restored-00aa0000",
              keeps: "none",
              notes: [],
            };
      return {
        key,
        kind: "path",
        label: it.label,
        action: "replace",
        target: it.paths[0],
        keeps: "safety_snapshot",
        notes: [],
        paths: subs[key],
      };
    }),
  };
}

function api(handle: (c: Call) => Reply | undefined = () => undefined) {
  const calls: Call[] = [];
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
    const body =
      input.method === "GET"
        ? undefined
        : ((await input
            .clone()
            .json()
            .catch(() => undefined)) as Record<string, unknown>);
    const call = { method: input.method, path: url.pathname, body, query: url.searchParams };
    calls.push(call);
    const own = handle(call);
    const reply: Reply =
      own ??
      (() => {
        const p = url.pathname;
        if (p.endsWith("/snapshots")) return { body: { items: snaps } };
        if (p.endsWith("/restore/plan")) return { body: planFor(body!) };
        if (p.endsWith("/restore"))
          return { status: 202, body: { job_id: "j1", run_id: "r1", status: "queued" } };
        if (p.endsWith("/files"))
          return {
            body: {
              truncated: false,
              entries:
                url.searchParams.get("path") === "public"
                  ? [{ name: "index.html", type: "file", size: 10, mtime: snaps[0]!.time }]
                  : [
                      { name: "public", type: "dir", size: 0, mtime: snaps[0]!.time },
                      { name: "app.php", type: "file", size: 20, mtime: snaps[0]!.time },
                    ],
            },
          };
        if (p.endsWith("/logs")) return { body: { items: [] } };
        if (p.includes("/jobs/"))
          return {
            body: {
              id: "j1",
              kind: "backups.restore",
              status: "running",
              created_at: snaps[0]!.time,
            },
          };
        return { body: { items } };
      })();
    return new Response(JSON.stringify(reply.body), {
      status: reply.status ?? 200,
      headers: { "Content-Type": "application/json" },
    });
  });
  return calls;
}

const plans = (calls: Call[]) => calls.filter((c) => c.path.endsWith("/restore/plan"));
const starts = (calls: Call[]) => calls.filter((c) => c.path.endsWith("/restore"));
const sheet = () => document.querySelector<HTMLElement>('[data-slot="sheet-content"]')!;
const text = () => sheet()?.textContent ?? "";
const checkbox = (name: string) =>
  [...sheet().querySelectorAll("label")]
    .find((l) => l.textContent?.includes(name))!
    .querySelector<HTMLElement>('[role="checkbox"]')!;
const checked = (name: string) => checkbox(name).getAttribute("aria-checked") === "true";
const button = (name: string) =>
  [...sheet().querySelectorAll<HTMLButtonElement>("button")]
    .filter((b) => b.textContent?.trim() === name)
    .at(-1)!;
const tab = (name: string) =>
  [...sheet().querySelectorAll<HTMLElement>('[role="tab"]')].find((b) => b.textContent === name)!;

afterEach(() => {
  vi.unstubAllGlobals();
  updateSession({ sudoUntil: 0 });
});

describe("RestoreView", () => {
  it("opens from the 40th of 50 snapshots in view, with that snapshot chosen", async () => {
    const calls = api();
    updateSession({ sudoUntil: Date.now() + 600_000 });
    await using screen = await render(<SetDetailSheet set={set} open />);
    await vi.waitFor(() => expect(text()).toContain(snaps[39]!.short_id));
    const rows = [...sheet().querySelectorAll<HTMLButtonElement>("button")].filter(
      (b) => b.textContent === "Restore",
    );
    expect(rows).toHaveLength(50);
    rows[39]!.click();
    await vi.waitFor(() =>
      expect(document.querySelector('[data-slot="sheet-title"]')?.textContent).toBe("Restore"),
    );
    expect(text()).toContain(`data · snapshot ${snaps[39]!.short_id}`);
    const title = document.querySelector('[data-slot="sheet-title"]')!.getBoundingClientRect();
    expect(title.top).toBeGreaterThanOrEqual(0);
    expect(title.bottom).toBeLessThan(window.innerHeight);
    await vi.waitFor(() => expect(plans(calls).at(-1)?.body?.snapshot).toBe(snaps[39]!.id));
    expect(plans(calls).at(-1)?.body?.items).toEqual([
      "pg:i1/shop",
      "volume:docker/appdata",
      "path:/srv/sites/demo",
    ]);
    await screen.getByRole("button", { name: "Back" }).click();
    await vi.waitFor(() =>
      expect(document.querySelector('[data-slot="sheet-title"]')?.textContent).toBe("data"),
    );
  });

  it("asks before it restores from an unsigned snapshot, again for each snapshot", async () => {
    const blocker = "not signed by this server, restore with accept_unsigned";
    const calls = api((c) => {
      if (c.path.endsWith("/restore/plan"))
        return {
          body: {
            ...planFor(c.body!),
            unsigned: true,
            blockers: c.body!.accept_unsigned ? [] : [blocker],
          },
        };
      if (/\/snapshots\/[^/]+$/.test(c.path))
        return {
          body: { items: items.map((i) => ({ ...i, outside: i.kind === "path" })), unsigned: true },
        };
      return undefined;
    });
    updateSession({ sudoUntil: Date.now() + 600_000 });
    await using screen = await render(
      <RestoreSheet
        open
        start={{ set, storage: "s1", snapshot: snaps[2]!.id }}
        onOpenChange={() => {}}
      />,
    );
    const label = "I checked the targets";
    const restore = () => button("Restore");
    await vi.waitFor(() => expect(text()).toContain(label));
    expect(text().match(/not a source of this set now/g)).toHaveLength(1);
    expect(text()).not.toContain(blocker);
    expect(checked(label)).toBe(false);
    expect(restore().disabled).toBe(true);
    checkbox(label).click();
    await vi.waitFor(() => expect(restore().disabled).toBe(false));
    expect(checked(label)).toBe(true);
    await screen.getByRole("combobox", { name: "Snapshot" }).click();
    await screen.getByRole("option", { name: new RegExp(snaps[3]!.short_id) }).click();
    await vi.waitFor(() => expect(plans(calls).at(-1)?.body?.snapshot).toBe(snaps[3]!.id));
    await vi.waitFor(() => expect(checked(label)).toBe(false));
    expect(restore().disabled).toBe(true);
    checkbox(label).click();
    await vi.waitFor(() => expect(restore().disabled).toBe(false));
    restore().click();
    await vi.waitFor(() => expect(starts(calls)).toHaveLength(1));
    expect(starts(calls)[0]!.body).toMatchObject({
      snapshot: snaps[3]!.id,
      accept_unsigned: true,
    });
  });

  it("keeps the item choice across modes and asks before replacing", async () => {
    const calls = api();
    updateSession({ sudoUntil: Date.now() + 600_000 });
    await using screen = await render(
      <RestoreSheet
        open
        start={{ set, storage: "s1", snapshot: snaps[2]!.id }}
        onOpenChange={() => {}}
      />,
    );
    await vi.waitFor(() => expect(text()).toContain("Database shop"));
    expect(text()).toContain("Panel");
    expect(checked("Panel")).toBe(false);
    checkbox("Volume appdata").click();
    await vi.waitFor(() => expect(checked("Volume appdata")).toBe(false));
    const invariant = async (mode: string) => {
      await vi.waitFor(() =>
        expect(plans(calls).at(-1)?.body).toMatchObject({
          mode,
          items: ["pg:i1/shop", "path:/srv/sites/demo"],
        }),
      );
      expect(checked("Database shop")).toBe(true);
      expect(checked("Volume appdata")).toBe(false);
      expect(checked("Site demo")).toBe(true);
    };
    await invariant("copy");
    await vi.waitFor(() =>
      expect(text()).toContain("Creates database shop_restored_00aa0000 on main, owned by shop"),
    );
    for (const [label, mode] of [
      ["Over the current", "original"],
      ["Into a folder", "directory"],
      ["As a copy", "copy"],
      ["Over the current", "original"],
    ] as const) {
      tab(label).click();
      await invariant(mode);
    }
    await vi.waitFor(() =>
      expect(text()).toContain("Replaces database shop on main; a dump of it is taken first"),
    );
    await vi.waitFor(() => expect(button("Restore").disabled).toBe(false));
    button("Restore").click();
    const dialog = await vi.waitFor(() => {
      const d = document.querySelector<HTMLElement>("[role=alertdialog]");
      expect(d?.textContent).toContain("Replace current data?");
      return d!;
    });
    expect(dialog.textContent).toContain("Database shop (a dump of it is kept)");
    expect(dialog.textContent).toContain("/srv/sites/demo (a snapshot of it is kept)");
    [...dialog.querySelectorAll("button")].find((b) => b.textContent === "Cancel")!.click();
    await vi.waitFor(() => expect(document.querySelector("[role=alertdialog]")).toBeNull());
    expect(starts(calls)).toHaveLength(0);
    await invariant("original");
    button("Restore").click();
    const again = await vi.waitFor(() => {
      const d = document.querySelector<HTMLElement>("[role=alertdialog]");
      expect(d).not.toBeNull();
      return d!;
    });
    [...again.querySelectorAll("button")].find((b) => b.textContent === "Replace")!.click();
    await vi.waitFor(() => expect(starts(calls)).toHaveLength(1));
    expect(starts(calls)[0]!.body).toMatchObject({
      mode: "original",
      snapshot: snaps[2]!.id,
      items: ["pg:i1/shop", "path:/srv/sites/demo"],
      storage: "s1",
    });
    await vi.waitFor(() => expect(text()).toContain("Restoring"));
    expect(screen.container).toBeDefined();
  });

  it("starts a copy without a confirm and keeps Restore off while a blocker stands", async () => {
    let blocked = true;
    const calls = api((c) =>
      c.path.endsWith("/restore/plan") && blocked
        ? {
            body: {
              ...planFor(c.body!),
              blockers: ["Database shop: database shop_restored_00aa0000 already exists"],
              items: planFor(c.body!).items.map((pi) =>
                pi.kind === "pg"
                  ? { ...pi, blocker: "database shop_restored_00aa0000 already exists" }
                  : pi,
              ),
            },
          }
        : undefined,
    );
    updateSession({ sudoUntil: Date.now() + 600_000 });
    await using _screen = await render(
      <RestoreSheet open start={{ set, storage: "s1" }} onOpenChange={() => {}} />,
    );
    await vi.waitFor(() => expect(text()).toContain("already exists"));
    expect(plans(calls).at(-1)?.body?.snapshot).toBe(snaps[0]!.id);
    expect(button("Restore").disabled).toBe(true);
    blocked = false;
    checkbox("Database shop").click();
    await vi.waitFor(() => expect(text()).not.toContain("already exists"));
    await vi.waitFor(() => expect(button("Restore").disabled).toBe(false));
    button("Restore").click();
    await vi.waitFor(() => expect(starts(calls)).toHaveLength(1));
    expect(document.querySelector("[role=alertdialog]")).toBeNull();
    expect(starts(calls)[0]!.body).toMatchObject({
      mode: "copy",
      items: ["volume:docker/appdata", "path:/srv/sites/demo"],
    });
  });

  it("restores without a preview on a node that has no plan", async () => {
    const calls = api((c) =>
      c.path.endsWith("/restore/plan")
        ? { status: 404, body: { status: 404, title: "Not Found" } }
        : undefined,
    );
    updateSession({ sudoUntil: Date.now() + 600_000 });
    await using _screen = await render(
      <RestoreSheet open start={{ set, storage: "s1" }} onOpenChange={() => {}} />,
    );
    await vi.waitFor(() => expect(text()).toContain("cannot show the changes"));
    tab("Over the current").click();
    await vi.waitFor(() => expect(plans(calls).at(-1)?.body?.mode).toBe("original"));
    await vi.waitFor(() => expect(button("Restore").disabled).toBe(false));
    button("Restore").click();
    const dialog = await vi.waitFor(() => {
      const d = document.querySelector<HTMLElement>("[role=alertdialog]");
      expect(d).not.toBeNull();
      return d!;
    });
    expect(dialog.textContent).toContain("The data of the chosen items is replaced");
    [...dialog.querySelectorAll("button")].find((b) => b.textContent === "Replace")!.click();
    await vi.waitFor(() => expect(starts(calls)).toHaveLength(1));
    expect(starts(calls)[0]!.body?.subpaths).toBeUndefined();
  });

  it("asks for sudo only when the plan is wanted and starts only after a plan", async () => {
    let failing = false;
    const calls = api((c) =>
      failing && c.path.endsWith("/restore/plan")
        ? { status: 500, body: { status: 500, title: "Internal Server Error", detail: "boom" } }
        : undefined,
    );
    await using _screen = await render(
      <RestoreSheet open start={{ set, storage: "s1" }} onOpenChange={() => {}} />,
    );
    await vi.waitFor(() =>
      expect(text()).toContain("Confirm it is you to see what the restore changes."),
    );
    await new Promise((r) => setTimeout(r, 300));
    expect(plans(calls)).toHaveLength(0);
    expect(document.querySelector('[role="dialog"][data-slot="dialog-content"]')).toBeNull();
    expect(button("Restore").disabled).toBe(true);
    tab("Over the current").click();
    await new Promise((r) => setTimeout(r, 100));
    expect(button("Restore").disabled).toBe(true);
    expect(plans(calls)).toHaveLength(0);

    button("Confirm").click();
    await vi.waitFor(() => expect(sudoOpen.get()).toBe(true));
    updateSession({ sudoUntil: Date.now() + 600_000 });
    sudoDone(true);
    await vi.waitFor(() => expect(plans(calls).at(-1)?.body?.mode).toBe("original"));
    await vi.waitFor(() => expect(button("Restore").disabled).toBe(false));

    failing = true;
    tab("As a copy").click();
    await vi.waitFor(() => expect(text()).toContain("boom"));
    expect(button("Restore").disabled).toBe(true);

    failing = false;
    tab("Over the current").click();
    await vi.waitFor(() => expect(button("Restore").disabled).toBe(false));
    button("Restore").click();
    const dialog = await vi.waitFor(() => {
      const d = document.querySelector<HTMLElement>("[role=alertdialog]");
      expect(d).not.toBeNull();
      return d!;
    });
    expect(dialog.textContent).not.toContain("The data of the chosen items is replaced");
    expect(starts(calls)).toHaveLength(0);
  });

  it("sends the panel to the restore wizard", async () => {
    const calls = api();
    updateSession({ sudoUntil: Date.now() + 600_000 });
    await using _screen = await render(
      <RestoreSheet
        open
        start={{ set, storage: "s1", snapshot: snaps[1]!.id }}
        onOpenChange={() => {}}
      />,
    );
    await vi.waitFor(() => expect(text()).toContain("Panel"));
    checkbox("Panel").click();
    await vi.waitFor(() => expect(text()).toContain("The panel is restored separately"));
    expect(checked("Database shop")).toBe(false);
    const link = [...sheet().querySelectorAll<HTMLAnchorElement>("a")].find(
      (a) => a.textContent === "Go to panel restore",
    )!;
    expect(link.closest('[data-slot="alert-description"]')).toBeNull();
    expect(getComputedStyle(link).textDecorationLine).toBe("none");
    const hint = sheet().querySelector('[data-slot="alert-description"]')!.getBoundingClientRect();
    expect(link.getBoundingClientRect().top).toBeGreaterThanOrEqual(hint.bottom);
    const url = new URL(link.href);
    expect(url.pathname).toBe("/backups/restore");
    expect(Object.fromEntries(url.searchParams)).toEqual({
      set: "set1",
      storage: "s1",
      snapshot: snaps[1]!.id,
    });
    expect(button("Restore")).toBeUndefined();
    const before = plans(calls).length;
    checkbox("Site demo").click();
    await vi.waitFor(() => expect(checked("Panel")).toBe(false));
    await vi.waitFor(() => expect(plans(calls).length).toBeGreaterThan(before));
    expect(plans(calls).at(-1)?.body?.items).toEqual(["path:/srv/sites/demo"]);
  });

  it("keeps the storage time in the way to the panel restore", async () => {
    api();
    const at = "2026-12-17T12:00:00.000Z";
    await using _screen = await render(
      <RestoreSheet
        open
        start={{ set, storage: "s1", at, snapshot: snaps[1]!.id }}
        onOpenChange={() => {}}
      />,
    );
    await vi.waitFor(() => expect(text()).toContain("Panel"));
    checkbox("Panel").click();
    const link = await vi.waitFor(() => {
      const a = [...sheet().querySelectorAll<HTMLAnchorElement>("a")].find(
        (x) => x.textContent === "Go to panel restore",
      );
      expect(a).toBeDefined();
      return a!;
    });
    expect(Object.fromEntries(new URL(link.href).searchParams)).toEqual({
      set: "set1",
      storage: "s1",
      snapshot: snaps[1]!.id,
      at,
    });
  });

  it("tells how to bring the panel back from an archive set", async () => {
    api();
    const archive = { ...set, spec: { ...set.spec, format: "archive" } } as BackupSet;
    await using _screen = await render(
      <RestoreSheet open start={{ set: archive, storage: "s1" }} onOpenChange={() => {}} />,
    );
    await vi.waitFor(() => expect(text()).toContain("Panel"));
    checkbox("Panel").click();
    await vi.waitFor(() => expect(text()).toContain("restored over SSH"));
    expect(text()).toContain("ingrest restore --archive <snapshot folder>");
    expect(text()).not.toContain("Go to panel restore");
    expect(button("Restore")).toBeUndefined();
  });

  it("picks files in a view of the sheet and keeps the choice", async () => {
    const calls = api();
    updateSession({ sudoUntil: Date.now() + 600_000 });
    await using screen = await render(
      <RestoreSheet open start={{ set, storage: "s1" }} onOpenChange={() => {}} />,
    );
    await vi.waitFor(() => expect(text()).toContain("Site demo"));
    checkbox("Site demo").click();
    await vi.waitFor(() => expect(checked("Site demo")).toBe(false));
    const choose = () =>
      [...sheet().querySelectorAll("li")]
        .find((l) => l.textContent?.includes("Site demo"))!
        .querySelector<HTMLButtonElement>("button")!;
    choose().click();
    await vi.waitFor(() =>
      expect(document.querySelector('[data-slot="sheet-title"]')?.textContent).toBe("Choose files"),
    );
    await vi.waitFor(() => expect(text()).toContain("app.php"));
    const files = calls.filter((c) => c.path.endsWith("/files"));
    expect(files.at(-1)?.query.get("item")).toBe("path:/srv/sites/demo");
    const box = (name: string) =>
      sheet().querySelector<HTMLElement>(`[role="checkbox"][aria-label="${name}"]`)!;
    box("app.php").click();
    await vi.waitFor(() => expect(text()).toContain("1 picked"));
    await screen.getByRole("button", { name: "Open public" }).click();
    await vi.waitFor(() => expect(text()).toContain("index.html"));
    expect(
      calls
        .filter((c) => c.path.endsWith("/files"))
        .at(-1)
        ?.query.get("path"),
    ).toBe("public");
    box("index.html").click();
    await vi.waitFor(() => expect(text()).toContain("2 picked"));
    [...sheet().querySelectorAll<HTMLButtonElement>("nav button")]
      .find((b) => b.textContent === "All")!
      .click();
    await vi.waitFor(() => expect(text()).toContain("app.php"));
    box("public").click();
    await vi.waitFor(() => expect(text()).toContain("2 picked"));
    await screen.getByRole("button", { name: "Open public" }).click();
    await vi.waitFor(() => expect(box("index.html")?.getAttribute("aria-checked")).toBe("true"));
    expect(box("index.html").hasAttribute("data-disabled")).toBe(true);
    button("Done").click();
    await vi.waitFor(() =>
      expect(document.querySelector('[data-slot="sheet-title"]')?.textContent).toBe("Restore"),
    );
    expect(checked("Site demo")).toBe(true);
    expect(text()).toContain("Only 2 paths: app.php, public");
    await vi.waitFor(() =>
      expect(plans(calls).at(-1)?.body?.subpaths).toEqual({
        "path:/srv/sites/demo": ["app.php", "public"],
      }),
    );
    tab("Over the current").click();
    await vi.waitFor(() =>
      expect(plans(calls).at(-1)?.body).toMatchObject({
        mode: "original",
        subpaths: { "path:/srv/sites/demo": ["app.php", "public"] },
      }),
    );
    checkbox("Site demo").click();
    await vi.waitFor(() => expect(plans(calls).at(-1)?.body?.subpaths).toBeUndefined());
    checkbox("Site demo").click();
    await vi.waitFor(() =>
      expect(plans(calls).at(-1)?.body?.subpaths).toEqual({
        "path:/srv/sites/demo": ["app.php", "public"],
      }),
    );
    choose().click();
    await vi.waitFor(() => expect(text()).toContain("2 picked"));
    button("Clear").click();
    await vi.waitFor(() => expect(text()).toContain("0 picked"));
    button("Done").click();
    await vi.waitFor(() => expect(plans(calls).at(-1)?.body?.subpaths).toBeUndefined());
    expect(text()).not.toContain("Only");
  });

  it("shows what was restored with links and forgets the form on leave", async () => {
    let status = "running";
    const details = {
      mode: "original",
      items: ["pg:i1/shop", "path:/srv/sites/demo", "path:/var/www"],
      subpaths: { "path:/srv/sites/demo": ["public"], "path:/var/www": ["a", "b"] },
      results: [
        {
          key: "pg:i1/shop",
          kind: "pg",
          label: "main/shop",
          action: "replace",
          target: "shop",
          instance: "i1",
          owner: "shop",
          safety: "dump-1",
        },
        {
          key: "path:/srv/sites/demo",
          kind: "path",
          label: "/srv/sites/demo",
          action: "replace",
          target: "/srv/sites/demo",
          error: "disk full",
          safety: "abcd1234",
        },
        {
          key: "path:/var/www",
          kind: "path",
          label: "/var/www",
          action: "replace",
          target: "/var/www",
          safety: "ef567890",
        },
      ],
    };
    const calls = api((c) =>
      c.path.includes("/jobs/j1") && !c.path.endsWith("/logs")
        ? {
            body: {
              id: "j1",
              kind: "backups.restore",
              status,
              created_at: snaps[0]!.time,
              result: status === "running" ? undefined : details,
            },
          }
        : undefined,
    );
    updateSession({ sudoUntil: Date.now() + 600_000 });
    await using screen = await render(<SetDetailSheet set={set} open />);
    await vi.waitFor(() => expect(text()).toContain(snaps[0]!.short_id));
    [...sheet().querySelectorAll<HTMLButtonElement>("button")]
      .find((b) => b.textContent === "Restore")!
      .click();
    await vi.waitFor(() => expect(text()).toContain("Site demo"));
    status = "failed";
    tab("Into a folder").click();
    await vi.waitFor(() => expect(plans(calls).at(-1)?.body?.mode).toBe("directory"));
    await vi.waitFor(() => expect(button("Restore").disabled).toBe(false));
    button("Restore").click();
    await vi.waitFor(() => expect(starts(calls)).toHaveLength(1));
    await vi.waitFor(() => expect(text()).toContain("Restored in part"));
    expect(text()).toContain("Replaced shop");
    expect(text()).toContain("owner shop");
    expect(text()).toContain("dump before the restore: dump-1");
    expect(text()).toContain("disk full");
    const rows = [...sheet().querySelectorAll("li")].map((li) => li.textContent ?? "");
    expect(rows.find((r) => r.includes("disk full"))).toContain("Only 1 path: public");
    expect(rows.find((r) => r.includes("Replaced /var/www"))).toMatch(
      /^Folder.*Only 2 paths: a, b/,
    );
    expect(rows.find((r) => r.includes("Replaced shop"))).not.toContain("Only");
    const links = Object.fromEntries(
      [...sheet().querySelectorAll<HTMLAnchorElement>("a")].map((a) => [
        a.textContent,
        new URL(a.href).pathname + new URL(a.href).hash,
      ]),
    );
    expect(links).toMatchObject({
      "Open database": "/database/i1#databases",
      "Open dumps": "/database/i1#dumps",
      "Open copies": "/backups#safety",
    });
    await screen.getByRole("button", { name: "Back" }).click();
    await vi.waitFor(() =>
      expect(document.querySelector('[data-slot="sheet-title"]')?.textContent).toBe("data"),
    );
    [...sheet().querySelectorAll<HTMLButtonElement>("button")]
      .find((b) => b.textContent === "Restore")!
      .click();
    await vi.waitFor(() => expect(text()).toContain("Site demo"));
    expect(tab("As a copy").getAttribute("aria-selected")).toBe("true");
    expect(text()).not.toContain("Restored in part");
  });

  it("says when a server cannot list files", async () => {
    api((c) =>
      c.path.endsWith("/files")
        ? { status: 404, body: { status: 404, title: "Not Found" } }
        : undefined,
    );
    updateSession({ sudoUntil: Date.now() + 600_000 });
    await using _screen = await render(
      <RestoreSheet open start={{ set, storage: "s1" }} onOpenChange={() => {}} />,
    );
    await vi.waitFor(() => expect(text()).toContain("Site demo"));
    [...sheet().querySelectorAll("li")]
      .find((l) => l.textContent?.includes("Site demo"))!
      .querySelector<HTMLButtonElement>("button")!
      .click();
    await vi.waitFor(() => expect(text()).toContain("cannot list files in snapshots"));
    expect(text()).not.toContain("Not Found");
    button("Done").click();
    await vi.waitFor(() => expect(checked("Site demo")).toBe(true));
    expect(text()).not.toContain("Only");
  });

  it("asks for a full folder path instead of waiting on a relative one", async () => {
    const calls = api();
    updateSession({ sudoUntil: Date.now() + 600_000 });
    await using screen = await render(
      <RestoreSheet open start={{ set, storage: "s1" }} onOpenChange={() => {}} />,
    );
    await vi.waitFor(() => expect(text()).toContain("Site demo"));
    tab("Into a folder").click();
    await vi.waitFor(() => expect(plans(calls).at(-1)?.body?.mode).toBe("directory"));
    const field = screen.getByLabelText("Folder");
    for (const [value, ok] of [
      ["root/restore", false],
      ["/root/restore", true],
      ["x", false],
      ["", true],
    ] as const) {
      await field.fill(value);
      await new Promise((r) => setTimeout(r, 600));
      if (ok) {
        await vi.waitFor(() => expect(button("Restore").disabled).toBe(false));
        expect(plans(calls).at(-1)?.body?.target).toBe(value || undefined);
        expect(text()).not.toContain("Use a full path");
      } else {
        expect(text()).toContain("Use a full path that starts with /");
        expect(button("Restore").disabled).toBe(true);
        expect(sheet().querySelector('[data-slot="skeleton"]')).toBeNull();
        expect(plans(calls).some((c) => c.body?.target === value)).toBe(false);
      }
    }
    await field.fill("/root/restore");
    await vi.waitFor(() => expect(plans(calls).at(-1)?.body?.target).toBe("/root/restore"));
    await vi.waitFor(() => expect(button("Restore").disabled).toBe(false));
    button("Restore").click();
    await vi.waitFor(() => expect(starts(calls)).toHaveLength(1));
    expect(starts(calls)[0]!.body).toMatchObject({ mode: "directory", target: "/root/restore" });
  });
  it("names the given items a snapshot lacks and keeps the given paths across snapshots", async () => {
    const site = "path:/srv/sites/demo";
    const calls = api((c) =>
      c.path.endsWith(`/snapshots/${snaps[0]!.id}`)
        ? { body: { items: items.filter((i) => i.key !== site) } }
        : undefined,
    );
    updateSession({ sudoUntil: Date.now() + 600_000 });
    await using screen = await render(
      <RestoreSheet
        open
        start={{
          set,
          storage: "s1",
          items: [site, "volume:docker/gone"],
          subpaths: { [site]: ["public"] },
        }}
        onOpenChange={() => {}}
      />,
    );
    const pick = async (i: number) => {
      await screen.getByRole("combobox", { name: "Snapshot" }).click();
      await screen.getByRole("option", { name: new RegExp(snaps[i]!.short_id) }).click();
    };
    const lacking = async (names: string) => {
      await vi.waitFor(() => expect(text()).toContain(`Not in this snapshot: ${names}.`));
    };
    await lacking("Site demo, Volume gone");
    expect(button("Restore").disabled).toBe(true);
    expect(plans(calls)).toHaveLength(0);
    for (const i of [1, 0, 2]) {
      await pick(i);
      if (i === 0) {
        await lacking("Site demo, Volume gone");
        expect(button("Restore").disabled).toBe(true);
        continue;
      }
      await lacking("Volume gone");
      await vi.waitFor(() => expect(plans(calls).at(-1)?.body?.snapshot).toBe(snaps[i]!.id));
      expect(plans(calls).at(-1)!.body).toMatchObject({
        items: [site],
        subpaths: { [site]: ["public"] },
      });
      expect(text()).toContain("Only 1 path: public");
      expect(checked("Site demo")).toBe(true);
      await vi.waitFor(() => expect(button("Restore").disabled).toBe(false));
    }
    button("Restore").click();
    await vi.waitFor(() => expect(starts(calls)).toHaveLength(1));
    expect(starts(calls)[0]!.body).toMatchObject({
      snapshot: snaps[2]!.id,
      items: [site],
      subpaths: { [site]: ["public"] },
    });
  });

  it("browses another server's snapshot without downloads and says when no PostgreSQL is here", async () => {
    const calls = api((c) => {
      if (c.path === "/api/v1/postgres") return { body: { items: [] } };
      if (c.path.endsWith("/foreign/plan"))
        return {
          body: {
            ...planFor(c.body!),
            blockers:
              c.body!.mode !== "directory" && (c.body!.items as string[]).includes("pg:i1/shop")
                ? ["main/shop: choose a PostgreSQL instance on this server"]
                : [],
          },
        };
      if (c.path.endsWith("/foreign/files"))
        return {
          body: {
            truncated: false,
            entries:
              c.body!.path === "public"
                ? [{ name: "index.html", type: "file", size: 10, mtime: snaps[0]!.time }]
                : [{ name: "public", type: "dir", size: 0, mtime: snaps[0]!.time }],
          },
        };
      return undefined;
    });
    updateSession({ sudoUntil: Date.now() + 600_000 });
    const foreign = {
      keys: "KEYS TEXT",
      source: "aa00000000000002",
      set: "far-data",
      snapshots: snaps.slice(0, 3).map((x) => ({ ...x, panel: false })),
    };
    await using screen = await render(
      <Sheet open>
        <SheetContent size="md">
          <RestoreView foreign={foreign} onClose={() => {}} />
        </SheetContent>
      </Sheet>,
    );
    await vi.waitFor(() => expect(text()).toContain("Site demo"));
    expect(text()).toContain("far-data of another server");
    expect(text()).toContain("comes back with Prepare restore");
    expect(sheet().querySelectorAll('[role="checkbox"]')).toHaveLength(3);
    await vi.waitFor(() => expect(text()).toContain("no PostgreSQL instance yet"));
    await vi.waitFor(() => expect(text()).toContain("choose a PostgreSQL instance on this server"));
    expect(button("Restore").disabled).toBe(true);
    const plan = calls.filter((c) => c.path.endsWith("/foreign/plan")).at(-1)!;
    expect(plan.body).toMatchObject({
      keys: "KEYS TEXT",
      source: "aa00000000000002",
      snapshot: snaps[0]!.id,
    });
    expect(plan.body!.instances).toEqual({});
    tab("Into a folder").click();
    await vi.waitFor(() => expect(button("Restore").disabled).toBe(false));
    expect(text()).not.toContain("no PostgreSQL instance yet");
    [...sheet().querySelectorAll("li")]
      .find((l) => l.textContent?.includes("Site demo"))!
      .querySelector<HTMLButtonElement>("button")!
      .click();
    await vi.waitFor(() => expect(text()).toContain("public"));
    expect(sheet().querySelector('[aria-label^="Download"]')).toBeNull();
    await screen.getByRole("button", { name: "Open public" }).click();
    await vi.waitFor(() => expect(text()).toContain("index.html"));
    expect(sheet().querySelector('[aria-label^="Download"]')).toBeNull();
    const lists = calls.filter((c) => c.path.endsWith("/foreign/files")).map((c) => c.body);
    expect(lists).toEqual([
      {
        keys: "KEYS TEXT",
        source: "aa00000000000002",
        snapshot: snaps[0]!.id,
        item: "path:/srv/sites/demo",
      },
      {
        keys: "KEYS TEXT",
        source: "aa00000000000002",
        snapshot: snaps[0]!.id,
        item: "path:/srv/sites/demo",
        path: "public",
      },
    ]);
    expect(calls.some((c) => [...c.query.values()].some((v) => v.includes("KEYS")))).toBe(false);
    expect(calls.some((c) => c.path.includes("/backups/sets/"))).toBe(false);
  });
});
