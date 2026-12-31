import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import type { ShieldRuleItem, ShieldSiteItem } from "@/api/gen";
import { sudoDone, sudoOpen } from "@/composables/sudo";
import { render } from "../../../test/render";
import ShieldRuleSheet from "./ShieldRuleSheet";

const sites = [{ id: "s1", name: "shop", domain: "shop.test" }] as unknown as ShieldSiteItem[];

let locked = false;
const calls: { method: string; path: string; body: unknown }[] = [];

beforeEach(() => {
  calls.length = 0;
  locked = false;
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname;
    calls.push({ method: input.method, path, body: await input.json().catch(() => null) });
    if (locked && input.method === "DELETE")
      return Response.json({ status: 403, code: "sudo_required" }, { status: 403 });
    const data = path.endsWith("/preview")
      ? {
          hours: 24,
          scanned: 0,
          matched: 0,
          ips: 0,
          success: 0,
          top_ips: [],
          top_paths: [],
          top_sites: [],
          samples: [],
        }
      : {};
    return new Response(JSON.stringify(data), { headers: { "Content-Type": "application/json" } });
  });
});
afterEach(() => {
  vi.unstubAllGlobals();
});

function Harness({ fingerprints, rule }: { fingerprints: boolean; rule?: ShieldRuleItem }) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>
        open
      </button>
      <ShieldRuleSheet
        open={open}
        onOpenChange={setOpen}
        rule={rule}
        sites={sites}
        geoip={{ country: true, asn: true }}
        fingerprints={fingerprints}
      />
    </>
  );
}

const offText = "TLS fingerprints are off";

async function pick(trigger: number, option: string) {
  const triggers = page.getByRole("combobox").elements();
  await userEvent.click(triggers[trigger]!);
  await userEvent.click(page.getByRole("option", { name: option, exact: true }));
}

const posts = () => calls.filter((c) => c.method === "POST" && c.path === "/api/v1/shield/rules");

describe("ShieldRuleSheet TLS conditions", () => {
  it("builds a TLS stack rule and warns while fingerprints are off", async () => {
    await using screen = await render(<Harness fingerprints={false} />);
    await userEvent.click(screen.getByText("open"));
    await userEvent.fill(page.getByLabelText("Name"), "libraries");
    const warned = (v: boolean) =>
      vi.waitFor(() => expect(document.body.textContent?.includes(offText)).toBe(v));
    await warned(false);
    await pick(0, "TLS stack");
    await warned(true);
    await userEvent.click(page.getByRole("button", { name: "OpenSSL" }));
    await pick(0, "Path");
    await warned(false);
    await pick(0, "Bot");
    await warned(false);
    await userEvent.click(page.getByRole("button", { name: "spoofed browser" }));
    await warned(true);
    await userEvent.click(page.getByRole("button", { name: "spoofed browser" }));
    await warned(false);
    await pick(0, "TLS stack");
    await warned(true);
    await userEvent.click(page.getByRole("button", { name: "Go" }));
    await userEvent.click(page.getByRole("button", { name: "Save" }));
    await vi.waitFor(() => expect(posts()).toHaveLength(1));
    expect(posts()[0]!.body).toMatchObject({
      name: "libraries",
      conditions: [{ field: "tls", op: "in", values: ["go"] }],
    });
  });

  it("lowercases JA4 values and counts a limit by fingerprint", async () => {
    await using screen = await render(<Harness fingerprints={true} />);
    await userEvent.click(screen.getByText("open"));
    await userEvent.fill(page.getByLabelText("Name"), "one stack");
    await pick(0, "JA4");
    await pick(1, "in");
    const input = page.getByPlaceholder("t13d1516h2_8daaf6152771_02713d6af862");
    await userEvent.fill(input, "T13D3013H2_1D37BD780C83_8537CF56674E");
    await userEvent.keyboard("{Enter}");
    await userEvent.click(page.getByRole("radio", { name: /^Limit/ }));
    await pick(2, "TLS fingerprint (JA4)");
    await vi.waitFor(() => expect(document.body.textContent).toContain("shares one counter"));
    expect(document.body.textContent).not.toContain(offText);
    await userEvent.click(page.getByRole("button", { name: "Save" }));
    await vi.waitFor(() => expect(posts()).toHaveLength(1));
    expect(posts()[0]!.body).toMatchObject({
      action: "limit",
      limit: { key: "ja4" },
      conditions: [{ field: "ja4", op: "in", values: ["t13d3013h2_1d37bd780c83_8537cf56674e"] }],
    });
  });

  it("keeps a pasted JA4 regex whole", async () => {
    await using screen = await render(<Harness fingerprints={true} />);
    await userEvent.click(screen.getByText("open"));
    await userEvent.fill(page.getByLabelText("Name"), "regex stack");
    await pick(0, "JA4");
    await pick(1, "matches");
    const el = page
      .getByPlaceholder("t13d1516h2_8daaf6152771_02713d6af862")
      .element() as HTMLInputElement;
    el.focus();
    const data = new DataTransfer();
    data.setData("text", "^t13d\\D?[0-9]{2,4}h2_");
    el.dispatchEvent(
      new ClipboardEvent("paste", { clipboardData: data, bubbles: true, cancelable: true }),
    );
    await userEvent.click(page.getByRole("button", { name: "Save" }));
    await vi.waitFor(() => expect(posts()).toHaveLength(1));
    expect(posts()[0]!.body).toMatchObject({
      conditions: [{ field: "ja4", op: "matches", values: ["^t13d\\D?[0-9]{2,4}h2_"] }],
    });
  });

  it("keeps an inactive rule editable", async () => {
    const rule = {
      id: "r1",
      name: "spoofed",
      action: "challenge",
      inactive: "fingerprints",
      conditions: [{ field: "bot", op: "in", values: ["spoofed"] }],
    } as unknown as ShieldRuleItem;
    await using screen = await render(<Harness fingerprints={false} rule={rule} />);
    await userEvent.click(screen.getByText("open"));
    await vi.waitFor(() => expect(document.body.textContent).toContain(offText));
    await userEvent.click(page.getByRole("button", { name: "spoofed browser" }));
    await userEvent.click(page.getByRole("button", { name: "fake" }));
    await vi.waitFor(() => expect(document.body.textContent).not.toContain(offText));
  });

  it("splits a pasted JA4 list", async () => {
    await using screen = await render(<Harness fingerprints={true} />);
    await userEvent.click(screen.getByText("open"));
    await userEvent.fill(page.getByLabelText("Name"), "two stacks");
    await pick(0, "JA4");
    await pick(1, "in");
    const input = page.getByPlaceholder("t13d1516h2_8daaf6152771_02713d6af862");
    const el = input.element() as HTMLInputElement;
    el.focus();
    const data = new DataTransfer();
    data.setData(
      "text",
      "t13d1516h2_8daaf6152771_02713d6af862, t13d3013h2_1d37bd780c83_8537cf56674e",
    );
    el.dispatchEvent(
      new ClipboardEvent("paste", { clipboardData: data, bubbles: true, cancelable: true }),
    );
    await userEvent.click(page.getByRole("button", { name: "Save" }));
    await vi.waitFor(() => expect(posts()).toHaveLength(1));
    expect(posts()[0]!.body).toMatchObject({
      conditions: [
        {
          field: "ja4",
          op: "in",
          values: ["t13d1516h2_8daaf6152771_02713d6af862", "t13d3013h2_1d37bd780c83_8537cf56674e"],
        },
      ],
    });
  });
});

it("asks for sudo to delete an allow rule above a ban", async () => {
  locked = true;
  const rule = {
    id: "r1",
    name: "office",
    action: "allow",
    conditions: [{ field: "ip", op: "in", values: ["192.0.2.1"] }],
  } as unknown as ShieldRuleItem;
  const stop = sudoOpen.subscribe(() => {
    if (!sudoOpen.get()) return;
    locked = false;
    queueMicrotask(() => sudoDone(true));
  });
  try {
    await using screen = await render(<Harness fingerprints={false} rule={rule} />);
    await userEvent.click(screen.getByText("open"));
    await userEvent.click(page.getByRole("button", { name: "Delete" }).last());
    await userEvent.click(page.getByRole("alertdialog").getByRole("button", { name: "Delete" }));
    const deletes = () => calls.filter((c) => c.method === "DELETE").map((c) => c.path);
    await vi.waitFor(() =>
      expect(deletes()).toEqual(["/api/v1/shield/rules/r1", "/api/v1/shield/rules/r1"]),
    );
    await vi.waitFor(() => expect(page.getByRole("alertdialog").query()).toBeNull());
    await vi.waitFor(() => expect(page.getByRole("dialog").query()).toBeNull());
  } finally {
    stop();
  }
});
