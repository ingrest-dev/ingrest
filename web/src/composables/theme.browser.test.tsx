import { afterEach, expect, test, vi } from "vite-plus/test";
import html from "../../index.html?raw";
import { act, render } from "../../test/render";
import { themePref, useApplyTheme, type ThemePref } from "./theme";

const system = vi.hoisted(() => {
  const query = "(prefers-color-scheme: dark)";
  const listeners = new Set<() => void>();
  const state = {
    dark: false,
    set(dark: boolean) {
      state.dark = dark;
      for (const fn of listeners) fn();
    },
  };
  const real = window.matchMedia.bind(window);
  const media = {
    media: query,
    get matches() {
      return state.dark;
    },
    addEventListener: (_: string, fn: () => void) => void listeners.add(fn),
    removeEventListener: (_: string, fn: () => void) => void listeners.delete(fn),
  } as unknown as MediaQueryList;
  window.matchMedia = (q: string) => (q === query ? media : real(q));
  return state;
});

const page = new DOMParser().parseFromString(html, "text/html");
const boot = page.querySelector("script:not([src])")?.textContent ?? "";
const root = document.documentElement;

function reload() {
  root.classList.remove("dark");
  const script = document.createElement("script");
  script.textContent = boot;
  document.head.append(script);
  script.remove();
  return root.classList.contains("dark");
}

function Applied() {
  useApplyTheme();
  return null;
}

afterEach(() => {
  vi.restoreAllMocks();
  localStorage.removeItem("ingrest.theme");
  root.classList.remove("dark");
});

type Step = { pref: ThemePref } | { system: boolean };

const steps: Step[] = [
  { pref: "dark" },
  { system: true },
  { pref: "light" },
  { system: false },
  { pref: "auto" },
  { system: true },
  { pref: "dark" },
  { system: false },
  { pref: "auto" },
  { pref: "light" },
  { system: true },
  { pref: "auto" },
  { system: false },
];

test("a reload paints the theme the app applies after every switch", async () => {
  expect(boot).toContain("ingrest.theme");
  await using _screen = await render(<Applied />);
  for (const step of steps) {
    await act(() => ("pref" in step ? themePref.set(step.pref) : system.set(step.system)));
    const pref = themePref.get();
    const applied = root.classList.contains("dark");
    expect(applied, JSON.stringify(step)).toBe(pref === "auto" ? system.dark : pref === "dark");
    expect(reload(), JSON.stringify(step)).toBe(applied);
  }
});

test("a missing, unknown or unreadable stored theme boots like auto", () => {
  for (const dark of [false, true]) {
    system.set(dark);
    localStorage.removeItem("ingrest.theme");
    expect(reload()).toBe(dark);
    localStorage.setItem("ingrest.theme", "sepia");
    expect(reload()).toBe(dark);
    vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => {
      throw new DOMException("denied", "SecurityError");
    });
    expect(reload()).toBe(dark);
    vi.restoreAllMocks();
  }
});
