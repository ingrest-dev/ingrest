import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { render } from "../../../test/render";
import McpConnect from "./McpConnect";

function respond(body: unknown) {
  return new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
}

function serve(tools: Record<string, unknown>, publicOn: boolean) {
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = input.url;
    if (url.includes("/mcp/tools")) return respond({ path: "/mcp", items: [], ...tools });
    if (url.includes("/mcp/settings")) return respond({ enabled: true });
    if (url.includes("/panel/access"))
      return respond({
        public: publicOn ? { enabled: true, port: 35960 } : { enabled: false },
        public_url: publicOn ? "https://hooks.example.com" : "",
      });
    return respond({});
  });
}

afterEach(() => vi.unstubAllGlobals());

describe("MCP connect card", () => {
  it("names where OAuth sign-in continues only while the public address carries it", async () => {
    serve(
      { oauth_path: "/PublicPath_123/mcp", consent_origin: "https://panel.example.com:22797" },
      true,
    );
    await using screen = await render(<McpConnect />);
    const text = () => screen.container.textContent ?? "";
    await vi.waitFor(() =>
      expect(text()).toContain("https://hooks.example.com/PublicPath_123/mcp"),
    );
    expect(text()).toContain("Sign-in continues at https://panel.example.com:22797");
  });

  it("has no sign-in hint on the main port", async () => {
    serve({ oauth_path: "/Entry_Path_123/mcp" }, false);
    await using screen = await render(<McpConnect />);
    const text = () => screen.container.textContent ?? "";
    await vi.waitFor(() => expect(text()).toContain("/Entry_Path_123/mcp"));
    expect(text()).not.toContain("Sign-in continues");
  });
});
