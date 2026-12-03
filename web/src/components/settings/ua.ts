import { Laptop, Monitor, Smartphone, Terminal, type LucideIcon } from "lucide-react";
import { currentLocale } from "@/i18n";

const browsers: [RegExp, string][] = [
  [/Edg\/(\d+)/, "Edge"],
  [/OPR\/(\d+)/, "Opera"],
  [/Firefox\/(\d+)/, "Firefox"],
  [/Chrome\/(\d+)/, "Chrome"],
  [/Version\/(\d+).*Safari/, "Safari"],
];

const systems: [RegExp, string][] = [
  [/iPhone|iPad/, "iOS"],
  [/Android/, "Android"],
  [/Mac OS X|Macintosh/, "macOS"],
  [/Windows/, "Windows"],
  [/CrOS/, "ChromeOS"],
  [/Linux/, "Linux"],
];

export interface Device {
  label: string;
  icon: LucideIcon;
}

export function parseUserAgent(ua: string): Device {
  let browser = "";
  for (const [re, name] of browsers) {
    const m = ua.match(re);
    if (m) {
      browser = `${name} ${m[1]}`;
      break;
    }
  }
  const os = systems.find(([re]) => re.test(ua))?.[1] ?? "";
  if (!browser && !os) return { label: ua.split(" ")[0] || "—", icon: Terminal };
  const mobile = /Mobi|iPhone|Android/.test(ua);
  return {
    label: [browser, os].filter(Boolean).join(" · "),
    icon: mobile ? Smartphone : os === "macOS" || os === "ChromeOS" ? Laptop : Monitor,
  };
}

export function duration(seconds?: number) {
  if (!seconds) return "—";
  const [n, unit] =
    seconds % 86400 === 0
      ? [seconds / 86400, "day"]
      : seconds % 3600 === 0
        ? [seconds / 3600, "hour"]
        : [Math.round(seconds / 60), "minute"];
  return new Intl.NumberFormat(currentLocale(), {
    style: "unit",
    unit: unit as string,
    unitDisplay: "long",
  }).format(n as number);
}
