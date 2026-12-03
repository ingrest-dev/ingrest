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
