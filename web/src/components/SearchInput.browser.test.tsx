import { useState } from "react";
import { expect, it } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import { render } from "../../test/render";
import SearchInput from "./SearchInput";

function Harness() {
  const [q, setQ] = useState("");
  return (
    <>
      <SearchInput
        className="w-72"
        inputClassName="text-xs"
        value={q}
        onValueChange={setQ}
        placeholder="Filter"
      />
      <output>{q}</output>
    </>
  );
}

it("reports typed text and places the class names on the group and the input", async () => {
  await using screen = await render(<Harness />);
  const input = page.getByPlaceholder("Filter");
  await userEvent.fill(input, "nginx");
  await expect.element(screen.getByRole("status")).toHaveTextContent("nginx");
  await userEvent.fill(input, "");
  await expect.element(screen.getByRole("status")).toHaveTextContent("");
  expect(input.element().classList.contains("text-xs")).toBe(true);
  const group = input.element().closest("[data-slot=input-group]")!;
  expect(group.classList.contains("w-72")).toBe(true);
  expect(group.querySelector("svg.lucide-search")).not.toBeNull();
});
