import {
  partialMatchKey,
  useQueryClient,
  type Query,
  type QueryClient,
} from "@tanstack/react-query";
import { useEffect, useEffectEvent } from "react";
import { createStore, useStore } from "@/lib/store";
import type { RealtimeTopics } from "@/api/gen";
import { socketProtocols } from "@/api/csrf";
import { lastWrite, onWrite } from "@/api/http";
import { finishedStatuses } from "@/composables/jobStatus";
import { isRemote, withNode } from "@/composables/node";

export type Handler = (type: string, data: unknown) => void;

export interface SubscribeOptions {
  from?: () => number | undefined;
  onError?: (code: string) => void;
  onEnd?: () => void;
}

interface Subscription extends SubscribeOptions {
  id: string;
  topic: string;
  handler: Handler;
}

interface Message {
  id?: string;
  type: string;
  data?: unknown;
  code?: string;
}

const PING_MS = 25_000;
const MAX_BACKOFF_MS = 15_000;
const UNAUTHORIZED = 4401;
const JOBS_EVERY = 1000;
const FIRST_OPEN_SLACK_MS = 1000;

const reconnects = createStore(0);
const firstOpen = createStore(0);

const subs = new Map<string, Subscription>();
let ws: WebSocket | null = null;
let seq = 0;
let backoff = 500;
let pingTimer: ReturnType<typeof setInterval> | undefined;
let retryTimer: ReturnType<typeof setTimeout> | undefined;
let stopped = true;
let opened = false;
let awaitingFirst = false;

function url() {
  return `${location.protocol === "https:" ? "wss" : "ws"}://${location.host}${withNode("/api/v1/ws")}`;
}

function send(msg: Record<string, unknown>) {
  if (ws?.readyState === WebSocket.OPEN) ws.send(JSON.stringify(msg));
}

function sendSub(s: Subscription) {
  const from = s.from?.();
  send({ op: "sub", id: s.id, topic: s.topic, ...(from ? { from } : {}) });
}

function connect() {
  if (stopped || ws) return;
  clearTimeout(retryTimer);
  const sock = new WebSocket(url(), socketProtocols());
  ws = sock;
  sock.onopen = () => {
    backoff = 500;
    if (opened) reconnects.set((n) => n + 1);
    opened = true;
    if (awaitingFirst) {
      awaitingFirst = false;
      firstOpen.set(Date.now());
    }
    subs.forEach(sendSub);
    pingTimer = setInterval(() => send({ op: "ping" }), PING_MS);
  };
  sock.onmessage = (e) => {
    let msg: Message;
    try {
      msg = JSON.parse(e.data as string);
    } catch {
      return;
    }
    const s = msg.id ? subs.get(msg.id) : undefined;
    if (!s) return;
    if (msg.type === "error") {
      subs.delete(s.id);
      s.onError?.(msg.code ?? "internal");
    } else if (msg.type === "end") {
      subs.delete(s.id);
      s.onEnd?.();
    } else {
      s.handler(msg.type, msg.data);
    }
  };
  sock.onclose = (e) => {
    clearInterval(pingTimer);
    if (ws === sock) ws = null;
    if (stopped) return;
    if (e.code === UNAUTHORIZED) {
      window.dispatchEvent(
        new CustomEvent(isRemote() ? "ingrest:node-refused" : "ingrest:session-ended"),
      );
      return;
    }
    retryTimer = setTimeout(connect, backoff);
    backoff = Math.min(backoff * 2, MAX_BACKOFF_MS);
  };
}

export function startRealtime() {
  if (stopped) awaitingFirst = true;
  stopped = false;
  connect();
}

export function stopRealtime() {
  stopped = true;
  opened = false;
  clearTimeout(retryTimer);
  subs.clear();
  ws?.close(1000);
  ws = null;
}

export function reconnectRealtime() {
  if (stopped) return;
  clearTimeout(retryTimer);
  backoff = 500;
  opened = false;
  const sock = ws;
  ws = null;
  clearInterval(pingTimer);
  if (sock) {
    sock.onclose = null;
    sock.close(1000);
  }
  connect();
}

export function subscribe(
  topic: string,
  handler: Handler,
  opts: SubscribeOptions = {},
): () => void {
  const s: Subscription = { id: `s${++seq}`, topic, handler, ...opts };
  subs.set(s.id, s);
  if (ws?.readyState === WebSocket.OPEN) sendSub(s);
  else connect();
  return () => {
    if (subs.delete(s.id)) send({ op: "unsub", id: s.id });
  };
}

export function useSubscription<K extends keyof RealtimeTopics>(
  topic: K,
  handler: (type: string, data: RealtimeTopics[K]) => void,
  enabled = true,
) {
  const handle = useEffectEvent(handler);
  useEffect(() => {
    if (!enabled) return;
    return subscribe(topic, (type, data) => handle(type, data as RealtimeTopics[K]));
  }, [topic, enabled]);
}

export const tagKeys: Record<string, string[][]> = {
  Account: [["account"], ["passkeys"], ["sessions"], ["trusted-devices"]],
  "Web server": [
    ["webserver"],
    ["updates"],
    ["update-history"],
    ["config-versions"],
    ["webserver-resolver"],
    ["webserver-cache-zones"],
  ],
  Certificates: [["certificates"], ["certificate-settings"], ["certificate-chain"], ["sites"]],
  Containers: [["containers"], ["container-updates"], ["container-settings"]],
  Images: [["images"], ["disk-usage"], ["prune-preview"]],
  Networks: [["networks"]],
  Volumes: [["volumes"], ["disk-usage"]],
  Rootless: [["rootless"], ["nodes"]],
  "Private network": [["mesh"], ["mesh-peers"], ["host-interfaces"]],
  fail2ban: [["fail2ban"]],
  Panel: [["panel"], ["updates"], ["update-history"]],
  Outbound: [["outbound"]],
  Runtime: [["runtime"]],
  "OS updates": [["os-updates"], ["runtimes"], ["updates"], ["update-history"]],
  Updates: [["updates"], ["update-history"]],
  "Container runtimes": [
    ["runtimes"],
    ["nodes"],
    ["engine-configs"],
    ["system", "services"],
    ["updates"],
    ["update-history"],
  ],
  Host: [["system"], ["host-interfaces"], ["external-address"]],
  Vulnerabilities: [
    ["vulns"],
    ["vuln-advisories"],
    ["vuln-advisory"],
    ["vuln-responses"],
    ["vuln-response-settings"],
    ["vuln-ignores"],
    ["vuln-advisor"],
    ["vuln-images"],
    ["vuln-sources"],
  ],
  AI: [["ai"], ["vuln-advisor"]],
  Library: [["library-apps"], ["library-installs"], ["library-catalogs"], ["stacks"], ["sites"]],
  Stacks: [["stacks"], ["stack"], ["stack-versions"]],
  Apps: [["apps"], ["app-releases"], ["github-app"]],
  Terminal: [
    ["terminal-recordings"],
    ["terminal-settings"],
    ["terminal-users"],
    ["terminal-candidates"],
    ["ssh-users"],
    ["ssh-keys"],
  ],
  Files: [["files"], ["file-owners"]],
  Cron: [["cron"], ["cron-runs"], ["cron-run"]],
  Processes: [["processes"], ["process-files"]],
  Logs: [["log-storage"]],
  Disk: [["disk"], ["disk-dirs"], ["maint-settings"], ["cleanup-preview"], ["container-logs"]],
  Alerts: [["alerts"], ["notifications"]],
  Backups: [["backups"], ["backup-snapshots"], ["backup-runs"], ["backup-copies"]],
  PostgreSQL: [
    ["postgres"],
    ["updates"],
    ["update-history"],
    ["pg-pitr"],
    ["pg-databases"],
    ["pg-roles"],
    ["pg-dumps"],
    ["pg-settings"],
    ["pg-extensions"],
    ["pg-links"],
    ["pg-pooler"],
    ["pg-pools"],
    ["pg-replication"],
    ["pg-hba"],
    ["pg-config"],
  ],
  Configuration: [["config-versions"], ["sites"], ["webserver"]],
  "DNS credentials": [["dns-credentials"]],
  Firewall: [
    ["firewall"],
    ["firewall-exposure"],
    ["firewall-entries"],
    ["firewall-lists"],
    ["shield-ip"],
    ["shield-overview"],
  ],
  Nodes: [["nodes"], ["agent"], ["node-endpoint"]],
  Registries: [["registries"]],
  Shield: [["shield"], ["shield-autoban"], ["shield-overview"], ["config-versions"], ["sites"]],
  GeoIP: [["geoip"], ["shield"]],
  SSH: [
    ["ssh"],
    ["ssh-users"],
    ["ssh-keys"],
    ["firewall"],
    ["terminal-users"],
    ["terminal-candidates"],
  ],
  Sites: [
    ["sites"],
    ["config-versions"],
    ["firewall"],
    ["firewall-exposure"],
    ["shield"],
    ["files", "site-access"],
  ],
  Tokens: [["tokens"]],
  MCP: [["mcp-settings"], ["mcp-approvals"], ["mcp-windows"], ["oauth-grants"]],
};

export const jobKeys: Record<string, string[][]> = {
  maint: [["cleanup-preview"], ["disk"], ["disk-dirs"], ["container-logs"]],
  containers: [["images"], ["disk-usage"]],
  edge: [["webserver"], ["config-versions"], ["updates"], ["update-history"]],
  geoip: [["geoip"], ["shield"]],
  certificates: [["certificates"], ["sites"], ["config-versions"]],
  files: [["files"]],
  apps: [["apps"], ["app-releases"], ["sites"], ["config-versions"], ["containers"], ["images"]],
  backups: tagKeys.Backups!,
  egress: tagKeys.Outbound!,
  guard: tagKeys.Runtime!,
  fail2ban: tagKeys.fail2ban!,
  library: tagKeys.Library!,
  migrate: [
    ...tagKeys.Sites!,
    ...tagKeys.Certificates!,
    ...tagKeys.Shield!,
    ...tagKeys["DNS credentials"]!,
    ...tagKeys.Backups!,
    ...tagKeys.Apps!,
    ...tagKeys.PostgreSQL!,
    ...tagKeys.Registries!,
    ...tagKeys.Volumes!,
  ],
  host: tagKeys.Host!,
  osupdates: tagKeys["OS updates"]!,
  panel: tagKeys.Panel!,
  postgres: tagKeys.PostgreSQL!,
  rootless: tagKeys.Rootless!,
  runtimes: tagKeys["Container runtimes"]!,
  stacks: tagKeys.Stacks!,
  updates: [...tagKeys.Updates!, ["panel"], ["os-updates"]],
  components: [
    ...tagKeys.Updates!,
    ["update-history"],
    ...tagKeys.Runtime!,
    ...tagKeys.Vulnerabilities!,
  ],
  vulns: tagKeys.Vulnerabilities!,
};

function throttle(run: () => void, ms: number) {
  let timer: ReturnType<typeof setTimeout> | undefined;
  let last = 0;
  const fire = () => {
    clearTimeout(timer);
    timer = undefined;
    last = Date.now();
    run();
  };
  return {
    call(now: boolean) {
      const wait = last + ms - Date.now();
      if (now || wait <= 0) fire();
      else timer ??= setTimeout(fire, wait);
    },
    cancel: () => clearTimeout(timer),
  };
}

const OWN_WRITE_MS = 2_000;

function liveChanges(qc: QueryClient) {
  let atWrite = new WeakMap<Query, Promise<unknown> | undefined>();
  const stop = onWrite(() => {
    atWrite = new WeakMap();
    for (const q of qc.getQueryCache().getAll())
      if (q.state.fetchStatus === "fetching") atWrite.set(q, q.promise);
  });
  const fresh = (q: Query) =>
    q.state.fetchStatus === "fetching" && !!q.promise && q.promise !== atWrite.get(q);
  return {
    change(keys: string[][]) {
      const own = performance.now() - lastWrite() < OWN_WRITE_MS;
      void qc.invalidateQueries({
        predicate: (q) => keys.some((k) => partialMatchKey(q.queryKey, k)) && !(own && fresh(q)),
      });
    },
    stop,
  };
}

function invalidate(qc: QueryClient, keys: string[][] | undefined) {
  keys?.forEach((queryKey) => qc.invalidateQueries({ queryKey }));
}

export function useLiveInvalidate() {
  const qc = useQueryClient();
  const count = useStore(reconnects);
  const openedAt = useStore(firstOpen);
  useEffect(() => {
    if (count) void qc.invalidateQueries();
  }, [count, qc]);
  useEffect(() => {
    if (!openedAt) return;
    void qc.invalidateQueries({
      predicate: (q) =>
        q.state.dataUpdatedAt > 0 && q.state.dataUpdatedAt < openedAt - FIRST_OPEN_SLACK_MS,
    });
  }, [openedAt, qc]);
  useEffect(() => {
    const live = liveChanges(qc);
    const stop = subscribe("changes", (_, data) => {
      const change = data as RealtimeTopics["changes"];
      live.change([...(tagKeys[change.tag] ?? []), ["audit"]]);
    });
    return () => {
      stop();
      live.stop();
    };
  }, [qc]);
  useEffect(() => {
    const list = throttle(() => void qc.invalidateQueries({ queryKey: ["jobs"] }), JOBS_EVERY);
    const stop = subscribe("jobs", (_, data) => {
      const job = data as RealtimeTopics["jobs"];
      const finished = finishedStatuses.has(job.status);
      list.call(finished || job.status === "queued");
      if (finished) invalidate(qc, jobKeys[job.kind.split(".")[0]]);
    });
    return () => {
      stop();
      list.cancel();
    };
  }, [qc]);
}
