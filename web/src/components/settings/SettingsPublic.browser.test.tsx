import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { userEvent } from "vite-plus/test/browser";
import type { PanelAccess, PanelAccessView } from "@/api/gen";
import { render } from "../../../test/render";
import { settled } from "../../../test/settled";
import { Toaster } from "@/components/ui/toast";
import SettingsPublic from "./SettingsPublic";

let view: PanelAccessView;
let sent: PanelAccess[];

function switchOf(root: HTMLElement, id: string) {
  return (
    root
      .querySelector(`[data-slot=field]:has(#${id})`)
      ?.querySelector<HTMLElement>("[data-slot=switch]") ?? null
  );
}

function respond(body: unknown) {
  return new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
}

beforeEach(() => {
  sent = [];
  view = {
    domain: "",
    port: 22797,
    entry_path: "/OldEntryPath123",
    restricted: false,
    client_ip: "203.0.113.7",
    urls: [],
    restart: false,
    listen: { family: "any", interfaces: [] },
    host_interfaces: [
      {
        name: "eth0",
        kind: "physical",
        up: true,
        addresses: [{ address: "203.0.113.2", family: "ipv4" }],
      },
      {
        name: "tailscale0",
        kind: "tailscale",
        up: true,
        addresses: [{ address: "100.64.0.2", family: "ipv4" }],
      },
    ],
    public: {
      enabled: true,
      port: 35960,
      family: "any",
      web_server: false,
      path: "/PublicPath_123",
    },
    public_url: "https://203.0.113.2:35960",
    public_listening: true,
  };
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = input.url;
    if (url.includes("/panel/access") && input.method === "PUT") {
      const body = (await input.json()) as PanelAccess;
      sent.push(body);
      const p = body.public!;
      view = {
        ...view,
        public: {
          enabled: true,
          port: p.port || view.public!.port,
          domain: p.domain,
          certificate: p.certificate,
          web_server: p.domain ? (p.web_server ?? view.public!.web_server) : false,
          edge_only: p.edge_only ?? view.public!.edge_only,
          family: p.family ?? view.public!.family,
          interfaces: p.interfaces ?? view.public!.interfaces,
          path: p.path ?? view.public!.path,
        },
        public_url: p.domain && p.web_server ? `https://${p.domain}` : view.public_url,
        restart: !!p.path && p.path !== view.public!.path,
      };
      return respond(view);
    }
    if (url.includes("/panel/access")) return respond(view);
    if (url.includes("/certificates")) return respond({ items: [] });
    return respond({});
  });
});
afterEach(() => vi.unstubAllGlobals());

describe("public address", () => {
  it("IP versions and the web server follow each edit and are sent as chosen", async () => {
    await using screen = await render(<SettingsPublic />);
    const root = screen.container;
    const save = () =>
      [...root.querySelectorAll<HTMLButtonElement>("button[type=submit]")].find(
        (b) => b.getAttribute("form") === "settings-public",
      )!;
    const tab = (label: string) =>
      [...root.querySelectorAll<HTMLElement>("[role=tab]")].find((b) => b.textContent === label)!;
    const toggle = () => root.querySelector<HTMLElement>("[data-slot=switch]");
    const domain = () => root.querySelector<HTMLInputElement>("#pub-domain")!;
    await vi.waitFor(() => expect(tab("IPv4")).toBeTruthy());

    expect(toggle(), "no web server switch without a domain").toBeNull();
    await userEvent.click(tab("IPv6"));
    await vi.waitFor(() => expect(save().disabled).toBe(false));
    await userEvent.click(save());
    await vi.waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]!.public).toMatchObject({ family: "ipv6", domain: "" });
    expect(sent[0]!.public!.web_server).toBeUndefined();
    expect(sent[0]!.public!.path, "an unchanged path is not sent").toBeUndefined();
    await settled(save);

    await userEvent.fill(domain(), "hooks.example.com");
    await vi.waitFor(() => expect(toggle()).toBeTruthy());
    expect(toggle()!.hasAttribute("data-checked")).toBe(false);
    await userEvent.click(toggle()!);
    await vi.waitFor(() =>
      expect(root.textContent).toContain("Webhook URLs and the MCP address change"),
    );
    await userEvent.click(save());
    await vi.waitFor(() => expect(sent).toHaveLength(2));
    expect(sent[1]!.public).toMatchObject({
      family: "ipv6",
      domain: "hooks.example.com",
      web_server: true,
    });
    await settled(save);
    expect(root.textContent).toContain("https://hooks.example.com");
    expect(tab("IPv6").getAttribute("aria-selected")).toBe("true");

    await userEvent.click(toggle()!);
    await vi.waitFor(() => expect(save().disabled).toBe(false));
    await userEvent.click(toggle()!);
    await settled(save);
  });

  it("interfaces: sent as chosen, never together with the web server, warnings after each edit", async () => {
    await using screen = await render(<SettingsPublic />);
    const root = screen.container;
    const text = () => root.textContent ?? "";
    const save = () =>
      [...root.querySelectorAll<HTMLButtonElement>("button[type=submit]")].find(
        (b) => b.getAttribute("form") === "settings-public",
      )!;
    const box = async (name: string) => {
      root.querySelector<HTMLButtonElement>("[data-slot=listen-all] button")?.click();
      return await vi.waitFor(() =>
        [...root.querySelectorAll("[data-slot=listen-list] label")]
          .find((l) => l.querySelector(".font-mono")?.textContent === name)!
          .querySelector<HTMLElement>("[data-slot=checkbox]")!,
      );
    };
    const web = () => switchOf(root, "pub-web");
    const domain = () => root.querySelector<HTMLInputElement>("#pub-domain")!;
    const chosen = () =>
      root.querySelector("[data-slot=listen-all]")
        ? ["all"]
        : [...root.querySelectorAll("[data-slot=listen-list] label")]
            .filter((l) => l.querySelector("[aria-checked=true]"))
            .map((l) => l.querySelector(".font-mono")?.textContent ?? "all");
    const ifacesWarning = "reach the panel only through these interfaces";
    const withWeb = "interfaces would not limit it";
    await vi.waitFor(() => expect(text()).toContain("All interfaces"));
    const steps: [
      string,
      () => Promise<unknown>,
      { ifaces: string[]; conflict?: boolean; saved?: string[] },
    ][] = [
      ["loaded", async () => {}, { ifaces: [] }],
      [
        "tailnet only",
        async () => userEvent.click(await box("tailscale0")),
        { ifaces: ["tailscale0"] },
      ],
      ["saved", () => userEvent.click(save()), { ifaces: ["tailscale0"], saved: ["tailscale0"] }],
      ["domain", () => userEvent.fill(domain(), "hooks.example.com"), { ifaces: ["tailscale0"] }],
      [
        "web server on clashes",
        () => userEvent.click(web()!),
        { ifaces: ["tailscale0"], conflict: true },
      ],
      ["every interface", async () => userEvent.click(await box("tailscale0")), { ifaces: [] }],
      ["saved with the web server", () => userEvent.click(save()), { ifaces: [], saved: [] }],
      [
        "eth0 clashes",
        async () => userEvent.click(await box("eth0")),
        { ifaces: ["eth0"], conflict: true },
      ],
      ["domain cleared", () => userEvent.fill(domain(), ""), { ifaces: ["eth0"] }],
      [
        "domain back",
        () => userEvent.fill(domain(), "hooks.example.com"),
        { ifaces: ["eth0"], conflict: true },
      ],
      ["web server off", () => userEvent.click(web()!), { ifaces: ["eth0"] }],
      ["saved on eth0", () => userEvent.click(save()), { ifaces: ["eth0"], saved: ["eth0"] }],
      ["every interface again", async () => userEvent.click(await box("eth0")), { ifaces: [] }],
      ["saved open", () => userEvent.click(save()), { ifaces: [], saved: [] }],
    ];
    for (const [name, act, want] of steps) {
      const before = sent.length;
      await act();
      if (want.saved) {
        await vi.waitFor(() => expect(sent).toHaveLength(before + 1));
        expect(sent.at(-1)!.public!.interfaces, name).toEqual(want.saved);
        await settled(save);
      }
      await vi.waitFor(() =>
        expect(chosen(), name).toEqual(want.ifaces.length ? want.ifaces : ["all"]),
      );
      const conflict = !!want.conflict;
      expect(text().includes(withWeb), `${name}: clash shown`).toBe(conflict);
      expect(text().includes(ifacesWarning), `${name}: interfaces warning`).toBe(
        want.ifaces.length > 0 && !conflict,
      );
      if (conflict) expect(save().disabled, `${name}: save blocked`).toBe(true);
      expect(text(), `${name}: no firewall wording`).not.toContain(
        "ports 80 and 443 of every site",
      );
    }
  });

  it("the port closes only with the web server, and the web server switch takes it along", async () => {
    view.public = {
      ...view.public!,
      domain: "hooks.example.com",
      certificate: "c1",
      web_server: true,
      edge_only: false,
    };
    await using screen = await render(<SettingsPublic />);
    const root = screen.container;
    const text = () => root.textContent ?? "";
    const save = () =>
      [...root.querySelectorAll<HTMLButtonElement>("button[type=submit]")].find(
        (b) => b.getAttribute("form") === "settings-public",
      )!;
    const web = () => switchOf(root, "pub-web")!;
    const edge = () => switchOf(root, "pub-edge-only");
    const families = () => [...root.querySelectorAll("[role=tab]")].length;
    const warning = "While the web server is down";
    await vi.waitFor(() => expect(edge()).toBeTruthy());
    expect(families()).toBe(3);

    await userEvent.click(edge()!);
    await vi.waitFor(() => expect(text()).toContain(warning));
    expect(families(), "no IP versions for a closed port").toBe(0);
    expect(text()).not.toContain("Webhook URLs and the MCP address change");
    await userEvent.click(save());
    await vi.waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]!.public).toMatchObject({
      web_server: true,
      edge_only: true,
      domain: "hooks.example.com",
    });
    await settled(save);
    expect(text()).not.toContain(warning);
    expect(edge()!.hasAttribute("data-checked")).toBe(true);

    await userEvent.click(web());
    expect(edge(), "no edge-only switch without the web server").toBeNull();
    await vi.waitFor(() => expect(families()).toBe(3));
    await userEvent.click(web());
    await vi.waitFor(() => expect(edge()).toBeTruthy());
    expect(
      edge()!.hasAttribute("data-checked"),
      "turning the web server off reopened the port",
    ).toBe(false);
    await userEvent.click(web());
    await userEvent.click(save());
    await vi.waitFor(() => expect(sent).toHaveLength(2));
    expect(sent[1]!.public).toMatchObject({ web_server: false, edge_only: false });
  });

  it("the public path is checked, generated, and sent only when changed", async () => {
    await using screen = await render(
      <>
        <SettingsPublic />
        <Toaster />
      </>,
    );
    const root = screen.container;
    const text = () => root.textContent ?? "";
    const save = () =>
      [...root.querySelectorAll<HTMLButtonElement>("button[type=submit]")].find(
        (b) => b.getAttribute("form") === "settings-public",
      )!;
    const path = () => root.querySelector<HTMLInputElement>("#pub-path")!;
    const generate = () =>
      [...root.querySelectorAll<HTMLButtonElement>("button")].find(
        (b) => b.textContent?.trim() === "Generate",
      )!;
    const warning = "MCP clients connected with OAuth must connect again";
    await vi.waitFor(() => expect(path().value).toBe("/PublicPath_123"));
    expect(text()).not.toContain(warning);

    await userEvent.fill(path(), "/firewall");
    await vi.waitFor(() => expect(text()).toContain(warning));
    await userEvent.click(save());
    await vi.waitFor(() => expect(text()).toContain("with at least one capital letter"));
    expect(sent, "an invalid path is not sent").toHaveLength(0);

    await userEvent.fill(path(), "/PublicPath_123");
    await settled(save);
    expect(text()).not.toContain(warning);

    await userEvent.click(generate());
    await vi.waitFor(() => expect(path().value).not.toBe("/PublicPath_123"));
    const fresh = path().value;
    expect(fresh).toMatch(/^\/[A-Za-z0-9_-]{16}$/);
    await userEvent.click(save());
    await vi.waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]!.public).toMatchObject({ path: fresh, enabled: true });
    await vi.waitFor(() =>
      expect(document.body.textContent).toContain("restarting with the new path"),
    );
  });

  it("the public URL or why there is none, after each state of the port", async () => {
    const steps: [string, Partial<PanelAccessView>, string | null][] = [
      ["everywhere", {}, "https://203.0.113.2:35960"],
      [
        "an interface with an address",
        { public_url: "https://100.64.0.2:35960" },
        "https://100.64.0.2:35960",
      ],
      ["an interface without an address", { public_url: "" }, null],
      ["the interface is not on the host", { public_url: "", public_listening: false }, ""],
      [
        "the address came back",
        { public_url: "https://100.64.0.2:35960" },
        "https://100.64.0.2:35960",
      ],
    ];
    const base = view;
    for (const [name, patch, url] of steps) {
      view = {
        ...base,
        ...patch,
        public: { ...base.public!, interfaces: name === "everywhere" ? [] : ["tailscale0"] },
      };
      await using screen = await render(<SettingsPublic />);
      const root = screen.container;
      await vi.waitFor(() => expect(root.querySelector("#pub-path"), name).toBeTruthy());
      await vi.waitFor(() => expect(screen.client.isFetching(), name).toBe(0));
      const shown = root.querySelector<HTMLAnchorElement>("a[target=_blank]")?.textContent ?? "";
      expect(shown, name).toBe(url ?? "");
      expect(!!root.querySelector("[data-slot=public-unreachable]"), name).toBe(url === null);
      expect(root.querySelector("[data-slot=public-unreachable] a"), name).toBeNull();
    }
  });
});
