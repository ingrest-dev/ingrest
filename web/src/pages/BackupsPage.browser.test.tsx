import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import type { BackupStorage, StorageAccessState } from "@/api/gen";
import { userEvent } from "vite-plus/test/browser";
import { render } from "../../test/render";
import { LOCAL_NODE, setCurrentNode } from "@/composables/node";
import { updateSession } from "@/session";
import BackupsPage from "./BackupsPage";

const storage = {
  id: "01a16e00-0000-7000-8000-0000000000b1",
  name: "dav",
  kind: "rclone",
  provider: "nextcloud",
  url: "c.example.com · b",
  encrypt: true,
  has_secret: true,
  features: { restic: true, archive: true, pitr: false, free_space: false },
  created_at: "2026-11-13T00:00:00Z",
} as unknown as BackupStorage;

const set = {
  id: "01a16e00-0000-7000-8000-0000000000c1",
  name: "files",
  enabled: true,
  repos: [{ storage: "01a16e00-0000-7000-8000-0000000000b1", storage_name: "dav" }],
  spec: {
    sources: [{ kind: "path", path: "/srv" }],
    storages: [storage.id],
    schedule: "@daily",
    keep: { hourly: 0, daily: 7, weekly: 0, monthly: 0, yearly: 0 },
    check: false,
    test_restore: false,
    notify: false,
  },
};

let access: StorageAccessState;
let exports: Record<string, { status: number; body: unknown }>;
let saves: { kind: string; body: unknown }[];
let hold: unknown;
let failed: unknown;
let more: { sets: unknown[]; storages: unknown[] };
let resumed: number;
let dismissed: number;

function respond(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

beforeEach(() => {
  exports = {};
  saves = [];
  hold = undefined;
  failed = undefined;
  more = { sets: [], storages: [] };
  resumed = 0;
  dismissed = 0;
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    if (path === "/account/download-link") return respond({ url: (await input.json()).path });
    if (path === "/backups")
      return respond({
        sets: [set, ...more.sets],
        storages: [storage, ...more.storages],
        keys: { stale: false, exported_at: "2026-11-13T00:00:00Z" },
        access,
        restore_hold: hold,
        restore_failed: failed,
        timezone: "UTC",
        restic: "0.18.1",
      });
    if (path === "/backups/safety") return respond({ snapshots: [] });
    if (path === "/backups/restore-copies")
      return respond({ copies: [], keep: 3, path: "/opt/ingrest/data/backups/restores" });
    if (path === "/backups/restore-failed" && input.method === "DELETE") {
      dismissed++;
      failed = undefined;
      return new Response(null, { status: 204 });
    }
    if (path === "/backups/restore-hold" && input.method === "DELETE") {
      resumed++;
      hold = undefined;
      return new Response(null, { status: 204 });
    }
    const saved = /^\/backups\/exports\/([a-z-]+)\/saved$/.exec(path);
    if (saved && input.method === "PUT") {
      saves.push({ kind: saved[1], body: await input.json() });
      return new Response(null, { status: 204 });
    }
    const shown = /^\/backups\/exports\/([a-z-]+)$/.exec(path);
    if (shown) {
      const reply = exports[shown[1]];
      return respond(reply.body, reply.status);
    }
    return respond({ items: [] });
  });
});
afterEach(() => vi.unstubAllGlobals());

const title = "Storage access is not saved outside the server";
const stale = "The storage access file is outdated";

describe("backups page", () => {
  it.each([
    [{ needed: true, stale: true }, title],
    [{ needed: true, stale: true, exported_at: "2026-11-13T00:00:00Z" }, stale],
    [{ needed: true, stale: false, exported_at: "2026-11-13T00:00:00Z" }, null],
    [{ needed: false, stale: true }, null],
  ] as [StorageAccessState, string | null][])(
    "storage access banner for %o",
    async (state, want) => {
      access = state;
      await using screen = await render(<BackupsPage />);
      await expect.element(screen.getByText("files", { exact: true })).toBeVisible();
      const button = screen.getByRole("button", { name: "Save storage access" });
      if (want) {
        await expect.element(screen.getByText(want)).toBeVisible();
        await expect.element(button).toBeVisible();
      } else {
        await expect.element(button).not.toBeInTheDocument();
      }
      expect(document.body.textContent).not.toContain("Recovery keys are not saved");
    },
  );
});

it("shows the account space of an rclone storage", async () => {
  access = { needed: true, stale: false, exported_at: "2026-11-13T00:00:00Z" };
  storage.quota = { free: 5 * 2 ** 30, total: 20 * 2 ** 30, checked_at: "2026-11-13T00:00:00Z" };
  try {
    await using screen = await render(<BackupsPage />, { path: "/backups#storages" });
    await screen.getByRole("tab", { name: /Storages/ }).click();
    await expect.element(screen.getByText("5 GB free of 20 GB")).toBeVisible();
  } finally {
    delete storage.quota;
  }
});

it("marks a storage whose sign-in failed", async () => {
  storage.auth = { error: "invalid_grant", at: "2026-11-14T00:00:00Z" };
  storage.check_error = "rclone: couldn't fetch token";
  try {
    await using screen = await render(<BackupsPage />, { path: "/backups#storages" });
    await screen.getByRole("tab", { name: /Storages/ }).click();
    await expect.element(screen.getByText("Connect again")).toBeVisible();
  } finally {
    delete storage.auth;
    delete storage.check_error;
  }
});

it.each([
  [
    { state: "ok", history_days: 30, hidden_bytes: 2 * 2 ** 30 },
    true,
    "check ok",
    "30-day history · 2 GB hidden",
  ],
  [{ state: "failed", history_days: 30, hidden_bytes: 0 }, true, "Not protected", null],
  [undefined, true, "Protection not checked", null],
  [{ state: "failed", history_days: 0, hidden_bytes: 0 }, false, "check ok", null],
] as const)("storage protection %o, protected %s", async (protection, on, badge, note) => {
  access = { needed: true, stale: false, exported_at: "2026-11-13T00:00:00Z" };
  Object.assign(storage, {
    kind: "s3",
    provider: "s3",
    encrypt: false,
    checked_at: "2026-11-23T00:00:00Z",
    protected: on,
    protection: protection && { ...protection, problems: [], checked_at: "2026-11-23T00:00:00Z" },
  });
  try {
    await using screen = await render(<BackupsPage />, { path: "/backups#storages" });
    await screen.getByRole("tab", { name: /Storages/ }).click();
    await expect.element(screen.getByText(badge, { exact: true })).toBeVisible();
    const shield = screen.getByRole("img", { name: "Protected storage" });
    if (note) {
      await expect.element(screen.getByText(note)).toBeVisible();
      await expect.element(shield).toBeVisible();
    } else {
      await expect.element(shield).not.toBeInTheDocument();
      expect(document.body.textContent).not.toContain("history");
    }
    if (!on) expect(document.body.textContent).not.toContain("Not protected");
  } finally {
    Object.assign(storage, { kind: "rclone", provider: "nextcloud", encrypt: true });
    for (const k of ["checked_at", "protected", "protection"])
      delete (storage as Record<string, unknown>)[k];
  }
});

describe("keys and storage access export", () => {
  const keysText = "# Ingrest backup keys\nRESTIC_REPOSITORY='/srv/b/x'\nRESTIC_PASSWORD='pw'\n";
  const generated = "2026-12-18T10:00:00Z";

  async function openFromMenu(screen: Awaited<ReturnType<typeof render>>, item: string) {
    await screen.getByRole("button", { name: "Actions" }).click();
    await screen.getByRole("menuitem", { name: item }).click();
  }

  it("shows the keys without marking them and marks them once copied", async () => {
    access = { needed: false, stale: false };
    exports.keys = {
      status: 200,
      body: { text: keysText, generated_at: generated, complete: true, version: "v-keys" },
    };
    const write = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
    try {
      await using screen = await render(<BackupsPage />);
      await openFromMenu(screen, "Save recovery keys");
      const dialog = screen.getByRole("dialog", { name: "Recovery keys" });
      await expect.element(dialog.getByText("RESTIC_PASSWORD='pw'")).toBeVisible();
      expect(saves).toEqual([]);
      await dialog.getByRole("button", { name: "Copy" }).click();
      await expect.poll(() => saves).toEqual([{ kind: "keys", body: { version: "v-keys" } }]);
      expect(write).toHaveBeenCalledWith(keysText);
      await expect.element(dialog.getByRole("button", { name: "Copied" })).toBeVisible();
    } finally {
      write.mockRestore();
    }
  });

  it("marks a download but never an incomplete text", async () => {
    access = { needed: true, stale: true };
    const names: string[] = [];
    const click = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function (
      this: HTMLAnchorElement,
    ) {
      names.push(this.download);
    });
    const write = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
    try {
      exports["storage-access"] = {
        status: 200,
        body: {
          text: "[ig1]\ntype = s3\n",
          generated_at: generated,
          complete: true,
          version: "v-access",
        },
      };
      await using screen = await render(<BackupsPage />);
      await screen.getByRole("button", { name: "Save storage access" }).click();
      const dialog = screen.getByRole("dialog", { name: "Storage access" });
      await dialog.getByRole("button", { name: "Download" }).click();
      await expect
        .poll(() => saves)
        .toEqual([{ kind: "storage-access", body: { version: "v-access" } }]);
      expect(names).toEqual(["ingrest-storage-access.conf"]);
      await userClose(screen);

      saves = [];
      exports.keys = {
        status: 200,
        body: {
          text: "# set: x · its settings could not be read\n",
          generated_at: generated,
          complete: false,
          version: "v-broken",
        },
      };
      await openFromMenu(screen, "Save recovery keys");
      const keys = screen.getByRole("dialog", { name: "Recovery keys" });
      await expect.element(keys.getByText(/Some parts could not be read/)).toBeVisible();
      await keys.getByRole("button", { name: "Download" }).click();
      await keys.getByRole("button", { name: "Copy" }).click();
      await expect.element(keys.getByRole("button", { name: "Copied" })).toBeVisible();
      expect(names).toEqual(["ingrest-storage-access.conf", "ingrest-backup-keys.txt"]);
      expect(saves).toEqual([]);
    } finally {
      click.mockRestore();
      write.mockRestore();
    }
  });

  it("falls back to the download on a node without the export view", async () => {
    access = { needed: false, stale: false };
    exports.keys = { status: 404, body: { status: 404, detail: "no such endpoint" } };
    updateSession({ sudoUntil: Date.now() + 60_000 });
    const links: string[] = [];
    const click = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function (
      this: HTMLAnchorElement,
    ) {
      links.push(new URL(this.href).pathname);
    });
    try {
      await using screen = await render(<BackupsPage />);
      await openFromMenu(screen, "Save recovery keys");
      await expect.poll(() => links).toEqual(["/api/v1/backups/keys"]);
      expect(document.body.textContent).not.toContain("no such endpoint");
    } finally {
      click.mockRestore();
      updateSession({ sudoUntil: 0 });
    }
  });
});

async function userClose(screen: Awaited<ReturnType<typeof render>>) {
  await screen.getByRole("button", { name: "Close" }).click();
  await expect
    .element(screen.getByRole("dialog", { name: "Storage access" }))
    .not.toBeInTheDocument();
}

it("pauses schedules after a panel restore until they are resumed", async () => {
  access = { needed: false, stale: false };
  hold = {
    at: "2026-12-18T10:00:00Z",
    set_id: set.id,
    set: "files",
    snapshot: "a1b2c3d4",
    taken: "2026-12-17T03:00:00Z",
    actor: "cli",
    items: [{ key: "path:/srv", kind: "path", label: "/srv" }],
  };
  await using screen = await render(<BackupsPage />);
  const title = screen.getByText("Scheduled backups are paused after the panel restore");
  await expect.element(title).toBeVisible();
  await expect
    .element(
      screen.getByText(
        /^The panel came back from snapshot a1b2c3d4 of set files \(.+\)\. Also in the snapshot: \/srv\. Restore the data of your sets first/,
      ),
    )
    .toBeVisible();
  await screen.getByRole("button", { name: "Open set" }).click();
  await expect.element(screen.getByRole("dialog", { name: /files/ })).toBeVisible();
  await screen.getByRole("button", { name: "Close" }).click();
  await screen.getByRole("button", { name: "Resume schedules" }).click();
  const confirm = screen.getByRole("alertdialog", { name: "Resume scheduled backups?" });
  await confirm.getByRole("button", { name: "Cancel" }).click();
  await expect.element(confirm).not.toBeInTheDocument();
  expect(resumed).toBe(0);
  await screen.getByRole("button", { name: "Resume schedules" }).click();
  await screen
    .getByRole("alertdialog", { name: "Resume scheduled backups?" })
    .getByRole("button", { name: "Resume schedules" })
    .click();
  await expect.poll(() => resumed).toBe(1);
  await expect.element(title).not.toBeInTheDocument();
});

it("shows a put back panel restore until it is dismissed", async () => {
  access = { needed: false, stale: false };
  failed = {
    at: "2026-12-18T10:00:00Z",
    set: "panel",
    set_id: set.id,
    snapshot: "2222bbbb",
    error: "the restored panel did not start",
  };
  await using screen = await render(<BackupsPage />);
  await expect.element(screen.getByText("The panel restore was rolled back")).toBeVisible();
  await expect.element(screen.getByText(/the restored panel did not start/)).toBeVisible();
  await screen.getByRole("button", { name: "Dismiss" }).click();
  await expect
    .element(screen.getByText("The panel restore was rolled back"))
    .not.toBeInTheDocument();
  expect(dismissed).toBe(1);
});

it("opens the panel restore from the menu on this server only", async () => {
  access = { needed: false, stale: false };
  {
    await using screen = await render(<BackupsPage />);
    await expect.element(screen.getByText("files", { exact: true })).toBeVisible();
    await screen.getByRole("button", { name: "Actions", exact: true }).click();
    await expect
      .element(screen.getByRole("menuitem", { name: "Restore from keys…" }))
      .toBeVisible();
    await userEvent.keyboard("{Escape}");
  }
  setCurrentNode("node-1");
  try {
    await using screen = await render(<BackupsPage />);
    await expect.element(screen.getByText("files", { exact: true })).toBeVisible();
    await screen.getByRole("button", { name: "Actions", exact: true }).click();
    await expect
      .element(screen.getByRole("menuitem", { name: "Save recovery keys" }))
      .toBeVisible();
    await expect
      .element(screen.getByRole("menuitem", { name: "Restore from keys…" }))
      .not.toBeInTheDocument();
    await userEvent.keyboard("{Escape}");
  } finally {
    setCurrentNode(LOCAL_NODE);
  }
});

it("shows computers that keep copies", async () => {
  access = { needed: false, stale: false };
  const pc = (id: string, name: string, platform: string, connected: boolean) => {
    more.storages.push({
      id: `st-${id}`,
      name,
      kind: "device",
      url: "",
      features: {},
      device: { platform, connected },
    });
    more.sets.push({
      ...set,
      id,
      name,
      repos: [{ storage_id: `st-${id}`, storage_name: name }],
      last_run: connected
        ? undefined
        : {
            status: "failed",
            kind: "backup",
            started_at: "2026-12-30T03:00:00Z",
            error: "Desktop: the computer is not connected: open Ingrest Desktop on it",
            reason: "device_offline",
            warnings: [],
          },
      spec: { ...set.spec, storages: [`st-${id}`] },
    });
  };
  pc("a", "MacBook", "darwin", true);
  pc("b", "Desktop", "linux", false);
  await using screen = await render(<BackupsPage />);
  await expect.element(screen.getByText("MacBook", { exact: true })).toBeVisible();
  const row = (name: string) =>
    [...document.querySelectorAll("tr")].find((r) => r.textContent?.includes(name))?.textContent;
  expect(row("MacBook")).toContain("Connected");
  expect(row("MacBook")).toContain("in the app");
  expect(row("Desktop")).toContain("Not connected");
  expect(row("files")).toContain("d7");
  expect(row("Desktop")).toContain("cut short");
  await screen.getByRole("tab", { name: "Storages", exact: false }).click();
  await expect.element(screen.getByText("Computer · macOS")).toBeVisible();
  await expect.element(screen.getByText("Computer · Linux")).toBeVisible();
  const menus = (name: string) =>
    [...document.querySelectorAll("tr")]
      .find((r) => r.textContent?.includes(name))
      ?.querySelectorAll("button").length;
  await expect.poll(() => menus("Nextcloud") ?? menus("dav")).toBe(1);
  expect(menus("MacBook")).toBe(0);
});
