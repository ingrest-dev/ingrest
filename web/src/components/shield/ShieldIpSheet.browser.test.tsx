import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import { render } from "../../../test/render";
import ShieldIpSheet from "./ShieldIpSheet";

const ip = "34.38.127.224";
let oldNode = false;
let edgeBans: {
  id: string;
  scope: string;
  cidr: string;
  count: number;
  sites: string[];
  expires_at: string;
  banned_at: string;
  reason: string;
}[] = [];
const calls: { method: string; path: string }[] = [];

function json(data: unknown) {
  return new Response(JSON.stringify(data), { headers: { "Content-Type": "application/json" } });
}

beforeEach(() => {
  calls.length = 0;
  oldNode = false;
  edgeBans = [
    {
      id: "01a25346-67aa-7341-9412-baa2ec99142d",
      scope: "cf",
      cidr: ip,
      count: 1,
      sites: ["docs", "landing"],
      reason: "rule r1",
      expires_at: "2026-12-09T01:30:50Z",
      banned_at: "2026-12-08T01:30:50Z",
    },
  ];
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname;
    calls.push({ method: input.method, path });
    if (input.method === "DELETE" && path.startsWith("/api/v1/shield/edge-bans/")) {
      edgeBans = edgeBans.filter((b) => !path.endsWith(b.id));
      return new Response(null, { status: 204 });
    }
    if (path === "/api/v1/shield/ip")
      return json(oldNode ? { ip, events: [] } : { ip, edge_bans: edgeBans, events: [] });
    return json({});
  });
});
afterEach(() => {
  vi.unstubAllGlobals();
});

describe("ShieldIpSheet web server bans", () => {
  it("shows the ban with its sites and lifts it", async () => {
    await using screen = await render(<ShieldIpSheet ip={ip} rules={[]} open />);
    await vi.waitFor(() => expect(screen.getByText(/on docs, landing/).query()).not.toBeNull());
    await userEvent.click(page.getByRole("button", { name: "Lift web server ban" }));
    await vi.waitFor(() =>
      expect(calls.filter((c) => c.method === "DELETE")).toEqual([
        {
          method: "DELETE",
          path: "/api/v1/shield/edge-bans/01a25346-67aa-7341-9412-baa2ec99142d",
        },
      ]),
    );
    await vi.waitFor(() =>
      expect(page.getByRole("button", { name: "Lift web server ban" }).query()).toBeNull(),
    );
  });

  it("opens for a node without web server bans", async () => {
    oldNode = true;
    await using screen = await render(<ShieldIpSheet ip={ip} rules={[]} open />);
    await vi.waitFor(() => expect(screen.getByText("Blocklist").query()).not.toBeNull());
    expect(page.getByRole("button", { name: "Lift web server ban" }).query()).toBeNull();
  });
});
