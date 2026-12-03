import { afterEach, expect, test } from "vite-plus/test";
import { i18n } from "@/i18n";
import { formatWeekday, setServerZone, wallClock } from "./datetime";

afterEach(async () => {
  setServerZone("");
  await i18n.changeLanguage("en");
});

test("formatWeekday follows the UI language", async () => {
  const sunday = new Date(2026, 0, 4, 12);
  await i18n.changeLanguage("en");
  expect(formatWeekday(sunday)).toBe("Sun");
  await i18n.changeLanguage("ru");
  expect(formatWeekday(sunday)).toBe("вс");
});

test("wallClock reads the server zone and falls back to local time", () => {
  const at = new Date(Date.UTC(2026, 0, 4, 23, 30));
  setServerZone("Asia/Tokyo");
  const tokyo = wallClock(at);
  expect([tokyo.getDate(), tokyo.getHours(), tokyo.getMinutes()]).toEqual([5, 8, 30]);
  setServerZone("Not/AZone");
  expect(wallClock(at).getTime()).toBe(at.getTime());
});
