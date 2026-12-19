import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import type { BackupSet } from "@/api/gen";
import { enableMapSet } from "immer";
import { userEvent } from "vite-plus/test/browser";
import { render } from "../../../test/render";
import { updateSession } from "@/session";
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
