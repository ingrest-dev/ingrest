import { afterEach, expect, it } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { i18n } from "@/i18n";
import { render } from "../../test/render";
import AuthShell from "./AuthShell";

afterEach(async () => {
  await i18n.changeLanguage("en");
  localStorage.removeItem("ingrest.locale");
});

it("the sign-in page picks the language from a dropdown of plain names", async () => {
  await using screen = await render(<AuthShell title="Sign in" />);
  const language = screen.getByRole("combobox", { name: "Language" });
  await expect.poll(() => language.element().textContent).toContain("English");
  await language.click();
  expect([...document.querySelectorAll("[role=option]")].map((o) => o.textContent?.trim())).toEqual(
    ["English", "Русский"],
  );
  await page.getByRole("option", { name: "Русский" }).click();
  await expect.poll(() => i18n.language).toBe("ru");
  await expect
    .poll(() => screen.getByRole("combobox", { name: "Язык" }).element().textContent)
    .toContain("Русский");
});
