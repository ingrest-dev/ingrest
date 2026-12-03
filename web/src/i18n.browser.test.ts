import { afterEach, expect, it, vi } from "vite-plus/test";
import { initialLocale } from "./i18n";

afterEach(() => {
  localStorage.removeItem("ingrest.locale");
  vi.restoreAllMocks();
});

it("starts in English for every browser and keeps only a known saved choice", () => {
  vi.spyOn(navigator, "language", "get").mockReturnValue("ru-RU");
  localStorage.removeItem("ingrest.locale");
  expect(initialLocale()).toBe("en");
  localStorage.setItem("ingrest.locale", "ru");
  expect(initialLocale()).toBe("ru");
  localStorage.setItem("ingrest.locale", "de");
  expect(initialLocale()).toBe("en");
});
