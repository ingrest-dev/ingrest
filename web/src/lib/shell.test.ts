import { execFileSync } from "node:child_process";
import { describe, expect, it } from "vite-plus/test";
import { shellQuote } from "./shell";

const hostile = [
  "plain",
  "",
  "it's",
  "'; touch /tmp/x; '",
  "$(id) `id` ${HOME} $HOME",
  "a\nb\tc",
  "\\'\\",
  "''''",
  "-n",
  "*",
];

describe("shellQuote", () => {
  it("gives sh back every value as one word", () => {
    for (const v of hostile) {
      const out = execFileSync("sh", ["-c", `printf '%s\\0' ${shellQuote(v)}`]).toString();
      expect(out).toBe(`${v}\0`);
    }
  });
});
