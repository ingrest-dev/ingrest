import { describe, expect, it } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { findProblems } from "../../e2e/checks";
import { render, theme } from "../../test/render";
import UiPage from "./UiPage";

const cases = [
  { width: 1440, mode: "light" },
  { width: 400, mode: "dark" },
] as const;

describe("UiPage", () => {
  for (const { width, mode } of cases) {
    it(`has no layout problems at ${width} ${mode}`, async () => {
      await page.viewport(width, 900);
      using _theme = theme(mode);
      await using screen = await render(<UiPage />, { path: "/ui" });
      await expect.element(screen.getByRole("heading", { level: 1 }).first()).toBeVisible();
      expect(findProblems()).toEqual([]);
    });
  }
});
