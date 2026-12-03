import { afterEach, expect, it } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { Plus, RefreshCw } from "lucide-react";
import { Button } from "@/components/ui/button";
import { render } from "../../test/render";
import FormSection from "./FormSection";
import SegmentedControl from "./SegmentedControl";
import ListCard from "./ListCard";

afterEach(() => page.viewport(1440, 900));

function rects() {
  const sections = [...document.querySelectorAll("section")];
  return sections.map((s) => {
    const h3 = s.querySelector("h3")!;
    const action = s.querySelector("header > :last-child")!;
    const lh = parseFloat(getComputedStyle(h3).lineHeight);
    return {
      lines: Math.round(h3.getBoundingClientRect().height / lh),
      below: action.getBoundingClientRect().top >= h3.getBoundingClientRect().bottom - 1,
      inside: action.getBoundingClientRect().right <= s.getBoundingClientRect().right + 1,
    };
  });
}

function Cards() {
  return (
    <div className="flex flex-col gap-6 p-4">
      <FormSection
        title="nginx 1.31.9.1 · up to date"
        description="Running 1.31.9.1 · checked 5 hours ago"
        action={
          <>
            <Button variant="outline">
              <RefreshCw />
              Check now
            </Button>
            <Button>Update</Button>
          </>
        }
      >
        body
      </FormSection>
      <ListCard
        title="Registries"
        action={
          <Button size="icon-sm" aria-label="Add">
            <Plus />
          </Button>
        }
      >
        body
      </ListCard>
    </div>
  );
}

it("puts card actions under a long title on a phone and beside it on a desktop", async () => {
  for (const [w, long, short] of [
    [400, { lines: 1, below: true, inside: true }, { lines: 1, below: false, inside: true }],
    [1440, { lines: 1, below: false, inside: true }, { lines: 1, below: false, inside: true }],
    [360, { lines: 1, below: true, inside: true }, { lines: 1, below: false, inside: true }],
  ] as const) {
    await page.viewport(w, 800);
    await using screen = await render(<Cards />);
    await expect.element(screen.getByText("Registries")).toBeVisible();
    expect({ w, cards: rects() }).toEqual({ w, cards: [long, short] });
  }
});

it("subgrid neighbours start their cards on one line when only one header has an action", async () => {
  await page.viewport(1440, 900);
  await using screen = await render(
    <div className="grid grid-cols-2 gap-4" style={{ width: 900 }}>
      <ListCard title="File systems" subgrid className="self-start">
        <div className="p-4">one row</div>
      </ListCard>
      <ListCard
        title="Container usage"
        subgrid
        action={
          <SegmentedControl
            value="cpu"
            options={[
              { value: "cpu", label: "CPU" },
              { value: "mem", label: "Memory" },
            ]}
          />
        }
      >
        <div className="h-60 p-4">tall table</div>
      </ListCard>
    </div>,
  );
  await expect.element(screen.getByText("tall table")).toBeVisible();
  const cards = [...screen.container.querySelectorAll<HTMLElement>("[data-slot=card]")];
  const titles = [...screen.container.querySelectorAll<HTMLElement>("h3")];
  expect(cards).toHaveLength(2);
  expect(cards[0]!.getBoundingClientRect().top).toBe(cards[1]!.getBoundingClientRect().top);
  expect(
    Math.abs(titles[0]!.getBoundingClientRect().bottom - titles[1]!.getBoundingClientRect().bottom),
  ).toBeLessThanOrEqual(1);
  expect(cards[0]!.offsetHeight).toBeLessThan(cards[1]!.offsetHeight / 2);
});
