import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { findProblems } from "../../../e2e/checks";
import { render } from "../../../test/render";
import LogRotationSheet from "./LogRotationSheet";

beforeEach(() => {
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname;
    const body = path.endsWith("/settings")
      ? {
          web: { compress: true, daily: true, keep: 7, keep_mb: 700, max_size_mb: 100 },
          containers: { driver: "json-file", max_file: 3, max_size: "10m" },
          journal: { max_use: "500M", max_age_days: 30 },
        }
      : { items: [] };
    return new Response(JSON.stringify(body), {
      headers: { "Content-Type": "application/json" },
    });
  });
});
afterEach(async () => {
  vi.unstubAllGlobals();
  await page.viewport(1440, 900);
});

for (const width of [400, 1440])
  it(`fits the rotation sheet into ${width} px without sideways scrolling`, async () => {
    await page.viewport(width, 900);
    await using screen = await render(<LogRotationSheet open />);
    await expect.element(screen.getByText("Rotate at size")).toBeVisible();
    const body = document.querySelector<HTMLElement>(
      "[data-slot=sheet-content] [data-slot=sheet-body]",
    )!;
    expect(body.scrollWidth).toBeLessThanOrEqual(body.clientWidth);
    expect(findProblems().filter((p) => p.startsWith("focus ring"))).toEqual([]);
  });
