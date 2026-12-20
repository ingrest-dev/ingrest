import * as fc from "fast-check";
import { expect, test, vi } from "vite-plus/test";
import { ruleSpec, type CondDraft, type ShieldRuleForm } from "./shield";

vi.hoisted(() => {
  vi.stubGlobal("localStorage", { getItem: () => null, setItem() {}, removeItem() {} });
});

const cond = (patch: Partial<CondDraft> = {}): CondDraft => ({
  key: 1,
  field: "path",
  op: "starts",
  header: "",
  values: ["/admin"],
  ...patch,
});

const form = (patch: Partial<ShieldRuleForm> = {}): ShieldRuleForm => ({
  name: " rule ",
  conditions: [cond()],
  action: "block",
  ban: false,
  requests: 60,
  per: "minute",
  limitKey: "ip",
  limitHeader: "",
  logOnly: false,
  scope: "all",
  sites: [],
  ...patch,
});

test("ruleSpec trims the name and copies the switches", () => {
  expect(ruleSpec(form({ logOnly: true }), true)).toMatchObject({
    name: "rule",
    disabled: true,
    log_only: true,
    action: "block",
  });
  expect(ruleSpec(form()).disabled).toBeUndefined();
});

test("ban exists only for block", () => {
  expect(ruleSpec(form({ ban: true })).ban).toBe(true);
  expect(ruleSpec(form({ ban: false })).ban).toBe(false);
  expect(ruleSpec(form({ ban: true, action: "allow" })).ban).toBeUndefined();
});

test("limit exists only for limit and takes a header only when keyed by it", () => {
  expect(ruleSpec(form()).limit).toBeUndefined();
  expect(
    ruleSpec(form({ action: "limit", requests: "10" as unknown as number, limitHeader: "X" }))
      .limit,
  ).toEqual({ requests: 10, per: "minute", key: "ip", header: undefined });
  expect(
    ruleSpec(form({ action: "limit", limitKey: "header", limitHeader: "X-Key", per: "second" }))
      .limit,
  ).toEqual({ requests: 60, per: "second", key: "header", header: "X-Key" });
});

test("sites apply only in the some scope", () => {
  expect(ruleSpec(form({ sites: ["0198a2c4-site"] })).sites).toEqual([]);
  expect(ruleSpec(form({ scope: "some", sites: ["0198a2c4-site"] })).sites).toEqual([
    "0198a2c4-site",
  ]);
});

test("conditions drop the row key and any stray header", () => {
  expect(
    ruleSpec(
      form({
        conditions: [
          cond({ header: "ignored" }),
          cond({ field: "header", op: "eq", header: " X-Key ", values: ["a"] }),
        ],
      }),
    ).conditions,
  ).toEqual([
    { field: "path", op: "starts", header: undefined, values: ["/admin"] },
    { field: "header", op: "eq", header: "X-Key", values: ["a"] },
  ]);
});

test("switching action in any order leaves only that action's fields", async () => {
  const actions = ["block", "challenge", "limit", "allow"] as const;
  await fc.assert(
    fc.property(
      fc.array(fc.constantFrom(...actions), { minLength: 1, maxLength: 6 }),
      fc.boolean(),
      (path, ban) => {
        const state = form({ ban });
        for (const action of path) {
          state.action = action;
          const spec = ruleSpec(state);
          expect(spec.limit !== undefined).toBe(action === "limit");
          expect(spec.ban !== undefined).toBe(action === "block");
        }
      },
    ),
  );
});
