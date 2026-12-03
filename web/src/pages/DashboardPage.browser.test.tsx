import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { render } from "../../test/render";
import DashboardPage from "./DashboardPage";

beforeEach(() => {
  vi.stubGlobal("fetch", async () => {
    const body = { items: [], series: {}, firing: [], recent: [] };
    return new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
  });
});
afterEach(async () => {
  vi.unstubAllGlobals();
  await page.viewport(1440, 900);
});

function tiles() {
  const grid = document.querySelector('[data-slot="resource-tiles"]')!;
  return [...grid.children].map((el) => {
    const r = el.getBoundingClientRect();
    return { top: Math.round(r.top), left: Math.round(r.left), right: r.right };
  });
}

it("shows the four resource tiles two by two on a phone and in one row on a desktop", async () => {
  for (const [w, rows, cols] of [
    [400, 2, 2],
    [360, 2, 2],
    [1440, 1, 4],
  ] as const) {
    await page.viewport(w, 800);
    await using _screen = await render(<DashboardPage />);
    await vi.waitFor(() => expect(tiles()).toHaveLength(4));
    const t = tiles();
    expect({
      w,
      rows: new Set(t.map((x) => x.top)).size,
      cols: new Set(t.map((x) => x.left)).size,
    }).toEqual({
      w,
      rows,
      cols,
    });
    expect(Math.max(...t.map((x) => x.right))).toBeLessThanOrEqual(innerWidth);
    expect(document.documentElement.scrollWidth).toBeLessThanOrEqual(innerWidth);
  }
});

it("shows how full CPU, memory and disk are and marks the disk above its alert", async () => {
  const base = globalThis.fetch;
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    if (path === "/metrics")
      return Response.json({
        range: "1h",
        from: 0,
        to: 600,
        step: 60,
        interval: 10,
        cpus: 2,
        series: [],
        sample: { cpu: 30, mem_used: 1024 ** 3, mem_total: 4 * 1024 ** 3, swap_total: 0 },
        mounts: [{ path: "/", fstype: "xfs", device: "vda", used: 92e9, free: 8e9, total: 100e9 }],
      });
    if (path === "/alerts")
      return Response.json({
        rules: [{ id: "r", enabled: true, kind: "disk", params: { threshold: 85 } }],
        firing: [],
        recent: [],
      });
    if (path === "/shield/overview")
      return Response.json({ totals: { blocked: 0 }, rule_hits: [] });
    return base(input);
  });
  await page.viewport(1440, 900);
  await using _screen = await render(<DashboardPage />);
  const tile = (key: string) => document.querySelector<HTMLElement>(`[data-key=${key}]`)!;
  const pct = (key: string) => tile(key).querySelector("[data-slot=tile-pct]");
  await vi.waitFor(() => expect(pct("disk")?.textContent).toBe("92%"));
  expect(pct("disk")!.className).toContain("text-warning-fg");
  expect(pct("cpu")?.textContent).toBe("30%");
  expect(pct("cpu")!.className).not.toContain("text-warning-fg");
  expect(pct("mem")?.textContent).toBe("25%");
  expect(pct("net")).toBeNull();
  const bar = (key: string) => tile(key).querySelector<HTMLElement>("[data-slot=progress]")!;
  expect(getComputedStyle(bar("net")).visibility).toBe("hidden");
  expect(bar("net").getBoundingClientRect().top).toBe(bar("cpu").getBoundingClientRect().top);
  expect(getComputedStyle(bar("disk")).visibility).toBe("visible");
  expect(tile("disk").getAttribute("href")).toMatch(/\/disk$/);
  expect(tile("cpu").getAttribute("href")).toMatch(/\/metrics$/);
});
