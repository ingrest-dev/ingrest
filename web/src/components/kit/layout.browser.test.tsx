import { describe, expect, it } from "vite-plus/test";
import { Box } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Sheet, SheetContent, SheetFooter, SheetTitle } from "@/components/kit/sheet";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { Tabs, TabsList, TabsTrigger } from "@/components/kit/tabs";
import { render } from "../../../test/render";

describe("kit layout", () => {
  it("pads the table edges unless a cell sets its own padding", async () => {
    await using screen = await render(
      <Table>
        <TableBody>
          <TableRow>
            <TableCell>a</TableCell>
            <TableCell>b</TableCell>
            <TableCell>c</TableCell>
          </TableRow>
          <TableRow>
            <TableCell className="pl-3.5">a</TableCell>
            <TableCell>b</TableCell>
            <TableCell className="pr-3">c</TableCell>
          </TableRow>
        </TableBody>
      </Table>,
    );
    const pad = (row: number, col: number, side: "Left" | "Right") =>
      getComputedStyle(screen.container.querySelectorAll("tr")[row]!.children[col]!)[
        `padding${side}`
      ];
    expect([pad(0, 0, "Left"), pad(0, 1, "Left"), pad(0, 2, "Right")]).toEqual([
      "16px",
      "8px",
      "16px",
    ]);
    expect([pad(1, 0, "Left"), pad(1, 2, "Right")]).toEqual(["14px", "12px"]);
  });

  it("puts sheet footer buttons side by side", async () => {
    await using screen = await render(
      <Sheet open>
        <SheetContent>
          <SheetTitle>Settings</SheetTitle>
          <SheetFooter>
            <Button variant="outline">Cancel</Button>
            <Button>Save</Button>
          </SheetFooter>
        </SheetContent>
      </Sheet>,
    );
    const [cancel, save] = [
      screen.getByRole("button", { name: "Cancel" }).element(),
      screen.getByRole("button", { name: "Save" }).element(),
    ].map((e) => e.getBoundingClientRect());
    expect(cancel!.top).toBe(save!.top);
    expect(cancel!.right).toBeLessThan(save!.left);
  });

  it("lines up line tabs with the content column and bleeds only to the left", async () => {
    await using screen = await render(
      <div data-testid="box" className="w-[320px] px-4">
        <Tabs value="a">
          <TabsList variant="line">
            <TabsTrigger value="a">Overview</TabsTrigger>
            <TabsTrigger value="b">Logs</TabsTrigger>
          </TabsList>
        </Tabs>
      </div>,
    );
    const box = screen.getByTestId("box").element().getBoundingClientRect();
    const list = screen.container.querySelector<HTMLElement>("[data-slot=tabs-list]")!;
    const r = list.getBoundingClientRect();
    const style = getComputedStyle(list);
    expect([r.left + parseFloat(style.paddingLeft), r.right]).toEqual([
      box.left + 16,
      box.right - 16,
    ]);
    expect(r.left).toBeLessThan(box.left + 16);
    expect(document.documentElement.scrollWidth).toBeLessThanOrEqual(innerWidth);
  });

  it("draws the active line tab mark on the list border", async () => {
    await using screen = await render(
      <div className="flex h-40 flex-col">
        <Tabs value="a" className="shrink-0">
          <TabsList variant="line">
            <TabsTrigger value="a">
              <Box />
              Containers
            </TabsTrigger>
            <TabsTrigger value="b">
              <Box />
              Stacks
            </TabsTrigger>
          </TabsList>
        </Tabs>
      </div>,
    );
    const tabs = screen.container.querySelector("[data-slot=tabs-list]")!;
    const list = tabs.getBoundingClientRect();
    const tab = screen.container.querySelector("[data-active]")!;
    const mark = getComputedStyle(tab, "::after");
    const border = parseFloat(getComputedStyle(tab).borderBottomWidth);
    const bottom = tab.getBoundingClientRect().bottom - border - parseFloat(mark.bottom);
    expect(bottom).toBe(list.bottom);
    expect(Number.isInteger(bottom - parseFloat(mark.height))).toBe(true);
    const box = tab.getBoundingClientRect();
    const icon = tab.querySelector("svg")!.getBoundingClientRect();
    const start = list.left + parseFloat(getComputedStyle(tabs).paddingLeft);
    expect([box.left + parseFloat(mark.left), icon.left]).toEqual([start, start]);
  });

  it("keeps the table header quiet", async () => {
    await using screen = await render(
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead>Name</TableHead>
          </TableRow>
        </TableHeader>
      </Table>,
    );
    const th = screen.container.querySelector("th")!;
    const head = getComputedStyle(screen.container.querySelector("thead")!);
    expect([getComputedStyle(th).fontSize, th.getBoundingClientRect().height]).toEqual([
      "12px",
      36,
    ]);
    expect(head.backgroundColor).not.toBe("rgba(0, 0, 0, 0)");
  });
});
