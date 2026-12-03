import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { useState } from "react";
import { act, render } from "../../../test/render";
import AdvisorySheet from "./AdvisorySheet";
import VulnSettingsSheet, { type VulnSettingsTab } from "./VulnSettingsSheet";

const T1 = "01960000-0000-7000-8000-0000000000d1";
let posted: { path: string; body: unknown }[] = [];

function respond(body: unknown) {
  return new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
}

const finding = {
  class: "lang-pkgs",
  dev: false,
  direct: true,
  ecosystem: "npm",
  finding_id: "f1",
  first_seen: "2026-11-01T00:00:00Z",
  last_seen: "2026-11-10T00:00:00Z",
  pkg: "lodash",
  role: "runtime",
  sites: [],
  status: "open",
  target_id: T1,
  target_kind: "container",
  target_name: "web",
  version: "4.17.0",
};

beforeEach(() => {
  posted = [];
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    if (input.method !== "GET") {
      posted.push({ path, body: await input.json() });
      return respond({});
    }
    if (path === "/vulns/images")
      return respond({
        scan_unused: false,
        gate: { mode: "off", min_severity: "critical", fix_available: false, kev: true },
        checks: [],
      });
    if (path === "/vulns/advisories/CVE-2026-1")
      return respond({
        id: "CVE-2026-1",
        title: "Prototype pollution",
        severity: "high",
        source: "trivy",
        first_seen: "2026-11-01T00:00:00Z",
        fixable: false,
        runtime: true,
        intel: { epss: 0.1, epss_percentile: 0.5, kev: false },
        affected: [finding],
      });
    return respond({ items: [] });
  });
});
afterEach(() => {
  vi.unstubAllGlobals();
});

function assertOneSheet() {
  const all = document.querySelectorAll('[role="dialog"]');
  expect(all.length).toBe(1);
  expect(all[0]!.getAttribute("data-slot")).toBe("sheet-content");
}

function heights(root: Element | null) {
  return [...root!.querySelectorAll(":scope > button, :scope > div > button")].map(
    (b) => b.getBoundingClientRect().height,
  );
}

function Settings() {
  const [tab, setTab] = useState<VulnSettingsTab | undefined>("images");
  return <VulnSettingsSheet tab={tab} onTabChange={setTab} />;
}

it("saves the image check settings without signature rules", async () => {
  await using _screen = await render(<Settings />);
  await expect.element(page.getByText("Images that are not running")).toBeVisible();
  expect(document.body.textContent).not.toMatch(/cosign|signature/i);
  await page.getByRole("tab", { name: "Warn" }).first().click();
  await page.getByRole("button", { name: "Save" }).first().click();
  await vi.waitFor(() => expect(posted).toHaveLength(1));
  expect(posted[0]!.path).toBe("/vulns/images");
  expect(Object.keys(posted[0]!.body as object).sort()).toEqual(["gate", "scan_unused"]);
});

it("ignores a finding in a view inside the advisory sheet", async () => {
  await using screen = await render(<AdvisorySheet id="CVE-2026-1" open />);
  const here = page.getByTitle("Ignore here only");
  await expect.element(here).toBeVisible();
  assertOneSheet();

  await here.click();
  await expect.element(page.getByText("Only lodash in web.")).toBeVisible();
  const reason = page.getByLabelText("Reason");
  await reason.fill("not reachable");
  assertOneSheet();
  const footer = document.querySelector('[data-slot="sheet-footer"]');
  expect(heights(footer)).toEqual([32, 32]);

  await page.getByRole("button", { name: "Back" }).click();
  await expect.element(page.getByTitle("Ignore here only")).toBeVisible();
  assertOneSheet();

  await page.getByRole("button", { name: "Ignore", exact: true }).click();
  await expect.element(page.getByText("In every package and target.")).toBeVisible();
  await expect.element(page.getByLabelText("Reason")).toHaveValue("");
  await page.getByLabelText("Reason").fill("accepted");
  await page.getByRole("button", { name: "Ignore", exact: true }).click();
  await expect.element(page.getByTitle("Ignore here only")).toBeVisible();
  expect(posted).toEqual([
    {
      path: "/vulns/ignores",
      body: expect.objectContaining({ vuln_id: "CVE-2026-1", reason: "accepted" }),
    },
  ]);
  assertOneSheet();

  await page.getByTitle("Ignore here only").click();
  await expect.element(page.getByLabelText("Reason")).toBeVisible();
  await screen.rerender(<AdvisorySheet id="CVE-2026-1" open={false} />);
  await screen.rerender(<AdvisorySheet id="CVE-2026-1" open />);
  await expect.element(page.getByTitle("Ignore here only")).toBeVisible();
});

it("keeps the settings sheet inside a phone screen on every tab", async () => {
  await page.viewport(360, 800);
  try {
    await using _screen = await render(<Settings />);
    const sheet = page.elementLocator(document.body).getByRole("dialog");
    const tabs = sheet.getByRole("tab");
    await expect.element(tabs.first()).toBeVisible();
    for (const name of tabs.elements().map((el) => el.textContent!)) {
      await sheet.getByRole("tab", { name, exact: true }).click();
      const box = sheet.element().getBoundingClientRect();
      expect(box.right).toBeLessThanOrEqual(innerWidth + 1);
      for (const el of sheet.element().querySelectorAll("[role=tablist],[role=tabpanel]"))
        expect(el.getBoundingClientRect().right).toBeLessThanOrEqual(box.right + 1);
    }
  } finally {
    await page.viewport(1440, 900);
  }
});

it("shows one settings tab panel right after each tab switch", async () => {
  await page.viewport(1440, 900);
  await using _screen = await render(<Settings />);
  const sheet = page.elementLocator(document.body).getByRole("dialog");
  await expect.element(sheet.getByRole("tab").first()).toBeVisible();
  const root = sheet.element();
  const names = [...root.querySelectorAll<HTMLElement>("[role=tab]")].map((t) => t.textContent!);
  for (const name of [...names, ...names]) {
    const tab = [...root.querySelectorAll<HTMLElement>("[role=tab]")].find(
      (t) => t.textContent === name,
    )!;
    await act(() => tab.click());
    const shown = [...root.querySelectorAll<HTMLElement>("[role=tabpanel]")].filter(
      (p) => p.offsetParent !== null,
    );
    expect(shown.length, name).toBe(1);
  }
});
