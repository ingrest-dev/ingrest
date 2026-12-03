import { readFileSync } from "node:fs";

export function routes() {
  const source = readFileSync("src/routes.ts", "utf8");
  const pages = source.slice(
    source.indexOf("export const pages"),
    source.indexOf("export const redirects"),
  );
  const found = [...pages.matchAll(/path: "\/([^"]*)"/g)].map((m) =>
    m[1]!.replace(/\$(\w+)/g, ":$1"),
  );
  return ["", ...new Set(found.filter(Boolean))];
}
