import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { render } from "../../../test/render";
import VulnSettingsSheet from "./VulnSettingsSheet";

type Call = { method: string; path: string; query: string; body: Record<string, unknown> | null };
let calls: Call[] = [];
let server: Record<string, unknown>;
let scanBusy = false;

function respond(body: unknown) {
  return new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
}

const purge = {
  dry_run: true,
  targets: 3,
  findings: 12,
  ignores: 1,
  responses: 2,
  disk_bytes: 1 << 30,
  images: ["ghcr.io/aquasecurity/trivy:0.77.0"],
  kept: [{ kind: "quarantine", name: "shop" }],
};

beforeEach(() => {
  calls = [];
  scanBusy = false;
  server = {
    engine: "trivy",
    check_minutes: 60,
    full_hours: 24,
    host: true,
    osv: false,
    osv_exclude: [],
    kev: true,
    epss: true,
    db_repositories: ["ghcr.io/aquasecurity/trivy-db:2"],
  };
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
    const path = url.pathname.replace(/^\/api\/v1/, "");
    if (input.method !== "GET") {
      const text = await input.text();
      const body = text ? (JSON.parse(text) as Record<string, unknown>) : null;
      calls.push({ method: input.method, path, query: url.search, body });
      if (path === "/vulns/sources" && body) server = { ...body };
      if (path === "/vulns/scan" && scanBusy)
        return new Response(
          JSON.stringify({
            title: "Conflict",
            status: 409,
            detail: "a vulnerability scan is already running",
          }),
          {
            status: 409,
            headers: { "Content-Type": "application/problem+json" },
          },
        );
      if (path === "/vulns/data") {
        if (url.searchParams.get("dry_run") === "true") return respond(purge);
        server = { ...server, engine: undefined, disabled: false };
        return respond({ ...purge, dry_run: false });
      }
    }
    if (path === "/vulns/sources")
      return respond({
        ...server,
        db_check: {},
        osv_check: {},
        kev_check: {},
        setup: { free_disk_bytes: 0, memory_bytes: 0, engines: [] },
      });
    return respond({ items: [] });
  });
});
afterEach(() => {
  vi.unstubAllGlobals();
});

function puts() {
  return calls.filter((c) => c.method === "PUT" && c.path === "/vulns/sources").map((c) => c.body!);
}

it("turns the scanner off and on, and other saves keep it off", async () => {
  await using _screen = await render(<VulnSettingsSheet tab="sources" />);
  await page.getByRole("button", { name: "Turn off" }).click();
  const dialog = page.getByRole("alertdialog");
  await expect
    .element(
      dialog.getByText("Quarantined sites and stopped containers stay so until you restore them", {
        exact: false,
      }),
    )
    .toBeVisible();
  await dialog.getByRole("button", { name: "Turn off" }).click();
  await vi.waitFor(() => expect(puts()).toHaveLength(1));
  expect(puts()[0]).toMatchObject({
    disabled: true,
    engine: "trivy",
    host: true,
    kev: true,
    epss: true,
  });
  expect(calls.some((c) => c.path === "/vulns/scan")).toBe(false);
  await expect.element(page.getByRole("button", { name: "Turn on" })).toBeVisible();
  await expect
    .element(page.getByText("Nothing is scanned or downloaded", { exact: false }))
    .toBeVisible();

  await page.getByRole("switch", { name: /EPSS/ }).click();
  await page.getByRole("button", { name: "Save" }).last().click();
  await vi.waitFor(() => expect(puts()).toHaveLength(2));
  expect(puts()[1]).toMatchObject({ disabled: true, epss: false });

  await page.getByRole("button", { name: "Turn on" }).click();
  await vi.waitFor(() => expect(puts()).toHaveLength(3));
  expect(puts()[2]).toMatchObject({ disabled: false, epss: false, host: true });
  await vi.waitFor(() => expect(calls.some((c) => c.path === "/vulns/scan")).toBe(true));
  await expect.element(page.getByRole("button", { name: "Turn off" })).toBeVisible();
});

it("previews the purge and deletes only after the typed confirmation", async () => {
  await using _screen = await render(<VulnSettingsSheet tab="sources" />);
  await page.getByText("Delete", { exact: true }).click();
  const dialog = page.getByRole("alertdialog");
  await expect
    .element(dialog.getByText("Findings: 12, targets: 3, ignores: 1, responses: 2"))
    .toBeVisible();
  await expect
    .element(dialog.getByText("Stay as they are: site shop in maintenance"))
    .toBeVisible();
  await expect.element(dialog.getByText("Images: ghcr.io/aquasecurity/trivy:0.77.0")).toBeVisible();
  expect(calls.map((c) => c.method + " " + c.path + c.query)).toEqual([
    "DELETE /vulns/data?dry_run=true",
  ]);

  const confirm = dialog.getByRole("button", { name: "Delete", exact: true });
  await expect.element(confirm).toBeDisabled();
  await dialog.getByRole("textbox").fill("Delete");
  await confirm.click();
  await vi.waitFor(() =>
    expect(calls.map((c) => c.method + " " + c.path + c.query)).toEqual([
      "DELETE /vulns/data?dry_run=true",
      "DELETE /vulns/data",
    ]),
  );
  await expect.element(page.getByText("Not chosen, nothing is scanned yet")).toBeVisible();
  await expect.element(page.getByText("Delete scanner data")).not.toBeInTheDocument();
});

it("shows the scanner on even when the scan after turning on is refused", async () => {
  server = { ...server, disabled: true };
  scanBusy = true;
  await using _screen = await render(<VulnSettingsSheet tab="sources" />);
  await page.getByRole("button", { name: "Turn on" }).click();
  await vi.waitFor(() => expect(calls.some((c) => c.path === "/vulns/scan")).toBe(true));
  expect(puts()[0]).toMatchObject({ disabled: false });
  await expect.element(page.getByRole("button", { name: "Turn off" })).toBeVisible();
});

it("changes the engine while off without starting a scan", async () => {
  server = { ...server, disabled: true };
  await using _screen = await render(<VulnSettingsSheet tab="sources" />);
  await page.getByRole("button", { name: "Change" }).click();
  await page.getByText("OSV.dev API").click();
  await page.getByRole("button", { name: "Save and scan" }).click();
  await vi.waitFor(() => expect(puts()).toHaveLength(1));
  expect(puts()[0]).toMatchObject({ engine: "osv", disabled: true });
  await expect.element(page.getByRole("button", { name: "Save and scan" })).not.toBeInTheDocument();
  expect(calls.some((c) => c.path === "/vulns/scan")).toBe(false);
});
