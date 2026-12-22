import { afterEach, expect, it, vi } from "vite-plus/test";
import {
  backupPanelUrl,
  clearPanelRestore,
  markPanelRestore,
  panelRestoreMark,
} from "./panelRestore";

const stored = new Map<string, string>();

vi.hoisted(() => {
  vi.stubGlobal("sessionStorage", {
    getItem: (k: string) => stored.get(k) ?? null,
    setItem: (k: string, v: string) => stored.set(k, v),
    removeItem: (k: string) => stored.delete(k),
  });
});

const here = new URL("https://panel.example.com:22797/currententry/backups");

it.each([
  [":24999", "/backupentry", "https://panel.example.com:24999/backupentry/"],
  ["0.0.0.0:24999", "/backupentry/", "https://panel.example.com:24999/backupentry/"],
  ["[::]:24999", "", "https://panel.example.com:24999/"],
  ["192.0.2.5:24999", "/", "https://192.0.2.5:24999/"],
  ["[2001:db8::5]:24999", "/e", "https://[2001:db8::5]:24999/e/"],
  ["127.0.0.1:24999", "/e", ""],
  ["[::1]:24999", "/e", ""],
  ["localhost:24999", "/e", ""],
  ["nonsense", "/e", ""],
])("backup address %s %s", (listen, entry, want) => {
  expect(backupPanelUrl(listen, entry, here)).toBe(want);
});

afterEach(() => clearPanelRestore());

it("keeps the restore mark for an hour", () => {
  const at = Date.now();
  markPanelRestore({ at, account: "a", set: "s", setId: "i", snapshot: "x" });
  expect(panelRestoreMark(at + 59 * 60_000)?.account).toBe("a");
  expect(panelRestoreMark(at + 61 * 60_000)).toBeNull();
  expect(panelRestoreMark(at)).toBeNull();
});
