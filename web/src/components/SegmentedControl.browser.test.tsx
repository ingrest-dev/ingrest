import { useState } from "react";
import { expect, it } from "vite-plus/test";
import { userEvent } from "vite-plus/test/browser";
import { render } from "../../test/render";
import SegmentedControl from "./SegmentedControl";

const options = [
  { value: "off", label: "Off" },
  { value: "on", label: "Rules" },
  { value: "pow", label: "Rules + PoW" },
] as const;

function Rejecting({ calls }: { calls: string[] }) {
  return (
    <SegmentedControl
      options={[...options]}
      value="off"
      onValueChange={(v) => {
        calls.push(v);
      }}
    />
  );
}

function Accepting({ calls }: { calls: string[] }) {
  const [value, setValue] = useState<string>("off");
  return (
    <SegmentedControl
      options={[...options]}
      value={value}
      onValueChange={(v) => {
        calls.push(v);
        setValue(v);
      }}
    />
  );
}

it("one click asks for a change once, even when the owner keeps the old value", async () => {
  const calls: string[] = [];
  await using screen = await render(<Rejecting calls={calls} />);
  const rules = screen.getByRole("tab", { name: "Rules", exact: true });
  await rules.click();
  await expect.poll(() => calls).toEqual(["on"]);
  await rules.click();
  await expect.poll(() => calls).toEqual(["on", "on"]);
  await screen.getByRole("tab", { name: "Rules + PoW" }).click();
  await expect.poll(() => calls).toEqual(["on", "on", "pow"]);
  await expect
    .element(screen.getByRole("tab", { name: "Off" }))
    .toHaveAttribute("aria-selected", "true");
});

it("keys move between segments and Enter picks one", async () => {
  const calls: string[] = [];
  await using screen = await render(<Accepting calls={calls} />);
  await screen.getByRole("tab", { name: "Rules", exact: true }).click();
  await expect.poll(() => calls).toEqual(["on"]);
  await userEvent.keyboard("{ArrowRight}");
  await userEvent.keyboard("{Enter}");
  await expect.poll(() => calls).toEqual(["on", "pow"]);
  await expect
    .element(screen.getByRole("tab", { name: "Rules + PoW" }))
    .toHaveAttribute("aria-selected", "true");
});
