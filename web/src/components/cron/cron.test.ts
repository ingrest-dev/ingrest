import * as fc from "fast-check";
import { beforeEach, expect, test, vi } from "vite-plus/test";
import type { CronJob } from "@/api/gen";
import { i18n } from "@/i18n";
import {
  cleanOutput,
  commandLine,
  cronSpec,
  describeSchedule,
  everyText,
  expand,
  formatRun,
  formatSeconds,
  nextRuns,
  targetLabel,
  upcoming,
  type CronForm,
} from "./cron";
import { setServerZone, wallClock } from "@/composables/datetime";

vi.hoisted(() => {
  vi.stubGlobal("localStorage", { getItem: () => null, setItem() {}, removeItem() {} });
});

beforeEach(() => {
  void i18n.changeLanguage("en");
  setServerZone("");
});

const form = (patch: Partial<CronForm> = {}): CronForm => ({
  name: "n",
  kind: "shell",
  command: "ls -la",
  user: "",
  dir: "",
  container: "",
  runtime: "",
  method: "GET",
  url: "",
  headers: "",
  body: "",
  expect: "",
  expr: " 0 3 * * * ",
  timeout: 600,
  overlap: "skip",
  notify: true,
  backupSet: "",
  tasks: [],
  required: true,
  lead: 15,
  prompt: "",
  period: "24h",
  sources: [],
  channels: [],
  ...patch,
});
const base = { schedule: "0 3 * * *", timeout: 600, overlap: "skip", notify: true };

const job = (spec: Partial<CronJob["spec"]>) => ({ spec }) as CronJob;

test("expand normalizes spaces and descriptors", () => {
  expect(expand("  0   3 * *\t* ")).toBe("0 3 * * *");
  expect(expand("@Daily")).toBe("0 0 * * *");
  expect(expand(" @hourly ")).toBe("0 * * * *");
  expect(expand("@every 5m")).toBe("@every 5m");
});

test("expand is stable on its own output", async () => {
  const descriptor = fc.constantFrom("@yearly", "@annually", "@monthly", "@weekly", "@midnight");
  const noise = fc.stringMatching(/^[ \t]{0,3}$/);
  const parts = fc.array(fc.constantFrom("*", "0", "1-5", "*/2", "1,2"), {
    minLength: 5,
    maxLength: 5,
  });
  const expr = fc.oneof(
    descriptor,
    fc.tuple(parts, noise).map(([p, n]) => p.join(` ${n}`)),
  );
  await fc.assert(
    fc.property(expr, noise, (e, pad) => {
      const out = expand(`${pad}${e}${pad}`);
      expect(expand(out)).toBe(out);
      expect(out.split(" ")).toHaveLength(5);
    }),
  );
});

test("nextRuns finds the next minutes from a fixed point", () => {
  const from = new Date(2026, 0, 5, 10, 7, 30);
  expect(nextRuns("*/5 * * * *", 2, from).map((d) => d.getMinutes())).toEqual([10, 15]);
  expect(nextRuns("0 3 * * *", 1, from)[0]).toEqual(new Date(2026, 0, 6, 3, 0));
  expect(nextRuns("@monthly", 1, from)[0]).toEqual(new Date(2026, 1, 1, 0, 0));
});

test("nextRuns stops at the horizon", () => {
  const from = new Date(2026, 0, 5, 10, 0);
  expect(nextRuns("0 0 1 1 *", 1, from)).toEqual([]);
  expect(nextRuns("* * * * *", 10, from, 180_000)).toHaveLength(3);
});

test("nextRuns rejects what the server rejects", () => {
  for (const bad of ["* * * *", "60 * * * *", "* 24 * * *", "* * 0 * *", "* * * 13 *", "a * * * *"])
    expect(() => nextRuns(bad, 1)).toThrow();
  expect(() => nextRuns("*/0 * * * *", 1)).toThrow();
});

test("nextRuns keeps weekdays within 0-6 like the server", () => {
  const from = new Date(2026, 0, 5);
  expect(() => nextRuns("0 0 * * 7", 1, from)).toThrow();
  const horizon = 7 * 86_400_000;
  expect(nextRuns("0 0 * * 3/4", 9, from, horizon).map((d) => d.getDay())).toEqual([3]);
});

test("nextRuns accepts month and weekday names like the server", () => {
  const from = new Date(2026, 0, 5, 12);
  expect(nextRuns("0 9 * * MON-FRI", 1, from)[0]).toEqual(new Date(2026, 0, 6, 9, 0));
  expect(nextRuns("0 0 1 feb *", 1, from)[0]).toEqual(new Date(2026, 1, 1, 0, 0));
  expect(nextRuns("0 0 * * sun", 1, from)[0]!.getDay()).toBe(0);
  expect(() => nextRuns("0 0 * * funday", 1, from)).toThrow();
});

test("day of month and weekday combine with OR only when neither is a star", () => {
  const from = new Date(2026, 0, 1);
  const horizon = 31 * 86_400_000;
  const days = (e: string) => nextRuns(e, 40, from, horizon).map((d) => d.getDate());
  expect(days("0 0 13 * 1")).toEqual([5, 12, 13, 19, 26]);
  expect(days("0 0 */2 * 1")).toEqual([5, 19]);
  expect(days("0 0 13 * */2")).toEqual([13]);
});

interface Part {
  text: string;
  values: Set<number>;
  star: boolean;
}

function part(min: number, max: number): fc.Arbitrary<Part> {
  const range = (a: number, b: number, step = 1) => {
    const out = new Set<number>();
    for (let i = a; i <= b; i += step) out.add(i);
    return out;
  };
  const n = fc.integer({ min, max });
  const step = fc.integer({ min: 1, max: 6 });
  const atom: fc.Arbitrary<Part> = fc.oneof(
    n.map((a) => ({ text: `${a}`, values: range(a, a), star: false })),
    fc.tuple(n, n).map(([a, b]) => {
      const [lo, hi] = a < b ? [a, b] : [b, a];
      return { text: `${lo}-${hi}`, values: range(lo, hi), star: false };
    }),
    fc.tuple(n, step).map(([a, s]) => ({
      text: `${a}/${s}`,
      values: range(a, max, s),
      star: false,
    })),
    step.map((s) => ({ text: `*/${s}`, values: range(min, max, s), star: true })),
  );
  return fc.oneof(
    fc.constant({ text: "*", values: range(min, max), star: true }),
    atom,
    fc.tuple(atom, atom).map(([a, b]) => ({
      text: `${a.text},${b.text}`,
      values: new Set([...a.values, ...b.values]),
      star: a.star || b.star,
    })),
  );
}

test("nextRuns agrees with a brute-force walk over every minute", async () => {
  const start = Date.UTC(2026, 0, 1);
  const horizon = 5 * 86_400_000;
  await fc.assert(
    fc.property(
      fc.record({
        mi: part(0, 59),
        h: part(0, 23),
        dom: part(1, 31),
        mo: part(1, 12),
        dw: part(0, 6),
      }),
      fc.integer({ min: 0, max: 40 * 86_400 }),
      ({ mi, h, dom, mo, dw }, sec) => {
        const from = new Date(start + sec * 1000);
        const expr = [mi, h, dom, mo, dw].map((p) => p.text).join(" ");
        const hit = (d: Date) => {
          const domOk = dom.values.has(d.getDate());
          const dwOk = dw.values.has(d.getDay());
          return (
            mi.values.has(d.getMinutes()) &&
            h.values.has(d.getHours()) &&
            mo.values.has(d.getMonth() + 1) &&
            (dom.star || dw.star ? domOk && dwOk : domOk || dwOk)
          );
        };
        const expected: number[] = [];
        const end = from.getTime() + horizon;
        const first = Math.floor(from.getTime() / 60_000 + 1) * 60_000;
        for (let t = first; t <= end && expected.length < 20; t += 60_000)
          if (hit(new Date(t))) expected.push(t);
        expect(nextRuns(expr, 20, from, horizon).map((d) => d.getTime())).toEqual(expected);
      },
    ),
    { numRuns: 40 },
  );
});

test("describeSchedule reads the common shapes", () => {
  expect(describeSchedule("* * * * *")).toBe("Every minute");
  expect(describeSchedule("*/5 * * * *")).toBe("Every 5 min");
  expect(describeSchedule("15 */2 * * *")).toBe("Every 2 h at :15");
  expect(describeSchedule("5 * * * *")).toBe("Hourly at :05");
  expect(describeSchedule("0 3 * * *")).toBe("Daily at 03:00");
  expect(describeSchedule("@daily")).toBe("Daily at 00:00");
  expect(describeSchedule("0 9 * * 1-5")).toBe("Mon–Fri at 09:00");
  expect(describeSchedule("30 4 * * 0,6")).toBe("Sun, Sat at 04:30");
  expect(describeSchedule("0 6 1,15 * *")).toBe("On day 1,15 at 06:00");
});

test("describeSchedule falls back on anything it cannot say", () => {
  for (const e of ["0 0 1 1 *", "0 0 1 * 1", "1-5 * * * *", "* *", "0 0 * * MON"])
    expect(describeSchedule(e)).toBe("Custom schedule");
});

test("wallClock and upcoming run on the server clock", () => {
  setServerZone("Asia/Tokyo");
  const now = new Date(Date.UTC(2026, 0, 5, 14, 30));
  const wall = wallClock(now);
  expect([wall.getDate(), wall.getHours(), wall.getMinutes()]).toEqual([5, 23, 30]);
  expect(upcoming("0 0 * * *", 1, now, 86_400_000)[0]).toEqual(
    new Date(Date.UTC(2026, 0, 5, 15, 0)),
  );
});

test("setServerZone ignores an unknown zone", () => {
  setServerZone("Mars/Base");
  const d = new Date(Date.UTC(2026, 0, 5));
  expect(wallClock(d)).toEqual(d);
});

test("formatRun picks a relative form", () => {
  const now = new Date(2026, 0, 5, 12, 0);
  const at = (mins: number) => new Date(now.getTime() + mins * 60_000);
  expect(formatRun(at(5), now)).toContain("5");
  expect(formatRun(at(-20), now)).toMatch(/20/);
  const texts = new Set(
    [at(0.1), at(-0.5), at(600), at(1440 + 60), at(-1440 - 60)].map((d) => formatRun(d, now)),
  );
  expect(texts.size).toBe(5);
});

test("formatSeconds changes unit at the boundaries", () => {
  expect(formatSeconds(0.25)).toBe("250ms");
  expect(formatSeconds(1.5)).toBe("1.5s");
  expect(formatSeconds(90)).toBe("2m");
  expect(formatSeconds(5400)).toBe("1.5h");
});

test("everyText names hours and minutes", () => {
  expect(everyText(3600)).toBe("Every hour");
  expect(everyText(7200)).toBe("Every 2 h");
  expect(everyText(300)).toBe("Every 5 min");
});

test("commandLine depends on the kind", () => {
  expect(commandLine(job({ kind: "http", url: "https://x" }))).toBe("GET https://x");
  expect(commandLine(job({ kind: "http", method: "POST" }))).toBe("POST ");
  expect(commandLine(job({ kind: "shell", command: "ls" }))).toBe("ls");
  expect(commandLine(job({ kind: "backup", backup_set: "a" }), { a: "Nightly" })).toContain(
    "Nightly",
  );
  expect(commandLine(job({ kind: "backup", backup_set: "a" }))).toContain(": a");
  expect(commandLine(job({ kind: "reboot", lead: 5, only_required: true }))).toBe(
    "Reboot 5 min after the notice, when required",
  );
  expect(commandLine(job({ kind: "reboot" }))).toBe("Reboot 15 min after the notice");
  expect(targetLabel(job({ kind: "reboot" }))).toBe("host");
});

test("targetLabel shows the runtime only for rootless containers", () => {
  expect(targetLabel(job({ kind: "container", container: "c", runtime: "docker" }))).toBe("c");
  expect(
    targetLabel(job({ kind: "container", container: "c", runtime: "docker@a", user: "u" })),
  ).toBe("c (docker@a) · u");
  expect(targetLabel(job({ kind: "shell" }))).toContain("root");
  expect(targetLabel(job({ kind: "shell", user: "deploy" }))).toContain("deploy");
  expect(targetLabel(job({ kind: "http" }))).toBe("HTTP");
});

test("cleanOutput removes terminal codes and line ending noise", () => {
  const esc = String.fromCharCode(27);
  const bell = String.fromCharCode(7);
  expect(cleanOutput(`${esc}[31mred${esc}[0m\r\nnext\rlast`)).toBe("red\nnext\nlast");
  expect(cleanOutput(`${esc}]0;title${bell}text`)).toBe("text");
});

test("cronSpec sends the common fields for each kind and nothing foreign", () => {
  const noise = {
    command: "c",
    user: " u ",
    dir: " /d ",
    container: "ctr",
    runtime: "docker@a",
    url: " https://x ",
    headers: "A: 1",
    body: "b",
    expect: "204",
    backupSet: "0198a2c4-set",
    tasks: ["journal" as const],
  };
  expect(cronSpec(form({ ...noise, kind: "shell" }))).toEqual({
    ...base,
    kind: "shell",
    command: "c",
    user: "u",
    dir: "/d",
  });
  expect(cronSpec(form({ ...noise, kind: "container" }))).toEqual({
    ...base,
    kind: "container",
    command: "c",
    container: "ctr",
    runtime: "docker@a",
    user: "u",
  });
  expect(cronSpec(form({ ...noise, kind: "http" }))).toEqual({
    ...base,
    kind: "http",
    method: "GET",
    url: "https://x",
    headers: [{ name: "A", value: "1" }],
    body: "b",
    expect: 204,
  });
  expect(cronSpec(form({ ...noise, kind: "backup" }))).toEqual({
    ...base,
    kind: "backup",
    backup_set: "0198a2c4-set",
  });
  expect(cronSpec(form({ ...noise, kind: "cleanup" }))).toEqual({
    ...base,
    kind: "cleanup",
    tasks: ["journal"],
  });
  expect(cronSpec(form({ ...noise, kind: "reboot", lead: 30 }))).toEqual({
    kind: "reboot",
    schedule: "0 3 * * *",
    notify: true,
    only_required: true,
    lead: 30,
  });
  expect(cronSpec(form({ ...noise, kind: "reboot", required: false }))).toEqual({
    kind: "reboot",
    schedule: "0 3 * * *",
    notify: true,
    only_required: undefined,
    lead: 15,
  });
  const ai = form({
    ...noise,
    kind: "ai",
    prompt: "  Weekly summary  ",
    period: "7d",
    sources: ["alerts", "sites"],
    channels: ["c1"],
  });
  const spec = cronSpec(ai);
  expect(spec).toEqual({
    kind: "ai",
    schedule: "0 3 * * *",
    notify: true,
    prompt: "Weekly summary",
    period: "7d",
    sources: ["alerts", "sites"],
    channels: ["c1"],
  });
  ai.sources.push("audit");
  expect(spec.sources).toEqual(["alerts", "sites"]);
});

test("AI report jobs read as their period and prompt", () => {
  expect(commandLine(job({ kind: "ai", period: "7d", prompt: "What\nchanged" }))).toBe(
    "Last 7 days · What changed",
  );
  expect(commandLine(job({ kind: "ai", prompt: "x".repeat(100) }))).toBe(
    `Last 24 hours · ${"x".repeat(80)}…`,
  );
  expect(targetLabel(job({ kind: "ai" }))).toBe("AI report");
});

test("cronSpec omits empty optionals", () => {
  expect(cronSpec(form())).toEqual({
    ...base,
    kind: "shell",
    command: "ls -la",
    user: undefined,
    dir: undefined,
  });
  expect(cronSpec(form({ kind: "http", url: "u" }))).toMatchObject({
    headers: [],
    body: undefined,
    expect: undefined,
  });
});

test("cronSpec keeps the command as typed", () => {
  expect(cronSpec(form({ command: "  spaced  " })).command).toBe("  spaced  ");
});

test("header lines split at the first colon and skip blanks", () => {
  const headers = "Accept: text/html\n\n  Host:a:8080  \nBare\n:novalue";
  expect(cronSpec(form({ kind: "http", headers })).headers).toEqual([
    { name: "Accept", value: "text/html" },
    { name: "Host", value: "a:8080" },
    { name: "Bare", value: "" },
    { name: ":novalue", value: "" },
  ]);
});

test("headers survive the text form used by the sheet", async () => {
  const header = fc.record({
    name: fc.stringMatching(/^[A-Za-z][A-Za-z0-9-]{0,8}$/),
    value: fc.stringMatching(/^[!-~]([ -~]{0,8}[!-~])?$/),
  });
  await fc.assert(
    fc.property(fc.array(header, { maxLength: 5 }), (list) => {
      const text = list.map((h) => `${h.name}: ${h.value}`).join("\n");
      expect(cronSpec(form({ kind: "http", headers: text })).headers).toEqual(list);
    }),
  );
});
