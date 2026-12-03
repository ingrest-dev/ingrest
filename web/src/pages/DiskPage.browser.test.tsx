import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { render } from "../../test/render";
import DiskPage from "./DiskPage";
import { useRoute } from "@/lib/nav";

function WithQuery() {
  const route = useRoute();
  return (
    <>
      <DiskPage />
      <output data-slot="query">{JSON.stringify(route.query)}</output>
    </>
  );
}

const fs = (mount: string, used: number, extra: Record<string, unknown> = {}) => ({
  mount,
  device: `/dev/${mount.length}`,
  fstype: "ext4",
  total: 100e9,
  used,
  free: 100e9 - used,
  parts: [],
  ...extra,
});

let dirsAsked: string[] = [];

beforeEach(() => {
  dirsAsked = [];
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    if (path === "/disk")
      return Response.json({
        filesystems: [
          fs("/", 92e9, { days: 3, parts: ["journal", "panel"] }),
          fs("/data", 40e9, { days: 0, also: ["/home/u", "/srv"] }),
          fs("/srv", 10e9, { days: 0.1 }),
          fs("/var/lib/docker", 90e9, { days: 0, uncounted: 60 * 2 ** 30, uncounted_max: true }),
          fs("/boot", 1e9),
          fs("/mnt/share", 0, {
            free: 0,
            total: 0,
            stale: true,
            also: ["/a", "/b"],
            also_more: 3,
            uncounted: 5e9,
          }),
        ],
        parts: [{ key: "images", size: 30 * 2 ** 30 }],
      });
    if (path === "/alerts")
      return Response.json({
        rules: [{ id: "r", enabled: true, kind: "disk", params: { threshold: 85 } }],
        firing: [],
        recent: [],
      });
    if (path === "/disk/dirs") {
      const dir = new URL(input.url).searchParams.get("path") ?? "/";
      dirsAsked.push(dir);
      if (dir !== "/")
        return Response.json({ path: dir, size: 0, entries: [], other: 0, partial: false });
      return Response.json({
        path: "/",
        size: 5e9,
        entries: [
          {
            name: "data",
            path: "/data",
            dir: true,
            mount: true,
            size: 0,
            fs: "/data",
            fs_used: 40 * 2 ** 30,
          },
          { name: "srv", path: "/srv", dir: true, mount: true, size: 0, fs: "/data" },
          { name: "share", path: "/share", dir: true, mount: true, size: 0 },
          { name: "usr", path: "/usr", dir: true, size: 5e9 },
        ],
        other: 0,
        partial: false,
      });
    }
    return Response.json({}, { status: 404 });
  });
});
afterEach(() => vi.unstubAllGlobals());

it("lists file systems in wide rows with the fill forecast and the alert mark", async () => {
  await page.viewport(1440, 900);
  await using screen = await render(<DiskPage />, { path: "/disk" });
  const rows = () => [...document.querySelectorAll<HTMLElement>("[data-slot=filesystem-row]")];
  await expect.poll(() => rows().length).toBe(6);
  await expect.element(screen.getByRole("heading", { name: "File systems 6" })).toBeVisible();
  const fill = (i: number) => rows()[i]!.querySelector<HTMLElement>("[data-slot=filesystem-fill]");
  const text = (el: Element | null) => el?.textContent?.replace(/\s+/g, " ").trim();

  expect(text(rows()[0]!.querySelector("[title]"))).toBe(
    "ext4 · /dev/1 · systemd journal, Panel data",
  );
  expect(text(fill(0))).toBe("≈ 3 days until full at the current growth");
  expect(fill(0)!.className).toContain("text-warning-fg");
  expect(text(rows()[0]!)).toContain("92%");

  expect(text(rows()[1]!.querySelector("[title]"))).toBe("ext4 · /dev/5 · also at /home/u, /srv");
  expect(text(fill(1))).toBe("No growth detected");
  expect(fill(1)!.className).not.toContain("text-warning-fg");
  expect(text(fill(2))).toBe("≈ 1 day until full at the current growth");
  expect(text(fill(3))).toBe("Above the alert at 85%");
  expect(fill(3)!.className).toContain("text-warning-fg");
  expect(fill(4)).toBeNull();

  const stale = rows()[5]!;
  expect(text(stale.querySelector("[title]"))).toBe("ext4 · /dev/10 · also at /a, /b, +3 more");
  expect(text(stale.querySelector("[data-slot=filesystem-stale]"))).toBe(
    "Not responding, size unknown",
  );
  expect(stale.querySelector("[role=progressbar]")).toBeNull();
  expect(text(stale)).not.toContain("0%");

  const top = rows()[0]!.getBoundingClientRect();
  expect(Math.round(top.width)).toBeGreaterThan(800);
  const mid = (el: Element) => {
    const r = el.getBoundingClientRect();
    return r.top + r.height / 2;
  };
  const cells = [...rows()[0]!.children];
  for (const c of cells) expect(Math.abs(mid(c) - mid(cells[0]!))).toBeLessThan(2);
});

it("lists mount points first with their file system and opens them", async () => {
  await page.viewport(1440, 900);
  await using screen = await render(<DiskPage />, { path: "/disk" });
  const own = screen.getByRole("button", { name: /^data\/ file system ?40(\.0)? GB$/ });
  await expect.element(own).toBeVisible();
  await expect
    .element(screen.getByRole("button", { name: /^srv\/ part of \/data$/ }))
    .toBeVisible();
  const share = screen.getByRole("button", { name: /^share\/ counted separately$/ });
  await expect.element(share).toBeVisible();
  expect(share.element().textContent).not.toMatch(/\d (B|KB|MB|GB)/);
  const names = [...screen.container.querySelectorAll("button")]
    .map((b) => b.textContent?.match(/^(\w+)\//)?.[1])
    .filter(Boolean);
  expect(names).toEqual(["data", "srv", "share", "usr"]);
  await own.click();
  await expect.poll(() => dirsAsked.at(-1)).toBe("/data");
});

it("shows the uncategorized space of each file system and opens its mount", async () => {
  await page.viewport(1440, 900);
  await using screen = await render(<DiskPage />, { path: "/disk" });
  const rows = () =>
    [...document.querySelectorAll<HTMLElement>("[data-slot=disk-part]")].map((r) =>
      r.textContent?.replace(/\s+/g, " ").trim(),
    );
  await expect.poll(() => rows().length).toBe(2);
  expect(rows()[0]).toMatch(/^Not categorized \/var\/lib\/docker≤ 60(\.0)? GB67%$/);
  expect(rows()[1]).toMatch(/^Images 30(\.0)? GB33%$/);
  await screen.getByRole("button", { name: "Show in directories" }).click();
  await expect.poll(() => dirsAsked.at(-1)).toBe("/var/lib/docker");
});

it("opens a file system from its row and keeps the other query", async () => {
  await page.viewport(1440, 900);
  await using screen = await render(<WithQuery />, { path: "/disk?tab=x" });
  const rows = () => [...document.querySelectorAll<HTMLElement>("[data-slot=filesystem-row]")];
  await expect.poll(() => rows().length).toBe(6);
  rows()[1]!.click();
  await expect.poll(() => dirsAsked.at(-1)).toBe("/data");
  await expect
    .poll(() => JSON.parse(screen.container.querySelector("[data-slot=query]")!.textContent!))
    .toEqual({ tab: "x", path: "/data" });
  rows()[5]!.click();
  await new Promise((r) => setTimeout(r, 100));
  expect(dirsAsked.at(-1)).toBe("/data");
});
