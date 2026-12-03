import { describe, expect, it } from "vite-plus/test";
import { TriangleAlert } from "lucide-react";
import { Button } from "@/components/ui/button";
import { render } from "../../../test/render";
import { Alert, AlertAction, AlertDescription, AlertTitle, ErrorAlert } from "./alert";

const long =
  "The modsecurity nginx module is off, so profiles are not applied until it is turned on again.";

type Case = { icon: boolean; title: boolean; width: number; buttons: string[] };
const cases: Case[] = [];
for (const icon of [true, false])
  for (const title of [true, false])
    for (const width of [600, 360])
      for (const buttons of [["nginx modules"], ["Go"], ["Accept data", "Enable firewall"]])
        cases.push({ icon, title, width, buttons });

function box(el: Element) {
  return el.getBoundingClientRect();
}

describe("kit Alert with an action", () => {
  it.each(cases)("keeps the action clear of the text: %o", async (c) => {
    await using screen = await render(
      <div style={{ width: c.width }}>
        <Alert variant="warning">
          {c.icon ? <TriangleAlert /> : null}
          {c.title ? <AlertTitle>Web application firewall</AlertTitle> : null}
          <AlertDescription>{long}</AlertDescription>
          <AlertAction>
            {c.buttons.map((b) => (
              <Button key={b} size="sm" variant="outline">
                {b}
              </Button>
            ))}
          </AlertAction>
        </Alert>
      </div>,
    );
    const alert = screen.container.querySelector("[data-slot=alert]")!;
    const action = alert.querySelector("[data-slot=alert-action]")!;
    const a = box(alert);
    const act = box(action);
    expect(act.right).toBeLessThanOrEqual(a.right);
    expect(act.left).toBeGreaterThanOrEqual(a.left);
    expect(act.top).toBeGreaterThanOrEqual(a.top);
    expect(act.bottom).toBeLessThanOrEqual(a.bottom);
    const narrow = a.width < 448;
    for (const sel of ["[data-slot=alert-description]", "[data-slot=alert-title]"]) {
      const el = alert.querySelector(sel);
      if (!el) continue;
      const r = box(el);
      if (narrow) {
        expect(act.top).toBeGreaterThanOrEqual(r.bottom);
        expect(act.left).toBeGreaterThanOrEqual(r.left - 0.5);
        expect(r.width).toBeGreaterThan(a.width * 0.7);
      } else {
        expect(r.right).toBeLessThanOrEqual(act.left);
        expect(r.width).toBeGreaterThan(a.width * 0.4);
      }
      expect(el.scrollWidth).toBeLessThanOrEqual(el.clientWidth);
    }
    for (const b of action.querySelectorAll("[data-slot=button]")) {
      const r = box(b);
      expect(r.right).toBeLessThanOrEqual(a.right);
      expect(b.scrollWidth).toBeLessThanOrEqual(b.clientWidth);
    }
    const svg = alert.querySelector(":scope > svg");
    if (svg) {
      const s = box(svg);
      const text = box(alert.querySelector("[data-slot=alert-description]")!);
      expect(s.right).toBeLessThanOrEqual(text.left);
    }
  });

  it("leaves alerts without an action as stock lays them out", async () => {
    await using screen = await render(
      <div style={{ width: 600 }}>
        <Alert>
          <TriangleAlert />
          <AlertDescription>{long}</AlertDescription>
        </Alert>
      </div>,
    );
    const alert = screen.container.querySelector<HTMLElement>("[data-slot=alert]")!;
    expect(getComputedStyle(alert).paddingRight).toBe(getComputedStyle(alert).paddingLeft);
    expect(getComputedStyle(alert).gridTemplateColumns.split(" ")).toHaveLength(2);
  });

  const plain: { icon: boolean; action: boolean; width: number }[] = [];
  for (const icon of [true, false])
    for (const action of [true, false])
      for (const width of [600, 360]) plain.push({ icon, action, width });

  it.each(plain)("centers a description without a title: %o", async (c) => {
    await using screen = await render(
      <div style={{ width: c.width }}>
        <Alert>
          {c.icon ? <TriangleAlert /> : null}
          <AlertDescription>Short notice.</AlertDescription>
          {c.action ? (
            <AlertAction>
              <Button size="sm" variant="outline">
                nginx modules
              </Button>
            </AlertAction>
          ) : null}
        </Alert>
      </div>,
    );
    const alert = screen.container.querySelector<HTMLElement>("[data-slot=alert]")!;
    const a = box(alert);
    const d = box(alert.querySelector("[data-slot=alert-description]")!);
    const act = alert.querySelector("[data-slot=alert-action]");
    const narrow = a.width < 448;
    const top = d.top - a.top;
    const bottom = act && narrow ? box(act).bottom : d.bottom;
    expect(Math.abs(top - (a.bottom - bottom))).toBeLessThanOrEqual(1);
    if (act && !narrow) {
      const r = box(act);
      expect(Math.abs(r.top - a.top - (a.bottom - r.bottom))).toBeLessThanOrEqual(1);
    }
    const svg = alert.querySelector(":scope > svg");
    if (svg) {
      const s = box(svg);
      const line = parseFloat(
        getComputedStyle(alert.querySelector("[data-slot=alert-description]")!).lineHeight,
      );
      const mid = s.top + s.height / 2 - d.top;
      expect(Math.abs(mid - line / 2)).toBeLessThanOrEqual(1);
    }
  });
});

describe("kit ErrorAlert", () => {
  it.each([600, 320])("keeps long ids and line breaks inside at %i px", async (width) => {
    const id = "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08".repeat(3);
    await using screen = await render(
      <div style={{ width }}>
        <ErrorAlert>{`restore failed\ninstance ${id}`}</ErrorAlert>
      </div>,
    );
    const alert = screen.getByRole("alert").element();
    const text = alert.querySelector("[data-slot=alert-description]")!;
    expect(box(text).right).toBeLessThanOrEqual(box(alert).right);
    expect(text.scrollWidth).toBeLessThanOrEqual(text.clientWidth);
    expect(text.getClientRects().length).toBeGreaterThan(0);
    expect((text as HTMLElement).innerText.split("\n")[0]).toBe("restore failed");
    expect(alert.querySelector("svg")).not.toBeNull();
  });
});
