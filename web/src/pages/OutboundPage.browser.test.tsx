import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { render } from "../../test/render";
import OutboundPage from "./OutboundPage";

function respond(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

const dns = {
  enabled: false,
  passthrough: false,
  running: false,
  users: {},
  totals: {},
  cache_size: 0,
  upstreams: [],
  stale_daemons: [],
  pending: [],
  settings: { upstreams: [], fallback: [], bootstrap: [], retention_days: 30, routes: [] },
};
const settings = { retention_days: 30, learn_days: 7 };

const seen: string[] = [];

function stub(connections: unknown, prereq: unknown = {}) {
  seen.length = 0;
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
    const path = url.pathname.replace(/^\/api\/v1/, "");
    seen.push(path + url.search);
    if (path === "/outbound") return respond({ dns, connections, prereq });
    if (path === "/outbound/summary")
      return respond({
        workloads: [
          {
            workload: "container:web",
            conns: 7,
            queries: 0,
            nxdomain: 0,
            servfail: 0,
            blocked: 0,
            cached: 0,
          },
        ],
        hours: [],
      });
    if (path === "/outbound/destinations")
      return respond({
        items: [
          {
            id: "0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5c",
            workload: "container:web",
            binary: "/usr/local/bin/php-fpm8.3",
            ip: "1.1.1.1",
            port: 443,
            proto: "tcp",
            conns: 7,
            first_seen: "2026-11-18T09:00:00Z",
            last_seen: "2026-11-18T09:30:00Z",
          },
        ],
      });
    if (path === "/outbound/policies") return respond({ items: [] });
    return respond({});
  });
}

afterEach(() => vi.unstubAllGlobals());

describe("OutboundPage", () => {
  it("sends to Runtime when the agent is off", async () => {
    stub({ enabled: false, agent: "off", events: 0, settings }, { connections: "agent" });
    await using screen = await render(<OutboundPage />, { path: "/outbound" });
    await expect.element(screen.getByText(/Turn on runtime security first/)).toBeVisible();
    await expect
      .element(screen.getByRole("link", { name: "Open Runtime" }))
      .toHaveAttribute("href", expect.stringContaining("/runtime"));
    await expect.element(screen.getByRole("button", { name: "Turn on" })).not.toBeInTheDocument();
  });

  it("shows the process of each destination and no traffic", async () => {
    stub({ enabled: true, agent: "running", events: 12, settings });
    await using screen = await render(<OutboundPage />, { path: "/outbound" });
    const cell = screen.getByRole("cell", { name: "php-fpm8.3" });
    await expect.element(cell).toBeVisible();
    await expect.element(cell).toHaveAttribute("title", "/usr/local/bin/php-fpm8.3");
    expect([...screen.container.querySelectorAll("th")].map((h) => h.textContent)).toEqual([
      "Workload",
      "Destination",
      "Process",
      "Network",
      "Connections",
      "Last seen",
    ]);
    await expect.element(screen.getByText("Traffic")).not.toBeInTheDocument();
    await expect.element(screen.getByText(/agent is not running/)).not.toBeInTheDocument();
  });

  it("warns while tracking is on and the agent is down", async () => {
    stub({ enabled: true, agent: "down", events: 0, settings });
    await using screen = await render(<OutboundPage />, { path: "/outbound" });
    await expect.element(screen.getByText(/agent is not running/)).toBeVisible();
    await expect.element(screen.getByRole("link", { name: "Open Runtime" })).toBeVisible();
  });

  it("switches the period and reopens the settings sheet", async () => {
    stub({ enabled: true, agent: "running", events: 12, settings });
    await using screen = await render(<OutboundPage />, { path: "/outbound?keep=1" });
    await expect.element(screen.getByRole("cell", { name: "php-fpm8.3" })).toBeVisible();
    expect(seen).toContain("/outbound/summary?range=24h");
    await screen.getByRole("combobox", { name: "Period" }).click();
    await screen.getByRole("option", { name: "Last 7 days" }).click();
    await expect.poll(() => seen.includes("/outbound/summary?range=7d")).toBe(true);
    await screen.getByRole("button", { name: "Settings" }).click();
    await expect.element(screen.getByRole("dialog", { name: "Outbound settings" })).toBeVisible();
    await screen.getByRole("button", { name: "Close" }).click();
    await expect
      .element(screen.getByRole("dialog", { name: "Outbound settings" }))
      .not.toBeInTheDocument();
    await screen.getByRole("button", { name: "Settings" }).click();
    await expect.element(screen.getByRole("dialog", { name: "Outbound settings" })).toBeVisible();
  });
});
