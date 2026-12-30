import { afterEach, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import { tx } from "@/i18n";
import { render } from "../../test/render";
import { Toaster } from "@/components/ui/toast";
import FirewallPage from "./FirewallPage";
import { clickStill } from "../../test/clickStill";

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": status === 200 ? "application/json" : "application/problem+json" },
  });

afterEach(() => vi.unstubAllGlobals());

type Access = { service: string; sources: string[] };
type Body = { rules: { ports?: string; action: string }[]; access?: Access[] };

function lockedFirewall(start: Access[]) {
  const api = {
    access: start,
    refuse: "",
    lockouts: [] as { field: string; address: string; port?: number; message: string }[],
    puts: [] as { dryRun: boolean; body: Body }[],
  };
  const rules = [{ id: "r1", action: "accept", protocol: "tcp", ports: "8080" }];
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
    const path = url.pathname.replace(/^\/api\/v1/, "");
    if (path === "/firewall" && input.method === "PUT") {
      const dryRun = url.searchParams.get("dry_run") === "true";
      const body = (await input.json()) as Body;
      api.puts.push({ dryRun, body });
      if (api.refuse)
        return json(
          {
            status: 422,
            detail: api.refuse,
            errors: [{ location: "body.access[1].sources", message: api.refuse }],
          },
          422,
        );
      if (!dryRun) api.access = body.access ?? [];
      return json({ changed: true, diff: "+x\n", dry_run: dryRun, lockouts: api.lockouts });
    }
    if (path === "/firewall") {
      return json({
        config: {
          enabled: true,
          policy: "accept",
          allow_ping: true,
          ssh_rate: 0,
          containers: true,
          rules,
          access: api.access,
        },
        essentials: [
          { protocol: "tcp", port: 22, reason: "ssh", service: "ssh" },
          { protocol: "tcp", port: 80, reason: "web", service: "web" },
          { protocol: "tcp", port: 443, reason: "web", service: "web" },
          { protocol: "tcp", port: 24817, reason: "panel", service: "panel" },
        ],
        system: [],
        active: true,
        available: true,
        trusted_bots: { url: "", needed: false, entries: 0 },
      });
    }
    return json({ items: [] });
  });
  return api;
}

function lockedRows() {
  const row = (match: string) =>
    [...document.querySelectorAll("tr")].find((tr) =>
      tr.querySelector("td:nth-child(3)")?.textContent?.startsWith(match),
    )!;
  const sheet = () => document.querySelector("[data-slot=sheet-content]");
  const checkApply = () => page.getByRole("button", { name: tx("common.checkApply") });
  async function openRow(match: string) {
    await expect.poll(() => row(match)).toBeTruthy();
    await userEvent.click(row(match));
    await expect.poll(() => sheet()?.textContent).toContain(tx("firewall.access.sources"));
  }
  async function apply() {
    await clickStill(checkApply());
    await clickStill(page.getByRole("button", { name: tx("firewall.review.apply") }));
    await expect.poll(() => document.querySelector("[role=dialog]")).toBeNull();
  }
  return { row, sheet, checkApply, openRow, apply };
}

it("locked rows edit their sources through the draft and keep the rules", async () => {
  const { puts } = lockedFirewall([]);
  await using _screen = await render(<FirewallPage />, { path: "/firewall#inbound" });
  const { row, sheet, openRow, apply } = lockedRows();
  const changed = tx("firewall.states.changed");

  await openRow("22/tcp");
  const input = page.getByLabelText(tx("firewall.access.sources"));
  await clickStill(input);
  await userEvent.keyboard("AS64496{Enter}192.0.2.7{Enter}");
  await page.getByRole("button", { name: tx("firewall.rule.toDraft") }).click();
  await expect.poll(sheet).toBeNull();
  await expect.poll(() => row("22/tcp").textContent).toContain("@asn:64496, 192.0.2.7");
  expect(row("22/tcp").textContent).toContain(changed);
  expect(row("80/tcp").textContent).toContain(tx("firewall.anySource"));
  await apply();
  const sent = puts.at(-1)!;
  expect(sent.dryRun).toBe(false);
  expect(sent.body.access).toEqual([{ service: "ssh", sources: ["@asn:64496", "192.0.2.7"] }]);
  expect(sent.body.rules.map((r) => r.ports)).toEqual(["8080"]);
  await expect.poll(() => row("22/tcp").textContent).not.toContain(changed);
});

it("a refused check keeps the locked row draft for the next apply", async () => {
  const api = lockedFirewall([{ service: "ssh", sources: ["@asn:64496", "192.0.2.7"] }]);
  await using _screen = await render(<FirewallPage />, { path: "/firewall#inbound" });
  const { row, checkApply, openRow, apply } = lockedRows();

  await openRow("443/tcp");
  await clickStill(page.getByLabelText(tx("firewall.access.sources")));
  await userEvent.keyboard("198.51.100.0/24{Enter}");
  await page.getByRole("button", { name: tx("firewall.rule.toDraft") }).click();
  await expect.poll(() => row("80/tcp").textContent).toContain("198.51.100.0/24");
  expect(row("22/tcp").textContent).toContain("@asn:64496");

  api.refuse = "these sources hold no addresses yet";
  await clickStill(checkApply());
  await expect.poll(() => row("80/tcp").nextElementSibling?.textContent).toContain(api.refuse);
  api.refuse = "";

  await openRow("22/tcp");
  await clickStill(page.getByRole("button", { name: tx("firewall.access.openAll") }));
  await expect.poll(() => row("22/tcp").textContent).toContain(tx("firewall.anySource"));
  await apply();
  expect(api.puts.at(-1)!.body.access).toEqual([{ service: "web", sources: ["198.51.100.0/24"] }]);
});

it("a check that blocks my own address warns in the review and still applies, after each edit", async () => {
  const api = lockedFirewall([]);
  await using _screen = await render(<FirewallPage />, { path: "/firewall#inbound" });
  const { row, checkApply, openRow } = lockedRows();
  const warnings = () => document.querySelector("[data-slot=review-warnings]");
  const applyButton = () => page.getByRole("button", { name: tx("firewall.review.apply") });
  const mine = {
    field: "access[0]",
    address: "198.51.100.9",
    port: 22,
    message: "this would block your own address 198.51.100.9 on port 22",
  };
  const steps: [string, () => Promise<unknown>, typeof api.lockouts, string[]][] = [
    [
      "ssh only from elsewhere",
      async () => {
        await openRow("22/tcp");
        await clickStill(page.getByLabelText(tx("firewall.access.sources")));
        await userEvent.keyboard("192.0.2.7{Enter}");
        await page.getByRole("button", { name: tx("firewall.rule.toDraft") }).click();
      },
      [mine],
      [
        tx("firewall.lockout.port", {
          address: mine.address,
          port: 22,
          place: tx("firewall.lockout.access"),
        }),
      ],
    ],
    [
      "ssh open again",
      async () => {
        await openRow("22/tcp");
        await clickStill(page.getByRole("button", { name: tx("firewall.access.openAll") }));
      },
      [],
      [],
    ],
  ];
  for (const [name, edit, lockouts, lines] of steps) {
    await edit();
    await expect.poll(() => document.querySelector("[data-slot=sheet-content]")).toBeNull();
    api.lockouts = lockouts;
    const before = api.puts.length;
    await clickStill(checkApply());
    await expect.element(applyButton()).toBeEnabled();
    expect(api.puts.at(-1)!.dryRun, name).toBe(true);
    if (lines.length) {
      await expect.poll(() => warnings()?.textContent).toContain(tx("firewall.lockout.title"));
      for (const line of lines) expect(warnings()!.textContent, name).toContain(line);
    } else {
      expect(warnings(), `${name}: no warning`).toBeNull();
    }
    await clickStill(applyButton());
    await expect.poll(() => document.querySelector("[role=dialog]")).toBeNull();
    expect(api.puts.length, name).toBe(before + 2);
    expect(api.puts.at(-1)!.dryRun, `${name}: applied`).toBe(false);
    await expect.poll(() => row("22/tcp").textContent).not.toContain(tx("firewall.states.changed"));
  }
});

it("an only rule on an essential port points to its locked row", async () => {
  lockedFirewall([]);
  await using screen = await render(<FirewallPage />, { path: "/firewall#inbound" });
  const { row, sheet } = lockedRows();
  await expect.poll(() => row("22/tcp")).toBeTruthy();

  await screen.getByRole("button", { name: tx("firewall.rule.add") }).click();
  await clickStill(page.getByRole("tab", { name: tx("firewall.actions.only"), exact: true }));
  await userEvent.fill(page.getByLabelText(tx("firewall.rule.ports")), "22");
  await expect.poll(() => sheet()?.textContent).toContain(tx("firewall.rule.onlyEssential"));
  await userEvent.fill(page.getByLabelText(tx("firewall.rule.ports")), "2200");
  await expect.poll(() => sheet()?.textContent).not.toContain(tx("firewall.rule.onlyEssential"));
});

it("panel sources open from the link after the data and show errors with the firewall off", async () => {
  const refuse = "this would block your own address 198.51.100.9 from the panel";
  let release = () => {};
  const loaded = new Promise<void>((resolve) => (release = resolve));
  const puts: Body[] = [];
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
    const path = url.pathname.replace(/^\/api\/v1/, "");
    if (path === "/firewall" && input.method === "PUT") {
      puts.push((await input.json()) as Body);
      return json(
        {
          status: 422,
          detail: refuse,
          errors: [{ location: "body.access[0]", message: refuse }],
        },
        422,
      );
    }
    if (path === "/firewall") {
      await loaded;
      return json({
        config: {
          enabled: false,
          policy: "accept",
          allow_ping: true,
          ssh_rate: 0,
          containers: true,
          rules: [],
          access: [{ service: "panel", sources: ["192.0.2.0/24"] }],
        },
        essentials: [{ protocol: "tcp", port: 24817, reason: "panel", service: "panel" }],
        system: [],
        active: false,
        available: true,
        trusted_bots: { url: "", needed: false, entries: 0 },
      });
    }
    return json({ items: [] });
  });
  await using screen = await render(<FirewallPage />, { path: "/firewall?access=panel#inbound" });
  const sheet = () => document.querySelector("[data-slot=sheet-content]");
  await new Promise((r) => setTimeout(r, 100));
  expect(sheet()).toBeNull();
  release();
  await expect.poll(() => sheet()?.textContent).toContain("192.0.2.0/24");
  await clickStill(page.getByLabelText(tx("firewall.access.sources")));
  await userEvent.keyboard("203.0.113.0/24{Enter}");
  await page.getByRole("button", { name: tx("firewall.rule.toDraft") }).click();
  await expect.poll(sheet).toBeNull();
  await clickStill(screen.getByRole("button", { name: tx("common.checkApply") }));
  await expect.poll(() => puts.length).toBe(1);
  expect(puts[0]!.access).toEqual([
    { service: "panel", sources: ["192.0.2.0/24", "203.0.113.0/24"] },
  ]);
  await expect.poll(() => document.body.textContent).toContain(refuse);
});

it("a stored only rule on an essential port stays editable after a draft round trip", async () => {
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    if (path === "/firewall")
      return json({
        config: {
          enabled: true,
          policy: "accept",
          allow_ping: true,
          ssh_rate: 0,
          containers: true,
          rules: [
            { id: "r1", action: "only", protocol: "tcp", ports: "22", sources: ["192.0.2.1"] },
          ],
        },
        essentials: [{ protocol: "tcp", port: 22, reason: "ssh", service: "ssh" }],
        system: [],
        active: true,
        available: true,
        trusted_bots: { url: "", needed: false, entries: 0 },
      });
    return json({ items: [] });
  });
  await using _screen = await render(<FirewallPage />, { path: "/firewall#inbound" });
  const row = () =>
    [...document.querySelectorAll("tr")].find((tr) =>
      /^22(?!\d)/.test(tr.querySelector("td:nth-child(3)")?.textContent ?? ""),
    );
  const sheet = () => document.querySelector("[data-slot=sheet-content]");
  const ports = () => page.getByLabelText(tx("firewall.rule.ports"));
  await expect.poll(row).toBeTruthy();
  await userEvent.click(row()!);
  await expect.poll(sheet).toBeTruthy();
  await userEvent.fill(ports(), "2200");
  await page.getByRole("button", { name: tx("firewall.rule.toDraft") }).click();
  await expect.poll(sheet).toBeNull();
  const edited = [...document.querySelectorAll("tr")].find((tr) =>
    /^2200(?!\d)/.test(tr.querySelector("td:nth-child(3)")?.textContent ?? ""),
  )!;
  await userEvent.click(edited);
  await expect.poll(sheet).toBeTruthy();
  await userEvent.fill(ports(), "22");
  await new Promise((r) => setTimeout(r, 100));
  expect(sheet()?.textContent).not.toContain(tx("firewall.rule.onlyEssential"));
});

it("locked and rule rows open from the keyboard, warn on bypassing rules and add my address", async () => {
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    if (path === "/panel/access")
      return json({
        client_ip: "198.51.100.9",
        client_asn: 64496,
        client_asn_org: "Example Net",
        port: 24817,
        host_interfaces: [],
      });
    if (path === "/firewall")
      return json({
        config: {
          enabled: true,
          policy: "accept",
          allow_ping: true,
          ssh_rate: 0,
          containers: true,
          rules: [{ id: "r1", action: "accept", protocol: "tcp", ports: "8080" }],
          access: [{ service: "ssh", sources: ["192.0.2.0/24"] }],
        },
        essentials: [
          { protocol: "tcp", port: 22, reason: "ssh", service: "ssh" },
          { protocol: "tcp", port: 80, reason: "web", service: "web" },
          { protocol: "tcp", port: 443, reason: "web", service: "web" },
          { protocol: "tcp", port: 7443, reason: "nodes", service: "nodes" },
        ],
        system: [],
        active: true,
        available: true,
        trusted_bots: { url: "", needed: false, entries: 0 },
      });
    return json({ items: [] });
  });
  await using _screen = await render(<FirewallPage />, { path: "/firewall#inbound" });
  const row = (match: string) =>
    [...document.querySelectorAll("tr")].find((tr) =>
      new RegExp(`^${match}(?!\\d)`).test(tr.querySelector("td:nth-child(3)")?.textContent ?? ""),
    );
  const sheet = () => document.querySelector("[data-slot=sheet-content]");
  const addMine = tx("firewall.access.addMine", { ip: "198.51.100.9" });
  const addNetwork = tx("firewall.access.addNetwork", { asn: 64496, org: "Example Net" });
  const containers = tx("firewall.access.containersPass");
  const limited = tx("firewall.rule.warn.limited");
  async function enterOn(match: string) {
    await expect.poll(() => row(match)).toBeTruthy();
    row(match)!.focus();
    await userEvent.keyboard("{Enter}");
    await expect.poll(sheet).toBeTruthy();
  }

  await enterOn("22/tcp");
  await expect.poll(() => sheet()?.textContent).toContain(addMine);
  expect(sheet()?.textContent).toContain(addNetwork);
  expect(sheet()?.textContent).not.toContain(containers);
  await clickStill(page.getByRole("button", { name: addMine }));
  await expect.poll(() => sheet()?.textContent).not.toContain(addMine);
  expect(sheet()?.textContent).toContain(addNetwork);
  await clickStill(page.getByRole("button", { name: addNetwork }));
  await expect.poll(() => sheet()?.textContent).not.toContain(addNetwork);
  await page.getByRole("button", { name: tx("firewall.rule.toDraft") }).click();
  await expect.poll(sheet).toBeNull();
  await expect
    .poll(() => row("22/tcp")?.textContent)
    .toContain("192.0.2.0/24, 198.51.100.9, @asn:64496");

  await enterOn("22/tcp");
  await expect.poll(() => sheet()?.textContent).toContain(tx("firewall.access.sources"));
  expect(sheet()?.textContent).not.toContain(addMine);
  expect(sheet()?.textContent).not.toContain(addNetwork);
  await userEvent.keyboard("{Escape}");
  await expect.poll(sheet).toBeNull();

  await enterOn("443/tcp");
  await expect.poll(() => sheet()?.textContent).toContain(containers);
  await userEvent.keyboard("{Escape}");
  await expect.poll(sheet).toBeNull();

  await enterOn("7443/tcp");
  await expect.poll(() => sheet()?.textContent).toContain(tx("firewall.access.sourcesHint"));
  expect(sheet()?.textContent).not.toContain(addMine);
  expect(sheet()?.textContent).not.toContain(addNetwork);
  expect(sheet()?.textContent).not.toContain(containers);
  await userEvent.keyboard("{Escape}");
  await expect.poll(sheet).toBeNull();

  await enterOn("8080");
  expect((page.getByLabelText(tx("firewall.rule.ports")).element() as HTMLInputElement).value).toBe(
    "8080",
  );
  await userEvent.fill(page.getByLabelText(tx("firewall.rule.ports")), "22");
  await expect.poll(() => sheet()?.textContent).toContain(limited);
  await userEvent.fill(page.getByLabelText(tx("firewall.rule.ports")), "80");
  await expect.poll(() => sheet()?.textContent).not.toContain(limited);
  await userEvent.fill(page.getByLabelText(tx("firewall.rule.ports")), "");
  await expect.poll(() => sheet()?.textContent).toContain(limited);
  await page.getByRole("tab", { name: tx("firewall.actions.drop"), exact: true }).click();
  await expect.poll(() => sheet()?.textContent).not.toContain(limited);
});

it("kept allow_ips show while the panel row has no sources", async () => {
  let kept: string[] | undefined = ["192.0.2.1", "192.0.2.2", "192.0.2.3"];
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    if (path === "/firewall")
      return json({
        config: {
          enabled: true,
          policy: "accept",
          allow_ping: true,
          ssh_rate: 0,
          containers: true,
          rules: [],
        },
        essentials: [{ protocol: "tcp", port: 24817, reason: "panel", service: "panel" }],
        system: [],
        active: true,
        available: true,
        trusted_bots: { url: "", needed: false, entries: 0 },
        kept_allow_ips: kept,
      });
    return json({ items: [] });
  });
  const title = tx("firewall.keptAllow.title");
  const first = await render(<FirewallPage />, { path: "/firewall#ports" });
  await expect.poll(() => document.body.textContent).toContain(title);
  expect(document.body.textContent).toContain(tx("firewall.keptAllow.text", { count: 3 }));
  await first[Symbol.asyncDispose]();
  kept = undefined;
  await using _screen = await render(<FirewallPage />, { path: "/firewall#ports" });
  await expect.poll(() => document.body.textContent).toContain("policy accept");
  expect(document.body.textContent).not.toContain(title);
});

function trustedFirewall(start: Record<string, unknown> = {}) {
  let config: Record<string, unknown> = {
    enabled: true,
    policy: "accept",
    allow_ping: true,
    ssh_rate: 0,
    containers: true,
    rules: [],
    geo_block: ["XA"],
    ...start,
  };
  const puts: Record<string, unknown>[] = [];
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
    const path = url.pathname.replace(/^\/api\/v1/, "");
    if (path === "/firewall" && input.method === "PUT") {
      const dryRun = url.searchParams.get("dry_run") === "true";
      const body = (await input.json()) as Record<string, unknown>;
      puts.push(body);
      if ((body.asn_block as number[] | undefined)?.includes(64500)) {
        const message = "AS64500 holds no addresses: check the number";
        const errors = [{ location: "body.asn_block", message }];
        return json({ status: 422, detail: message, errors }, 422);
      }
      if (!dryRun) config = { ...config, ...body };
      return json({ changed: true, diff: "+x\n", dry_run: dryRun });
    }
    if (path === "/firewall") {
      return json({
        config,
        essentials: [
          { protocol: "tcp", port: 22, reason: "ssh", service: "ssh" },
          { protocol: "tcp", port: 80, reason: "web", service: "web" },
          { protocol: "tcp", port: 443, reason: "web", service: "web" },
        ],
        system: [],
        active: true,
        available: true,
        trusted_bots: { url: "", needed: true, entries: 12, updated_at: new Date().toISOString() },
      });
    }
    return json({ items: [] });
  });
  return puts;
}

const trustedLine = () => document.querySelector("[data-testid=access-trusted-bots]")?.textContent;

it("trusted bots: a country source in web access shows the trusted bots line", async () => {
  const puts = trustedFirewall();
  await using _screen = await render(<FirewallPage />, { path: "/firewall#inbound" });
  const { row, sheet, apply } = lockedRows();

  await expect.poll(() => row("443/tcp")).toBeTruthy();
  await userEvent.click(row("443/tcp"));
  await expect.poll(() => sheet()?.textContent).toContain(tx("firewall.access.sources"));
  expect(trustedLine()).toBeUndefined();
  await clickStill(page.getByLabelText(tx("firewall.access.sources")));
  await userEvent.keyboard("198.51.100.0/24{Enter}");
  expect(trustedLine()).toBeUndefined();
  await userEvent.keyboard("@country:XB{Enter}");
  await expect.poll(trustedLine).toContain(tx("firewall.access.trustedOn"));
  await page.getByRole("button", { name: tx("firewall.rule.toDraft") }).click();
  await expect.poll(sheet).toBeNull();
  await apply();
  expect(puts.at(-1)!.trusted_bots_off).toBe(false);
});

it("trusted bots: one switch in Lists turns the line in web access off", async () => {
  const puts = trustedFirewall({ access: [{ service: "web", sources: ["@country:XB"] }] });
  await using screen = await render(<FirewallPage />, { path: "/firewall#inbound" });
  const { row, sheet, apply } = lockedRows();
  await expect.poll(() => row("443/tcp")).toBeTruthy();

  await screen.getByRole("tab", { name: new RegExp(tx("firewall.tabs.lists")) }).click();
  const toggle = page.getByRole("switch", { name: tx("firewall.intel.trustedSwitch") });
  await expect.element(toggle).toBeChecked();
  await expect
    .poll(() => document.querySelector("[data-testid=trusted-bots-status]")?.textContent)
    .toContain("12");
  await toggle.click();
  await expect.element(toggle).not.toBeChecked();
  await apply();
  expect(puts.at(-1)!.trusted_bots_off).toBe(true);
  expect(puts.at(-1)!.geo_block).toEqual(["XA"]);
  await expect.element(toggle).not.toBeChecked();

  await screen.getByRole("tab", { name: new RegExp(tx("firewall.tabs.inbound")) }).click();
  await expect.poll(() => row("443/tcp")).toBeTruthy();
  await userEvent.click(row("443/tcp"));
  await expect.poll(trustedLine).toContain(tx("firewall.access.trustedOff"));
  await clickStill(page.getByRole("button", { name: tx("common.cancel") }));
  await expect.poll(sheet).toBeNull();
});

it("network blocking: a node that never heard of it gets the field only when it is used", async () => {
  const puts = trustedFirewall();
  await using screen = await render(<FirewallPage />, { path: "/firewall#lists" });
  const { apply, checkApply } = lockedRows();
  const toggle = page.getByRole("switch", { name: tx("firewall.intel.trustedSwitch") });
  const input = page.getByRole("combobox", { name: tx("firewall.intel.asnTitle") });
  await expect.element(input).toBeVisible();

  await toggle.click();
  await apply();
  expect(puts.at(-1)).not.toHaveProperty("asn_block");

  await clickStill(input);
  await userEvent.keyboard("AS64496{Enter}");
  await expect.element(screen.getByText("AS64496")).toBeVisible();
  await apply();
  expect(puts.at(-1)!.asn_block).toEqual([64496]);
  expect(puts.at(-1)!.geo_block).toEqual(["XA"]);

  await clickStill(input);
  await userEvent.keyboard("{Backspace}{Backspace}");
  await expect.poll(() => document.body.textContent).not.toContain("AS64496");
  await apply();
  expect(puts.at(-1)).not.toHaveProperty("asn_block");
});

it("network blocking: a refused number and a typo each show their own error", async () => {
  const puts = trustedFirewall({ asn_block: [64496] });
  await using screen = await render(<FirewallPage />, { path: "/firewall#lists" });
  const { checkApply } = lockedRows();
  const input = page.getByRole("combobox", { name: tx("firewall.intel.asnTitle") });
  await expect.element(screen.getByText("AS64496")).toBeVisible();

  await clickStill(input);
  await userEvent.keyboard("AS64500{Enter}");
  await clickStill(checkApply());
  await expect
    .element(screen.getByText("AS64500 holds no addresses: check the number"))
    .toBeVisible();

  const typo = tx("firewall.intel.asnInvalid", { value: "foo" });
  const before = puts.length;
  await clickStill(input);
  await userEvent.keyboard("foo");
  await clickStill(checkApply());
  await expect.element(screen.getByText(typo)).toBeVisible();
  expect(document.body.textContent).not.toContain("AS64500 holds no addresses");
  expect(document.querySelector("[role=dialog][data-open] code")).toBeNull();
  expect(puts).toHaveLength(before);

  await clickStill(input);
  await userEvent.keyboard("{Backspace}{Backspace}");
  await expect.poll(() => document.body.textContent).not.toContain(typo);
  await clickStill(checkApply());
  await expect
    .element(screen.getByText("AS64500 holds no addresses: check the number"))
    .toBeVisible();
  expect(puts).toHaveLength(before + 1);

  await clickStill(input);
  await userEvent.keyboard("foo{Enter}");
  await expect.element(screen.getByText(typo)).toBeVisible();
  await clickStill(page.getByRole("button", { name: tx("firewall.bar.reset") }));
  await expect.poll(() => document.body.textContent).not.toContain(typo);
  await expect.element(screen.getByText("AS64496")).toBeVisible();
});

it("network blocking: a check stopped by a typo says so away from the field", async () => {
  const puts = trustedFirewall();
  await using screen = await render(
    <>
      <FirewallPage />
      <Toaster />
    </>,
    { path: "/firewall#lists" },
  );
  const typo = tx("firewall.intel.asnInvalid", { value: "foo" });
  const input = page.getByRole("combobox", { name: tx("firewall.intel.asnTitle") });
  await clickStill(input);
  await userEvent.keyboard("AS64496{Enter}foo{Enter}");
  await expect.element(screen.getByText(typo)).toBeVisible();

  await clickStill(lockedRows().checkApply());
  await expect.poll(() => document.querySelector("[data-slot=toast]")?.textContent).toContain(typo);
  expect(puts).toEqual([]);
});
