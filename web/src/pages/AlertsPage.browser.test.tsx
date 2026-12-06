import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import { enableMapSet } from "immer";
import type { AlertChannel, AlertIncident, AlertRule } from "@/api/gen";
import { render } from "../../test/render";
import AlertsPage from "./AlertsPage";

enableMapSet();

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

it("adds and removes a channel and sets routing on the selected rules only", async () => {
  await page.viewport(1440, 900);
  const ops: AlertChannel = {
    id: "01a16e00-0000-7000-8000-0000000000e1",
    name: "ops",
    service: "generic",
    enabled: true,
    has_secret: true,
    min_severity: "none",
    rules: 0,
    created_at: "2026-11-12T10:00:00Z",
    updated_at: "2026-11-12T10:00:00Z",
  };
  const rules = [
    rule("01a16e00-0000-7000-8000-0000000000a1", "Disk A", true),
    rule("01a16e00-0000-7000-8000-0000000000a2", "Disk B", false),
    rule("01a16e00-0000-7000-8000-0000000000a3", "Disk C", true),
  ];
  const sent: { ids: string[]; add?: string[]; remove?: string[]; channels_only?: boolean }[] = [];
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    if (path === "/alerts/rules/channels" && input.method === "POST") {
      const body = (await input.json()) as (typeof sent)[number];
      sent.push(body);
      for (const r of rules.filter((x) => body.ids.includes(x.id))) {
        r.channels = r.channels.filter((c) => !body.remove?.includes(c));
        for (const c of body.add ?? []) if (!r.channels.includes(c)) r.channels.push(c);
        if (body.channels_only !== undefined) r.channels_only = body.channels_only;
      }
      return Response.json({ rules: rules.filter((r) => body.ids.includes(r.id)) });
    }
    return Response.json(
      path === "/alerts"
        ? {
            channels: [ops],
            firing: [],
            resolved: [],
            rules: structuredClone(rules),
            settings: { language: "en", quiet: { enabled: false }, repeat: 0, resolved: true },
            timezone: "UTC",
          }
        : path === "/alerts/ai"
          ? { settings: { explain: false, explain_kinds: [] }, explain_task: { ready: false } }
          : { items: [] },
    );
  });
  await using screen = await render(<AlertsPage />, { path: "/alerts" });
  await screen.getByRole("tab", { name: /Rules/ }).click();
  const box = (name: string) => screen.getByRole("checkbox", { name, exact: true });
  const bar = () => document.querySelector<HTMLElement>("[data-testid=rules-selection]");
  const cell = (name: string) =>
    [...document.querySelectorAll("tbody tr")]
      .find((tr) => tr.textContent?.includes(name))
      ?.querySelectorAll("td")[4]?.textContent;
  const invariants = () => {
    const picked = [...document.querySelectorAll("tbody tr[data-state=selected]")];
    expect(bar() === null).toBe(picked.length === 0);
    for (const r of rules) expect(cell(r.name ?? "")).toBe(r.channels.length ? "ops" : "panel");
  };
  await expect.element(box("Disk C")).toBeVisible();
  invariants();

  await box("Disk A").click();
  await box("Disk B").click();
  await expect.poll(() => bar()?.textContent).toContain("2 selected");
  invariants();

  await screen.getByRole("button", { name: "Add channel" }).click();
  await screen.getByRole("menuitem", { name: "ops" }).click();
  await expect.poll(() => sent.length).toBe(1);
  expect(sent[0]).toEqual({ ids: [rules[0]!.id, rules[1]!.id], add: [ops.id] });
  await expect.poll(() => cell("Disk B")).toBe("ops");
  invariants();
  await expect.element(screen.getByRole("button", { name: "Add channel" })).toBeDisabled();

  await box("Disk A").click();
  await screen.getByRole("button", { name: "Routing" }).click();
  await screen.getByRole("menuitem", { name: "Only the picked channels" }).click();
  await expect.poll(() => sent.length).toBe(2);
  expect(sent[1]).toEqual({ ids: [rules[1]!.id], channels_only: true });
  expect(rules.map((r) => r.channels_only)).toEqual([false, true, false]);
  invariants();

  await screen.getByRole("button", { name: "Remove channel" }).click();
  await screen.getByRole("menuitem", { name: "ops" }).click();
  await expect.poll(() => sent.length).toBe(3);
  expect(sent[2]).toEqual({ ids: [rules[1]!.id], remove: [ops.id] });
  await expect.poll(() => cell("Disk B")).toBe("panel");
  invariants();
  await expect.element(screen.getByRole("button", { name: "Remove channel" })).toBeDisabled();

  await screen.getByRole("checkbox", { name: "Select all rules" }).click();
  await expect.poll(() => bar()?.textContent).toContain("3 selected");
  await screen.getByRole("checkbox", { name: "Select all rules" }).click();
  await expect.poll(() => bar()).toBeNull();
  invariants();

  await box("Disk C").click();
  await userEvent.click(screen.getByRole("button", { name: "Close" }));
  await expect.poll(() => bar()).toBeNull();
  invariants();
  expect(sent).toHaveLength(3);
});
