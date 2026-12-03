import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { userEvent } from "vite-plus/test/browser";
import { render } from "../../../test/render";
import SiteWizard from "./SiteWizard";

let quic = false;

function respond(body: unknown) {
  return new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
}

beforeEach(() => {
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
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
