import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { enableMapSet } from "immer";
import { page, userEvent } from "vite-plus/test/browser";
import { tx } from "@/i18n";
import { render } from "../../test/render";
import LogsPage from "./LogsPage";

enableMapSet();

beforeEach(() => {
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    if (path !== "/logs") return new Response("{}", { status: 404 });
    return new Response(
      JSON.stringify({
        backend: "local",
        from: "2026-11-23T00:00:00Z",
        to: "2026-11-23T01:00:00Z",
        histogram: [],
        lines: [],
        matched: 0,
        sources: [],
      }),
      { headers: { "Content-Type": "application/json" } },
    );
  });
});
afterEach(() => {
  vi.unstubAllGlobals();
});

it("switches live as a toggle", async () => {
  await page.viewport(1440, 900);
  await using screen = await render(<LogsPage />, { path: "/logs" });
  const live = screen.getByRole("button", { name: tx("logs.live") });
  await expect.element(live).toHaveAttribute("aria-pressed", "true");
  expect(Math.round(live.element().getBoundingClientRect().height)).toBe(32);
  await userEvent.click(live);
  await expect.element(live).toHaveAttribute("aria-pressed", "false");
  await userEvent.click(live);
  await expect.element(live).toHaveAttribute("aria-pressed", "true");
});

it("shows back to live as an action for a custom window", async () => {
  await page.viewport(1440, 900);
  await using screen = await render(<LogsPage />, {
    path: "/logs?from=2026-11-20T00:00:00Z&to=2026-11-21T00:00:00Z",
  });
  const back = screen.getByRole("button", { name: tx("logs.backToLive") });
  await expect.element(back).toBeVisible();
  expect(back.element().hasAttribute("aria-pressed")).toBe(false);
  await userEvent.click(back);
  const live = screen.getByRole("button", { name: tx("logs.live") });
  await expect.element(live).toHaveAttribute("aria-pressed", "true");
});
