import { ApiError, isNetworkError } from "@/api/http";
import { reportUiError } from "@/api/gen";
import { LOCAL_NODE, NODE_HEADER } from "@/composables/node";
import { isStaleChunk } from "@/composables/navigation";
import { session } from "@/session";

declare const __BUILD_ID__: string;

const MAX_PER_TAB = 10;
const ignored = /ResizeObserver loop|^Script error\.?$|AbortError|The operation was aborted/i;
const foreign = /(chrome|moz|safari(-web)?)-extension:\/\//;

const sent = new Set<string>();
let routeOf = () => location.pathname;

export function setCrashRoute(fn: () => string) {
  routeOf = fn;
}

function causes(err: unknown): string[] {
  const out: string[] = [];
  let cur: unknown = err;
  for (let i = 0; cur && i < 5; i++) {
    out.push(cur instanceof Error ? (cur.stack ?? headline(cur)) : headline(cur));
    cur = cur instanceof Error ? cur.cause : undefined;
  }
  return out;
}

function headline(err: unknown) {
  if (err instanceof Error) return `${err.name}: ${err.message}`;
  if (typeof err === "string") return err;
  try {
    return JSON.stringify(err) ?? String(err);
  } catch {
    return Object.prototype.toString.call(err);
  }
}

export function reportable(err: unknown) {
  if (err == null || err instanceof ApiError || isNetworkError(err) || isStaleChunk(err))
    return false;
  if (err instanceof DOMException && err.name === "AbortError") return false;
  const text = headline(err);
  if (ignored.test(text)) return false;
  const stack = err instanceof Error ? (err.stack ?? "") : "";
  return !foreign.test(stack);
}

export function reportLines(err: unknown, extra: string[] = []) {
  return [
    `Build: ${__BUILD_ID__}`,
    ...extra,
    "",
    ...causes(err).map((c, i) => (i ? `Caused by: ${c}` : c)),
  ];
}

export function crashBody(err: unknown, componentStack = "") {
  const strip = (s: string) => s.replaceAll(location.origin, "");
  const parts = reportLines(err);
  if (componentStack.trim()) parts.push("", "Component stack:", componentStack.trim());
  return {
    message: strip(headline(err)).slice(0, 4000),
    stack: strip(parts.join("\n")).slice(0, 12000),
    route: routeOf().slice(0, 200),
  };
}

export function reportCrash(err: unknown, componentStack = "") {
  if (!session().authenticated || !reportable(err)) return;
  const body = crashBody(err, componentStack);
  const key = `${body.message}\n${body.route}`;
  if (sent.has(key) || sent.size >= MAX_PER_TAB) return;
  sent.add(key);
  void reportUiError({ body, headers: { [NODE_HEADER]: LOCAL_NODE } }).catch(() => undefined);
}

export function watchCrashes(target: Window = window) {
  target.addEventListener("error", (e) => {
    reportCrash(e.error ?? e.message);
  });
  target.addEventListener("unhandledrejection", (e) => {
    reportCrash(e.reason);
  });
}

export function forgetSentCrashes() {
  sent.clear();
}
