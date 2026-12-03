import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import type { Certificate } from "@/api/gen";
import { render } from "../../../test/render";
import CertUploadSheet from "./CertUploadSheet";

const cert = { id: "c1", name: "corp", spec: { deploy: {} } } as unknown as Certificate;

function Host({ certificate }: { certificate?: Certificate }) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>
        open
      </button>
      <CertUploadSheet open={open} onOpenChange={setOpen} certificate={certificate} />
    </>
  );
}

const sheet = () => document.querySelector<HTMLElement>('[data-slot="sheet-content"]');

beforeEach(() => {
  vi.stubGlobal(
    "fetch",
    async () =>
      new Response(JSON.stringify({ items: [] }), {
        headers: { "Content-Type": "application/json" },
      }),
  );
});
afterEach(() => vi.unstubAllGlobals());

describe("certificate upload sheet", () => {
  it.each([
    ["upload", undefined, ["Cancel", "Upload"]],
    ["replace", cert, ["Cancel", "Save"]],
  ])("%s: is a sheet; cancel drops the edit", async (_, c, labels) => {
    await using screen = await render(<Host certificate={c} />);
    for (let round = 0; round < 2; round++) {
      await screen.getByRole("button", { name: "open" }).click();
      const el = await vi.waitFor(() => {
        expect(sheet()).not.toBeNull();
        return sheet()!;
      });
      expect(document.querySelector('[data-slot="dialog-content"]')).toBeNull();
      const buttons = [...el.querySelectorAll<HTMLElement>('[data-slot="sheet-footer"] button')];
      expect(buttons.map((b) => b.textContent)).toEqual(labels);
      expect(buttons.map((b) => b.offsetHeight)).toEqual([32, 32]);
      const pem = el.querySelector<HTMLTextAreaElement>("#cu-certificate")!;
      expect(pem.value).toBe("");
      await screen.getByPlaceholder("-----BEGIN CERTIFICATE-----").fill("-----BEGIN");
      expect(pem.value).toBe("-----BEGIN");
      await screen.getByRole("button", { name: "Cancel" }).click();
      await vi.waitFor(() => expect(sheet()).toBeNull());
    }
  });
});

describe("certificate upload sheet on a phone", () => {
  it("keeps labels on one line and file buttons inside the sheet", async () => {
    await page.viewport(360, 760);
    try {
      await using screen = await render(<Host />);
      await screen.getByRole("button", { name: "open" }).click();
      await expect.element(screen.getByText("Private key", { exact: true })).toBeVisible();
      const check = () => {
        const box = sheet()!.getBoundingClientRect();
        for (const input of sheet()!.querySelectorAll<HTMLInputElement>("input[type=file]")) {
          const button = input.closest("label")!;
          const label = button.parentElement!.querySelector("[data-slot=field-label]")!;
          const lh = parseFloat(getComputedStyle(label).lineHeight);
          expect(label.getBoundingClientRect().height).toBeLessThan(lh * 1.5);
          expect(button.getBoundingClientRect().right).toBeLessThanOrEqual(box.right - 15);
          expect(button.getBoundingClientRect().left).toBeGreaterThanOrEqual(box.left + 15);
        }
      };
      await vi.waitFor(check);
      const name = `${"wildcard-example-production-".repeat(3)}fullchain.pem`;
      const input = sheet()!.querySelector<HTMLInputElement>("input[type=file]")!;
      await userEvent.upload(input, new File(["-----BEGIN CERTIFICATE-----"], name));
      await expect.element(screen.getByText(name)).toBeInTheDocument();
      await vi.waitFor(check);
    } finally {
      await page.viewport(1440, 900);
    }
  });
});
