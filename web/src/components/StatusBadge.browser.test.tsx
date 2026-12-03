import { describe, expect, it } from "vite-plus/test";
import StatusBadge from "@/components/StatusBadge";
import type { StatusTone } from "@/components/status";
import { render } from "../../test/render";

const tones: StatusTone[] = ["ok", "warn", "err", "off", "busy"];

function look(el: HTMLElement) {
  const dot = el.querySelector<HTMLElement>("span.rounded-full");
  const style = getComputedStyle(el);
  return {
    dot: !!dot && el.firstElementChild === dot,
    pulse: !!dot?.classList.contains("animate-pulse"),
    filled: style.backgroundColor !== "rgba(0, 0, 0, 0)",
    border: style.borderTopColor !== "rgba(0, 0, 0, 0)",
    text: style.color,
  };
}

describe("StatusBadge", () => {
  it("always leads with a dot, fills only warn and err", async () => {
    await using screen = await render(
      <div>
        {tones.map((tone) => (
          <StatusBadge key={tone} tone={tone}>
            {tone}
          </StatusBadge>
        ))}
        <span data-ref className="text-foreground">
          ref
        </span>
      </div>,
    );
    const root = screen.container;
    const neutral = getComputedStyle(root.querySelector<HTMLElement>("[data-ref]")!).color;
    for (const tone of tones) {
      const el = root.querySelector<HTMLElement>(`[data-status=${tone}]`)!;
      const l = look(el);
      expect(l.dot, tone).toBe(true);
      expect(l.pulse, tone).toBe(tone === "busy");
      const attention = tone === "warn" || tone === "err";
      expect(l.filled, tone).toBe(attention);
      if (!attention) {
        expect(l.border, tone).toBe(true);
        expect(l.text, tone).toBe(neutral);
      } else expect(l.text, tone).not.toBe(neutral);
    }
  });

  it("puts the detail after the word in muted mono", async () => {
    await using screen = await render(
      <StatusBadge tone="err" detail="137">
        Killed
      </StatusBadge>,
    );
    const el = screen.container.querySelector<HTMLElement>("[data-status=err]")!;
    expect(el.textContent).toBe("Killed137");
    const detail = el.lastElementChild as HTMLElement;
    expect(detail.textContent).toBe("137");
    expect(detail.classList.contains("font-mono")).toBe(true);
    expect(Number(getComputedStyle(detail).opacity)).toBeLessThan(1);
  });

  it("renders no detail span for an empty detail", async () => {
    await using screen = await render(
      <StatusBadge tone="ok" detail="">
        Running
      </StatusBadge>,
    );
    const el = screen.container.querySelector<HTMLElement>("[data-status=ok]")!;
    expect(el.querySelectorAll("span").length).toBe(1);
  });
});
