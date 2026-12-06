import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { forgetNodes } from "@/api/compat";
import { NODE_HEADER, setCurrentNode, LOCAL_NODE } from "@/composables/node";
import NodeCompatAlert from "@/components/nodes/NodeCompatAlert";
import SettingsPanel from "@/components/settings/SettingsPanel";
import SettingsPublic from "@/components/settings/SettingsPublic";
import SshServer from "@/components/ssh/SshServer";
import { render } from "../../test/render";

type Json = Record<string, unknown>;

function respond(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": status >= 400 ? "application/problem+json" : "application/json" },
  });
}

const oldHost = [
  { name: "eth0", up: true, addrs: ["192.0.2.10", "2001:db8::10"] },
  { name: "tailscale0", kind: "tailscale", up: true, addrs: ["100.64.0.2"] },
];
const newHost = [
  {
    name: "eth0",
    kind: "physical",
    up: true,
    addresses: [
      { address: "192.0.2.10", family: "ipv4" },
      { address: "2001:db8::10", family: "ipv6" },
    ],
  },
  {
    name: "tailscale0",
    kind: "tailscale",
    up: true,
    addresses: [{ address: "100.64.0.2", family: "ipv4" }],
  },
];

let state: Record<string, { family: string; ssh: string }>;
let refused: string[];
let withPublic = false;
let bodies: { node: string; path: string; body: Json }[];

function access(node: string) {
  const old = node === "old";
  const pub = withPublic
    ? {
        public: {
          enabled: true,
          port: 35960,
          family: state[node]!.family,
          web_server: false,
          path: "/PublicPath_123",
        },
        public_url: "https://192.0.2.10:35960",
      }
    : {};
  return {
    ...pub,
    domain: "",
    certificate: "",
    port: 22797,
    entry_path: "/OldEntryPath123",
    restricted: false,
    client_ip: "203.0.113.7",
    urls: [],
    restart: false,
    listen: { family: state[node]!.family, interfaces: [] },
    host_interfaces: old ? oldHost : newHost,
  };
}

function ssh(node: string) {
  const settings = {
    port: 22,
    listen_addresses: [],
    address_family: state[node]!.ssh,
    password_auth: true,
    permit_root_login: "prohibit-password",
  };
  if (node === "old")
    return {
      available: true,
      managed: true,
      settings,
      ports: [22],
      addresses: oldHost.flatMap((i) =>
        i.addrs.map((a) => ({ address: a, interface: i.name, gone: false })),
      ),
    };
  return { available: true, managed: true, settings, ports: [22], interfaces: newHost };
}

function oldRefusal(path: string, body: Json) {
  if (path === "/panel/access") {
    const listen = body.listen as Json | undefined;
    if (listen && !["both", "ipv4", "ipv6"].includes(listen.family as string))
      return "listen.family";
    if (body.public && "interfaces" in (body.public as Json)) return "public.interfaces";
  }
  if (path === "/ssh" && !["any", "inet", "inet6"].includes(body.address_family as string))
    return "address_family";
  return "";
}

beforeEach(() => {
  forgetNodes();
  state = {
    [LOCAL_NODE]: { family: "any", ssh: "any" },
    old: { family: "both", ssh: "inet" },
    new: { family: "any", ssh: "ipv4" },
    future: { family: "any", ssh: "any" },
  };
  refused = [];
  bodies = [];
  withPublic = false;
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    const node = input.headers.get(NODE_HEADER) ?? LOCAL_NODE;
    if (path === "/nodes")
      return respond({
        items: [
          { id: LOCAL_NODE, name: "local", remote: false, online: true },
          {
            id: "old",
            name: "old",
            remote: true,
            online: true,
            version: "0.2.0",
            compat: "behind",
            api_level: 0,
          },
          {
            id: "new",
            name: "new",
            remote: true,
            online: true,
            version: "0.3.0",
            compat: "current",
            api_level: 1,
          },
          {
            id: "future",
            name: "future",
            remote: true,
            online: true,
            version: "0.4.0",
            compat: "ahead",
            api_level: 2,
          },
        ],
      });
    if (path === "/nodes/local") return respond({ id: LOCAL_NODE, name: "local", host: {} });
    if (path === "/system/interfaces")
      return node === "old" ? respond({ status: 404 }, 404) : respond({ items: newHost });
    if (input.method === "PUT" && (path === "/panel/access" || path === "/ssh")) {
      const body = (await input.json()) as Json;
      bodies.push({ node, path, body });
      const bad = node === "old" ? oldRefusal(path, body) : "";
      if (bad) {
        refused.push(bad);
        return respond({ status: 422, detail: `validation failed: ${bad}` }, 422);
      }
      if (path === "/panel/access") state[node]!.family = (body.listen as Json).family as string;
      else state[node]!.ssh = body.address_family as string;
      return respond(path === "/ssh" ? ssh(node) : access(node));
    }
    if (path === "/panel/access") return respond(access(node));
    if (path === "/ssh") return respond(ssh(node));
    if (path === "/firewall")
      return respond({ config: { enabled: false, rules: [] }, essentials: [] });
    return respond({ items: [] });
  });
});
afterEach(() => {
  vi.unstubAllGlobals();
  setCurrentNode(LOCAL_NODE);
});

const tab = (name: string) => page.getByRole("tab", { name, exact: true });
const selected = () =>
  [...document.querySelectorAll("[role=tab][aria-selected=true]")].map((t) => t.textContent);

describe("a node one API level behind", () => {
  for (const [node, wire] of [
    ["old", { any: "both", ipv4: "ipv4", sshAny: "any", sshV6: "inet6" }],
    ["new", { any: "any", ipv4: "ipv4", sshAny: "any", sshV6: "ipv6" }],
  ] as const) {
    it(`panel listen on the ${node} node reads and saves in its own names`, async () => {
      setCurrentNode(node);
      await using screen = await render(<SettingsPanel />);
      const save = () =>
        [...screen.container.querySelectorAll<HTMLButtonElement>("button[type=submit]")].find(
          (b) => b.getAttribute("form") === "settings-panel",
        )!;
      await vi.waitFor(() => expect(selected()).toContain("IPv4 + IPv6"));
      screen.container.querySelector<HTMLButtonElement>("[data-slot=listen-all] button")?.click();
      await vi.waitFor(() =>
        expect(screen.container.textContent).toContain("192.0.2.10, 2001:db8::10"),
      );
      const steps: [string, string, string, string][] = [
        ["IPv4 only", "IPv4", wire.ipv4, "IPv4"],
        ["both again", "IPv4 + IPv6", wire.any, "IPv4 + IPv6"],
      ];
      for (const [name, pick, sent, shown] of steps) {
        const before = bodies.length;
        await tab(pick).click();
        await vi.waitFor(() => expect(save().disabled, name).toBe(false));
        save().click();
        await vi.waitFor(() => expect(bodies.length, name).toBe(before + 1));
        expect((bodies.at(-1)!.body.listen as Json).family, name).toBe(sent);
        expect(bodies.at(-1)!.node, name).toBe(node);
        await vi.waitFor(() => expect(save().disabled, name).toBe(true));
        expect(selected(), name).toContain(shown);
        expect(refused, name).toEqual([]);
      }
    });

    it(`ssh listen on the ${node} node reads and saves in its own names`, async () => {
      setCurrentNode(node);
      await using screen = await render(<SshServer />);
      await vi.waitFor(() => expect(selected()).toContain("IPv4"));
      await screen.getByRole("button", { name: "Change" }).click();
      await vi.waitFor(() => expect(screen.container.textContent).toContain("100.64.0.2"));
      const steps: [string, string, string, string][] = [
        ["IPv6 only", "IPv6", wire.sshV6, "IPv6"],
        ["both", "IPv4 + IPv6", wire.sshAny, "IPv4 + IPv6"],
      ];
      for (const [name, pick, sent, shown] of steps) {
        const before = bodies.length;
        await tab(pick).click();
        await screen.getByRole("button", { name: "Save" }).click();
        await vi.waitFor(() => expect(bodies.length, name).toBe(before + 1));
        expect(bodies.at(-1)!.body.address_family, name).toBe(sent);
        await vi.waitFor(() => expect(selected(), name).toContain(shown));
        expect(refused, name).toEqual([]);
      }
    });
  }
});

describe("the node's API level in the pages", () => {
  it("the notice and the public interfaces follow the node", async () => {
    const steps: [string, string | null, boolean][] = [
      [LOCAL_NODE, null, true],
      ["old", "older Ingrest (0.2.0)", false],
      ["new", null, true],
      ["future", "newer Ingrest (0.4.0) than the controller", true],
      ["old", "older Ingrest (0.2.0)", false],
    ];
    withPublic = true;
    for (const [node, notice, picker] of steps) {
      setCurrentNode(node);
      await using screen = await render(
        <>
          <NodeCompatAlert />
          <SettingsPublic />
        </>,
      );
      const root = screen.container;
      await vi.waitFor(() =>
        expect(root.querySelector<HTMLInputElement>("#pub-path")?.value, node).toBe(
          "/PublicPath_123",
        ),
      );
      await vi.waitFor(() =>
        expect(root.querySelector("[data-slot=node-compat]")?.textContent ?? null, node).toEqual(
          notice ? expect.stringContaining(notice) : null,
        ),
      );
      expect(!!root.querySelector("[data-slot=listen-picker]"), `${node}: picker`).toBe(picker);
      expect(root.textContent?.includes("needs a newer Ingrest"), `${node}: hint`).toBe(!picker);
      expect(selected(), `${node}: family`).toContain("IPv4 + IPv6");
    }
  });
});
