import { env } from "node:process";
import { test } from "@playwright/test";

test("sign in", async ({ page }) => {
  await page.goto(env.INGREST_ENTRY!);
  await page.getByRole("textbox", { name: "Username" }).fill(env.INGREST_USER!);
  await page.getByRole("textbox", { name: "Password" }).fill(env.INGREST_PASSWORD!);
  await page.getByRole("button", { name: "Sign in" }).click();
  await page.waitForURL((url) => url.pathname !== "/login");
  await page.context().storageState({ path: ".e2e/state.json" });
});
