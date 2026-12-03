import i18next from "i18next";
import { initReactI18next } from "react-i18next";
import type en from "./locales/en";

export const locales = [
  { code: "en", label: "English" },
  { code: "ru", label: "Русский" },
] as const;

export type Locale = (typeof locales)[number]["code"];

declare module "i18next" {
  interface CustomTypeOptions {
    resources: { translation: typeof en };
    returnEmptyString: true;
  }
}

export function initialLocale(): Locale {
  try {
    const saved = localStorage.getItem("ingrest.locale");
    if (locales.some((l) => l.code === saved)) return saved as Locale;
  } catch {
    return "en";
  }
  return "en";
}

const bundles: Record<Locale, () => Promise<{ default: unknown }>> = {
  en: () => import("./locales/en"),
  ru: () => import("./locales/ru"),
};

export const i18n = i18next.createInstance();

void i18n.use(initReactI18next).init({
  fallbackLng: false,
  resources: {},
  interpolation: { escapeValue: false },
  initAsync: false,
  returnNull: false,
  returnEmptyString: true,
});

export async function loadLocale(code: Locale) {
  if (i18n.hasResourceBundle(code, "translation")) return;
  const { default: bundle } = await bundles[code]();
  i18n.addResourceBundle(code, "translation", bundle);
}

export async function startI18n() {
  const code = initialLocale();
  await loadLocale(code);
  await i18n.changeLanguage(code);
  document.documentElement.lang = code;
}

export const t = i18n.t.bind(i18n);

export function currentLocale(): Locale {
  return i18n.language === "ru" ? "ru" : "en";
}

export async function setLocale(code: Locale) {
  await loadLocale(code);
  await i18n.changeLanguage(code);
  document.documentElement.lang = code;
  try {
    localStorage.setItem("ingrest.locale", code);
  } catch {
    return;
  }
}

export function tx(key: string, options?: Record<string, unknown>): string {
  return i18n.t(key as never, options as never) as unknown as string;
}
