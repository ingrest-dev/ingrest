import { useState } from "react";
import { afterEach, expect, it } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import { Button } from "@/components/ui/button";
import { render } from "../../../test/render";
import { swipe } from "../../../test/swipe";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "./dialog";
import { Sheet, SheetContent, SheetTitle } from "./sheet";

afterEach(() => page.viewport(1440, 900));

function Host() {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>
        Open
      </button>
      <Dialog open={open} onOpenChange={setOpen}>
        <DialogContent className="sm:max-w-[620px]">
          <DialogHeader>
            <DialogTitle>Rename</DialogTitle>
            <DialogDescription>Pick a new name.</DialogDescription>
          </DialogHeader>
          <input aria-label="Name" />
          <DialogFooter>
            <Button variant="outline" onClick={() => setOpen(false)}>
              Cancel
            </Button>
            <Button>Save</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  );
}

const popup = () => document.querySelector<HTMLElement>('[data-slot="dialog-content"]')!;

it("is a content-high bottom sheet on a phone that a swipe closes", async () => {
  await page.viewport(400, 800);
  await using screen = await render(<Host />);
  for (let round = 0; round < 2; round++) {
    await screen.getByRole("button", { name: "Open" }).click();
    await expect.element(page.getByRole("dialog")).toBeVisible();
    expect(popup().dataset.swipeDirection).toBe("down");
    await expect.poll(() => Math.round(popup().getBoundingClientRect().bottom)).toBe(800);
    const box = popup().getBoundingClientRect();
    expect([Math.round(box.left), Math.round(box.width)]).toEqual([0, 400]);
    expect(box.height).toBeLessThan(400);
    const save = screen.getByRole("button", { name: "Save" }).element().getBoundingClientRect();
    expect(save.bottom).toBeLessThanOrEqual(800);
    await expect
      .poll(
        () => !popup().hasAttribute("data-starting-style") && popup().getAnimations().length === 0,
      )
      .toBe(true);
    await swipe(document.querySelector('[data-slot="drawer-swipe-handle"]')!, 300);
    await expect.poll(() => document.querySelector("[role=dialog]"), { timeout: 4000 }).toBeNull();
  }
});

it("stays a centered dialog on a desktop", async () => {
  await page.viewport(1440, 900);
  await using screen = await render(<Host />);
  await screen.getByRole("button", { name: "Open" }).click();
  await expect.element(page.getByRole("dialog")).toBeVisible();
  expect(popup().dataset.swipeDirection).toBeUndefined();
  await expect.poll(() => Math.round(popup().getBoundingClientRect().width)).toBe(620);
  const box = popup().getBoundingClientRect();
  expect(Math.abs(box.left + box.width / 2 - 720)).toBeLessThan(2);
  await userEvent.keyboard("{Escape}");
  await expect.element(page.getByRole("dialog")).not.toBeInTheDocument();
});

function Layers({ first }: { first: "sheet" | "dialog" }) {
  const [sheet, setSheet] = useState(first === "sheet");
  const [dialog, setDialog] = useState(first === "dialog");
  return (
    <>
      <button type="button" data-testid="open-sheet" onClick={() => setSheet(true)}>
        Open sheet
      </button>
      <Sheet open={sheet} onOpenChange={setSheet}>
        <SheetContent>
          <SheetTitle>Sheet</SheetTitle>
          <div className="h-[600px]">sheet body</div>
          <button type="button" onClick={() => setDialog(true)}>
            Ask
          </button>
        </SheetContent>
      </Sheet>
      <Dialog open={dialog} onOpenChange={setDialog}>
        <DialogContent top>
          <DialogTitle>Confirm</DialogTitle>
          <div className="h-[200px]">top body</div>
        </DialogContent>
      </Dialog>
    </>
  );
}

for (const width of [414, 1440])
  for (const first of ["sheet", "dialog"] as const)
    it(`a top dialog stays above a sheet opened ${first === "sheet" ? "before" : "after"} it at ${width} px`, async () => {
      await page.viewport(width, 900);
      await using screen = await render(<Layers first={first} />);
      if (first === "sheet") {
        await expect.element(screen.getByText("sheet body")).toBeVisible();
        await screen.getByRole("button", { name: "Ask" }).click();
      } else {
        await expect.element(screen.getByText("top body")).toBeVisible();
        document.querySelector<HTMLElement>("[data-testid=open-sheet]")!.click();
        await expect.element(screen.getByText("sheet body")).toBeInTheDocument();
      }
      const body = screen.getByText("top body");
      await expect.element(body).toBeVisible();
      await expect
        .poll(() => {
          const r = body.element().getBoundingClientRect();
          return document.elementFromPoint(r.left + 5, r.top + 5)?.textContent;
        })
        .toBe("top body");
    });

function Review() {
  const [lines, setLines] = useState<string[] | null>(null);
  return (
    <>
      <button
        type="button"
        onClick={() => setLines(Array.from({ length: 12 }, (_, i) => `line ${i}`))}
      >
        Review
      </button>
      <Dialog open={!!lines} onOpenChange={(v) => !v && setLines(null)}>
        <DialogContent>
          <DialogTitle>Changes</DialogTitle>
          {lines?.map((l) => (
            <p key={l}>{l}</p>
          ))}
          <DialogFooter>
            <Button variant="outline" onClick={() => setLines(null)}>
              Cancel
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  );
}

it("closes a phone sheet promptly when its content is cleared on close", async () => {
  await page.viewport(414, 860);
  await using screen = await render(<Review />);
  const dialog = () => document.querySelector("[role=dialog]");
  for (let round = 0; round < 6; round++) {
    await screen.getByRole("button", { name: "Review" }).click();
    await expect.poll(() => dialog()?.getAnimations().length).toBe(0);
    await screen.getByRole("button", { name: "Cancel" }).click();
    expect(dialog()?.textContent).toContain("line 11");
    const start = performance.now();
    await expect.poll(() => dialog(), { interval: 20 }).toBeNull();
    expect([round, performance.now() - start < 1500]).toEqual([round, true]);
  }
});

it("scrolls the body instead of squeezing its scroll boxes and keeps the header mounted as body parts come and go", async () => {
  await page.viewport(1440, 600);
  function Steps() {
    const [extra, setExtra] = useState(false);
    return (
      <Dialog open>
        <DialogContent className="sm:max-w-[620px]">
          <DialogHeader>
            <DialogTitle>Updates</DialogTitle>
            <input aria-label="Filter" />
          </DialogHeader>
          {extra && <div className="h-[400px]">log</div>}
          <div data-testid="list" className="h-[300px] overflow-auto">
            list
          </div>
          <DialogFooter>
            <Button onClick={() => setExtra((v) => !v)}>Toggle</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    );
  }
  await using screen = await render(<Steps />);
  const filter = screen.getByRole("textbox", { name: "Filter" });
  await filter.fill("abc");
  const header = filter.element();
  for (let round = 0; round < 3; round++) {
    await screen.getByRole("button", { name: "Toggle" }).click();
    expect(screen.getByRole("textbox", { name: "Filter" }).element()).toBe(header);
    expect((header as HTMLInputElement).value).toBe("abc");
    expect(screen.getByTestId("list").element().getBoundingClientRect().height).toBe(300);
    expect(popup().getBoundingClientRect().bottom).toBeLessThanOrEqual(600);
  }
});

it("keeps the header mounted when the whole body or the footer comes and goes", async () => {
  await page.viewport(1440, 900);
  function Steps() {
    const [body, setBody] = useState(true);
    const [foot, setFoot] = useState(true);
    return (
      <Dialog open>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Steps</DialogTitle>
            <input aria-label="Filter" />
            <button type="button" onClick={() => setBody((v) => !v)}>
              Body
            </button>
            <button type="button" onClick={() => setFoot((v) => !v)}>
              Foot
            </button>
          </DialogHeader>
          {body && <p>body</p>}
          {foot && <DialogFooter>footer</DialogFooter>}
        </DialogContent>
      </Dialog>
    );
  }
  await using screen = await render(<Steps />);
  const filter = screen.getByRole("textbox", { name: "Filter" });
  await filter.fill("abc");
  const header = filter.element();
  for (const name of ["Body", "Body", "Foot", "Body", "Foot", "Body"]) {
    await screen.getByRole("button", { name }).click();
    const now = screen.getByRole("textbox", { name: "Filter" }).element() as HTMLInputElement;
    expect([name, now === header, now.value]).toEqual([name, true, "abc"]);
  }
});
