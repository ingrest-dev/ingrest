import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { render } from "../../../test/render";
import SettingsCrashes from "./SettingsCrashes";

const entry = (id: string, kind: string, message: string) => ({
  id,
  kind,
  source: kind === "ui" ? "ui:/sites" : "job:deploy",
  message,
  version: "1.4.0",
  count: 3,
  created_at: "2026-11-18T10:00:00Z",
  last_seen: "2026-11-18T11:00:00Z",
});

let items: ReturnType<typeof entry>[] = [];
let calls: string[] = [];

const sheet = () => document.querySelector<HTMLElement>('[data-slot="sheet-content"]');
const rows = () => [...document.querySelectorAll<HTMLElement>('[data-slot="table-body"] tr')];

beforeEach(() => {
  items = [entry("c1", "fatal", "panic: boom"), entry("c2", "ui", "TypeError: x is undefined")];
  calls = [];
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
    calls.push(`${input.method} ${url.pathname}`);
    const json = (body: unknown, status = 200) =>
      new Response(status === 204 ? null : JSON.stringify(body), {
        status,
        headers: { "Content-Type": "application/json" },
      });
    if (url.pathname === "/api/v1/panel/crashes" && input.method === "GET") return json({ items });
    if (url.pathname === "/api/v1/panel/crashes" && input.method === "DELETE") {
      const n = items.length;
      items = [];
      return json({ deleted: n });
    }
    const m = /\/api\/v1\/panel\/crashes\/(\w+)$/.exec(url.pathname);
    if (m && input.method === "DELETE") {
      items = items.filter((c) => c.id !== m[1]);
      return json(null, 204);
    }
    if (m) {
      const c = items.find((x) => x.id === m[1]);
      if (!c) return json({ status: 404, title: "Not Found" }, 404);
      return json({
        ...c,
        stack: `internal/jobs.(*Runner).safeRun\n\tinternal/jobs/jobs.go:415 (${c.id})`,
        report: `Ingrest crash report ${c.id}`,
        issue_url: `https://github.com/ingrest-dev/ingrest/issues/new?template=crash.yml&id=${c.id}`,
      });
    }
    return json({});
  });
});
afterEach(() => vi.unstubAllGlobals());

describe("crash journal", () => {
  it("opens entries in a sheet, deletes one, then clears the rest", async () => {
    await using screen = await render(<SettingsCrashes />);
    await vi.waitFor(() => expect(rows()).toHaveLength(2));
    for (const id of ["c1", "c2", "c1"]) {
      const row = rows().find((r) => r.textContent?.includes(id === "c1" ? "boom" : "TypeError"));
      row!.click();
      await vi.waitFor(() => expect(sheet()?.textContent).toContain(`jobs.go:415 (${id})`));
      const link = sheet()!.querySelector<HTMLAnchorElement>('a[target="_blank"]');
      expect(link?.href).toContain(`id=${id}`);
      expect(link?.rel).toContain("noreferrer");
      expect(sheet()!.textContent).toContain("Issues are public");
      await screen.getByRole("button", { name: "Close" }).click();
      await vi.waitFor(() => expect(sheet()).toBeNull());
    }

    rows()[0]!.click();
    await vi.waitFor(() => expect(sheet()?.textContent).toContain("(c1)"));
    await screen.getByRole("button", { name: "Actions" }).click();
    await screen.getByRole("menuitem", { name: "Delete" }).click();
    await screen.getByRole("alertdialog").getByRole("button", { name: "Delete" }).click();
    await vi.waitFor(() => expect(sheet()).toBeNull());
    await vi.waitFor(() => expect(rows()).toHaveLength(1));
    expect(rows()[0]!.textContent).toContain("TypeError");
    expect(calls).toContain("DELETE /api/v1/panel/crashes/c1");

    await screen.getByRole("button", { name: "Clear" }).click();
    const dialog = await vi.waitFor(() => {
      const d = [...document.querySelectorAll<HTMLElement>('[role="alertdialog"]')].find((x) =>
        x.textContent?.includes("The only entry is deleted."),
      );
      expect(d).toBeDefined();
      return d!;
    });
    [...dialog.querySelectorAll("button")].find((b) => b.textContent === "Clear")!.click();
    await vi.waitFor(() => expect(document.body.textContent).toContain("No crashes recorded."));
    expect(calls).toContain("DELETE /api/v1/panel/crashes");
    expect(screen.container.querySelector("button")?.textContent).not.toBe("Clear");
  });
});
