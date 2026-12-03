import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import { render } from "../../../test/render";
import { Button } from "@/components/ui/button";
import { tx } from "@/i18n";
import CleanupDialog from "./CleanupDialog";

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
      <CleanupDialog open={open} onOpenChange={setOpen} />
    </>
  );
}

beforeEach(() => {
  vi.stubGlobal(
    "fetch",
    async () =>
      new Response(
        JSON.stringify({
          tasks: [
            { key: "web_logs", count: 3, size: 4096, items: [] },
            { key: "trash", count: 1, size: 2048, items: [] },
          ],
        }),
        { headers: { "Content-Type": "application/json" } },
      ),
  );
});
afterEach(() => {
  vi.unstubAllGlobals();
});

async function expectFooter() {
  await expect
    .poll(() =>
      [
        ...page.getByRole("dialog").element().querySelectorAll("[data-slot=dialog-footer] button"),
      ].map((b) => Math.round(b.getBoundingClientRect().height)),
    )
    .toEqual([32, 32]);
}

describe("cleanup dialog", () => {
  it("opens as a dialog and keeps the picked tasks across reopen", async () => {
    await page.viewport(1440, 900);
    await using screen = await render(<Harness />);
    const open = screen.getByRole("button", { name: "Open" });
    await userEvent.click(open);
    const dialog = page.getByRole("dialog");
    await expect.element(dialog).toBeVisible();
    expect(dialog.element().getAttribute("data-slot")).toBe("dialog-content");
    const logs = page.getByRole("checkbox", { name: tx("disk.tasks.web_logs.title") });
    const trash = page.getByRole("checkbox", { name: tx("disk.tasks.trash.title") });
    await expect.element(logs).toBeChecked();
    await expect.element(trash).not.toBeChecked();
    await expectFooter();
    await userEvent.click(trash);
    await expect.element(trash).toBeChecked();
    await userEvent.click(page.getByRole("button", { name: tx("common.cancel") }));
    await expect.element(page.getByRole("dialog")).not.toBeInTheDocument();
    await userEvent.click(open);
    await expect
      .element(page.getByRole("checkbox", { name: tx("disk.tasks.trash.title") }))
      .toBeChecked();
    await userEvent.click(page.getByRole("checkbox", { name: tx("disk.tasks.web_logs.title") }));
    await userEvent.click(page.getByRole("checkbox", { name: tx("disk.tasks.trash.title") }));
    await expect
      .element(page.getByRole("button", { name: tx("disk.cleanNothing") }))
      .toBeDisabled();
    await expectFooter();
  });
});
