import { afterEach, expect, it } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { Cog, Server } from "lucide-react";
import { findProblems } from "../../../e2e/checks";
import SideTabs from "@/components/SideTabs";
import { render } from "../../../test/render";
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "./dialog";
import { Sheet, SheetContent, SheetHeader, SheetTitle } from "./sheet";
import { Table, TableBody, TableCell, TableRow } from "./table";
import { Tabs, TabsList, TabsTrigger } from "./tabs";

afterEach(() => page.viewport(1440, 900));

const clipped = () => findProblems().filter((p) => p.startsWith("focus ring"));

const settled = () =>
  expect
    .poll(
      () =>
        document
          .getAnimations()
          .filter(
            (a) =>
              a.playState === "running" &&
              a.timeline === document.timeline &&
              a.effect?.getTiming().iterations !== Infinity,
          ).length,
    )
    .toBe(0);

for (const width of [1440, 414]) {
  it(`keeps line tab rings whole at ${width} px`, async () => {
    await page.viewport(width, 900);
    await using screen = await render(
      <Tabs value="a">
        <TabsList variant="line">
          {Array.from({ length: 12 }, (_, i) => (
            <TabsTrigger key={i} value={i ? `t${i}` : "a"}>
              Section {i}
            </TabsTrigger>
          ))}
        </TabsList>
      </Tabs>,
    );
    await expect.element(screen.getByRole("tab", { name: "Section 0" })).toBeVisible();
    expect(clipped()).toEqual([]);
    const list = screen.container.querySelector<HTMLElement>("[data-slot=tabs-list]")!;
    list.scrollLeft = list.scrollWidth;
    expect(clipped()).toEqual([]);
  });

  it(`keeps side tab rings whole at ${width} px`, async () => {
    await page.viewport(width, 900);
    await using screen = await render(
      <SideTabs
        value="a"
        items={[
          { value: "a", label: "Overview", icon: Server },
          { value: "b", label: "Settings", icon: Cog },
          { value: "c", label: "History", icon: Cog },
        ]}
      />,
    );
    await expect.element(screen.getByRole("tab", { name: "Overview" })).toBeVisible();
    expect(clipped()).toEqual([]);
  });

  it(`keeps a clickable table row ring whole at ${width} px`, async () => {
    await page.viewport(width, 900);
    await using screen = await render(
      <Table>
        <TableBody>
          <TableRow tabIndex={0}>
            <TableCell>site.example</TableCell>
            <TableCell>running</TableCell>
          </TableRow>
        </TableBody>
      </Table>,
    );
    await expect.element(screen.getByText("site.example")).toBeVisible();
    expect(clipped()).toEqual([]);
  });

  it(`keeps field rings whole in a long dialog at ${width} px`, async () => {
    await page.viewport(width, 700);
    await using screen = await render(
      <Dialog open>
        <DialogContent className="sm:max-w-[640px]">
          <DialogTitle>Apply</DialogTitle>
          <div className="h-[900px]">diff</div>
          <input aria-label="Note" className="h-8 border focus-visible:ring-3" />
        </DialogContent>
      </Dialog>,
    );
    await expect.element(screen.getByText("diff")).toBeVisible();
    await settled();
    const popup = document.querySelector<HTMLElement>("[data-slot=dialog-content]")!;
    expect(popup.getBoundingClientRect().bottom).toBeLessThanOrEqual(700);
    expect(clipped()).toEqual([]);
    const note = screen.getByRole("textbox", { name: "Note" });
    note.element().focus();
    await expect.element(note).toHaveFocus();
    await settled();
    expect(clipped()).toEqual([]);
  });

  it(`keeps the ring of a scrolling table whole inside a card at ${width} px`, async () => {
    await page.viewport(width, 900);
    await using screen = await render(
      <div className="w-[320px] overflow-hidden rounded-xl border">
        <Table>
          <TableBody>
            <TableRow>
              {Array.from({ length: 8 }, (_, i) => (
                <TableCell key={i} className="whitespace-nowrap">
                  column value {i}
                </TableCell>
              ))}
            </TableRow>
          </TableBody>
        </Table>
      </div>,
    );
    await expect.element(screen.getByText("column value 0")).toBeVisible();
    const box = document.querySelector<HTMLElement>("[data-slot=table-container]")!;
    await expect.poll(() => box.tabIndex).toBe(0);
    expect(clipped()).toEqual([]);
    box.scrollLeft = 37;
    expect(clipped()).toEqual([]);
  });

  it(`keeps the sheet close button whole and level with the title at ${width} px`, async () => {
    await page.viewport(width, 900);
    await using screen = await render(
      <Sheet open>
        <SheetContent>
          <SheetHeader>
            <SheetTitle>Log rotation</SheetTitle>
          </SheetHeader>
        </SheetContent>
      </Sheet>,
    );
    await expect.element(screen.getByText("Log rotation")).toBeVisible();
    await settled();
    expect(clipped()).toEqual([]);
    const close = document.querySelector("[data-slot=sheet-close]")!.getBoundingClientRect();
    const title = screen.getByText("Log rotation").element().getBoundingClientRect();
    const mid = (r: DOMRect) => (r.top + r.bottom) / 2;
    expect(Math.abs(mid(close) - mid(title))).toBeLessThanOrEqual(2);
  });

  it(`does not blame the card for a link scrolled to the edge of its table at ${width} px`, async () => {
    await page.viewport(width, 900);
    await using screen = await render(
      <div className="w-[320px] overflow-hidden rounded-xl border">
        <Table>
          <TableBody>
            <TableRow>
              {Array.from({ length: 8 }, (_, i) => (
                <TableCell key={i} className="whitespace-nowrap">
                  <a href="#x" className="inline-block w-32 focus-visible:ring-3">
                    link {i}
                  </a>
                </TableCell>
              ))}
            </TableRow>
          </TableBody>
        </Table>
      </div>,
    );
    await expect.element(screen.getByText("link 3")).toBeVisible();
    const box = document.querySelector<HTMLElement>("[data-slot=table-container]")!;
    const link = screen.getByText("link 3").element().getBoundingClientRect();
    box.scrollLeft += link.left - box.getBoundingClientRect().left - 1;
    const gap =
      screen.getByText("link 3").element().getBoundingClientRect().left -
      box.getBoundingClientRect().left;
    expect(gap).toBeGreaterThanOrEqual(0);
    expect(gap).toBeLessThan(3);
    expect(clipped()).toEqual([]);
  });
}

it("flags a ring clipped at the scroll start despite scroll padding", async () => {
  await using screen = await render(
    <div className="flex w-40 scroll-px-1 overflow-x-auto">
      {Array.from({ length: 8 }, (_, i) => (
        <button key={i} className="shrink-0 px-2 focus-visible:ring-3">
          Item {i}
        </button>
      ))}
    </div>,
  );
  await expect.element(screen.getByRole("button", { name: "Item 0" })).toBeVisible();
  expect(clipped().some((p) => p.includes("(left") && p.includes("Item 0"))).toBe(true);
});

it("still flags an outer box that clips a ring inside a wider scroll box", async () => {
  await using screen = await render(
    <div className="w-40 overflow-hidden">
      <div className="flex w-60 scroll-px-1 overflow-x-auto py-1">
        <div className="w-[108px] shrink-0" />
        <button className="w-[50px] shrink-0 focus-visible:ring-3">Edge</button>
        <div className="w-[300px] shrink-0" />
      </div>
    </div>,
  );
  await expect.element(screen.getByRole("button", { name: "Edge" })).toBeInTheDocument();
  expect(clipped().some((p) => p.includes("(right") && p.includes("Edge"))).toBe(true);
});

it("keeps the close button and the footer of a tall dialog on screen while its body scrolls", async () => {
  await page.viewport(1440, 700);
  await using screen = await render(
    <Dialog open>
      <DialogContent className="sm:max-w-[640px]">
        <DialogHeader>
          <DialogTitle>Apply</DialogTitle>
        </DialogHeader>
        <div className="h-[900px]">diff</div>
        <input aria-label="Note" className="h-8 border focus-visible:ring-3" />
        <DialogFooter>
          <button type="button">Apply</button>
        </DialogFooter>
      </DialogContent>
    </Dialog>,
  );
  await expect.element(screen.getByText("diff")).toBeVisible();
  await settled();
  const body = document.querySelector<HTMLElement>("[data-slot=dialog-body]")!;
  body.scrollTop = body.scrollHeight;
  const inView = (el: Element) => {
    const r = el.getBoundingClientRect();
    return r.top >= 0 && r.bottom <= 700;
  };
  expect(inView(document.querySelector("[data-slot=dialog-close]")!)).toBe(true);
  expect(inView(screen.getByRole("button", { name: "Apply" }).element())).toBe(true);
  expect(inView(screen.getByRole("textbox", { name: "Note" }).element())).toBe(true);
  expect(clipped()).toEqual([]);
});
