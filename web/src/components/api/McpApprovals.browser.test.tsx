import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import type { McpApproval, McpWindow } from "@/api/gen";
import { render } from "../../../test/render";
import McpApprovals from "./McpApprovals";

const now = Date.now();
const iso = (min: number) => new Date(now + min * 60_000).toISOString();
const approval = (p: Partial<McpApproval>): McpApproval => ({
  id: "01a29470-0000-7000-8000-000000000001",
  kind: "call",
  tool: "sites_delete",
  summary: "Delete a site",
  actor: "oauth:claude",
  method: "DELETE",
  path: "/sites/{id}",
  arguments: { id: "x" },
  readable: true,
  status: "pending",
  created_at: iso(-1),
  expires_at: iso(29),
  ...p,
});

let approvals: McpApproval[] = [];
let windows: McpWindow[] = [];
let settings = { enabled: true, confirm: true, window: true, read_only: false, audit_args: false };
let calls: [string, string, unknown][] = [];

beforeEach(() => {
  approvals = [];
  windows = [];
  calls = [];
  settings = { ...settings, window: true };
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace("/api/v1", "");
    if (input.method !== "GET") {
      const raw = await input.text();
      calls.push([input.method, path, raw ? JSON.parse(raw) : undefined]);
      if (input.method === "DELETE") {
        windows = [];
        return new Response(null, { status: 204 });
      }
      windows = [
        {
          id: "01a29470-0000-7000-8000-0000000000aa",
          actor: "oauth:claude",
          opened_by: "admin",
          opened_at: iso(0),
          expires_at: iso(30),
        },
      ];
      return Response.json(windows[0]);
    }
    if (path === "/mcp/settings") return Response.json(settings);
    if (path === "/mcp/windows") return Response.json({ items: windows });
    return Response.json({ items: approvals });
  });
});

afterEach(() => vi.unstubAllGlobals());

const button = (name: string) =>
  [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === name);

it("opens access for the time the agent asked for, then closes it", async () => {
  approvals = [
    approval({
      kind: "access",
      tool: "mcp_request_access",
      reason: "Move the shop",
      minutes: 30,
      method: "",
      path: "",
    }),
  ];
  await using screen = await render(<McpApprovals />);
  await vi.waitFor(() => expect(screen.container.textContent).toContain("Move the shop"));
  expect(button("Approve once")).toBeUndefined();
  await screen.getByRole("button", { name: "Open access" }).click();
  await vi.waitFor(() =>
    expect(calls).toEqual([["POST", `/mcp/approvals/${approvals[0]!.id}/window`, { minutes: 30 }]]),
  );
  await vi.waitFor(() => expect(screen.container.textContent).toContain("has open access"));
  await screen.getByRole("button", { name: "Close now" }).click();
  await vi.waitFor(() => expect(screen.container.textContent).not.toContain("has open access"));
  expect(calls.at(-1)?.slice(0, 2)).toEqual([
    "DELETE",
    `/mcp/windows/01a29470-0000-7000-8000-0000000000aa`,
  ]);
});

it("names the server and offers one call or a window", async () => {
  approvals = [approval({ node: "box", target: "shop" })];
  await using screen = await render(<McpApprovals />);
  await vi.waitFor(() => expect(button("Approve once")).toBeDefined());
  expect(screen.container.textContent).toContain("box");
  await screen.getByRole("button", { name: "Approve once" }).click();
  await vi.waitFor(() =>
    expect(calls[0]?.slice(0, 2)).toEqual(["POST", `/mcp/approvals/${approvals[0]!.id}/approve`]),
  );
});

it("offers no window when every call needs an approval", async () => {
  settings = { ...settings, window: false };
  approvals = [approval({})];
  await using _screen = await render(<McpApprovals />);
  await vi.waitFor(() => expect(button("Approve")).toBeDefined());
  expect(button("Open access")).toBeUndefined();
});

it("keeps every button inside the card on a phone", async () => {
  approvals = [approval({ node: "box", target: "shop" })];
  await using screen = await render(
    <div style={{ width: 368, overflow: "hidden" }}>
      <McpApprovals />
    </div>,
  );
  await vi.waitFor(() => expect(button("Open access")).toBeDefined());
  const edge = screen.container.firstElementChild!.getBoundingClientRect().right;
  for (const b of screen.container.querySelectorAll("li button"))
    expect(b.getBoundingClientRect().right, b.textContent ?? "").toBeLessThanOrEqual(edge);
});
