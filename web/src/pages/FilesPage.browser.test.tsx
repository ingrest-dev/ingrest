import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import type { FileEntry, FileListing } from "@/api/gen";
import { render } from "../../test/render";
import LinkedPathDialog from "@/components/LinkedPathDialog";
import FilesPage from "./FilesPage";

function respond(body: unknown) {
  return new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
}

function entry(path: string, type: FileEntry["type"]): FileEntry {
  return {
    name: path.split("/").pop()!,
    path,
    type,
    size: 10,
    mode: type === "dir" ? "drwxr-xr-x" : "-rw-r--r--",
    perm: "0755",
    mtime: "2026-11-07T10:00:00Z",
    owner: "root",
    group: "root",
    uid: 0,
    gid: 0,
  };
}

const tree: Record<string, FileEntry[]> = {
  "/srv/sites": [entry("/srv/sites/web", "dir")],
  "/srv/sites/web": [entry("/srv/sites/web/index.html", "file")],
  "/srv/future": [entry("/srv/future/thing", "dir")],
  "/var/log/ingrest": [entry("/var/log/ingrest/panel.log", "file")],
  "/opt/ingrest/data": [
    entry("/opt/ingrest/data/backups", "dir"),
    entry("/opt/ingrest/data/master.key", "file"),
  ],
};

beforeEach(() => {
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
    if (url.pathname.endsWith("/files/places"))
      return respond({
        items: [
          { id: "sites", path: "/srv/sites", exists: true, zone: "free" },
          { id: "future", path: "/srv/future", exists: true, zone: "free" },
          { id: "data", path: "/opt/ingrest/data", exists: true, zone: "protected" },
        ],
      });
    if (url.pathname.endsWith("/files")) {
      const p = url.searchParams.get("path") ?? "/";
      const entries = tree[p] ?? [];
      const body: FileListing = {
        path: p,
        entries,
        total: entries.length,
        offset: 0,
        limit: 100,
        truncated: false,
        zone: p.startsWith("/var/log")
          ? "readonly"
          : p.startsWith("/opt/ingrest")
            ? "protected"
            : "free",
      };
      return respond(body);
    }
    return respond({});
  });
});
afterEach(() => vi.unstubAllGlobals());

describe("files page with a place this build does not know", () => {
  it("keeps rendering while walking places and folders", async () => {
    await using screen = await render(<FilesPage />, { path: "/files?path=%2Fsrv%2Fsites" });
    const alive = async (row: string) => {
      await expect.element(screen.getByText(row, { exact: true }).first()).toBeVisible();
      expect(document.body.textContent).not.toMatch(/Minified React error|Something went wrong/);
    };
    const place = (label: string) =>
      [...screen.container.querySelectorAll("aside button")].find(
        (b) => b.textContent?.trim() === label,
      ) as HTMLElement;
    await alive("web");
    expect(place("future")).toBeTruthy();
    expect(place("future").querySelector("svg")).toBeTruthy();
    place("future").click();
    await alive("thing");
    place("Sites").click();
    await alive("web");
    place("future").click();
    await alive("thing");
  });
});

describe("quick access panel", () => {
  it("collapses, stays collapsed after a reload and opens again", async () => {
    await page.viewport(1280, 800);
    localStorage.removeItem("ingrest.files.places");
    const aside = () => document.querySelector("aside")!;
    const shown = () => getComputedStyle(aside()).display !== "none";
    const mobile = () => document.querySelector<HTMLElement>('button[aria-label="Quick access"]')!;
    const toggle = () =>
      document.querySelector<HTMLElement>(
        'button[aria-label="Hide quick access"], button[aria-label="Show quick access"]',
      )!;
    const steps: { open: boolean; reload?: boolean }[] = [
      { open: true },
      { open: false },
      { open: false, reload: true },
      { open: true },
      { open: true, reload: true },
      { open: false },
    ];
    let screen = await render(<FilesPage />, { path: "/files?path=%2Fsrv%2Fsites" });
    try {
      for (const [i, step] of steps.entries()) {
        if (step.reload) {
          await screen[Symbol.asyncDispose]();
          screen = await render(<FilesPage />, { path: "/files?path=%2Fsrv%2Fsites" });
        } else if (i > 0) toggle().click();
        await expect.poll(shown, { message: `step ${i}` }).toBe(step.open);
        expect(getComputedStyle(mobile()).display === "none", `step ${i}`).toBe(step.open);
        expect(toggle().getAttribute("aria-pressed"), `step ${i}`).toBe(String(step.open));
        expect(localStorage.getItem("ingrest.files.places") ?? "open").toBe(
          step.open ? "open" : "closed",
        );
      }
    } finally {
      await screen[Symbol.asyncDispose]();
      localStorage.removeItem("ingrest.files.places");
    }
  });

  it("shows the zone notice as text-sm with its icon centred on the first line", async () => {
    await page.viewport(1280, 800);
    await using screen = await render(<FilesPage />, {
      path: "/files?path=%2Fvar%2Flog%2Fingrest",
    });
    await expect.element(screen.getByText("panel.log", { exact: true })).toBeVisible();
    const notice = [...document.querySelectorAll<HTMLElement>("div")].find(
      (d) => d.classList.contains("bg-warning-bg") && d.querySelector("svg"),
    )!;
    const icon = notice.querySelector("svg")!.getBoundingClientRect();
    const style = getComputedStyle(notice);
    const lineMid =
      notice.getBoundingClientRect().top +
      parseFloat(style.paddingTop) +
      parseFloat(style.lineHeight) / 2;
    expect(Math.abs(icon.top + icon.height / 2 - lineMid)).toBeLessThanOrEqual(0.5);
    expect(getComputedStyle(notice).fontSize).toBe("14px");
    expect(icon.height).toBe(16);
  });
});

describe("panel data", () => {
  it("opens and downloads single files, never folders", async () => {
    await page.viewport(1280, 800);
    await using screen = await render(<FilesPage />, {
      path: "/files?path=%2Fopt%2Fingrest%2Fdata",
    });
    await expect
      .element(screen.getByText("reading a file needs sudo", { exact: false }))
      .toBeVisible();
    const menu = async (row: string) => {
      const tr = screen.getByRole("row").filter({ hasText: row });
      await tr.getByRole("button", { name: "Actions" }).click();
      await expect.element(page.getByRole("menu")).toHaveFocus();
      const items = [...document.querySelectorAll('[role="menuitem"]')].map((i) => i.textContent);
      await userEvent.keyboard("{Escape}");
      await expect.element(page.getByRole("menu")).not.toBeInTheDocument();
      return items;
    };
    const file = await menu("master.key");
    expect(file).toContain("Open in editor");
    expect(file).toContain("Download");
    expect(file).not.toContain("Rename");
    const dir = await menu("backups");
    expect(dir).toContain("Open");
    expect(dir).not.toContain("Download as tar.gz");
    expect(dir).not.toContain("Download");
  });
});

describe("entries behind a link", () => {
  it("deletes them only after the real folder is confirmed", async () => {
    await page.viewport(1280, 800);
    const dir = "/srv/sites/web/link";
    let names = ["one", "two", "three"];
    const calls: { paths: string[]; real: string[] }[] = [];
    vi.stubGlobal("fetch", async (input: Request) => {
      const url = new URL(input.url);
      if (url.pathname.endsWith("/files/places")) return respond({ items: [] });
      if (url.pathname.endsWith("/files/delete")) {
        const { paths } = (await input.json()) as { paths: string[] };
        const real = url.searchParams.getAll("real_path");
        calls.push({ paths, real });
        if (real.join() !== "/srv/sites/other")
          return Response.json(
            {
              status: 409,
              code: "linked_path",
              errors: [{ location: "query.real_path", value: "/srv/sites/other" }],
            },
            { status: 409 },
          );
        names = names.filter((n) => !paths.includes(`${dir}/${n}`));
        return respond({ trash: paths });
      }
      if (url.pathname.endsWith("/files"))
        return respond({
          path: dir,
          entries: names.map((n) => entry(`${dir}/${n}`, "file")),
          total: names.length,
          offset: 0,
          limit: 100,
          truncated: false,
          zone: "free",
        });
      return respond({});
    });
    await using screen = await render(
      <>
        <FilesPage />
        <LinkedPathDialog />
      </>,
      { path: `/files?path=${encodeURIComponent(dir)}` },
    );
    const question = page.getByRole("alertdialog", { name: "This path leads elsewhere" });
    const paths = [`${dir}/one`, `${dir}/two`];
    await screen.getByRole("checkbox", { name: "one" }).click();
    await screen.getByRole("checkbox", { name: "two" }).click();
    await screen.getByRole("button", { name: "Delete", exact: true }).click();
    const remove = page.getByRole("button", { name: "Move to trash" });
    await remove.click();
    await expect.element(question.getByText("/srv/sites/other")).toBeVisible();
    expect(calls).toEqual([{ paths, real: [] }]);

    await question.getByRole("button", { name: "Cancel" }).click();
    await expect.element(question).not.toBeInTheDocument();
    await expect.element(page.getByText("Nothing was changed", { exact: false })).toBeVisible();
    expect(calls).toHaveLength(1);
    expect(names).toEqual(["one", "two", "three"]);

    await remove.click();
    await question.getByRole("button", { name: "Continue" }).click();
    await expect.element(page.getByRole("alertdialog")).not.toBeInTheDocument();
    expect(calls.slice(1)).toEqual([
      { paths, real: [] },
      { paths, real: ["/srv/sites/other"] },
    ]);
    await expect.element(screen.getByRole("checkbox", { name: "one" })).not.toBeInTheDocument();
    await expect.element(screen.getByRole("checkbox", { name: "three" })).toBeVisible();
  });
});
