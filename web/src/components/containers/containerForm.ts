import type { ContainerForm } from "@/api/gen";

export type Restart = "no" | "unless-stopped" | "always" | "on-failure";

export interface PortRow {
  id: number;
  host: string;
  ctr: string;
  proto: "tcp" | "udp";
}

export interface EnvRow {
  id: number;
  k: string;
  v: string;
  secret: boolean;
  stored: boolean;
}

export interface VolRow {
  id: number;
  src: string;
  dst: string;
  ro: boolean;
}

export const blankForm = () => ({
  runtime: "docker",
  name: "",
  image: "",
  restart: "unless-stopped" as Restart,
  command: "",
  ports: [] as PortRow[],
  env: [] as EnvRow[],
  vols: [] as VolRow[],
  network: "",
  cpus: "",
  memory: "",
  pids: "",
  site: false,
  domain: "",
  sitePort: "",
});

export type ContainerFormState = ReturnType<typeof blankForm>;

export function splitCommand(s: string): string[] {
  const out: string[] = [];
  let cur = "";
  let quote = "";
  let has = false;
  for (const ch of s) {
    if (quote) {
      if (ch === quote) quote = "";
      else cur += ch;
    } else if (ch === '"' || ch === "'") {
      quote = ch;
      has = true;
    } else if (/\s/.test(ch)) {
      if (cur || has) out.push(cur);
      cur = "";
      has = false;
    } else cur += ch;
  }
  if (cur || has) out.push(cur);
  return out;
}

export function joinCommand(args: string[]) {
  return args
    .map((a) => (a === "" || /[\s"'$]/.test(a) ? `'${a.replace(/'/g, `'"'"'`)}'` : a))
    .join(" ");
}

export function parseHost(v: string): { host_ip?: string; host_port?: number } {
  const s = v.trim();
  if (!s) return {};
  const m = /^(?:\[?([0-9a-fA-F:.]+?)\]?:)?(\d{1,5})$/.exec(s);
  if (!m) return { host_port: -1 };
  return { ...(m[1] ? { host_ip: m[1] } : {}), host_port: Number(m[2]) };
}

export function toBody(form: ContainerFormState): ContainerForm {
  const num = (v: string) => (v.trim() ? Number(v) : undefined);
  return {
    runtime: form.runtime,
    name: form.name.trim() || undefined,
    image: form.image.trim(),
    restart: form.restart,
    command: form.command.trim() ? splitCommand(form.command) : undefined,
    ports: form.ports
      .filter((p) => p.ctr.trim())
      .map((p) => ({
        container_port: Number(p.ctr) || 0,
        protocol: p.proto,
        ...parseHost(p.host),
      })),
    env: form.env
      .filter((e) => e.k.trim() || e.v)
      .map((e) => ({ key: e.k.trim(), value: e.v, secret: e.secret })),
    volumes: form.vols
      .filter((v) => v.dst.trim() || v.src.trim())
      .map((v) => ({ source: v.src.trim() || undefined, target: v.dst.trim(), read_only: v.ro })),
    network: form.network || undefined,
    cpus: num(form.cpus),
    memory: form.memory.trim() || undefined,
    pids: num(form.pids),
    site:
      form.site && form.domain.trim()
        ? { domain: form.domain.trim(), port: Number(form.sitePort) || 0 }
        : undefined,
  };
}

export function numberErrors(form: ContainerFormState) {
  const out: Record<string, "number" | "whole" | "port"> = {};
  const cpus = Number(form.cpus);
  if (form.cpus.trim() && !(cpus > 0)) out.cpus = "number";
  const pids = Number(form.pids);
  if (form.pids.trim() && !(Number.isInteger(pids) && pids > 0)) out.pids = "whole";
  const port = Number(form.sitePort);
  if (form.site && form.sitePort.trim() && !(Number.isInteger(port) && port >= 1 && port <= 65535))
    out["site.port"] = "port";
  return out;
}

export function fill(f: ContainerForm, nextId: () => number): ContainerFormState {
  return {
    runtime: f.runtime,
    name: f.name ?? "",
    image: f.image,
    restart: (f.restart as Restart) ?? "unless-stopped",
    command: f.command?.length ? joinCommand(f.command) : "",
    ports: (f.ports ?? []).map((p) => ({
      id: nextId(),
      host: p.host_port
        ? p.host_ip
          ? `${p.host_ip.includes(":") ? `[${p.host_ip}]` : p.host_ip}:${p.host_port}`
          : String(p.host_port)
        : "",
      ctr: String(p.container_port),
      proto: p.protocol === "udp" ? "udp" : "tcp",
    })),
    env: (f.env ?? []).map((e) => ({
      id: nextId(),
      k: e.key,
      v: e.value,
      secret: !!e.secret,
      stored: !!e.secret && !e.value,
    })),
    vols: (f.volumes ?? []).map((v) => ({
      id: nextId(),
      src: v.source ?? "",
      dst: v.target,
      ro: !!v.read_only,
    })),
    network: f.network ?? "",
    cpus: f.cpus ? String(f.cpus) : "",
    memory: f.memory ?? "",
    pids: f.pids ? String(f.pids) : "",
    site: !!f.site,
    domain: f.site?.domain ?? "",
    sitePort: f.site?.port ? String(f.site.port) : "",
  };
}
