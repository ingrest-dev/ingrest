import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { render } from "../../../test/render";
import CertSettingsSheet from "./CertSettingsSheet";

function Host() {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>
        open
      </button>
      <CertSettingsSheet open={open} onOpenChange={setOpen} />
    </>
  );
}

const sheet = () => document.querySelector<HTMLElement>('[data-slot="sheet-content"]');

beforeEach(() => {
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
    const body = url.pathname.endsWith("/certificates/settings")
      ? {
          email: "a@example.com",
          cas: [{ code: "zerossl", name: "ZeroSSL" }],
          eab: [],
          dns_servers: [],
          ca_roots: "",
        }
      : { items: [] };
    return new Response(JSON.stringify(body), {
      headers: { "Content-Type": "application/json" },
    });
  });
});
afterEach(() => vi.unstubAllGlobals());

describe("certificate settings sheet", () => {
  it("is a sheet; cancel drops edits and reopening shows the stored values", async () => {
    await using screen = await render(<Host />);
    for (let round = 0; round < 2; round++) {
      await screen.getByRole("button", { name: "open" }).click();
      const el = await vi.waitFor(() => {
        expect(sheet()).not.toBeNull();
        return sheet()!;
      });
      expect(document.querySelector('[data-slot="dialog-content"]')).toBeNull();
      const buttons = [...el.querySelectorAll<HTMLElement>('[data-slot="sheet-footer"] button')];
      expect(buttons.map((b) => b.textContent)).toEqual(["Cancel", "Save"]);
      expect(buttons.map((b) => b.offsetHeight)).toEqual([32, 32]);
      const email = screen.getByLabelText("Account email");
      await expect.element(email).toHaveValue("a@example.com");
      await email.fill("b@example.com");
      await screen.getByRole("button", { name: "Add EAB" }).click();
      await vi.waitFor(() => expect(el.querySelector("#eab-kid-0")).not.toBeNull());
      await screen.getByRole("button", { name: "Cancel" }).click();
      await vi.waitFor(() => expect(sheet()).toBeNull());
    }
    await screen.getByRole("button", { name: "open" }).click();
    await expect.element(screen.getByLabelText("Account email")).toHaveValue("a@example.com");
    expect(sheet()!.querySelector("#eab-kid-0")).toBeNull();
  });
});
