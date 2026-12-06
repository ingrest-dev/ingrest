import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { userEvent } from "vite-plus/test/browser";
import type { PanelAccess, PanelAccessView } from "@/api/gen";
import { render } from "../../../test/render";
import { ready, settled } from "../../../test/settled";
import SettingsPanel from "./SettingsPanel";

let view: PanelAccessView;

function toggleOf(root: HTMLElement) {
  return root.querySelector<HTMLElement>("[data-slot=switch]")!;
}
let sent: PanelAccess[];
let next: Partial<PanelAccessView>;
let confirms: number;
let cancels: number;
let reject: { field: string; message: string } | undefined;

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

let fwConfig: Record<string, unknown> = {};

beforeEach(() => {
  fwConfig = { enabled: true, policy: "accept", rules: [] };
  sent = [];
  next = {};
  confirms = 0;
  cancels = 0;
  view = {
    domain: "dash.example.com",
    certificate: "",
    web_server: true,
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
        addresses: [{ address: "203.0.113.2", family: "ipv4" }],
        up: true,
      },
      {
        name: "wg0",
        kind: "wireguard",
        addresses: [{ address: "10.8.0.1", family: "ipv4" }],
        up: true,
      },
    ],
  };
  reject = undefined;
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = input.url;
    if (url.includes("/panel/access") && input.method === "PUT") {
      const body = (await input.json()) as PanelAccess;
      sent.push(body);
      if (reject)
        return new Response(
          JSON.stringify({
            status: 422,
            detail: reject.message,
            errors: [{ location: `body.${reject.field}`, message: reject.message }],
          }),
          { status: 422, headers: { "Content-Type": "application/problem+json" } },
        );
      view = {
        ...view,
        domain: body.domain ?? "",
        certificate: body.certificate ?? "",
        web_server: body.domain ? (body.web_server ?? view.web_server) : false,
        entry_path: body.entry_path ?? view.entry_path,
        listen: next.pending ? view.listen : (body.listen ?? view.listen),
        edge_only: next.pending ? view.edge_only : (body.edge_only ?? view.edge_only),
        pending: next.pending,
      };
      return respond(view);
    }
    if (url.includes("/panel/access/confirm")) {
      confirms++;
      view = {
        ...view,
        listen: view.pending!.listen,
        edge_only: view.pending!.edge_only || view.edge_only,
        pending: undefined,
      };
      return respond(view);
    }
    if (url.includes("/panel/access/pending")) {
      cancels++;
      view = { ...view, pending: undefined };
      return respond(view);
    }
    if (url.includes("/panel/access")) return respond(view);
    if (url.includes("/firewall")) return respond({ config: { ...fwConfig }, essentials: [] });
    if (url.includes("/certificates")) return respond({ items: [] });
    if (url.includes("/nodes/local")) return respond({ id: "local", name: "local", host: {} });
    return respond({});
  });
});
afterEach(() => vi.unstubAllGlobals());

describe("panel domain through the web server", () => {
  it("the switch follows the saved state and sends the field only with a domain", async () => {
    await using screen = await render(<SettingsPanel />);
    const toggle = () => screen.container.querySelector<HTMLElement>("[data-slot=switch]");
    const save = () =>
      [...screen.container.querySelectorAll<HTMLButtonElement>("button[type=submit]")].find(
        (b) => b.getAttribute("form") === "settings-panel",
      )!;
    const checked = () => toggle()!.hasAttribute("data-checked");
    await vi.waitFor(() => expect(toggle()).not.toBeNull());
    const steps: [
      string,
      () => Promise<void>,
      { on: boolean | null; dirty: boolean; sent?: Pick<PanelAccess, "domain" | "web_server"> },
    ][] = [
      ["loaded", async () => {}, { on: true, dirty: false }],
      ["off", async () => await userEvent.click(toggle()!), { on: false, dirty: true }],
      ["back on", async () => await userEvent.click(toggle()!), { on: true, dirty: false }],
      ["off again", async () => await userEvent.click(toggle()!), { on: false, dirty: true }],
      [
        "saved",
        async () => await userEvent.click(save()),
        { on: false, dirty: false, sent: { domain: "dash.example.com", web_server: false } },
      ],
      [
        "domain cleared",
        async () =>
          await userEvent.clear(screen.container.querySelector<HTMLElement>("#p-domain")!),
        { on: null, dirty: true },
      ],
      [
        "saved without a domain",
        async () => await userEvent.click(save()),
        { on: null, dirty: false, sent: { domain: "", web_server: undefined } },
      ],
      [
        "new domain",
        async () => {
          await userEvent.type(
            screen.container.querySelector<HTMLElement>("#p-domain")!,
            "panel.example.com",
          );
        },
        { on: false, dirty: true },
      ],
      [
        "saved new domain",
        async () => await userEvent.click(save()),
        { on: false, dirty: false, sent: { domain: "panel.example.com", web_server: false } },
      ],
    ];
    for (const [name, act, want] of steps) {
      const before = sent.length;
      await act();
      await vi.waitFor(() => {
        expect(sent.length, name).toBe(before + (want.sent ? 1 : 0));
        expect(save().querySelector("[data-slot=spinner], .animate-spin"), name).toBeNull();
        expect(toggle() === null ? null : checked(), name).toBe(want.on);
        expect(save().disabled, name).toBe(!want.dirty);
      });
      if (want.sent) {
        expect(sent.length, name).toBe(before + 1);
        expect(sent.at(-1)!.domain, name).toBe(want.sent.domain);
        expect(sent.at(-1)!.web_server, name).toBe(want.sent.web_server);
        expect("web_server" in sent.at(-1)!, name).toBe(want.sent.web_server !== undefined);
      } else {
        expect(sent.length, name).toBe(before);
      }
    }
  });

  it("the entry path is checked, and sent only when changed", async () => {
    await using screen = await render(<SettingsPanel />);
    const entry = () => screen.container.querySelector<HTMLInputElement>("#p-entry")!;
    const save = () =>
      [...screen.container.querySelectorAll<HTMLButtonElement>("button[type=submit]")].find(
        (b) => b.getAttribute("form") === "settings-panel",
      )!;
    const warning = () => screen.container.textContent?.includes("old path stops working");
    await vi.waitFor(() => expect(entry().value).toBe("/OldEntryPath123"));
    await userEvent.fill(entry(), "/short");
    expect(warning()).toBe(true);
    await userEvent.click(save());
    await vi.waitFor(() =>
      expect(screen.container.textContent).toContain("8 to 64 letters, digits, - or _"),
    );
    expect(sent).toHaveLength(0);
    await userEvent.fill(entry(), "/firewall");
    await userEvent.click(save());
    await vi.waitFor(() =>
      expect(screen.container.textContent).toContain("at least one capital letter, digit or _"),
    );
    expect(sent).toHaveLength(0);
    await userEvent.fill(entry(), "/OldEntryPath123");
    expect(save().disabled).toBe(true);
    expect(warning()).toBe(false);
    const generate = [...screen.container.querySelectorAll("button")].find(
      (b) => b.textContent === "Generate",
    )!;
    await userEvent.click(generate);
    const generated = entry().value;
    expect(generated).toMatch(/^\/(?=[a-z-]*[A-Z0-9_])[A-Za-z0-9_-]{16}$/);
    await userEvent.click(save());
    await vi.waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0].entry_path).toBe(generated);
    await vi.waitFor(() => expect(entry().value).toBe(generated));
    await settled(save);
    await userEvent.click(toggleOf(screen.container));
    await userEvent.click(save());
    await vi.waitFor(() => expect(sent).toHaveLength(2));
    expect("entry_path" in sent[1]).toBe(false);
  });

  it("interfaces and IP versions follow each edit and are sent as chosen", async () => {
    view.web_server = false;
    await using screen = await render(<SettingsPanel />);
    const save = () =>
      [...screen.container.querySelectorAll<HTMLButtonElement>("button[type=submit]")].find(
        (b) => b.getAttribute("form") === "settings-panel",
      )!;
    const chip = (name: string) =>
      [...screen.container.querySelectorAll<HTMLButtonElement>("button[aria-pressed]")].find(
        (b) => b.textContent === name,
      )!;
    const tab = (label: string) =>
      [...screen.container.querySelectorAll<HTMLElement>("[role=tab]")].find(
        (b) => b.textContent === label,
      )!;
    const warning = () => !!screen.container.textContent?.includes("listen-reset");
    await vi.waitFor(() => expect(chip("eth0")).toBeTruthy());
    const steps: [
      string,
      () => Promise<void>,
      {
        pressed: string[];
        family: string;
        dirty: boolean;
        sent?: { family: string; interfaces: string[] };
      },
    ][] = [
      ["loaded", async () => {}, { pressed: [], family: "IPv4 + IPv6", dirty: false }],
      [
        "wg0",
        async () => await userEvent.click(chip("wg0")),
        { pressed: ["wg0"], family: "IPv4 + IPv6", dirty: true },
      ],
      [
        "eth0",
        async () => await userEvent.click(chip("eth0")),
        { pressed: ["eth0", "wg0"], family: "IPv4 + IPv6", dirty: true },
      ],
      [
        "wg0 off",
        async () => await userEvent.click(chip("wg0")),
        { pressed: ["eth0"], family: "IPv4 + IPv6", dirty: true },
      ],
      [
        "ipv4",
        async () => await userEvent.click(tab("IPv4")),
        { pressed: ["eth0"], family: "IPv4", dirty: true },
      ],
      [
        "saved",
        async () => await userEvent.click(save()),
        {
          pressed: ["eth0"],
          family: "IPv4",
          dirty: false,
          sent: { family: "ipv4", interfaces: ["eth0"] },
        },
      ],
      [
        "eth0 off",
        async () => await userEvent.click(chip("eth0")),
        { pressed: [], family: "IPv4", dirty: true },
      ],
      [
        "both",
        async () => await userEvent.click(tab("IPv4 + IPv6")),
        { pressed: [], family: "IPv4 + IPv6", dirty: true },
      ],
      [
        "saved back",
        async () => await userEvent.click(save()),
        {
          pressed: [],
          family: "IPv4 + IPv6",
          dirty: false,
          sent: { family: "any", interfaces: [] },
        },
      ],
    ];
    for (const [name, act, want] of steps) {
      const before = sent.length;
      await act();
      await vi.waitFor(() => {
        expect(sent.length, name).toBe(before + (want.sent ? 1 : 0));
        expect(save().disabled, name).toBe(!want.dirty);
        expect(
          ["eth0", "wg0"].filter((n) => chip(n).getAttribute("aria-pressed") === "true"),
          name,
        ).toEqual(want.pressed);
        expect(tab(want.family).getAttribute("aria-selected"), name).toBe("true");
        expect(warning(), name).toBe(want.dirty);
      });
      if (want.sent) expect(sent.at(-1)!.listen, name).toEqual(want.sent);
    }
  });

  it("a change that cuts this browser off waits for confirmation and shows where to confirm", async () => {
    view.web_server = false;
    const elsewhere = "https://10.8.0.1:22797/OldEntryPath123?to=%2Fsettings%23panel";
    next = {
      pending: {
        listen: { family: "any", interfaces: ["wg0"] },
        expires: new Date(Date.now() + 180_000).toISOString(),
        urls: [elsewhere],
      },
    };
    await using screen = await render(<SettingsPanel />);
    const text = () => screen.container.textContent ?? "";
    const button = (label: string) =>
      [...screen.container.querySelectorAll<HTMLButtonElement>("button")].find(
        (b) => b.textContent?.trim() === label,
      );
    const chip = (name: string) =>
      [...screen.container.querySelectorAll<HTMLButtonElement>("button[aria-pressed]")].find(
        (b) => b.textContent === name,
      )!;
    const save = () =>
      [...screen.container.querySelectorAll<HTMLButtonElement>("button[type=submit]")].find(
        (b) => b.getAttribute("form") === "settings-panel",
      )!;
    await vi.waitFor(() => expect(chip("wg0")).toBeTruthy());
    await userEvent.click(chip("wg0"));
    await userEvent.click(save());
    await vi.waitFor(() => expect(text()).toContain("Waiting for confirmation: wg0"));
    expect(sent.at(-1)!.listen).toEqual({ family: "any", interfaces: ["wg0"] });
    expect(screen.container.querySelector(`a[href="${elsewhere}"]`)).toBeTruthy();
    expect(button("Confirm"), "confirm offered on an address that is cut off").toBeUndefined();
    expect(chip("wg0").getAttribute("aria-pressed"), "the form shows the saved state").toBe(
      "false",
    );

    await userEvent.click(button("Cancel")!);
    await vi.waitFor(() => expect(text()).not.toContain("Waiting for confirmation"));
    expect(cancels).toBe(1);

    const here = `https://${location.host}/OldEntryPath123?to=%2Fsettings%23panel`;
    next = {
      pending: {
        listen: { family: "ipv4", interfaces: ["wg0"] },
        expires: new Date(Date.now() + 180_000).toISOString(),
        urls: [here],
      },
    };
    await userEvent.click(chip("wg0"));
    await userEvent.click(save());
    await vi.waitFor(() => expect(button("Confirm")).toBeTruthy());
    next = {};
    await userEvent.click(button("Confirm")!);
    await vi.waitFor(() => expect(text()).not.toContain("Waiting for confirmation"));
    expect(confirms).toBe(1);
    expect(chip("wg0").getAttribute("aria-pressed")).toBe("true");
  });

  it("a domain save leaves edge only out unless it changed", async () => {
    view.certificate = "c1";
    view.pending = {
      listen: { family: "ipv6", interfaces: [] },
      edge_only: false,
      expires: new Date(Date.now() + 180_000).toISOString(),
      urls: ["https://[2001:db8::2]:22797/OldEntryPath123?to=%2Fsettings%23panel"],
    };
    next = { pending: view.pending };
    await using screen = await render(<SettingsPanel />);
    const root = screen.container;
    const save = () =>
      [...root.querySelectorAll<HTMLButtonElement>("button[type=submit]")].find(
        (b) => b.getAttribute("form") === "settings-panel",
      )!;
    const domain = () => root.querySelector<HTMLInputElement>("#p-domain")!;
    const edge = () => switchOf(root, "p-edge-only");
    await vi.waitFor(() => expect(edge()).toBeTruthy());

    await userEvent.fill(domain(), "panel.example.com");
    await vi.waitFor(() => expect(save().disabled).toBe(false));
    await userEvent.click(save());
    await vi.waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]).toMatchObject({ domain: "panel.example.com", web_server: true });
    expect("edge_only" in sent[0]!, "an unchanged edge only would drop the pending change").toBe(
      false,
    );
    expect("listen" in sent[0]!, "an unchanged listen would drop the pending change").toBe(false);
    await settled(save);

    next = {};
    await userEvent.click(edge()!);
    await userEvent.click(save());
    await vi.waitFor(() => expect(sent).toHaveLength(2));
    expect(sent[1]!.edge_only).toBe(true);
  });

  it("closing the port waits for the domain, locks the domain and opens again", async () => {
    view.certificate = "c1";
    const pendingAt = (host: string) => ({
      pending: {
        listen: { family: "any" as const, interfaces: [] },
        edge_only: true,
        expires: new Date(Date.now() + 180_000).toISOString(),
        urls: [`https://${host}/OldEntryPath123?to=%2Fsettings%23panel`],
      },
    });
    await using screen = await render(<SettingsPanel />);
    const root = screen.container;
    const text = () => root.textContent ?? "";
    const button = (label: string) =>
      [...root.querySelectorAll<HTMLButtonElement>("button")].find(
        (b) => b.textContent?.trim() === label,
      );
    const save = () =>
      [...root.querySelectorAll<HTMLButtonElement>("button[type=submit]")].find(
        (b) => b.getAttribute("form") === "settings-panel",
      )!;
    const edge = () => switchOf(root, "p-edge-only");
    const web = () => switchOf(root, "p-web")!;
    const domain = () => root.querySelector<HTMLInputElement>("#p-domain")!;
    const warning = "The panel then depends on the web server";
    await vi.waitFor(() => expect(edge()).toBeTruthy());
    expect(edge()!.hasAttribute("data-checked")).toBe(false);

    await userEvent.click(edge()!);
    await vi.waitFor(() => expect(text()).toContain(warning));
    await userEvent.click(edge()!);
    await settled(save);
    expect(text()).not.toContain(warning);

    await userEvent.click(web());
    expect(edge(), "no edge-only switch without the web server").toBeNull();
    await userEvent.click(web());
    await vi.waitFor(() => expect(edge()).toBeTruthy());

    next = pendingAt("dash.example.com");
    await userEvent.click(edge()!);
    await userEvent.click(save());
    await vi.waitFor(() => expect(text()).toContain("close port 22797"));
    expect(sent.at(-1)).toMatchObject({
      domain: "dash.example.com",
      web_server: true,
      edge_only: true,
    });
    expect(text()).toContain("Open the panel at this address");
    expect(button("Confirm"), "confirm offered away from the domain").toBeUndefined();
    expect(edge()!.hasAttribute("data-checked"), "the form shows the saved state").toBe(false);
    expect(domain().disabled).toBe(false);
    await userEvent.click(button("Cancel")!);
    await vi.waitFor(() => expect(text()).not.toContain("close port"));

    next = pendingAt(location.host);
    await userEvent.click(edge()!);
    await ready(save);
    await userEvent.click(save());
    await vi.waitFor(() => expect(button("Confirm")).toBeTruthy());
    expect(text()).toContain("This page came through the web server");
    next = {};
    await userEvent.click(button("Confirm")!);
    await vi.waitFor(() => expect(domain().disabled).toBe(true));
    expect(confirms).toBe(1);
    expect(edge()!.hasAttribute("data-checked")).toBe(true);
    expect(web().hasAttribute("data-disabled")).toBe(true);
    expect(text()).toContain(
      "The panel port is closed: the panel answers only at dash.example.com",
    );
    expect(
      root.querySelector("button[aria-pressed]"),
      "no interface choice while closed",
    ).toBeNull();

    await userEvent.click(edge()!);
    await ready(save);
    expect(text()).not.toContain(warning);
    await userEvent.click(save());
    await vi.waitFor(() => expect(domain().disabled).toBe(false));
    expect(sent.at(-1)!.edge_only).toBe(false);
    expect(root.querySelector("button[aria-pressed]")).toBeTruthy();
  });

  it("shows the panel sources from the firewall and links to its row", async () => {
    view.web_server = false;
    view.restricted = true;
    fwConfig.access = [{ service: "panel", sources: ["@asn:64496", "203.0.113.7"] }];
    await using screen = await render(<SettingsPanel />);
    const text = () => screen.container.textContent ?? "";
    await vi.waitFor(() => expect(text()).toContain("@asn:64496, 203.0.113.7"));
    expect(text()).toContain("The public address is off");
    expect(text()).not.toContain("Every address");
    const link = [...screen.container.querySelectorAll<HTMLAnchorElement>("a")].find(
      (a) => a.textContent === "Change in the firewall",
    )!;
    expect(link.getAttribute("href")).toContain("/firewall?access=panel");
    expect(screen.container.querySelector("input[placeholder='203.0.113.0/24']")).toBeNull();
  });

  it("an open panel says so", async () => {
    await using screen = await render(<SettingsPanel />);
    await vi.waitFor(() =>
      expect(screen.container.textContent).toContain("Every address (with the password and 2FA)"),
    );
    expect(screen.container.textContent).not.toContain("The public address is off");
  });

  it("one save carries the domain and the interfaces; each edit keeps the other", async () => {
    view.web_server = false;
    await using screen = await render(<SettingsPanel />);
    const root = screen.container;
    const save = () =>
      [...root.querySelectorAll<HTMLButtonElement>("button[type=submit]")].find(
        (b) => b.getAttribute("form") === "settings-panel",
      )!;
    const cancel = () =>
      [...root.querySelectorAll<HTMLButtonElement>("button")].find(
        (b) => b.textContent?.trim() === "Cancel",
      );
    const chip = (name: string) =>
      [...root.querySelectorAll<HTMLButtonElement>("button[aria-pressed]")].find(
        (b) => b.textContent === name,
      )!;
    const domain = () => root.querySelector<HTMLInputElement>("#p-domain")!;
    expect(root.textContent).not.toContain("Who can open the panel");
    await vi.waitFor(() => expect(chip("eth0")).toBeTruthy());
    expect(root.querySelector("form#settings-access")).toBeNull();

    await userEvent.fill(domain(), "panel.example.com");
    await userEvent.click(chip("eth0"));
    expect(domain().value).toBe("panel.example.com");
    expect(save().disabled).toBe(false);
    await userEvent.click(cancel()!);
    expect(domain().value).toBe("dash.example.com");
    expect(chip("eth0").getAttribute("aria-pressed")).toBe("false");
    expect(save().disabled).toBe(true);

    await userEvent.fill(domain(), "panel.example.com");
    await userEvent.click(chip("eth0"));
    expect(domain().value).toBe("panel.example.com");
    expect(chip("eth0").getAttribute("aria-pressed")).toBe("true");
    await userEvent.click(save());
    await vi.waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]).toMatchObject({
      domain: "panel.example.com",
      listen: { family: "any", interfaces: ["eth0"] },
    });
    await settled(save);
    expect(chip("eth0").getAttribute("aria-pressed")).toBe("true");
    expect(domain().value).toBe("panel.example.com");

    await userEvent.fill(domain(), "dash.example.com");
    await userEvent.click(save());
    await vi.waitFor(() => expect(sent).toHaveLength(2));
    expect("listen" in sent[1]!).toBe(false);
    expect("allow_ips" in sent[1]!).toBe(false);
    await settled(save);
    expect(chip("eth0").getAttribute("aria-pressed")).toBe("true");
  });

  it("the port or entry path and the interfaces cannot go in one save", async () => {
    view.web_server = false;
    await using screen = await render(<SettingsPanel />);
    const root = screen.container;
    const save = () =>
      [...root.querySelectorAll<HTMLButtonElement>("button[type=submit]")].find(
        (b) => b.getAttribute("form") === "settings-panel",
      )!;
    const chip = (name: string) =>
      [...root.querySelectorAll<HTMLButtonElement>("button[aria-pressed]")].find(
        (b) => b.textContent === name,
      )!;
    const blocked = () =>
      !!root.textContent?.includes(
        "Save the port or entry path and the interfaces or IP versions separately",
      );
    const port = () => root.querySelector<HTMLInputElement>("#p-port")!;
    const entry = () => root.querySelector<HTMLInputElement>("#p-entry")!;
    const tab = (label: string) =>
      [...root.querySelectorAll<HTMLElement>("[role=tab]")].find((b) => b.textContent === label)!;
    await vi.waitFor(() => expect(chip("eth0")).toBeTruthy());
    const steps: [string, () => Promise<void>, { blocked: boolean; dirty: boolean }][] = [
      ["port", async () => await userEvent.fill(port(), "30000"), { blocked: false, dirty: true }],
      ["eth0 too", async () => await userEvent.click(chip("eth0")), { blocked: true, dirty: true }],
      [
        "port back",
        async () => await userEvent.fill(port(), "22797"),
        { blocked: false, dirty: true },
      ],
      [
        "entry",
        async () => await userEvent.fill(entry(), "/NewEntryPath456"),
        { blocked: true, dirty: true },
      ],
      [
        "eth0 off",
        async () => await userEvent.click(chip("eth0")),
        { blocked: false, dirty: true },
      ],
      [
        "entry back",
        async () => await userEvent.fill(entry(), "/OldEntryPath123"),
        { blocked: false, dirty: false },
      ],
      ["ipv4", async () => await userEvent.click(tab("IPv4")), { blocked: false, dirty: true }],
      [
        "port with ipv4",
        async () => await userEvent.fill(port(), "30000"),
        { blocked: true, dirty: true },
      ],
      [
        "family back",
        async () => await userEvent.click(tab("IPv4 + IPv6")),
        { blocked: false, dirty: true },
      ],
    ];
    for (const [step, run, want] of steps) {
      await run();
      await vi.waitFor(() => {
        expect(blocked(), step).toBe(want.blocked);
        expect(save().disabled, step).toBe(!want.dirty || want.blocked);
      });
    }
    expect(sent).toHaveLength(0);
  });

  it("a listen error shows while the port is closed", async () => {
    view.certificate = "c1";
    view.edge_only = true;
    reject = { field: "listen", message: "the panel port stays closed" };
    await using screen = await render(<SettingsPanel />);
    const root = screen.container;
    const save = () =>
      [...root.querySelectorAll<HTMLButtonElement>("button[type=submit]")].find(
        (b) => b.getAttribute("form") === "settings-panel",
      )!;
    const port = await vi.waitFor(() => {
      const el = root.querySelector<HTMLInputElement>("#p-port");
      expect(el).toBeTruthy();
      return el!;
    });
    await userEvent.fill(port, "22798");
    await userEvent.click(save());
    await vi.waitFor(() => expect(sent).toHaveLength(1));
    await vi.waitFor(() =>
      expect(root.querySelector("[data-slot=field-error]")?.textContent).toContain(
        "the panel port stays closed",
      ),
    );
  });
});
