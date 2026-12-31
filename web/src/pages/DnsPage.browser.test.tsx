import { afterEach, expect, it, vi } from "vite-plus/test";
import { userEvent } from "vite-plus/test/browser";
import { render } from "../../test/render";
import DnsPage from "./DnsPage";

function respond(body: unknown) {
  return new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
}

const settings = { retention_days: 30, learn_days: 7 };
function dns(enabled: boolean) {
  return {
    enabled,
    passthrough: false,
    running: enabled,
    users: {},
    totals: {},
    cache_size: 0,
    upstreams: [],
    stale_daemons: [],
    pending: [],
    settings: { upstreams: [], fallback: [], bootstrap: [], retention_days: 30, routes: [] },
  };
}

const plans: unknown[] = [];
const seen: string[] = [];
function stub(enabled: boolean, names: unknown[] = []) {
  plans.length = 0;
  seen.length = 0;
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
    const path = url.pathname.replace(/^\/api\/v1/, "");
    seen.push(path + url.search);
    if (path === "/outbound")
      return respond({
        dns: dns(enabled),
        connections: { enabled: false, agent: "off", events: 0, settings },
        prereq: {},
      });
    if (path === "/outbound/dns/plan") {
      plans.push(await input.json());
      return respond({
        blockers: [],
        changes: [],
        conflicts: [],
        daemons: [],
        enable: true,
        feature: "dns",
        host_dns: "other",
        live_restore: false,
        restart: [],
      });
    }
    if (path === "/outbound/summary") return respond({ workloads: [], hours: [] });
    if (path === "/outbound/names") return respond({ items: names });
    return respond({ items: [] });
  });
}

function nameRow(id: string, name: string) {
  return {
    id,
    workload: "container:web",
    name,
    queries: 7,
    nxdomain: 0,
    servfail: 0,
    blocked: 0,
    cached: 0,
    latency_ms: 1,
    first_seen: "2026-12-29T09:00:00Z",
    last_seen: "2026-12-29T09:30:00Z",
  };
}

afterEach(() => vi.unstubAllGlobals());

it("opens the turn-on plan from the card and from the settings sheet, which it closes", async () => {
  stub(false);
  await using screen = await render(<DnsPage />, { path: "/dns" });
  const settingsSheet = () => screen.getByRole("dialog", { name: "DNS settings" });
  await expect.element(screen.getByText(/resolve names through a local resolver/)).toBeVisible();
  expect(screen.getByRole("combobox", { name: "Period" }).query()).toBeNull();

  await screen.getByRole("button", { name: "Turn on" }).click();
  await expect.poll(() => plans.length).toBe(1);
  expect(plans[0]).toMatchObject({ enable: true });
  await expect
    .poll(() => document.querySelector("[role=dialog]")?.contains(document.activeElement))
    .toBe(true);
  await userEvent.keyboard("{Escape}");
  await expect.poll(() => document.querySelector("[role=dialog]")).toBeNull();

  await screen.getByRole("button", { name: "Settings" }).click();
  await expect.element(settingsSheet()).toBeVisible();
  await settingsSheet().getByRole("button", { name: "Turn on" }).click();
  await expect.poll(() => document.querySelector("[data-slot=sheet-content]")).toBeNull();
  await expect.poll(() => plans.length).toBe(2);
  expect(plans[1]).toMatchObject({ enable: true });
});

it("shows the period once the resolver is on", async () => {
  stub(true);
  await using screen = await render(<DnsPage />, { path: "/dns" });
  await expect.element(screen.getByRole("combobox", { name: "Period" })).toBeVisible();
  expect(seen).toContain("/outbound/summary?range=24h");
  await screen.getByRole("combobox", { name: "Period" }).click();
  await screen.getByRole("option", { name: "Last 7 days" }).click();
  await expect.poll(() => seen.includes("/outbound/summary?range=7d")).toBe(true);
});

it("names the folded row and offers no rule for it", async () => {
  stub(true, [
    nameRow("0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5c", "a.test"),
    nameRow("0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5d", "*"),
  ]);
  await using screen = await render(<DnsPage />, { path: "/dns" });
  const rest = screen.getByRole("row", { name: /Other names/ });
  await expect.element(rest).toBeVisible();
  expect(rest.getByRole("button").elements()).toHaveLength(1);
  expect(
    screen
      .getByRole("row", { name: /a\.test/ })
      .getByRole("button")
      .elements(),
  ).toHaveLength(2);
});
