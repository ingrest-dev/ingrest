import { beforeEach, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import { useState } from "react";
import type { PgInstance, PgPitr } from "@/api/gen";
import DatabaseInstancePage from "@/pages/DatabaseInstancePage";
import { act, render } from "../../../test/render";
import { sudoDone, sudoOpen } from "@/composables/sudo";
import PgPitrRestoreSheet from "./PgPitrRestoreSheet";
import { clickStill } from "../../../test/clickStill";

const ID = "01960000-0000-7000-8000-0000000000aa";
const instance = {
  id: ID,
  name: "main",
  kind: "managed",
  state: "running",
  version: "17",
} as unknown as PgInstance;
const pitr = {
  configured: true,
  enabled: true,
  storage: "st1",
  schedule: "@daily",
  keep_full: 7,
  backups: [{ name: "base_1", finished_at: "2026-11-10T10:00:00Z" }],
  window: { from: "2026-11-10T10:00:00Z", to: "2026-11-11T10:00:00Z" },
} as unknown as PgPitr;
let sent: { path: string; method: string; body: unknown }[];
let savedPitr: PgPitr;
let poolerOn: boolean;
let hba: { preset: string; extra: string[]; content: string };
let configLocked: boolean;
let configReads: number;

function respond(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

beforeEach(() => {
  sent = [];
  savedPitr = pitr;
  poolerOn = true;
  hba = { preset: "open", extra: [], content: "host all all all scram-sha-256" };
  configLocked = false;
  configReads = 0;
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    if (input.method !== "GET") {
      const body = await input.json().catch(() => ({}));
      sent.push({ path, method: input.method, body });
      if (path === `/postgres/${ID}/hba`) {
        hba = { preset: body.preset, extra: body.extra, content: "local all all trust" };
        return respond(hba);
      }
      if (path === `/postgres/${ID}/settings`) return respond({ restart: [] });
      if (path === `/postgres/${ID}/pitr`) {
        savedPitr = { ...pitr, ...body };
        return respond({ pitr: savedPitr });
      }
      return respond({ job_id: "job1" }, 202);
    }
    if (path === "/postgres")
      return respond({ items: [instance], extensions: [], runtimes: [{ id: "rt1" }] });
    if (path === `/postgres/${ID}/pooler`)
      return respond({
        enabled: poolerOn,
        state: poolerOn ? "running" : "off",
        host: "ingrest-pgb-main",
        port: 6432,
        budget: 80,
        settings: {
          pool_mode: "transaction",
          max_client_conn: 500,
          max_db_connections: 20,
          default_pool_size: 10,
          databases: [],
        },
        pooled: [],
      });
    if (path === `/postgres/${ID}/pooler/pools`) return respond([]);
    if (path === `/postgres/${ID}/replication`)
      return respond({ addresses: ["192.0.2.10"], blockers: [], replicas: [] });
    if (path === `/postgres/${ID}/pitr`) return respond(savedPitr);
    if (path === `/postgres/${ID}/settings`)
      return respond({
        memory: 2_000_000_000,
        items: [
          {
            name: "max_wal_size",
            current: "1GB",
            recommended: "4GB",
            differs: true,
            description: "Sets the WAL size that triggers a checkpoint.",
            pending_restart: false,
            restart: false,
          },
        ],
      });
    if (path === `/postgres/${ID}/hba`) return respond(hba);
    if (path === `/postgres/${ID}/config`) {
      configReads++;
      if (configLocked) return respond({ status: 403, code: "sudo_required" }, 403);
      return respond({ content: "max_connections = 100\n", auto_content: "", base: "b1" });
    }
    if (path === "/backups")
      return respond({
        storages: [
          {
            id: "st1",
            name: "local",
            kind: "local",
            url: "/srv/backup-repo",
            features: { restic: true, archive: true, pitr: true, free_space: true },
          },
          {
            id: "st2",
            name: "drive",
            kind: "rclone",
            url: "ig1:pg",
            features: { restic: true, archive: true, pitr: true, free_space: false },
          },
        ],
        sets: [],
      });
    if (path.startsWith("/jobs/")) return respond({ id: "job1", status: "running", lines: [] });
    return respond({ items: [], points: [] });
  });
});

function dialogs() {
  return document.querySelectorAll("[role=dialog]").length;
}

function footerHeights() {
  const sheet = document.querySelector('[data-slot="sheet-content"]')!;
  return [...sheet.querySelectorAll('[data-slot="sheet-footer"] button')]
    .filter((b) => !b.closest("[inert]"))
    .map((b) => b.getBoundingClientRect().height);
}

function tabsOnOneLine() {
  const tabs = [
    ...document.querySelectorAll<HTMLElement>('[data-slot="sheet-content"] [role=tab]'),
  ];
  return tabs.length > 0 && tabs.every((t) => t.getClientRects().length > 0 && lineCount(t) === 1);
}

function lineCount(el: HTMLElement) {
  const style = getComputedStyle(el);
  const text = el.clientHeight - parseFloat(style.paddingTop) - parseFloat(style.paddingBottom);
  return Math.round(text / parseFloat(style.lineHeight));
}

function activeTab() {
  return document.querySelector('[data-slot="sheet-content"] [role=tab][aria-selected=true]')
    ?.textContent;
}

it("opens the pooler tab from the URL, discards an edit and keeps one dialog", async () => {
  await using _screen = await render(<DatabaseInstancePage id={ID} />, {
    path: `/database/${ID}?settings=pooler#pooler`,
  });
  const sheet = page.elementLocator(document.body).getByRole("dialog");
  await expect.element(sheet.getByLabelText("Clients")).toHaveValue("500");
  expect(document.querySelector('[data-slot="sheet-content"]')).not.toBeNull();
  expect(activeTab()).toBe("Pooler");
  expect(dialogs()).toBe(1);
  await sheet.getByLabelText("Clients").fill("900");
  await expect.element(sheet.getByRole("button", { name: "Cancel" })).toBeVisible();
  expect(footerHeights()).toEqual([32, 32]);
  await sheet.getByRole("button", { name: "Cancel" }).click();
  await expect.element(sheet.getByLabelText("Clients")).toHaveValue("500");
  expect(footerHeights()).toEqual([32]);
  await sheet.getByLabelText("Clients").fill("900");
  await sheet.getByRole("tab", { name: "PITR" }).click();
  await expect.element(page.getByRole("alertdialog")).toBeVisible();
  await page.getByRole("alertdialog").getByRole("button", { name: "Don't save" }).click();
  await expect.element(sheet.getByLabelText("Base backup schedule")).toHaveValue("@daily");
  expect(activeTab()).toBe("PITR");
  expect(dialogs()).toBe(1);
  await sheet.getByRole("tab", { name: "Pooler" }).click();
  await expect.element(sheet.getByLabelText("Clients")).toHaveValue("500");
  await sheet.getByLabelText("Clients").fill("700");
  await userEvent.keyboard("{Enter}");
  await vi.waitFor(() => expect(sent.map((s) => s.path)).toEqual([`/postgres/${ID}/pooler`]));
  expect((sent[0]!.body as { max_client_conn: number }).max_client_conn).toBe(700);
  await expect.element(sheet.getByRole("button", { name: "Back" })).toBeVisible();
  expect(footerHeights()).toEqual([32]);
  await sheet.getByRole("button", { name: "Back" }).click();
  await expect.element(sheet.getByLabelText("Clients")).toBeVisible();
});

it("shows one tab panel right after each tab switch", async () => {
  await page.viewport(1440, 900);
  await using _screen = await render(<DatabaseInstancePage id={ID} />, {
    path: `/database/${ID}?settings=version#roles`,
  });
  await expect
    .element(page.getByRole("tab", { name: "Version" }))
    .toHaveAttribute("aria-selected", "true");
  const visible = () =>
    [
      ...document.querySelectorAll<HTMLElement>('[data-slot="sheet-content"] [role=tabpanel]'),
    ].filter((p) => p.offsetParent !== null).length;
  for (const name of ["Performance", "Configuration", "Version", "PITR", "Pooler", "Version"]) {
    const tab = [
      ...document.querySelectorAll<HTMLElement>('[data-slot="sheet-content"] [role=tab]'),
    ].find((t) => t.textContent === name)!;
    await act(() => tab.click());
    expect(visible(), name).toBe(1);
  }
});

it("saves PITR settings from its tab and stays on it", async () => {
  await using _screen = await render(<DatabaseInstancePage id={ID} />, {
    path: `/database/${ID}?settings=pitr#pitr`,
  });
  const sheet = page.elementLocator(document.body).getByRole("dialog");
  await expect.element(sheet.getByLabelText("Base backup schedule")).toHaveValue("@daily");
  expect(activeTab()).toBe("PITR");
  await sheet.getByRole("button", { name: "@weekly" }).click();
  await sheet.getByRole("button", { name: "Save" }).click();
  await vi.waitFor(() => expect(sent.map((s) => s.path)).toEqual([`/postgres/${ID}/pitr`]));
  expect((sent[0]!.body as { schedule: string }).schedule).toBe("@weekly");
  await expect.element(sheet.getByLabelText("Base backup schedule")).toHaveValue("@weekly");
  await expect.element(sheet.getByRole("button", { name: "Cancel" })).not.toBeInTheDocument();
  expect(footerHeights()).toEqual([32]);
  expect(activeTab()).toBe("PITR");
  expect(dialogs()).toBe(1);
});

it("explains WAL staging only for an rclone storage", async () => {
  savedPitr = { ...pitr, storage: "st2" };
  await using _screen = await render(<DatabaseInstancePage id={ID} />, {
    path: `/database/${ID}?settings=pitr#pitr`,
  });
  const sheet = page.elementLocator(document.body).getByRole("dialog");
  await expect.element(sheet.getByText(/uploads it every 5 minutes/)).toBeInTheDocument();
  await sheet.getByRole("combobox", { name: "Storage" }).click();
  await page.getByRole("option", { name: /local/ }).click();
  await expect.element(sheet.getByText(/Every storage except REST server/)).toBeInTheDocument();
  await expect.element(sheet.getByText(/uploads it every 5 minutes/)).not.toBeInTheDocument();
  await expect.element(sheet.getByText(/loses at most 1 minute of changes/)).toBeInTheDocument();
  await sheet.getByRole("combobox", { name: "Storage" }).click();
  await page.getByRole("option", { name: /drive/ }).click();
  await expect.element(sheet.getByText(/uploads it every 5 minutes/)).toBeInTheDocument();
  await expect.element(sheet.getByText(/loses at most 6 minutes of changes/)).toBeInTheDocument();
});

it("edits a parameter inside the sheet and returns to the table", async () => {
  await page.viewport(1440, 900);
  await using _screen = await render(<DatabaseInstancePage id={ID} />, {
    path: `/database/${ID}?settings=tuning#roles`,
  });
  const sheet = page.elementLocator(document.body).getByRole("dialog");
  const row = sheet.getByRole("row", { name: /max_wal_size/ });
  const value = sheet.getByLabelText("Value");
  await row.click();
  await expect.element(value).toHaveValue("1GB");
  expect(dialogs()).toBe(1);
  expect(footerHeights()).toEqual([32, 32, 32]);
  await sheet.getByRole("button", { name: "Back" }).click();
  await expect.element(row).toBeVisible();
  expect(getComputedStyle(row.element().querySelector(".font-mono")!).fontSize).toBe("14px");
  expect(sent).toEqual([]);
  await row.click();
  await expect.element(value).toHaveValue("1GB");
  await expect.poll(() => document.activeElement === value.element()).toBe(true);
  await value.fill("2GB");
  await userEvent.keyboard("{Enter}");
  await expect.element(row).toBeVisible();
  expect(sent.map((x) => x.body)).toEqual([{ values: { max_wal_size: "2GB" } }]);
  await row.click();
  await sheet.getByRole("button", { name: "Reset to default" }).click();
  await expect.element(row).toBeVisible();
  expect(sent.at(-1)!.body).toEqual({ values: { max_wal_size: "DEFAULT" } });
  expect(dialogs()).toBe(1);
  expect(activeTab()).toBe("Performance");
  expect(tabsOnOneLine()).toBe(true);
});

it("opens the access tab from server settings on roles and applies only hba", async () => {
  await page.viewport(1440, 900);
  await using _screen = await render(<DatabaseInstancePage id={ID} />, {
    path: `/database/${ID}#roles`,
  });
  await page.getByRole("button", { name: "Server", exact: true }).click();
  const sheet = page.elementLocator(document.body).getByRole("dialog");
  await expect.element(sheet.getByText("host all all all scram-sha-256")).toBeVisible();
  expect(activeTab()).toBe("Server access");
  expect(tabsOnOneLine()).toBe(true);
  expect(dialogs()).toBe(1);
  await sheet.getByText("Only the instance network and the server").click();
  expect(footerHeights()).toEqual([32, 32]);
  await sheet.getByRole("button", { name: "Apply" }).click();
  await vi.waitFor(() => expect(sent.map((s) => s.path)).toEqual([`/postgres/${ID}/hba`]));
  expect((sent[0]!.body as { preset: string }).preset).toBe("private");
  await clickStill(sheet.getByRole("button", { name: "Close" }).first());
  await vi.waitFor(() => expect(dialogs()).toBe(0));
  await page.getByRole("button", { name: "Server", exact: true }).click();
  await expect.element(sheet.getByText("local all all trust")).toBeVisible();
  expect(activeTab()).toBe("Server access");
});

const sectionSteps = [
  { section: "Databases", button: "Server", tab: "Version" },
  { section: "Roles", button: "Server", tab: "Server access" },
  { section: "PITR", button: "Configure", tab: "PITR" },
  { section: "Pooler", button: "Configure", tab: "Pooler" },
  { section: "Replication", button: "Configure", tab: "Replication" },
  { section: "Dumps", button: "Server", tab: "Version" },
];

it.each([
  [sectionSteps[0]!.section, sectionSteps.slice(0, 2)],
  [sectionSteps[2]!.section, sectionSteps.slice(2, 4)],
  [sectionSteps[4]!.section, sectionSteps.slice(4)],
])("opens the settings section that matches each page section from %s on", async (_, steps) => {
  await page.viewport(1440, 900);
  await using _screen = await render(<DatabaseInstancePage id={ID} />, {
    path: `/database/${ID}#databases`,
  });
  const nav = page.getByRole("navigation", { name: "Sections" });
  for (const s of steps) {
    await clickStill(nav.getByRole("button", { name: new RegExp(`^${s.section}`) }));
    await expect
      .element(nav.getByRole("button", { name: new RegExp(`^${s.section}`) }))
      .toHaveAttribute("aria-current", "page");
    await clickStill(page.getByRole("button", { name: s.button, exact: true }));
    await vi.waitFor(() => expect(activeTab()).toBe(s.tab));
    expect(dialogs()).toBe(1);
    await clickStill(page.getByRole("dialog").getByRole("button", { name: "Close" }).first());
    await vi.waitFor(() => expect(dialogs()).toBe(0));
    await expect
      .element(nav.getByRole("button", { name: new RegExp(`^${s.section}`) }))
      .toHaveAttribute("aria-current", "page");
  }
});

it("opens the pooler tab from the empty pooler state", async () => {
  poolerOn = false;
  await using _screen = await render(<DatabaseInstancePage id={ID} />, {
    path: `/database/${ID}#pooler`,
  });
  await page.getByRole("button", { name: "Turn on" }).click();
  await vi.waitFor(() => expect(activeTab()).toBe("Pooler"));
  const sheet = page.getByRole("dialog");
  await expect.element(sheet.getByLabelText("Clients")).toHaveValue("500");
  await expect.element(sheet.getByRole("button", { name: "Turn on" })).toBeVisible();
  expect(footerHeights()).toEqual([32]);
  expect(dialogs()).toBe(1);
});

function Restore({ of = pitr }: { of?: PgPitr }) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>
        open restore
      </button>
      <PgPitrRestoreSheet open={open} onOpenChange={setOpen} instance={instance} pitr={of} />
    </>
  );
}

it("restore reads a storage with history as of a time only when one is chosen", async () => {
  await using _screen = await render(<Restore />);
  await page.getByRole("button", { name: "open restore" }).click();
  const sheet = page.getByRole("dialog");
  await expect.element(sheet.getByLabelText("New instance name")).toBeVisible();
  expect(document.querySelector("#pitr-as-of")).toBeNull();
  await sheet.getByRole("button", { name: "Cancel" }).click();
  await vi.waitFor(() => expect(dialogs()).toBe(0));
});

it("restore sends the storage time and the point in time as separate fields", async () => {
  const vault = { ...pitr, storage_name: "vault", storage_history: true } as PgPitr;
  await using _screen = await render(<Restore of={vault} />);
  await page.getByRole("button", { name: "open restore" }).click();
  const sheet = page.getByRole("dialog");
  const run = sheet.getByRole("button", { name: "Restore", exact: true });
  const text = () => document.querySelector('[data-slot="sheet-content"]')?.textContent ?? "";
  await expect.element(sheet.getByLabelText("Storage as of")).toBeVisible();
  expect(text()).toContain("Leave empty to read vault as it is now");
  expect(text()).toContain("Window:");
  await expect.element(run).toBeEnabled();

  document.querySelector<HTMLInputElement>("#pitr-as-of")!.focus();
  await userEvent.keyboard("11202026035031{ArrowRight}100000A");
  await vi.waitFor(() =>
    expect(document.querySelector<HTMLInputElement>("#pitr-as-of")!.value).not.toBe(""),
  );
  await expect.element(run).toBeDisabled();
  expect(text()).toContain("Enter a full date and time");
  expect(dialogs()).toBe(1);
  await sheet.getByRole("button", { name: "Now", exact: true }).click();
  await vi.waitFor(() =>
    expect(document.querySelector<HTMLInputElement>("#pitr-as-of")!.value).toBe(""),
  );
  await expect.element(run).toBeEnabled();
  expect(text()).toContain("Window:");

  const at = "2026-11-11T09:00:00";
  await sheet.getByLabelText("Storage as of").fill(at);
  await expect.element(run).toBeEnabled();
  expect(text()).not.toContain("Window:");
  expect(text()).toContain("as the storage held them at this time");
  await run.click();
  await vi.waitFor(() => expect(sent.map((s) => s.path)).toEqual([`/postgres/${ID}/pitr/restore`]));
  const body = sent[0]!.body as { at?: string; time?: string };
  expect(body.at).toBe(new Date(at).toISOString());
  expect(body.time).toBe(new Date(at).toISOString());
});

it("restore names its time field", async () => {
  await using _screen = await render(<Restore />);
  await page.getByRole("button", { name: "open restore" }).click();
  const sheet = page.getByRole("dialog");
  await sheet.getByRole("tab", { name: "Time", exact: true }).click();
  await expect
    .element(sheet.getByLabelText("Time", { exact: true }))
    .toHaveAttribute("type", "datetime-local");
});

it("restore is a sheet that resets on reopen", async () => {
  await using _screen = await render(<Restore />);
  await page.getByRole("button", { name: "open restore" }).click();
  const sheet = page.getByRole("dialog");
  await expect.element(sheet.getByLabelText("New instance name")).toHaveValue("main-restored");
  expect(document.querySelector('[data-slot="sheet-content"]')).not.toBeNull();
  expect(dialogs()).toBe(1);
  expect(footerHeights()).toEqual([32, 32]);
  await sheet.getByLabelText("New instance name").fill("other");
  await sheet.getByRole("button", { name: "Cancel" }).click();
  await vi.waitFor(() => expect(dialogs()).toBe(0));
  await page.getByRole("button", { name: "open restore" }).click();
  await expect.element(sheet.getByLabelText("New instance name")).toHaveValue("main-restored");
  await sheet.getByLabelText("New instance name").fill("copy");
  await userEvent.keyboard("{Enter}");
  await vi.waitFor(() => expect(sent.map((s) => s.path)).toEqual([`/postgres/${ID}/pitr/restore`]));
  expect((sent[0]!.body as { name: string }).name).toBe("copy");
});

it("fits the phone screen on every tab: the tab strip scrolls instead", async () => {
  await page.viewport(400, 800);
  try {
    await using _screen = await render(<DatabaseInstancePage id={ID} />, {
      path: `/database/${ID}?settings=tuning#roles`,
    });
    const sheet = page.elementLocator(document.body).getByRole("dialog");
    const tabs = sheet.getByRole("tab");
    await expect.element(tabs.first()).toBeVisible();
    for (const name of tabs.elements().map((el) => el.textContent!)) {
      await sheet.getByRole("tab", { name, exact: true }).click();
      await vi.waitFor(() => expect(activeTab()).toBe(name));
      const box = sheet.element().getBoundingClientRect();
      expect(box.right).toBeLessThanOrEqual(innerWidth + 1);
      const list = sheet.element().querySelector<HTMLElement>("[role=tablist]")!;
      expect(list.getBoundingClientRect().right).toBeLessThanOrEqual(box.right + 1);
      for (const panel of sheet.element().querySelectorAll("[role=tabpanel]"))
        expect(panel.getBoundingClientRect().right).toBeLessThanOrEqual(box.right + 1);
    }
  } finally {
    await page.viewport(1440, 900);
  }
});

it("asks for sudo when the config is locked, keeps the lock after cancel and opens on confirm", async () => {
  configLocked = true;
  const prompts: boolean[] = [];
  let answer = false;
  const stop = sudoOpen.subscribe(() => {
    if (!sudoOpen.get()) return;
    prompts.push(answer);
    if (answer) configLocked = false;
    queueMicrotask(() => sudoDone(answer));
  });
  try {
    await using screen = await render(<DatabaseInstancePage id={ID} />, {
      path: `/database/${ID}?settings=config#roles`,
    });
    const sheet = page.elementLocator(document.body).getByRole("dialog");
    await expect.element(sheet.getByText("Confirmation required")).toBeVisible();
    expect(prompts).toEqual([false]);
    expect(configReads).toBe(1);
    answer = true;
    await sheet.getByRole("button", { name: "Confirm" }).click();
    await expect.element(sheet.getByText("Confirmation required")).not.toBeInTheDocument();
    expect(prompts).toEqual([false, true]);
    expect(configReads).toBe(2);

    configLocked = true;
    await act(() => screen.client.invalidateQueries({ queryKey: ["pg-config"] }));
    expect(configReads).toBe(3);
    expect(screen.client.getQueryState(["pg-config", ID])?.status).toBe("error");
    await expect.element(sheet.getByText("Confirmation required")).not.toBeInTheDocument();
    expect(prompts).toEqual([false, true]);
  } finally {
    stop();
  }
});
