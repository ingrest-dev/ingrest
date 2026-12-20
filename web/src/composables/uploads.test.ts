import * as fc from "fast-check";
import { expect, test, vi } from "vite-plus/test";
import { nextQueued, planUploads, type UploadItem } from "./uploads";

vi.hoisted(() => {
  vi.stubGlobal("localStorage", { getItem: () => null, setItem() {}, removeItem() {} });
});

const file = (name: string, size: number) => new File([new Uint8Array(size)], name);

test("few files go one by one, many small files go in bundles", () => {
  const few = planUploads({ files: [{ file: file("a", 1), rel: "" }], dirs: [] }, "/srv");
  expect(few).toHaveLength(1);
  expect(few[0]).toMatchObject({ name: "a", dir: "/srv", count: 1 });

  const many = Array.from({ length: 25 }, (_, i) => ({ file: file(`f${i}`, 10), rel: "d" }));
  const big = { file: file("big", 5 << 20), rel: "" };
  const plan = planUploads({ files: [...many, big], dirs: ["empty"] }, "/srv");
  expect(plan.filter((p) => p.file)).toHaveLength(1);
  const bundles = plan.filter((p) => p.bundle);
  expect(bundles.reduce((n, b) => n + b.count, 0)).toBe(25);
  expect(bundles[0]!.bundle!.some((e) => e.name === "empty" && !e.file)).toBe(true);
  expect(bundles[0]!.bundle!.some((e) => e.name === "d/f0")).toBe(true);
});

test("the queue never runs more than four uploads", async () => {
  const states = ["queued", "uploading", "done", "error", "canceled"] as const;
  await fc.assert(
    fc.property(fc.array(fc.constantFrom(...states), { maxLength: 20 }), (list) => {
      const items = list.map((state, id) => ({ id, state }) as UploadItem);
      const running = items.filter((i) => i.state === "uploading").length;
      const next = nextQueued(items);
      expect(next.every((i) => i.state === "queued")).toBe(true);
      expect(running + next.length).toBeLessThanOrEqual(Math.max(4, running));
      const queued = items.filter((i) => i.state === "queued");
      expect(next).toEqual(queued.slice(0, Math.max(0, 4 - running)));
    }),
  );
});

test("a drop of 50 000 small files is planned without a quadratic scan", () => {
  const files = Array.from({ length: 50_000 }, (_, i) => ({ file: file(`f${i}`, 10), rel: "d" }));
  const started = performance.now();
  const plan = planUploads({ files, dirs: [] }, "/srv");
  expect(performance.now() - started).toBeLessThan(500);
  expect(plan.reduce((n, p) => n + p.count, 0)).toBe(50_000);
});
