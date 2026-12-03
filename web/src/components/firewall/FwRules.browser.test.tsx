import { expect, it } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { useState } from "react";
import type { ComponentProps } from "react";
import { render } from "../../../test/render";
import FwRules from "./FwRules";
import type { RuleDraft } from "./fw";

const base: Omit<RuleDraft, "key"> = {
  disabled: false,
  family: "any",
  protocol: "tcp",
  ports: "8080",
  sources: [],
  iface: "",
  action: "accept",
  comment: "app",
  removed: false,
};

function Host() {
  const [rules, setRules] = useState<RuleDraft[]>([
    { ...base, key: "a" },
    { ...base, key: "b", ports: "9000" },
  ]);
  const set = (key: string, removed: boolean) =>
    setRules((list) => list.map((r) => (r.key === key ? { ...r, removed } : r)));
  return (
    <FwRules
      rules={rules}
      settings={{} as ComponentProps<typeof FwRules>["settings"]}
      essentials={[]}
      states={Object.fromEntries(rules.map((r) => [r.key, r.removed ? "removed" : undefined]))}
      errors={{}}
      onRemove={(key) => set(key, true)}
      onRestore={(key) => set(key, false)}
    />
  );
}

function check() {
  const table = document.querySelector("table")!;
  const head = table.querySelector("thead th")!;
  for (const row of table.querySelectorAll("tbody tr")) {
    const cell = row.querySelector("td:not([colspan])");
    if (!cell) continue;
    expect(getComputedStyle(cell).paddingLeft).toBe(getComputedStyle(head).paddingLeft);
  }
  for (const b of table.querySelectorAll<HTMLElement>("tbody [data-slot=button]"))
    expect(b.getBoundingClientRect().height, b.textContent ?? "").toBe(28);
}

it("keeps header and cells aligned and row actions at 28 px through remove and restore", async () => {
  await page.viewport(1280, 800);
  await using screen = await render(<Host />);
  await expect.element(screen.getByText(/8080/)).toBeVisible();
  check();
  for (const key of ["8080", "9000"]) {
    const row = screen.getByRole("row").filter({ hasText: key });
    await row.getByRole("button", { name: "Delete" }).click();
    await expect.element(row.getByRole("button", { name: "Undo" })).toBeVisible();
    check();
  }
  await screen.getByRole("button", { name: "Undo" }).first().click();
  check();
});

it("shows the IP version of every row, read from the sources when the rule allows both", async () => {
  await page.viewport(1280, 800);
  const rules: RuleDraft[] = [
    { ...base, key: "a" },
    { ...base, key: "b", ports: "9000", sources: ["10.0.0.0/8", "192.0.2.1"] },
    { ...base, key: "c", ports: "9100", family: "ipv6" },
    { ...base, key: "d", ports: "9200", sources: ["10.0.0.0/8", "@country:DE"] },
  ];
  await using screen = await render(
    <FwRules
      rules={rules}
      settings={
        {
          enabled: true,
          access: [{ service: "public", sources: ["2001:db8::/32"] }],
        } as ComponentProps<typeof FwRules>["settings"]
      }
      essentials={[
        { protocol: "tcp", port: 22, reason: "ssh", service: "ssh" },
        { protocol: "tcp", port: 2222, reason: "panel public", service: "public" },
      ]}
      states={{}}
      errors={{}}
    />,
  );
  await expect.element(screen.getByText(/8080/)).toBeVisible();
  const marks = [...document.querySelectorAll("tbody tr")].map(
    (row) => row.querySelector("[data-slot=family]")?.textContent,
  );
  expect(marks).toEqual(["IPv4 · IPv6", "IPv4", "IPv6", "IPv4 · IPv6", "IPv4 · IPv6", "IPv6"]);
});

it("lists the rules the panel adds before the user rules and hides them when the firewall is off", async () => {
  await page.viewport(1280, 800);
  const system: ComponentProps<typeof FwRules>["system"] = [
    {
      action: "accept",
      match: "546/udp",
      family: "ipv6",
      sources: ["fe80::/10"],
      reason: "dhcpv6",
      plumbing: true,
    },
    {
      action: "accept",
      match: "15432/tcp",
      family: "any",
      sources: ["198.51.100.25", "192.168.1.237"],
      reason: "PostgreSQL secondary replication",
      containers: true,
    },
    {
      action: "drop",
      match: "15432/tcp",
      family: "any",
      reason: "PostgreSQL secondary replication",
      containers: true,
    },
  ];
  function Host() {
    const [enabled, setEnabled] = useState(true);
    const [policy, setPolicy] = useState("drop");
    return (
      <>
        <button onClick={() => setEnabled((v) => !v)}>toggle</button>
        <button onClick={() => setPolicy((v) => (v === "drop" ? "accept" : "drop"))}>policy</button>
        <FwRules
          rules={[{ ...base, key: "a" }]}
          settings={{ enabled, policy } as ComponentProps<typeof FwRules>["settings"]}
          essentials={[{ protocol: "tcp", port: 22, reason: "ssh", service: "ssh" }]}
          system={system}
          rulesetCommand="nft list table inet fw-test"
          states={{}}
          errors={{}}
        />
      </>
    );
  }
  await using screen = await render(<Host />);
  const rows = () =>
    [...document.querySelectorAll("tbody tr")].map((r) =>
      [...r.querySelectorAll("td")]
        .slice(1, 5)
        .map((c) => c.textContent?.trim())
        .join(" | "),
    );
  await expect.element(screen.getByText(/8080/)).toBeVisible();
  expect(rows()).toEqual([
    "accept | 15432/tcpIPv4 | 198.51.100.25, 192.168.1.237 | PostgreSQL secondary replicationcontainers only",
    "drop | 15432/tcpIPv4 · IPv6 | any | PostgreSQL secondary replicationcontainers only",
    "accept | 8080/tcpIPv4 · IPv6 | any | app",
    "accept | 22/tcpIPv4 · IPv6 | any | ssh",
  ]);
  expect(document.querySelectorAll("tbody tr:not(:nth-child(3)) svg.lucide-lock").length).toBe(3);
  await expect.element(screen.getByText("invalid is dropped")).toBeVisible();
  await expect.element(screen.getByText(/added by the panel/i)).toBeVisible();
  await expect.element(screen.getByText("nft list table inet fw-test")).toBeVisible();

  await screen.getByRole("button", { name: "policy" }).click();
  await expect.element(screen.getByText("invalid is dropped")).not.toBeInTheDocument();

  await screen.getByRole("button", { name: "toggle" }).click();
  await expect.poll(() => rows()).toEqual(["accept | 8080/tcpIPv4 · IPv6 | any | app"]);
  await expect.element(screen.getByText(/added by the panel/i)).not.toBeInTheDocument();
  await expect.element(screen.getByText("nft list table inet fw-test")).not.toBeInTheDocument();
});

it("counts drops on a row limited only by interfaces", async () => {
  await page.viewport(1280, 800);
  await using screen = await render(
    <FwRules
      rules={[]}
      settings={
        { enabled: true, access: [] as { service: string; sources: string[] }[] } as ComponentProps<
          typeof FwRules
        >["settings"]
      }
      essentials={[
        { protocol: "tcp", port: 22, reason: "ssh", service: "ssh" },
        { protocol: "tcp", port: 24817, reason: "panel", service: "panel", interfaces: ["wg0"] },
      ]}
      counters={{ "access:panel": 42, "access:ssh": 7 }}
      states={{}}
      errors={{}}
    />,
  );
  await expect.element(screen.getByText(/24817/)).toBeVisible();
  const rows = [...document.querySelectorAll("tbody tr")].map((r) => r.textContent);
  expect(rows.slice(1)).toEqual([
    "accept22/tcpIPv4 · IPv6anyssh—",
    "accept24817/tcpIPv4 · IPv6interface wg0panel42",
  ]);
});

it("keeps only the note on the full ruleset when every panel rule is plumbing", async () => {
  await page.viewport(1280, 800);
  await using screen = await render(
    <FwRules
      rules={[{ ...base, key: "a" }]}
      settings={{ enabled: true } as ComponentProps<typeof FwRules>["settings"]}
      essentials={[]}
      rulesetCommand="nft list table inet fw-test"
      system={[
        {
          action: "accept",
          match: "icmpv6 nd, mld",
          family: "ipv6",
          reason: "ipv6 neighbour discovery",
          plumbing: true,
        },
        {
          action: "accept",
          match: "546/udp",
          family: "ipv6",
          sources: ["fe80::/10"],
          reason: "dhcpv6",
          plumbing: true,
        },
      ]}
      states={{}}
      errors={{}}
    />,
  );
  await expect.element(screen.getByText(/8080/)).toBeVisible();
  expect(document.querySelectorAll("tbody tr")).toHaveLength(1);
  await expect.element(screen.getByText("nft list table inet fw-test")).toBeVisible();
  await expect.element(screen.getByText(/added by the panel/i)).not.toBeInTheDocument();
});
