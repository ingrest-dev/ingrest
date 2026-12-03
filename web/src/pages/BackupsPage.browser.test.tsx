import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import type { BackupStorage, StorageAccessState } from "@/api/gen";
import { render } from "../../test/render";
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

function respond(body: unknown) {
  return new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
}

beforeEach(() => {
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    if (path === "/backups")
      return respond({
        sets: [set],
        storages: [storage],
        keys: { stale: false, exported_at: "2026-11-13T00:00:00Z" },
        access,
        timezone: "UTC",
        restic: "0.18.1",
      });
    if (path === "/backups/safety") return respond({ snapshots: [] });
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
      const button = screen.getByRole("button", { name: "Download storage access" });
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
