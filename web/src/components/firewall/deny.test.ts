import { describe, expect, it } from "vite-plus/test";
import {
  DENY_PRESETS,
  denyActions,
  denyErrors,
  denyKey,
  denyPreset,
  denyPresetAllowed,
  toDeny,
  toDenyDraft,
  type DenyDraft,
} from "./fw";

const t = (key: string) => key;
const rule = {
  id: "a",
  target: { kind: "container" as const, name: "web" },
  destinations: ["10.0.0.0/8"],
  protocol: "tcp" as const,
  ports: "25",
  action: "drop" as const,
};

describe("outbound deny drafts", () => {
  it("survives an edit round trip without looking changed", () => {
    expect(denyKey(toDeny(toDenyDraft(rule)))).toBe(denyKey(rule));
  });

  it("notices each changed field", () => {
    const base = toDenyDraft(rule);
    const key = denyKey(toDeny(base));
    const changes: Partial<DenyDraft>[] = [
      { kind: "all" },
      { name: "api" },
      { destinations: [] },
      { protocol: "udp" },
      { ports: "26" },
      { action: "reject" },
      { comment: "x" },
      { disabled: true },
    ];
    for (const c of changes) expect(denyKey(toDeny({ ...base, ...c }))).not.toBe(key);
  });

  it("drops the name for targets that have none", () => {
    expect(toDeny({ ...toDenyDraft(rule), kind: "host" }).target.name).toBeUndefined();
  });

  it("refuses a rule that would cut everything", () => {
    const form = { kind: "all" as const, name: "", destinations: [], ports: "", comment: "" };
    expect(denyErrors(form, t).deny).toBeTruthy();
    expect(denyErrors({ ...form, kind: "host" }, t).deny).toBeTruthy();
    expect(denyErrors({ ...form, ports: "25" }, t).deny).toBeUndefined();
    expect(denyErrors({ ...form, kind: "container" }, t).deny).toBeUndefined();
  });

  it("offers presets that make sense for the target", () => {
    expect(denyPresetAllowed("private", "host")).toBe(false);
    expect(denyPresetAllowed("cutoff", "all")).toBe(false);
    expect(denyPresetAllowed("cutoff", "host")).toBe(false);
    expect(denyPresetAllowed("metadata", "host")).toBe(true);
    for (const p of DENY_PRESETS) expect(denyPreset(p)).toBeTruthy();
  });

  it("maps server errors to fields", () => {
    const form = {
      kind: "container" as const,
      name: "x",
      destinations: [],
      ports: "",
      comment: "",
    };
    expect(denyErrors(form, t, { "target.name": "no" }).name).toBe("no");
    expect(denyErrors(form, t, { "destinations[0]": "no" }).destinations).toBe("no");
    expect(denyErrors(form, t, { "": "no" }).deny).toBe("no");
  });
});

describe("outbound only", () => {
  const form = { kind: "container", name: "web", ports: "", comment: "" } as const;

  it("is offered only for a named target", () => {
    expect(denyActions("container")).toContain("only");
    expect(denyActions("network")).toContain("only");
    expect(denyActions("user")).toContain("only");
    expect(denyActions("all")).not.toContain("only");
    expect(denyActions("host")).not.toContain("only");
  });

  it("needs a destination, a plain deny does not", () => {
    expect(denyErrors({ ...form, destinations: [], action: "only" }, t).deny).toBe(
      "firewall.deny.onlyNeeds",
    );
    expect(denyErrors({ ...form, destinations: ["1.1.1.1"], action: "only" }, t)).toEqual({});
    expect(denyErrors({ ...form, destinations: [], action: "drop" }, t)).toEqual({});
  });
});
