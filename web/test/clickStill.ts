import { expect } from "vite-plus/test";
import type { Locator } from "vite-plus/test/browser";

export async function clickStill(target: Locator) {
  let last = "";
  await expect
    .poll(() => {
      const el = target.query();
      const rect = JSON.stringify(el?.getBoundingClientRect());
      const moved = rect !== last;
      last = rect;
      return (
        !!el &&
        !moved &&
        !el.closest("[data-starting-style]") &&
        !document
          .getAnimations()
          .some((a) => (a.effect as KeyframeEffect | null)?.target?.contains(el))
      );
    })
    .toBe(true);
  await target.click();
}
