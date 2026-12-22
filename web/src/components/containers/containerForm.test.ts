import * as fc from "fast-check";
import { expect, test } from "vite-plus/test";
import type { ContainerForm } from "@/api/gen";
import {
  blankForm,
  fill,
  numberErrors,
  joinCommand,
  parseHost,
  splitCommand,
  toBody,
  type ContainerFormState,
} from "./containerForm";

const ids = () => {
  let n = 0;
  return () => ++n;
};
function noId<T extends { id: number }>(row: T): Omit<T, "id"> {
  const { id: _, ...rest } = row;
  return rest;
}
const noIds = (f: ContainerFormState) => ({
  ...f,
  ports: f.ports.map(noId),
  env: f.env.map(noId),
  vols: f.vols.map(noId),
});
const form = (patch: Partial<ContainerFormState> = {}) => ({
  ...blankForm(),
  image: "nginx:1.29",
  ...patch,
});

const word = fc.stringMatching(/^[a-z0-9][a-z0-9._-]{0,8}$/);
const arg = fc.oneof(
  fc.string({ maxLength: 8 }),
  fc.string({ maxLength: 8, unit: "binary" }),
  fc.constantFrom("", " ", "'", '"', "$HOME", "a b", "it's", "\t", "\\"),
);
const port = fc.integer({ min: 1, max: 65535 }).map(String);
const host = fc.oneof(
  fc.constant(""),
  port,
  port.map((p) => `127.0.0.1:${p}`),
  port.map((p) => `[::1]:${p}`),
);

const canonical: fc.Arbitrary<
  Omit<ContainerFormState, "ports" | "env" | "vols"> & {
    ports: Omit<ContainerFormState["ports"][number], "id">[];
    env: Omit<ContainerFormState["env"][number], "id">[];
    vols: Omit<ContainerFormState["vols"][number], "id">[];
  }
> = fc
  .record({
    runtime: fc.constantFrom("docker", "docker@rl1"),
    name: fc.option(word, { nil: "" }),
    image: word,
    restart: fc.constantFrom("no", "unless-stopped", "always", "on-failure"),
    args: fc.array(arg, { maxLength: 4 }),
    ports: fc.array(fc.record({ host, ctr: port, proto: fc.constantFrom("tcp", "udp") }), {
      maxLength: 3,
    }),
    env: fc.array(
      fc.record({
        k: fc.stringMatching(/^[A-Z_][A-Z0-9_]{0,6}$/),
        v: fc.string({ maxLength: 6 }),
        secret: fc.boolean(),
      }),
      { maxLength: 3 },
    ),
    vols: fc.array(
      fc.record({
        src: fc.option(word, { nil: "" }),
        dst: word.map((w) => `/${w}`),
        ro: fc.boolean(),
      }),
      { maxLength: 3 },
    ),
    network: fc.option(word, { nil: "" }),
    cpus: fc.constantFrom("", "1", "0.5", "2.25"),
    memory: fc.constantFrom("", "512m", "1g"),
    pids: fc.constantFrom("", "1", "512"),
    domain: fc.option(
      word.map((w) => `${w}.example.com`),
      { nil: "" },
    ),
    sitePort: fc.oneof(fc.constant(""), port),
  })
  .map(({ args, domain, sitePort, env, ...rest }) => ({
    ...rest,
    command: joinCommand(args),
    env: env.map((e) => ({ ...e, stored: e.secret && !e.v })),
    site: !!domain,
    domain,
    sitePort: domain ? sitePort : "",
  }));

const messy: fc.Arbitrary<ContainerFormState> = canonical.chain((c) =>
  fc
    .record({
      pad: fc.constantFrom("", " ", "  "),
      blankPorts: fc.nat({ max: 2 }),
      blankEnv: fc.nat({ max: 2 }),
      blankVols: fc.nat({ max: 2 }),
    })
    .map(({ pad, blankPorts, blankEnv, blankVols }) => ({
      ...c,
      name: `${pad}${c.name}${pad}`,
      image: `${pad}${c.image}${pad}`,
      memory: `${pad}${c.memory}${pad}`,
      domain: `${pad}${c.domain}${pad}`,
      ports: [
        ...c.ports.map((p, id) => ({ ...p, id, host: `${pad}${p.host}${pad}` })),
        ...Array.from({ length: blankPorts }, (_, id) => ({
          id: 100 + id,
          host: "8080",
          ctr: pad,
          proto: "tcp" as const,
        })),
      ],
      env: [
        ...c.env.map((e, id) => ({ ...e, id, k: `${pad}${e.k}${pad}` })),
        ...Array.from({ length: blankEnv }, (_, id) => ({
          id: 100 + id,
          k: pad,
          v: "",
          secret: false,
          stored: false,
        })),
      ],
      vols: [
        ...c.vols.map((v, id) => ({
          ...v,
          id,
          src: `${pad}${v.src}${pad}`,
          dst: `${pad}${v.dst}`,
        })),
        ...Array.from({ length: blankVols }, (_, id) => ({
          id: 100 + id,
          src: pad,
          dst: pad,
          ro: true,
        })),
      ],
    })),
);

test("splitCommand follows shell words and quotes", () => {
  expect(splitCommand("nginx -g 'daemon off;'")).toEqual(["nginx", "-g", "daemon off;"]);
  expect(splitCommand(`a "b c" 'd"e' ''`)).toEqual(["a", "b c", 'd"e', ""]);
  expect(splitCommand("  a\t b\n")).toEqual(["a", "b"]);
  expect(splitCommand(`pre"fix"post`)).toEqual(["prefixpost"]);
  expect(splitCommand("'unterminated value")).toEqual(["unterminated value"]);
  expect(splitCommand("")).toEqual([]);
});

test("joinCommand quotes only what needs it", () => {
  expect(joinCommand(["nginx", "-g", "daemon off;"])).toBe("nginx -g 'daemon off;'");
  expect(joinCommand(["", "$HOME"])).toBe("'' '$HOME'");
  expect(joinCommand(["it's"])).toBe(`'it'"'"'s'`);
});

test("arguments survive joinCommand and splitCommand", async () => {
  await fc.assert(
    fc.property(fc.array(arg, { maxLength: 6 }), (args) => {
      expect(splitCommand(joinCommand(args))).toEqual(args);
    }),
    { numRuns: 300 },
  );
});

test("parseHost reads port, address and both brackets", () => {
  expect(parseHost("")).toEqual({});
  expect(parseHost("  ")).toEqual({});
  expect(parseHost("8080")).toEqual({ host_port: 8080 });
  expect(parseHost(" 127.0.0.1:80 ")).toEqual({ host_ip: "127.0.0.1", host_port: 80 });
  expect(parseHost("[::1]:80")).toEqual({ host_ip: "::1", host_port: 80 });
  expect(parseHost("::1:80")).toEqual({ host_ip: "::1", host_port: 80 });
});

test("parseHost marks junk with an impossible port for the server to refuse", () => {
  for (const bad of ["abc", "80:", ":80", "1.2.3.4:", "host:80", "123456"])
    expect(parseHost(bad)).toEqual({ host_port: -1 });
});

test("a blank form sends no optional fields", () => {
  expect(toBody(form())).toEqual({
    runtime: "docker",
    name: undefined,
    image: "nginx:1.29",
    restart: "unless-stopped",
    command: undefined,
    ports: [],
    env: [],
    volumes: [],
    network: undefined,
    cpus: undefined,
    memory: undefined,
    pids: undefined,
    site: undefined,
  });
});

test("empty rows are dropped and half-filled ones kept", () => {
  const body = toBody(
    form({
      ports: [
        { id: 1, host: "80", ctr: " ", proto: "tcp" },
        { id: 2, host: "", ctr: "80", proto: "udp" },
      ],
      env: [
        { id: 3, k: " ", v: "", secret: false, stored: false },
        { id: 4, k: "", v: "lost key", secret: false, stored: false },
      ],
      vols: [
        { id: 5, src: " ", dst: " ", ro: true },
        { id: 6, src: "data", dst: "", ro: false },
      ],
    }),
  );
  expect(body.ports).toEqual([{ container_port: 80, protocol: "udp" }]);
  expect(body.env).toEqual([{ key: "", value: "lost key", secret: false }]);
  expect(body.volumes).toEqual([{ source: "data", target: "", read_only: false }]);
});

test("env values are sent verbatim, keys trimmed", () => {
  const env = [{ id: 1, k: " A ", v: "  spaced  ", secret: true, stored: false }];
  expect(toBody(form({ env })).env).toEqual([{ key: "A", value: "  spaced  ", secret: true }]);
});

test("a site needs the switch and a domain", () => {
  expect(toBody(form({ domain: "a.example.com" })).site).toBeUndefined();
  expect(toBody(form({ site: true })).site).toBeUndefined();
  expect(toBody(form({ site: true, domain: " a.example.com ", sitePort: "abc" })).site).toEqual({
    domain: "a.example.com",
    port: 0,
  });
});

test("numberErrors names fields a number cannot be read from", () => {
  expect(numberErrors(form({ cpus: "1.5", pids: "512" }))).toEqual({});
  expect(numberErrors(form({ cpus: " ", pids: "" }))).toEqual({});
  expect(numberErrors(form({ cpus: "abc" }))).toEqual({ cpus: "number" });
  expect(numberErrors(form({ cpus: "0" }))).toEqual({ cpus: "number" });
  expect(numberErrors(form({ pids: "1.5" }))).toEqual({ pids: "whole" });
  expect(numberErrors(form({ site: true, sitePort: "abc" }))).toEqual({ "site.port": "port" });
  expect(numberErrors(form({ site: true, sitePort: "70000" }))).toEqual({ "site.port": "port" });
  expect(numberErrors(form({ site: false, sitePort: "abc" }))).toEqual({});
});

test("fill gives every row its own id", () => {
  const out = fill(
    {
      runtime: "docker",
      image: "x",
      ports: [{ container_port: 80, protocol: "tcp" }],
      env: [{ key: "A", value: "" }],
      volumes: [{ target: "/x" }],
    } as ContainerForm,
    ids(),
  );
  expect([out.ports[0]!.id, out.env[0]!.id, out.vols[0]!.id]).toEqual([1, 2, 3]);
});

test("fill marks a secret without a value as stored", () => {
  const out = fill(
    {
      runtime: "docker",
      image: "x",
      env: [
        { key: "HIDDEN", value: "", secret: true },
        { key: "NEW", value: "x", secret: true },
        { key: "EMPTY", value: "" },
      ],
    } as ContainerForm,
    ids(),
  );
  expect(out.env.map((e) => e.stored)).toEqual([true, false, false]);
});

test("fill brackets an IPv6 bind and defaults the rest", () => {
  const out = fill(
    {
      runtime: "docker",
      image: "x",
      ports: [
        { container_port: 53, protocol: "udp", host_ip: "::1", host_port: 53 },
        { container_port: 80, protocol: "sctp", host_port: 0 },
      ],
    } as ContainerForm,
    ids(),
  );
  expect(noIds(out).ports).toEqual([
    { host: "[::1]:53", ctr: "53", proto: "udp" },
    { host: "", ctr: "80", proto: "tcp" },
  ]);
  expect(out.restart).toBe("unless-stopped");
});

test("a canonical form survives toBody and fill", async () => {
  await fc.assert(
    fc.property(canonical, (c) => {
      const next = ids();
      const start = {
        ...c,
        ports: c.ports.map((p) => ({ ...p, id: next() })),
        env: c.env.map((e) => ({ ...e, id: next() })),
        vols: c.vols.map((v) => ({ ...v, id: next() })),
      };
      expect(noIds(fill(toBody(start), ids()))).toEqual(noIds(start));
    }),
    { numRuns: 200 },
  );
});

test("a form the user left messy settles after one save and reopen", async () => {
  await fc.assert(
    fc.property(messy, (x) => {
      const body = toBody(x);
      const reopened = fill(body, ids());
      expect(toBody(reopened)).toEqual(body);
      expect(noIds(fill(toBody(reopened), ids()))).toEqual(noIds(reopened));
    }),
    { numRuns: 200 },
  );
});

test("reopening after a sequence of row edits never loses a kept row", async () => {
  type Edit =
    | { op: "addPort"; ctr: string }
    | { op: "addEnv"; k: string }
    | { op: "addVol"; dst: string }
    | { op: "removePort" }
    | { op: "removeEnv" }
    | { op: "toggleProto" }
    | { op: "toggleSecret" };
  const edit: fc.Arbitrary<Edit> = fc.oneof(
    port.map((ctr) => ({ op: "addPort" as const, ctr })),
    word.map((k) => ({ op: "addEnv" as const, k })),
    word.map((w) => ({ op: "addVol" as const, dst: `/${w}` })),
    fc.constantFrom<Edit>(
      { op: "removePort" },
      { op: "removeEnv" },
      { op: "toggleProto" },
      { op: "toggleSecret" },
    ),
  );
  await fc.assert(
    fc.property(fc.array(edit, { maxLength: 12 }), (edits) => {
      const next = ids();
      let state = form();
      for (const e of edits) {
        if (e.op === "addPort")
          state.ports.push({ id: next(), host: "", ctr: e.ctr, proto: "tcp" });
        if (e.op === "addEnv")
          state.env.push({ id: next(), k: e.k, v: "", secret: false, stored: false });
        if (e.op === "addVol") state.vols.push({ id: next(), src: "", dst: e.dst, ro: false });
        if (e.op === "removePort") state.ports.pop();
        if (e.op === "removeEnv") state.env.pop();
        if (e.op === "toggleProto" && state.ports[0])
          state.ports[0].proto = state.ports[0].proto === "tcp" ? "udp" : "tcp";
        if (e.op === "toggleSecret" && state.env[0]) state.env[0].secret = !state.env[0].secret;
        const body = toBody(state);
        expect(body.ports).toHaveLength(state.ports.length);
        expect(body.env).toHaveLength(state.env.length);
        expect(body.volumes).toHaveLength(state.vols.length);
        state = fill(body, next);
        expect(toBody(state)).toEqual(body);
      }
    }),
    { numRuns: 100 },
  );
});
