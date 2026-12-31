import { ApiError } from "@/api/http";
import { currentNode, whileOn } from "@/composables/node";
import { createStore } from "@/lib/store";

interface Pending {
  promise: Promise<void>;
  resolve: () => void;
  reject: (err: unknown) => void;
}

export const sudoOpen = createStore(false);

let pending: Pending | null = null;

export function requestSudo(): Promise<void> {
  if (pending) return pending.promise;
  sudoOpen.set(true);
  let resolve!: () => void;
  let reject!: (err: unknown) => void;
  const promise = new Promise<void>((yes, no) => {
    resolve = yes;
    reject = no;
  });
  pending = { promise, resolve, reject };
  return promise;
}

export function isSudoCanceled(err: unknown) {
  return err instanceof Error && err.message === "sudo canceled";
}

export function needsSudo(err: unknown) {
  return isSudoCanceled(err) || (err instanceof ApiError && err.code === "sudo_required");
}

export function sudoDone(ok: boolean) {
  sudoOpen.set(false);
  const p = pending;
  pending = null;
  if (!p) return;
  if (ok) p.resolve();
  else p.reject(new Error("sudo canceled"));
}

export async function withSudo<T>(fn: () => Promise<T>): Promise<T> {
  const node = currentNode.get();
  try {
    return await fn();
  } catch (err) {
    if (err instanceof ApiError && err.code === "sudo_required" && !err.sudoAsked) {
      await whileOn(node, requestSudo());
      return fn().catch((again: unknown) => {
        throw again instanceof ApiError && again.code === "sudo_required"
          ? new ApiError(again.problem, true)
          : again;
      });
    }
    throw err;
  }
}
