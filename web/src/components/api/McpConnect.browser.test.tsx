import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { userEvent } from "vite-plus/test/browser";
import { render } from "../../../test/render";
import McpConnect from "./McpConnect";

function respond(body: unknown) {
  return new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
}

function serve(tools: Record<string, unknown>, publicOn: boolean | Record<string, unknown>) {
  const access =
    typeof publicOn === "object"
      ? publicOn
      : {
          public: publicOn ? { enabled: true, port: 35960 } : { enabled: false },
          public_url: publicOn ? "https://hooks.example.com" : "",
          public_listening: publicOn,
        };
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = input.url;
    if (url.includes("/mcp/tools")) return respond({ path: "/mcp", items: [], ...tools });
    if (url.includes("/mcp/settings")) return respond({ enabled: true });
    if (url.includes("/panel/access")) return respond(access);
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

  it("follows where the public port can be reached", async () => {
    const wg = { enabled: true, port: 35960, interfaces: ["wg0"] };
    const steps: [string, Record<string, unknown>, string | null][] = [
      [
        "an address on the interface",
        { public: wg, public_url: "https://10.8.0.1:35960", public_listening: true },
        "https://10.8.0.1:35960/mcp",
      ],
      [
        "interface gone: the main port",
        { public: wg, public_listening: false },
        `${location.origin}/mcp`,
      ],
      ["listening without an address", { public: wg, public_listening: true }, null],
      [
        "the address is back",
        { public: wg, public_url: "https://10.8.0.1:35960", public_listening: true },
        "https://10.8.0.1:35960/mcp",
      ],
    ];
    for (const [name, access, want] of steps) {
      serve({}, access);
      await using screen = await render(<McpConnect />);
      const root = screen.container;
      await vi.waitFor(() => expect(screen.client.isFetching(), name).toBe(0));
      await vi.waitFor(() =>
        expect(
          want === null
            ? !!root.querySelector("[data-slot=public-unreachable]")
            : root.textContent?.includes(want),
          name,
        ).toBe(true),
      );
      expect(!!root.querySelector("[data-slot=public-unreachable]"), name).toBe(want === null);
      expect(root.textContent?.includes("claude mcp add"), name).toBe(want !== null);
      vi.unstubAllGlobals();
    }
  });
  it("gives Codex a token setup and ChatGPT the OAuth address", async () => {
    serve({ oauth_path: "/PublicPath_123/mcp" }, true);
    await using screen = await render(<McpConnect />);
    const text = () => screen.container.textContent ?? "";
    await vi.waitFor(() => expect(text()).toContain("claude mcp add"));
    await userEvent.click(screen.getByRole("tab", { name: "Codex" }));
    await vi.waitFor(() => expect(text()).toContain('bearer_token_env_var = "INGREST_TOKEN"'));
    expect(text()).toContain('url = "https://hooks.example.com/mcp"');
    expect(text()).toContain("codex mcp login ingrest");
    await userEvent.click(screen.getByRole("tab", { name: "OpenCode" }));
    await vi.waitFor(() =>
      expect(text()).toContain("opencode mcp add ingrest --url https://hooks.example.com/mcp"),
    );
    expect(text()).toContain("'Authorization=Bearer {env:INGREST_TOKEN}'");
    expect(text()).toContain("opencode mcp auth ingrest");
    expect(text()).toContain("--url https://hooks.example.com/PublicPath_123/mcp");
    expect(text()).not.toContain("bearer_token_env_var");
    await userEvent.click(screen.getByRole("tab", { name: "ChatGPT · OAuth" }));
    await vi.waitFor(() => expect(text()).toContain("ChatGPT: Settings"));
    expect(text()).toContain("https://hooks.example.com/PublicPath_123/mcp");
    expect(text()).not.toContain("bearer_token_env_var");
  });
});
