import { expect, it } from "vite-plus/test";
import { userEvent } from "vite-plus/test/browser";
import { render } from "../../../test/render";
import { useState } from "react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Table, TableBody, TableCell, TableRow } from "./table";

it("an active row opens on click, Enter and Space, not on keys typed into its fields", async () => {
  let opened = 0;
  await using _screen = await render(
    <div style={{ height: 3000 }}>
      <Table>
        <TableBody>
          <TableRow
            data-testid="row"
            onActivate={() => {
              opened++;
            }}
          >
            <TableCell>Row</TableCell>
            <TableCell>
              <Input aria-label="Note" />
            </TableCell>
          </TableRow>
          <TableRow data-testid="plain">
            <TableCell>Plain</TableCell>
          </TableRow>
        </TableBody>
      </Table>
    </div>,
  );
  const row = document.querySelector<HTMLElement>("[data-testid=row]")!;
  expect(row.tabIndex).toBe(0);
  expect(document.querySelector<HTMLElement>("[data-testid=plain]")!.hasAttribute("tabindex")).toBe(
    false,
  );
  await userEvent.click(row.querySelector("td")!);
  expect(opened).toBe(1);
  expect(document.activeElement).toBe(row);
  await userEvent.keyboard("{Enter}");
  expect(opened).toBe(2);
  const top = scrollY;
  await userEvent.keyboard(" ");
  expect(opened).toBe(3);
  expect(scrollY).toBe(top);
  await userEvent.keyboard("{Tab}");
  expect(document.activeElement?.getAttribute("aria-label")).toBe("Note");
  await userEvent.keyboard(" ");
  await userEvent.keyboard("{Enter}");
  expect(opened).toBe(3);
});

it("Space opens a row on release, so a button focused by the opened view is not pressed", async () => {
  let pressed = 0;
  function View() {
    const [open, setOpen] = useState(false);
    return (
      <Table>
        <TableBody>
          <TableRow
            data-testid="row"
            onActivate={() => {
              setOpen(true);
            }}
          >
            <TableCell>
              {open ? (
                <Button
                  ref={(el) => el?.focus()}
                  onClick={() => {
                    pressed++;
                  }}
                >
                  Close
                </Button>
              ) : (
                "Row"
              )}
            </TableCell>
          </TableRow>
        </TableBody>
      </Table>
    );
  }
  await using _screen = await render(<View />);
  const row = document.querySelector<HTMLElement>("[data-testid=row]")!;
  row.dispatchEvent(new KeyboardEvent("keydown", { key: " ", bubbles: true }));
  await new Promise((r) => requestAnimationFrame(r));
  expect(document.body.textContent).toContain("Row");
  row.focus();
  await userEvent.keyboard(" ");
  await expect.poll(() => document.activeElement?.textContent).toBe("Close");
  expect(pressed).toBe(0);
});
