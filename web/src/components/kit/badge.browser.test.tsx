import { describe, expect, it } from "vite-plus/test";
import { BellOff, Check } from "lucide-react";
import { Badge, type BadgeVariant } from "@/components/kit/badge";
import { render } from "../../../test/render";

function textBox(el: Element) {
  const r = document.createRange();
  r.selectNodeContents(el.querySelector("[data-text]") ?? el);
  const rects = [...r.getClientRects()];
  return rects[rects.length - 1]!;
}

const variants: BadgeVariant[] = ["warning", "outline", "secondary", "success", "danger"];

describe("Badge", () => {
  it("lines up text with and without an icon in a baseline row, centred in a 20 px pill", async () => {
    await using screen = await render(
      <div className="flex flex-col gap-2">
        {variants.map((v) => (
          <div key={v} className="flex items-baseline gap-2" data-row>
            <span data-text className="text-sm font-semibold">
              Disk
            </span>
            <Badge variant={v}>
              <span data-text>{v}</span>
            </Badge>
            <Badge variant={v} className="gap-1">
              {v === "outline" ? <BellOff /> : <Check />}
              <span data-text>{v} · admin</span>
            </Badge>
          </div>
        ))}
      </div>,
    );
    const rows = [...screen.container.querySelectorAll("[data-row]")];
    expect(rows).toHaveLength(variants.length);
    for (const row of rows) {
      const badges = [...row.querySelectorAll<HTMLElement>("[data-slot=badge]")];
      expect(badges).toHaveLength(2);
      const tops = badges.map((b) => b.getBoundingClientRect().top);
      for (const b of badges) {
        const box = b.getBoundingClientRect();
        const text = textBox(b);
        expect(box.height).toBe(20);
        expect(Math.abs(text.top - box.top - (box.bottom - text.bottom))).toBeLessThanOrEqual(0.5);
        const icon = b.querySelector("svg")?.getBoundingClientRect();
        if (icon)
          expect(
            Math.abs(icon.top + icon.height / 2 - (box.top + box.height / 2)),
          ).toBeLessThanOrEqual(0.5);
      }
      expect(Math.abs(tops[0]! - tops[1]!)).toBeLessThanOrEqual(0.5);
    }
  });
});
