import { describe, expect, it } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import { useState } from "react";
import type { HostInterface } from "@/api/gen";
import ListenPicker from "@/components/ListenPicker";
import { fitsFamily, type IpFamily } from "@/lib/family";
import { render } from "../../test/render";

const host: HostInterface[] = [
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
    name: "tailscale0",
    kind: "tailscale",
    up: true,
    addresses: [
      { address: "100.64.0.2", family: "ipv4" },
      { address: "fd7a:115c:a1e0::2", family: "ipv6" },
    ],
  },
  { name: "wg0", kind: "wireguard", up: false, addresses: [] },
];

let seen: string[][] = [];
let family: IpFamily = "any";

function Harness({
  mode,
  initial = [],
  custom,
}: {
  mode: "interface" | "address";
  initial?: string[];
  custom?: boolean;
}) {
  const [value, setValue] = useState(initial);
  const [fam, setFam] = useState<IpFamily>("any");
  return (
    <ListenPicker
      mode={mode}
      interfaces={host}
      value={value}
      onValueChange={(v) => {
        seen.push(v);
        setValue(v);
      }}
      family={fam}
      onFamilyChange={(f) => {
        family = f;
        setFam(f);
      }}
      custom={custom}
    />
  );
}

function rows(root: HTMLElement) {
  return [...root.querySelectorAll<HTMLElement>("[data-slot=listen-list] label")].map((l) => [
    l.textContent,
    l.querySelector("[data-slot=checkbox]")?.getAttribute("aria-checked"),
  ]);
}

function collapsed(root: HTMLElement) {
  return root.querySelector("[data-slot=listen-all]") !== null;
}

async function invariants(root: HTMLElement, label: string, value: string[]) {
  await expect.poll(() => rows(root)[0]?.[1]).toBe(String(value.length === 0));
  for (const v of value)
    expect(!v.match(/[.:]/) || fitsFamily(v, family), `${label}: ${v}`).toBe(true);
  const checked = rows(root)
    .slice(1)
    .filter(([, c]) => c === "true").length;
  expect(checked, `${label}: checked rows`).toBe(value.length);
}

describe("ListenPicker", () => {
  it("address mode: a wildcard from the server is every address, not a missing one", async () => {
    seen = [];
    family = "any";
    await using screen = await render(<Harness mode="address" initial={["0.0.0.0", "::"]} />);
    const root = screen.container;
    await expect
      .poll(() => rows(root).map(([t]) => t))
      .toEqual([
        "All addresses",
        "0.0.0.0every IPv4 address",
        "::every IPv6 address",
        "192.0.2.10",
        "2001:db8::10",
        "100.64.0.2",
        "fd7a:115c:a1e0::2",
      ]);
    expect(root.textContent).not.toContain("Not on this server");
    await invariants(root, "wildcards", ["0.0.0.0", "::"]);
    await userEvent.click(page.getByText("192.0.2.10"));
    await invariants(root, "pick one", ["0.0.0.0", "::", "192.0.2.10"]);
    await userEvent.click(page.getByRole("tab", { name: "IPv4", exact: true }));
    await invariants(root, "IPv4 only", ["0.0.0.0", "192.0.2.10"]);
    expect(seen.at(-1)).toEqual(["0.0.0.0", "192.0.2.10"]);
  });

  it("address mode: family switch drops foreign addresses, gone ones stay", async () => {
    seen = [];
    family = "any";
    await using screen = await render(<Harness mode="address" initial={["198.51.100.3"]} />);
    const root = screen.container;
    expect(collapsed(root)).toBe(false);
    await expect
      .poll(() => rows(root).map(([t]) => t))
      .toEqual([
        "All addresses",
        "192.0.2.10",
        "2001:db8::10",
        "100.64.0.2",
        "fd7a:115c:a1e0::2",
        "198.51.100.3",
      ]);
    expect(root.textContent).toContain("Not on this server");
    expect(root.textContent).not.toContain("wg0");

    const steps: [string, () => Promise<unknown>, string[]][] = [
      [
        "pick eth0 v6",
        () => userEvent.click(page.getByText("2001:db8::10")),
        ["2001:db8::10", "198.51.100.3"],
      ],
      [
        "pick eth0 v4",
        () => userEvent.click(page.getByText("192.0.2.10")),
        ["192.0.2.10", "2001:db8::10", "198.51.100.3"],
      ],
      [
        "IPv4 only",
        () => userEvent.click(page.getByRole("tab", { name: "IPv4", exact: true })),
        ["192.0.2.10", "198.51.100.3"],
      ],
      ["drop the gone one", () => userEvent.click(page.getByText("198.51.100.3")), ["192.0.2.10"]],
      [
        "IPv6 only",
        () => userEvent.click(page.getByRole("tab", { name: "IPv6", exact: true })),
        [],
      ],
      [
        "pick tailnet v6",
        () => userEvent.click(page.getByText("fd7a:115c:a1e0::2")),
        ["fd7a:115c:a1e0::2"],
      ],
      [
        "both again",
        () => userEvent.click(page.getByRole("tab", { name: "IPv4 + IPv6" })),
        ["fd7a:115c:a1e0::2"],
      ],
      [
        "pick eth0 v4 after",
        () => userEvent.click(page.getByText("192.0.2.10")),
        ["192.0.2.10", "fd7a:115c:a1e0::2"],
      ],
      ["all", () => userEvent.click(page.getByText("All addresses")), []],
    ];
    for (const [label, act, want] of steps) {
      await act();
      await expect.poll(() => seen.at(-1)).toEqual(want);
      expect(collapsed(root), `${label}: stays open`).toBe(false);
      await invariants(root, label, want);
      const shown = rows(root)
        .slice(1)
        .map(([t]) => t!);
      for (const a of shown) expect(fitsFamily(a, family), `${label}: shows ${a}`).toBe(true);
    }
  });

  it("interface mode: collapsed while all, list order, gone names", async () => {
    seen = [];
    family = "any";
    await using screen = await render(<Harness mode="interface" />);
    const root = screen.container;
    expect(collapsed(root)).toBe(true);
    await expect.element(page.getByText("All interfaces")).toBeVisible();
    await userEvent.click(page.getByRole("button", { name: "Change" }));
    await expect
      .poll(() => rows(root).map(([t]) => t))
      .toEqual([
        "All interfaces",
        "eth0192.0.2.10, 2001:db8::10",
        "tailscale0Tailscale100.64.0.2, fd7a:115c:a1e0::2",
        "wg0WireGuarddownno addresses",
      ]);
    const box = (name: string) =>
      page.getByRole("checkbox").nth(["all", "eth0", "tailscale0", "wg0"].indexOf(name));
    const steps: [string, () => Promise<unknown>, string[]][] = [
      ["wg0 first", () => userEvent.click(box("wg0")), ["wg0"]],
      ["eth0 sorts before", () => userEvent.click(box("eth0")), ["eth0", "wg0"]],
      [
        "IPv6 keeps names",
        () => userEvent.click(page.getByRole("tab", { name: "IPv6", exact: true })),
        ["eth0", "wg0"],
      ],
      ["wg0 off", () => userEvent.click(box("wg0")), ["eth0"]],
      ["all", () => userEvent.click(box("all")), []],
    ];
    for (const [label, act, want] of steps) {
      await act();
      await expect.poll(() => seen.at(-1)).toEqual(want);
      expect(collapsed(root), `${label}: stays open`).toBe(false);
      await invariants(root, label, want);
    }
    expect(rows(root)[1]?.[0]).toBe("eth02001:db8::10");
  });

  it("interface mode: a chosen name that is gone can be removed", async () => {
    seen = [];
    family = "any";
    await using screen = await render(<Harness mode="interface" initial={["old0", "eth0"]} />);
    const root = screen.container;
    await expect.poll(() => rows(root).at(-1)).toEqual(["old0not on this server", "true"]);
    await userEvent.click(page.getByText("old0"));
    await expect.poll(() => seen.at(-1)).toEqual(["eth0"]);
    await expect.poll(() => root.textContent).not.toContain("old0");
  });

  it("custom addresses: added once, on blur, pasted lists split, shown as not on this server", async () => {
    seen = [];
    family = "any";
    await using screen = await render(<Harness mode="address" custom />);
    const root = screen.container;
    await userEvent.click(page.getByRole("button", { name: "Change" }));
    const input = page.getByRole("textbox", { name: "Add address" });
    await userEvent.fill(input, " 203.0.113.9 ");
    await userEvent.keyboard("{Enter}");
    await expect.poll(() => seen.at(-1)).toEqual(["203.0.113.9"]);
    expect(input.element()).toHaveProperty("value", "");
    await userEvent.fill(input, "203.0.113.9");
    await userEvent.click(page.getByRole("button", { name: "Add", exact: true }));
    expect(seen.at(-1)).toEqual(["203.0.113.9"]);
    expect(rows(root).at(-1)).toEqual(["203.0.113.9", "true"]);
    await userEvent.click(page.getByText("192.0.2.10"));
    await expect.poll(() => seen.at(-1)).toEqual(["192.0.2.10", "203.0.113.9"]);
    await userEvent.fill(input, "198.51.100.4");
    await userEvent.keyboard("{Tab}");
    await expect.poll(() => seen.at(-1)).toEqual(["192.0.2.10", "203.0.113.9", "198.51.100.4"]);
    expect(input.element()).toHaveProperty("value", "");
    const data = new DataTransfer();
    data.setData("text", "2001:db8::4, 203.0.113.9\n198.51.100.5");
    input
      .element()
      .dispatchEvent(
        new ClipboardEvent("paste", { clipboardData: data, bubbles: true, cancelable: true }),
      );
    await expect
      .poll(() => seen.at(-1))
      .toEqual(["192.0.2.10", "203.0.113.9", "198.51.100.4", "2001:db8::4", "198.51.100.5"]);
    expect(input.element()).toHaveProperty("value", "");
    expect(new Set(seen.at(-1)).size, "no duplicates").toBe(seen.at(-1)!.length);
  });
});
