import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { SidebarProvider } from "@/components/ui/sidebar";
import { themePref } from "@/composables/theme";
import { i18n } from "@/i18n";
import { render } from "../../../test/render";
import UserMenu from "./UserMenu";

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

const radios = () =>
  [...document.querySelectorAll("[role=menuitemradio]")].map((r) => [
    r.textContent?.trim(),
    r.getAttribute("aria-checked"),
  ]);

it("theme and language are submenus with plain names and the current one checked", async () => {
  await page.viewport(1440, 900);
  await using screen = await render(
    <SidebarProvider>
      <div className="w-60">
        <UserMenu />
      </div>
    </SidebarProvider>,
  );
  await screen.getByRole("button", { name: /admin/ }).click();
  const theme = page.getByRole("menuitem", { name: /Theme/ });
  await expect.poll(() => theme.element().textContent).toContain("System");
  await theme.hover();
  await expect.poll(radios).toEqual([
    ["System", "true"],
    ["Light", "false"],
    ["Dark", "false"],
  ]);
  await page.getByRole("menuitemradio", { name: "Dark" }).click();
  expect(themePref.get()).toBe("dark");
  await expect.poll(radios).toEqual([
    ["System", "false"],
    ["Light", "false"],
    ["Dark", "true"],
  ]);

  const language = page.getByRole("menuitem", { name: /Language/ });
  await expect.poll(() => language.element().textContent).toContain("English");
  await language.hover();
  await expect.poll(radios).toEqual([
    ["English", "true"],
    ["Русский", "false"],
  ]);
  await page.getByRole("menuitemradio", { name: "Русский" }).click();
  await expect.poll(() => i18n.language).toBe("ru");
});
