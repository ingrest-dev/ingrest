import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { render } from "../../../test/render";
import CommandPalette from "./CommandPalette";

beforeEach(() => {
  vi.stubGlobal("fetch", async () =>
    Response.json({ items: [] }, { headers: { "Content-Type": "application/json" } }),
  );
});
afterEach(() => vi.unstubAllGlobals());

it("ignores keydown events without a key, as browser autofill sends them", async () => {
  await page.viewport(1440, 900);
  const opened: boolean[] = [];
  const errors: string[] = [];
  const onError = (e: ErrorEvent) => {
    errors.push(e.message);
    e.preventDefault();
  };
  window.addEventListener("error", onError);
  try {
    await using _screen = await render(<CommandPalette onOpenChange={(v) => opened.push(v)} />);
    window.dispatchEvent(new Event("keydown"));
    window.dispatchEvent(new KeyboardEvent("keydown", { ctrlKey: true }));
    expect(errors).toEqual([]);
    expect(opened).toEqual([]);
    window.dispatchEvent(new KeyboardEvent("keydown", { key: "K", ctrlKey: true }));
    expect(opened).toEqual([true]);
  } finally {
    window.removeEventListener("error", onError);
  }
});
