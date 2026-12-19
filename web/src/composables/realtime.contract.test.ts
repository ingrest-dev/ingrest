import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { expect, it, vi } from "vite-plus/test";

vi.hoisted(() => {
  vi.stubGlobal("localStorage", { getItem: () => null, setItem: () => {}, removeItem: () => {} });
});

const { jobKeys, tagKeys } = await import("./realtime");

const noRefresh = new Set(["Auth", "Jobs"]);

it("refreshes data for every change tag", () => {
  const doc = JSON.parse(readFileSync("../docs/openapi.json", "utf8")) as {
    paths: Record<string, Record<string, { tags?: string[] }>>;
  };
  const tags = new Set<string>();
  for (const ops of Object.values(doc.paths)) {
    for (const [method, op] of Object.entries(ops)) {
      if (["post", "put", "patch", "delete"].includes(method)) op.tags?.forEach((t) => tags.add(t));
    }
  }
  const app = readFileSync("../internal/app/app.go", "utf8");
  for (const m of app.matchAll(/api\.Change\{[^}]*Tag: "([^"]+)"/g)) tags.add(m[1]!);

  const missing = [...tags].filter((t) => !tagKeys[t] && !noRefresh.has(t)).sort();
  expect(missing).toEqual([]);
});

it("refreshes data when any job finishes", () => {
  const files = readdirSync("../internal", { recursive: true, encoding: "utf8" }).filter(
    (f) => f.endsWith(".go") && !f.endsWith("_test.go"),
  );
  const kinds = new Set<string>();
  for (const f of files) {
    const src = readFileSync(join("../internal", f), "utf8");
    for (const m of src.matchAll(/\bJob\w*\s*(?:string\s*)?=\s*"([a-z0-9]+)\.[a-z0-9.-]+"/g))
      kinds.add(m[1]!);
  }
  expect(kinds.size).toBeGreaterThan(10);
  expect([...kinds].filter((k) => !jobKeys[k]).sort()).toEqual([]);
});

const notLive = new Set([
  "audit",
  "stack-files",
  "jobs",
  "backup-contents",
  "backup-providers",
  "backup-restore-plan",
  "container-events",
  "firewall-counters",
  "metrics",
  "migrate-inventory",
  "oauth-request",
  "pg-activity",
  "pg-connection",
  "pg-major-check",
  "pg-pooler-stats",
  "shield-events",
  "shield-top",
  "site-logs",
  "site-logs-tail",
  "site-traffic",
  "terminal-shells",
  "token-scopes",
  "upstream-containers",
]);

it("refreshes every query when its area changes", () => {
  const doc = JSON.parse(readFileSync("../docs/openapi.json", "utf8")) as {
    paths: Record<string, Record<string, { operationId?: string; tags?: string[] }>>;
  };
  const tagOf = new Map<string, string>();
  for (const ops of Object.values(doc.paths))
    for (const op of Object.values(ops))
      if (op.operationId) tagOf.set(op.operationId, op.tags?.[0] ?? "");

  const files = readdirSync("src", { recursive: true, encoding: "utf8" }).filter(
    (f) => /\.tsx?$/.test(f) && !f.startsWith("api/") && !/\.test\.tsx?$/.test(f),
  );
  const missing = new Set<string>();
  let seen = 0;
  for (const f of files) {
    const src = readFileSync(join("src", f), "utf8");
    for (const m of src.matchAll(/queryKey:\s*\[\s*"([a-z0-9-]+)"/g)) {
      const call = /await (\w+)\(/.exec(src.slice(m.index, m.index + 600));
      const tag = call && tagOf.get(call[1]!);
      if (!tag || notLive.has(m[1]!)) continue;
      seen++;
      if (!tagKeys[tag]?.some((k) => k[0] === m[1])) missing.add(`${tag}: ${m[1]} (${f})`);
    }
  }
  expect(seen).toBeGreaterThan(100);
  expect([...missing].sort()).toEqual([]);
});

it("keeps OAuth changes off the API token list", () => {
  expect(tagKeys.MCP).not.toContainEqual(["tokens"]);
  expect(tagKeys.Tokens).toContainEqual(["tokens"]);
});
