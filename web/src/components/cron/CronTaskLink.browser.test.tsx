import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import CronTaskLink from "@/components/cron/CronTaskLink";
import { render } from "../../../test/render";

let paused = false;

beforeEach(() => {
  paused = false;
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    if (path === "/cron/system")
      return new Response(
        JSON.stringify({
          items: [
            { key: "panel.updates", every_seconds: 3600, paused, pausable: true, running: false },
          ],
        }),
        { headers: { "Content-Type": "application/json" } },
      );
    return new Response("{}", { status: 404 });
  });
});

afterEach(() => vi.unstubAllGlobals());

function lastLine(node: Node) {
  const r = document.createRange();
  r.selectNodeContents(node);
  const rects = [...r.getClientRects()];
  return rects[rects.length - 1]!;
}

function geometry(root: HTMLElement) {
  return [...root.querySelectorAll<HTMLElement>("[data-line]")].map((line) => {
    const link = line.querySelector<HTMLElement>("a")!;
    const icon = link.querySelector("svg")!.getBoundingClientRect();
    const label = [...link.childNodes].find((n) => n.nodeType === Node.TEXT_NODE)!;
    const before = lastLine(line.firstChild!);
    const text = lastLine(label);
    return {
      size: [getComputedStyle(link).fontSize, getComputedStyle(line).fontSize],
      baseline: Math.abs(text.bottom - before.bottom),
      iconMid: Math.abs(icon.top + icon.height / 2 - (text.top + text.height / 2)),
      text: link.textContent?.trim(),
    };
  });
}

describe("CronTaskLink", () => {
  it("takes the font size of its line and sits on the text baseline", async () => {
    await using screen = await render(
      <div className="flex w-[640px] flex-col gap-4">
        <span data-line className="text-muted-foreground text-sm">
          Installed 0.1.1 · Checked 39 minutes ago <CronTaskLink task="panel.updates" />
        </span>
        <span
          data-line
          className="text-muted-foreground flex flex-wrap items-center gap-1.5 text-xs"
        >
          Owner: ingrest <CronTaskLink task="panel.updates" />
        </span>
        <p data-line className="text-muted-foreground flex flex-wrap items-center gap-x-2 text-sm">
          Bot ranges are refreshed <CronTaskLink task="panel.updates" />
        </p>
      </div>,
    );
    const root = screen.container;
    const check = async (label: string) => {
      await expect.poll(() => geometry(root).map((g) => g.text)).toEqual([label, label, label]);
      for (const g of geometry(root)) {
        expect(g.size[0]).toBe(g.size[1]);
        expect(g.baseline).toBeLessThanOrEqual(0.5);
        expect(g.iconMid).toBeLessThanOrEqual(1);
      }
    };
    await check("Cron: every hour →");
  });
});
