import * as fc from "fast-check";
import { expect, test } from "vite-plus/test";
import {
  areasOf,
  DEVICE_BACKUPS,
  DESTRUCTIVE,
  levelsFrom,
  rootAccess,
  scopesFrom,
  scopeTone,
  SUDO,
  type Area,
  type Level,
} from "./scopes";

const areas: Area[] = [
  { key: "audit", write: false },
  { key: "firewall", write: true },
  { key: "sites", write: true },
];

test("areasOf groups, sorts and skips what is not an area", () => {
  expect(
    areasOf([
      "sites:read",
      "sites:write",
      "audit:read",
      "*:write",
      "*",
      SUDO,
      DESTRUCTIVE,
      DEVICE_BACKUPS,
    ]),
  ).toEqual([
    { key: "audit", write: false },
    { key: "sites", write: true },
  ]);
});

test("levelsFrom reads the wildcards", () => {
  expect(levelsFrom(["*"], areas)).toEqual({ audit: "read", firewall: "write", sites: "write" });
  expect(levelsFrom(["*:write"], areas).sites).toBe("write");
  expect(levelsFrom(["*:read"], areas)).toEqual({ audit: "read", firewall: "read", sites: "read" });
  expect(levelsFrom([], areas)).toEqual({ audit: "none", firewall: "none", sites: "none" });
});

test("levelsFrom takes the higher of own and wildcard", () => {
  const out = levelsFrom(["*:read", "sites:write"], areas);
  expect(out).toEqual({ audit: "read", firewall: "read", sites: "write" });
});

test("levelsFrom clamps write on a read-only area", () => {
  expect(levelsFrom(["audit:write"], areas).audit).toBe("read");
});

test("scopesFrom collapses full access to a wildcard", () => {
  const all = { audit: "read", firewall: "write", sites: "write" } as const;
  expect(scopesFrom(all, areas, false, false)).toEqual(["*:write"]);
  const read = { audit: "read", firewall: "read", sites: "read" } as const;
  expect(scopesFrom(read, areas, false, false)).toEqual(["*:read"]);
});

test("scopesFrom lists partial access and appends the flags", () => {
  const some = { audit: "none", firewall: "read", sites: "write" } as const;
  expect(scopesFrom(some, areas, true, true)).toEqual([
    "firewall:read",
    "sites:write",
    DESTRUCTIVE,
    SUDO,
  ]);
});

test("scopesFrom with nothing selected grants nothing", () => {
  expect(scopesFrom({}, areas, false, false)).toEqual([]);
  expect(scopesFrom({}, [], false, false)).toEqual([]);
});

test("levels survive scopesFrom and levelsFrom", async () => {
  const areaList = fc.uniqueArray(
    fc.record({ key: fc.stringMatching(/^[a-z]{1,5}$/), write: fc.boolean() }),
    { selector: (a) => a.key, minLength: 1, maxLength: 5 },
  );
  await fc.assert(
    fc.property(
      areaList.chain((list) =>
        fc.tuple(
          fc.constant(list),
          fc.tuple(
            ...list.map((a) =>
              fc.constantFrom<Level>("none", "read", ...(a.write ? (["write"] as const) : [])),
            ),
          ),
          fc.boolean(),
          fc.boolean(),
        ),
      ),
      ([list, picked, destructive, sudo]) => {
        const levels = Object.fromEntries(list.map((a, i) => [a.key, picked[i]!]));
        const scopes = scopesFrom(levels, list, destructive, sudo);
        expect(levelsFrom(scopes, list)).toEqual(levels);
        expect(scopes.includes(DESTRUCTIVE)).toBe(destructive);
        expect(scopes.includes(SUDO)).toBe(sudo);
      },
    ),
  );
});

test("rootAccess needs write on a root area", () => {
  expect(rootAccess({ firewall: "write" })).toBe(true);
  expect(rootAccess({ ssh: "write" })).toBe(true);
  expect(rootAccess({ system: "write" })).toBe(true);
  expect(rootAccess({ panel: "write" })).toBe(true);
  expect(rootAccess({ system: "read", panel: "read", nodes: "write" })).toBe(false);
  expect(rootAccess({ firewall: "read", ssh: "none", sites: "write" })).toBe(false);
});

test("scopeTone ranks danger", () => {
  for (const s of ["*", "*:write", DESTRUCTIVE, SUDO])
    expect(scopeTone(s)).toContain("destructive");
  expect(scopeTone("sites:write")).toContain("warning");
  expect(scopeTone("sites:read")).toContain("muted");
});
