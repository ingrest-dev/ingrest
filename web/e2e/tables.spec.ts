import { expect, type Page, test } from "@playwright/test";
import { routes } from "./routes";

const allowed = { TH: ["12px"], TD: ["12px", "14px"] };

function badCells(page: Page) {
  return page.evaluate((sizes) => {
    const out = new Set<string>();
    for (const cell of document.querySelectorAll<HTMLElement>("main th, main td")) {
      const walker = document.createTreeWalker(cell, NodeFilter.SHOW_TEXT);
      for (let n = walker.nextNode(); n; n = walker.nextNode()) {
        if (!n.textContent?.trim() || !n.parentElement) continue;
        if (n.parentElement.closest("button, input, select, [role=combobox], [data-slot=badge]"))
          continue;
        const size = getComputedStyle(n.parentElement).fontSize;
        if (!sizes[cell.tagName as keyof typeof sizes].includes(size))
          out.add(`${cell.tagName} ${size}: ${n.textContent.trim().slice(0, 30)}`);
      }
    }
    return [...out].slice(0, 5);
  }, allowed);
}

for (const route of routes()) {
  if (route.includes(":") || route === "api-reference") continue;
  test(`table fonts /${route}`, async ({ page }) => {
    await page.goto(`/${route}`);
    await page.locator("main").first().waitFor();
    await page.waitForLoadState("networkidle");
    const found: string[] = (await badCells(page)).map((c) => `first tab: ${c}`);
    const tabs = page.locator("main [role=tab]:not([href]):not([disabled])");
    for (let i = 0; i < (await tabs.count()); i++) {
      const tab = tabs.nth(i);
      const name = (await tab.textContent({ timeout: 1000 }).catch(() => ""))?.trim();
      if (!name) continue;
      await tab.click({ timeout: 2000 }).catch(() => {});
      await page.waitForLoadState("networkidle");
      found.push(...(await badCells(page)).map((c) => `${name}: ${c}`));
    }
    expect(found).toEqual([]);
  });
}
