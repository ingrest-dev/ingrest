import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { userEvent } from "vite-plus/test/browser";
import { render } from "../../../test/render";
import SiteWizard from "./SiteWizard";

let quic = false;
type Created = { spec?: Record<string, unknown> };
let created: Created | undefined;
const sent = () => created;

function respond(body: unknown) {
  return new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
}

beforeEach(() => {
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
    if (input.method === "POST" && url.pathname.endsWith("/sites")) {
      created = (await input.json()) as Created;
      return respond({ diff: "+ server {}" });
    }
    if (url.pathname.endsWith("/webserver/tuning")) return respond({ quic });
    if (url.pathname.endsWith("/certificates")) return respond({ items: [] });
    return respond({ items: [] });
  });
});
afterEach(() => vi.unstubAllGlobals());

async function toTls(screen: Awaited<ReturnType<typeof render>>) {
  await userEvent.fill(screen.getByLabelText("Domain"), "web.example.com");
  for (let i = 0; i < 2; i++) await screen.getByRole("button", { name: "Next" }).click();
  return screen.getByRole("switch", { name: "HTTP/3 (QUIC)" });
}

describe("HTTP/3 in the site wizard", () => {
  it("is locked while QUIC is off in the web server settings", async () => {
    quic = false;
    await using screen = await render(<SiteWizard sites={[]} open />);
    const h3 = await toTls(screen);
    await expect.element(h3).toBeDisabled();
    await expect.element(screen.getByRole("link", { name: "Turn it on" })).toBeVisible();
    expect(screen.getByRole("link", { name: "Turn it on" }).element().getAttribute("href")).toBe(
      "/webserver#network",
    );
  });

  it("can be turned on and off while QUIC is allowed", async () => {
    quic = true;
    await using screen = await render(<SiteWizard sites={[]} open />);
    const h3 = await toTls(screen);
    await expect.element(h3).toBeEnabled();
    await expect.element(screen.getByText("QUIC on UDP 443.")).toBeVisible();
    for (const want of [true, false, true]) {
      await h3.click();
      await expect.element(h3).toHaveAttribute("aria-checked", String(want));
    }
  });
});

describe("PHP app in the site wizard", () => {
  it("asks for PHP-FPM and sends the route with the front controller", async () => {
    created = undefined;
    await using screen = await render(<SiteWizard sites={[]} open />);
    await userEvent.fill(screen.getByLabelText("Domain"), "shop.example.com");
    await screen.getByRole("button", { name: "Next" }).click();
    await screen.getByText("Static files", { exact: true }).click();
    await screen.getByRole("combobox", { name: "Unknown paths" }).click();
    await screen.getByRole("option", { name: /index\.php/ }).click();
    await expect.element(screen.getByLabelText("Script root in the container")).toBeVisible();
    await expect.element(screen.getByText("Enter the PHP-FPM address")).toBeVisible();
    await expect.element(screen.getByRole("button", { name: "Next" })).toBeDisabled();
    await userEvent.fill(screen.getByLabelText("PHP-FPM address"), "php:9000");
    for (let i = 0; i < 2; i++) await screen.getByRole("button", { name: "Next" }).click();
    await expect
      .poll(() => created?.spec)
      .toMatchObject({
        static: { front_controller: true },
        upstreams: [{ name: "php", servers: [{ address: "php:9000" }] }],
        locations: [{ path: "\\.php$", match: "regex", action: "fastcgi", upstream: "php" }],
      });
    expect(sent()?.spec?.static).not.toHaveProperty("spa");
    await expect.element(screen.getByText("php:9000", { exact: true })).toBeVisible();
  });
});
