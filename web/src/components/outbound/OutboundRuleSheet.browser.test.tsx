import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import { render } from "../../../test/render";
import { Button } from "@/components/ui/button";
import { tx } from "@/i18n";
import OutboundRuleSheet from "./OutboundRuleSheet";

function Harness() {
  const [open, setOpen] = useState(false);
  return (
    <>
      <Button
        type="button"
        onClick={() => {
          setOpen(true);
        }}
      >
        Open
      </Button>
      <OutboundRuleSheet open={open} onOpenChange={setOpen} workloads={[]} />
    </>
  );
}

beforeEach(() => {
  vi.stubGlobal(
    "fetch",
    async () =>
      new Response(JSON.stringify({ hits: [], conflict: false }), {
        headers: { "Content-Type": "application/json" },
      }),
  );
});
afterEach(() => {
  vi.unstubAllGlobals();
});

function expectFooter() {
  const buttons = [
    ...page.getByRole("dialog").element().querySelectorAll("[data-slot=sheet-footer] button"),
  ];
  expect(buttons.length).toBeGreaterThan(1);
  for (const b of buttons) expect(Math.round(b.getBoundingClientRect().height)).toBe(32);
}

describe("outbound rule sheet", () => {
  it("opens as a sheet, focuses the name and resets on reopen", async () => {
    await page.viewport(1440, 900);
    await using screen = await render(<Harness />);
    const open = screen.getByRole("button", { name: "Open" });
    await userEvent.click(open);
    const sheet = page.getByRole("dialog");
    await expect.element(sheet).toBeVisible();
    expect(sheet.element().getAttribute("data-slot")).toBe("sheet-content");
    expect(Math.round(sheet.element().getBoundingClientRect().width)).toBe(560);
    const name = page.getByLabelText(tx("outbound.rules.name"));
    await expect.element(name).toHaveFocus();
    expectFooter();
    await userEvent.fill(name, "ads.example.com");
    await userEvent.click(page.getByRole("button", { name: tx("outbound.rules.check") }));
    await expect.element(page.getByText(tx("outbound.rules.noHits"))).toBeVisible();
    await expect.element(page.getByRole("button", { name: tx("common.save") })).toBeVisible();
    expectFooter();
    await userEvent.click(page.getByRole("button", { name: tx("common.cancel") }));
    await expect.element(page.getByRole("dialog")).not.toBeInTheDocument();
    await userEvent.click(open);
    await expect.element(page.getByLabelText(tx("outbound.rules.name"))).toHaveValue("");
    await expect.element(page.getByText(tx("outbound.rules.noHits"))).not.toBeInTheDocument();
    await expect
      .element(page.getByRole("button", { name: tx("outbound.rules.check") }))
      .toBeDisabled();
    await userEvent.fill(page.getByLabelText(tx("outbound.rules.name")), "b.example.com");
    await expect
      .element(page.getByRole("button", { name: tx("outbound.rules.check") }))
      .toBeEnabled();
    expectFooter();
  });
});
