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
  type Access = Pick<PanelAccessView, "public" | "public_url" | "public_listening">;
  const steps: [string, Access, string | null][] = [
    ["off", { public: { enabled: false }, public_listening: false }, where.origin],
    ["on without a URL", { public: pub({}), public_listening: true }, "https://panel.test:41234"],
    [
      "on with a URL",
      { public: pub({}), public_url: "https://hooks.test/", public_listening: true },
      "https://hooks.test",
    ],
    [
      "interfaces with an address",
      {
        public: pub({ interfaces: ["wg0"] }),
        public_url: "https://10.8.0.1:41234",
        public_listening: true,
      },
      "https://10.8.0.1:41234",
    ],
    [
      "interfaces not on the host leave routes on the main port",
      { public: pub({ interfaces: ["wg9"] }), public_listening: false },
      where.origin,
    ],
    [
      "listening on interfaces without an address has no URL",
      { public: pub({ interfaces: ["wg0"] }), public_listening: true },
      null,
    ],
    [
      "interfaces cleared",
      { public: pub({ interfaces: [] }), public_listening: true },
      "https://panel.test:41234",
    ],
  ];
  for (const [name, access, want] of steps) expect(publicOrigin(access, where), name).toBe(want);
});
