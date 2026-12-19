import { afterEach, expect, it, vi } from "vite-plus/test";
import type { BackupSet } from "@/api/gen";
import { render } from "../../../test/render";
import RunsView from "./RunsView";

const set = {
  id: "set1",
  name: "nightly",
  enabled: true,
  spec: {},
  repos: [],
} as unknown as BackupSet;
const run = (id: string, trigger: string, actor: string) => ({
  id,
  set_id: "set1",
  kind: "backup",
  trigger,
  actor,
  status: "succeeded",
  started_at: "2026-11-22T03:00:00Z",
  finished_at: "2026-11-22T03:00:05Z",
  duration: 5,
  warnings: [],
});

afterEach(() => vi.unstubAllGlobals());

it("names who started a run, and says scheduled only for the scheduler", async () => {
  const items = [
    run("r1", "schedule", ""),
    run("r2", "schedule", "cron"),
    run("r3", "schedule", "admin"),
    run("r4", "manual", "admin"),
    run("r5", "manual", ""),
  ];
  vi.stubGlobal(
    "fetch",
    async () =>
      new Response(JSON.stringify({ items }), { headers: { "Content-Type": "application/json" } }),
  );
  await using _screen = await render(<RunsView set={set} />);
  const rows = await vi.waitFor(() => {
    const r = [...document.querySelectorAll("tbody tr")];
    expect(r).toHaveLength(5);
    return r;
  });
  const who = rows.map((r) => r.querySelector("td span.block")?.textContent);
  expect(who).toEqual(["scheduled", "cron", "admin", "admin", "manual"]);
});

it("tells what a restore did, and keeps old restore rows readable", async () => {
  const items = [
    {
      ...run("r1", "manual", "admin"),
      kind: "restore",
      status: "partial",
      snapshot: "00aa0000",
      warnings: ["restored into /opt/ingrest/data/backups/restores/x"],
      restore: {
        mode: "original",
        items: ["pg:i1/shop", "volume:docker/appdata", "path:/srv/sites/demo", "path:/var/www"],
        subpaths: { "path:/srv/sites/demo": ["public", "app.php"] },
        results: [
          { key: "pg:i1/shop", kind: "pg", label: "main/shop", action: "replace", target: "shop" },
          {
            key: "path:/srv/sites/demo",
            kind: "path",
            label: "/srv/sites/demo",
            action: "replace",
            target: "/srv/sites/demo",
            error: "disk full",
          },
        ],
      },
    },
    {
      ...run("r2", "manual", "admin"),
      kind: "restore",
      snapshot: "00bb0000",
      warnings: ["restored into /opt/ingrest/data/backups/restores/y", "1 file skipped"],
    },
  ];
  vi.stubGlobal(
    "fetch",
    async () =>
      new Response(JSON.stringify({ items }), { headers: { "Content-Type": "application/json" } }),
  );
  await using _screen = await render(<RunsView set={set} />);
  const rows = await vi.waitFor(() => {
    const r = [...document.querySelectorAll<HTMLElement>("tbody tr")];
    expect(r).toHaveLength(2);
    return r;
  });
  const fresh = rows[0]!.textContent ?? "";
  expect(fresh).toContain(
    "Over the current · Database shop, Volume appdata, Site demo: public, app.php, /var/www",
  );
  expect(fresh).toContain("Site demo: disk full");
  expect(fresh).not.toContain("restored into");
  expect(fresh).not.toContain("pg:i1");
  const spans = [...rows[1]!.querySelectorAll("span")];
  const into = spans.find((s) => s.textContent?.startsWith("restored into "))!;
  const skipped = spans.find((s) => s.textContent === "1 file skipped")!;
  expect(into.className).toContain("text-muted-foreground");
  expect(skipped.className).toContain("text-warning-fg");
  for (const r of rows) expect(r.scrollWidth).toBeLessThanOrEqual(r.clientWidth + 1);
});
