import { expect, test } from "vite-plus/test";
import type { App, BackupSet, BackupSource } from "@/api/gen";
import { appTargets, coverage } from "./coverage";

const set = (id: string, sources: BackupSource[], last?: string) =>
  ({
    id,
    name: id,
    enabled: true,
    spec: { sources, storages: ["s1", "s2"] },
    repos: [
      { storage_id: "s1", snapshots: 0 },
      { storage_id: "s2", snapshots: 4 },
    ],
    last_run: last ? { kind: "backup", status: "succeeded", finished_at: last } : undefined,
  }) as unknown as BackupSet;

const path = (p: string): BackupSource => ({ kind: "path", path: p });

test("matches the folder itself or a parent, never a sibling with the same prefix", () => {
  const sets = [
    set("exact", [path("/srv/sites/demo")]),
    set("parent", [path("/srv/sites/")]),
    set("sibling", [path("/srv/sites/demo2"), path("/srv/sites/dem")]),
    set("root", [path("/")]),
  ];
  const got = coverage(sets, [{ kind: "path", path: "/srv/sites/demo/" }]);
  expect(got.map((c) => [c.set.id, c.items, c.subpaths])).toEqual([
    ["exact", ["path:/srv/sites/demo"], {}],
    ["parent", ["path:/srv/sites/"], { "path:/srv/sites/": ["demo"] }],
    ["root", ["path:/"], { "path:/": ["srv/sites/demo"] }],
  ]);
  expect(got.every((c) => c.storage === "s2")).toBe(true);
});

test("takes the deepest source of a set and drops subpaths once the whole item is wanted", () => {
  const sets = [set("both", [path("/srv"), path("/srv/apps/shop"), path("/srv/sites")])];
  expect(
    coverage(sets, [
      { kind: "path", path: "/srv/apps/shop/shared" },
      { kind: "path", path: "/srv/sites/a" },
      { kind: "path", path: "/srv/sites/b" },
    ])[0],
  ).toMatchObject({
    items: ["path:/srv/apps/shop", "path:/srv/sites"],
    subpaths: { "path:/srv/apps/shop": ["shared"], "path:/srv/sites": ["a", "b"] },
  });
  expect(
    coverage(sets, [
      { kind: "path", path: "/srv/sites/a" },
      { kind: "path", path: "/srv/sites" },
    ])[0],
  ).toMatchObject({ items: ["path:/srv/sites"], subpaths: {} });
});

test("matches volumes, compose volume prefixes and databases by their own keys", () => {
  const sets = [
    set(
      "data",
      [
        { kind: "volume", runtime: "docker", volume: "ingrest-app-shop_data" },
        { kind: "volume", runtime: "docker", volume: "ingrest-app-shop2_data" },
        { kind: "volume", runtime: "docker", volume: "appdata" },
        { kind: "volume", runtime: "", volume: "appdata" },
        { kind: "pg", instance: "i1", database: "shop" },
        { kind: "pg", instance: "i2", database: "shop" },
      ],
      "2026-12-18T03:00:00Z",
    ),
    set(
      "other",
      [{ kind: "volume", runtime: "docker", volume: "appdata" }],
      "2026-12-19T03:00:00Z",
    ),
  ];
  expect(coverage(sets, [{ kind: "volumes", prefix: "ingrest-app-shop_" }])[0]?.items).toEqual([
    "volume:docker/ingrest-app-shop_data",
  ]);
  expect(coverage(sets, [{ kind: "volume", name: "appdata" }]).map((c) => c.set.id)).toEqual([
    "other",
    "data",
  ]);
  expect(coverage(sets, [{ kind: "pg", instance: "i1", database: "shop" }])).toMatchObject([
    { items: ["pg:i1/shop"], last: "2026-12-18T03:00:00Z" },
  ]);
  expect(coverage(sets, [{ kind: "pg", instance: "i3", database: "shop" }])).toEqual([]);
});

test("finds an app's data where the server keeps it", () => {
  const spec = { run: { volumes: [{ name: "data", path: "/data" }] } } as unknown as App["spec"];
  expect(appTargets({ name: "shop", spec, dir: "/data/apps/shop" }, true)).toEqual([
    { kind: "path", path: "/data/apps/shop/shared" },
    { kind: "volumes", prefix: "ingrest-app-shop_" },
  ]);
  expect(appTargets({ name: "shop", spec }, true)[0]).toEqual({
    kind: "path",
    path: "/srv/apps/shop/shared",
  });
  expect(appTargets({ name: "shop", spec, dir: "/data/apps/shop" }, false)).toEqual([
    { kind: "volume", name: "ingrest-app-shop-data" },
  ]);
});
