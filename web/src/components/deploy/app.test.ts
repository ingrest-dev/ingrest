import * as fc from "fast-check";
import { expect, test, vi } from "vite-plus/test";
import {
  envInput,
  envLines,
  envRows,
  formatMemory,
  guessEnv,
  mergeRows,
  nameFromUrl,
  parseEnv,
  releaseDuration,
  repoLabel,
  type EnvRow,
} from "./app";

vi.hoisted(() => {
  vi.stubGlobal("localStorage", { getItem: () => null, setItem() {}, removeItem() {} });
});

const key = fc.stringMatching(/^[A-Za-z_][A-Za-z0-9_]{0,12}$/);
const value = fc.oneof(
  fc.string({ maxLength: 12 }),
  fc.string({ maxLength: 12, unit: "binary" }),
  fc.string({ maxLength: 6 }).map((s) => `"${s}"`),
  fc.string({ maxLength: 6 }).map((s) => `'${s}'`),
  fc.string({ maxLength: 6 }).map((s) => ` ${s} `),
  fc.string({ maxLength: 6 }).map((s) => `${s}\n${s}`),
  fc.constantFrom('"', '"open', "a\\nb", "-----BEGIN\r\nkey\n-----END\n"),
);
const items = fc.uniqueArray(fc.record({ key, value }), { selector: (e) => e.key, maxLength: 6 });

test("parseEnv reads a dotenv file", () => {
  const text = `
# comment
export A=1
B = two words
C="quoted # text"
D='single'
E=
F=a=b
G=#notcomment
`;
  expect(parseEnv(text)).toEqual([
    { key: "A", value: "1" },
    { key: "B", value: "two words" },
    { key: "C", value: "quoted # text" },
    { key: "D", value: "single" },
    { key: "E", value: "" },
    { key: "F", value: "a=b" },
    { key: "G", value: "#notcomment" },
  ]);
});

test("parseEnv handles CRLF and skips junk lines", () => {
  expect(parseEnv("A=1\r\nnot a pair\r\n=x\r\n1BAD=y\r\nB C=z\r\n")).toEqual([
    { key: "A", value: "1" },
  ]);
});

test("parseEnv keeps a lone or unbalanced quote", () => {
  expect(parseEnv(`A="\nB="x\nC='y"`).map((e) => e.value)).toEqual(['"', '"x', `'y"`]);
});

test("parseEnv takes the last value and the first position of a repeated key", () => {
  expect(parseEnv("A=1\nB=2\nA=3")).toEqual([
    { key: "A", value: "3" },
    { key: "B", value: "2" },
  ]);
});

test("env text keeps single-line values through parseEnv", async () => {
  await fc.assert(
    fc.property(items, (x) => {
      expect(parseEnv(envLines(x.map((e) => ({ ...e, secret: false }))))).toEqual(x);
    }),
  );
});

test("env text shows secrets as empty lines", () => {
  const text = envLines([{ key: "S", value: "hidden", secret: true }]);
  expect(text).toBe("S=");
  expect(parseEnv(text)).toEqual([{ key: "S", value: "" }]);
});

test("env text leaves plain values unquoted", () => {
  expect(envLines([{ key: "A", value: 'a"b', secret: false }])).toBe('A=a"b');
  expect(envLines([{ key: "A", value: '"a"', secret: false }])).toBe('A="\\"a\\""');
});

test("a line break in a value survives the text form", () => {
  const text = envLines([{ key: "A", value: "one\ntwo", secret: false }]);
  expect(text).toBe('A="one\\ntwo"');
  expect(parseEnv(text)).toEqual([{ key: "A", value: "one\ntwo" }]);
});

test("parseEnv reads a quoted value over several lines", () => {
  const text = 'KEY="-----BEGIN\nbody\n-----END"\nNEXT=1\n';
  expect(parseEnv(text)).toEqual([
    { key: "KEY", value: "-----BEGIN\nbody\n-----END" },
    { key: "NEXT", value: "1" },
  ]);
});

test("an unclosed quote stays on its own line", () => {
  expect(parseEnv('A="open\nB=2\n')).toEqual([
    { key: "A", value: '"open' },
    { key: "B", value: "2" },
  ]);
});

test("a following assignment ends an unclosed quote", () => {
  expect(parseEnv('A="open\nB="x"\n')).toEqual([
    { key: "A", value: '"open' },
    { key: "B", value: "x" },
  ]);
});

test("pasting an empty value keeps a stored secret", () => {
  const rows = envRows([{ key: "S", scope: "runtime", secret: true, preview: false }]);
  expect(mergeRows(rows, parseEnv("S=\n"))).toEqual(rows);
  expect(envInput(mergeRows(rows, parseEnv("S=\n")))[0]!.value).toBeUndefined();
  expect(envInput(mergeRows(rows, parseEnv("S=new\n")))[0]!.value).toBe("new");
});

test("pasting an empty value clears a plain variable", () => {
  const rows = envRows([{ key: "P", value: "1", scope: "runtime", secret: false, preview: true }]);
  expect(envInput(mergeRows(rows, parseEnv("P=\n")))[0]!.value).toBe("");
});

test("guessEnv recognizes secrets before build variables", () => {
  expect(guessEnv("API_TOKEN")).toEqual({ scope: "runtime", secret: true });
  expect(guessEnv("VITE_SECRET")).toEqual({ scope: "runtime", secret: true });
  expect(guessEnv("DATABASE_URL").secret).toBe(true);
  expect(guessEnv("KEY").secret).toBe(true);
  expect(guessEnv("MONKEY").secret).toBe(false);
  expect(guessEnv("VITE_API")).toEqual({ scope: "both", secret: false });
  expect(guessEnv("NODE_VERSION").scope).toBe("both");
  expect(guessEnv("PORT")).toEqual({ scope: "runtime", secret: false });
});

test("envRows and envInput keep a stored secret untouched", () => {
  const rows = envRows([
    { key: "S", scope: "runtime", secret: true, preview: false },
    { key: "P", scope: "both", secret: false, value: "1", preview: true },
  ]);
  expect(rows[0]).toMatchObject({ value: "", stored: true });
  expect(envInput(rows)).toEqual([
    { key: "S", scope: "runtime", secret: true, value: undefined, preview: false },
    { key: "P", scope: "both", secret: false, value: "1", preview: true },
  ]);
});

test("an edited stored secret is sent", () => {
  const row: EnvRow = { key: "S", value: "new", scope: "runtime", secret: true, stored: true };
  expect(envInput([row])[0]!.value).toBe("new");
});

test("an empty new value is sent as empty", () => {
  const row: EnvRow = { key: "A", value: "", scope: "runtime", secret: false };
  expect(envInput([row])[0]!.value).toBe("");
});

test("mergeRows overrides values, keeps meta, and guesses new keys", () => {
  const rows: EnvRow[] = [
    { key: "A", value: "", scope: "build", secret: true, stored: true },
    { key: "B", value: "2", scope: "runtime", secret: false },
  ];
  expect(
    mergeRows(rows, [
      { key: "A", value: "1" },
      { key: "NEW_TOKEN", value: "t" },
    ]),
  ).toEqual([
    { key: "A", value: "1", scope: "build", secret: true, stored: false },
    rows[1],
    { key: "NEW_TOKEN", value: "t", scope: "runtime", secret: true },
  ]);
});

test("the preview flag survives a paste and an edit of the value", () => {
  let rows = envRows([
    { key: "S", scope: "runtime", secret: true, preview: true },
    { key: "P", value: "1", scope: "runtime", secret: false, preview: false },
  ]);
  for (const text of ["S=new\n", "P=2\n", "S=\nP=3\nN=4\n"]) {
    rows = mergeRows(rows, parseEnv(text));
    const sent = envInput(rows);
    expect(sent.find((r) => r.key === "S")!.preview).toBe(true);
    expect(sent.find((r) => r.key === "P")!.preview).toBe(false);
    expect(sent.find((r) => r.key === "N")?.preview).toBeUndefined();
  }
});

test("merging an empty paste changes nothing", () => {
  const rows = envRows([{ key: "S", scope: "runtime", secret: true, preview: false }]);
  expect(mergeRows(rows, [])).toEqual(rows);
});

test("mergeRows keeps one row per key across repeated pastes", async () => {
  await fc.assert(
    fc.property(fc.array(items, { maxLength: 4 }), (pastes) => {
      let rows: EnvRow[] = [];
      for (const p of pastes) {
        rows = mergeRows(rows, p);
        expect(new Set(rows.map((r) => r.key)).size).toBe(rows.length);
        for (const e of p) expect(rows.find((r) => r.key === e.key)!.value).toBe(e.value);
      }
    }),
  );
});

test("repoLabel strips transport, credentials and suffix", () => {
  expect(repoLabel("git@github.com:org/repo.git")).toBe("github.com/org/repo");
  expect(repoLabel("https://github.com/org/repo.git")).toBe("github.com/org/repo");
  expect(repoLabel("https://user:tok@gitlab.com/org/repo")).toBe("gitlab.com/org/repo");
  expect(repoLabel("ssh://git@host/x/y.git")).toBe("host/x/y");
});

test("nameFromUrl yields a valid app name or nothing", async () => {
  expect(nameFromUrl(" git@github.com:org/My_Repo.git ")).toBe("my-repo");
  expect(nameFromUrl(`https://x/${"a".repeat(39)}-b`)).toBe("a".repeat(39));
  await fc.assert(
    fc.property(fc.string({ maxLength: 60 }), (s) => {
      expect(nameFromUrl(`https://x/${s}`)).toMatch(/^$|^[a-z0-9]([a-z0-9-]{0,38}[a-z0-9])?$/);
    }),
  );
});

test("releaseDuration formats minutes and clamps clock skew", () => {
  const started_at = "2026-01-01T00:00:00Z";
  expect(releaseDuration({ started_at, finished_at: "2026-01-01T00:02:05Z" })).toBe("2:05");
  expect(releaseDuration({ started_at, finished_at: "2025-12-31T23:59:00Z" })).toBe("0:00");
  expect(releaseDuration({ finished_at: started_at })).toBe("");
});

test("formatMemory uses GB only for whole gigabytes", () => {
  expect(formatMemory(0)).toBe("");
  expect(formatMemory(undefined)).toBe("");
  expect(formatMemory(512)).toBe("512 MB");
  expect(formatMemory(1536)).toBe("1536 MB");
  expect(formatMemory(2048)).toBe("2 GB");
});
