import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { render } from "../../../test/render";
import WebServerStubs from "./WebServerStubs";

vi.mock("@/lib/csp-nonce", () => ({ cspNonce: "page-nonce" }));

const stub = (title: string) => ({ mode: "simple", title, text: "Back soon" });

beforeEach(() => {
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname;
    if (path.endsWith("/preview"))
      return new Response(JSON.stringify({ title: "bad", status: 422, detail: "invalid" }), {
        status: 422,
        headers: { "Content-Type": "application/problem+json" },
      });
    const body = path.endsWith("/stubs")
      ? {
          items: ["502", "503", "pow"].map((code) => ({
            code,
            status: code === "pow" ? 200 : Number(code),
            builtin: { en: stub(`Stub ${code}`) },
          })),
          languages: [{ code: "en", name: "English" }],
        }
      : {};
    return new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
  });
});
afterEach(() => vi.unstubAllGlobals());

it("says why the preview is missing at text-sm", async () => {
  await using screen = await render(<WebServerStubs />);
  const hint = screen.getByText(/Preview unavailable/);
  await expect.element(hint).toBeVisible();
  expect(getComputedStyle(hint.element()).fontSize).toBe("14px");
});

it("lets the preview styles through the page CSP", async () => {
  const page =
    '<html><head><meta http-equiv="refresh" content="30"><style>h1{color:red}</style>' +
    "<STYLE media=all>p{}</STYLE></head><body><h1>Down</h1></body></html>";
  const base = globalThis.fetch;
  vi.stubGlobal("fetch", async (input: Request) =>
    new URL(input.url).pathname.endsWith("/preview")
      ? new Response(JSON.stringify({ html: page }), {
          headers: { "Content-Type": "application/json" },
        })
      : base(input),
  );
  await using screen = await render(<WebServerStubs />);
  const frame = screen.getByTitle("Stub page preview");
  await expect.element(frame).toBeVisible();
  const doc = frame.element().getAttribute("srcdoc") ?? "";
  expect(doc).toContain('<style nonce="page-nonce">h1{color:red}</style>');
  expect(doc).toContain('<style nonce="page-nonce" media=all>');
  expect(doc).not.toContain("http-equiv");
});
