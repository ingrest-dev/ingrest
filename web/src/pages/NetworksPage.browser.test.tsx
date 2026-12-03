import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page, userEvent, type Locator } from "vite-plus/test/browser";
import { render } from "../../test/render";
import NetworksPage from "./NetworksPage";

let sent: { path: string; body: unknown }[] = [];

function respond(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

beforeEach(() => {
  sent = [];
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    if (input.method === "GET") {
      if (path === "/networks") return respond({ items: [] });
      if (path.startsWith("/nodes/")) return respond({ runtimes: [{ name: "docker" }] });
      return respond({});
    }
    const body = await input.json();
    sent.push({ path, body });
    return respond({ name: body.name, runtime: "docker" }, 201);
  });
});
afterEach(() => vi.unstubAllGlobals());

async function click(l: Locator) {
  await expect.element(l).toBeVisible();
  await l.click();
}

describe("NetworksPage create", () => {
  it("opens a right sheet, resets on reopen and submits with Enter", async () => {
    await page.viewport(1440, 900);
    await using screen = await render(<NetworksPage />, { path: "/networks" });
    const open = screen.getByRole("button", { name: "Create network" }).first();
    await click(open);
    const sheet = screen.getByRole("dialog");
    await expect.element(sheet).toBeVisible();
    expect(sheet.element().getAttribute("data-slot")).toBe("sheet-content");
    expect(document.querySelectorAll("[role=dialog]")).toHaveLength(1);
    const heights = [
      ...document.querySelectorAll<HTMLElement>("[data-slot=sheet-footer] button"),
    ].map((b) => b.getBoundingClientRect().height);
    expect(heights).toEqual([32, 32]);
    const name = sheet.getByPlaceholder("app-net");
    await userEvent.fill(name, "first");
    await click(sheet.getByRole("button", { name: "Cancel" }));
    await expect.element(screen.getByRole("dialog")).not.toBeInTheDocument();
    await click(open);
    await expect.element(screen.getByRole("dialog").getByPlaceholder("app-net")).toHaveValue("");
    await userEvent.fill(screen.getByRole("dialog").getByPlaceholder("app-net"), "second");
    await userEvent.keyboard("{Enter}");
    await expect
      .poll(() => sent.at(-1))
      .toMatchObject({ path: "/networks", body: { name: "second" } });
  });
});
