import { expect, it } from "vite-plus/test";
import { toFamily } from "./family";

it("old and unknown family names read as the current ones", () => {
  const cases: [string | undefined, string][] = [
    ["any", "any"],
    ["ipv4", "ipv4"],
    ["ipv6", "ipv6"],
    ["both", "any"],
    ["inet", "ipv4"],
    ["inet6", "ipv6"],
    [undefined, "any"],
    ["", "any"],
    ["ipx", "any"],
  ];
  for (const [input, want] of cases) expect(toFamily(input), String(input)).toBe(want);
});
