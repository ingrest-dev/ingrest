import { useEffect, useSyncExternalStore } from "react";
import { localStore, useStore } from "@/lib/store";

export type ThemePref = "auto" | "light" | "dark";

export const themePref = localStore<ThemePref>(
  "ingrest.theme",
  "auto",
  (v): v is ThemePref => v === "auto" || v === "light" || v === "dark",
);

const media = window.matchMedia("(prefers-color-scheme: dark)");

function systemDark() {
  return media.matches;
}

function subscribeSystem(fn: () => void) {
  media.addEventListener("change", fn);
  return () => media.removeEventListener("change", fn);
}

function resolvedTheme(pref: ThemePref, dark: boolean): "light" | "dark" {
  if (pref === "auto") return dark ? "dark" : "light";
  return pref;
}

export function useTheme() {
  const pref = useStore(themePref);
  const dark = useSyncExternalStore(subscribeSystem, systemDark, systemDark);
  const resolved = resolvedTheme(pref, dark);
  return {
    pref,
    resolved,
    setPref: (v: ThemePref) => themePref.set(v),
    toggle: () => themePref.set(resolved === "dark" ? "light" : "dark"),
  };
}

export function useApplyTheme() {
  const { resolved } = useTheme();
  useEffect(() => {
    document.documentElement.classList.toggle("dark", resolved === "dark");
  }, [resolved]);
}
