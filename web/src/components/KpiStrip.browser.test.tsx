import { useState } from "react";
import { afterEach, expect, it } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { render } from "../../test/render";
import KpiStrip from "./KpiStrip";

afterEach(() => page.viewport(1440, 900));

const base = [
  { label: "Sites", value: 8, sub: "7 enabled · 1 disabled" },
  { label: "HTTPS", value: "8/8", sub: "All certificates are fine" },
  {
    label: "Need attention",
    value: 1,
    sub: "pocket-astro.ingrest.com",
    tone: "destructive" as const,
  },
  { label: "Last change", value: "12 hours ago", sub: "pocket-astro.ingrest.com" },
];

function Host({ count }: { count: number }) {
  const [pending, set] = useState(true);
  const items = [...base, { label: "Uptime", value: "1d", sub: "reloaded 12 hours ago" }].slice(
    0,
    count,
  );
  return (
    <>
      <KpiStrip pending={pending} placeholders={count} items={items} />
      <button type="button" onClick={() => set(false)}>
        load
      </button>
    </>
  );
}

const strip = () => document.querySelector<HTMLElement>('[data-slot="kpi-strip"]')!;
const grid = () => strip().firstElementChild as HTMLElement;
function cells() {
  return [...grid().children].map((el) => {
    const r = el.getBoundingClientRect();
    return { top: Math.round(r.top), left: Math.round(r.left), h: Math.round(r.height) };
  });
}

it("is one card: two columns on a phone, one row on a desktop, no jump, no grey hole", async () => {
  for (const [w, count, cols] of [
    [400, 4, 2],
    [360, 5, 2],
    [1440, 4, 4],
    [400, 5, 2],
  ] as const) {
    await page.viewport(w, 800);
    await using screen = await render(<Host count={count} />);
    await expect.poll(() => grid().children.length).toBe(count);
    const loading = cells();
    await screen.getByRole("button", { name: "load" }).click();
    await expect.element(screen.getByText("12 hours ago")).toBeVisible();
    const done = cells();
    expect(new Set(done.map((c) => c.left)).size).toBe(cols);
    expect(done.map((c) => c.h)).toEqual(loading.map((c) => c.h));
    const box = strip().getBoundingClientRect();
    for (const el of grid().children) {
      const r = el.getBoundingClientRect();
      const inner = (edge: number, side: number) => edge < side - 2;
      const style = getComputedStyle(el);
      if (inner(r.right, box.right)) expect(style.borderRightWidth).toBe("1px");
      if (inner(r.bottom, box.bottom)) expect(style.borderBottomWidth).toBe("1px");
    }
    const value = screen.getByText("12 hours ago").element();
    expect(getComputedStyle(value).textOverflow).toBe("ellipsis");
    expect(getComputedStyle(value).display).toBe("block");
    const last = grid().lastElementChild!.getBoundingClientRect();
    if (last.right < box.right - 20) {
      const x = (last.right + box.right) / 2;
      const y = (last.top + last.bottom) / 2;
      expect([strip(), grid()]).toContain(document.elementFromPoint(x, y));
      expect(getComputedStyle(strip()).backgroundColor).toBe(
        getComputedStyle(grid().firstElementChild!).backgroundColor,
      );
    }
  }
});

function Filters() {
  const [on, setOn] = useState<string | null>(null);
  return (
    <>
      <KpiStrip
        items={["Critical", "High", "Medium", "Low", "Info"].map((label) => ({
          label,
          mark: "bg-destructive",
          value: 0,
          sub: "0 new",
          pressed: on === label,
          onPress: () => setOn(on === label ? null : label),
        }))}
      />
      <output>{on ?? "none"}</output>
    </>
  );
}

it("turns cells into filter toggles inside the same single card", async () => {
  for (const [w, cols] of [
    [1440, 5],
    [400, 2],
  ] as const) {
    await page.viewport(w, 800);
    await using screen = await render(<Filters />);
    const high = screen.getByRole("button", { name: /High/ });
    await expect.element(high).toHaveAttribute("aria-pressed", "false");
    expect(new Set(cells().map((c) => c.left)).size).toBe(cols);
    expect(document.querySelectorAll('[data-slot="kpi-strip"]')).toHaveLength(1);
    await high.click();
    await expect.element(high).toHaveAttribute("aria-pressed", "true");
    expect(document.querySelector("output")!.textContent).toBe("High");
    expect(getComputedStyle(high.element()).backgroundImage).not.toBe("none");
    await high.click();
    expect(document.querySelector("output")!.textContent).toBe("none");
    const mark = high.element().querySelector(".bg-destructive")!;
    expect(mark.getBoundingClientRect().width).toBe(8);
  }
});
