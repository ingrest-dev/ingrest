import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { expect, test } from "@playwright/test";
import { findProblems } from "./checks";
import { intercept } from "./data";
import { measure, type Issue, type Sample } from "./measure";
import { routes } from "./routes";
import { walk } from "./walker";

const out = process.env.AUDIT_OUT ?? "../docs.local/ui-audit";
const slug = (text: string) => text.replace(/[^\w-]+/g, "_").replace(/^_+|_+$/g, "") || "dashboard";

for (const route of routes()) {
  test(`audit /${route}`, async ({ page }, info) => {
    const params = JSON.parse(readFileSync(".e2e/params.json", "utf8")) as Record<
      string,
      string | undefined
    >;
    const path = route.includes(":") ? route.replace(/:\w+/, params[route] ?? "") : route;
    test.skip(route.includes(":") && !params[route], "no fixture for this page");
    test.skip(route === "api-reference", "third-party content");
    const { locale, theme } = info.project.metadata as { locale: string; theme: string };
    await page.addInitScript(
      ([l, t]) => {
        localStorage.setItem("ingrest.locale", l!);
        localStorage.setItem("ingrest.theme", t!);
      },
      [locale, theme],
    );
    const dir = `${out}/raw/${info.project.name}`;
    const shots = `${out}/shots/${info.project.name}`;
    mkdirSync(dir, { recursive: true });
    mkdirSync(shots, { recursive: true });
    const found = new Map<string, Issue & { step: string; shot: string }>();
    const samples = new Map<string, Sample & { step: string }>();
    const blocked: string[] = [];
    let shotCount = 0;
    await page.goto("/");
    await intercept(page, "real", blocked);
    await page.goto(`/${path}`);
    await walk(page, { buttons: true, budget: 120_000 }, async (step) => {
      const { issues, samples: seen } = await page.evaluate(measure);
      for (const problem of await page.evaluate(findProblems))
        issues.push({ rule: "layout", label: problem, detail: "", where: "", box: [] });
      for (const s of seen) {
        const key = `${s.kind}|${s.value}|${s.label}|${s.where}`;
        if (!samples.has(key)) samples.set(key, { ...s, step });
      }
      const fresh = issues.filter((i) => !found.has(`${i.rule}|${i.label}|${i.detail}|${i.where}`));
      if (!fresh.length) return;
      const shot = `${shots}/${slug(route)}-${++shotCount}.png`;
      await page.evaluate(
        (boxes) => {
          for (const [x, y, w, h] of boxes) {
            const mark = document.createElement("div");
            mark.dataset.auditMark = "";
            mark.style.cssText = `position:fixed;left:${x! - 3}px;top:${y! - 3}px;width:${w! + 6}px;height:${h! + 6}px;border:2px solid #f0f;border-radius:4px;z-index:2147483647;pointer-events:none`;
            document.body.append(mark);
          }
        },
        fresh.filter((i) => i.box.length).map((i) => i.box),
      );
      await page.screenshot({ path: shot });
      await page.evaluate(() =>
        document.querySelectorAll("[data-audit-mark]").forEach((m) => m.remove()),
      );
      for (const i of fresh)
        found.set(`${i.rule}|${i.label}|${i.detail}|${i.where}`, {
          ...i,
          step,
          shot: shot.slice(out.length + 1),
        });
    });
    await expect(page).not.toHaveURL(/\/login/);
    writeFileSync(
      `${dir}/${slug(route)}.json`,
      JSON.stringify(
        {
          route: `/${route}`,
          project: info.project.name,
          issues: [...found.values()],
          samples: [...samples.values()],
        },
        null,
        1,
      ),
    );
  });
}
