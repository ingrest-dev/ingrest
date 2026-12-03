import type { Page } from "@playwright/test";

export type Visit = (step: string) => Promise<void>;
export type WalkOptions = { buttons: boolean; budget: number };

const passiveLabels = /^(Toggle Sidebar|Theme|Notifications|Jobs)$/;
const overlays = ":is([data-slot=dialog-content],[data-slot=sheet-content])";
const settle = 200;

export async function settled(page: Page) {
  await page.waitForLoadState("networkidle", { timeout: 4000 }).catch(() => undefined);
}

export async function quiet(page: Page) {
  await page.waitForTimeout(settle);
  await page.evaluate(async () => {
    const moving = () =>
      document
        .getAnimations()
        .some(
          (animation) =>
            animation.playState === "running" &&
            animation.effect?.getTiming().iterations !== Infinity,
        );
    let still = 0;
    for (let tick = 0; tick < 12 && still < 2; tick++) {
      await new Promise((done) => setTimeout(done, 100));
      still = moving() ? 0 : still + 1;
    }
  });
}

export async function walk(page: Page, options: WalkOptions, visit: Visit) {
  const deadline = Date.now() + options.budget;
  const spent = () => Date.now() > deadline;
  const look = async (step: string) => {
    await quiet(page);
    await visit(step);
  };

  async function close(url: string) {
    await page.keyboard.press("Escape");
    await page.waitForTimeout(80);
    if (
      await page
        .locator(
          "[data-slot=dialog-content],[data-slot=sheet-content],[data-slot=alert-dialog-content]",
        )
        .count()
    ) {
      await page.keyboard.press("Escape");
      await page.waitForTimeout(80);
    }
    if (page.url() !== url) {
      await page.goto(url);
      await settled(page);
    }
  }

  async function selects(step: string) {
    const all = page.locator(`${overlays} [data-slot=select-trigger]`);
    const total = Math.min(await all.count(), 5);
    for (let index = 0; index < total && !spent(); index++) {
      const target = all.nth(index);
      if (
        !(await target.isVisible().catch(() => false)) ||
        !(await target.isEnabled().catch(() => false))
      )
        continue;
      if (
        await target.click({ timeout: 1500 }).then(
          () => false,
          () => true,
        )
      )
        continue;
      await look(`${step} > select ${index}`);
      await page.keyboard.press("Escape");
      await page
        .locator("[data-slot=select-content]")
        .waitFor({ state: "detached", timeout: 1500 })
        .catch(() => undefined);
      await page.waitForTimeout(250);
    }
  }

  async function overlay(step: string) {
    const tabs = page.locator(`${overlays} [role=tab]`);
    const total = Math.min(await tabs.count(), 8);
    for (let index = 0; index < total && !spent(); index++) {
      const tab = tabs.nth(index);
      if ((await tab.getAttribute("data-active").catch(() => null)) !== null) continue;
      if (!(await tab.isEnabled().catch(() => false))) continue;
      const failed = await tab.click({ timeout: 1500 }).then(
        () => "",
        (error: Error) => error.message.slice(0, 160),
      );
      if (failed && process.env.E2E_TRACE)
        console.log("MISS", step, index, failed.replace(/\s+/g, " "));
      if (failed) continue;
      await look(`${step} > tab ${index}`);
      await selects(`${step} > tab ${index}`);
    }
    await selects(step);
  }

  async function clickAll(selector: string, step: string, limit: number) {
    const url = page.url();
    await settled(page);
    for (let index = 0; index < limit && !spent(); index++) {
      if (index >= (await page.locator(selector).count())) break;
      const target = page.locator(selector).nth(index);
      const label = (
        (await target.getAttribute("aria-label").catch(() => "")) ||
        (await target.textContent().catch(() => "")) ||
        ""
      )
        .trim()
        .slice(0, 30);
      if (passiveLabels.test(label)) continue;
      if (
        !(await target.isVisible().catch(() => false)) ||
        !(await target.isEnabled().catch(() => false))
      )
        continue;
      if (
        await target.click({ timeout: 1500 }).then(
          () => false,
          () => true,
        )
      )
        continue;
      await look(`${step} "${label}"`);
      await overlay(`${step} "${label}"`);
      await close(url);
    }
  }

  await settled(page);
  await look("page");
  await clickAll("main [role=tab]", "tab", 12);
  await clickAll("main nav button:not([aria-haspopup]), main [data-section]", "section", 14);
  await clickAll("main [data-slot=select-trigger]", "select", 10);
  if (options.buttons) {
    await clickAll('main [data-slot=button]:not([aria-haspopup="menu"])', "button", 20);
    await clickAll('main [data-slot=button][aria-haspopup="menu"]', "menu", 6);
  }
}
