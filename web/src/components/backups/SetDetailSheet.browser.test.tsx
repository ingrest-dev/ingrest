import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import type { BackupSet } from "@/api/gen";
import { enableMapSet } from "immer";
import { useState } from "react";
import { userEvent } from "vite-plus/test/browser";
import { render } from "../../../test/render";
import { updateSession } from "@/session";
import { useRoute } from "@/lib/nav";
import SetDetailSheet from "./SetDetailSheet";

enableMapSet();

const snap = {
  id: "20261108T090039Z",
  short_id: "20261108T090039Z",
  time: "2026-11-08T09:00:39Z",
  storage_id: "s1",
  added: 1000,
};
const old = {
  ...snap,
  id: "20261101T080000Z",
  short_id: "20261101T080000Z",
  time: "2026-11-01T08:00:00Z",
};
const items = [
  {
    key: "panel",
    kind: "panel",
    label: "Ingrest",
    paths: [],
    file: "panel.tar.zst",
    size: 11_000_000,
  },
  {
    key: "pg:main/app",
    kind: "pg",
    label: "main/app",
    paths: [],
    file: "postgres/main/app.sql.zst",
    size: 2048,
  },
];
const set = {
  id: "set1",
  name: "nightly",
  enabled: true,
  spec: { format: "archive", sources: [], storages: ["s1"] },
  repos: [{ storage_id: "s1", storage_name: "Local", snapshots: 1 }],
} as unknown as BackupSet;

afterEach(() => {
  vi.unstubAllGlobals();
  updateSession({ sudoUntil: 0 });
});

describe("SetDetailSheet downloads", () => {
  it("downloads from the snapshot row, not from the restore form", async () => {
    vi.stubGlobal("fetch", async (input: Request) => {
      const url = new URL(input.url);
      if (url.pathname.endsWith("/account/download-link"))
        return Response.json({ url: ((await input.json()) as { path: string }).path });
      const body = url.pathname.endsWith("/snapshots")
        ? { items: [snap] }
        : url.pathname.endsWith("/restore/plan")
          ? { blockers: [], items: [] }
          : { items };
      return new Response(JSON.stringify(body), {
        headers: { "Content-Type": "application/json" },
      });
    });
    updateSession({ sudoUntil: Date.now() + 600_000 });
    const clicked: string[] = [];
    vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function (
      this: HTMLAnchorElement,
    ) {
      clicked.push(this.href);
    });
    await using screen = await render(<SetDetailSheet set={set} open />);
    await screen.getByRole("button", { name: "Download" }).click();
    const menu = await vi.waitFor(() => {
      const el = document.querySelector<HTMLElement>("[role=menu]");
      expect(el?.textContent).toContain("main/app");
      return el!;
    });
    expect(menu.textContent).toContain("tar.zst");
    expect(menu.textContent).toContain("sql.zst");
    [...menu.querySelectorAll<HTMLElement>("[role=menuitem]")]
      .find((m) => m.textContent?.includes("main/app"))!
      .click();
    await vi.waitFor(() => expect(clicked).toHaveLength(1));
    const u = new URL(clicked[0]!);
    expect(u.pathname).toBe("/api/v1/backups/sets/set1/snapshots/20261108T090039Z/download");
    expect(u.searchParams.get("item")).toBe("pg:main/app");
    expect(u.searchParams.get("storage")).toBe("s1");

    await screen.getByRole("button", { name: "Restore" }).click();
    await vi.waitFor(() =>
      expect(document.querySelector('[data-slot="sheet-title"]')?.textContent).toBe("Restore"),
    );
    await vi.waitFor(() => expect(document.body.textContent).toContain("Database app"));
    const sheet = document.querySelector<HTMLElement>('[data-slot="sheet-content"]')!;
    expect(
      [...sheet.querySelectorAll("button")].some((b) => b.textContent?.includes("Download")),
    ).toBe(false);
  });
});

describe("SetDetailSheet run history", () => {
  it("opens the runs as a view of the same sheet and goes back to the detail", async () => {
    const run = {
      id: "r1",
      kind: "backup",
      status: "ok",
      trigger: "schedule",
      started_at: "2026-11-08T09:00:00Z",
      finished_at: "2026-11-08T09:00:39Z",
      duration: 39,
      snapshot: "20261108T090039Z",
      added: 1000,
      total: 5000,
      warnings: [],
    };
    vi.stubGlobal("fetch", async (input: Request) => {
      const url = new URL(input.url);
      const body = url.pathname.endsWith("/runs")
        ? { items: [run] }
        : url.pathname.endsWith("/snapshots")
          ? { items: [snap] }
          : { items };
      return new Response(JSON.stringify(body), {
        headers: { "Content-Type": "application/json" },
      });
    });
    await using screen = await render(<SetDetailSheet set={set} open />);
    const sheets = () => document.querySelectorAll<HTMLElement>('[data-slot="sheet-content"]');
    const title = () => document.querySelector('[data-slot="sheet-title"]')?.textContent;
    await vi.waitFor(() => expect(title()).toBe("nightly"));
    for (let round = 0; round < 2; round++) {
      await screen.getByRole("button", { name: "Actions" }).click();
      await screen.getByRole("menuitem", { name: "Run history" }).click();
      await vi.waitFor(() => expect(title()).toBe("Run history · nightly"));
      await vi.waitFor(() => expect(sheets()[0]!.textContent).toContain("20261108T090039Z"));
      expect(sheets()).toHaveLength(1);
      expect(document.querySelector('[data-slot="dialog-content"]')).toBeNull();
      const back = sheets()[0]!.querySelector<HTMLElement>('[data-slot="sheet-footer"] button')!;
      expect(back.textContent).toBe("Back");
      expect(back.getBoundingClientRect().height).toBe(32);
      back.click();
      await vi.waitFor(() => expect(title()).toBe("nightly"));
      await expect.element(screen.getByRole("button", { name: "Download" })).toBeVisible();
      expect(sheets()).toHaveLength(1);
    }
  });
});

describe("SetDetailSheet panel rollback", () => {
  const panelSource = { kind: "panel" };
  const panelItem = items[0]!;
  const siteItem = {
    key: "path:/srv/sites",
    kind: "path",
    label: "/srv/sites",
    paths: ["/srv/sites"],
  };
  const withSpec = (spec: object, extra: object = {}) =>
    ({ ...set, ...extra, spec: { storages: ["s1"], ...spec } }) as unknown as BackupSet;
  const title = () => document.querySelector('[data-slot="sheet-title"]')?.textContent;
  const where = () => document.querySelector('[data-testid="where"]')?.textContent;
  const restores = () =>
    [...document.querySelectorAll<HTMLButtonElement>('[data-slot="sheet-content"] button')].filter(
      (e) => e.textContent === "Restore",
    );
  function Where() {
    return <output data-testid="where">{useRoute().fullPath}</output>;
  }
  function stub(contents: Record<string, unknown[] | number | Promise<unknown[]>>) {
    const reads: string[] = [];
    vi.stubGlobal("fetch", async (input: Request) => {
      const url = new URL(input.url);
      if (url.pathname.endsWith("/snapshots")) {
        return Response.json({ items: [snap, old] });
      }
      const m = /\/snapshots\/([^/]+)$/.exec(url.pathname);
      if (m) {
        reads.push(m[1]!);
        const c = (await contents[m[1]!]) ?? [];
        return typeof c === "number"
          ? Response.json({ title: "boom", status: c }, { status: c })
          : Response.json({ items: c });
      }
      return Response.json({ items: [], blockers: [] });
    });
    return reads;
  }

  it("goes to the panel restore wizard only for a snapshot that holds nothing but the panel", async () => {
    const reads = stub({ [snap.id]: [panelItem], [old.id]: [panelItem, siteItem] });
    const panelSet = withSpec({ format: "restic", sources: [panelSource] });
    await using _screen = await render(
      <>
        <Where />
        <SetDetailSheet set={panelSet} open />
      </>,
    );
    await vi.waitFor(() => expect(restores()).toHaveLength(2));
    restores()[1]!.click();
    await vi.waitFor(() => expect(title()).toBe("Restore"));
    expect(where()).toBe("/");
    await vi.waitFor(() => expect(document.body.textContent).toContain("/srv/sites"));
    expect(reads.filter((r) => r === old.id)).toHaveLength(1);
    document.querySelector<HTMLButtonElement>('[data-slot="sheet-footer"] button')!.click();
    await vi.waitFor(() => expect(title()).toBe("nightly"));
    await vi.waitFor(() => expect(restores()).toHaveLength(2));
    restores()[0]!.click();
    await vi.waitFor(() => expect(where()).not.toBe("/"));
    const url = new URL(where()!, "http://x");
    expect(url.pathname).toBe("/backups/restore");
    expect(Object.fromEntries(url.searchParams)).toEqual({
      set: "set1",
      storage: "s1",
      snapshot: snap.id,
    });
    expect(title()).toBe("nightly");
  });

  it("drops a slow contents read after a close, another click or another set", async () => {
    const panelSet = withSpec({ format: "restic", sources: [panelSource] });
    const spinning = () => restores().map((b) => !!b.querySelector('[role="status"]'));
    const later = () => {
      let open!: (v: unknown[]) => void;
      const promise = new Promise<unknown[]>((r) => (open = r));
      return { promise, open };
    };
    const settle = () => new Promise((r) => setTimeout(r, 300));

    let slow = later();
    stub({ [snap.id]: slow.promise, [old.id]: [panelItem, siteItem] });
    {
      await using screen = await render(
        <>
          <Where />
          <SetDetailSheet set={panelSet} open />
        </>,
      );
      await vi.waitFor(() => expect(restores()).toHaveLength(2));
      restores()[0]!.click();
      await vi.waitFor(() => expect(spinning()).toEqual([true, false]));
      expect(restores().map((b) => b.disabled)).toEqual([false, false]);
      await screen.rerender(
        <>
          <Where />
          <SetDetailSheet set={panelSet} open={false} />
        </>,
      );
      slow.open([panelItem]);
      await settle();
      expect(where()).toBe("/");
      await screen.rerender(
        <>
          <Where />
          <SetDetailSheet set={panelSet} open />
        </>,
      );
      await vi.waitFor(() => expect(restores()).toHaveLength(2));
      expect(title()).toBe("nightly");
      await vi.waitFor(() => expect(spinning()).toEqual([false, false]));
    }

    slow = later();
    stub({ [snap.id]: slow.promise, [old.id]: [panelItem, siteItem] });
    {
      await using _screen = await render(
        <>
          <Where />
          <SetDetailSheet set={panelSet} open />
        </>,
      );
      await vi.waitFor(() => expect(restores()).toHaveLength(2));
      restores()[0]!.click();
      await vi.waitFor(() => expect(spinning()).toEqual([true, false]));
      restores()[1]!.click();
      await vi.waitFor(() => expect(title()).toBe("Restore"));
      slow.open([panelItem]);
      await settle();
      expect(where()).toBe("/");
      expect(title()).toBe("Restore");
      expect(document.body.textContent).toContain(old.id);
    }

    slow = later();
    stub({ [snap.id]: slow.promise });
    {
      const other = { ...panelSet, id: "set2", name: "weekly" } as BackupSet;
      await using screen = await render(
        <>
          <Where />
          <SetDetailSheet set={panelSet} open />
        </>,
      );
      await vi.waitFor(() => expect(restores()).toHaveLength(2));
      restores()[0]!.click();
      await vi.waitFor(() => expect(spinning()).toEqual([true, false]));
      await screen.rerender(
        <>
          <Where />
          <SetDetailSheet set={other} open />
        </>,
      );
      slow.open([panelItem]);
      await settle();
      expect(where()).toBe("/");
      expect(title()).toBe("weekly");
      await vi.waitFor(() => expect(spinning()).toEqual([false, false]));
    }
  });

  it("drops a slow contents read when the sheet unmounts or shows another view", async () => {
    const panelSet = withSpec({ format: "restic", sources: [panelSource] });
    const later = () => {
      let open!: (v: unknown[]) => void;
      const promise = new Promise<unknown[]>((r) => (open = r));
      return { promise, open };
    };
    const settle = () => new Promise((r) => setTimeout(r, 300));

    let slow = later();
    stub({ [snap.id]: slow.promise });
    {
      await using screen = await render(
        <>
          <Where />
          <SetDetailSheet set={panelSet} open />
        </>,
      );
      await vi.waitFor(() => expect(restores()).toHaveLength(2));
      restores()[0]!.click();
      await screen.rerender(<Where />);
      slow.open([panelItem]);
      await settle();
      expect(where()).toBe("/");
    }

    slow = later();
    stub({ [snap.id]: slow.promise });
    {
      await using screen = await render(
        <>
          <Where />
          <SetDetailSheet set={panelSet} open />
        </>,
      );
      await vi.waitFor(() => expect(restores()).toHaveLength(2));
      restores()[0]!.click();
      await screen.getByRole("button", { name: "Actions" }).click();
      await screen.getByRole("menuitem", { name: "Run history" }).click();
      await vi.waitFor(() => expect(title()).toBe("Run history · nightly"));
      slow.open([panelItem]);
      await settle();
      expect(where()).toBe("/");
      expect(title()).toBe("Run history · nightly");
    }
  });

  it("opens the restore sheet when the contents cannot be read", async () => {
    stub({ [snap.id]: 500 });
    await using _screen = await render(
      <>
        <Where />
        <SetDetailSheet set={withSpec({ format: "restic", sources: [panelSource] })} open />
      </>,
    );
    await vi.waitFor(() => expect(restores()).toHaveLength(2));
    restores()[0]!.click();
    await vi.waitFor(() => expect(title()).toBe("Restore"));
    expect(where()).toBe("/");
  });

  it("keeps the restore sheet when the panel shares the set or the wizard cannot take it", async () => {
    const cases = [
      withSpec({ format: "restic", sources: [panelSource, { kind: "path", path: "/srv/sites" }] }),
      withSpec({ format: "archive", sources: [panelSource] }),
    ];
    for (const s of cases) {
      stub({ [snap.id]: [panelItem], [old.id]: [panelItem] });
      await using _screen = await render(
        <>
          <Where />
          <SetDetailSheet set={s} open />
        </>,
      );
      await vi.waitFor(() => expect(restores()).toHaveLength(2));
      restores()[1]!.click();
      await vi.waitFor(() => expect(title()).toBe("Restore"));
      expect(where()).toBe("/");
    }
    stub({});
    await using _screen = await render(
      <SetDetailSheet
        set={withSpec({ format: "restic", sources: [panelSource] }, { running: { id: "r1" } })}
        open
      />,
    );
    await vi.waitFor(() => expect(restores()).toHaveLength(2));
    for (const e of restores()) expect(e.disabled).toBe(true);
  });
});

describe("SetDetailSheet lost repository", () => {
  it("asks in a dialog before starting over and sends new_repository only after confirm", async () => {
    const runs: unknown[] = [];
    vi.stubGlobal("fetch", async (input: Request) => {
      const url = new URL(input.url);
      if (input.method === "POST" && url.pathname.endsWith("/run")) {
        runs.push(await input.clone().json());
        return new Response(JSON.stringify({ job_id: "j1", run_id: "r1" }), {
          status: 202,
          headers: { "Content-Type": "application/json" },
        });
      }
      return new Response(JSON.stringify({ items: [] }), {
        headers: { "Content-Type": "application/json" },
      });
    });
    updateSession({ sudoUntil: Date.now() + 600_000 });
    const lost = {
      ...set,
      last_run: {
        id: "r0",
        kind: "backup",
        status: "failed",
        error: "repository at s1 is missing although it held 3 snapshots",
        started_at: "2026-11-08T09:00:00Z",
      },
    } as unknown as BackupSet;
    await using screen = await render(<SetDetailSheet set={lost} open />);
    const dialog = () => document.querySelector<HTMLElement>("[role=alertdialog]");
    const open = screen.getByRole("button", { name: "Create a new repository" });
    await open.click();
    await vi.waitFor(() => expect(dialog()?.textContent).toContain("empty repository"));
    expect(screen.container.textContent).not.toContain("Click again");
    [...dialog()!.querySelectorAll("button")].find((b) => b.textContent === "Cancel")!.click();
    await vi.waitFor(() => expect(dialog()).toBeNull());
    expect(runs).toEqual([]);
    await open.click();
    await vi.waitFor(() => expect(dialog()).not.toBeNull());
    [...dialog()!.querySelectorAll("button")]
      .find((b) => b.textContent === "Yes, start empty")!
      .click();
    await vi.waitFor(() => expect(runs).toHaveLength(1));
    expect(runs[0]).toMatchObject({ new_repository: true });
  });
});

describe("SetDetailSheet storage as of", () => {
  it("reads a storage with history as of the chosen time in every request, and only there", async () => {
    const seen: { path: string; at: string | null; body?: Record<string, unknown> }[] = [];
    vi.stubGlobal("fetch", async (input: Request) => {
      const url = new URL(input.url);
      const body =
        input.method === "POST"
          ? ((await input.clone().json()) as Record<string, unknown>)
          : undefined;
      if (url.pathname.endsWith("/account/download-link"))
        return Response.json({ url: body?.path });
      seen.push({ path: url.pathname, at: url.searchParams.get("at"), body });
      const out =
        input.method === "POST" && url.pathname.endsWith("/restore/plan")
          ? { blockers: [], items: [] }
          : input.method === "POST"
            ? { job_id: "j1", run_id: "r1" }
            : url.pathname.endsWith("/jobs/j1")
              ? {
                  id: "j1",
                  kind: "backups.restore",
                  status: "running",
                  created_at: snap.time,
                  started_at: snap.time,
                  updated_at: snap.time,
                }
              : url.pathname.endsWith("/logs")
                ? { items: [] }
                : url.pathname.endsWith("/snapshots")
                  ? { items: [url.searchParams.get("at") ? old : snap] }
                  : { items };
      return new Response(JSON.stringify(out), {
        status: input.method === "POST" && !url.pathname.endsWith("/plan") ? 202 : 200,
        headers: { "Content-Type": "application/json" },
      });
    });
    updateSession({ sudoUntil: Date.now() + 600_000 });
    const clicked: string[] = [];
    vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function (
      this: HTMLAnchorElement,
    ) {
      clicked.push(this.href);
    });
    const two = {
      ...set,
      repos: [
        { storage_id: "s1", storage_name: "Local", snapshots: 1 },
        { storage_id: "s2", storage_name: "Vault", snapshots: 1, history: true },
      ],
    } as unknown as BackupSet;
    await using screen = await render(<SetDetailSheet set={two} open />);
    const shown = () => document.querySelector('[data-slot="sheet-content"]')?.textContent ?? "";
    const input = () => document.querySelector<HTMLInputElement>("#bs-as-of");
    const last = (suffix: string) => seen.filter((r) => r.path.endsWith(suffix)).at(-1);
    const title = () => document.querySelector('[data-slot="sheet-title"]')?.textContent;
    await vi.waitFor(() => expect(last("/snapshots")).toBeDefined());
    expect(input()).toBeNull();

    await screen.getByRole("tab", { name: "Vault" }).click();
    await vi.waitFor(() => expect(input()).not.toBeNull());
    expect(last("/snapshots")?.at).toBeNull();

    const when = "2026-11-20T10:00:00";
    const iso = new Date(when).toISOString();
    const asked = () => seen.filter((r) => r.at).length;
    input()!.focus();
    await userEvent.keyboard("11202026035031{ArrowRight}100000A");
    await vi.waitFor(() => expect(input()?.value).not.toBe(""));
    expect(Number.isNaN(new Date(input()!.value).getTime())).toBe(true);
    expect(document.querySelector('[data-slot="sheet-title"]')?.textContent).toBe("nightly");
    await expect.element(screen.getByRole("button", { name: "Show", exact: true })).toBeDisabled();
    expect(asked()).toBe(0);
    await screen.getByLabelText("Storage as of").fill(when);
    await new Promise((r) => setTimeout(r, 200));
    expect(asked()).toBe(0);
    expect(document.body.textContent).not.toContain("Showing the storage as it was");
    await screen.getByRole("button", { name: "Show", exact: true }).click();
    await vi.waitFor(() => expect(last("/snapshots")?.at).toBe(iso));
    await vi.waitFor(() => expect(shown()).toContain(old.short_id));
    expect(shown()).not.toContain(snap.short_id);
    expect(document.body.textContent).toContain("Showing the storage as it was");

    await screen.getByRole("button", { name: "Download" }).click();
    const menu = await vi.waitFor(() => {
      const el = document.querySelector<HTMLElement>("[role=menu]");
      expect(el?.textContent).toContain("main/app");
      return el!;
    });
    expect(last(`/snapshots/${old.id}`)?.at).toBe(iso);
    [...menu.querySelectorAll<HTMLElement>("[role=menuitem]")]
      .find((m) => m.textContent?.includes("main/app"))!
      .click();
    await vi.waitFor(() => expect(clicked).toHaveLength(1));
    expect(new URL(clicked[0]!).searchParams.get("at")).toBe(iso);

    await screen.getByRole("button", { name: "Restore" }).click();
    await vi.waitFor(() => expect(title()).toBe("Restore"));
    await vi.waitFor(() => expect(last("/restore/plan")).toBeDefined());
    expect(last("/restore/plan")?.body).toMatchObject({ storage: "s2", snapshot: old.id, at: iso });
    expect(last(`/snapshots/${old.id}`)?.at).toBe(iso);
    const start = () =>
      [...document.querySelectorAll<HTMLButtonElement>('[data-slot="sheet-footer"] button')].find(
        (b) => b.textContent === "Restore",
      )!;
    await vi.waitFor(() => expect(start().disabled).toBe(false));
    start().click();
    await vi.waitFor(() => expect(last("/restore")).toBeDefined());
    expect(last("/restore")?.body).toMatchObject({ storage: "s2", snapshot: old.id, at: iso });
    await vi.waitFor(() => expect(shown()).toContain("Restoring"));
    await screen.getByRole("button", { name: "Back" }).click();
    await vi.waitFor(() => expect(title()).toBe("nightly"));
    await expect
      .poll(() => document.querySelector("[role=dialog]")?.contains(document.activeElement))
      .toBe(true);
    expect(new Date(input()!.value).toISOString()).toBe(iso);

    await screen.getByLabelText("Storage as of").fill("2026-11-21T10:00:00");
    await userEvent.keyboard("{Enter}");
    await vi.waitFor(() =>
      expect(last("/snapshots")?.at).toBe(new Date("2026-11-21T10:00:00").toISOString()),
    );

    await screen.getByRole("button", { name: "Now" }).click();
    await vi.waitFor(() => expect(input()?.value).toBe(""));
    await vi.waitFor(() => expect(shown()).toContain(snap.short_id));
    expect(shown()).not.toContain(old.short_id);

    await screen.getByLabelText("Storage as of").fill(when);
    await screen.getByRole("button", { name: "Show", exact: true }).click();
    await vi.waitFor(() => expect(shown()).toContain(old.short_id));
    await screen.getByRole("tab", { name: "Local" }).click();
    await vi.waitFor(() => expect(input()).toBeNull());
    expect(
      new Set(seen.filter((r) => r.path.endsWith("/snapshots") && r.at).map((r) => r.at)),
    ).toEqual(new Set([iso, new Date("2026-11-21T10:00:00").toISOString()]));
    await screen.getByRole("tab", { name: "Vault" }).click();
    await vi.waitFor(() => expect(input()?.value).toBe(""));
    await vi.waitFor(() => expect(shown()).toContain(snap.short_id));
    expect(shown()).not.toContain(old.short_id);
  });
});

describe("SetDetailSheet of a computer", () => {
  it("waits for the computer and shows its copies once it is connected", async () => {
    let connected = false;
    let asked = 0;
    vi.stubGlobal("fetch", async () => {
      asked++;
      return connected
        ? Response.json({ items: [{ ...snap, storage_id: "s1" }] })
        : new Response(JSON.stringify({ status: 409, code: "device_offline", detail: "away" }), {
            status: 409,
            headers: { "Content-Type": "application/problem+json" },
          });
    });
    const pc = { ...set, spec: { ...set.spec, format: "restic" } } as BackupSet;
    function Page() {
      const [on, setOn] = useState(false);
      return (
        <>
          <button
            onClick={() => {
              connected = true;
              setOn(true);
            }}
          >
            connect
          </button>
          <SetDetailSheet set={pc} device={{ platform: "linux", connected: on }} open />
        </>
      );
    }
    await using screen = await render(<Page />);
    await expect
      .element(screen.getByText("The computer is not connected.", { exact: false }))
      .toBeVisible();
    await expect.poll(() => asked).toBe(1);
    [...document.querySelectorAll("button")].find((b) => b.textContent === "connect")!.click();
    await expect.element(screen.getByRole("button", { name: "Restore" })).toBeVisible();
    await screen.getByRole("button", { name: "Actions" }).click();
    await expect.element(screen.getByRole("menuitem", { name: "Run now" })).toBeVisible();
    expect(document.querySelectorAll("[role=menuitem]")).toHaveLength(4);
  });
});
