import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { render } from "../../../test/render";
import SettingsGeoip from "./SettingsGeoip";

let present = true;

beforeEach(() => {
  present = true;
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
    const body = url.pathname.endsWith("/geoip")
      ? {
          provider: "iplocation",
          account_id: "",
          auto_update: true,
          has_license_key: false,
          databases: (["country", "asn"] as const).map((name) => ({
            name,
            present,
            size: 7_500_000,
            type: `compat=GeoLite2-${name}`,
            path: `/opt/ingrest/data/geoip/${name}.mmdb`,
            updated_at: "2026-11-08T00:00:00Z",
          })),
        }
      : { items: [] };
    return new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
  });
});
afterEach(() => vi.unstubAllGlobals());

async function check(screen: Awaited<ReturnType<typeof render>>) {
  for (const name of ["Countries", "Autonomous systems"]) {
    const el = screen.getByText(name, { exact: true });
    await expect.element(el).toBeVisible();
    const style = getComputedStyle(el.element());
    expect({ name, size: style.fontSize, weight: style.fontWeight }).toEqual({
      name,
      size: "14px",
      weight: "500",
    });
    const meta = el.element().nextElementSibling!;
    expect(getComputedStyle(meta).fontSize).toBe("12px");
  }
}

it("shows database names at text-sm over a text-xs meta line, present or missing", async () => {
  for (const state of [true, false, true]) {
    present = state;
    await using screen = await render(<SettingsGeoip />);
    await check(screen);
  }
});
