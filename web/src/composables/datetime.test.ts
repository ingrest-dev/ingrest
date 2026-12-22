import { afterEach, expect, test } from "vite-plus/test";
import { i18n } from "@/i18n";
import {
  formatServerTime,
  formatWeekday,
  serverZoneMark,
  setServerZone,
  wallClock,
} from "./datetime";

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

test("server times carry the server zone only when it differs from the browser", () => {
  const zone = process.env.TZ;
  const at = "2026-12-19T07:59:29Z";
  try {
    process.env.TZ = "Europe/Helsinki";
    const marks = [];
    for (const tz of [
      "",
      "Europe/Helsinki",
      "UTC",
      "Asia/Tokyo",
      "Asia/Kolkata",
      "America/St_Johns",
    ]) {
      setServerZone(tz);
      marks.push(serverZoneMark(at));
    }
    expect(marks).toEqual(["", "", "UTC", "UTC+9", "UTC+5:30", "UTC−3:30"]);
    setServerZone("UTC");
    expect(formatServerTime(at)).toMatch(/07:59:29 UTC$/);
    process.env.TZ = "UTC";
    expect(serverZoneMark(at)).toBe("");
  } finally {
    process.env.TZ = zone;
  }
});
