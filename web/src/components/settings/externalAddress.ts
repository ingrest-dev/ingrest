import type { ExternalAddress } from "@/api/gen";

type Addr = { addr: string; v6: boolean };

const reserved = [
  /^(0|10|127|22[4-9]|23\d|24\d|25[0-5])\./,
  /^100\.(6[4-9]|[7-9]\d|1[01]\d|12[0-7])\./,
  /^169\.254\./,
  /^172\.(1[6-9]|2\d|3[01])\./,
  /^192\.168\./,
  /^192\.0\.[02]\./,
  /^192\.88\.99\./,
  /^198\.(1[89]|51\.100)\./,
  /^203\.0\.113\./,
];

export function isPublicIPv4(ip = "") {
  return (
    /^\d{1,3}(\.\d{1,3}){3}$/.test(ip) &&
    ip.split(".").every((x) => Number(x) <= 255) &&
    !reserved.some((r) => r.test(ip))
  );
}

export function mainAddress(addrs: Addr[], external?: string) {
  const v4 = addrs.filter((a) => !a.v6);
  return external || (v4.find((a) => isPublicIPv4(a.addr)) ?? v4[0])?.addr;
}

export function suggestedAddress(view?: ExternalAddress, nodeAddress?: string) {
  if (!view || view.address) return "";
  if (view.behind_nat && isPublicIPv4(nodeAddress)) return nodeAddress!;
  return view.suggested ?? "";
}

export function needsExternalAddress(view?: ExternalAddress) {
  return !!view?.behind_nat && !view.address && !view.dismissed;
}

export function urlOnPort(urls: string[], port: number, host: string) {
  const list = urls.filter((u) => u.includes(`:${port}/`));
  return list.find((u) => new URL(u).hostname === host) ?? list[0];
}
