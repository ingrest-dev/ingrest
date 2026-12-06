import { expect, it } from "vite-plus/test";
import type { PanelAccessView } from "@/api/gen";
import { publicOrigin } from "./publicOrigin";

const where = { origin: "https://panel.test:24817", hostname: "panel.test" };
const pub = (p: Partial<NonNullable<PanelAccessView["public"]>>) => ({
  enabled: true,
  port: 41234,
  ...p,
});

it("public origin follows the public address after each change", () => {
  const steps: [string, Pick<PanelAccessView, "public" | "public_url">, string][] = [
    ["off", { public: { enabled: false } }, where.origin],
    ["on without a URL", { public: pub({}) }, "https://panel.test:41234"],
    ["on with a URL", { public: pub({}), public_url: "https://hooks.test/" }, "https://hooks.test"],
    [
      "interfaces with an address",
      { public: pub({ interfaces: ["wg0"] }), public_url: "https://10.8.0.1:41234" },
      "https://10.8.0.1:41234",
    ],
    [
      "interfaces without an address stay on the main port",
      { public: pub({ interfaces: ["wg0"] }) },
      where.origin,
    ],
    ["interfaces cleared", { public: pub({ interfaces: [] }) }, "https://panel.test:41234"],
  ];
  for (const [name, access, want] of steps) expect(publicOrigin(access, where), name).toBe(want);
});
