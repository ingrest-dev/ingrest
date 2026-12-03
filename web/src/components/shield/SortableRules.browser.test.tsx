import { describe, expect, it, vi } from "vite-plus/test";
import { userEvent } from "vite-plus/test/browser";
import type { ShieldRuleItem } from "@/api/gen";
import { Table, TableBody } from "@/components/kit/table";
import SortableRules from "@/components/shield/SortableRules";
import { render } from "../../../test/render";

const rule = (id: string) =>
  ({ id, name: id, action: "block", conditions: [], match: "all" }) as unknown as ShieldRuleItem;

const wait = (ms: number) => new Promise((r) => setTimeout(r, ms));

describe("SortableRules", () => {
  it("moves a rule with the keyboard and keeps the row click for opening", async () => {
    const rules = ["a", "b", "c"].map(rule);
    const onMove = vi.fn();
    const onOpen = vi.fn();
    await using screen = await render(
      <Table>
        <TableBody>
          <SortableRules rules={rules} hits={() => "0"} onOpen={onOpen} onMove={onMove} />
        </TableBody>
      </Table>,
    );
    const grips = screen.container.querySelectorAll<HTMLButtonElement>(
      "button[aria-roledescription=sortable]",
    );
    expect(grips).toHaveLength(3);
    await userEvent.click(grips[0]!);
    expect(onOpen).not.toHaveBeenCalled();
    grips[0]!.focus();
    await userEvent.keyboard(" ");
    await wait(50);
    await userEvent.keyboard("{ArrowDown}");
    await wait(300);
    await userEvent.keyboard(" ");
    await vi.waitFor(() => expect(onMove).toHaveBeenCalledTimes(1));
    expect(onMove.mock.calls[0]![0].map((r: ShieldRuleItem) => r.id)).toEqual(["b", "a", "c"]);
  });
});
