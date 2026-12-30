import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { userEvent } from "vite-plus/test/browser";
import { useEffect, useState } from "react";
import type { FirewallTrustedBots, IpList } from "@/api/gen";
import FwIntel from "@/components/firewall/FwIntel";
import type { ListRefs } from "@/components/firewall/fw";
import { render } from "../../../test/render";

beforeEach(() => {
  vi.stubGlobal(
    "fetch",
    async () =>
      new Response(JSON.stringify({ items: [] }), {
        headers: { "Content-Type": "application/json" },
      }),
  );
});
afterEach(() => vi.unstubAllGlobals());

const URL_TRUSTED =
  "https://github.com/ingrest-dev/trusted-bots/releases/download/bots/trusted-bots.txt";
const state = {
  geo: [] as string[],
  asns: [] as number[],
  lists: [] as IpList[],
  exceptions: [] as string[],
  trustedOff: false,
};
let setTrusted: (v: FirewallTrustedBots) => void = () => {};
let setExceptionsOut: (v: string[]) => void = () => {};
let setRefs: (v: ListRefs) => void = () => {};

function Form() {
  const [geo, setGeo] = useState<string[]>([]);
  const [asns, setAsns] = useState<number[]>([]);
  const [badAsns, setBadAsns] = useState<string[]>([]);
  const [lists, setLists] = useState<IpList[]>([]);
  const [exceptions, setExceptions] = useState<string[]>([]);
  const [trustedOff, setTrustedOff] = useState(false);
  const [trusted, setTrustedState] = useState<FirewallTrustedBots>({
    url: URL_TRUSTED,
    needed: false,
    entries: 0,
  });
  const [refs, setRefsState] = useState<ListRefs>({});
  useEffect(() => {
    setTrusted = setTrustedState;
    setExceptionsOut = setExceptions;
    setRefs = setRefsState;
  }, []);
  useEffect(() => {
    Object.assign(state, { geo, asns, lists, exceptions, trustedOff });
  });
  return (
    <FwIntel
      geo={geo}
      onGeoChange={setGeo}
      asns={asns}
      badAsns={badAsns}
      onAsnsChange={(v, bad) => {
        setAsns(v);
        setBadAsns(bad);
      }}
      counters={{ asn: 1200 }}
      lists={lists}
      onListsChange={(v) => setLists(v.map((l) => ({ ...l, id: l.id ?? `id-${l.name}` })))}
      exceptions={exceptions}
      onExceptionsChange={setExceptions}
      trustedOff={trustedOff}
      onTrustedOffChange={setTrustedOff}
      trusted={trusted}
      refs={refs}
    />
  );
}

const status = () => document.querySelector("[data-testid=trusted-bots-status]")?.textContent;

describe("FwIntel network blocking", () => {
  it("takes AS numbers, names a wrong one and drops tags again", async () => {
    await using screen = await render(<Form />);
    const input = screen.getByRole("combobox", { name: "Network blocking (ASN)" });
    const section = () => input.element().closest("[data-slot=card]")?.textContent ?? "";
    await expect.element(input).toBeVisible();
    expect(document.querySelector("[data-testid=acme-window-note]")).toBeNull();

    await input.click();
    await userEvent.keyboard("as64497{Enter}64496{Enter}AS64496{Enter}");
    await expect.poll(() => state.asns).toEqual([64496, 64497]);
    expect(section()).toContain("AS64496");
    expect(section()).toContain("2 networks blocked · 1.2K dropped in 24 h");
    expect(document.querySelector("[data-testid=acme-window-note]")).not.toBeNull();

    await expect.element(input).toHaveValue("AS64496");
    await input.fill("");
    await userEvent.keyboard("192.0.2.1{Enter}foo{Enter}");
    await expect.poll(section).toContain("192.0.2.1 is not an AS number");
    expect(section()).toContain("foo is not an AS number");
    expect(state.asns).toEqual([64496, 64497]);

    await userEvent.keyboard("64498{Enter}");
    await expect.poll(() => state.asns).toEqual([64496, 64497, 64498]);
    expect(section()).toContain("foo is not an AS number");

    await userEvent.click(screen.getByRole("button", { name: "foo", exact: true }));
    await expect.poll(section).not.toContain("foo is not an AS number");
    expect(section()).toContain("192.0.2.1 is not an AS number");
    await userEvent.click(screen.getByRole("button", { name: "192.0.2.1", exact: true }));
    await expect.poll(section).not.toContain("is not an AS number");
    expect(state.asns).toEqual([64496, 64497, 64498]);

    await userEvent.keyboard("{Backspace}{Backspace}{Backspace}{Backspace}{Backspace}{Backspace}");
    await expect.poll(() => state.asns).toEqual([]);
    expect(document.querySelector("[data-testid=acme-window-note]")).toBeNull();
    expect(state.geo).toEqual([]);
    expect(state.exceptions).toEqual([]);
  });
});

describe("FwIntel trusted bots", () => {
  it("is one switch that never touches lists or exceptions", async () => {
    await using screen = await render(<Form />);
    const toggle = () => screen.getByRole("switch", { name: "Trusted bots" });
    const untouched = () => {
      expect(state.lists).toEqual([]);
      expect(state.exceptions).toEqual([]);
    };

    await expect.element(toggle()).toBeChecked();
    expect(status()).toContain("Not in use");
    untouched();

    await userEvent.click(screen.getByRole("button", { name: "Country", exact: true }));
    await userEvent.click(screen.getByRole("option").first());
    await userEvent.keyboard("{Escape}");
    await expect.poll(() => state.geo).toHaveLength(1);
    untouched();
    expect(document.querySelector("[data-testid=trusted-bots-preset]")).toBeNull();

    setTrusted({ url: URL_TRUSTED, needed: true, entries: 0 });
    await expect.poll(status).toContain("downloads after the change is applied");

    setTrusted({
      url: URL_TRUSTED,
      needed: true,
      entries: 4115,
      updated_at: new Date().toISOString(),
    });
    await expect.poll(status).toContain("4,115 ranges");

    await userEvent.click(toggle());
    await expect.poll(() => state.trustedOff).toBe(true);
    await expect.element(toggle()).not.toBeChecked();
    expect(status()).toBeUndefined();
    untouched();

    await userEvent.click(toggle());
    await expect.poll(() => state.trustedOff).toBe(false);
    await expect.poll(status).toContain("4,115 ranges");

    setTrusted({ url: URL_TRUSTED, needed: true, entries: 4115, error: "404" });
    await expect.poll(status).toContain("last loaded copy stays in use");
    setTrusted({ url: URL_TRUSTED, needed: true, entries: 0, error: "404" });
    await expect.poll(status).toContain("are not let through");
    setTrusted({ url: URL_TRUSTED, needed: false, entries: 0, error: "404" });
    await expect.poll(status).toContain("Not in use");

    await userEvent.click(screen.getByRole("button", { name: /: Delete$/ }));
    await expect.poll(() => state.geo).toEqual([]);
    untouched();
    await expect.element(toggle()).toBeChecked();
  });
});

const rowsOf = (kind: "block-list" | "source-list") =>
  [...document.querySelectorAll(`[data-testid=${kind}]`)].map(
    (r) => r.querySelector(".font-medium")?.textContent,
  );

describe("FwIntel lists", () => {
  it("keeps block lists and rule sources in their own sections", async () => {
    await using screen = await render(<Form />);
    const invariants = () => {
      expect(rowsOf("block-list")).toEqual(
        state.lists.filter((l) => l.use !== "source").map((l) => l.name),
      );
      expect(rowsOf("source-list")).toEqual(
        state.lists.filter((l) => l.use === "source").map((l) => l.name),
      );
      expect(state.lists.some((l) => l.url === URL_TRUSTED)).toBe(false);
      expect(state.trustedOff).toBe(false);
    };
    const sourceForm = screen.getByTestId("source-list-form");
    const blockForm = screen.getByTestId("block-list-form");
    async function add(form: typeof sourceForm, name: string, url: string) {
      await userEvent.fill(form.getByRole("textbox", { name: "Name" }), name);
      await userEvent.fill(form.getByRole("textbox", { name: "URL" }), url);
      await userEvent.click(form.getByRole("button"));
    }
    const usage = () => document.querySelector("[data-testid=source-usage]")?.textContent;
    invariants();

    await userEvent.click(screen.getByRole("button", { name: "Spamhaus DROP", exact: true }));
    await expect.poll(() => state.lists).toHaveLength(1);
    expect(state.lists[0]?.use).toBeUndefined();
    invariants();

    await add(sourceForm, "office", "https://office.example/ranges.txt");
    await expect.poll(() => state.lists).toHaveLength(2);
    expect(state.lists[1]?.use).toBe("source");
    invariants();
    expect(usage()).toBe("Not used");

    for (const form of [sourceForm, blockForm]) {
      await add(form, "bots", URL_TRUSTED);
      await expect.element(form.getByText(/This is a built-in list/)).toBeVisible();
      expect(state.lists).toHaveLength(2);
      invariants();
    }

    setExceptionsOut(["@list:id-office", "203.0.113.7"]);
    await expect.poll(usage).toBe("Exceptions");
    setRefs({
      access: [{ service: "web", sources: ["@list:id-office", "@country:XA"] }],
      rules: [{ sources: [] }, { sources: ["@list:id-office"] }],
    });
    await expect.poll(usage).toBe("Web access, rule 2, exceptions");
    const menu = () => screen.getByRole("button", { name: "office: Actions" });
    await userEvent.click(menu());
    await expect
      .element(screen.getByRole("menuitem", { name: "Move to block lists" }))
      .toHaveAttribute("aria-disabled", "true");
    await userEvent.keyboard("{Escape}");
    invariants();

    setRefs({});
    await expect.poll(usage).toBe("Exceptions");
    await userEvent.click(menu());
    await userEvent.click(screen.getByRole("menuitem", { name: "Move to block lists" }));
    await expect.poll(() => state.lists[1]?.use).toBe("block");
    expect(state.exceptions).toEqual(["203.0.113.7"]);
    invariants();

    await userEvent.click(menu());
    await userEvent.click(screen.getByRole("menuitem", { name: "Move to rule sources" }));
    await expect.poll(() => state.lists[1]?.use).toBe("source");
    invariants();

    await userEvent.click(menu());
    await userEvent.click(screen.getByRole("menuitem", { name: "Delete" }));
    await expect.poll(() => state.lists).toHaveLength(1);
    expect(state.exceptions).toEqual(["203.0.113.7"]);
    invariants();
  });

  it("offers the IPv6 Tor list next to the IPv4 one", async () => {
    await using screen = await render(<Form />);
    const v4 = "Tor exit nodes IPv4";
    const v6 = "Tor exit nodes IPv4+IPv6";
    const chip = (name: string) =>
      [...document.querySelectorAll("button")].some((b) => b.textContent === name);
    const invariants = () => {
      expect(rowsOf("block-list")).toEqual(state.lists.map((l) => l.name));
      for (const name of [v4, v6]) {
        expect(chip(name)).toBe(!state.lists.some((l) => l.name === name));
      }
      expect(new Set(state.lists.map((l) => l.url)).size).toBe(state.lists.length);
    };
    invariants();

    await userEvent.click(screen.getByRole("button", { name: v4, exact: true }));
    await expect.poll(() => state.lists).toHaveLength(1);
    expect(state.lists[0]?.url).toContain("firehol/blocklist-ipsets/master/tor_exits.ipset");
    invariants();

    await userEvent.click(screen.getByRole("button", { name: v6, exact: true }));
    await expect.poll(() => state.lists).toHaveLength(2);
    expect(state.lists[1]?.url).toBe(
      "https://raw.githubusercontent.com/SecOps-Institute/Tor-IP-Addresses/master/tor-exit-nodes.lst",
    );
    expect(state.lists[1]?.use).toBeUndefined();
    invariants();

    await userEvent.click(screen.getByRole("button", { name: `${v4}: Actions` }));
    await userEvent.click(screen.getByRole("menuitem", { name: "Delete" }));
    await expect.poll(() => state.lists.map((l) => l.name)).toEqual([v6]);
    await expect.element(screen.getByRole("button", { name: v4, exact: true })).toBeVisible();
    invariants();
  });

  it("adds each preset once, hides it while added and explains it on hover", async () => {
    await using screen = await render(<Form />);
    const presets = [
      ["FireHOL level 2", "firehol_level2.netset", "last 48 hours"],
      ["FireHOL level 3", "firehol_level3.netset", "last 30 days"],
      ["FireHOL level 1", "firehol_level1.netset", "any public server"],
    ] as const;
    const chip = (name: string) =>
      [...document.querySelectorAll("button")].some((b) => b.textContent === name);
    const invariants = () => {
      expect(rowsOf("block-list")).toEqual(state.lists.map((l) => l.name));
      for (const [name] of presets) {
        expect(chip(name)).toBe(!state.lists.some((l) => l.name === name));
      }
      expect(new Set(state.lists.map((l) => l.url)).size).toBe(state.lists.length);
      expect(state.lists.every((l) => l.use === undefined)).toBe(true);
    };
    invariants();

    for (const [i, [name, file, note]] of presets.entries()) {
      await userEvent.hover(screen.getByRole("button", { name, exact: true }));
      await expect
        .poll(() => document.querySelector("[data-slot=tooltip-content]")?.textContent ?? "")
        .toContain(note);
      await userEvent.click(screen.getByRole("button", { name, exact: true }));
      await expect.poll(() => state.lists).toHaveLength(i + 1);
      expect(state.lists[i]?.url).toBe(
        `https://raw.githubusercontent.com/firehol/blocklist-ipsets/master/${file}`,
      );
      invariants();
    }

    await userEvent.click(screen.getByRole("button", { name: "FireHOL level 2: Actions" }));
    await userEvent.click(screen.getByRole("menuitem", { name: "Delete" }));
    await expect
      .poll(() => state.lists.map((l) => l.name))
      .toEqual(["FireHOL level 3", "FireHOL level 1"]);
    await expect
      .element(screen.getByRole("button", { name: "FireHOL level 2", exact: true }))
      .toBeVisible();
    invariants();
  });
});
