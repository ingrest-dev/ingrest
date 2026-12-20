import * as fc from "fast-check";
import { expect, test } from "vite-plus/test";
import type { Site, Spec } from "@/api/gen";
import { hasRawRoot } from "@/components/sites/routes";
import {
  addUpstream,
  countChanges,
  draftOf,
  normalize,
  retype,
  sectionFieldsFor,
  sectionOf,
  type SiteDraft,
} from "./editor";

const proxySpec = (): Spec => ({
  domains: ["a.example.com"],
  upstreams: [{ name: "web", servers: [{ address: "10.0.0.1:80" }] }],
  proxy: { upstream: "web", read_timeout: 30 },
  compression: true,
});

const types: SiteDraft["type"][] = ["proxy", "static", "redirect", "stream"];
const typeKeys = types as (keyof Spec)[];

const json = fc.letrec<{ value: unknown }>((tie) => ({
  value: fc.oneof(
    { depthSize: "small", withCrossShrink: true },
    fc.constantFrom<unknown>("", "a", 0, 1, true, false, null),
    fc.array(tie("value"), { maxLength: 3 }),
    fc.dictionary(fc.constantFrom("a", "b", "c"), tie("value"), { maxKeys: 3 }),
  ),
})).value;

test("sectionOf matches whole field paths", () => {
  expect(sectionOf("spec.compression_algorithms")).toBe("performance");
  expect(sectionOf("spec.compression")).toBe("performance");
  expect(sectionOf("spec.compression_settings.gzip_level")).toBe("performance");
  expect(sectionOf("spec.locations[2].path")).toBe("routes");
  expect(sectionOf("spec.raw")).toBe("routes");
  expect(sectionOf("spec.custom")).toBe("config");
  expect(sectionOf("spec.tls.certificate")).toBe("tls");
  expect(sectionOf("spec.unknown")).toBeUndefined();
  expect(sectionOf("spec.domainsx")).toBeUndefined();
});

test("addUpstream never reuses a name", () => {
  const spec: Spec = {};
  const names = Array.from({ length: 5 }, () => addUpstream(spec));
  expect(new Set(names).size).toBe(5);
  expect(names[0]).toBe("app");
  expect(spec.upstreams).toHaveLength(5);
});

test("addUpstream skips a taken generated name", () => {
  const spec: Spec = { upstreams: [{ name: "app" }, { name: "app3" }] };
  expect(addUpstream(spec)).toBe("app4");
});

test("draftOf is a deep copy of the editable part", () => {
  const site = { id: "s", name: "x", type: "proxy", enabled: true, spec: proxySpec() };
  const draft = draftOf(site as unknown as Site);
  expect(Object.keys(draft).sort()).toEqual(["enabled", "spec", "type"]);
  draft.spec.domains!.push("b.example.com");
  expect(site.spec.domains).toHaveLength(1);
});

test("normalize drops empty values but keeps zero and true", () => {
  const out = normalize({
    type: "proxy",
    enabled: false,
    spec: {
      root: "",
      domains: [],
      compression: false,
      proxy: { upstream: "" },
      max_body_size: 0,
      real_ip: { header: "" },
    } as unknown as Spec,
  });
  expect(out).toEqual({ type: "proxy", enabled: false, spec: { max_body_size: 0 } });
});

test("normalize of an empty form equals an untouched spec", () => {
  const empty = { type: "proxy", enabled: true, spec: { root: "", domains: [] } } as SiteDraft;
  expect(countChanges(normalize(empty), normalize({ ...empty, spec: {} }))).toBe(0);
});

test("normalize is idempotent", async () => {
  await fc.assert(
    fc.property(json, (spec) => {
      const draft = { type: "proxy", enabled: true, spec: { x: spec } } as unknown as SiteDraft;
      const once = normalize(draft);
      expect(normalize(once)).toEqual(once);
    }),
  );
});

test("countChanges counts leaves, not containers", () => {
  expect(countChanges({ a: 1, b: { c: 2, d: 3 } }, { a: 1, b: { c: 9, d: 8 } })).toBe(2);
  expect(countChanges([1, 2, 3], [1, 9])).toBe(2);
  expect(countChanges({ a: 1 }, { a: 1, b: 2 })).toBe(1);
  expect(countChanges([1], { 0: 1 })).toBe(1);
  expect(countChanges(null, {})).toBe(1);
});

test("countChanges ignores key order", () => {
  expect(countChanges({ a: 1, b: 2 }, { b: 2, a: 1 })).toBe(0);
});

test("countChanges is zero on equal values and symmetric", async () => {
  await fc.assert(
    fc.property(json, json, (a, b) => {
      expect(countChanges(a, structuredClone(a))).toBe(0);
      expect(countChanges(a, b)).toBe(countChanges(b, a));
    }),
  );
});

test("retype to static reports nothing for an empty proxy block", () => {
  const { spec, dropped } = retype({ proxy: { upstream: "app" } }, "static");
  expect(spec).toEqual({ static: {} });
  expect(dropped).toEqual([]);
});

test("retype names the sections it loses", () => {
  const { spec, dropped } = retype(
    { ...proxySpec(), logs: { access: true }, tls: { certificate: "c" } } as Spec,
    "stream",
  );
  expect(dropped.sort()).toEqual(["logs", "performance", "routes", "tls"]);
  expect(spec.tls).toBeUndefined();
  expect(spec.compression).toBeUndefined();
  expect(spec.domains).toEqual(["a.example.com"]);
});

test("retype to redirect drops the web server read folders", () => {
  const start = { ...proxySpec(), read: ["uploads"], read_all: true } as Spec;
  const { spec, dropped } = retype(start, "redirect");
  expect(spec.read).toBeUndefined();
  expect(spec.read_all).toBeUndefined();
  expect(dropped).toContain("files");
  const back = retype(retype(start, "static").spec, "proxy").spec;
  expect(back.read).toEqual(["uploads"]);
  expect(back.read_all).toBe(true);
});

test("retype to stream strips HTTP-only upstream options", () => {
  const { spec } = retype(
    {
      upstreams: [
        {
          name: "u",
          sticky: true,
          keepalive: 8,
          keepalive_off: true,
          balance: "ip_hash",
          health: { path: "/up", host: "h", interval: 5 },
        },
      ],
    } as unknown as Spec,
    "stream",
  );
  expect(spec.upstreams![0]).toEqual({
    name: "u",
    sticky: undefined,
    keepalive: undefined,
    keepalive_off: undefined,
    balance: undefined,
    health: { path: undefined, host: undefined, interval: 5 },
  });
});

test("retype to stream with a domain becomes a passthrough on 443", () => {
  const { spec } = retype(proxySpec(), "stream");
  expect(spec.stream).toEqual({
    upstream: "web",
    passthrough: true,
    port: 443,
    protocol: "tcp",
  });
  expect(retype({}, "stream").spec.stream).toMatchObject({
    upstream: "app",
    passthrough: false,
    port: undefined,
  });
});

test("retype does not mutate its input", () => {
  const spec = proxySpec();
  retype(spec, "redirect");
  expect(spec).toEqual(proxySpec());
});

test("any sequence of type changes leaves one type block and a valid upstream", async () => {
  await fc.assert(
    fc.property(fc.array(fc.constantFrom(...types), { minLength: 1, maxLength: 8 }), (path) => {
      let spec = proxySpec();
      for (const to of path) {
        spec = retype(spec, to).spec;
        expect(typeKeys.filter((k) => spec[k] !== undefined)).toEqual([to]);
        const target = spec.proxy?.upstream ?? spec.stream?.upstream;
        if (target) expect(spec.upstreams?.map((u) => u.name)).toContain(target);
        expect(retype(spec, to).spec).toEqual(spec);
      }
    }),
  );
});

test("request headers belong to the headers section", () => {
  expect(sectionOf("spec.request_headers[1].name")).toBe("headers");
  expect(sectionOf("spec.headers[0].value")).toBe("headers");
});

test("hasRawRoot sees a raw root with or without ^~", () => {
  expect(hasRawRoot("location / {\n    return 200;\n}")).toBe(true);
  expect(hasRawRoot("location ^~ / {\n    return 200;\n}")).toBe(true);
  expect(hasRawRoot("location /api/ {\n}")).toBe(false);
});

test("sections follow the site type for shared fields", () => {
  expect(sectionOf("spec.proxy.upstream")).toBe("routes");
  expect(sectionOf("spec.upstreams[0].servers[0].address")).toBe("routes");
  expect(sectionOf("spec.upstreams[0].servers[0].address", "stream")).toBe("backend");
  expect(sectionOf("spec.stream.port", "stream")).toBe("backend");
  expect(sectionOf("name")).toBe("overview");
  expect(sectionFieldsFor("routes", "stream")).toEqual([]);
  expect(sectionFieldsFor("backend", "stream")).toContain("spec.upstreams");
});
