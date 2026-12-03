import { expect, it } from "vite-plus/test";
import { userEvent } from "vite-plus/test/browser";
import { render } from "../../../test/render";
import { RowButton } from "./row-button";

it("a row button is a real button with a keyboard focus ring inside the row", async () => {
  let clicks = 0;
  await using screen = await render(
    <div className="overflow-hidden">
      <RowButton
        onClick={() => {
          clicks++;
        }}
        className="flex w-full px-3 py-2"
      >
        Row
      </RowButton>
      <RowButton disabled className="flex w-full px-3 py-2">
        Off
      </RowButton>
    </div>,
  );
  const row = screen.getByRole("button", { name: "Row" });
  const el = row.element() as HTMLButtonElement;
  expect(el.type).toBe("button");
  expect(getComputedStyle(el).boxShadow).toBe("none");
  await userEvent.keyboard("{Tab}");
  await expect.element(row).toHaveFocus();
  expect(getComputedStyle(el).boxShadow).toMatch(/inset/);
  await userEvent.keyboard("{Enter}");
  expect(clicks).toBe(1);
  await expect.element(screen.getByRole("button", { name: "Off" })).toBeDisabled();
});
