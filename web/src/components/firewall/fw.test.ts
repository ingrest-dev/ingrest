import * as fc from "fast-check";
import { expect, test } from "vite-plus/test";
import type { IpList, NetworkItem, Rule, Trace } from "@/api/gen";
import {
  asnNumber,
  accessSources,
  withAccess,
  banTtls,
  effectiveFamily,
  IFACE_RE,
  PORTS_RE,
  validPorts,
  newKey,
  nftPreview,
  asnTag,
  denyNetworks,
  withCurrent,
  orderSteps,
  sourceSuggestions,
  tagLabel,
  stepTone,
  ruleSourceLists,
  ruleWarnings,
  sourceLabel,
  ruleErrors,
  ruleKey,
  settingsOf,
  toDraft,
  toRule,
  touchesDbPort,
  familyGroups,
  type RuleDraft,
  keptOnly,
} from "./fw";

const trimmed = fc.string({ maxLength: 12 }).map((s) => s.trim());
const opt = <T>(a: fc.Arbitrary<T>) => fc.option(a, { nil: undefined });

const rule: fc.Arbitrary<Rule> = fc.record({
  id: opt(fc.uuid()),
  disabled: opt(fc.constant(true)),
  family: fc.constantFrom("any", "ipv4", "ipv6"),
  protocol: fc.constantFrom("tcp", "udp", "any"),
  ports: opt(fc.constantFrom("22", "80,443", "8000-8100")),
  sources: fc.array(fc.constantFrom("10.0.0.0/8", "::1", "@country:XE", "@list"), {
    maxLength: 3,
  }),
  interface: opt(fc.stringMatching(/^[a-z0-9]{1,8}$/)),
  action: fc.constantFrom("accept", "drop", "reject"),
  comment: opt(trimmed.filter(Boolean)),
});

const base: Omit<RuleDraft, "key"> = {
  disabled: false,
  family: "any",
  protocol: "tcp",
  ports: "",
  sources: [],
  iface: "",
  action: "accept",
  comment: "",
  removed: false,
};

test("PORTS_RE accepts lists and ranges with spaces", () => {
  for (const ok of ["22", "80,443", "8000-8100", " 80 , 443 - 450 ", "1,2,3-4"])
    expect(PORTS_RE.test(ok)).toBe(true);
  for (const bad of ["", "abc", "80,", ",80", "80-", "-80", "123456", "80 443", "80;443"])
    expect(PORTS_RE.test(bad)).toBe(false);
});

test("validPorts checks numbers and range order", () => {
  for (const ok of ["1", "65535", "80,443", " 8000 - 8100 ", "22,8000-8100"])
    expect(validPorts(ok)).toBe(true);
  for (const bad of ["0", "65536", "99999", "80,99999", "90-80", "1-65536", "abc"])
    expect(validPorts(bad)).toBe(false);
});

test("IFACE_RE follows the kernel name limit", () => {
  expect(IFACE_RE.test("eth0")).toBe(true);
  expect(IFACE_RE.test("br-a1.20_x")).toBe(true);
  expect(IFACE_RE.test("a".repeat(16))).toBe(false);
  expect(IFACE_RE.test("eth 0")).toBe(false);
});

test("newKey is unique", () => {
  expect(newKey()).not.toBe(newKey());
});

test("toDraft fills every optional field and copies sources", () => {
  const sources = ["10.0.0.1"];
  const d = toDraft({ protocol: "tcp", action: "drop", sources });
  expect(d).toMatchObject({
    disabled: false,
    ports: "",
    iface: "",
    comment: "",
    removed: false,
  });
  expect(d.key).toMatch(/^new-/);
  d.sources.push("10.0.0.2");
  expect(sources).toHaveLength(1);
  expect(toDraft({ id: "r-id", protocol: "tcp", action: "drop" }).key).toBe("r-id");
});

test("toRule cleans input and omits empty optionals", () => {
  const r = toRule({ ...base, key: "k", ports: " 80 , 443 ", iface: " eth0 ", comment: "  x " });
  expect(r).toMatchObject({ ports: "80,443", interface: "eth0", comment: "x" });
  expect(toRule({ ...base, key: "k", ports: "  ", iface: " ", comment: " " })).toMatchObject({
    ports: undefined,
    interface: undefined,
    comment: undefined,
    disabled: undefined,
  });
});

test("a rule survives toDraft and toRule unchanged", async () => {
  await fc.assert(
    fc.property(rule, (r) => {
      const back = toRule(toDraft(r));
      expect(back).toEqual(r);
      expect(ruleKey(back)).toBe(ruleKey(r));
    }),
  );
});

test("a saved draft survives toRule and toDraft except for its new key", async () => {
  await fc.assert(
    fc.property(rule, (r) => {
      const d = toDraft(r);
      const back = toDraft(toRule(d));
      const { key: _a, ...left } = back;
      const { key: _b, ...right } = d;
      expect(left).toEqual(right);
      if (r.id) expect(back.key).toBe(d.key);
    }),
  );
});

test("ruleKey ignores the id and sees every edit", () => {
  const r: Rule = { protocol: "tcp", action: "accept", ports: "22" };
  expect(ruleKey({ ...r, id: "x" })).toBe(ruleKey(r));
  expect(ruleKey({ ...r, sources: [] })).toBe(ruleKey(r));
  for (const edit of [
    { disabled: true },
    { protocol: "udp" },
    { ports: "23" },
    { sources: ["::1"] },
    { interface: "eth0" },
    { action: "drop" },
    { comment: "x" },
  ] as Partial<Rule>[])
    expect(ruleKey({ ...r, ...edit })).not.toBe(ruleKey(r));
});

test("touchesDbPort looks inside ranges and lists", () => {
  expect(touchesDbPort("5432")).toBe(true);
  expect(touchesDbPort("22, 3306")).toBe(true);
  expect(touchesDbPort("5000 - 6000")).toBe(true);
  expect(touchesDbPort("22,80-443")).toBe(false);
  expect(touchesDbPort("5433")).toBe(false);
});

test("settingsOf copies lists so edits do not reach the query cache", () => {
  const cfg = {
    enabled: true,
    policy: "drop",
    allow_ping: true,
    containers: "strict",
    ssh_rate: 5,
    geo_block: ["XE"],
    lists: [{ name: "x", url: "u" }],
    rules: [],
  };
  const s = settingsOf(cfg as never);
  s.geo_block!.push("XA");
  expect(s.asn_block).toEqual([]);
  const asns = { ...cfg, asn_block: [64496] };
  settingsOf(asns as never).asn_block!.push(64497);
  expect(asns.asn_block).toEqual([64496]);
  s.lists![0]!.name = "y";
  expect(cfg.geo_block).toEqual(["XE"]);
  expect(cfg.lists[0]!.name).toBe("x");
  expect(s).not.toHaveProperty("rules");
});

test("asnNumber reads the forms people paste and refuses the rest", () => {
  for (const v of ["64496", "AS64496", "as64496", " @asn:64496 ", "@asn:AS64496"])
    expect(asnNumber(v)).toBe(64496);
  expect(asnNumber("AS4294967295")).toBe(4294967295);
  for (const v of ["", "AS", "0", "AS0", "4294967296", "AS12x", "192.0.2.0/24", "@country:XA"])
    expect(asnNumber(v)).toBeUndefined();
});

test("nftPreview renders the match in nft order", () => {
  expect(nftPreview({ ...base, action: "accept", ports: "22" })).toBe("tcp dport 22 accept");
  expect(nftPreview({ ...base, protocol: "udp", ports: " 53 , 67 " })).toBe(
    "udp dport { 53, 67 } accept",
  );
  expect(nftPreview({ ...base, protocol: "any", ports: "53" })).toBe(
    "meta l4proto { tcp, udp } th dport 53 accept",
  );
  expect(nftPreview({ ...base, ports: "" })).toBe("meta l4proto tcp accept");
  expect(nftPreview({ ...base, protocol: "any", action: "drop" })).toBe("drop");
  expect(nftPreview({ ...base, iface: " eth0 ", ports: "80" })).toBe(
    'iifname "eth0" tcp dport 80 accept',
  );
});

test("nftPreview splits sources by family and expands sets", () => {
  const lines = nftPreview({
    ...base,
    protocol: "any",
    action: "drop",
    sources: ["10.0.0.1", "10.0.0.2", "::1", "@bad", "@country:XE"],
  }).split("\n");
  expect(lines).toEqual([
    "ip saddr @bad4 drop",
    "ip6 saddr @bad6 drop",
    "ip saddr @country_xe4 drop",
    "ip6 saddr @country_xe6 drop",
    "ip saddr { 10.0.0.1, 10.0.0.2 } drop",
    "ip6 saddr ::1 drop",
  ]);
});

const t = (key: string) => key.replace("firewall.rule.", "");
const draft = {
  action: "accept",
  family: "any",
  ports: "",
  sources: [],
  iface: "",
  comment: "",
} as Pick<RuleDraft, "action" | "family" | "ports" | "sources" | "iface" | "comment">;

test("a plain allow rule has no errors", () => {
  expect(ruleErrors(draft, t)).toEqual({});
  expect(ruleErrors({ ...draft, ports: " 80, 443 " }, t)).toEqual({});
});

test("ruleErrors validates each field", () => {
  expect(ruleErrors({ ...draft, ports: "http" }, t)).toEqual({ ports: "portsInvalid" });
  expect(ruleErrors({ ...draft, comment: "x".repeat(129) }, t)).toEqual({
    comment: "commentLong",
  });
  expect(ruleErrors({ ...draft, comment: "x".repeat(128) }, t)).toEqual({});
  expect(ruleErrors({ ...draft, iface: "bad name" }, t)).toEqual({ interface: "ifaceInvalid" });
});

test("a block rule must match something", () => {
  const drop = { ...draft, action: "drop" as const };
  expect(ruleErrors(drop, t)).toEqual({ rule: "dropNeedsMatch" });
  expect(ruleErrors({ ...drop, ports: "  " }, t)).toEqual({ rule: "dropNeedsMatch" });
  expect(ruleErrors({ ...drop, ports: "22" }, t)).toEqual({});
  expect(ruleErrors({ ...drop, sources: ["::1"] }, t)).toEqual({});
  expect(ruleErrors({ ...drop, iface: "eth0" }, t)).toEqual({});
  expect(ruleErrors({ ...draft, action: "reject" }, t)).toEqual({ rule: "dropNeedsMatch" });
});

test("server errors land on their fields and do not hide local ones", () => {
  const server = { "": "conflict", "sources[1]": "bad cidr", ports: "server ports" };
  expect(ruleErrors(draft, t, server)).toEqual({
    rule: "conflict",
    sources: "bad cidr",
    ports: "server ports",
  });
  expect(ruleErrors({ ...draft, ports: "bad" }, t, server).ports).toBe("portsInvalid");
});

test("source lists show their name and only usable ones are offered", () => {
  const lists = [
    { id: "a", name: "office", url: "https://x/a", use: "source" as const },
    { id: "b", name: "bad", url: "https://x/b" },
    { id: "c", name: "off", url: "https://x/c", use: "source" as const, disabled: true },
    { name: "new", url: "https://x/d", use: "source" as const },
  ];
  expect(sourceLabel("@list:a", lists)).toBe("office");
  expect(sourceLabel("@list:gone", lists)).toBe("@list:gone");
  expect(sourceLabel("@asn:15169", lists)).toBe("@asn:15169");
  expect(ruleSourceLists(lists).map((l) => l.id)).toEqual(["a"]);
  expect(nftPreview({ ...base, action: "accept", ports: "22", sources: ["@asn:15169"] })).toContain(
    "ip saddr @asn_15169_4 tcp dport 22 accept",
  );
});

test("only rules render their drop and need ports and sources", () => {
  const rule = { ...base, action: "only" as const, ports: "22", sources: ["203.0.113.0/24"] };
  expect(nftPreview(rule)).toBe("ip saddr 203.0.113.0/24 tcp dport 22 accept\ntcp dport 22 drop");
  const t = (k: string) => k;
  expect(ruleErrors({ ...rule, comment: "", iface: "" }, t).rule).toBeUndefined();
  expect(ruleErrors({ ...rule, comment: "", iface: "", sources: [] }, t).rule).toBeDefined();
  expect(ruleErrors({ ...rule, comment: "", iface: "", ports: "" }, t).rule).toBeDefined();
});

test("warnings follow the rule through edits", () => {
  const essentials = [{ protocol: "tcp" as const, port: 22, reason: "ssh", service: "ssh" }];
  const ctx = { geo: ["AQ"], exceptions: [] as string[], essentials };
  const d = {
    action: "accept" as const,
    protocol: "tcp" as const,
    ports: "22",
    sources: [] as string[],
  };
  expect(ruleWarnings(d, ctx)).toEqual([]);
  const sourced = { ...d, sources: ["@country:AQ"] };
  expect(ruleWarnings(sourced, ctx)).toEqual(["country", "essential"]);
  expect(ruleWarnings({ ...sourced, action: "only" }, ctx)).toEqual(["country"]);
  const network = { ...d, ports: "8443", sources: ["@asn:64496"] };
  expect(ruleWarnings(network, ctx)).toEqual([]);
  expect(ruleWarnings(network, { ...ctx, asns: [64496] })).toEqual(["asn"]);
  expect(ruleWarnings(network, { ...ctx, asns: [64497] })).toEqual([]);
  expect(ruleWarnings({ ...network, action: "drop" }, { ...ctx, asns: [64496] })).toEqual([]);
  expect(ruleWarnings(network, { ...ctx, asns: [64496], exceptions: ["@asn:64496"] })).toEqual([]);
  expect(ruleWarnings({ ...sourced, action: "drop" }, ctx)).toEqual([]);
  expect(ruleWarnings(sourced, { ...ctx, exceptions: ["@country:AQ"] })).toEqual(["essential"]);
  expect(ruleWarnings({ ...sourced, ports: "8000-8100" }, ctx)).toEqual(["country"]);
  expect(ruleWarnings({ ...sourced, ports: "20-30,80" }, ctx)).toEqual(["country", "essential"]);
  expect(ruleWarnings({ ...sourced, protocol: "udp" }, ctx)).toEqual(["country"]);
  expect(ruleWarnings({ ...sourced, protocol: "any" }, ctx)).toEqual(["country", "essential"]);
  const limited = [
    {
      protocol: "tcp" as const,
      port: 22,
      reason: "panel",
      service: "panel",
      sources: ["203.0.113.0/24"],
    },
  ];
  expect(ruleWarnings(sourced, { ...ctx, essentials: limited })).toEqual(["country", "limited"]);
  expect(ruleWarnings(d, { ...ctx, essentials: limited })).toEqual(["limited"]);
  expect(ruleWarnings({ ...d, action: "drop" }, { ...ctx, essentials: limited })).toEqual([]);
  expect(ruleWarnings({ ...d, ports: "2200" }, { ...ctx, essentials: limited })).toEqual([]);
  expect(ruleWarnings({ ...d, protocol: "udp" }, { ...ctx, essentials: limited })).toEqual([]);
  expect(ruleWarnings({ ...d, ports: "" }, { ...ctx, essentials: limited })).toEqual(["limited"]);
  expect(
    ruleWarnings({ ...d, ports: " ", protocol: "udp" }, { ...ctx, essentials: limited }),
  ).toEqual([]);
  expect(ruleWarnings({ ...d, ports: "" }, ctx)).toEqual([]);
  const viaMesh = [
    { protocol: "tcp" as const, port: 22, reason: "panel", service: "panel", interfaces: ["wg0"] },
  ];
  expect(ruleWarnings(sourced, { ...ctx, essentials: viaMesh })).toEqual(["country", "limited"]);
  const inside = { ...d, sources: ["203.0.113.7", "203.0.113.64/26"] };
  expect(ruleWarnings(inside, { ...ctx, essentials: limited })).toEqual([]);
  expect(ruleWarnings({ ...inside, ports: "" }, { ...ctx, essentials: limited })).toEqual([]);
  expect(
    ruleWarnings(
      { ...inside, sources: [...inside.sources, "203.0.114.1"] },
      { ...ctx, essentials: limited },
    ),
  ).toEqual(["limited"]);
  expect(
    ruleWarnings({ ...d, sources: ["203.0.113.0/23"] }, { ...ctx, essentials: limited }),
  ).toEqual(["limited"]);
  expect(
    ruleWarnings({ ...d, sources: ["::ffff:203.0.113.7"] }, { ...ctx, essentials: limited }),
  ).toEqual(["limited"]);
  expect(
    ruleWarnings({ ...inside, sources: ["203.0.113.7"] }, { ...ctx, essentials: viaMesh }),
  ).toEqual(["limited"]);
  const listed = [{ ...limited[0]!, sources: ["@list:l1", "2001:db8::/32"] }];
  expect(
    ruleWarnings(
      { ...d, sources: ["@list:l1", "2001:db8:0:1::5"] },
      { ...ctx, essentials: listed },
    ),
  ).toEqual([]);
  expect(ruleWarnings({ ...d, sources: ["2001:db9::1"] }, { ...ctx, essentials: listed })).toEqual([
    "limited",
  ]);
  expect(
    ruleWarnings({ ...d, sources: ["203.0.113.7/32/1"] }, { ...ctx, essentials: limited }),
  ).toEqual(["limited"]);
  expect(ruleWarnings(sourced, { ...ctx, essentials: [...essentials, ...limited] })).toEqual([
    "country",
    "essential",
    "limited",
  ]);
});

test("the order keeps its steps and marks what a trace reached", () => {
  const trace = {
    enabled: true,
    allowed: false,
    steps: [
      { step: "fail2ban", verdict: "skip" },
      { step: "allowlist", verdict: "pass" },
      { step: "bans", verdict: "drop", field: "blocklist" },
      { step: "intel", verdict: "drop", field: "lists[2]", detail: "FireHOL level 1" },
    ],
  } as Trace;
  const rows = orderSteps({ bans: 3 }, trace);
  expect(rows.map((r) => r.step)).toEqual([
    "fail2ban",
    "allowlist",
    "bans",
    "intel",
    "ssh_rate",
    "rules",
    "essential",
    "policy",
  ]);
  expect(rows[2]).toMatchObject({
    count: 3,
    verdict: "drop",
    why: "blocklist",
    tab: "addresses",
  });
  const tabs = ["inbound", "forwarding", "outbound", "ports", "addresses", "lists", "fail2ban"];
  expect(rows.filter((r) => !tabs.includes(r.tab))).toEqual([]);
  expect(rows[3]?.why).toBe("FireHOL level 1");
  expect(rows[4]?.verdict).toBeUndefined();
  expect(rows.map((r) => stepTone(r.verdict)).filter(Boolean)).toEqual(["off", "err", "err"]);
  expect(stepTone("accept")).toBe("ok");
  expect(stepTone("limit")).toBe("warn");
  expect(stepTone("pass")).toBe("off");
  expect(stepTone("skip")).toBeUndefined();
});

test("sources suggest names and keep the tag the API takes", () => {
  const lists = [{ id: "a", name: "Office" }] as IpList[];
  const name = (code: string) => (code === "FI" ? "Finland" : code);
  const all = sourceSuggestions(
    lists,
    { special: "Special", lists: "Lists", countries: "Countries" },
    name,
    ["@allowlist"],
  );
  expect(all.slice(0, 2).map((s) => s.value)).toEqual(["@allowlist", "@list:a"]);
  const fi = all.find((s) => s.value === "@country:FI");
  expect(fi).toMatchObject({ label: "Finland", hint: "FI", group: "Countries" });
  expect(all[1]?.group).toBe("Lists");
  expect(tagLabel("@country:FI", lists, name)).toBe("Finland");
  expect(tagLabel("@list:a", lists, name)).toBe("Office");
  expect(tagLabel("10.0.0.1", lists, name)).toBe("10.0.0.1");
  expect(tagLabel("@asn:15169", lists, name)).toBe("@asn:15169");
  expect(asnTag("AS15169")).toBe("@asn:15169");
  expect(asnTag("as1")).toBe("@asn:1");
  expect(asnTag("asia")).toBe("asia");
  expect(asnTag("@asn:1")).toBe("@asn:1");
});

test("a deny lists only the networks it can match", () => {
  const net = (name: string, driver: string, runtime = "docker", subnet = "") =>
    ({ name, driver, runtime, subnets: subnet ? [{ subnet }] : [] }) as NetworkItem;
  expect(
    denyNetworks([
      net("bridge", "bridge", "docker", "172.17.0.0/16"),
      net("host", "host"),
      net("none", "null"),
      net("bridge", "bridge", "docker@rl1", "172.18.0.0/16"),
      net("multi", "bridge"),
    ]),
  ).toEqual([
    { value: "bridge", label: "bridge", hint: "172.17.0.0/16" },
    { value: "multi", label: "multi", hint: "" },
  ]);
  expect(denyNetworks()).toEqual([]);
  const bridge = [{ value: "a", label: "a" }];
  expect(withCurrent(bridge, "a")).toEqual(bridge);
  expect(withCurrent(bridge, "")).toEqual(bridge);
  expect(withCurrent(bridge, "gone").map((o) => o.value)).toEqual(["a", "gone"]);
});

test("a rule saved before families existed reads as both and keeps its key", () => {
  const old: Rule = { id: "r1", protocol: "tcp", ports: "22", action: "drop", sources: [] };
  const d = toDraft(old);
  expect(d.family).toBe("any");
  expect(ruleKey(toRule(d))).toBe(ruleKey(old));
  expect(ruleKey(toRule({ ...d, family: "ipv6" }))).not.toBe(ruleKey(old));
});

test("nftPreview keeps only the lines of the rule family", () => {
  const sources = ["10.0.0.1", "::1", "@country:XE"];
  expect(nftPreview({ ...base, family: "ipv4", ports: "22", action: "drop", sources })).toBe(
    [
      "ip saddr @country_xe4 meta nfproto ipv4 tcp dport 22 drop",
      "ip saddr 10.0.0.1 meta nfproto ipv4 tcp dport 22 drop",
    ].join("\n"),
  );
  expect(nftPreview({ ...base, family: "ipv6", ports: "22", action: "drop" })).toBe(
    "meta nfproto ipv6 tcp dport 22 drop",
  );
  expect(
    nftPreview({ ...base, family: "ipv6", ports: "22", action: "only", sources: ["::1"] }),
  ).toBe(
    "ip6 saddr ::1 meta nfproto ipv6 tcp dport 22 accept\nmeta nfproto ipv6 tcp dport 22 drop",
  );
});

test("editing the family and sources keeps errors in step with the server", () => {
  let d = { ...draft, action: "drop" as const, ports: "22" };
  const steps: [Partial<typeof d>, Record<string, string>][] = [
    [{ family: "ipv4" }, {}],
    [{ sources: ["198.51.100.0/24"] }, {}],
    [{ sources: ["198.51.100.0/24", "2001:db8::/32"] }, { sources: "familySource" }],
    [{ family: "any" }, {}],
    [{ family: "ipv6" }, { sources: "familySource" }],
    [{ sources: ["2001:db8::/32", "@country:XH"] }, {}],
    [{ family: "ipv4" }, { sources: "familySource" }],
    [{ sources: ["@country:XH"] }, {}],
  ];
  for (const [change, want] of steps) {
    d = { ...d, ...change };
    expect(ruleErrors(d, t)).toEqual(want);
  }
});

test("familyGroups joins families with the same status and splits different ones", () => {
  const same = familyGroups({
    status: "public",
    via: "policy",
    families: [
      { family: "ipv4", status: "public", via: "policy" },
      { family: "ipv6", status: "public", via: "policy" },
    ],
  });
  expect(same).toEqual([{ status: "public", via: "policy", families: ["IPv4", "IPv6"] }]);
  const split = familyGroups({
    status: "public",
    via: "policy",
    families: [
      { family: "ipv4", status: "public", via: "policy" },
      { family: "ipv6", status: "blocked", via: "r1" },
    ],
  });
  expect(split.map((g) => [g.status, g.families])).toEqual([
    ["public", ["IPv4"]],
    ["blocked", ["IPv6"]],
  ]);
  expect(familyGroups({ status: "local", via: "bind", families: [] })).toEqual([
    { status: "local", via: "bind", families: [] },
  ]);
});

test("effectiveFamily reads the family from literal sources", () => {
  expect(effectiveFamily("any", [])).toBe("any");
  expect(effectiveFamily("ipv6", ["10.0.0.0/8"])).toBe("ipv6");
  expect(effectiveFamily("any", ["10.0.0.0/8", "192.0.2.1"])).toBe("ipv4");
  expect(effectiveFamily("any", ["2001:db8::/32"])).toBe("ipv6");
  expect(effectiveFamily("any", ["10.0.0.0/8", "2001:db8::/32"])).toBe("any");
  expect(effectiveFamily("any", ["10.0.0.0/8", "@country:XH"])).toBe("any");
});

test("settingsOf reads a missing drop_log as off, so an older node shows no change", () => {
  const cfg = {
    enabled: true,
    policy: "drop",
    allow_ping: true,
    containers: true,
    ssh_rate: 0,
    rules: [],
  };
  const s = settingsOf(cfg as never);
  expect(s.drop_log).toBe(false);
  expect(JSON.stringify(settingsOf({ ...s, rules: [] } as never))).toBe(JSON.stringify(s));
  expect(settingsOf({ ...cfg, drop_log: true } as never).drop_log).toBe(true);
});

test("banTtls keeps the stock list and puts an unknown value first", () => {
  const t = ((k: string) => k) as Parameters<typeof banTtls>[0];
  const stock = banTtls(t, 86400, "custom").map((o) => o.value);
  expect(stock).toEqual([3600, 86400, 604800, 2592000]);
  expect(banTtls(t, 1200, "20 min")[0]).toEqual({ value: 1200, label: "20 min" });
  const lead = banTtls(t, 600, "custom", [{ value: 600, label: "10 min" }]);
  expect(lead.map((o) => o.value)).toEqual([600, 3600, 86400, 604800, 2592000]);
});

test("access edits keep the order of the other services and drop an empty one", () => {
  let access = withAccess([], "ssh", ["@asn:64496"]);
  access = withAccess(access, "web", ["198.51.100.0/24"]);
  access = withAccess(access, "ssh", ["192.0.2.7"]);
  expect(access).toEqual([
    { service: "ssh", sources: ["192.0.2.7"] },
    { service: "web", sources: ["198.51.100.0/24"] },
  ]);
  expect(accessSources({ access }, "web")).toEqual(["198.51.100.0/24"]);
  access = withAccess(access, "ssh", []);
  expect(access).toEqual([{ service: "web", sources: ["198.51.100.0/24"] }]);
  expect(accessSources({ access }, "ssh")).toEqual([]);
});

test("an only rule may not cover a system port", () => {
  const t = (k: string) => k.split(".").pop()!;
  const ess = [{ protocol: "tcp" as const, port: 22, reason: "ssh", service: "ssh" }];
  const only = {
    action: "only" as const,
    family: "any" as const,
    protocol: "tcp" as const,
    ports: "20-30",
    sources: ["192.0.2.1"],
    iface: "",
    comment: "",
  };
  expect(ruleErrors(only, t, {}, ess)).toEqual({ ports: "onlyEssential" });
  expect(ruleErrors({ ...only, protocol: "udp" }, t, {}, ess)).toEqual({});
  expect(ruleErrors({ ...only, ports: "2200" }, t, {}, ess)).toEqual({});
  expect(ruleErrors({ ...only, action: "accept" }, t, {}, ess)).toEqual({});
});

test("a stored only rule keeps its essential port until its match changes", () => {
  const stored = {
    id: "r1",
    action: "only" as const,
    family: "any" as const,
    protocol: "tcp" as const,
    ports: "20-30",
    sources: ["192.0.2.1"],
    iface: "",
    comment: "",
  } as RuleDraft;
  const form = { ...stored, enabled: true };
  expect(keptOnly(stored, form)).toBe(true);
  expect(keptOnly({ ...stored, sources: [] }, form)).toBe(true);
  expect(keptOnly(stored, { ...form, ports: "20-40" })).toBe(false);
  expect(keptOnly(stored, { ...form, protocol: "any" })).toBe(false);
  expect(keptOnly(stored, { ...form, enabled: false })).toBe(false);
  expect(keptOnly({ ...stored, disabled: true }, form)).toBe(false);
  expect(keptOnly({ ...stored, action: "accept" }, form)).toBe(false);
  expect(keptOnly(null, form)).toBe(false);
  const two = { ...stored, ports: "22,80" };
  expect(keptOnly(two, { ...form, ports: "80, 22" })).toBe(true);
  expect(keptOnly(two, { ...form, ports: "22,80", iface: " " })).toBe(true);
  expect(keptOnly(two, { ...form, ports: "22,81" })).toBe(false);
});
