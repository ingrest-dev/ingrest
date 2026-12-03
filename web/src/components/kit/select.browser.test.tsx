import { describe, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import { render } from "../../../test/render";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "./select";

function Pick({ value, onChange }: { value: string; onChange?: (v: string) => void }) {
  return (
    <Select value={value} onValueChange={(v: string) => onChange?.(v)}>
      <SelectTrigger aria-label="Runtime">
        <SelectValue />
      </SelectTrigger>
      <SelectContent>
        <SelectItem value="docker">Docker</SelectItem>
        <SelectItem value="docker@app">Rootless app</SelectItem>
      </SelectContent>
    </Select>
  );
}

describe("kit Select", () => {
  it("shows the item label, not the value", async () => {
    await using screen = await render(<Pick value="docker@app" />);
    const trigger = screen.getByRole("combobox", { name: "Runtime" });
    await expect.element(trigger.getByText("Rootless app")).toBeVisible();
  });

  it("reports the picked value", async () => {
    const onChange = vi.fn();
    await using screen = await render(<Pick value="docker" onChange={onChange} />);
    await userEvent.click(screen.getByRole("combobox", { name: "Runtime" }));
    await userEvent.click(page.getByRole("option", { name: "Rootless app" }));
    expect(onChange).toHaveBeenCalledWith("docker@app");
  });

  it("opens below the trigger with inset items", async () => {
    await using screen = await render(<Pick value="docker@app" />);
    const trigger = screen.getByRole("combobox", { name: "Runtime" });
    await userEvent.click(trigger);
    const option = page.getByRole("option", { name: "Docker", exact: true });
    await expect.element(option).toBeVisible();
    await vi.waitFor(() => {
      const list = document.querySelector("[data-slot=select-content]")!.getBoundingClientRect();
      const item = option.element().getBoundingClientRect();
      expect(list.top).toBeGreaterThan(trigger.element().getBoundingClientRect().bottom - 2);
      expect(item.left).toBeGreaterThan(list.left);
    });
  });

  it("shows the empty message without items", async () => {
    await using screen = await render(
      <Select value="">
        <SelectTrigger aria-label="Empty">
          <SelectValue />
        </SelectTrigger>
        <SelectContent />
      </Select>,
    );
    await userEvent.click(screen.getByRole("combobox", { name: "Empty" }));
    await expect.element(page.getByText("Nothing to choose from")).toBeVisible();
  });

  function Marked({ value, size }: { value: string; size?: "sm" | "default" }) {
    const items = [
      ["proxy", "Reverse proxy"],
      ["static", "Static files"],
      ["redirect", "Redirect"],
      ["stream", "TCP/UDP stream"],
    ];
    return (
      <Select value={value}>
        <SelectTrigger aria-label="Type" size={size}>
          <SelectValue />
        </SelectTrigger>
        <SelectContent align="end">
          {items.map(([v, label]) => (
            <SelectItem key={v} value={v} hint={v === "static" ? "текущий тип сайта" : undefined}>
              {label}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
    );
  }

  for (const value of ["static", "proxy", "stream"])
    for (const size of ["sm", "default"] as const)
      it(`keeps the hint in the list only and fits it (${value}, ${size})`, async () => {
        await using screen = await render(<Marked value={value} size={size} />);
        const trigger = screen.getByRole("combobox", { name: "Type" });
        await expect.element(trigger).toBeVisible();
        expect(trigger.element().textContent).not.toContain("текущий");
        await userEvent.click(trigger);
        const option = page.getByRole("option", { name: /Static files/ });
        await expect.element(option).toBeVisible();
        const item = option.element() as HTMLElement;
        const popup = item.closest<HTMLElement>("[data-slot=select-content]")!;
        expect(popup.offsetWidth).toBeGreaterThanOrEqual(
          (trigger.element() as HTMLElement).offsetWidth,
        );
        const text = item.firstElementChild as HTMLElement;
        expect(text.scrollWidth).toBeLessThanOrEqual(text.clientWidth);
        expect(text.offsetLeft + text.offsetWidth).toBeLessThanOrEqual(item.offsetWidth - 24);
        const hint = item.querySelector<HTMLElement>("[data-slot=select-item-hint]")!;
        expect(hint.textContent).toContain("текущий");
        expect(getComputedStyle(hint).fontSize).toBe(getComputedStyle(text).fontSize);
        const label = text.getBoundingClientRect();
        const h = hint.getBoundingClientRect();
        expect(Math.abs(label.top + label.height / 2 - (h.top + h.height / 2))).toBeLessThanOrEqual(
          1,
        );
        for (const o of popup.querySelectorAll<HTMLElement>("[role=option]")) {
          const t = o.firstElementChild as HTMLElement;
          expect(t.scrollWidth).toBeLessThanOrEqual(t.clientWidth);
        }
      });

  it("truncates a long label and hint inside the popup", async () => {
    const long = "averyveryveryveryveryveryverylongvaluewithoutanyspaces".repeat(3);
    await using screen = await render(
      <div style={{ width: 300 }}>
        <Select value="a">
          <SelectTrigger aria-label="Storage" className="w-full">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="a" hint={`https://${long}.example`}>
              <span aria-hidden="true">#</span>
              {`Local-${long}`}
            </SelectItem>
            <SelectItem value="b">Short</SelectItem>
          </SelectContent>
        </Select>
      </div>,
    );
    await userEvent.click(screen.getByRole("combobox", { name: "Storage" }));
    const option = page.getByRole("option", { name: /Local-/ });
    await expect.element(option).toBeVisible();
    const item = option.element() as HTMLElement;
    const popup = item.closest<HTMLElement>("[data-slot=select-content]")!;
    expect(popup.offsetWidth).toBeLessThanOrEqual(window.innerWidth);
    for (const el of popup.querySelectorAll<HTMLElement>("[role=option] *")) {
      const r = el.getBoundingClientRect();
      const box = popup.getBoundingClientRect();
      expect(r.right).toBeLessThanOrEqual(box.right + 0.5);
    }
    const hint = item.querySelector<HTMLElement>("[data-slot=select-item-hint]")!;
    expect(hint.scrollWidth).toBeGreaterThan(hint.clientWidth);
  });
});
