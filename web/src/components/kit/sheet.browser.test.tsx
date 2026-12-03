import { useState } from "react";
import { afterEach, describe, expect, it } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import { render } from "../../../test/render";
import { swipe } from "../../../test/swipe";
import { Sheet, SheetContent, SheetFooter, SheetHeader, SheetTitle, SheetTrigger } from "./sheet";
import { Tabs, TabsList, TabsTrigger } from "./tabs";

function Detail({ size }: { size?: "sm" | "md" | "lg" | "xl" }) {
  return (
    <Sheet>
      <SheetTrigger>Open</SheetTrigger>
      <SheetContent size={size}>
        <SheetHeader>
          <SheetTitle>Detail</SheetTitle>
        </SheetHeader>
        <Tabs defaultValue="a">
          <TabsList variant="line">
            <TabsTrigger value="a">Overview</TabsTrigger>
            <TabsTrigger value="b">Logs</TabsTrigger>
          </TabsList>
        </Tabs>
      </SheetContent>
    </Sheet>
  );
}

describe("kit Sheet", () => {
  for (const [size, width] of [
    [undefined, 560],
    ["md", 640],
    ["lg", 760],
    ["xl", 920],
  ] as const) {
    it(`is ${width}px wide with size ${size ?? "default"}`, async () => {
      await page.viewport(1440, 900);
      await using screen = await render(<Detail size={size} />);
      await userEvent.click(screen.getByRole("button", { name: "Open" }));
      const dialog = page.getByRole("dialog");
      await expect.element(dialog).toBeVisible();
      expect(Math.round(dialog.element().getBoundingClientRect().width)).toBe(width);
    });
  }

  for (const [w, h] of [
    [400, 800],
    [360, 700],
    [639, 900],
  ] as const) {
    it(`fills a ${w}px phone screen with every size`, async () => {
      await page.viewport(w, h);
      try {
        for (const size of [undefined, "md", "lg", "xl"] as const) {
          await using screen = await render(<Detail size={size} />);
          await userEvent.click(screen.getByRole("button", { name: "Open" }));
          const dialog = page.getByRole("dialog");
          await expect.element(dialog).toBeVisible();
          await expect
            .poll(() => Math.round(dialog.element().getBoundingClientRect().width))
            .toBe(w);
          await expect
            .poll(() => Math.round(dialog.element().getBoundingClientRect().left))
            .toBe(0);
        }
      } finally {
        await page.viewport(1440, 900);
      }
    });
  }

  it("focuses the sheet itself when opened with the mouse", async () => {
    await using screen = await render(<Detail />);
    await userEvent.click(screen.getByRole("button", { name: "Open" }));
    await expect.element(page.getByRole("dialog")).toHaveFocus();
  });

  it("draws the line under line tabs across the list content", async () => {
    await using screen = await render(<Detail />);
    await userEvent.click(screen.getByRole("button", { name: "Open" }));
    const list = page.getByRole("tablist").element();
    const style = getComputedStyle(list);
    expect(style.backgroundImage).toContain("linear-gradient");
    const box = list.getBoundingClientRect();
    const parent = list.parentElement!.getBoundingClientRect();
    expect(box.right).toBe(parent.right);
    expect(style.backgroundSize).toBe(`calc(100% - ${style.paddingLeft}) 1px`);
    expect(style.backgroundPosition).toBe("100% 100%");
  });
});

function Guarded({ allow }: { allow: boolean }) {
  const [open, setOpen] = useState(false);
  const [asked, setAsked] = useState(0);
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>
        Open
      </button>
      <span data-testid="asked">{asked}</span>
      <Sheet
        open={open}
        onOpenChange={(next) => {
          if (next || allow) setOpen(next);
          else setAsked((n) => n + 1);
        }}
      >
        <SheetContent>
          <SheetHeader>
            <SheetTitle>Edit</SheetTitle>
          </SheetHeader>
          <div className="flex-1" />
          <SheetFooter>
            <button type="button">Save</button>
          </SheetFooter>
        </SheetContent>
      </Sheet>
    </>
  );
}

const popup = () => document.querySelector<HTMLElement>('[data-slot="sheet-content"]');
const settled = async (top: number) =>
  expect.poll(() => Math.round(popup()?.getBoundingClientRect().top ?? -1)).toBe(top);
async function swipeDown() {
  await expect
    .poll(() => {
      const el = popup();
      return !!el && !el.hasAttribute("data-starting-style") && el.getAnimations().length === 0;
    })
    .toBe(true);
  await swipe(document.querySelector('[data-slot="drawer-swipe-handle"]')!, 600);
}

describe("kit Sheet on a phone", () => {
  afterEach(() => page.viewport(1440, 900));

  it("opens from the bottom and a swipe down closes it, again and again", async () => {
    await page.viewport(400, 800);
    await using screen = await render(<Guarded allow />);
    for (let round = 0; round < 2; round++) {
      await screen.getByRole("button", { name: "Open" }).click();
      await expect.element(page.getByRole("dialog")).toBeVisible();
      expect(popup()!.dataset.swipeDirection).toBe("down");
      await settled(40);
      expect(Math.round(popup()!.getBoundingClientRect().bottom)).toBe(800);
      const footer = document.querySelector('[data-slot="sheet-footer"]')!.getBoundingClientRect();
      expect(Math.round(footer.bottom)).toBeLessThanOrEqual(800);
      await swipeDown();
      await expect
        .poll(() => document.querySelector("[role=dialog]"), { timeout: 4000 })
        .toBeNull();
    }
  });

  it("a refused swipe leaves the sheet open in place, like a refused Esc", async () => {
    await page.viewport(400, 800);
    await using screen = await render(<Guarded allow={false} />);
    await screen.getByRole("button", { name: "Open" }).click();
    await settled(40);
    await swipeDown();
    await expect.element(screen.getByTestId("asked")).toHaveTextContent("1");
    await settled(40);
    await userEvent.keyboard("{Escape}");
    await expect.element(screen.getByTestId("asked")).toHaveTextContent("2");
    await expect.element(page.getByRole("dialog")).toBeVisible();
  });

  it("keeps its kind while open and follows the screen on the next open", async () => {
    await page.viewport(400, 800);
    await using screen = await render(<Guarded allow />);
    await screen.getByRole("button", { name: "Open" }).click();
    await settled(40);
    await page.viewport(1000, 800);
    await expect.element(page.getByRole("dialog")).toBeVisible();
    expect(popup()!.dataset.swipeDirection).toBe("down");
    await userEvent.keyboard("{Escape}");
    await expect.element(page.getByRole("dialog")).not.toBeInTheDocument();
    await screen.getByRole("button", { name: "Open" }).click();
    await expect.element(page.getByRole("dialog")).toBeVisible();
    expect(popup()!.dataset.side).toBe("right");
    expect(popup()!.dataset.swipeDirection).toBeUndefined();
  });
});
