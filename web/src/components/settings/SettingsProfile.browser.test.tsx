import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { render } from "../../../test/render";
import { themePref } from "@/composables/theme";
import { i18n } from "@/i18n";
import SettingsProfile from "./SettingsProfile";

beforeEach(() => {
  themePref.set("auto");
  vi.stubGlobal("fetch", async () =>
    Response.json({ username: "admin" }, { headers: { "Content-Type": "application/json" } }),
  );
});
afterEach(async () => {
  themePref.set("auto");
  vi.unstubAllGlobals();
  await i18n.changeLanguage("en");
  localStorage.removeItem("ingrest.locale");
});

const options = () =>
  [...document.querySelectorAll<HTMLElement>("[role=option]")]
    .filter((o) => o.checkVisibility() && !o.closest("[data-closed]"))
    .map((o) => o.textContent?.trim());

it("theme and language are dropdowns with plain names, and a pick applies at once", async () => {
  await using screen = await render(<SettingsProfile />);
  const theme = screen.getByLabelText("Theme");
  const language = screen.getByLabelText("Language");
  await expect.poll(() => theme.element().textContent).toContain("System");
  await expect.poll(() => language.element().textContent).toContain("English");

  await theme.click();
  await expect.poll(options).toEqual(["System", "Light", "Dark"]);
  await page.getByRole("option", { name: "Dark" }).click();
  await expect.poll(() => theme.element().textContent).toContain("Dark");
  expect(themePref.get()).toBe("dark");

  await language.click();
  await expect.poll(options).toEqual(["English", "Русский"]);
  await page.getByRole("option", { name: "Русский" }).click();
  await expect.poll(() => i18n.language).toBe("ru");
  await expect.poll(() => screen.getByLabelText("Язык").element().textContent).toContain("Русский");
});
