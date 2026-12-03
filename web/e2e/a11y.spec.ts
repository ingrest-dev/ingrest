import AxeBuilder from "@axe-core/playwright";
import { expect, test } from "@playwright/test";
import { routes } from "./routes";

const failing = new Set(["critical", "serious"]);

test.describe.configure({ mode: "parallel" });

for (const route of routes()) {
  if (route.includes(":") || route === "api-reference") continue;
  test(`a11y /${route}`, async ({ page }) => {
    await page.goto(`/${route}`);
    await page.locator("main").first().waitFor();
    await page.waitForLoadState("networkidle");
    const { violations } = await new AxeBuilder({ page })
      .withTags(["wcag2a", "wcag2aa"])
      .disableRules(["color-contrast"])
      .analyze();
    const found = violations
      .filter((v) => failing.has(v.impact ?? ""))
      .map(
        (v) =>
          `${v.id}: ${v.nodes
            .map((n) => n.target.join(" "))
            .slice(0, 5)
            .join(", ")}`,
      );
    expect(found).toEqual([]);
  });
}
