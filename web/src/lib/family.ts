import type { TFunction } from "i18next";

export type IpFamily = "any" | "ipv4" | "ipv6";

export const FAMILIES: IpFamily[] = ["any", "ipv4", "ipv6"];

const NAMES = { ipv4: "IPv4", ipv6: "IPv6" } as const;

export function familyName(family: "ipv4" | "ipv6") {
  return NAMES[family];
}

export function familyLabel(t: TFunction, family: IpFamily) {
  return family === "any" ? t("listen.familyAny") : NAMES[family];
}

export function fitsFamily(address: string, family: IpFamily) {
  return family === "any" || (family === "ipv6") === address.includes(":");
}

const OLD_NAMES: Record<string, IpFamily> = { both: "any", inet: "ipv4", inet6: "ipv6" };

export function toFamily(family?: string): IpFamily {
  const f = family ? (OLD_NAMES[family] ?? family) : "any";
  return FAMILIES.includes(f as IpFamily) ? (f as IpFamily) : "any";
}
