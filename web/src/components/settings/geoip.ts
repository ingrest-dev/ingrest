import type { GeoIpStatus } from "@/api/gen";

export interface GeoForm {
  provider: GeoIpStatus["provider"];
  account_id: string;
  license_key: string;
  auto_update: boolean;
}

export function geoForm(status?: GeoIpStatus): GeoForm {
  return {
    provider: status?.provider ?? "iplocation",
    account_id: status?.account_id ?? "",
    license_key: "",
    auto_update: status?.auto_update ?? true,
  };
}

export function geoChanged(form: GeoForm, status?: GeoIpStatus) {
  return (
    !!status &&
    (form.provider !== status.provider ||
      form.account_id !== status.account_id ||
      form.auto_update !== status.auto_update ||
      !!form.license_key)
  );
}

export function geoBody(form: GeoForm) {
  return {
    provider: form.provider,
    account_id: form.account_id || undefined,
    license_key: form.license_key || undefined,
    auto_update: form.auto_update,
  };
}

export function formatSize(bytes: number) {
  return bytes >= 1 << 20
    ? `${(bytes / (1 << 20)).toFixed(1)} MB`
    : `${Math.round(bytes / 1024)} KB`;
}
