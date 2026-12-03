import { expect, it } from "vite-plus/test";
import { render } from "../../../test/render";
import { Button } from "@/components/ui/button";
import { PickerButton } from "./picker-button";

it("looks like a field: regular weight, value and chevron at the edges, button height", async () => {
  await using screen = await render(
    <div style={{ width: 320 }}>
      <PickerButton className="w-full" mono>
        <span>root</span>
        <span>v</span>
      </PickerButton>
      <Button variant="outline">Plain</Button>
    </div>,
  );
  const picker = screen.container.querySelector<HTMLElement>("[data-slot=picker-button]")!;
  const plain = screen.getByRole("button", { name: "Plain" }).element() as HTMLElement;
  const style = getComputedStyle(picker);
  expect(style.fontWeight).toBe("400");
  expect(style.justifyContent).toBe("space-between");
  expect(style.fontFamily).toMatch(/mono/i);
  expect(picker.getAttribute("type")).toBe("button");
  expect(picker.offsetHeight).toBe(plain.offsetHeight);
  expect(picker.offsetWidth).toBe(320);
  const [value, chevron] = [...picker.children] as HTMLElement[];
  expect(value!.offsetLeft).toBeLessThan(20);
  expect(chevron!.offsetLeft + chevron!.offsetWidth).toBeGreaterThan(300);
});
