import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { render } from "../../../test/render";
import SshPendingBar from "./SshPendingBar";
import SshServer from "./SshServer";

function respond(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": status >= 400 ? "application/problem+json" : "application/json" },
  });
}

let field = "";
let puts: unknown[] = [];
let pending: unknown = undefined;
let gone: { address: string; interface: string; gone: boolean }[] = [];

beforeEach(() => {
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    if (input.method === "PUT" && path === "/ssh" && !field) {
      puts.push(await input.json());
      return respond({});
    }
    if (input.method === "PUT" && path === "/ssh")
      return respond(
        {
          status: 422,
          code: "invalid_ssh",
          detail: `${field}: refused`,
          errors: [{ location: `body.${field}`, message: `${field} refused` }],
        },
        422,
      );
    if (path === "/ssh")
      return respond({
        available: true,
        managed: true,
        settings: {
          port: 22,
          listen_addresses: gone.map((g) => g.address),
          address_family: "any",
          password_auth: true,
          permit_root_login: "prohibit-password",
        },
        ports: [22],
        interfaces: [
          {
            name: "eth0",
            kind: "physical",
            up: true,
            addresses: [
              { address: "192.0.2.10", family: "ipv4" },
              { address: "2001:db8::10", family: "ipv6" },
            ],
          },
          {
            name: "wg0",
            kind: "wireguard",
            up: true,
            addresses: [{ address: "10.8.0.1", family: "ipv4" }],
          },
        ],
        pending,
      });
    return respond({ items: [] });
  });
});
afterEach(() => {
  vi.unstubAllGlobals();
  field = "";
  puts = [];
  pending = undefined;
  gone = [];
});

describe("ssh settings errors", () => {
  for (const f of ["permit_root_login", "password_auth", "port", "listen_addresses"]) {
    it(`shows a ${f} error next to its control`, async () => {
      field = f;
      await using screen = await render(<SshServer />);
      await screen.getByRole("tab", { name: "Disabled" }).click();
      await screen.getByRole("button", { name: "Save" }).click();
      await expect.element(screen.getByText(`${f} refused`)).toBeVisible();
    });
  }
  it("links root login to terminal users", async () => {
    await using screen = await render(<SshServer />);
    await expect
      .element(screen.getByRole("link", { name: "Terminal users" }))
      .toHaveAttribute("href", expect.stringContaining("/terminal#users"));
  });
});

describe("ssh listen settings", () => {
  const boxes = () =>
    [...document.querySelectorAll<HTMLElement>("[data-slot=listen-list] label")].map((l) => [
      l.textContent,
      l.querySelector("[data-slot=checkbox]")?.getAttribute("aria-checked"),
    ]);

  it("marks a configured address the server no longer has", async () => {
    gone = [{ address: "198.51.100.3", interface: "", gone: true }];
    await using screen = await render(<SshServer />);
    await expect.element(screen.getByText("All addresses")).toBeVisible();
    await expect.element(screen.getByText("Not on this server")).toBeVisible();
    expect(boxes().at(-1)).toEqual(["198.51.100.3", "true"]);
    await screen.getByText("198.51.100.3").click();
    expect(boxes()[0]).toEqual(["All addresses", "true"]);
    expect(boxes().map((b) => b[0])).not.toContain("198.51.100.3");
  });

  it("keeps the address list consistent with the family through edits", async () => {
    await page.viewport(1440, 900);
    await using screen = await render(<SshServer />);
    await expect.element(screen.getByText("All addresses")).toBeVisible();
    expect(boxes()).toEqual([]);
    await screen.getByRole("button", { name: "Change" }).click();
    expect(boxes()).toEqual([
      ["All addresses", "true"],
      ["192.0.2.10", "false"],
      ["2001:db8::10", "false"],
      ["10.8.0.1", "false"],
    ]);

    await screen.getByText("192.0.2.10").click();
    expect(boxes().map((b) => b[1])).toEqual(["false", "true", "false", "false"]);
    await expect.element(screen.getByText(/adds the new addresses/)).toBeVisible();

    await screen.getByText("10.8.0.1").click();
    await screen.getByRole("tab", { name: "IPv6", exact: true }).click();
    expect(boxes()).toEqual([
      ["All addresses", "true"],
      ["2001:db8::10", "false"],
    ]);

    await screen.getByRole("tab", { name: "IPv4", exact: true }).click();
    await screen.getByText("10.8.0.1").click();
    await screen.getByText("192.0.2.10").click();
    await screen.getByText("192.0.2.10").click();
    expect(boxes().map((b) => b[1])).toEqual(["false", "false", "true"]);

    await screen.getByText("All addresses").click();
    expect(boxes().map((b) => b[1])).toEqual(["true", "false", "false"]);
    await screen.getByText("10.8.0.1").click();

    await screen.getByRole("button", { name: "Save" }).click();
    await vi.waitFor(() => expect(puts).toHaveLength(1));
    expect(puts[0]).toEqual({
      port: 22,
      listen_addresses: ["10.8.0.1"],
      address_family: "ipv4",
      password_auth: true,
      permit_root_login: "prohibit-password",
    });
  });

  it("names the listen change in the pending bar when the port stays", async () => {
    pending = {
      port: 22,
      listen_addresses: ["10.8.0.1"],
      address_family: "ipv4",
      previous: 22,
      previous_addresses: [],
      previous_family: "any",
      deadline: new Date(Date.now() + 120_000).toISOString(),
    };
    await using screen = await render(
      <>
        <SshServer />
        <SshPendingBar />
      </>,
    );
    await expect.element(screen.getByText(/Confirm SSH listen settings/)).toBeVisible();
    await expect.element(screen.getByRole("button", { name: "Back to previous" })).toBeVisible();
  });
});
