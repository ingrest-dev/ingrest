import { describe, expect, it } from "vite-plus/test";
import { userEvent } from "vite-plus/test/browser";
import { useState } from "react";
import SourceTags from "@/components/SourceTags";
import { render } from "../../test/render";

const options = [
  { value: "@allowlist", group: "Special" },
  { value: "@blocklist", group: "Special" },
  { value: "AU", label: "Australia", group: "Countries" },
];

function Form() {
  const [value, setValue] = useState<string[]>([]);
  return (
    <div>
      <p>outside</p>
      <SourceTags
        aria-label="Sources"
        value={value}
        onValueChange={setValue}
        options={options}
        label={(s) => s}
        placeholder="any"
      />
      <output>{value.join(" ")}</output>
    </div>
  );
}

const menu = () => document.querySelector("[role=listbox]");

describe("SourceTags", () => {
  it("closes its menu after each edit and on clicks outside", async () => {
    await using screen = await render(<Form />);
    const input = screen.getByRole("combobox", { name: "Sources" });
    const outside = screen.getByText("outside");
    const picked = () => document.querySelector("output")?.textContent ?? "";

    await userEvent.click(input);
    await expect.poll(menu).not.toBeNull();
    await userEvent.click(screen.getByRole("option", { name: "@allowlist" }));
    await expect.poll(picked).toBe("@allowlist");

    for (const step of ["remove", "remove again"]) {
      if (step === "remove again") {
        await userEvent.click(input);
        await userEvent.click(screen.getByRole("option", { name: "@blocklist" }));
        await expect.poll(picked).toBe("@blocklist");
      }
      await userEvent.click(screen.getByRole("button", { name: picked() }));
      await expect.poll(picked).toBe("");
      await userEvent.click(outside);
      await expect.poll(menu, { timeout: 500 }).toBeNull();
    }

    await userEvent.click(input);
    await expect.poll(menu).not.toBeNull();
    await userEvent.click(outside);
    await expect.poll(menu).toBeNull();
  });
});
