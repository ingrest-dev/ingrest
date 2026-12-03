import { describe, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import { Button } from "@/components/ui/button";
import { tx } from "@/i18n";
import { render } from "../../../test/render";
import {
  ActionsTrigger,
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "./dropdown-menu";

function Menu({ wide }: { wide?: boolean }) {
  return (
    <DropdownMenu>
      <DropdownMenuTrigger
        render={
          <Button
            variant="ghost"
            size={wide ? "default" : "icon-sm"}
            className={wide ? "w-96" : ""}
          />
        }
        aria-label="Actions"
      >
        …
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end">
        <DropdownMenuItem>Скопировать имя контейнера</DropdownMenuItem>
        <DropdownMenuItem>Удалить</DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

describe("kit DropdownMenu", () => {
  it("fits the longest item on one line under a small trigger", async () => {
    await using screen = await render(<Menu />);
    await userEvent.click(screen.getByRole("button", { name: "Actions" }));
    const item = page.getByRole("menuitem", { name: "Скопировать имя контейнера" });
    await expect.element(item).toBeVisible();
    await vi.waitFor(() => {
      const short = page.getByRole("menuitem", { name: "Удалить" }).element();
      expect(item.element().getBoundingClientRect().height).toBe(
        short.getBoundingClientRect().height,
      );
    });
  });

  it("is at least as wide as a wide trigger", async () => {
    await using screen = await render(<Menu wide />);
    const trigger = screen.getByRole("button", { name: "Actions" });
    await userEvent.click(trigger);
    await expect.element(page.getByRole("menuitem", { name: "Удалить" })).toBeVisible();
    await vi.waitFor(() => {
      const menu = document.querySelector("[data-slot=dropdown-menu-content]")!;
      expect(Math.round(menu.getBoundingClientRect().width)).toBe(
        Math.round(trigger.element().getBoundingClientRect().width),
      );
    });
  });

  it("labels the actions trigger, shows busy and keeps the menu usable", async () => {
    await using screen = await render(
      <>
        <DropdownMenu>
          <ActionsTrigger header />
          <DropdownMenuContent>
            <DropdownMenuItem>Restart</DropdownMenuItem>
          </DropdownMenuContent>
        </DropdownMenu>
        <DropdownMenu>
          <ActionsTrigger label="Row menu" busy />
        </DropdownMenu>
      </>,
    );
    const header = screen.getByRole("button", { name: tx("common.actions") });
    await expect.element(header).toHaveClass(/bg-background/);
    expect(header.element().getBoundingClientRect().height).toBe(32);
    const row = screen.getByRole("button", { name: "Row menu" });
    await expect.element(row).not.toHaveClass(/bg-background/);
    expect(row.element().getBoundingClientRect().height).toBe(28);
    expect(row.element().querySelector("[role=status]")).not.toBeNull();
    expect(header.element().querySelector("svg.lucide-ellipsis")).not.toBeNull();
    await userEvent.click(header);
    await expect.element(page.getByRole("menuitem", { name: "Restart" })).toBeVisible();
  });
});
