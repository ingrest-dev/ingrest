import * as fc from "fast-check";
import { afterEach, beforeEach, expect, test, vi } from "vite-plus/test";
import type { PgLink } from "@/api/gen";
import { i18n } from "@/i18n";
import {
  compact,
  daysSince,
  formatAge,
  linkTo,
  maskPassword,
  percent,
  poolerBody,
  poolerForm,
  poolerTotal,
  psqlCommand,
  withPassword,
} from "./pg";

vi.hoisted(() => {
  vi.stubGlobal("localStorage", { getItem: () => null, setItem() {}, removeItem() {} });
});

const url = "postgres://app:old@db.local:5432/main?sslmode=disable";

beforeEach(() => {
  void i18n.changeLanguage("en");
});

afterEach(() => {
  vi.useRealTimers();
});

test("percent keeps the requested digits", () => {
  expect(percent(0.1234)).toBe("12.3%");
  expect(percent(1, 0)).toBe("100%");
});

test("formatAge changes unit at the boundaries", () => {
  expect(formatAge(0.25)).toBe("250 ms");
  expect(formatAge(1)).toBe("1.0 s");
  expect(formatAge(59.94)).toBe("59.9 s");
  expect(formatAge(60)).toBe("1m 0s");
  expect(formatAge(3599)).toBe("59m 59s");
  expect(formatAge(3600)).toBe("1h 0m");
  expect(formatAge(93_780)).toBe("26h 3m");
});

test("compact shortens large numbers", () => {
  expect(compact(950)).toBe("950");
  expect(compact(1500)).toBe("1.5K");
});

test("daysSince counts whole days", () => {
  vi.useFakeTimers({ now: new Date("2026-03-10T12:00:00Z") });
  expect(daysSince()).toBeUndefined();
  expect(daysSince(null)).toBeUndefined();
  expect(daysSince("2026-03-10T00:00:00Z")).toBe(0);
  expect(daysSince("2026-03-08T11:00:00Z")).toBe(2);
});

test("withPassword replaces the password and leaves the rest", () => {
  expect(withPassword(url, "new")).toBe("postgres://app:new@db.local:5432/main?sslmode=disable");
});

test("withPassword returns a bad URL as is", () => {
  expect(withPassword("not a url", "x")).toBe("not a url");
});

test("any password reads back from the URL", async () => {
  await fc.assert(
    fc.property(fc.string({ minLength: 1, maxLength: 20 }), (password) => {
      const u = new URL(withPassword(url, password));
      expect(decodeURIComponent(u.password)).toBe(password);
      expect(u.username).toBe("app");
      expect(u.host).toBe("db.local:5432");
    }),
  );
});

test("maskPassword hides the password", () => {
  expect(maskPassword(url, "•••")).toBe("postgres://app:•••@db.local:5432/main?sslmode=disable");
});

test("psqlCommand keeps the argument one shell word", async () => {
  expect(psqlCommand("postgres://a:it's@h/db")).toBe("psql 'postgres://a:it%27s@h/db'");
  await fc.assert(
    fc.property(fc.string({ maxLength: 20 }), (s) => {
      expect(psqlCommand(s).slice(6, -1)).not.toContain("'");
    }),
  );
});

test("linkTo opens the owner of a database", () => {
  const link = (kind: string) => ({ kind, id: "0198a2c4-link" }) as PgLink;
  expect(linkTo(link("library"))).toEqual({ path: "/library", query: { i: "0198a2c4-link" } });
  expect(linkTo(link("backup"))).toEqual({ path: "/backups", query: { set: "0198a2c4-link" } });
});

test("pooler form round-trips settings through edits", () => {
  const f = poolerForm();
  expect(poolerBody(f)).toEqual({
    pool_mode: "transaction",
    max_client_conn: 500,
    max_db_connections: 20,
    default_pool_size: 10,
    databases: [],
  });
  f.databases.push({ name: "app", mode: "session" });
  f.databases.push({ name: " app ", mode: "transaction" });
  f.databases.push({ name: "", mode: "session" });
  expect(poolerBody(f).databases).toEqual([{ name: "app", pool_mode: "session" }]);
  f.maxDb = "x";
  expect(poolerBody(f).max_db_connections).toBe(0);
  f.maxDb = "15";
  f.mode = "session";
  const body = poolerBody(f);
  const back = poolerForm(body);
  expect(back.mode).toBe("session");
  expect(back.maxDb).toBe("15");
  expect(poolerBody(back)).toEqual(body);
  f.databases.splice(0, 1);
  expect(poolerBody(f).databases).toEqual([{ name: "app", pool_mode: "transaction" }]);
});

test("pooler totals sum rates and take the worst wait", () => {
  const series = [
    {
      name: "app.tps",
      points: [
        [60, 2, 3],
        [120, 4, 4],
      ],
    },
    {
      name: "shop.tps",
      points: [
        [120, 1, 1],
        [180, 5, 5],
      ],
    },
    { name: "app.wait", points: [[60, 3, 3]] },
    { name: "shop.wait", points: [[60, 7, 7]] },
    { name: "app.qps", points: [[60, 9, 9]] },
  ];
  expect(poolerTotal(series, "tps")).toEqual([
    [60, 2],
    [120, 5],
    [180, 5],
  ]);
  expect(poolerTotal(series, "wait")).toEqual([[60, 7]]);
  expect(poolerTotal(series, "qps")).toEqual([[60, 9]]);
  expect(poolerTotal(undefined, "tps")).toEqual([]);
  expect(poolerTotal([{ name: "app.tpsx", points: [[60, 1, 1]] }], "tps")).toEqual([]);
});
