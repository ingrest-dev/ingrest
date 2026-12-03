import { expect, it } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { render } from "../../../test/render";
import type { Exposure } from "@/api/gen";
import FwExposure from "./FwExposure";

const items: Exposure[] = [
  {
    protocol: "tcp",
    port: 443,
    addresses: ["::"],
    listeners: [{ address: "::", families: ["ipv4", "ipv6"], interfaces: [] }],
    process: "nginx",
    status: "public",
    via: "policy",
    families: [
      { family: "ipv4", status: "public", via: "policy" },
      { family: "ipv6", status: "public", via: "policy" },
    ],
  },
  {
    protocol: "tcp",
    port: 2222,
    addresses: ["2001:db8::5", "203.0.113.5"],
    listeners: [
      { address: "2001:db8::5", families: ["ipv6"], interfaces: ["eth0"] },
      { address: "203.0.113.5", families: ["ipv4"], interfaces: ["eth0"] },
    ],
    process: "sshd",
    status: "public",
    via: "essential",
    families: [
      { family: "ipv4", status: "public", via: "essential" },
      { family: "ipv6", status: "public", via: "essential" },
    ],
  },
  {
    protocol: "udp",
    port: 53,
    addresses: ["10.0.0.9"],
    listeners: [
      { address: "10.0.0.9", families: ["ipv4"], interfaces: ["wg0", "wg1"] },
      { address: "192.0.2.77", families: ["ipv4"], interfaces: [] },
      { address: "0.0.0.0", families: ["ipv4"], interfaces: ["wg0"] },
    ],
    process: "ingrest-dns",
    status: "public",
    via: "policy",
    families: [{ family: "ipv4", status: "public", via: "policy" }],
  },
];

it("shows where every port listens, also when one status covers both families", async () => {
  await page.viewport(1440, 900);
  await using screen = await render(<FwExposure items={items} loading={false} rules={[]} />);
  await expect.element(screen.getByText("sshd")).toBeVisible();
  const lines = [...screen.container.querySelectorAll("[data-slot=listen]")].map(
    (el) => el.textContent,
  );
  expect(lines).toEqual([
    ":: · IPv4 + IPv6 · all interfaces",
    "2001:db8::5 · IPv6 · eth0",
    "203.0.113.5 · IPv4 · eth0",
    "10.0.0.9 · IPv4 · wg0, wg1",
    "192.0.2.77 · IPv4",
    "0.0.0.0 · IPv4 · wg0",
  ]);
});
