import { expect, test, vi } from "vite-plus/test";
import type { Certificate } from "@/api/gen";
import { certCovers, certTone } from "./cert";

vi.hoisted(() => {
  vi.stubGlobal("localStorage", { getItem: () => null, setItem() {}, removeItem() {} });
});

const DAY = 86_400_000;
const at = (days: number) => new Date(Date.now() + days * DAY).toISOString();

const cert = (patch: Partial<Certificate> = {}): Certificate =>
  ({
    id: "c",
    name: "c",
    source: "acme",
    status: "valid",
    spec: { domains: ["a.example.com"] },
    not_before: at(-60),
    not_after: at(30),
    renew_at: at(-3),
    created_at: at(-60),
    updated_at: at(-1),
    ...patch,
  }) as Certificate;

test("an overdue planned renewal warns only while renewal is automatic", () => {
  expect(certTone(cert())).toBe("warn");
  expect(certTone(cert({ spec: { domains: ["a.example.com"], manual_renew: true } }))).toBe("ok");
});

test("a manual certificate still warns and fails on expiry", () => {
  const spec = { domains: ["a.example.com"], manual_renew: true };
  expect(certTone(cert({ spec, not_after: at(1) }))).toBe("warn");
  expect(certTone(cert({ spec, not_after: at(-1) }))).toBe("err");
});

test("certCovers matches exact names and one wildcard label", () => {
  const c = cert({ subjects: [], spec: { domains: ["a.example.com", "*.preview.example.com"] } });
  expect(certCovers(c, "a.example.com")).toBe(true);
  expect(certCovers(c, "x.preview.example.com")).toBe(true);
  expect(certCovers(c, "preview.example.com")).toBe(false);
  expect(certCovers(c, "y.x.preview.example.com")).toBe(false);
  expect(certCovers(c, "xpreview.example.com")).toBe(false);
  expect(certCovers(c, ".preview.example.com")).toBe(false);
});

test("zoneCredential picks the longest zone covering every domain", async () => {
  const { zoneCredential } = await import("./cert");
  const cred = (id: string, zones: string[]) => ({
    id,
    name: id,
    provider: "cloudflare",
    values: {},
    secrets_set: [],
    zones,
    created_at: "",
    updated_at: "",
  });
  const list = [
    cred("broad", ["ingrest.com"]),
    cred("narrow", ["app.ingrest.com"]),
    cred("none", []),
  ];
  expect(zoneCredential(list, ["x.app.ingrest.com"])).toBe("narrow");
  expect(zoneCredential(list, ["x.app.ingrest.com", "www.ingrest.com"])).toBe("broad");
  expect(zoneCredential(list, ["*.ingrest.com", "ingrest.com"])).toBe("broad");
  expect(zoneCredential(list, ["notingrest.com"])).toBe("");
  expect(zoneCredential(list, ["www.ingrest.com", "example.org"])).toBe("");
  expect(zoneCredential(list, [])).toBe("");
});
