import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { render } from "../../../test/render";
import LogStorageSheet from "./LogStorageSheet";

function Host() {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>
        open
      </button>
      <LogStorageSheet open={open} onOpenChange={setOpen} />
    </>
  );
}

const sheet = () => document.querySelector<HTMLElement>('[data-slot="sheet-content"]');

let puts: Record<string, unknown>[] = [];

beforeEach(() => {
  puts = [];
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
    if (input.method === "PUT") puts.push(await input.clone().json());
    const body = url.pathname.endsWith("/logs/storage")
      ? {
          mode: "external",
          url: "https://logs.example.com",
          auth: "none",
          has_secret: false,
          healthy: true,
          shippers: [],
          sources: ["web", "web_err", "container", "system", "panel", "security"],
          skip_units: ["tailscaled.service"],
        }
      : { items: [] };
    return new Response(JSON.stringify(body), {
      headers: { "Content-Type": "application/json" },
    });
  });
});
afterEach(() => vi.unstubAllGlobals());

describe("log storage sheet", () => {
  it("is a sheet; cancel drops edits and reopening shows the stored values", async () => {
    await using screen = await render(<Host />);
    for (let round = 0; round < 2; round++) {
      await screen.getByRole("button", { name: "open" }).click();
      const el = await vi.waitFor(() => {
        expect(sheet()).not.toBeNull();
        return sheet()!;
      });
      expect(document.querySelector('[data-slot="dialog-content"]')).toBeNull();
      const buttons = [...el.querySelectorAll<HTMLElement>('[data-slot="sheet-footer"] button')];
      expect(buttons.map((b) => b.textContent)).toEqual(["Cancel", "Save"]);
      expect(buttons.map((b) => b.offsetHeight)).toEqual([32, 32]);
      const url = screen.getByLabelText("URL", { exact: true });
      await expect.element(url).toHaveValue("https://logs.example.com");
      await url.fill("https://other.example.com");
      await expect.element(url).toHaveValue("https://other.example.com");
      await screen.getByRole("button", { name: "Cancel" }).click();
      await vi.waitFor(() => expect(sheet()).toBeNull());
    }
  });

  it("shows skipped units only with system logs on and saves the list", async () => {
    await using screen = await render(<Host />);
    await screen.getByRole("button", { name: "open" }).click();
    const field = () => screen.getByLabelText("Do not ship these units");
    await expect.element(screen.getByText("tailscaled.service")).toBeVisible();
    const system = screen.getByText("journald", { exact: true });
    await system.click();
    await expect.element(field()).not.toBeInTheDocument();
    await system.click();
    await expect.element(field()).toBeInTheDocument();
    await field().fill("cron,");
    await expect.element(screen.getByText("cron")).toBeVisible();
    await screen.getByRole("button", { name: "Save" }).click();
    await vi.waitFor(() => expect(puts.length).toBe(1));
    expect(puts[0]!.skip_units).toEqual(["tailscaled.service", "cron"]);
  });
});
