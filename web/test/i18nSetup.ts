import { i18n, loadLocale } from "@/i18n";

await Promise.all([loadLocale("en"), loadLocale("ru")]);
await i18n.changeLanguage("en");
