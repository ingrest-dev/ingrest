import { afterEach, expect, it } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { Plus } from "lucide-react";
import { render } from "../../../test/render";
import {
  Command,
  CommandDialog,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
} from "./command";

afterEach(() => page.viewport(1440, 900));

function Items({ prefix }: { prefix: string }) {
  return (
    <CommandList>
      <CommandGroup heading={`${prefix} create`}>
        {["New site", "New app from Git"].map((label) => (
          <CommandItem key={label} value={`${prefix} ${label}`}>
            <Plus />
            <span>{label}</span>
          </CommandItem>
        ))}
      </CommandGroup>
    </CommandList>
  );
}

function measure(root: Element) {
  const items = [...root.querySelectorAll<HTMLElement>('[data-slot="command-item"]')];
  const heading = root.querySelector('[data-slot="command-group-heading"]')!;
  const icon = items[0]!.querySelector("svg")!;
  return {
    heights: items.map((el) => el.offsetHeight),
    radius: getComputedStyle(items[0]!).borderRadius,
    gap: getComputedStyle(items[0]!).columnGap,
    headingAligned:
      Math.abs(
        heading.getBoundingClientRect().left +
          parseFloat(getComputedStyle(heading).paddingLeft) -
          icon.getBoundingClientRect().left,
      ) < 1,
  };
}

it("gives palette rows the same 32 px rows as every other command list", async () => {
  await page.viewport(1440, 900);
  await using screen = await render(
    <>
      <Command>
        <CommandInput placeholder="Find" />
        <Items prefix="inline" />
      </Command>
      <CommandDialog open title="Palette" description="Search">
        <CommandInput placeholder="Search" />
        <Items prefix="palette" />
      </CommandDialog>
    </>,
  );
  await expect.element(page.getByRole("dialog")).toBeVisible();
  const inline = measure(screen.container);
  const palette = measure(page.getByRole("dialog").element());
  expect(inline.heights).toEqual([32, 32]);
  expect(palette).toEqual(inline);
});
