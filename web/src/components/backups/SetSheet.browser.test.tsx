import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { userEvent } from "vite-plus/test/browser";
import type { BackupSet, BackupStorage } from "@/api/gen";
import { enableMapSet } from "immer";
import { useEffect, useState } from "react";
import { updateSession } from "@/session";
import { render } from "../../../test/render";
import SetSheet from "./SetSheet";

enableMapSet();

let sent: { format?: string; storages: string[] }[] = [];

function respond(body: unknown) {
  return new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
}

function Opened({ set, list = storages }: { set?: BackupSet; list?: BackupStorage[] }) {
  const [open, setOpen] = useState(false);
  useEffect(() => {
    const id = setTimeout(() => setOpen(true));
    return () => clearTimeout(id);
  }, []);
  return <SetSheet set={set} storages={list} open={open} onOpenChange={setOpen} />;
}

const storage = (id: string, name: string, kind: string) =>
  ({
    id,
    name,
    kind,
    features: {
      restic: true,
      archive: kind !== "rest",
      pitr: kind !== "rest",
      free_space: kind === "local",
    },
  }) as BackupStorage;
const storages = [storage("s-local", "disk", "local"), storage("s-rest", "rest-box", "rest")];
const computer = {
  ...storage("s-pc", "MacBook", "device"),
  device: { platform: "darwin", connected: false },
} as BackupStorage;

beforeEach(() => {
  sent = [];
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
    if (input.method !== "GET" && url.pathname.includes("/backups/sets")) {
      const body = await input.json();
      sent.push(body.spec);
      return new Response(JSON.stringify({ status: 422, detail: "held for the test" }), {
        status: 422,
        headers: { "Content-Type": "application/problem+json" },
      });
    }
    return respond({ items: [] });
  });
});
afterEach(() => vi.unstubAllGlobals());

describe("backup set format", () => {
  it("hides REST storages for archives and never sends them", async () => {
    await using screen = await render(<Opened />);
    await userEvent.fill(screen.getByLabelText("Name"), "files");
    await screen.getByText("Ingrest", { exact: true }).click();
    const rest = screen.getByRole("button", { name: "rest-box" });
    await rest.click();
    const steps: { format: string; restVisible: boolean; want: string[] }[] = [
      { format: "Plain archives", restVisible: false, want: ["s-local"] },
      { format: "restic repository", restVisible: true, want: ["s-local", "s-rest"] },
      { format: "Plain archives", restVisible: false, want: ["s-local"] },
    ];
    for (const s of steps) {
      await screen.getByText(s.format, { exact: true }).click();
      if (s.restVisible) await expect.element(rest).toBeVisible();
      else await expect.element(rest).not.toBeInTheDocument();
      const chips = storages
        .map((x) =>
          [...document.querySelectorAll<HTMLElement>("[data-chip]")].find(
            (el) => el.textContent?.trim() === x.name,
          ),
        )
        .filter((el): el is HTMLElement => !!el);
      expect(chips.length).toBe(s.restVisible ? 2 : 1);
      for (const chip of chips) expect(chip.getBoundingClientRect().height).toBe(24);
      const pressed = chips
        .filter((el) => el.getAttribute("aria-pressed") === "true")
        .map((el) => storages.find((x) => x.name === el.textContent?.trim())!.id);
      expect(pressed).toEqual(s.want);
      await screen.getByRole("button", { name: "Create set" }).click();
      await expect.poll(() => sent.length).toBeGreaterThan(0);
      const last = sent.pop()!;
      expect(last.format).toBe(s.format === "Plain archives" ? "archive" : "restic");
      expect(last.storages).toEqual(s.want);
    }
  });

  it("shows the format of an existing set without a switch", async () => {
    const set = {
      id: "set1",
      name: "files",
      enabled: true,
      spec: {
        format: "archive",
        sources: [{ kind: "panel" }],
        storages: ["s-local"],
        schedule: "",
        keep: {},
        excludes: [],
        pre_command: "",
        post_command: "",
      },
    } as unknown as BackupSet;
    await using screen = await render(<Opened set={set} />);
    await expect.element(screen.getByText("Plain archives", { exact: true })).toBeVisible();
    await expect
      .element(screen.getByText("restic repository", { exact: true }))
      .not.toBeInTheDocument();
    await expect.element(screen.getByText("Check files", { exact: true })).toBeVisible();
  });
});

describe("backup to a computer", () => {
  const set = {
    id: "set-pc",
    name: "MacBook",
    enabled: true,
    spec: {
      sources: [{ kind: "panel" }, { kind: "path", path: "/srv/sites" }],
      storages: ["s-pc"],
      schedule: "0 3 * * *",
      keep: { hourly: 0, daily: 1, weekly: 0, monthly: 0 },
      excludes: ["*.log"],
      notify: true,
    },
  } as unknown as BackupSet;

  it("is not offered to other sets", async () => {
    await using screen = await render(<Opened list={[computer, ...storages]} />);
    await expect.element(screen.getByRole("button", { name: "disk" })).toBeVisible();
    await expect.element(screen.getByRole("button", { name: "MacBook" })).not.toBeInTheDocument();
    expect(
      screen.getByRole("button", { name: "disk" }).element().getAttribute("aria-pressed"),
    ).toBe("true");
  });

  it("edits only what the server decides", async () => {
    updateSession({ sudoUntil: Date.now() + 600_000 });
    await using screen = await render(<Opened set={set} list={[computer, ...storages]} />);
    await expect.element(screen.getByText("/srv/sites", { exact: true })).toBeVisible();
    for (const gone of ["Format", "Storages", "Retention", "restic check", "Test restore"])
      expect(document.body.textContent).not.toContain(gone);
    await expect.element(screen.getByLabelText("Exclude", { exact: false })).toHaveValue("*.log");
    expect(document.querySelector("#set-pre, #set-post")).toBeNull();
    await screen.getByText("Weekly", { exact: true }).click();
    await screen.getByRole("button", { name: "Save" }).click();
    await expect.poll(() => sent.length).toBe(1);
    expect(sent[0]).toMatchObject({
      storages: ["s-pc"],
      schedule: "0 3 * * 0",
      excludes: ["*.log"],
      sources: [{ kind: "path", path: "/srv/sites" }, { kind: "panel" }],
    });
    updateSession({ sudoUntil: 0 });
  });
});
