import type { AppDetectOutBody, AppSpec } from "@/api/gen";
import type { Builder, Provider } from "./app";

export type Runtime = string;
export type Auth = NonNullable<AppSpec["source"]["auth"]>;
export type Trigger = NonNullable<AppSpec["source"]["trigger"]>;

export const blankAppForm = () => ({
  name: "",
  provider: "github" as Provider,
  auth: "key" as Auth,
  url: "",
  token: "",
  keyId: "",
  publicKey: "",
  hostKey: "",
  trigger: "branch" as Trigger,
  branch: "main",
  root: "",
  paths: [] as string[],
  submodules: false,
  lfs: false,
  builder: "railpack" as Builder,
  dockerfile: "Dockerfile",
  target: "",
  install: "",
  command: "",
  output: "dist",
  image: "node:26.14.0-alpine",
  prebuilt: "",
  imageTrigger: "webhook" as "webhook" | "manual",
  start: "",
  bres: "0",
  buildTimeout: "30",
  noCache: false,
  port: "3000",
  health: "",
  healthTimeout: "60",
  release: "",
  strategy: "zero" as "zero" | "recreate",
  cpu: "0",
  mem: "0",
  runtime: "" as Runtime,
  network: "",
  domain: "",
  tls: true,
  certificate: "",
  spa: true,
  keep: 5,
  autoRollback: true,
  previews: false,
  previewDomain: "",
  previewDays: 7,
  previewLimit: 5,
  previewForks: false,
  previewDatabase: false,
  previewCertificate: "",
  previewBranches: [] as string[],
  previewAllow: [] as string[],
  previewPassword: false,
  previewPasswordSet: false,
  previewSecret: "",
  volumes: [] as AppVolumeRow[],
  compose: "compose.yaml",
  profiles: [] as string[],
  service: "",
  routes: [] as AppRouteRow[],
  hostAccess: false,
  extVolumes: undefined as string[] | undefined,
  extNetworks: undefined as string[] | undefined,
});

export type AppRouteRow = { id: number; path: string; service: string; port: string };

let routeSeq = 0;

export function routeRow(v: Partial<AppRouteRow> = {}): AppRouteRow {
  return { id: ++routeSeq, path: "", service: "", port: "", ...v };
}

type ComposeFile = NonNullable<AppDetectOutBody["compose_files"]>[number];

export function composeServices(file: ComposeFile | undefined, profiles: string[]) {
  if (!file) return [];
  const all = profiles.includes("*");
  return file.services.filter(
    (s) => !s.profiles.length || all || s.profiles.some((p) => profiles.includes(p)),
  );
}

function routesSpec(rows: AppRouteRow[]) {
  const out = rows
    .filter((r) => r.path.trim() || r.service.trim())
    .map((r) => ({ path: r.path.trim(), service: r.service.trim(), port: Number(r.port) || 0 }));
  return out.length ? out : undefined;
}

export type AppVolumeRow = { id: number; name: string; path: string; ro: boolean };

let volumeSeq = 0;

export function volumeRow(v: Partial<AppVolumeRow> = {}): AppVolumeRow {
  return { id: ++volumeSeq, name: "", path: "", ro: false, ...v };
}

function volumesSpec(rows: AppVolumeRow[]) {
  const out = rows
    .filter((v) => v.name.trim() || v.path.trim())
    .map((v) => ({ name: v.name.trim(), path: v.path.trim(), read_only: v.ro || undefined }));
  return out.length ? out : undefined;
}

export type AppForm = ReturnType<typeof blankAppForm>;

type Detected = Pick<
  AppDetectOutBody,
  | "builder"
  | "port"
  | "command"
  | "output"
  | "image"
  | "install"
  | "release"
  | "lfs"
  | "service"
  | "compose"
>;

export function applyDetection(d: AppForm, data: Detected, prev?: Detected) {
  const ours = (cur: string, was: string | undefined, blank: string) =>
    cur === blank || cur === "" || (!!was && cur === was);
  if (data.builder) d.builder = data.builder;
  if (data.port) d.port = String(data.port);
  if (data.builder === "static") {
    d.command = data.command ?? d.command;
    d.output = data.output ?? d.output;
    if (data.image && ours(d.image, prev?.image, blankAppForm().image)) d.image = data.image;
    if (data.install && ours(d.install, prev?.install, "")) d.install = data.install;
  }
  const file = data.compose?.[0];
  if (file && ours(d.compose, prev?.compose?.[0], blankAppForm().compose)) d.compose = file;
  if (data.builder === "compose" && data.service && ours(d.service, prev?.service, ""))
    d.service = data.service;
  if (data.release && !d.release) d.release = data.release;
  if (data.lfs) d.lfs = true;
}

export function buildSpec(f: AppForm): AppSpec {
  if (f.builder === "image") {
    const sp = buildSpec({ ...f, builder: "railpack" });
    return {
      source: { trigger: f.imageTrigger },
      build: { builder: "image", image: f.prebuilt.trim() },
      run: { ...sp.run, start: f.start.trim() || undefined },
    };
  }
  const isStatic = f.builder === "static";
  const bres = Number(f.bres);
  if (f.builder === "compose") {
    const sp = buildSpec({ ...f, builder: "railpack" });
    return {
      source: sp.source,
      build: {
        builder: "compose",
        compose: f.compose.trim() || undefined,
        profiles: f.profiles.length ? f.profiles : undefined,
        cpu: sp.build.cpu,
        memory: sp.build.memory,
        no_cache: sp.build.no_cache,
        timeout: sp.build.timeout,
      },
      run: {
        service: f.service.trim(),
        port: Number(f.port) || undefined,
        routes: routesSpec(f.routes),
        health: sp.run.health,
        health_timeout: sp.run.health_timeout,
        runtime: sp.run.runtime,
        network: f.network || undefined,
        domain: sp.run.domain,
        tls: sp.run.tls,
        certificate: sp.run.certificate,
        keep: f.keep,
        auto_rollback: f.autoRollback,
        host_access: f.hostAccess || undefined,
        external_volumes: f.extVolumes,
        external_networks: f.extNetworks,
      },
    };
  }
  return {
    source: {
      provider: f.provider,
      url: f.url.trim(),
      auth: f.auth,
      trigger: f.trigger,
      branch: f.branch.trim(),
      root: f.root.trim() || undefined,
      paths: f.paths.length ? f.paths : undefined,
      submodules: f.submodules || undefined,
      lfs: f.lfs || undefined,
    },
    build: {
      builder: f.builder,
      dockerfile: f.builder === "dockerfile" ? f.dockerfile.trim() || undefined : undefined,
      target: f.builder === "dockerfile" ? f.target.trim() || undefined : undefined,
      install: f.builder !== "dockerfile" ? f.install.trim() || undefined : undefined,
      command: f.builder !== "dockerfile" ? f.command.trim() || undefined : undefined,
      output: isStatic ? f.output.trim() || undefined : undefined,
      image: isStatic ? f.image.trim() || undefined : undefined,
      cpu: bres || undefined,
      memory: bres ? bres * 1024 : undefined,
      no_cache: f.noCache || undefined,
      timeout: Number(f.buildTimeout) || undefined,
    },
    run: isStatic
      ? { domain: f.domain.trim() || undefined, ...tlsSpec(f), spa: f.spa, keep: f.keep }
      : {
          port: Number(f.port) || undefined,
          start: f.builder !== "dockerfile" ? f.start.trim() || undefined : undefined,
          health: f.health.trim() || undefined,
          health_timeout: Number(f.healthTimeout) || undefined,
          release: f.release.trim() || undefined,
          strategy: f.strategy,
          cpu: Number(f.cpu) || undefined,
          memory: Number(f.mem) || undefined,
          runtime: f.runtime || undefined,
          network: f.network || undefined,
          domain: f.domain.trim() || undefined,
          ...tlsSpec(f),
          keep: f.keep,
          auto_rollback: f.autoRollback,
          volumes: volumesSpec(f.volumes),
        },
    preview:
      f.previews || f.previewDomain.trim()
        ? {
            enabled: f.previews,
            domain: f.previewDomain.trim() || undefined,
            days: f.previewDays,
            limit: f.previewLimit,
            forks: f.previewForks || undefined,
            database: f.previewDatabase || undefined,
            certificate: f.previewCertificate || undefined,
            branches: f.previewBranches.length ? f.previewBranches : undefined,
            allow: f.previewAllow.length ? f.previewAllow : undefined,
            password: f.previewPassword || undefined,
          }
        : undefined,
  };
}

function tlsSpec(f: AppForm) {
  if (!f.domain.trim() || !f.tls) return { tls: undefined, certificate: undefined };
  return { tls: true, certificate: f.certificate || undefined };
}

export function previewPasswordInput(f: AppForm) {
  return f.previews && f.previewPassword && f.previewSecret ? f.previewSecret : undefined;
}
