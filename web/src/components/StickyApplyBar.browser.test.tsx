import { afterEach, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import { Toaster } from "@/components/ui/toast";
import { notifySuccess } from "@/composables/feedback";
import { render } from "../../test/render";
import StickyApplyBar from "./StickyApplyBar";

afterEach(async () => {
  document.documentElement.classList.remove("dark");
  await page.viewport(414, 896);
});

for (const theme of ["light", "dark"])
  it(`keeps both actions readable on the inverted bar (${theme})`, async () => {
    if (theme === "dark") document.documentElement.classList.add("dark");
    const discard = vi.fn();
    const apply = vi.fn();
    await using screen = await render(
      <StickyApplyBar text="2 changes" action="Apply" onDiscard={discard} onApply={apply} />,
    );
    const applyBtn = screen.getByRole("button", { name: "Apply" });
    const discardBtn = screen.getByRole("button", { name: "Discard" });
    await expect.element(applyBtn).toBeVisible();
    const bar = (applyBtn.element() as HTMLElement).parentElement!;
    const barStyle = getComputedStyle(bar);
    const a = getComputedStyle(applyBtn.element());
    const d = getComputedStyle(discardBtn.element());
    expect(a.backgroundColor).toBe(barStyle.color);
    expect(a.color).toBe(barStyle.backgroundColor);
    expect(d.backgroundColor).toBe("rgba(0, 0, 0, 0)");
    expect(d.color).toBe(barStyle.color);
    expect(d.borderTopColor).not.toBe(barStyle.backgroundColor);
    await userEvent.click(discardBtn);
    await userEvent.click(applyBtn);
    expect([discard.mock.calls.length, apply.mock.calls.length]).toEqual([1, 1]);
  });

for (const [width, discardLabel] of [
  [1440, "Revert"],
  [900, "Revert"],
  [414, "Revert"],
  [414, "Put the previous rules back now"],
] as const)
  it(`a toast never covers the bar at ${width} px (${discardLabel})`, async () => {
    await page.viewport(width, 800);
    const apply = vi.fn();
    await using screen = await render(
      <div className="flex h-dvh flex-col overflow-auto">
        <div className="flex-1" />
        <StickyApplyBar
          text="Applied. Confirm access — 55 s"
          sub="Rules go back unless you confirm"
          action="Access works"
          discardLabel={discardLabel}
          progress={0.9}
          onApply={apply}
        />
        <Toaster />
      </div>,
    );
    notifySuccess("Applied. Confirm that you still have access.");
    const toast = page.getByText("Applied. Confirm that you still have access.");
    await expect.element(toast).toBeVisible();
    const button = screen.getByRole("button", { name: "Access works" });
    const bar = (button.element() as HTMLElement).parentElement!.getBoundingClientRect();
    const card = (toast.element() as HTMLElement).closest("[data-slot=toast]")!;
    await expect.poll(() => card.getBoundingClientRect().bottom).toBeLessThanOrEqual(bar.top);
    await userEvent.click(button);
    expect(apply).toHaveBeenCalledTimes(1);
  });

for (const width of [1440, 414])
  it(`toasts stay above the bar on a short page at ${width} px`, async () => {
    await page.viewport(width, 800);
    const apply = vi.fn();
    await using screen = await render(
      <div className="flex h-dvh flex-col overflow-auto">
        <div className="h-[420px] shrink-0" />
        <StickyApplyBar
          text="Applied. Confirm access — 55 s"
          action="Access works"
          discardLabel="Revert"
          onApply={apply}
        />
        <div className="flex-1" />
        <Toaster />
      </div>,
    );
    notifySuccess("Rules applied and confirmed");
    notifySuccess("Applied. Confirm that you still have access.");
    const button = screen.getByRole("button", { name: "Access works" });
    await expect.element(page.getByText("Rules applied and confirmed")).toBeInTheDocument();
    const bar = (button.element() as HTMLElement).parentElement!.getBoundingClientRect();
    expect(bar.bottom).toBeLessThan(window.innerHeight - 200);
    const cards = () => [...document.querySelectorAll("[data-slot=toast]")];
    await expect
      .poll(() => Math.max(...cards().map((c) => c.getBoundingClientRect().bottom)))
      .toBeLessThanOrEqual(bar.top);
    await userEvent.hover(page.getByText("Applied. Confirm that you still have access."));
    await expect
      .poll(() => Math.max(...cards().map((c) => c.getBoundingClientRect().bottom)))
      .toBeLessThanOrEqual(bar.top);
    await userEvent.click(button);
    expect(apply).toHaveBeenCalledTimes(1);
  });
