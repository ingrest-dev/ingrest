import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import type { MeshPeer, MeshStatus } from "@/api/gen";
import { render } from "../../test/render";
import MeshPage from "./MeshPage";

function respond(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

const status: MeshStatus = {
  clients: [
    {
      kind: "tailscale",
      name: "ingest-fra",
      state: "Running",
      version: "1.104.5",
    } as MeshStatus["clients"][number],
  ],
  interfaces: [
    {
      name: "tailscale0",
      kind: "tailscale",
      up: true,
      addresses: [
        { address: "100.64.0.12", family: "ipv4" },
        { address: "fd7a:115c:a1e0::c", family: "ipv6" },
      ],
    },
    { name: "wg0", kind: "wireguard", up: false, addresses: [] },
  ],
};

const peers: MeshPeer[] = [
  {
    kind: "tailscale",
    name: "box",
    dns_name: "box.upstream.ts",
    addresses: ["100.64.0.8", "fd7a:115c:a1e0::8"],
    online: true,
    os: "linux",
  },
  {
    kind: "tailscale",
    name: "dev",
    dns_name: "dev.upstream.ts",
    addresses: ["100.64.0.4", "fd7a:115c:a1e0::4"],
    online: true,
    os: "linux",
  },
  {
    kind: "netbird",
    name: "homelab",
    addresses: ["100.90.1.2"],
    online: false,
    last_seen: "2026-11-10T10:00:00Z",
    os: "linux",
  },
];

beforeEach(() => {
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    if (path === "/mesh") return respond(status);
    if (path === "/mesh/peers") return respond({ items: peers });
    return respond({});
  });
});

afterEach(() => vi.unstubAllGlobals());

describe("MeshPage", () => {
  it("lays out peers like the other tables: one line per row, one text size per column", async () => {
    await using screen = await render(<MeshPage />, { path: "/mesh" });
    await vi.waitFor(() => expect(screen.container.querySelectorAll("tbody tr")).toHaveLength(3));
    const rows = [...screen.container.querySelectorAll<HTMLElement>("tbody tr")];
    for (const r of rows) expect(r.getBoundingClientRect().height).toBeLessThanOrEqual(58);
    for (const r of rows) {
      const cells = [...r.querySelectorAll<HTMLElement>("td")];
      const name = cells[0]!.querySelector<HTMLElement>(".font-medium")!;
      expect(getComputedStyle(name).fontSize).toBe("14px");
      expect(cells.at(-1)!.querySelector("[data-slot=badge][data-status]")).not.toBeNull();
      const addrs = [...cells[1]!.querySelectorAll<HTMLElement>("[data-slot=text-button]")];
      expect(addrs.length).toBeGreaterThan(0);
      expect(new Set(addrs.map((a) => Math.round(a.getBoundingClientRect().top))).size).toBe(1);
      for (const c of cells.slice(1, -1))
        expect(getComputedStyle(c.querySelector("[data-slot=text-button]") ?? c).fontSize).toBe(
          "12px",
        );
      expect(r.querySelector("[data-slot=button]")).toBeNull();
    }
  });

  it("keeps client badges inside the page however long their text is", async () => {
    const tailscale = status.clients[0]!;
    const steps: MeshStatus["clients"][] = [
      [tailscale],
      [{ ...tailscale, name: "ingrest-very-long-node-name-in-a-tailnet-with-a-long-suffix" }],
      [
        {
          kind: "tailscale",
          error:
            "tailscaled is not reachable over /var/run/tailscale/tailscaled.sock: connection refused after several retries with backoff",
        },
        {
          kind: "netbird",
          name: "ingrest-netbird-peer-with-a-long-name",
          state: "NeedsLogin",
          version: "0.60.2",
        } as MeshStatus["clients"][number],
      ],
    ];
    for (const width of [400, 1440]) {
      await page.viewport(width, 900);
      for (const clients of steps) {
        const current = { ...status, clients };
        vi.stubGlobal("fetch", async (input: Request) => {
          const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
          if (path === "/mesh") return respond(current);
          if (path === "/mesh/peers") return respond({ items: peers });
          return respond({});
        });
        await using screen = await render(<MeshPage />, { path: "/mesh" });
        await vi.waitFor(() =>
          expect(screen.container.querySelectorAll("header [data-slot=badge]")).toHaveLength(
            clients.length,
          ),
        );
        const section = screen.container.querySelector("section")!.getBoundingClientRect();
        const badges = [
          ...screen.container.querySelectorAll<HTMLElement>("header [data-slot=badge]"),
        ];
        const alerts = [...screen.container.querySelectorAll<HTMLElement>("[data-slot=alert]")];
        const errors = clients.flatMap((c) => (c.error ? [c.error] : []));
        expect({
          width,
          names: clients.map((c) => c.name),
          scroll: document.documentElement.scrollWidth <= innerWidth,
          inside: badges.map((b) => b.getBoundingClientRect().right <= section.right + 1),
          titled: badges.map((b, i) => b.title.includes(clients[i]!.name ?? "")),
          errorInBadge: badges.some((b) => errors.some((e) => b.title.includes(e))),
          errorShown: errors.map((e) =>
            alerts.some(
              (a) => a.innerText.includes(e) && a.getBoundingClientRect().right <= innerWidth,
            ),
          ),
        }).toEqual({
          width,
          names: clients.map((c) => c.name),
          scroll: true,
          inside: clients.map(() => true),
          titled: clients.map(() => true),
          errorInBadge: false,
          errorShown: errors.map(() => true),
        });
      }
    }
    await page.viewport(414, 896);
  });

  it("keeps the gap right of an interface action equal to the gap above it", async () => {
    await using screen = await render(<MeshPage />, { path: "/mesh" });
    await vi.waitFor(() =>
      expect(screen.container.querySelector("a[data-slot=button]")).not.toBeNull(),
    );
    for (const button of screen.container.querySelectorAll<HTMLElement>("a[data-slot=button]")) {
      const row = button.parentElement!.getBoundingClientRect();
      const b = button.getBoundingClientRect();
      expect(Math.abs(row.right - b.right - (row.bottom - b.bottom))).toBeLessThanOrEqual(1);
      expect(row.right - b.right).toBeLessThan(12);
    }
  });
});
