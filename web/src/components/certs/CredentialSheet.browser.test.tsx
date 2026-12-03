import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { useEffect, useState } from "react";
import type { Credential } from "@/api/gen";
import { render } from "../../../test/render";
import CredentialSheet from "./CredentialSheet";

function respond(body: unknown) {
  return new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
}

const credential = (id: string, name: string): Credential => ({
  id,
  name,
  provider: "cloudflare",
  values: {},
  secrets_set: ["CLOUDFLARE_DNS_API_TOKEN"],
  zones: ["ingrest.com"],
  created_at: "2026-11-08T00:00:00Z",
  updated_at: "2026-11-08T00:00:00Z",
});

const one = credential("01a16e00-0000-7000-8000-0000000000c1", "cloudflare-ingrest");
const two = credential("01a16e00-0000-7000-8000-0000000000c2", "second");

let control: { set: (c: Credential | null, open: boolean) => void } = { set: () => {} };

function Host() {
  const [state, setState] = useState<{ c: Credential | null; open: boolean }>({
    c: null,
    open: false,
  });
  useEffect(() => {
    control = { set: (c, open) => setState({ c, open }) };
  }, []);
  return (
    <CredentialSheet
      credential={state.c}
      open={state.open}
      onOpenChange={(open) => setState((s) => ({ ...s, open }))}
    />
  );
}

function nameValue() {
  return (document.getElementById("dns-name") as HTMLInputElement | null)?.value;
}

beforeEach(() => {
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
    return respond({ items: [] });
  });
});
afterEach(() => {
  vi.unstubAllGlobals();
});

describe("credential sheet", () => {
  it("fills the form of the credential it opens with, every time", async () => {
    await using screen = await render(<Host />);
    await expect.element(screen.container).toBeInTheDocument();
    control.set(one, true);
    await expect.poll(nameValue).toBe("cloudflare-ingrest");
    control.set(one, false);
    await expect.poll(nameValue).toBeUndefined();
    control.set(two, true);
    await expect.poll(nameValue).toBe("second");
    control.set(two, false);
    await expect.poll(nameValue).toBeUndefined();
    control.set(null, true);
    await expect.element(screen.getByText("Cloudflare")).toBeVisible();
    expect(nameValue()).toBeUndefined();
  });
});
