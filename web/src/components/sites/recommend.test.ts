import { produce } from "immer";
import { expect, test } from "vite-plus/test";
import type { ShieldRuleItem, SiteRecommendation } from "@/api/gen";
import { normalize, sectionFields, type SiteDraft } from "./editor";
import { applyFix, fixApplied, fixSection, presetScope } from "./recommend";

type EditFix = keyof typeof fixSection;
const fixes = Object.keys(fixSection) as EditFix[];

const base = (): SiteDraft => ({
  type: "proxy",
  enabled: true,
  spec: {
    domains: ["a.example.com"],
    upstreams: [{ name: "web", servers: [{ address: "10.0.0.1:80" }] }],
    proxy: { upstream: "web" },
    tls: { certificate: "0190a000-0000-7000-8000-000000000001", hsts: true },
    browser_cache: { html: "no-cache", media: "7d" },
  },
});

function changedTop(a: SiteDraft, b: SiteDraft): string[] {
  const keys = new Set([...Object.keys(a.spec), ...Object.keys(b.spec)]);
  return [...keys]
    .filter(
      (k) =>
        JSON.stringify(a.spec[k as keyof SiteDraft["spec"]]) !==
        JSON.stringify(b.spec[k as keyof SiteDraft["spec"]]),
    )
    .map((k) => `spec.${k}`);
}

test("every fix lands in its own section and is idempotent", () => {
  for (const fix of fixes) {
    const before = base();
    const once = produce(before, (d) => applyFix(d, fix));
    const twice = produce(once, (d) => applyFix(d, fix));
    expect(fixApplied(before, fix), fix).toBe(false);
    expect(fixApplied(once, fix), fix).toBe(true);
    expect(twice, fix).toEqual(once);
    const changed = changedTop(before, once);
    expect(changed.length, fix).toBe(1);
    expect(sectionFields[fixSection[fix]], fix).toContain(changed[0]);
  }
});

test("applying fixes one after another keeps earlier edits", () => {
  const orders = [
    fixes,
    [...fixes].reverse(),
    ["http3", "compression", "proxy_cache", "browser_immutable"] as EditFix[],
  ];
  for (const order of orders) {
    let d = base();
    const done: EditFix[] = [];
    for (const fix of order) {
      d = produce(d, (x) => applyFix(x, fix));
      done.push(fix);
      for (const f of fixes)
        expect(fixApplied(d, f), `${order.join(",")} after ${fix}: ${f}`).toBe(done.includes(f));
      expect(d.spec.browser_cache?.html).toBe("no-cache");
      expect(d.spec.browser_cache?.media).toBe("7d");
      expect(d.spec.tls?.hsts).toBe(true);
      expect(normalize(d).spec.domains).toEqual(["a.example.com"]);
    }
  }
});

test("browser cache keeps a set asset term", () => {
  const d = produce(base(), (x) => {
    x.spec.browser_cache = { assets: "30d" };
    applyFix(x, "browser_immutable");
  });
  expect(d.spec.browser_cache).toEqual({ assets: "30d", immutable: true });
  const empty = produce(base(), (x) => {
    delete x.spec.browser_cache;
    applyFix(x, "browser_immutable");
  });
  expect(empty.spec.browser_cache).toEqual({ assets: "1y", immutable: true });
});

test("browser cache replaces a term too short for hashed assets", () => {
  for (const assets of ["no-cache", "1h", "6d", "12h"]) {
    const before = produce(base(), (x) => {
      x.spec.browser_cache = { assets, immutable: true };
    });
    expect(fixApplied(before, "browser_immutable"), assets).toBe(false);
    const d = produce(before, (x) => applyFix(x, "browser_immutable"));
    expect(d.spec.browser_cache, assets).toEqual({ assets: "1y", immutable: true });
    expect(fixApplied(d, "browser_immutable"), assets).toBe(true);
    expect(
      produce(d, (x) => applyFix(x, "browser_immutable")),
      assets,
    ).toEqual(d);
  }
});

test("a long asset term in any unit is kept", () => {
  for (const assets of ["168h", "720h", "10080m", "604800s", "1w", "max"]) {
    const before = produce(base(), (x) => {
      x.spec.browser_cache = { assets, immutable: true };
    });
    expect(fixApplied(before, "browser_immutable"), assets).toBe(true);
    expect(
      produce(before, (x) => applyFix(x, "browser_immutable")),
      assets,
    ).toEqual(before);
  }
  for (const assets of ["167h", "10079m", "604799s"]) {
    const d = produce(base(), (x) => {
      x.spec.browser_cache = { assets, immutable: true };
      applyFix(x, "browser_immutable");
    });
    expect(d.spec.browser_cache, assets).toEqual({ assets: "1y", immutable: true });
  }
});

test("http3 without TLS changes nothing", () => {
  const d = base();
  delete d.spec.tls;
  expect(produce(d, (x) => applyFix(x, "http3"))).toEqual(d);
});

test("a proxy cache already set is kept", () => {
  const d = produce(base(), (x) => {
    x.spec.cache = { ttl: 60 };
    applyFix(x, "proxy_cache");
  });
  expect(d.spec.cache).toEqual({ ttl: 60 });
});

test("preset sites add this site to the current ones", () => {
  const rule = (managed: string, sites?: string[]): ShieldRuleItem =>
    ({
      id: managed,
      name: managed,
      action: "block",
      conditions: [],
      managed,
      sites,
    }) as unknown as ShieldRuleItem;
  const rules = [
    rule("generic/secrets", ["b", "a"]),
    rule("generic/scanners", ["a", "b"]),
    rule("wordpress-probes/paths", ["z"]),
    rule("own"),
  ];
  expect(presetScope(rules, "generic", "c")).toEqual({ sites: ["a", "b", "c"] });
  expect(presetScope(rules, "generic", "a")).toEqual({ sites: ["a", "b"] });
  expect(presetScope(rules, "api", "c")).toEqual({ sites: ["c"] });
  const everywhere = [rule("generic/secrets"), rule("generic/scanners", ["a"])];
  expect(presetScope(everywhere, "generic", "c")).toEqual({ all: true });
  const orphaned = { ...rule("generic/secrets"), orphaned: true } as ShieldRuleItem;
  expect(presetScope([orphaned], "generic", "c")).toEqual({ sites: ["c"] });
  expect(presetScope([orphaned, rule("generic/scanners", ["a"])], "generic", "c")).toEqual({
    sites: ["a", "c"],
  });
  const fix: SiteRecommendation["fix"] = "shield_preset";
  expect(fixApplied(base(), fix)).toBe(false);
});
