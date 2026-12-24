import * as fc from "fast-check";
import { expect, test, vi } from "vite-plus/test";
import { envRowsOut, nameFromImage } from "./app";
import {
  applyDetection,
  blankAppForm,
  buildSpec,
  composeServices,
  previewPasswordInput,
  routeRow,
  volumeRow,
  type AppForm,
} from "./appForm";

vi.hoisted(() => {
  vi.stubGlobal("localStorage", { getItem: () => null, setItem() {}, removeItem() {} });
});

const form = (patch: Partial<AppForm> = {}): AppForm => ({
  ...blankAppForm(),
  url: "https://github.com/org/repo",
  ...patch,
});

test("source is trimmed and flags are omitted when off", () => {
  const { source } = buildSpec(
    form({ url: " https://x/y ", branch: " dev ", root: " app ", submodules: true }),
  );
  expect(source).toMatchObject({
    url: "https://x/y",
    branch: "dev",
    root: "app",
    submodules: true,
    lfs: undefined,
  });
  expect(buildSpec(form({ root: "  " })).source.root).toBeUndefined();
});

test("watched paths follow each edit and vanish when emptied", () => {
  let f = form();
  expect(buildSpec(f).source.paths).toBeUndefined();
  for (const paths of [["packages/shared"], ["packages/shared", "*.lock"], ["*.lock"], []]) {
    f = { ...f, paths };
    expect(buildSpec(f).source.paths).toEqual(paths.length ? paths : undefined);
  }
});

test("preview access follows each edit", () => {
  let f = form({ previews: true, previewDomain: "p.example.com" });
  const steps: [Partial<AppForm>, object, string | undefined][] = [
    [{}, { branches: undefined, allow: undefined, password: undefined }, undefined],
    [
      { previewBranches: ["main"], previewAllow: ["192.0.2.1"] },
      { branches: ["main"], allow: ["192.0.2.1"] },
      undefined,
    ],
    [{ previewPassword: true }, { password: true }, undefined],
    [{ previewSecret: "long-secret" }, { password: true }, "long-secret"],
    [{ previewPassword: false }, { password: undefined }, undefined],
    [
      { previewAllow: [], previewBranches: [] },
      { branches: undefined, allow: undefined },
      undefined,
    ],
    [{ previewPassword: true, previews: false }, { enabled: false }, undefined],
  ];
  for (const [patch, preview, password] of steps) {
    f = { ...f, ...patch };
    expect(buildSpec(f).preview).toMatchObject(preview);
    expect(previewPasswordInput(f)).toBe(password);
  }
});

test("dockerfile builds keep only dockerfile fields", () => {
  const spec = buildSpec(
    form({
      builder: "dockerfile",
      dockerfile: " Dockerfile.prod ",
      target: "web",
      install: "npm ci",
      command: "npm run build",
      start: "node .",
    }),
  );
  expect(spec.build).toMatchObject({
    dockerfile: "Dockerfile.prod",
    target: "web",
    install: undefined,
    command: undefined,
    output: undefined,
    image: undefined,
  });
  expect(spec.run.start).toBeUndefined();
});

test("railpack builds drop dockerfile and static fields", () => {
  const spec = buildSpec(form({ install: "i", command: "c", start: "s", target: "t" }));
  expect(spec.build).toMatchObject({
    dockerfile: undefined,
    target: undefined,
    install: "i",
    command: "c",
    output: undefined,
    image: undefined,
  });
  expect(spec.run.start).toBe("s");
});

test("static builds keep output and image and run only domain, tls, spa, keep", () => {
  const spec = buildSpec(
    form({ builder: "static", output: " out ", domain: " a.example.com ", port: "3000" }),
  );
  expect(spec.build).toMatchObject({ output: "out", image: "node:26.14.0-alpine" });
  expect(spec.run).toEqual({ domain: "a.example.com", tls: true, spa: true, keep: 5 });
});

test("zero resources mean unset", () => {
  const { build, run } = buildSpec(form());
  expect(build).toMatchObject({ cpu: undefined, memory: undefined, timeout: 30 });
  expect(run).toMatchObject({ cpu: undefined, memory: undefined, port: 3000 });
  expect(buildSpec(form({ buildTimeout: "", healthTimeout: "" })).build.timeout).toBeUndefined();
});

test("build resources derive memory from CPU", () => {
  expect(buildSpec(form({ bres: "2" })).build).toMatchObject({ cpu: 2, memory: 2048 });
});

test("preview block appears when enabled or when a domain is kept", () => {
  expect(buildSpec(form()).preview).toBeUndefined();
  expect(buildSpec(form({ previews: true })).preview).toMatchObject({
    enabled: true,
    days: 7,
    limit: 5,
    forks: undefined,
  });
  expect(buildSpec(form({ previewDomain: " p.example.com " })).preview).toMatchObject({
    enabled: false,
    domain: "p.example.com",
  });
});

test("no builder leaks fields of another", async () => {
  const text = fc.constantFrom("", " ", "x");
  await fc.assert(
    fc.property(
      fc.constantFrom<AppForm["builder"]>("railpack", "dockerfile", "static"),
      fc.record({ dockerfile: text, target: text, install: text, command: text, start: text }),
      (builder, fields) => {
        const spec = buildSpec(form({ builder, ...fields }));
        const docker = builder === "dockerfile";
        if (!docker) expect(spec.build.dockerfile ?? spec.build.target).toBeUndefined();
        if (docker) expect(spec.build.install ?? spec.build.command).toBeUndefined();
        if (docker || builder === "static") expect(spec.run.start).toBeUndefined();
        if (builder !== "static") expect(spec.build.output ?? spec.build.image).toBeUndefined();
      },
    ),
  );
});

test("envRowsOut prefers saved meta over the guess and shares plain values with previews", () => {
  const rows = envRowsOut("API_TOKEN=1\nPLAIN=2\nDB_PASSWORD=3", {
    API_TOKEN: { scope: "build", secret: false },
  });
  expect(rows).toEqual([
    { key: "API_TOKEN", value: "1", scope: "build", secret: false, preview: true },
    { key: "PLAIN", value: "2", scope: "runtime", secret: false, preview: true },
    { key: "DB_PASSWORD", value: "3", scope: "runtime", secret: true, preview: false },
  ]);
});

test("volumes skip blank rows, trim and round-trip through the spec", () => {
  const rows = [
    volumeRow({ name: " data ", path: " /data " }),
    volumeRow(),
    volumeRow({ name: "cache", path: "/cache", ro: true }),
  ];
  const run = buildSpec(form({ volumes: rows })).run;
  expect(run.volumes).toEqual([
    { name: "data", path: "/data", read_only: undefined },
    { name: "cache", path: "/cache", read_only: true },
  ]);
  expect(buildSpec(form({ volumes: [volumeRow()] })).run.volumes).toBeUndefined();
  expect(buildSpec(form({ builder: "static", volumes: rows })).run.volumes).toBeUndefined();
});

test("tls is sent only with a domain and a certificate only when tls is on", () => {
  expect(buildSpec(form({ domain: "", tls: true, certificate: "c1" })).run).toMatchObject({
    tls: undefined,
    certificate: undefined,
  });
  expect(buildSpec(form({ domain: "a.example.com", tls: true })).run).toMatchObject({
    tls: true,
    certificate: undefined,
  });
  expect(
    buildSpec(form({ domain: "a.example.com", tls: true, certificate: "c1" })).run,
  ).toMatchObject({ tls: true, certificate: "c1" });
  expect(
    buildSpec(form({ domain: "a.example.com", tls: false, certificate: "c1" })).run,
  ).toMatchObject({ tls: undefined, certificate: undefined });
  expect(
    buildSpec(form({ builder: "static", domain: "a.example.com", tls: true })).run,
  ).toMatchObject({ tls: true });
  expect(
    buildSpec(form({ previews: true, previewDomain: "p.example.com", previewCertificate: "w" }))
      .preview?.certificate,
  ).toBe("w");
});

test("an image app sends only the image, its trigger and the run settings", () => {
  let f = form({
    builder: "image",
    prebuilt: " ghcr.io/acme/shop:1 ",
    previews: true,
    port: "8080",
  });
  let sp = buildSpec(f);
  expect(sp.source).toEqual({ trigger: "webhook" });
  expect(sp.build).toEqual({ builder: "image", image: "ghcr.io/acme/shop:1" });
  expect(sp.preview).toBeUndefined();
  expect(sp.run.port).toBe(8080);
  f = { ...f, imageTrigger: "manual", start: " serve ", domain: "shop.example.com" };
  sp = buildSpec(f);
  expect(sp.source.trigger).toBe("manual");
  expect(sp.run).toMatchObject({ start: "serve", domain: "shop.example.com", tls: true });
  f = { ...f, builder: "railpack" };
  sp = buildSpec(f);
  expect(sp.source.url).toBe("https://github.com/org/repo");
  expect(sp.build.image).toBeUndefined();
});

test("image names become app names", () => {
  expect(nameFromImage("ghcr.io/acme/My_Shop:1.4")).toBe("my-shop");
  expect(nameFromImage("nginx")).toBe("nginx");
  expect(nameFromImage("registry:5000/a/b@sha256:abc")).toBe("b");
});

test("detection fills the static toolchain and keeps manual edits across re-detects", () => {
  const bun = {
    builder: "static" as const,
    command: "bun run build",
    output: "dist",
    image: "oven/bun:1.4.5-alpine",
    install: "bun install --frozen-lockfile",
    lfs: false,
  };
  const npm = {
    builder: "static" as const,
    command: "npm run build",
    output: "dist",
    image: "node:26.14.0-alpine",
    install: "npm ci",
    lfs: false,
  };
  const f = form();
  applyDetection(f, bun);
  expect(f).toMatchObject({ builder: "static", image: bun.image, install: bun.install });
  const spec = buildSpec(f).build;
  expect(spec).toMatchObject({ image: bun.image, install: bun.install, command: bun.command });

  applyDetection(f, npm, bun);
  expect(f).toMatchObject({ image: npm.image, install: "npm ci", command: "npm run build" });

  f.install = "npm ci --ignore-scripts";
  f.image = "node:22-alpine";
  applyDetection(f, bun, npm);
  expect(f).toMatchObject({ image: "node:22-alpine", install: "npm ci --ignore-scripts" });
  expect(f.command).toBe("bun run build");

  f.install = "";
  applyDetection(f, bun, bun);
  expect(f.install).toBe(bun.install);
  expect(f.image).toBe("node:22-alpine");

  const rail = form();
  applyDetection(rail, { builder: "railpack", port: 3000, lfs: false });
  expect(rail).toMatchObject({ builder: "railpack", image: "node:26.14.0-alpine", install: "" });
});

const pocket = {
  ok: true,
  ref: "main",
  items: [],
  lfs: false,
  builder: "compose" as const,
  service: "pocketbase",
  port: 8090,
  compose: ["compose.yml"],
  compose_files: [
    {
      file: "compose.yml",
      profiles: ["ssr", "static"],
      services: [
        { name: "astro", build: true, profiles: ["ssr"], ports: [4321] },
        { name: "builder", image: "oven/bun:1", build: false, profiles: ["static"], ports: [] },
        { name: "pocketbase", image: "pocketbase", build: false, profiles: [], ports: [8090] },
      ],
    },
  ],
};

test("compose edit sequence keeps a valid spec after each step", () => {
  const f = form();
  const invariants = (step: string) => {
    const spec = buildSpec(f);
    expect(spec.preview, step).toBeUndefined();
    expect(spec.build).not.toHaveProperty("dockerfile");
    expect(spec.run).not.toHaveProperty("volumes");
    expect(spec.run).not.toHaveProperty("start");
    expect(spec.run).not.toHaveProperty("strategy");
    expect(spec.build.builder, step).toBe("compose");
    expect(spec.source.url, step).toBe("https://github.com/org/repo");
    return spec;
  };
  applyDetection(f, pocket);
  let spec = invariants("detected");
  expect(spec.build.compose).toBe("compose.yml");
  expect(spec.run).toMatchObject({ service: "pocketbase", port: 8090, routes: undefined });
  expect(composeServices(pocket.compose_files[0], f.profiles).map((s) => s.name)).toEqual([
    "pocketbase",
  ]);

  f.profiles = ["ssr"];
  f.service = "astro";
  f.port = "4321";
  f.routes = [routeRow({ path: " /api/ ", service: "pocketbase", port: "8090" }), routeRow()];
  spec = invariants("ssr");
  expect(spec.build.profiles).toEqual(["ssr"]);
  expect(spec.run.routes).toEqual([{ path: "/api/", service: "pocketbase", port: 8090 }]);
  expect(composeServices(pocket.compose_files[0], f.profiles).map((s) => s.name)).toEqual([
    "astro",
    "pocketbase",
  ]);

  applyDetection(f, { ...pocket, service: "web", compose: ["docker-compose.yml"] }, pocket);
  spec = invariants("detected again on another branch");
  expect(spec.run.service).toBe("astro");
  expect(spec.build.compose).toBe("docker-compose.yml");

  f.profiles = [];
  f.routes = [];
  f.previews = true;
  f.volumes = [volumeRow({ name: "data", path: "/data" })];
  spec = invariants("container-only fields set by hand");
  expect(spec.build.profiles).toBeUndefined();
  expect(spec.run.routes).toBeUndefined();

  f.network = "ingrest-pg-main";
  spec = invariants("joined a database network");
  expect(spec.run.network).toBe("ingrest-pg-main");
  applyDetection(f, { ...pocket, service: "web" }, pocket);
  expect(invariants("detected after the network").run.network).toBe("ingrest-pg-main");
  f.network = "";
  expect(invariants("left the network").run).not.toHaveProperty("network", "");
  expect(buildSpec(f).run.network).toBeUndefined();

  expect(invariants("host access off by default").run.host_access).toBeUndefined();
  f.hostAccess = true;
  expect(invariants("host access on").run.host_access).toBe(true);
  applyDetection(f, { ...pocket, service: "web" }, pocket);
  expect(invariants("detected with host access").run.host_access).toBe(true);
  f.hostAccess = false;
  expect(invariants("host access off").run).not.toHaveProperty("host_access", false);

  expect(invariants("no external names by default").run.external_volumes).toBeUndefined();
  f.extVolumes = ["ingrest-pg-main"];
  f.extNetworks = ["proxy"];
  applyDetection(f, { ...pocket, service: "web" }, pocket);
  spec = invariants("detected with external names");
  expect(spec.run.external_volumes).toEqual(["ingrest-pg-main"]);
  expect(spec.run.external_networks).toEqual(["proxy"]);
  f.hostAccess = true;
  expect(invariants("host access keeps the names").run.external_volumes).toEqual([
    "ingrest-pg-main",
  ]);
  f.hostAccess = false;
  f.extVolumes = [];
  f.extNetworks = [];
  spec = invariants("external names removed");
  expect(spec.run.external_volumes).toEqual([]);
  expect(spec.run.external_networks).toEqual([]);

  expect(composeServices(pocket.compose_files[0], ["*"]).length).toBe(3);
});

test("a compose file found next to a Dockerfile is ready when compose is picked by hand", () => {
  const f = form();
  applyDetection(f, {
    builder: "dockerfile",
    port: 3000,
    lfs: false,
    compose: ["docker-compose.yml"],
  });
  expect(f.builder).toBe("dockerfile");
  expect(f.compose).toBe("docker-compose.yml");
  expect(f.service).toBe("");
  f.builder = "compose";
  f.service = "web";
  expect(buildSpec(f).build.compose).toBe("docker-compose.yml");
  f.compose = "deploy/compose.yaml";
  applyDetection(f, { builder: "dockerfile", port: 3000, lfs: false, compose: ["compose.yml"] });
  expect(f.compose).toBe("deploy/compose.yaml");
});
