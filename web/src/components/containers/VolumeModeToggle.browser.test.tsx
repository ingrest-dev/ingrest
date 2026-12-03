import { expect, it } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import { useState } from "react";
import { tx } from "@/i18n";
import { render } from "../../../test/render";
import VolumeModeToggle from "./VolumeModeToggle";

const seen: boolean[] = [];

function Harness() {
  const [ro, setRo] = useState(false);
  return (
    <form onSubmit={(e) => e.preventDefault()}>
      <VolumeModeToggle
        ro={ro}
        onChange={(v) => {
          seen.push(v);
          setRo(v);
        }}
      />
      <output>{String(ro)}</output>
    </form>
  );
}

it("flips a volume between rw and ro without submitting", async () => {
  await using screen = await render(<Harness />);
  const toggle = page.getByRole("button", { name: tx("containers.form.volumeReadOnly") });
  const check = async (ro: boolean) => {
    await expect.element(toggle).toHaveAttribute("aria-pressed", String(ro));
    await expect.element(toggle).toHaveTextContent(ro ? "ro" : "rw");
    expect(screen.container.querySelector("output")!.textContent).toBe(String(ro));
    expect(toggle.element().getAttribute("type")).toBe("button");
    expect(Math.round(toggle.element().getBoundingClientRect().height)).toBe(32);
  };
  await check(false);
  await userEvent.click(toggle);
  await check(true);
  await userEvent.click(toggle);
  await check(false);
  await userEvent.click(toggle);
  await check(true);
  expect(seen).toEqual([true, false, true]);
});
