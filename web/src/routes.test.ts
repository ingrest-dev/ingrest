import { describe, expect, it } from "vite-plus/test";
import { pages, redirectHref, redirects } from "./routes";

const find = (path: string) => redirects.find((r) => r.path === path)!;

describe("redirects", () => {
  it.each([
    ["/container-settings", "", "/settings#runtimes"],
    ["/container-settings", "registries", "/settings#registries"],
    ["/container-settings", "users", "/settings#users"],
    ["/engine", "", "/settings#defaults"],
    ["/engine", "x", "/settings#defaults"],
    ["/registries", "", "/settings#registries"],
  ])("%s #%s goes to %s", (path, hash, to) => {
    expect(redirectHref(find(path), hash)).toBe(to);
  });

  it("never shadows a page", () => {
    const paths = new Set(pages.map((p) => p.path));
    expect(redirects.filter((r) => paths.has(r.path))).toEqual([]);
  });
});
