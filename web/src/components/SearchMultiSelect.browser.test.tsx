import { describe, expect, it } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import { useState } from "react";
import SearchMultiSelect from "@/components/SearchMultiSelect";
import { render } from "../../test/render";

const options = [
  { value: "s1", label: "shop" },
  { value: "s2", label: "blog" },
  { value: "s3", label: "docs" },
  { value: "s4", label: "status" },
];

let seen: string[][] = [];

function Harness({ initial = [] as string[] }) {
  const [value, setValue] = useState(initial);
  return (
    <SearchMultiSelect
      aria-label="Sites"
      options={options}
      value={value}
      onValueChange={(v) => {
        seen.push(v);
        setValue(v);
      }}
      placeholder="All sites"
    />
  );
}

function chips(root: HTMLElement) {
  return [...root.querySelectorAll("[data-slot=combobox-chip]")].map((c) => c.textContent);
}

describe("SearchMultiSelect", () => {
  it("picks and removes values from the list only", async () => {
    seen = [];
    await using screen = await render(<Harness />);
    const root = screen.container;
    const input = page.getByRole("combobox", { name: "Sites" });
    const check = async (labels: string[]) => {
      await expect.poll(() => chips(root)).toEqual(labels);
      const ids = labels.map((l) => options.find((o) => o.label === l)!.value);
      expect(seen.at(-1) ?? []).toEqual(ids);
      expect(input.element().getAttribute("placeholder")).toBe(labels.length ? null : "All sites");
    };
    await check([]);
    await userEvent.click(input);
    await userEvent.fill(input, "bl");
    await expect.poll(() => page.getByRole("option").elements().length).toBe(1);
    await userEvent.click(page.getByRole("option", { name: "blog" }));
    await check(["blog"]);
    await userEvent.fill(input, "sta");
    await userEvent.click(page.getByRole("option", { name: "status" }));
    await check(["blog", "status"]);
    await userEvent.fill(input, "doc");
    await userEvent.keyboard("{Enter}");
    await check(["blog", "status", "docs"]);
    await userEvent.click(page.getByRole("button", { name: "Remove docs" }));
    await check(["blog", "status"]);
    await userEvent.click(input);
    await expect.poll(() => page.getByRole("option").elements().length).toBeGreaterThan(0);
    await userEvent.keyboard("{Escape}");
    await expect.poll(() => page.getByRole("option").elements().length).toBe(0);
    await userEvent.keyboard("{Escape}");
    await check(["blog", "status"]);
    await userEvent.fill(input, "nosuchsite");
    await userEvent.keyboard("{Enter}");
    await check(["blog", "status"]);
    await userEvent.click(page.getByRole("button", { name: "Remove blog" }));
    await check(["status"]);
    await userEvent.fill(input, "status");
    await userEvent.click(page.getByRole("option", { name: "status" }));
    await check([]);
  });

  it("keeps a saved value that is no longer offered", async () => {
    seen = [];
    await using screen = await render(<Harness initial={["gone", "s3"]} />);
    await expect.poll(() => chips(screen.container)).toEqual(["gone", "docs"]);
    await userEvent.click(page.getByRole("combobox", { name: "Sites" }));
    await userEvent.fill(page.getByRole("combobox", { name: "Sites" }), "sh");
    await userEvent.click(page.getByRole("option", { name: "shop" }));
    await expect.poll(() => chips(screen.container)).toEqual(["gone", "docs", "shop"]);
    expect(seen.at(-1)).toEqual(["gone", "s3", "s1"]);
  });
});
