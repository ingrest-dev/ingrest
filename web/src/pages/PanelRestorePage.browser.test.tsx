import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { userEvent } from "vite-plus/test/browser";
import type { PanelRestoreReport, PanelRestoreSource } from "@/api/gen";
import { restoreTiming } from "@/components/backups/PanelRestoreWaiting";
import { LOCAL_NODE, setCurrentNode } from "@/composables/node";
import { clearPanelRestore, panelRestoreMark } from "@/composables/panelRestore";
import { useRoute } from "@/lib/nav";
import { updateSession } from "@/session";
import { render } from "../../test/render";
import PanelRestorePage from "./PanelRestorePage";

const KEYS =
  "# set: panel · storage: local (local)\nRESTIC_REPOSITORY='/srv/repo/x'\nRESTIC_PASSWORD='p'\n";

const OWN = "01a16e00-0000-7000-8000-0000000000c1";

const sources: PanelRestoreSource[] = [
  {
    id: "aa00000000000001",
    set: "far",
    set_id: "01a16e00-0000-7000-8000-0000000000c2",
    storage: "s3box",
    kind: "s3",
    needs_access: true,
    problem: "the storage access is needed to open this storage",
    snapshots: [],
  },
  {
    id: "aa00000000000002",
    set: "panel",
    set_id: "01a16e00-0000-7000-8000-0000000000c1",
    storage: "local",
    kind: "local",
    snapshots: [
      { id: "1111aaaa".repeat(8), short_id: "1111aaaa", time: "2026-12-16T10:00:00Z", panel: true },
      { id: "2222bbbb".repeat(8), short_id: "2222bbbb", time: "2026-12-17T10:00:00Z", panel: true },
      {
        id: "3333cccc".repeat(8),
        short_id: "3333cccc",
        time: "2026-12-18T10:00:00Z",
        panel: false,
      },
    ],
  },
];

const report: PanelRestoreReport = {
  set: "panel",
  set_id: "01a16e00-0000-7000-8000-0000000000c1",
  snapshot: "2222bbbb".repeat(8),
  taken: "2026-12-17T10:00:00Z",
  prepared_at: "2026-12-18T09:00:00Z",
  account: { username: "olduser", two_factor: true, passkeys: 1 },
  items: [{ key: "path:/srv", kind: "path", label: "/srv" }],
  listen: ":24999",
  entry_path: "/backupentry",
  backup: { sites: 3, apps: 1, sets: 2, nodes: 0 },
  current: { sites: 0, apps: 0, sets: 1, nodes: 0 },
  reconnect: [],
  lockouts: [],
  lockouts_backup_address: [
    { field: "rules[0]", address: "192.0.2.1", port: 24999, message: "rule 1 drops 192.0.2.1" },
  ],
  old_copies: [],
  stage: "stage-1",
};

type Call = { method: string; path: string; body: unknown };
let calls: Call[];
let queries: string[];
let staged: boolean;
let authStatus: () => Response;
let overview: () => unknown;
let applyStatus: string;
let shown: PanelRestoreReport;
let restaged: boolean;
let keepShown: boolean;

function respond(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

function job(id: string, status: string) {
  return {
    id,
    kind: "backups.panel_restore_stage",
    status,
    progress: 0,
    actor: "admin",
    node_id: "local",
    target: "panel",
    created_at: "2026-12-18T09:00:00Z",
  };
}

beforeEach(() => {
  calls = [];
  queries = [];
  staged = false;
  applyStatus = "succeeded";
  shown = report;
  restaged = false;
  keepShown = false;
  clearPanelRestore();
  updateSession({ sudoUntil: Date.now() + 60_000 });
  authStatus = () =>
    respond({
      instance: "old",
      authenticated: true,
      setup_required: false,
      passkeys_enabled: false,
    });
  overview = () => ({
    sets: [],
    storages: [],
    keys: {},
    access: {},
    timezone: "UTC",
    restic: "0.19",
  });
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    const body =
      input.method === "GET" ? null : await input.text().then((t) => (t ? JSON.parse(t) : null));
    calls.push({ method: input.method, path, body });
    queries.push(new URL(input.url).search);
    if (path === "/backups/panel-restore" && input.method === "GET")
      return staged
        ? respond(shown)
        : respond({ status: 404, code: "no_stage", detail: "no panel restore is prepared" }, 404);
    if (path === "/backups/panel-restore" && input.method === "DELETE") {
      staged = false;
      return new Response(null, { status: 204 });
    }
    if (path === "/backups/panel-restore/inspect") return respond({ sources });
    if (path === "/backups/panel-restore/stage")
      return respond({ job_id: "stage1", status: "queued" }, 202);
    if (path === "/backups/panel-restore/apply" && restaged) {
      if (!keepShown) shown = { ...report, stage: "stage-2", snapshot: "3333cccc".repeat(8) };
      return respond(
        { status: 409, code: "stage_changed", detail: "the prepared restore changed" },
        409,
      );
    }
    if (path === "/backups/panel-restore/apply")
      return respond({ job_id: "apply1", status: "queued" }, 202);
    if (path === "/jobs/stage1") {
      staged = true;
      return respond(job("stage1", "succeeded"));
    }
    if (path === "/jobs/apply1") return respond(job("apply1", applyStatus));
    if (path.endsWith("/logs")) return respond({ items: [] });
    if (path === "/auth/status")
      return calls.some((c) => c.path === "/backups/panel-restore/apply")
        ? authStatus()
        : respond({
            instance: "old",
            authenticated: true,
            setup_required: false,
            passkeys_enabled: false,
          });
    if (path === "/backups") return respond(overview());
    if (path === `/backups/sets/${OWN}/snapshots`)
      return respond({
        items: sources[1]!.snapshots.map((x) => ({ ...x, storage_id: "s1", added: 1 })),
      });
    if (path === `/backups/sets/${OWN}/panel-restore`) {
      shown = { ...report, snapshot: (body as { snapshot: string }).snapshot };
      return respond({ job_id: "stage1", status: "queued" }, 202);
    }
    return respond({ items: [] });
  });
});

afterEach(() => {
  vi.unstubAllGlobals();
  setCurrentNode(LOCAL_NODE);
  clearPanelRestore();
});

function Where() {
  const route = useRoute();
  return <span data-testid="where">{route.path}</span>;
}

function open() {
  return render(
    <>
      <PanelRestorePage />
      <Where />
    </>,
    { path: "/backups/restore" },
  );
}

async function stageIt(screen: Awaited<ReturnType<typeof open>>) {
  await expect.element(screen.getByLabelText("Recovery keys")).toBeVisible();
  await userEvent.fill(screen.getByLabelText("Recovery keys").element(), KEYS);
  await screen.getByRole("button", { name: "Find backups" }).click();
  await expect
    .element(screen.getByText("the storage access is needed to open this storage"))
    .toBeVisible();
  const newest = screen.getByRole("radio").nth(1);
  await expect.element(newest).toBeChecked();
  await expect.element(screen.getByRole("radio").nth(0)).toHaveAttribute("data-disabled");
  await screen.getByRole("button", { name: "Prepare restore" }).click();
  await expect.element(screen.getByText("Check before restoring")).toBeVisible();
}

it("finds backups from pasted keys, prepares the chosen snapshot and shows the report", async () => {
  await using screen = await open();
  await stageIt(screen);
  const inspect = calls.find((c) => c.path === "/backups/panel-restore/inspect")!;
  expect(inspect.body).toEqual({ keys: KEYS });
  const stage = calls.find((c) => c.path === "/backups/panel-restore/stage")!;
  expect(stage.body).toEqual({ keys: KEYS, source: sources[1].id, snapshot: "2222bbbb".repeat(8) });
  await expect.element(screen.getByText(/^olduser/)).toBeVisible();
  for (const c of calls) expect(JSON.stringify(c.path)).not.toContain("RESTIC");
});

it("takes the keys from an uploaded file", async () => {
  await using screen = await render(<PanelRestorePage />, { path: "/backups/restore" });
  await expect.element(screen.getByLabelText("Recovery keys")).toBeVisible();
  const input = screen.container.querySelector<HTMLInputElement>("input[type=file]")!;
  await userEvent.upload(input, new File([KEYS], "ingrest-backup-keys.txt"));
  await expect.element(screen.getByText("ingrest-backup-keys.txt")).toBeVisible();
  await expect.element(screen.getByLabelText("Recovery keys")).toHaveValue(KEYS);
  await userEvent.upload(input, new File(["x".repeat(2 << 20)], "big.bin"));
  await expect.element(screen.getByText(/big.bin is larger than 1 MiB/)).toBeVisible();
  await expect.element(screen.getByLabelText("Recovery keys")).toHaveValue(KEYS);
});

it("gates the restore on the lockouts of the chosen address and sends the choice", async () => {
  await using screen = await open();
  await stageIt(screen);
  const restore = screen.getByRole("button", { name: "Restore the panel" });
  await expect.element(restore).toBeEnabled();
  await screen.getByRole("switch", { name: "Keep this server's address" }).click();
  await expect.element(screen.getByText(/:24999\/backupentry\//)).toBeVisible();
  await expect.element(screen.getByText("rule 1 drops 192.0.2.1")).toBeVisible();
  await expect.element(restore).toBeDisabled();
  await screen.getByRole("checkbox").click();
  await expect.element(restore).toBeEnabled();
  await screen.getByRole("switch", { name: "Keep this server's address" }).click();
  await expect.element(screen.getByText("rule 1 drops 192.0.2.1")).not.toBeInTheDocument();
  await screen.getByRole("switch", { name: "Keep this server's address" }).click();
  await expect.element(restore).toBeDisabled();
  await screen.getByRole("checkbox").click();
  await restore.click();
  await screen.getByRole("alertdialog").getByRole("button", { name: "Restore the panel" }).click();
  await expect.element(screen.getByText("Restoring the panel")).toBeVisible();
  const apply = calls.find((c) => c.path === "/backups/panel-restore/apply")!;
  expect(apply.body).toEqual({ stage: "stage-1", keep_address: false, confirm_lockouts: true });
  expect(panelRestoreMark()).toMatchObject({
    account: "olduser",
    set: "panel",
    snapshot: "2222bbbb",
  });
});

it("sends a lost session to sign in with the account from the backup", async () => {
  const prev = { ...restoreTiming };
  Object.assign(restoreTiming, { poll: 20 });
  try {
    let polls = 0;
    authStatus = () => {
      polls++;
      if (polls < 3) throw new TypeError("Failed to fetch");
      return respond({
        instance: "new",
        authenticated: false,
        setup_required: false,
        passkeys_enabled: false,
      });
    };
    await using screen = await open();
    await stageIt(screen);
    await screen.getByRole("button", { name: "Restore the panel" }).click();
    await screen
      .getByRole("alertdialog")
      .getByRole("button", { name: "Restore the panel" })
      .click();
    await expect.element(screen.getByTestId("where")).toHaveTextContent("/login");
    expect(polls).toBeGreaterThanOrEqual(3);
    expect(panelRestoreMark()?.account).toBe("olduser");
  } finally {
    Object.assign(restoreTiming, prev);
  }
});

it.each([
  [
    "a put back restore",
    {
      restore_failed: {
        at: new Date().toISOString(),
        set_id: report.set_id,
        snapshot: "2222bbbb",
        error: "did not run cleanly",
      },
    },
  ],
  [
    "a restore whose session survived",
    {
      restore_hold: {
        set_id: report.set_id,
        snapshot: "2222bbbb",
        at: new Date().toISOString(),
        set: "panel",
        taken: report.taken,
        items: [],
      },
    },
  ],
])("opens Backups after %s", async (_name, extra) => {
  const prev = { ...restoreTiming };
  Object.assign(restoreTiming, { poll: 20 });
  try {
    let polls = 0;
    authStatus = () => {
      polls++;
      if (polls < 2) throw new TypeError("Failed to fetch");
      return respond({
        instance: "new",
        authenticated: true,
        setup_required: false,
        passkeys_enabled: false,
      });
    };
    const base = overview();
    overview = () => (polls < 2 ? base : { ...(base as object), ...extra });
    await using screen = await open();
    await stageIt(screen);
    await screen.getByRole("button", { name: "Restore the panel" }).click();
    await screen
      .getByRole("alertdialog")
      .getByRole("button", { name: "Restore the panel" })
      .click();
    await expect.element(screen.getByTestId("where")).toHaveTextContent("/backups");
    expect(panelRestoreMark()).toBeNull();
  } finally {
    Object.assign(restoreTiming, prev);
  }
});

it("does not take an earlier restore of the same snapshot for this one", async () => {
  const prev = { ...restoreTiming };
  Object.assign(restoreTiming, { poll: 20 });
  try {
    authStatus = () =>
      respond({
        instance: "new",
        authenticated: true,
        setup_required: false,
        passkeys_enabled: false,
      });
    const earlier = { set_id: report.set_id, snapshot: "2222bbbb", at: "2026-12-18T08:00:00Z" };
    overview = () => ({
      sets: [],
      storages: [],
      keys: {},
      access: {},
      timezone: "UTC",
      restic: "0.19",
      restore_hold: { ...earlier, set: "panel", taken: report.taken, items: [] },
      restore_failed: { ...earlier, error: "old failure" },
    });
    await using screen = await open();
    await stageIt(screen);
    await screen.getByRole("button", { name: "Restore the panel" }).click();
    await screen
      .getByRole("alertdialog")
      .getByRole("button", { name: "Restore the panel" })
      .click();
    await expect.element(screen.getByText("Restoring the panel")).toBeVisible();
    const before = calls.filter((c) => c.path === "/backups").length;
    await vi.waitFor(() =>
      expect(calls.filter((c) => c.path === "/backups").length).toBeGreaterThan(before + 3),
    );
    expect(screen.getByTestId("where").element().textContent).toBe("/backups/restore");
    expect(panelRestoreMark()).not.toBeNull();
  } finally {
    Object.assign(restoreTiming, prev);
  }
});

it("follows the panel even when the end of the apply job never arrives", async () => {
  const prev = { ...restoreTiming };
  Object.assign(restoreTiming, { poll: 20 });
  try {
    applyStatus = "running";
    let polls = 0;
    authStatus = () => {
      polls++;
      if (polls < 3) throw new TypeError("Failed to fetch");
      return respond({
        instance: "new",
        authenticated: false,
        setup_required: false,
        passkeys_enabled: false,
      });
    };
    await using screen = await open();
    await stageIt(screen);
    await screen.getByRole("button", { name: "Restore the panel" }).click();
    await screen
      .getByRole("alertdialog")
      .getByRole("button", { name: "Restore the panel" })
      .click();
    await expect.element(screen.getByTestId("where")).toHaveTextContent("/login");
  } finally {
    Object.assign(restoreTiming, prev);
  }
});

it("forgets the restore mark when the apply job fails", async () => {
  applyStatus = "failed";
  await using screen = await open();
  await stageIt(screen);
  await screen.getByRole("button", { name: "Restore the panel" }).click();
  await screen.getByRole("alertdialog").getByRole("button", { name: "Restore the panel" }).click();
  await expect.element(screen.getByRole("button", { name: "Back to the report" })).toBeVisible();
  expect(panelRestoreMark()).toBeNull();
  await screen.getByRole("button", { name: "Back to the report" }).click();
  await expect.element(screen.getByText("Check before restoring")).toBeVisible();
});

it("discards a prepared restore and keeps the keys for another choice", async () => {
  await using screen = await open();
  await stageIt(screen);
  await screen.getByRole("button", { name: "Discard prepared restore" }).click();
  await expect.element(screen.getByLabelText("Recovery keys")).toHaveValue(KEYS);
  await expect.element(screen.getByRole("button", { name: "Prepare restore" })).toBeVisible();
  expect(calls.some((c) => c.method === "DELETE" && c.path === "/backups/panel-restore")).toBe(
    true,
  );
});

it("forgets the keys when the page is left", async () => {
  {
    await using screen = await render(<PanelRestorePage />, { path: "/backups/restore" });
    await expect.element(screen.getByLabelText("Recovery keys")).toBeVisible();
    await userEvent.fill(screen.getByLabelText("Recovery keys").element(), KEYS);
  }
  await using screen = await render(<PanelRestorePage />, { path: "/backups/restore" });
  await expect.element(screen.getByLabelText("Recovery keys")).toHaveValue("");
});

it("offers to switch to this server when another node is selected", async () => {
  setCurrentNode("node-1");
  await using screen = await render(<PanelRestorePage />, { path: "/backups/restore" });
  await expect.element(screen.getByRole("button", { name: "Switch to this server" })).toBeVisible();
  expect(calls.some((c) => c.path.startsWith("/backups/panel-restore"))).toBe(false);
});

it("asks for the password before it reads a prepared restore", async () => {
  updateSession({ sudoUntil: 0 });
  await using screen = await render(<PanelRestorePage />, { path: "/backups/restore" });
  await expect.element(screen.getByText(/Confirm it is you/)).toBeVisible();
  expect(calls.some((c) => c.path.startsWith("/backups/panel-restore"))).toBe(false);
  updateSession({ sudoUntil: Date.now() + 60_000 });
  await screen.getByRole("button", { name: "Confirm" }).click();
  await expect.element(screen.getByLabelText("Recovery keys")).toBeVisible();
  expect(calls.some((c) => c.path === "/backups/panel-restore")).toBe(true);
});

it("keeps the report when Backups data refreshes", async () => {
  await using screen = await open();
  await stageIt(screen);
  const reads = () => calls.filter((c) => c.path === "/backups/panel-restore").length;
  const before = reads();
  await screen.client.invalidateQueries({ queryKey: ["backups"] });
  await new Promise((r) => setTimeout(r, 100));
  expect(reads()).toBe(before);
});

it("stays while the job runs even if the session is gone before the panel stops", async () => {
  const prev = { ...restoreTiming };
  Object.assign(restoreTiming, { poll: 20 });
  try {
    applyStatus = "running";
    authStatus = () =>
      respond({
        instance: "old",
        authenticated: false,
        setup_required: false,
        passkeys_enabled: false,
      });
    await using screen = await open();
    await stageIt(screen);
    await screen.getByRole("button", { name: "Restore the panel" }).click();
    await screen
      .getByRole("alertdialog")
      .getByRole("button", { name: "Restore the panel" })
      .click();
    await expect.element(screen.getByText("Restoring the panel")).toBeVisible();
    const before = calls.filter((c) => c.path === "/auth/status").length;
    await vi.waitFor(() =>
      expect(calls.filter((c) => c.path === "/auth/status").length).toBeGreaterThan(before + 3),
    );
    expect(screen.getByTestId("where").element().textContent).toBe("/backups/restore");
  } finally {
    Object.assign(restoreTiming, prev);
  }
});

it("opens Backups after a put back restore whose record is unreadable", async () => {
  const prev = { ...restoreTiming };
  Object.assign(restoreTiming, { poll: 20 });
  try {
    let polls = 0;
    authStatus = () => {
      polls++;
      if (polls < 2) throw new TypeError("Failed to fetch");
      return respond({
        instance: "new",
        authenticated: true,
        setup_required: false,
        passkeys_enabled: false,
      });
    };
    const base = overview();
    overview = () =>
      polls < 2
        ? base
        : {
            ...(base as object),
            restore_failed: { at: new Date().toISOString(), error: "unreadable" },
          };
    await using screen = await open();
    await stageIt(screen);
    await screen.getByRole("button", { name: "Restore the panel" }).click();
    await screen
      .getByRole("alertdialog")
      .getByRole("button", { name: "Restore the panel" })
      .click();
    await expect.element(screen.getByTestId("where")).toHaveTextContent("/backups");
  } finally {
    Object.assign(restoreTiming, prev);
  }
});

it("sees a restart faster than one poll by the panel instance", async () => {
  const prev = { ...restoreTiming };
  Object.assign(restoreTiming, { poll: 20 });
  try {
    applyStatus = "running";
    let polls = 0;
    authStatus = () => {
      polls++;
      return polls < 4
        ? respond({
            instance: "old",
            authenticated: true,
            setup_required: false,
            passkeys_enabled: false,
          })
        : respond({
            instance: "new",
            authenticated: false,
            setup_required: false,
            passkeys_enabled: false,
          });
    };
    await using screen = await open();
    await stageIt(screen);
    await screen.getByRole("button", { name: "Restore the panel" }).click();
    await screen
      .getByRole("alertdialog")
      .getByRole("button", { name: "Restore the panel" })
      .click();
    await expect.element(screen.getByTestId("where")).toHaveTextContent("/login");
  } finally {
    Object.assign(restoreTiming, prev);
  }
});

it("does not take one failed request for a restart", async () => {
  const prev = { ...restoreTiming };
  Object.assign(restoreTiming, { poll: 20 });
  try {
    applyStatus = "running";
    let polls = 0;
    authStatus = () => {
      polls++;
      if (polls === 1) throw new TypeError("Failed to fetch");
      return respond({
        instance: "old",
        authenticated: false,
        setup_required: false,
        passkeys_enabled: false,
      });
    };
    await using screen = await open();
    await stageIt(screen);
    await screen.getByRole("button", { name: "Restore the panel" }).click();
    await screen
      .getByRole("alertdialog")
      .getByRole("button", { name: "Restore the panel" })
      .click();
    await vi.waitFor(() => expect(polls).toBeGreaterThan(6));
    expect(screen.getByTestId("where").element().textContent).toBe("/backups/restore");
  } finally {
    Object.assign(restoreTiming, prev);
  }
});

it("does not restore without reading the panel state first", async () => {
  await using screen = await open();
  await stageIt(screen);
  const base = overview;
  overview = () => {
    throw new TypeError("Failed to fetch");
  };
  await screen.getByRole("button", { name: "Restore the panel" }).click();
  await screen.getByRole("alertdialog").getByRole("button", { name: "Restore the panel" }).click();
  await expect
    .element(screen.getByRole("alertdialog").getByText(/No connection to the panel/))
    .toBeVisible();
  expect(calls.some((c) => c.path === "/backups/panel-restore/apply")).toBe(false);
  expect(panelRestoreMark()).toBeNull();
  overview = base;
});

it("does not take an unreadable record from before for this restore", async () => {
  const prev = { ...restoreTiming };
  Object.assign(restoreTiming, { poll: 20 });
  try {
    authStatus = () =>
      respond({
        instance: "new",
        authenticated: true,
        setup_required: false,
        passkeys_enabled: false,
      });
    overview = () => ({
      sets: [],
      storages: [],
      keys: {},
      access: {},
      timezone: "UTC",
      restic: "0.19",
      restore_failed: { at: "0001-01-01T00:00:00Z", error: "unreadable" },
    });
    await using screen = await open();
    await stageIt(screen);
    await screen.getByRole("button", { name: "Restore the panel" }).click();
    await screen
      .getByRole("alertdialog")
      .getByRole("button", { name: "Restore the panel" })
      .click();
    const before = calls.filter((c) => c.path === "/backups").length;
    await vi.waitFor(() =>
      expect(calls.filter((c) => c.path === "/backups").length).toBeGreaterThan(before + 3),
    );
    expect(screen.getByTestId("where").element().textContent).toBe("/backups/restore");
  } finally {
    Object.assign(restoreTiming, prev);
  }
});

it("shows the slow hint when neither the job end nor the panel ever answers", async () => {
  const prev = { ...restoreTiming };
  Object.assign(restoreTiming, { poll: 20, slow: 200 });
  try {
    applyStatus = "running";
    authStatus = () => {
      throw new TypeError("Failed to fetch");
    };
    await using screen = await open();
    await stageIt(screen);
    await screen.getByRole("button", { name: "Restore the panel" }).click();
    await screen
      .getByRole("alertdialog")
      .getByRole("button", { name: "Restore the panel" })
      .click();
    await expect.element(screen.getByText(/takes longer than usual/)).toBeVisible();
    expect(screen.getByTestId("where").element().textContent).toBe("/backups/restore");
  } finally {
    Object.assign(restoreTiming, prev);
  }
});

it("takes an unreadable record as this restore's end even after an older notice", async () => {
  const prev = { ...restoreTiming };
  Object.assign(restoreTiming, { poll: 20 });
  try {
    const older = {
      set_id: report.set_id,
      snapshot: "2222bbbb",
      at: "2026-12-18T08:00:00Z",
      error: "old",
    };
    overview = () => ({
      sets: [],
      storages: [],
      keys: {},
      access: {},
      timezone: "UTC",
      restic: "0.19",
      restore_failed: calls.some((c) => c.path === "/backups/panel-restore/apply")
        ? { at: "0001-01-01T00:00:00Z", error: "unreadable" }
        : older,
    });
    authStatus = () =>
      respond({
        instance: "new",
        authenticated: true,
        setup_required: false,
        passkeys_enabled: false,
      });
    await using screen = await open();
    await stageIt(screen);
    await screen.getByRole("button", { name: "Restore the panel" }).click();
    await screen
      .getByRole("alertdialog")
      .getByRole("button", { name: "Restore the panel" })
      .click();
    await vi.waitFor(() =>
      expect(screen.getByTestId("where").element().textContent).toBe("/backups"),
    );
  } finally {
    Object.assign(restoreTiming, prev);
  }
});

it("shows the new report when the stage changed before the restore", async () => {
  restaged = true;
  await using screen = await open();
  await stageIt(screen);
  await screen.getByRole("button", { name: "Restore the panel" }).click();
  await screen.getByRole("alertdialog").getByRole("button", { name: "Restore the panel" }).click();
  await expect.element(screen.getByText(/3333cccc/).first()).toBeVisible();
  await expect.element(screen.getByText(/prepared again meanwhile/)).toBeVisible();
  expect(screen.getByRole("alertdialog").query()).toBeNull();
  expect(screen.getByTestId("where").element().textContent).toBe("/backups/restore");
  expect(panelRestoreMark()).toBeNull();
});

it("closes the confirm dialog on a changed stage even when the report comes back the same", async () => {
  restaged = true;
  keepShown = true;
  await using screen = await open();
  await stageIt(screen);
  await screen.getByRole("button", { name: "Restore the panel" }).click();
  await screen.getByRole("alertdialog").getByRole("button", { name: "Restore the panel" }).click();
  await expect.element(screen.getByText(/prepared again meanwhile/)).toBeVisible();
  await vi.waitFor(() => expect(screen.getByRole("alertdialog").query()).toBeNull());
  await expect.element(screen.getByRole("button", { name: "Restore the panel" })).toBeEnabled();
});

it("opens Backups when the restore failed before the panel stopped", async () => {
  const prev = { ...restoreTiming };
  Object.assign(restoreTiming, { poll: 20 });
  try {
    const base = overview();
    overview = () =>
      calls.some((c) => c.path === "/jobs/apply1")
        ? {
            ...(base as object),
            restore_failed: {
              at: new Date().toISOString(),
              set_id: report.set_id,
              snapshot: "2222bbbb",
              error: "the restore helper did not stop the panel",
            },
          }
        : base;
    await using screen = await open();
    await stageIt(screen);
    await screen.getByRole("button", { name: "Restore the panel" }).click();
    await screen
      .getByRole("alertdialog")
      .getByRole("button", { name: "Restore the panel" })
      .click();
    await expect.element(screen.getByTestId("where")).toHaveTextContent("/backups");
    expect(panelRestoreMark()).toBeNull();
  } finally {
    Object.assign(restoreTiming, prev);
  }
});

it("does not read the prepared restore again once it is applied", async () => {
  const prev = { ...restoreTiming };
  Object.assign(restoreTiming, { poll: 20 });
  try {
    let polls = 0;
    authStatus = () => {
      polls++;
      return respond({
        instance: polls < 3 ? "old" : "new",
        authenticated: true,
        setup_required: false,
        passkeys_enabled: false,
      });
    };
    const base = overview();
    overview = () =>
      polls < 3
        ? base
        : {
            ...(base as object),
            restore_hold: {
              set_id: report.set_id,
              snapshot: "2222bbbb",
              at: new Date().toISOString(),
              set: "panel",
              taken: report.taken,
              items: [],
            },
          };
    await using screen = await open();
    await stageIt(screen);
    await screen.getByRole("button", { name: "Restore the panel" }).click();
    await screen
      .getByRole("alertdialog")
      .getByRole("button", { name: "Restore the panel" })
      .click();
    await expect.element(screen.getByTestId("where")).toHaveTextContent("/backups");
    const applyAt = calls.findIndex((c) => c.path === "/backups/panel-restore/apply");
    const reads = calls
      .slice(applyAt)
      .filter((c) => c.path === "/backups/panel-restore" && c.method === "GET");
    expect(reads).toEqual([]);
  } finally {
    Object.assign(restoreTiming, prev);
  }
});

function openOwn(snapshot: string, at = "") {
  overview = () => ({
    sets: [
      {
        id: OWN,
        name: "panel",
        enabled: true,
        spec: { format: "restic", sources: [{ kind: "panel" }], storages: ["s1"] },
        repos: [{ storage_id: "s1", storage_name: "local", snapshots: 3 }],
      },
    ],
    storages: [],
    keys: {},
    access: {},
    timezone: "Pacific/Honolulu",
    restic: "0.19",
  });
  return render(
    <>
      <PanelRestorePage />
      <Where />
    </>,
    { path: `/backups/restore?set=${OWN}&storage=s1&snapshot=${snapshot}${at ? `&at=${at}` : ""}` },
  );
}

it("rolls this panel back from its own set without keys", async () => {
  await using screen = await openOwn("2222bbbb".repeat(8));
  await expect.element(screen.getByText(/00:00:00 UTC−10/)).toBeVisible();
  expect(document.body.textContent).toContain("2222bbbb");
  expect(document.querySelector("#pr-keys")).toBeNull();
  await screen.getByRole("button", { name: "Prepare restore" }).click();
  await expect.element(screen.getByText("Check before restoring")).toBeVisible();
  expect(document.body.textContent).toMatch(/taken 12\/17\/2026,? 00:00:00 UTC−10/);
  const stages = calls.filter((c) => c.method === "POST" && c.path.endsWith("/panel-restore"));
  expect(stages).toEqual([
    {
      method: "POST",
      path: `/backups/sets/${OWN}/panel-restore`,
      body: { storage: "s1", snapshot: "2222bbbb".repeat(8) },
    },
  ]);
  expect(calls.some((c) => c.path.startsWith("/backups/panel-restore/"))).toBe(false);
  await screen.getByRole("button", { name: "Discard prepared restore" }).click();
  await expect.element(screen.getByRole("button", { name: "Prepare restore" })).toBeEnabled();
  expect(document.querySelector("#pr-keys")).toBeNull();
  expect(document.body.textContent).not.toContain("is prepared already");
  await screen.getByRole("button", { name: "Restore from keys instead" }).click();
  await expect.element(screen.getByLabelText("Recovery keys")).toBeVisible();
  expect(calls.filter((c) => c.path === `/backups/sets/${OWN}/panel-restore`)).toHaveLength(1);
});

it("says when another restore is prepared or the snapshot is gone", async () => {
  staged = true;
  shown = { ...report, snapshot: "1111aaaa".repeat(8) };
  {
    await using screen = await openOwn("2222bbbb".repeat(8));
    await expect
      .element(screen.getByText(/A restore from panel, snapshot 1111aaaa, is prepared already/))
      .toBeVisible();
    expect(document.body.textContent).not.toContain("Check before restoring");
    await screen.getByRole("button", { name: "Prepare restore" }).click();
    await expect.element(screen.getByText("Check before restoring")).toBeVisible();
  }
  staged = false;
  {
    await using screen = await openOwn("9999dddd".repeat(8));
    await expect.element(screen.getByText(/no such snapshot any more/)).toBeVisible();
    await expect.element(screen.getByRole("button", { name: "Prepare restore" })).toBeDisabled();
  }
});

it("reads the storage as of the chosen time for an own rollback", async () => {
  const at = "2026-12-17T12:00:00.000Z";
  await using screen = await openOwn("2222bbbb".repeat(8), at);
  await expect.element(screen.getByRole("button", { name: "Prepare restore" })).toBeEnabled();
  const list = calls.findIndex((c) => c.path === `/backups/sets/${OWN}/snapshots`);
  expect(new URLSearchParams(queries[list]).get("at")).toBe(at);
  await screen.getByRole("button", { name: "Prepare restore" }).click();
  await expect.element(screen.getByText("Check before restoring")).toBeVisible();
  expect(calls.find((c) => c.path === `/backups/sets/${OWN}/panel-restore`)?.body).toEqual({
    storage: "s1",
    snapshot: "2222bbbb".repeat(8),
    at,
  });
});
