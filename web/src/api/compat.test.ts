import { expect, it } from "vite-plus/test";
import { newResponse, oldRequest } from "./compat";

it("requests to an older node use its names and drop fields it does not know", () => {
  const cases: [string, string, string, unknown, string, unknown][] = [
    ["host interfaces", "GET", "/system/interfaces", undefined, "/panel/access", undefined],
    [
      "panel families",
      "PUT",
      "/panel/access",
      {
        port: 1,
        listen: { family: "any", interfaces: [] },
        public: { enabled: true, family: "any", interfaces: [] },
      },
      "/panel/access",
      {
        port: 1,
        listen: { family: "both", interfaces: [] },
        public: { enabled: true, family: "both" },
      },
    ],
    [
      "chosen public interfaces still go: the node refuses them",
      "PUT",
      "/panel/access",
      { port: 1, public: { enabled: true, family: "ipv6", interfaces: ["wg0"] } },
      "/panel/access",
      { port: 1, public: { enabled: true, family: "ipv6", interfaces: ["wg0"] } },
    ],
    ["ssh v4", "PUT", "/ssh", { address_family: "ipv4" }, "/ssh", { address_family: "inet" }],
    ["ssh any", "PUT", "/ssh", { address_family: "any" }, "/ssh", { address_family: "any" }],
    [
      "scanner on",
      "PUT",
      "/vulns/sources",
      { trivy: true, disabled: false },
      "/vulns/sources",
      { trivy: true },
    ],
    [
      "scanner off",
      "PUT",
      "/vulns/sources",
      { disabled: true },
      "/vulns/sources",
      { disabled: true },
    ],
  ];
  for (const [name, method, path, body, wantPath, wantBody] of cases) {
    const before = JSON.stringify(body);
    const out = oldRequest(method, path, body);
    expect(out, name).toEqual({ path: wantPath, body: wantBody });
    expect(JSON.stringify(body), `${name}: input untouched`).toBe(before);
  }
});

it("answers of an older node read as the current shapes", () => {
  const old = [
    { name: "eth0", up: true, addrs: ["192.0.2.10", "2001:db8::10"] },
    { name: "wg0", kind: "wireguard", up: false, addrs: [] },
    { name: "lo", up: true, addrs: ["127.0.0.1"] },
  ];
  const host = [
    {
      name: "eth0",
      up: true,
      kind: "physical",
      addresses: [
        { address: "192.0.2.10", family: "ipv4" },
        { address: "2001:db8::10", family: "ipv6" },
      ],
    },
    { name: "wg0", up: false, kind: "wireguard", addresses: [] },
    {
      name: "lo",
      up: true,
      kind: "loopback",
      addresses: [{ address: "127.0.0.1", family: "ipv4" }],
    },
  ];
  expect(newResponse("/system/interfaces", { host_interfaces: old })).toEqual({ items: host });
  expect(
    newResponse("/panel/access/confirm", {
      host_interfaces: old,
      listen: { family: "both" },
      public: { family: "both" },
      pending: { listen: { family: "both" } },
    }),
  ).toEqual({
    host_interfaces: host,
    listen: { family: "any" },
    public: { family: "any" },
    pending: { listen: { family: "any" } },
  });
  expect(
    newResponse("/ssh/revert", {
      settings: { address_family: "inet6" },
      pending: { address_family: "inet", previous_family: "any" },
      addresses: [
        { address: "192.0.2.10", interface: "eth0" },
        { address: "100.64.0.2", interface: "tailscale0" },
        { address: "2001:db8::10", interface: "eth0" },
        { address: "198.51.100.3", interface: "", gone: true },
      ],
    }),
  ).toEqual({
    settings: { address_family: "ipv6" },
    pending: { address_family: "ipv4", previous_family: "any" },
    interfaces: [
      {
        name: "eth0",
        up: true,
        kind: "physical",
        addresses: [
          { address: "192.0.2.10", family: "ipv4" },
          { address: "2001:db8::10", family: "ipv6" },
        ],
      },
      {
        name: "tailscale0",
        up: true,
        kind: "tailscale",
        addresses: [{ address: "100.64.0.2", family: "ipv4" }],
      },
    ],
  });
  expect(
    newResponse("/mesh", {
      interfaces: [
        { name: "wt0", kind: "netbird", up: true, addresses: ["100.90.0.1", "fd00::1"] },
      ],
    }),
  ).toEqual({
    interfaces: [
      {
        name: "wt0",
        kind: "netbird",
        up: true,
        addresses: [
          { address: "100.90.0.1", family: "ipv4" },
          { address: "fd00::1", family: "ipv6" },
        ],
      },
    ],
  });
});
