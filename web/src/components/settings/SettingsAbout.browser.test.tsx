import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { render } from "../../../test/render";
import SettingsAbout from "./SettingsAbout";

const licenses = {
  license: "AGPL-3.0-only",
  source: "https://github.com/ingrest-dev/ingrest",
  go: {
    components: [
      { name: "example.com/alpha", version: "v1.2.0", spdx: "MIT", license: "mit" },
      {
        name: "example.com/beta",
        version: "v0.3.0",
        spdx: "Apache-2.0",
        license: "apache",
        notice: "beta-notice",
      },
    ],
    texts: { mit: "MIT text of alpha", apache: "Apache text", "beta-notice": "Beta NOTICE text" },
  },
  web: {
    components: [{ name: "gamma-ui", version: "4.0.0", spdx: "ISC", license: "isc" }],
    texts: { isc: "ISC text of gamma" },
  },
};

const rows = () =>
  [...document.querySelectorAll<HTMLElement>('[data-slot="table-body"] tr')].map(
    (r) => r.textContent ?? "",
  );

beforeEach(() => {
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
    const json = (body: unknown) =>
      new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
    if (url.pathname === "/api/v1/panel/licenses") return json(licenses);
    if (url.pathname === "/api/v1/panel/system") return json({ version: "1.4.0", go: "go1.27.4" });
    return json({});
  });
});
afterEach(() => vi.unstubAllGlobals());

it("lists components per kind, filters them and opens the license with its NOTICE", async () => {
  await using screen = await render(<SettingsAbout />);
  await expect.element(screen.getByText("1.4.0 · go1.27.4")).toBeVisible();
  await expect.element(screen.getByText("AGPL-3.0-only")).toBeVisible();
  await expect
    .element(screen.getByRole("link", { name: licenses.source }))
    .toHaveAttribute("href", licenses.source);
  await vi.waitFor(() => expect(rows()).toHaveLength(2));
  expect(rows()[1]).toContain("NOTICE");

  const search = screen.getByRole("textbox", { name: "Search by name or license" });
  await search.fill("apache");
  await vi.waitFor(() => expect(rows()).toEqual([expect.stringContaining("example.com/beta")]));
  await screen.getByText("example.com/beta").click();
  const sheet = page.getByRole("dialog", { name: "example.com/beta" });
  await expect.element(sheet.getByText("Apache text")).toBeVisible();
  await expect.element(sheet.getByText("Beta NOTICE text")).toBeVisible();
  await page.getByRole("button", { name: "Close" }).click();
  await expect.element(sheet).not.toBeInTheDocument();

  await search.fill("nothing");
  await vi.waitFor(() => expect(rows()).toEqual([expect.stringContaining("Nothing matches")]));
  await search.fill("");
  await screen.getByRole("tab", { name: /Web packages/ }).click();
  await vi.waitFor(() => expect(rows()).toEqual([expect.stringContaining("gamma-ui")]));
  await screen.getByText("gamma-ui").click();
  const web = page.getByRole("dialog", { name: "gamma-ui" });
  await expect.element(web.getByText("ISC text of gamma")).toBeVisible();
  await expect.element(web.getByText("NOTICE", { exact: true })).not.toBeInTheDocument();
});
