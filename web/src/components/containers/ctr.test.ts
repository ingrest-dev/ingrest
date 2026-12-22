import * as fc from "fast-check";
import { expect, test } from "vite-plus/test";
import type { ContainerStatsItem } from "@/api/gen";
import { applyStats, eventKeys, streamBadge, type ContainerStats } from "./ctr";

const item = (id: string, cpu: number) => ({ id, cpu, memory: cpu * 2 }) as ContainerStatsItem;

test("stats follow the latest snapshot and history stays capped", async () => {
  await fc.assert(
    fc.property(
      fc.array(fc.array(fc.constantFrom("a", "b", "c"), { maxLength: 3 }), { maxLength: 80 }),
      (frames) => {
        let s: ContainerStats = { stats: new Map(), history: new Map() };
        const counts = new Map<string, number>();
        frames.forEach((ids, n) => {
          const unique: string[] = [...new Set(ids)];
          s = applyStats(
            s,
            unique.map((id) => item(id, n)),
          );
          for (const id of unique) counts.set(id, (counts.get(id) ?? 0) + 1);
          expect(s.at).toBeTypeOf("number");
          expect([...s.stats.keys()].sort()).toEqual([...unique].sort());
          for (const [id, h] of s.history) {
            expect(h.length).toBe(Math.min(60, counts.get(id) ?? 0));
            if (unique.includes(id)) expect(h.at(-1)).toEqual({ cpu: n, mem: n * 2 });
          }
        });
      },
    ),
  );
});

test("runtime events invalidate each key once", () => {
  const keys = eventKeys(["container", "image", "image", "unknown"]);
  expect(new Set(keys.map((k) => k.join("/"))).size).toBe(keys.length);
  expect(keys).toContainEqual(["disk-usage"]);
  expect(eventKeys([])).toEqual([]);
});

test("the stream badge stays quiet while the first frame is on its way", () => {
  const steps: [string, number | undefined, number, ReturnType<typeof streamBadge>][] = [
    ["page opened", undefined, 0, undefined],
    ["first frame not yet due", undefined, 2500, undefined],
    ["slow first collect", undefined, 7000, undefined],
    ["first frame", 7500, 7500, "live"],
    ["slow collect between frames", 7500, 22_000, "live"],
    ["stream silent", 7500, 28_000, "connecting"],
    ["back", 29_000, 29_000, "live"],
  ];
  for (const [name, at, now, want] of steps) expect(streamBadge(at, 0, now), name).toBe(want);
  expect(streamBadge(undefined, 0, 9000), "never connected").toBe("connecting");
});
