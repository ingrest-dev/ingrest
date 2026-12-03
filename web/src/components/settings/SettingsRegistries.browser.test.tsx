import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { render } from "../../../test/render";
import SettingsRegistries from "./SettingsRegistries";

const reg = {
  id: "r1",
  name: "ghcr",
  host: "ghcr.io",
  username: "bot",
  has_password: true,
  node_id: "n1",
  created_at: "2026-11-08T00:00:00Z",
  updated_at: "2026-11-08T00:00:00Z",
};

const sheet = () => document.querySelector<HTMLElement>('[data-slot="sheet-content"]');

beforeEach(() => {
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
    const body = url.pathname.endsWith("/registries") ? { items: [reg] } : {};
    return new Response(JSON.stringify(body), {
      headers: { "Content-Type": "application/json" },
    });
  });
});
afterEach(() => vi.unstubAllGlobals());

describe("registry credential sheet", () => {
  it("edits in a sheet; cancel drops the edit and reopening shows the stored values", async () => {
    await using screen = await render(<SettingsRegistries />);
    for (let round = 0; round < 2; round++) {
      await screen.getByRole("button", { name: "Edit" }).click();
      const el = await vi.waitFor(() => {
        expect(sheet()).not.toBeNull();
        return sheet()!;
      });
      expect(document.querySelector('[data-slot="dialog-content"]')).toBeNull();
      const buttons = [...el.querySelectorAll<HTMLElement>('[data-slot="sheet-footer"] button')];
      expect(buttons.map((b) => b.textContent)).toEqual(["Cancel", "Save"]);
      expect(buttons.map((b) => b.offsetHeight)).toEqual([32, 32]);
      const name = screen.getByLabelText("Name", { exact: true });
      await expect.element(name).toHaveValue("ghcr");
      await name.fill("changed");
      await expect.element(name).toHaveValue("changed");
      await screen.getByRole("button", { name: "Cancel" }).click();
      await vi.waitFor(() => expect(sheet()).toBeNull());
      expect(el.textContent).toContain("ghcr.io");
    }
  });
});
