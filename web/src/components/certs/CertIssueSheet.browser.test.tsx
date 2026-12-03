import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { userEvent, type Locator } from "vite-plus/test/browser";
import { useEffect, useState } from "react";
import { render } from "../../../test/render";
import CertIssueSheet from "./CertIssueSheet";

type Sent = { challenge?: string; dns_credential?: string; domains: string[] };
let sent: Sent[] = [];
let extra: ReturnType<typeof credential>[] = [];
let created: Record<string, unknown>[] = [];

function respond(body: unknown) {
  return new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
}

const credential = (id: string, name: string, zones: string[]) => ({
  id,
  name,
  provider: "cloudflare",
  values: {},
  secrets_set: ["CLOUDFLARE_DNS_API_TOKEN"],
  zones,
  created_at: "2026-11-08T00:00:00Z",
  updated_at: "2026-11-08T00:00:00Z",
});

async function press(locator: Locator) {
  await expect.element(locator).toBeInTheDocument();
  (locator.element() as HTMLElement).click();
}

function Opened() {
  const [open, setOpen] = useState(false);
  useEffect(() => {
    const id = setTimeout(() => setOpen(true));
    return () => clearTimeout(id);
  }, []);
  return <CertIssueSheet open={open} onOpenChange={setOpen} />;
}

beforeEach(() => {
  sent = [];
  extra = [];
  created = [];
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
    if (url.pathname.endsWith("/dns-providers"))
      return respond({
        items: [
          {
            code: "cloudflare",
            name: "Cloudflare",
            docs: "",
            fields: [{ key: "CLOUDFLARE_DNS_API_TOKEN", optional: false, secret: true }],
          },
        ],
      });
    if (input.method === "POST" && url.pathname.endsWith("/dns-credentials")) {
      const body = await input.json();
      created.push(body);
      const c = credential("c-new", body.name, ["ingrest.com"]);
      extra.push(c);
      return respond(c);
    }
    if (url.pathname.endsWith("/dns-credentials"))
      return respond({
        items: [
          credential("c-broad", "broad", ["ingrest.com"]),
          credential("c-narrow", "narrow", ["app.ingrest.com"]),
          ...extra,
        ],
      });
    if (input.method === "POST" && url.pathname.endsWith("/certificates")) {
      const body = await input.json();
      sent.push(body.spec);
      return new Response(JSON.stringify({ status: 422, detail: "held for the test" }), {
        status: 422,
        headers: { "Content-Type": "application/problem+json" },
      });
    }
    if (url.pathname.endsWith("/certificates/settings"))
      return respond({ email: "a@example.com", cas: [], eab: [], dns_servers: [], ca_roots: "" });
    return respond({ items: [] });
  });
});
afterEach(() => vi.unstubAllGlobals());

describe("certificate challenge from DNS zones", () => {
  it("follows the domains until the challenge is picked by hand", async () => {
    await using screen = await render(<Opened />);
    const input = screen.getByPlaceholder("example.com, *.example.com");
    await expect.element(input).toBeVisible();
    const steps: { domain: string; want: Partial<Sent>; manual?: string }[] = [
      { domain: "x.app.ingrest.com", want: { challenge: "dns", dns_credential: "c-narrow" } },
      { domain: "example.org", want: { challenge: "http", dns_credential: undefined } },
      { domain: "www.ingrest.com", want: { challenge: "dns", dns_credential: "c-broad" } },
      {
        domain: "a.ingrest.com",
        manual: "HTTP-01",
        want: { challenge: "http", dns_credential: undefined },
      },
      { domain: "b.app.ingrest.com", want: { challenge: "http", dns_credential: undefined } },
    ];
    let shown: string[] = [];
    for (const s of steps) {
      for (const d of shown) {
        await press(screen.getByRole("button", { name: d, exact: true }));
      }
      await userEvent.fill(screen.getByRole("textbox").first(), s.domain);
      await userEvent.keyboard("{Enter}");
      if (s.manual) await press(screen.getByText(s.manual, { exact: true }));
      await press(screen.getByRole("button", { name: "Issue" }));
      await expect.poll(() => sent.length).toBeGreaterThan(0);
      const last = sent[sent.length - 1]!;
      expect({
        step: s.domain,
        challenge: last.challenge,
        dns_credential: last.dns_credential,
      }).toEqual({
        step: s.domain,
        ...s.want,
      });
      shown = last.domains;
      sent = [];
    }
  });
});

function Host() {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>
        open
      </button>
      <CertIssueSheet open={open} onOpenChange={setOpen} />
    </>
  );
}

describe("certificate issue sheet", () => {
  it("is a sheet; cancel drops the edit and reopening starts blank", async () => {
    await using screen = await render(<Host />);
    const sheet = () => document.querySelector<HTMLElement>('[data-slot="sheet-content"]');
    for (let round = 0; round < 2; round++) {
      await screen.getByRole("button", { name: "open" }).click();
      const el = await vi.waitFor(() => {
        expect(sheet()).not.toBeNull();
        return sheet()!;
      });
      expect(document.querySelector('[data-slot="dialog-content"]')).toBeNull();
      const buttons = [...el.querySelectorAll<HTMLElement>('[data-slot="sheet-footer"] button')];
      expect(buttons.map((b) => b.textContent)).toEqual(["Cancel", "Issue"]);
      expect(buttons.map((b) => b.offsetHeight)).toEqual([32, 32]);
      const name = screen.getByLabelText("Name", { exact: true });
      await expect.element(name).toHaveValue("");
      await name.fill("changed");
      await expect.element(name).toHaveValue("changed");
      await screen.getByRole("button", { name: "Cancel" }).click();
      await vi.waitFor(() => expect(sheet()).toBeNull());
    }
  });
});

describe("connecting a DNS provider from the issue sheet", () => {
  it("opens as a view inside the sheet and picks the new credential", async () => {
    await using screen = await render(<Host />);
    const contents = () => document.querySelectorAll('[data-slot="sheet-content"]');
    const title = () =>
      document.querySelector('[data-slot="sheet-content"] [data-slot="sheet-title"]')?.textContent;
    const single = (want: string) => {
      expect(contents().length).toBe(1);
      expect(document.querySelector('[data-slot="dialog-content"]')).toBeNull();
      expect(title()).toBe(want);
    };
    await screen.getByRole("button", { name: "open" }).click();
    await userEvent.fill(screen.getByPlaceholder("example.com, *.example.com"), "www.ingrest.com");
    await userEvent.keyboard("{Enter}");
    const domain = screen.getByRole("button", { name: "www.ingrest.com", exact: true });
    await expect.element(domain).toBeInTheDocument();

    await press(screen.getByRole("button", { name: "Connect" }));
    await vi.waitFor(() => single("Connect a DNS provider"));
    await press(screen.getByTitle("Back"));
    await vi.waitFor(() => single("Issue a certificate"));
    await expect.element(domain).toBeInTheDocument();

    await press(screen.getByRole("button", { name: "Connect" }));
    await vi.waitFor(() => single("Connect a DNS provider"));
    await userEvent.keyboard("{Escape}");
    await vi.waitFor(() => single("Issue a certificate"));
    await expect.element(domain).toBeInTheDocument();

    await press(screen.getByRole("button", { name: "Connect" }));
    await press(screen.getByRole("button", { name: /Cloudflare/ }));
    await vi.waitFor(() => single("Cloudflare"));
    await press(screen.getByTitle("Back"));
    await vi.waitFor(() => single("Connect a DNS provider"));
    await press(screen.getByRole("button", { name: /Cloudflare/ }));
    await userEvent.fill(document.getElementById("dns-CLOUDFLARE_DNS_API_TOKEN")!, "tok");
    await userEvent.fill(screen.getByLabelText("Name", { exact: true }), "mine");
    await press(screen.getByRole("button", { name: "Save" }));
    await expect.poll(() => created.length).toBe(1);
    await vi.waitFor(() => single("Issue a certificate"));
    await expect.element(domain).toBeInTheDocument();
    await userEvent.fill(screen.getByRole("textbox").first(), "x.app.ingrest.com");
    await userEvent.keyboard("{Enter}");

    await press(screen.getByRole("button", { name: "Issue" }));
    await expect.poll(() => sent.length).toBe(1);
    expect({ c: sent[0]!.challenge, d: sent[0]!.dns_credential }).toEqual({ c: "dns", d: "c-new" });
  });
});
