import { readFileSync } from "node:fs";
import { expect, test } from "@playwright/test";
import { findProblems } from "./checks";
import { intercept, type Mode } from "./data";
import { routes } from "./routes";
import { walk } from "./walker";

const modes: Mode[] = ["real", "empty", "long"];
const skippedInMocks = new Set(["api-reference", "terminal"]);

for (const route of routes()) {
  for (const mode of modes) {
    test(`/${route} ${mode}`, async ({ page }, info) => {
      test.skip(mode !== "real" && skippedInMocks.has(route), "third-party or live content");
      const params = JSON.parse(readFileSync(".e2e/params.json", "utf8")) as Record<
        string,
        string | undefined
      >;
      const path = route.includes(":") ? route.replace(/:\w+/, params[route] ?? "") : route;
      test.skip(route.includes(":") && !params[route], "no fixture for this page");

      const { locale, theme } = info.project.metadata as { locale: string; theme: string };
      await page.addInitScript(
        ([l, t]) => {
          localStorage.setItem("ingrest.locale", l!);
          localStorage.setItem("ingrest.theme", t!);
        },
        [locale, theme],
      );

      const problems = new Set<string>();
      const blocked: string[] = [];
      page.on("pageerror", (error) => problems.add(`exception: ${error.message.slice(0, 160)}`));
      page.on("console", (message) => {
        if (
          message.type() === "error" &&
          !/Failed to load resource|net::ERR|WebSocket/.test(message.text())
        )
          problems.add(`console: ${message.text().slice(0, 160)}`);
      });
      page.on("response", (response) => {
        if (!response.url().includes("/api/")) return;
        const rejected =
          mode === "real" &&
          response.request().method() === "GET" &&
          [400, 422].includes(response.status());
        if (response.status() >= 500 || rejected) {
          problems.add(
            `server answered ${response.status()}: GET ${new URL(response.url()).pathname}`,
          );
        }
      });

      await page.goto("/");
      await intercept(page, mode, blocked);
      await page.goto(`/${path}`);
      let steps = 0;
      await walk(
        page,
        { buttons: mode === "real" || (mode === "long" && locale === "en"), budget: 45_000 },
        async (step) => {
          steps++;
          if (process.env.E2E_TRACE) console.log("STEP", step);
          for (const problem of await page.evaluate(findProblems))
            problems.add(`${step}: ${problem}`);
        },
      );

      await expect(page).not.toHaveURL(/\/login/);
      info.annotations.push({ type: "steps", description: String(steps) });
      expect([...problems], `on /${path} (${mode})`).toEqual([]);
    });
  }
}
