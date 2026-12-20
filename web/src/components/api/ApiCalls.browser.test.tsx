import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { render } from "../../../test/render";
import ApiCalls from "./ApiCalls";

function respond(body: unknown) {
  return new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
}

const audit = [
  {
    id: "01a29470-0000-7000-8000-000000000002",
    created_at: "2026-12-20T17:00:02Z",
    source: "token",
    actor: "token:ci",
    ip: "192.0.2.10",
    operation: "deployApp",
    target: "shop",
    status: 202,
    details: {},
  },
];

const mcp = [
  {
    id: "01a29470-0000-7000-8000-000000000004",
    created_at: "2026-12-20T17:00:04Z",
    actor: "token:oauth-agent",
    tool: "report_get",
    node: "01a23b50-ef60-7ec9-b94a-f4f0ba4ee82d",
    node_name: "edge2",
    status: 200,
    failed: false,
    request_bytes: 40,
    response_bytes: 5300,
    duration_ms: 120,
  },
  {
    id: "01a29470-0000-7000-8000-000000000003",
    created_at: "2026-12-20T17:00:03Z",
    actor: "token:oauth-agent",
    tool: "ingrest_search",
    failed: false,
    request_bytes: 0,
    response_bytes: 204800,
    duration_ms: 3,
  },
  {
    id: "01a29470-0000-7000-8000-000000000001",
    created_at: "2026-12-20T17:00:01Z",
    actor: "token:oauth-agent",
    tool: "nope",
    failed: true,
    request_bytes: 1024,
    response_bytes: 90,
    duration_ms: 1,
  },
];

function serve(auditItems: unknown[], mcpItems: unknown[]) {
  const urls: string[] = [];
  vi.stubGlobal("fetch", async (input: Request) => {
    urls.push(input.url);
    if (input.url.includes("/mcp/calls")) return respond({ items: mcpItems });
    if (input.url.includes("/audit")) return respond({ items: auditItems });
    return respond({});
  });
  return urls;
}

afterEach(() => vi.unstubAllGlobals());

describe("recent calls", () => {
  it("merges API audit rows with the MCP journal and shows sizes in KB", async () => {
    const urls = serve(audit, mcp);
    await using screen = await render(<ApiCalls />);
    const rows = () =>
      [...screen.container.querySelectorAll("tbody tr")].map((r) =>
        [...r.querySelectorAll("td")].slice(1).map((td) => td.textContent),
      );
    await vi.waitFor(() => expect(rows()).toHaveLength(4));
    expect(rows()).toEqual([
      ["MCP", "report_getedge2", "token:oauth-agent", "0.1", "5.2", "200"],
      ["MCP", "ingrest_search", "token:oauth-agent", "0", "200", "ok"],
      ["API", "deployAppshop", "token:ci", "", "", "202"],
      ["MCP", "nope", "token:oauth-agent", "1.0", "0.1", "error"],
    ]);
    expect(urls.some((u) => u.includes("/audit") && u.includes("source=token"))).toBe(true);
    expect(urls.some((u) => u.includes("source=mcp"))).toBe(false);
  });

  it("says when there are no calls", async () => {
    serve([], []);
    await using screen = await render(<ApiCalls />);
    await vi.waitFor(() =>
      expect(screen.container.textContent).toContain("No API or MCP calls yet."),
    );
  });
});
