import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import type { ShieldSiteItem, ShieldWaf } from "@/api/gen";
import { render } from "../../../test/render";
import ShieldWafSheet from "./ShieldWafSheet";

const sites = [
  { id: "s1", name: "shop", domain: "shop.test" },
  { id: "s2", name: "blog", domain: "blog.test" },
] as unknown as ShieldSiteItem[];

const waf = {
  available: true,
  module: true,
  crs: { installed: true, version: "v4.20.0", rules: 30 },
  sites: { s2: { mode: "block", paranoia: 2, inbound: 5, outbound: 4 } },
  exclusions: [
    { id: "e1", rule: 942100, sites: ["s1"], note: "own" },
    { id: "e2", rule: 941100, note: "all" },
    { id: "e3", rule: 920350, sites: ["s2"], note: "other" },
  ],
} as unknown as ShieldWaf;

const calls: { method: string; url: string; body: unknown }[] = [];

beforeEach(() => {
  calls.length = 0;
  vi.stubGlobal("fetch", async (input: Request) => {
    calls.push({
      method: input.method,
      url: input.url,
      body: await input.json().catch(() => null),
    });
    return new Response(JSON.stringify({ dry_run: false }), {
      headers: { "Content-Type": "application/json" },
    });
  });
});
afterEach(() => {
  vi.unstubAllGlobals();
});

function Harness({ site = "s1" }: { site?: string }) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>
        open
      </button>
      <ShieldWafSheet open={open} onOpenChange={setOpen} waf={waf} sites={sites} site={site} />
    </>
  );
}

describe("ShieldWafSheet for one site", () => {
  it("shows and saves only this site", async () => {
    await using screen = await render(<Harness />);
    await userEvent.click(screen.getByText("open"));
    const body = document.body;
    await vi.waitFor(() => expect(body.textContent).toContain("WAF · shop.test"));
    expect(body.textContent).not.toContain("blog.test");
    const rules = [...body.querySelectorAll<HTMLInputElement>("input[id^=waf-rule-]")].map(
      (i) => i.value,
    );
    expect(rules).toEqual(["942100"]);
    expect(body.textContent).toContain("941100");
    expect(body.textContent).not.toContain("920350");
    await userEvent.click(page.getByRole("tab", { name: "Log" }));
    await userEvent.click(page.getByRole("button", { name: "Save" }));
    await vi.waitFor(() => expect(calls.some((c) => c.method === "PUT")).toBe(true));
    const put = calls.find((c) => c.method === "PUT")!;
    expect(new URL(put.url).pathname).toBe("/api/v1/shield/waf/sites/s1");
    expect(put.body).toEqual({
      profile: { mode: "detect", paranoia: 1, inbound: 5, outbound: 4 },
      exclusions: [{ id: "e1", rule: 942100, note: "own", sites: ["s1"] }],
    });
  });

  it("does not save a profile for a site Shield does not list", async () => {
    await using screen = await render(<Harness site="s9" />);
    await userEvent.click(screen.getByText("open"));
    await vi.waitFor(() =>
      expect(page.getByRole("button", { name: "Save" }).element()).toBeDisabled(),
    );
    expect(calls.some((c) => c.method === "PUT")).toBe(false);
  });
});
