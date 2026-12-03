import { describe, expect, it } from "vite-plus/test";
import type { GeoIpStatus } from "@/api/gen";
import { formatSize, geoBody, geoChanged, geoForm } from "./geoip";

const saved = {
  provider: "maxmind",
  account_id: "1234",
  has_license_key: true,
  auto_update: true,
  databases: [],
} as unknown as GeoIpStatus;

describe("geoip form", () => {
  it("stays clean until a field really differs", () => {
    const form = geoForm(saved);
    expect(geoChanged(form, saved)).toBe(false);

    form.provider = "iplocation";
    expect(geoChanged(form, saved)).toBe(true);
    form.provider = "maxmind";
    expect(geoChanged(form, saved)).toBe(false);

    form.account_id = "99";
    expect(geoChanged(form, saved)).toBe(true);
    form.account_id = "1234";
    expect(geoChanged(form, saved)).toBe(false);

    form.auto_update = false;
    expect(geoChanged(form, saved)).toBe(true);
    form.auto_update = true;
    expect(geoChanged(form, saved)).toBe(false);

    form.license_key = "secret";
    expect(geoChanged(form, saved)).toBe(true);
    form.license_key = "";
    expect(geoChanged(form, saved)).toBe(false);
  });

  it("never fills the license key from the server", () => {
    expect(geoForm(saved).license_key).toBe("");
  });

  it("keeps the stored key when the field is left empty", () => {
    const body = geoBody(geoForm(saved));
    expect(body.license_key).toBeUndefined();
    expect(body.account_id).toBe("1234");
  });

  it("sends a new key once and is clean after the save returns", () => {
    const form = geoForm(saved);
    form.license_key = "secret";
    expect(geoBody(form).license_key).toBe("secret");
    expect(geoChanged(geoForm(saved), saved)).toBe(false);
  });

  it("is not dirty before the status arrives", () => {
    expect(geoChanged(geoForm(), undefined)).toBe(false);
  });

  it("formats sizes", () => {
    expect(formatSize(512 * 1024)).toBe("512 KB");
    expect(formatSize(3 * (1 << 20))).toBe("3.0 MB");
  });
});
