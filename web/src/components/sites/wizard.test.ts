import * as fc from "fast-check";
import { expect, test } from "vite-plus/test";
import type { Upstream } from "@/api/gen";
import { blankWizard, wizardDomains, wizardSpec, type WizardForm } from "./wizard";

const form = (patch: Partial<WizardForm> = {}): WizardForm => ({
  ...blankWizard(),
  domain: "a.example.com",
  upstream: { name: "app", servers: [{ address: "10.0.0.1:80" }] },
  ...patch,
});

test("wizardDomains lowercases the main domain and skips blanks", () => {
  expect(wizardDomains({ domain: " A.Example.COM ", aliases: ["b.example.com"] })).toEqual([
    "a.example.com",
    "b.example.com",
  ]);
  expect(wizardDomains({ domain: "  ", aliases: [] })).toEqual([]);
});

test("proxy points at its upstream and drops blank servers", () => {
  const spec = wizardSpec(
    form({
      readTimeout: 30,
      upstream: { name: "web", servers: [{ address: "10.0.0.1:80" }, { address: "  " }] },
    }),
    false,
  );
  expect(spec).toEqual({
    domains: ["a.example.com"],
    upstreams: [{ name: "web", servers: [{ address: "10.0.0.1:80" }] }],
    proxy: { upstream: "web", read_timeout: 30 },
    compression: true,
  });
});

test("static keeps root and options, no upstream", () => {
  expect(wizardSpec(form({ type: "static", root: "public", fallback: "spa" }), false)).toEqual({
    domains: ["a.example.com"],
    static: { spa: true, listing: false },
    root: "public",
    compression: true,
  });
});

test("PHP app gets a PHP-FPM route and the front controller", () => {
  const spec = wizardSpec(
    form({
      type: "static",
      fallback: "php",
      phpAddress: " php:9000 ",
      scriptRoot: "/app/public",
      listing: true,
    }),
    false,
  );
  expect(spec).toEqual({
    domains: ["a.example.com"],
    root: undefined,
    static: { front_controller: true, listing: true },
    upstreams: [{ name: "php", servers: [{ address: "php:9000" }] }],
    locations: [
      {
        path: "\\.php$",
        match: "regex",
        action: "fastcgi",
        upstream: "php",
        script_root: "/app/public",
      },
    ],
    compression: true,
  });
  expect(
    wizardSpec(form({ type: "static", fallback: "php" }), false).locations?.[0]?.script_root,
  ).toBeUndefined();
  expect(wizardSpec(form({ type: "static", fallback: "none" }), false)).not.toHaveProperty(
    "locations",
  );
});

test("redirect sends its target", () => {
  expect(
    wizardSpec(
      form({ type: "redirect", url: "https://b", status: 302, preservePath: false }),
      false,
    ).redirect,
  ).toEqual({ url: "https://b", status: 302, preserve_path: false });
});

test("TLS needs the existing mode, a certificate and the flag", () => {
  const tls = { tlsMode: "existing", certId: "0198a2c4-cert", http3: true, hsts: true } as const;
  expect(wizardSpec(form(tls), true).tls).toEqual({
    certificate: "0198a2c4-cert",
    http3: true,
    hsts: true,
  });
  expect(wizardSpec(form(tls), false).tls).toBeUndefined();
  expect(wizardSpec(form({ ...tls, tlsMode: "auto" }), true).tls).toBeUndefined();
  expect(wizardSpec(form({ ...tls, certId: "" }), true).tls).toBeUndefined();
});

test("a plain stream has no domains, TLS or compression", () => {
  const spec = wizardSpec(
    form({ type: "stream", port: 5432, tlsMode: "existing", certId: "0198a2c4-cert" }),
    true,
  );
  expect(spec.domains).toBeUndefined();
  expect(spec.tls).toBeUndefined();
  expect(spec.compression).toBeUndefined();
  expect(spec.stream).toEqual({
    upstream: "app",
    port: 5432,
    protocol: "tcp",
    passthrough: false,
    proxy_protocol: false,
  });
});

test("passthrough forces TCP on 443 and needs domains", () => {
  const spec = wizardSpec(
    form({ type: "stream", passthrough: true, port: 9000, protocol: "udp" }),
    false,
  );
  expect(spec.domains).toEqual(["a.example.com"]);
  expect(spec.stream).toMatchObject({ port: 443, protocol: "tcp", passthrough: true });
});

const httpOptions: Upstream = {
  name: "u",
  servers: [{ address: "10.0.0.1:80" }],
  sticky: true,
  keepalive: 8,
  keepalive_off: true,
  balance: "ip_hash",
  health: { path: "/up", host: "h", interval: 5 },
} as unknown as Upstream;

test("stream strips HTTP upstream options", () => {
  const up = wizardSpec(form({ type: "stream", port: 1, upstream: httpOptions }), false)
    .upstreams![0]!;
  expect(up).toMatchObject({
    sticky: undefined,
    keepalive: undefined,
    keepalive_off: undefined,
    balance: undefined,
    health: { path: undefined, host: undefined, interval: 5 },
  });
});

test("UDP has no health checks and other balancers stay", () => {
  const up = wizardSpec(
    form({
      type: "stream",
      port: 1,
      protocol: "udp",
      upstream: { ...httpOptions, balance: "least_conn" } as Upstream,
    }),
    false,
  ).upstreams![0]!;
  expect(up.health).toBeUndefined();
  expect(up.balance).toBe("least_conn");
});

test("switching type through the steps leaves only that type's block", async () => {
  const types = ["proxy", "static", "redirect", "stream"] as const;
  await fc.assert(
    fc.property(
      fc.array(fc.constantFrom(...types), { minLength: 1, maxLength: 8 }),
      fc.boolean(),
      (path, withTls) => {
        const state = form({ url: "https://b", port: 7000, root: "public" });
        for (const type of path) {
          state.type = type;
          const spec = wizardSpec(state, withTls);
          expect(types.filter((t) => spec[t] !== undefined)).toEqual([type]);
          const target = spec.proxy?.upstream ?? spec.stream?.upstream;
          if (target) expect(spec.upstreams!.map((u) => u.name)).toContain(target);
          else expect(spec.upstreams).toBeUndefined();
        }
      },
    ),
  );
});
