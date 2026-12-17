import { expect, test } from "vite-plus/test";
import type { Location, Spec } from "@/api/gen";
import { frontReady } from "./FallbackField";

const spec = (locations: Location[], raw?: string): Spec => ({
  domains: ["shop.example.com"],
  locations,
  raw,
});
const fcgi = (path: string, match: Location["match"]): Location => ({
  path,
  match,
  action: "fastcgi",
  upstream: "php",
});

test("front controller needs a route that serves /index.php", () => {
  expect(frontReady(spec([fcgi("\\.php$", "regex")]))).toBe(true);
  expect(frontReady(spec([fcgi("/index.php", "exact")]))).toBe(true);
  expect(frontReady(spec([fcgi("(?<!x", "regex")]))).toBe(true);
  expect(frontReady(spec([fcgi("/legacy/", "prefix")]))).toBe(false);
  expect(frontReady(spec([fcgi("/api.php", "exact")]))).toBe(false);
  expect(frontReady(spec([{ ...fcgi("\\.php$", "regex"), action: "proxy" }]))).toBe(false);
  expect(frontReady(spec([], "location ~ \\.php$ {\n  fastcgi_pass php:9000;\n}"))).toBe(true);
  expect(frontReady(spec([], "# fastcgi_pass php:9000;"))).toBe(false);
  expect(frontReady(spec([]))).toBe(false);
  expect(frontReady({ ...spec([fcgi("\\.php$", "regex")]), custom: "server {}" })).toBe(false);
});
