import { currentNode, LOCAL_NODE, NODE_HEADER, whileOn } from "@/composables/node";
import { adaptRequest, adaptResponse } from "./compat";
import { sign } from "./csrf";
import { mergeHeaders } from "./gen/client";
import { client } from "./gen/client.gen";
import { confirmLinkedPaths, linkedPathsOf } from "@/composables/linkedPath";
import { requestSudo } from "@/composables/sudo";

export interface Problem {
  status: number;
  title?: string;
  detail?: string;
  code?: string;
  errors?: { message?: string; location?: string }[];
}

export class ApiError extends Error {
  readonly status: number;
  readonly code: string;
  readonly problem: Problem;
  readonly sudoAsked: boolean;

  constructor(problem: Problem, sudoAsked = false) {
    super(problem.detail || problem.title || `HTTP ${problem.status}`);
    this.status = problem.status;
    this.code = problem.code ?? "";
    this.problem = problem;
    this.sudoAsked = sudoAsked;
  }
}

const unsafe = new Set(["POST", "PUT", "PATCH", "DELETE"]);

client.setConfig({ baseUrl: "/api/v1", credentials: "same-origin", throwOnError: true });

const CONTROLLER_ONLY =
  /^\/(auth|account|tokens|oauth|nodes|agent|mcp|replication|pair|summary)(\/|$)/;

type Bound = { boundNode?: string };

for (const method of ["get", "post", "put", "patch", "delete"] as const) {
  const send = client[method] as (options: Parameters<typeof client.get>[0]) => Promise<unknown>;
  client[method] = ((options: Parameters<typeof client.get>[0]) => {
    if (CONTROLLER_ONLY.test(options.url) || mergeHeaders(options.headers).has(NODE_HEADER))
      return send(options);
    const boundNode = currentNode.get();
    return whileOn(boundNode, send({ ...options, boundNode } as typeof options));
  }) as typeof client.get;
}

function leftNode(opts: Bound) {
  return opts.boundNode !== undefined && opts.boundNode !== currentNode.get();
}

client.interceptors.request.use(async (req, opts) => {
  sign(req.headers);
  const node = (opts as Bound).boundNode ?? currentNode.get();
  if (node !== LOCAL_NODE && !req.headers.has(NODE_HEADER)) req.headers.set(NODE_HEADER, node);
  const request = await adaptRequest(req, req.headers.get(NODE_HEADER));
  if (unsafe.has(request.method)) retries.set(request, request.clone());
  return request;
});

const retries = new WeakMap<Request, Request>();
const confirmed = new WeakSet<Request>();

async function sudoRequired(response: Response) {
  if (response.status !== 403) return false;
  const body = await response
    .clone()
    .json()
    .catch(() => null);
  return body?.code === "sudo_required";
}

async function linkedPathsIn(response: Response) {
  if (response.status !== 409) return [];
  return linkedPathsOf(
    await response
      .clone()
      .json()
      .catch(() => null),
  );
}

client.interceptors.response.use(async (response, request, opts) => {
  const again = retries.get(request);
  retries.delete(request);
  if (!again || leftNode(opts as Bound)) return response;
  const send = opts.fetch ?? fetch;
  let last = response;
  if (await sudoRequired(last)) {
    await requestSudo();
    sign(again.headers);
    confirmed.add(request);
    last = await send(again.clone());
  }
  const paths = await linkedPathsIn(last);
  if (!paths.length || leftNode(opts as Bound)) return last;
  const node = again.headers.get(NODE_HEADER) ?? LOCAL_NODE;
  if (!(await confirmLinkedPaths(node, paths))) return last;
  const url = new URL(again.url);
  for (const path of paths) url.searchParams.append("real_path", path);
  const body = await again.blob();
  return send(
    new Request(url, {
      method: again.method,
      headers: again.headers,
      credentials: again.credentials,
      signal: again.signal,
      body: body.size ? body : null,
    }),
  );
});

let wroteAt = -Infinity;
const writeListeners = new Set<() => void>();

export function lastWrite() {
  return wroteAt;
}

export function onWrite(listener: () => void) {
  writeListeners.add(listener);
  return () => {
    writeListeners.delete(listener);
  };
}

client.interceptors.response.use((response, request) => {
  if (response.ok && unsafe.has(request.method)) {
    wroteAt = performance.now();
    writeListeners.forEach((l) => l());
  }
  return response;
});

client.interceptors.response.use(adaptResponse);

client.interceptors.error.use((error, response, request) => {
  if (error instanceof Error) return error;
  const body = error && typeof error === "object" ? (error as Partial<Problem>) : {};
  if (body.code === "node_not_found") window.dispatchEvent(new CustomEvent("ingrest:node-gone"));
  return new ApiError(
    { ...body, status: body.status ?? response?.status ?? 0 },
    !!request && confirmed.has(request),
  );
});

export function isNetworkError(err: unknown) {
  return err instanceof TypeError && /fetch|network|load failed/i.test(err.message);
}

export function errorMessage(err: unknown): string {
  if (err instanceof ApiError) {
    const details =
      err.problem.errors?.map((e) => e.message).filter((m) => m && !err.message.includes(m)) ?? [];
    return details.length ? `${err.message}: ${details.join("; ")}` : err.message;
  }
  return err instanceof Error ? err.message : String(err);
}
