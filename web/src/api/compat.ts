import { signedFetch } from "./csrf";
import type { HostInterface, NodeItem } from "./gen";
import { toFamily } from "@/lib/family";

export type NodeCompat = NonNullable<NodeItem["compat"]> | "";

type Json = Record<string, unknown>;
type OldInterface = { name: string; up?: boolean; kind?: string; addrs?: string[] };
type OldSshAddress = { address: string; interface?: string; gone?: boolean };

const ADAPTED =
  /^\/(panel\/access(\/confirm|\/pending)?|ssh(\/confirm|\/revert)?|mesh|system\/interfaces|vulns\/sources)$/;
const OLD_SSH: Record<string, string> = { ipv4: "inet", ipv6: "inet6" };
const PRIVATE = new Set(["tailscale", "netbird", "wireguard"]);

const known = new Map<string, NodeCompat>();
let loading: Promise<void> | null = null;

export function rememberNodes(items: { id: string; compat?: NodeItem["compat"] }[]) {
  for (const n of items) known.set(n.id, n.compat ?? "");
}

export function forgetNodes() {
  known.clear();
}

async function compatOf(node: string): Promise<NodeCompat> {
  if (!known.has(node)) {
    loading ??= signedFetch("/api/v1/nodes", { credentials: "same-origin" })
      .then((r) => (r.ok ? r.json() : { items: [] }))
      .then((b: { items?: NodeItem[] }) => rememberNodes(b.items ?? []))
      .catch(() => undefined)
      .finally(() => {
        loading = null;
      });
    await loading;
  }
  return known.get(node) ?? "";
}

function obj(v: unknown): Json | undefined {
  return v && typeof v === "object" && !Array.isArray(v) ? (v as Json) : undefined;
}

function address(a: string) {
  return { address: a, family: a.includes(":") ? ("ipv6" as const) : ("ipv4" as const) };
}

function kindOf(name: string, kind?: string): HostInterface["kind"] {
  if (kind && PRIVATE.has(kind)) return kind as HostInterface["kind"];
  if (name === "lo") return "loopback";
  if (name.startsWith("tailscale")) return "tailscale";
  if (name.startsWith("wt")) return "netbird";
  if (name.startsWith("wg")) return "wireguard";
  return "physical";
}

function hostInterfaces(list: unknown): HostInterface[] {
  if (!Array.isArray(list)) return [];
  return (list as OldInterface[]).map((i) => ({
    name: i.name,
    up: !!i.up,
    kind: kindOf(i.name, i.kind),
    addresses: (i.addrs ?? []).map(address),
  }));
}

function sshInterfaces(list: unknown): HostInterface[] {
  const out = new Map<string, HostInterface>();
  for (const a of Array.isArray(list) ? (list as OldSshAddress[]) : []) {
    if (a.gone || !a.interface) continue;
    const i = out.get(a.interface) ?? {
      name: a.interface,
      up: true,
      kind: kindOf(a.interface),
      addresses: [],
    };
    i.addresses.push(address(a.address));
    out.set(a.interface, i);
  }
  return [...out.values()];
}

function setFamily(o: Json | undefined, key: string, map: (f: string) => string) {
  if (o && typeof o[key] === "string") o[key] = map(o[key]);
}

export function oldRequest(method: string, path: string, body: unknown) {
  if (method === "GET" && path === "/system/interfaces") return { path: "/panel/access", body };
  const b = obj(body) ? (structuredClone(body) as Json) : body;
  const o = obj(b);
  if (method === "PUT" && path === "/panel/access" && o) {
    const anyToBoth = (f: string) => (f === "any" ? "both" : f);
    setFamily(obj(o.listen), "family", anyToBoth);
    const pub = obj(o.public);
    setFamily(pub, "family", anyToBoth);
    if (pub && Array.isArray(pub.interfaces) && !pub.interfaces.length) delete pub.interfaces;
  }
  if (method === "PUT" && path === "/ssh" && o)
    setFamily(o, "address_family", (f) => OLD_SSH[f] ?? f);
  if (method === "PUT" && path === "/vulns/sources" && o && o.disabled === false) delete o.disabled;
  return { path, body: b };
}

export function newResponse(path: string, body: unknown): unknown {
  const o = obj(body);
  if (!o) return body;
  if (path === "/system/interfaces") return { items: hostInterfaces(o.host_interfaces) };
  if (path.startsWith("/panel/access")) {
    if ("host_interfaces" in o) o.host_interfaces = hostInterfaces(o.host_interfaces);
    for (const part of [o.listen, o.public, obj(o.pending)?.listen])
      setFamily(obj(part), "family", toFamily);
  }
  if (path === "/ssh" || path === "/ssh/confirm" || path === "/ssh/revert") {
    if (!("interfaces" in o)) o.interfaces = sshInterfaces(o.addresses);
    delete o.addresses;
    setFamily(obj(o.settings), "address_family", toFamily);
    setFamily(obj(o.pending), "address_family", toFamily);
    setFamily(obj(o.pending), "previous_family", toFamily);
  }
  if (path === "/mesh" && Array.isArray(o.interfaces)) {
    for (const i of o.interfaces as Json[])
      if (Array.isArray(i.addresses))
        i.addresses = i.addresses.map((a) => (typeof a === "string" ? address(a) : a));
  }
  return o;
}

const adapted = new WeakMap<Request, string>();

export async function adaptRequest(request: Request, node: string | null): Promise<Request> {
  if (!node) return request;
  const url = new URL(request.url);
  const path = url.pathname.replace(/^\/api\/v1/, "");
  if (!ADAPTED.test(path) || (await compatOf(node)) !== "behind") return request;
  const json = request.headers.get("Content-Type")?.includes("json");
  const body = json ? await request.clone().json() : undefined;
  const out = oldRequest(request.method, path, body);
  url.pathname = `/api/v1${out.path}`;
  const next = new Request(url, {
    method: request.method,
    headers: request.headers,
    body: json ? JSON.stringify(out.body) : undefined,
    credentials: request.credentials,
    signal: request.signal,
  });
  adapted.set(next, path);
  return next;
}

export async function adaptResponse(response: Response, request: Request): Promise<Response> {
  const path = adapted.get(request);
  if (path === undefined || !response.ok) return response;
  const body = await response
    .clone()
    .json()
    .catch(() => undefined);
  if (body === undefined) return response;
  return new Response(JSON.stringify(newResponse(path, body)), {
    status: response.status,
    statusText: response.statusText,
    headers: response.headers,
  });
}
