import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { enableMapSet } from "immer";
import { render } from "../../../test/render";
import { updateSession } from "@/session";
import { setServerZone } from "@/composables/datetime";
import CopiesTab from "./CopiesTab";

enableMapSet();

const time = "2026-12-18T03:00:00Z";
const safety = {
  size: 9000,
  snapshots: [
    {
      id: "f".repeat(64),
      short_id: "ffffffff",
      time,
      reason: "restore:/srv/sites/demo",
      volumes: [],
      paths: ["/srv/sites/demo"],
      total: 6144,
      added: 5120,
    },
    {
      id: "e".repeat(64),
      short_id: "eeeeeeee",
      time,
      reason: "update:web",
      volumes: [{ runtime: "docker", name: "appdata" }],
      total: 2048,
      added: 1024,
    },
  ],
};
const copy = (id: string, running = false) => ({
  id,
  created: time,
  set_id: "set1",
  set_name: "data",
  snapshot: "00aa0000",
  items: ["/srv/sites/demo"],
  path: `/opt/ingrest/data/backups/restores/${id}`,
  size: 4096,
  running,
});
const done = "019b2f00-0000-7000-8000-000000000001";
const busy = "019b2f00-0000-7000-8000-000000000002";
const far = "019b2f00-0000-7000-8000-000000000003";

type Call = { method: string; path: string; body?: Record<string, unknown> };

function api() {
  const calls: Call[] = [];
  let copies = [
    copy(busy, true),
    copy(done),
    { ...copy(far), set_id: "", set_name: "far-data", foreign: true },
  ];
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
    const body =
      input.method === "POST"
        ? ((await input.clone().json()) as Record<string, unknown>)
        : undefined;
    calls.push({ method: input.method, path: url.pathname, body });
    let out: unknown = {};
    let status = 200;
    if (input.method === "DELETE" && url.pathname.includes("/restore-copies/")) {
      copies = copies.filter((c) => !url.pathname.endsWith(c.id));
      status = 204;
    } else if (url.pathname.endsWith("/backups/restore-copies"))
      out = { copies, keep: 3, path: "/opt/ingrest/data/backups/restores" };
    else if (url.pathname.endsWith("/backups/safety")) out = safety;
    else if (url.pathname.endsWith("/restore")) {
      out = { job_id: "j1" };
      status = 202;
    } else if (url.pathname.endsWith("/logs"))
      out = {
        items: url.searchParams.get("after")
          ? []
          : [
              {
                seq: 1,
                at: "2026-12-18T03:00:05Z",
                line: `Restored into /opt/ingrest/data/backups/restores/${done}/srv/sites/demo/and/a/long/path/that/never/wraps`,
              },
            ],
      };
    else if (url.pathname.endsWith("/jobs/j1"))
      out = {
        id: "j1",
        kind: "backups.safety.restore",
        status: "succeeded",
        created_at: time,
        result: {
          key: "path:/srv/sites/demo",
          kind: "path",
          label: "/srv/sites/demo",
          action: "files",
          target: `/opt/ingrest/data/backups/restores/${done}`,
        },
      };
    return new Response(status === 204 ? null : JSON.stringify(out), {
      status,
      headers: { "Content-Type": "application/json" },
    });
  });
  return calls;
}

const dialog = () =>
  document.querySelector<HTMLElement>('[data-slot="dialog-content"]:not([data-closed])');
const inDialog = (name: string) =>
  [...(dialog()?.querySelectorAll<HTMLElement>("button, [role=tab]") ?? [])].find(
    (b) => b.textContent?.trim() === name,
  )!;
const row = (text: string) =>
  [...document.querySelectorAll<HTMLElement>("tr")].find((r) => r.textContent?.includes(text))!;

afterEach(() => {
  vi.unstubAllGlobals();
  updateSession({ sudoUntil: 0 });
  setServerZone("");
});

describe("CopiesTab", () => {
  it("restores folders and volumes from their snapshots with their own words", async () => {
    const calls = api();
    setServerZone("Pacific/Honolulu");
    updateSession({ sudoUntil: Date.now() + 600_000 });
    await using screen = await render(<CopiesTab />);
    await vi.waitFor(() =>
      expect(document.body.textContent).toContain("restoring /srv/sites/demo"),
    );
    expect(document.body.textContent).toContain("updating web");
    const folderRow = row("restoring /srv/sites/demo");
    expect(folderRow.textContent).toContain("6 KB");
    expect(folderRow.querySelector("[title]")?.getAttribute("title")).toBe("5 KB new data");

    [...folderRow.querySelectorAll("button")].find((b) => b.textContent === "Restore")!.click();
    await vi.waitFor(() => expect(dialog()?.textContent).toContain("Restore /srv/sites/demo"));
    expect(inDialog("As a copy").getAttribute("aria-selected")).toBe("true");
    expect(dialog()!.textContent).toContain("the 3 newest copies are kept");
    inDialog("Over the current folder").click();
    await vi.waitFor(() =>
      expect(dialog()!.textContent).toContain("A snapshot of them is taken first"),
    );
    inDialog("Cancel").click();
    await vi.waitFor(() => expect(dialog()).toBeNull());

    [...row("updating web").querySelectorAll("button")]
      .find((b) => b.textContent === "Restore")!
      .click();
    await vi.waitFor(() => expect(dialog()?.textContent).toContain("Restore volume appdata"));
    expect(inDialog("Into a new volume").getAttribute("aria-selected")).toBe("true");
    expect(dialog()!.querySelector<HTMLInputElement>("#safety-name")?.placeholder).toBe(
      "appdata-restored-eeeeeeee",
    );
    inDialog("Restore").click();
    await vi.waitFor(() =>
      expect(calls.filter((c) => c.path.endsWith("/restore"))).toHaveLength(1),
    );
    expect(calls.filter((c) => c.path.endsWith("/restore")).at(-1)?.path).toContain(
      `/backups/safety/${"e".repeat(64)}/restore`,
    );
    expect(calls.filter((c) => c.path.endsWith("/restore")).at(-1)?.body).toEqual({
      volume: "docker/appdata",
      mode: "new",
    });
    inDialog("Close").click();
    await vi.waitFor(() => expect(dialog()).toBeNull());

    [...row("restoring /srv/sites/demo").querySelectorAll("button")]
      .find((b) => b.textContent === "Restore")!
      .click();
    await vi.waitFor(() => expect(dialog()?.textContent).toContain("Restore /srv/sites/demo"));
    expect(inDialog("As a copy").getAttribute("aria-selected")).toBe("true");
    inDialog("Over the current folder").click();
    await vi.waitFor(() =>
      expect(inDialog("Over the current folder").getAttribute("aria-selected")).toBe("true"),
    );
    inDialog("Restore").click();
    await vi.waitFor(() =>
      expect(calls.filter((c) => c.path.endsWith("/restore"))).toHaveLength(2),
    );
    expect(calls.filter((c) => c.path.endsWith("/restore")).at(-1)?.body).toEqual({
      item: "path:/srv/sites/demo",
      mode: "original",
    });
    await vi.waitFor(() => expect(dialog()!.textContent).toContain("and/a/long/path"));
    expect(dialog()!.textContent).toContain("17:00:05");
    for (const el of dialog()!.querySelectorAll("button"))
      expect(el.getBoundingClientRect().right).toBeLessThanOrEqual(window.innerWidth + 1);
    await vi.waitFor(() =>
      expect(
        [...dialog()!.querySelectorAll("a")].map(
          (a) => new URL(a.href).pathname + new URL(a.href).search,
        ),
      ).toContain(
        `/files?path=${encodeURIComponent(`/opt/ingrest/data/backups/restores/${done}`)}`,
      ),
    );
    expect(screen.container).toBeDefined();
  });

  it("lists restore copies and deletes only finished ones", async () => {
    const calls = api();
    updateSession({ sudoUntil: Date.now() + 600_000 });
    await using screen = await render(<CopiesTab />);
    await vi.waitFor(() => expect(row(busy)).toBeDefined());
    expect(document.body.textContent).toContain("the 3 newest stay");
    expect(row(busy).textContent).toContain("Restoring");
    expect(row(done).textContent).not.toContain("Restoring");
    expect(row(done).textContent).toContain("data · 00aa0000");
    expect(row(done).textContent).not.toContain("another server");
    expect(row(far).textContent).toContain("far-data of another server · 00aa0000");
    expect(window.innerWidth).toBeLessThan(640);
    await vi.waitFor(() => expect(document.querySelectorAll("table")).toHaveLength(2));
    for (const table of document.querySelectorAll("table"))
      expect(table.scrollWidth).toBeLessThanOrEqual(table.parentElement!.clientWidth + 1);
    const open = row(done).querySelector<HTMLAnchorElement>('a[aria-label="Open in Files"]')!;
    expect(new URL(open.href).searchParams.get("path")).toBe(
      `/opt/ingrest/data/backups/restores/${done}`,
    );

    row(busy).querySelector<HTMLElement>('button[aria-label="Actions"]')!.click();
    const item = await vi.waitFor(() => {
      const el = document.querySelector<HTMLElement>("[role=menu] [role=menuitem]");
      expect(el).not.toBeNull();
      return el!;
    });
    expect(item.getAttribute("aria-disabled")).toBe("true");
    await screen.getByRole("menuitem", { name: "Delete" }).click({ force: true });
    expect(document.querySelector("[role=alertdialog]")).toBeNull();
    document.body.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    await vi.waitFor(() => expect(document.querySelector("[role=menu]")).toBeNull());

    row(done).querySelector<HTMLElement>('button[aria-label="Actions"]')!.click();
    await screen.getByRole("menuitem", { name: "Delete" }).click();
    const confirm = await vi.waitFor(() => {
      const d = document.querySelector<HTMLElement>("[role=alertdialog]");
      expect(d?.textContent).toContain(`/opt/ingrest/data/backups/restores/${done}`);
      return d!;
    });
    [...confirm.querySelectorAll("button")].find((b) => b.textContent === "Delete")!.click();
    await vi.waitFor(() => expect(row(done)).toBeUndefined());
    expect(calls.filter((c) => c.method === "DELETE").map((c) => c.path)).toEqual([
      `/api/v1/backups/restore-copies/${done}`,
    ]);
    expect(row(busy)).toBeDefined();
  });

  it("leaves out restore copies on a server that has none", async () => {
    vi.stubGlobal("fetch", async (input: Request) => {
      const url = new URL(input.url);
      const missing = url.pathname.endsWith("/backups/restore-copies");
      return new Response(JSON.stringify(missing ? { status: 404, title: "Not Found" } : safety), {
        status: missing ? 404 : 200,
        headers: { "Content-Type": "application/json" },
      });
    });
    await using screen = await render(<CopiesTab />);
    await vi.waitFor(() =>
      expect(document.body.textContent).toContain("restoring /srv/sites/demo"),
    );
    await new Promise((r) => setTimeout(r, 200));
    expect(screen.container.textContent).not.toContain("Restore copies");
    expect(screen.container.textContent).not.toContain("Not Found");
  });
});
