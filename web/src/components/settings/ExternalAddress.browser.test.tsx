import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import type { ExternalAddress } from "@/api/gen";
import { setCurrentNode } from "@/composables/node";
import DashboardPage from "@/pages/DashboardPage";
import { render } from "../../../test/render";
import SettingsSystem from "./SettingsSystem";

const NODE = "01a2a248-015b-7eab-9daa-06505e359c06";
const LAN = "192.168.0.130";
let view: ExternalAddress | null;
let sent: unknown[];
let nodeAddress: string;

const host = {
  hostname: "web-1",
  platform: "debian",
  version: "13",
  kernel: "6",
  arch: "x86_64",
  cpus: 2,
  memory_total: 4e9,
  swap_total: 0,
  uptime_seconds: 60,
  addrs: [{ iface: "ens3", addr: LAN, v6: false }],
};

beforeEach(() => {
  view = { behind_nat: true, dismissed: false, interface_address: LAN, suggested: "8.8.8.8" };
  sent = [];
  nodeAddress = "";
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    if (path === "/system/external-address") {
      if (!view) return Response.json({ code: "not_found" }, { status: 404 });
      if (input.method === "PUT") {
        const body = await input.json();
        sent.push(body);
        view = {
          behind_nat: true,
          interface_address: LAN,
          dismissed: !!body.dismissed,
          ...(body.address ? { address: body.address } : {}),
        };
      }
      return Response.json(view);
    }
    if (path === "/nodes/local")
      return Response.json({ id: "local", name: "local", remote: false, host, runtimes: [] });
    if (path === "/nodes")
      return Response.json({
        items: [{ id: NODE, name: "web", remote: true, address: nodeAddress, host, runtimes: [] }],
      });
    if (path === "/panel/system")
      return Response.json({ version: "1", go: "go", started_at: new Date().toISOString() });
    if (path === "/shield/overview")
      return Response.json({ totals: { blocked: 0 }, rule_hits: [] });
    return Response.json({ items: [], series: [], firing: [], recent: [] });
  });
});
afterEach(() => {
  setCurrentNode("local");
  vi.unstubAllGlobals();
});

const hint = () => page.getByRole("button", { name: "Set external address" });
const field = () => page.getByRole("textbox", { name: "External address" });
const save = () => page.getByRole("button", { name: "Save" });

it("offers to set the external address behind NAT and shows it first once saved", async () => {
  await page.viewport(1440, 900);
  await using _screen = await render(<DashboardPage />);
  await expect.element(hint()).toBeVisible();
  await expect.element(page.getByText(/^192\.168\.0\.130 is a private address/)).toBeVisible();
  await hint().click();
  await expect.element(field()).toHaveValue("8.8.8.8");
  await expect.element(page.getByText(/A guess by the panel domain/)).toBeVisible();
  await field().fill("9.9.9.9");
  await expect.element(page.getByText(/A guess by the panel domain/)).not.toBeInTheDocument();
  await save().click();
  await vi.waitFor(() => expect(sent).toEqual([{ address: "9.9.9.9" }]));
  await expect.element(hint()).not.toBeInTheDocument();
  await expect.element(page.getByText(/debian 13 · 9\.9\.9\.9/)).toBeVisible();
  await expect.element(page.getByRole("button", { name: LAN })).toBeVisible();
});

it("hides the hint for good on a server without an external address", async () => {
  await page.viewport(1440, 900);
  await using _screen = await render(<DashboardPage />);
  await page.getByRole("button", { name: "There is none" }).click();
  await vi.waitFor(() => expect(sent).toEqual([{ address: "", dismissed: true }]));
  await expect.element(hint()).not.toBeInTheDocument();
  await expect.element(page.getByText(new RegExp(`debian 13 · ${LAN}`))).toBeVisible();
});

it("fills in the address a node connects from, unless it is private", async () => {
  await page.viewport(1440, 900);
  setCurrentNode(NODE);
  for (const [address, want] of [
    ["9.9.9.9", "9.9.9.9"],
    ["192.168.0.153", "8.8.8.8"],
  ]) {
    nodeAddress = address!;
    await using _screen = await render(<DashboardPage />);
    await hint().click();
    await expect.element(field()).toHaveValue(want!);
    await userEvent.keyboard("{Escape}");
  }
});

it("stays silent with a public address or on an older node", async () => {
  await page.viewport(1440, 900);
  for (const v of [{ behind_nat: false, dismissed: false, interface_address: "9.9.9.9" }, null]) {
    view = v;
    await using _screen = await render(<DashboardPage />);
    await expect.element(page.getByText(/debian 13 ·/)).toBeVisible();
    await expect.element(hint()).not.toBeInTheDocument();
  }
});

it("sets, changes and removes the address in the settings", async () => {
  await using _screen = await render(<SettingsSystem />);
  const change = page.getByRole("button", { name: "Change external address" });
  await expect.element(page.getByText("Not set")).toBeVisible();
  for (const [value, text] of [
    ["9.9.9.9", "9.9.9.9"],
    ["1.1.1.1", "1.1.1.1"],
    ["", "Not set"],
  ]) {
    await change.click();
    await field().fill(value!);
    await save().click();
    await vi.waitFor(() => expect(sent.at(-1)).toEqual({ address: value }));
    await expect.element(field()).not.toBeInTheDocument();
    await expect.element(page.getByText(text!, { exact: true })).toBeVisible();
  }
  expect(sent).toHaveLength(3);
});

it("has no row on an older node", async () => {
  view = null;
  await using _screen = await render(<SettingsSystem />);
  await expect.element(page.getByText("web-1")).toBeVisible();
  await expect
    .element(page.getByRole("button", { name: "Change external address" }))
    .not.toBeInTheDocument();
});
