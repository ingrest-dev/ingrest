import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import type { AlertChannel, AlertIncident, AlertRule } from "@/api/gen";
import { render } from "../../test/render";
import AlertsPage from "./AlertsPage";

const rule = (id: string, name: string, enabled: boolean): AlertRule => ({
  id,
  name,
  enabled,
  kind: "disk",
  severity: "warning",
  channels: [],
  channels_only: false,
  params: {},
  expression: "disk.used > 85%",
  firing: 0,
  created_at: "2026-11-12T10:00:00Z",
  updated_at: "2026-11-12T10:00:00Z",
});

beforeEach(() => {
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    const body =
      path === "/alerts"
        ? {
            channels: [],
            firing: [],
            resolved: [],
            rules: [
              rule("01a16e00-0000-7000-8000-0000000000c1", "Disk on", true),
              rule("01a16e00-0000-7000-8000-0000000000c2", "Disk off", false),
            ],
            settings: { language: "en", quiet: { enabled: false }, repeat: 0, resolved: true },
            timezone: "UTC",
          }
        : path === "/alerts/ai"
          ? {
              settings: {
                explain: false,
                explain_kinds: [],
              },
              explain_task: { ready: false },
            }
          : { items: [] };
    return Response.json(body);
  });
});
afterEach(() => {
  vi.unstubAllGlobals();
});

it("a rule name opens the rule as a text button and keeps the row's muted tone", async () => {
  await page.viewport(1440, 900);
  await using screen = await render(<AlertsPage />, { path: "/alerts" });
  await screen.getByRole("tab", { name: /Rules/ }).click();
  const on = screen.getByRole("button", { name: /Disk on/ });
  const off = screen.getByRole("button", { name: /Disk off/ });
  await expect.element(off).toBeVisible();
  for (const b of [on, off]) {
    const el = b.element() as HTMLElement;
    expect(el.dataset.slot).toBe("text-button");
    expect(getComputedStyle(el).color).toBe(getComputedStyle(el.closest("tr")!).color);
  }
  expect(getComputedStyle(off.element()).color).not.toBe(getComputedStyle(on.element()).color);
  await on.click();
  await expect.element(page.getByRole("dialog")).toBeVisible();
});

it("shows listed channels, severity subscribers muted, and where an incident went", async () => {
  await page.viewport(1440, 900);
  const ch = (id: string, name: string, min: AlertChannel["min_severity"]): AlertChannel => ({
    id,
    name,
    service: "generic",
    enabled: true,
    has_secret: true,
    min_severity: min,
    rules: 0,
    created_at: "2026-11-12T10:00:00Z",
    updated_at: "2026-11-12T10:00:00Z",
  });
  const listed = {
    ...rule("01a16e00-0000-7000-8000-0000000000d1", "Listed", true),
    channels: ["01a16e00-0000-7000-8000-0000000000e1"],
  };
  const only = {
    ...rule("01a16e00-0000-7000-8000-0000000000d2", "Only own", true),
    channels_only: true,
  };
  const incident: AlertIncident = {
    id: "01a16e00-0000-7000-8000-0000000000f1",
    rule_id: listed.id,
    rule_kind: "disk",
    key: "/",
    severity: "warning",
    title: "Disk / is 91% full",
    status: "firing",
    started_at: "2026-11-12T10:00:00Z",
    notifications: 1,
    pending: false,
  };
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    return Response.json(
      path === "/alerts"
        ? {
            channels: [
              ch("01a16e00-0000-7000-8000-0000000000e1", "ops", "none"),
              ch("01a16e00-0000-7000-8000-0000000000e2", "phone", "warning"),
              ch("01a16e00-0000-7000-8000-0000000000e3", "pager", "critical"),
            ],
            firing: [incident],
            resolved: [],
            rules: [listed, only],
            settings: { language: "en", quiet: { enabled: false }, repeat: 0, resolved: true },
            timezone: "UTC",
          }
        : path === "/alerts/ai"
          ? { settings: { explain: false, explain_kinds: [] }, explain_task: { ready: false } }
          : { items: [] },
    );
  });
  await using screen = await render(<AlertsPage />, { path: "/alerts" });
  await expect.element(screen.getByText("ops, phone")).toBeVisible();
  await screen.getByRole("tab", { name: /Rules/ }).click();
  const row = (name: string) => screen.getByRole("row").filter({ hasText: name });
  await expect.element(row("Listed").getByText("ops")).toBeVisible();
  const phone = row("Listed").getByText("phone");
  await phone.hover();
  await expect.element(page.getByText("Subscribed to this severity")).toBeVisible();
  expect(row("Listed").getByText("pager").elements()).toHaveLength(0);
  expect(getComputedStyle(phone.element()).color).not.toBe(
    getComputedStyle(row("Listed").getByText("ops").element()).color,
  );
  await expect.element(row("Only own").getByText("panel", { exact: true })).toBeVisible();
});
