import { useState } from "react";
import { expect, it } from "vite-plus/test";
import { userEvent } from "vite-plus/test/browser";
import { Lock } from "lucide-react";
import { render } from "../../../test/render";
import { Button } from "@/components/ui/button";
import { Toggle } from "./toggle";

function Secret({ size }: { size: "icon" | "icon-sm" | "icon-xs" }) {
  const [on, setOn] = useState(false);
  return (
    <>
      <Toggle size={size} aria-label="Secret" pressed={on} onPressedChange={setOn}>
        <Lock />
      </Toggle>
      <Button size={size} aria-label="Same size">
        <Lock />
      </Button>
    </>
  );
}

for (const size of ["icon", "icon-sm", "icon-xs"] as const)
  it(`an icon toggle is square like an icon button and shows its state (${size})`, async () => {
    await using screen = await render(<Secret size={size} />);
    const toggle = screen.getByRole("button", { name: "Secret" });
    const button = screen.getByRole("button", { name: "Same size" }).element() as HTMLElement;
    const el = toggle.element() as HTMLElement;
    expect([el.offsetWidth, el.offsetHeight]).toEqual([button.offsetWidth, button.offsetHeight]);
    const off = getComputedStyle(el).backgroundColor;
    for (const pressed of ["true", "false", "true"]) {
      await userEvent.click(toggle);
      await expect.element(toggle).toHaveAttribute("aria-pressed", pressed);
      await userEvent.unhover(toggle);
      const bg = () => getComputedStyle(el).backgroundColor;
      if (pressed === "true") await expect.poll(bg).not.toBe(off);
      else await expect.poll(bg).toBe(off);
      expect([el.offsetWidth, el.offsetHeight]).toEqual([button.offsetWidth, button.offsetHeight]);
    }
  });
