import { describe, expect, it } from "vite-plus/test";
import { useState } from "react";
import { Chip } from "@/components/kit/chip";
import { act, render } from "../../../test/render";

const values = ["pg_trgm", "citext", "hstore"];

function Picker() {
  const [picked, setPicked] = useState<string[]>([]);
  return (
    <form onSubmit={(e) => e.preventDefault()} data-testid="form">
      {values.map((v) => (
        <Chip
          key={v}
          selected={picked.includes(v)}
          onClick={() => setPicked((p) => (p.includes(v) ? p.filter((x) => x !== v) : [...p, v]))}
        >
          {v}
        </Chip>
      ))}
      <Chip onClick={() => setPicked(values)}>all</Chip>
      <div hidden>
        <Chip selected data-ref="">
          ref
        </Chip>
      </div>
    </form>
  );
}

function state(root: HTMLElement) {
  const fill = getComputedStyle(root.querySelector("[data-ref]")!).backgroundColor;
  return [...root.querySelectorAll<HTMLElement>("[data-chip]:not([data-ref])")].map((c) => ({
    text: c.textContent,
    pressed: c.getAttribute("aria-pressed"),
    filled: getComputedStyle(c).backgroundColor === fill,
    height: c.getBoundingClientRect().height,
    type: c.getAttribute("type"),
  }));
}

describe("Chip", () => {
  it("toggles through clicks, keeps 24 px and never submits", async () => {
    await using screen = await render(<Picker />);
    const root = screen.container;
    const chips = () => [...root.querySelectorAll<HTMLElement>("[data-chip]:not([data-ref])")];
    const check = async (pressed: string[]) => {
      for (const c of state(root)) {
        expect(c.height).toBe(24);
        expect(c.type).toBe("button");
        if (c.text === "all") expect(c.pressed).toBeNull();
        else expect(c.pressed).toBe(String(pressed.includes(c.text!)));
      }
      await expect
        .poll(() => state(root).map((c) => [c.text, c.filled]))
        .toEqual(state(root).map((c) => [c.text, pressed.includes(c.text!)]));
    };
    await check([]);
    await act(() => chips()[1]!.click());
    await check(["citext"]);
    await act(() => chips()[0]!.click());
    await check(["citext", "pg_trgm"]);
    await act(() => chips()[1]!.click());
    await check(["pg_trgm"]);
    await act(() => chips()[3]!.click());
    await check(values);
  });
});
