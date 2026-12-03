import { useState } from "react";
import { expect, it } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { render } from "../../test/render";
import { Sheet, SheetContent, SheetTitle } from "@/components/kit/sheet";
import { useViewFocus } from "./viewFocus";

function Form({ focus }: { focus: boolean }) {
  const ref = useViewFocus<HTMLFormElement>(focus);
  return (
    <form ref={ref}>
      <input aria-label="Name" />
      <input aria-label="Port" />
    </form>
  );
}

function Swap({ focus }: { focus: boolean }) {
  const [view, setView] = useState("list");
  return (
    <Sheet defaultOpen>
      <SheetContent>
        <SheetTitle>Views</SheetTitle>
        {view === "list" ? (
          <button type="button" onClick={() => setView("form")}>
            Edit
          </button>
        ) : (
          <Form focus={focus} />
        )}
      </SheetContent>
    </Sheet>
  );
}

const frames = (n: number) =>
  new Promise<void>((done) => {
    const step = (left: number) => (left ? requestAnimationFrame(() => step(left - 1)) : done());
    step(n);
  });

for (const width of [414, 1440])
  it(`a field focused as a view replaces the focused button stays focused at ${width} px`, async () => {
    await page.viewport(width, 900);
    await using screen = await render(<Swap focus />);
    const edit = screen.getByRole("button", { name: "Edit" });
    await expect.element(edit).toBeVisible();
    await frames(10);
    const port = new Promise<HTMLInputElement>((done) => {
      const obs = new MutationObserver(() => {
        const el = document.querySelector<HTMLInputElement>("input[aria-label=Port]");
        if (!el) return;
        obs.disconnect();
        el.focus();
        done(el);
      });
      obs.observe(document.body, { childList: true, subtree: true });
    });
    await edit.click();
    const el = await port;
    await frames(4);
    expect(el.form?.contains(document.activeElement)).toBe(true);
  });

it("opening a form view focuses its first field once the overlay settles", async () => {
  await using screen = await render(<Swap focus />);
  await screen.getByRole("button", { name: "Edit" }).click();
  await expect.poll(() => document.activeElement?.getAttribute("aria-label")).toBe("Name");
});
