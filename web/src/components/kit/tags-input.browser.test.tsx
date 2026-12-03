import { useState } from "react";
import { describe, expect, it } from "vite-plus/test";
import { userEvent } from "vite-plus/test/browser";
import { render } from "../../../test/render";
import {
  TagsInput,
  TagsInputInput,
  TagsInputItem,
  TagsInputItemDelete,
  TagsInputItemText,
} from "./tags-input";

let seen: string[] = [];
const record = (value: string[]) => {
  seen = value;
};

function Field() {
  const [value, setValue] = useState<string[]>([]);
  return (
    <TagsInput
      value={value}
      onValueChange={(next) => {
        record(next);
        setValue(next);
      }}
      addOnPaste
    >
      {value.map((v) => (
        <TagsInputItem key={v} value={v}>
          <TagsInputItemText />
          <TagsInputItemDelete />
        </TagsInputItem>
      ))}
      <TagsInputInput aria-label="Tags" />
    </TagsInput>
  );
}

describe("kit TagsInput", () => {
  it("keeps the value right through typing, paste, duplicates and deletes", async () => {
    await using screen = await render(<Field />);
    const input = screen.getByRole("textbox", { name: "Tags" });
    await userEvent.click(input);

    await userEvent.keyboard("alpha,");
    await expect.poll(() => seen).toEqual(["alpha"]);

    await userEvent.keyboard("beta{Enter}");
    await expect.poll(() => seen).toEqual(["alpha", "beta"]);

    await userEvent.keyboard("alpha{Enter}");
    expect(seen).toEqual(["alpha", "beta"]);
    expect(screen.container.querySelector("[data-slot=tags-input]")).toHaveAttribute(
      "data-invalid",
    );
    await userEvent.clear(input);

    const data = new DataTransfer();
    data.setData("text", "gamma,delta, ,gamma");
    input
      .element()
      .dispatchEvent(new ClipboardEvent("paste", { clipboardData: data, bubbles: true }));
    await expect.poll(() => seen).toEqual(["alpha", "beta", "gamma", "delta"]);

    await userEvent.keyboard("{Backspace}{Backspace}");
    await expect.poll(() => seen).toEqual(["alpha", "beta", "gamma"]);

    await userEvent.click(screen.getByRole("button", { name: "alpha" }));
    await expect.poll(() => seen).toEqual(["beta", "gamma"]);
  });
});

function Row() {
  const [value, setValue] = useState<string[]>([]);
  return (
    <div data-row className="flex items-start gap-2">
      <input data-slot="input" className="h-8 w-32 rounded-lg border" aria-label="Path" />
      <TagsInput value={value} onValueChange={setValue} className="w-80">
        {value.map((v) => (
          <TagsInputItem key={v} value={v}>
            <TagsInputItemText />
            <TagsInputItemDelete />
          </TagsInputItem>
        ))}
        <TagsInputInput aria-label="Values" />
      </TagsInput>
    </div>
  );
}

describe("kit TagsInput height", () => {
  it("stays 32 px like an input, empty, with a tag and after removing it", async () => {
    await using screen = await render(<Row />);
    const box = () => screen.container.querySelector<HTMLElement>("[data-slot=tags-input]")!;
    expect(box().getBoundingClientRect().height).toBe(32);
    await userEvent.click(screen.getByLabelText("Values"));
    await userEvent.keyboard("/admin{Enter}");
    await expect.poll(() => box().querySelectorAll(":scope > :not(input)").length).toBe(1);
    expect(box().getBoundingClientRect().height).toBe(32);
    await userEvent.keyboard("{Backspace}{Backspace}");
    await expect.poll(() => box().querySelectorAll(":scope > :not(input)").length).toBe(0);
    expect(box().getBoundingClientRect().height).toBe(32);
  });
});
