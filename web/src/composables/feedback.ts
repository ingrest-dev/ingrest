import { toast } from "@/components/ui/toast";
import { ApiError, errorMessage, isNetworkError } from "@/api/http";
import { isSudoCanceled } from "@/composables/sudo";
import { writeClipboard } from "@/lib/clipboard";
import { i18n, t } from "@/i18n";

export function describeError(err: unknown): string {
  if (isSudoCanceled(err)) return "";
  if (isNetworkError(err)) return t("errors.network");
  if (err instanceof ApiError && err.code) {
    const key = `auth.errors.${err.code}`;
    if (i18n.exists(key)) return t(key as never);
  }
  return errorMessage(err) || t("errors.generic");
}

export function notifyError(err: unknown, subject?: string) {
  if (isSudoCanceled(err)) return;
  toast.add({
    type: "error",
    title: subject ? `${subject}: ${describeError(err)}` : describeError(err),
  });
}

export function notifyWarning(message: string, timeout?: number) {
  toast.add({ type: "warning", title: message, timeout });
}

export function notifyInfo(message: string) {
  toast.add({ type: "info", title: message });
}

export function notifyAction(message: string, action: { label: string; onClick: () => void }) {
  toast.add({
    type: "success",
    title: message,
    actionProps: { children: action.label, onClick: action.onClick },
  });
}

export type CheckOutcome = { ok: boolean; title: string; description?: string };

export async function notifyCheck<T>(
  run: Promise<T>,
  loading: string,
  outcome: (value: T) => CheckOutcome,
): Promise<T | undefined> {
  const id = toast.add({ type: "loading", title: loading, timeout: 0 });
  try {
    const value = await run;
    const o = outcome(value);
    toast.update(id, {
      type: o.ok ? "success" : "error",
      title: o.title,
      description: o.description,
      timeout: o.ok ? 5000 : 10000,
    });
    return value;
  } catch (err) {
    if (isSudoCanceled(err)) toast.close(id);
    else toast.update(id, { type: "error", title: describeError(err), timeout: 10000 });
    return undefined;
  }
}

export function notifySuccess(message: string) {
  toast.add({ type: "success", title: message });
}

export async function writeText(text: string) {
  try {
    await writeClipboard(text);
    return true;
  } catch {
    toast.add({ type: "error", title: t("common.copyFailed") });
    return false;
  }
}

export async function copyText(text: string) {
  if (await writeText(text)) toast.add({ type: "success", title: t("common.copied") });
}

export interface FieldErrors {
  message: string;
  fields: Record<string, string>;
}

export function fieldErrors(err: unknown, prefix: string | RegExp = "body."): FieldErrors {
  const fields: Record<string, string> = {};
  if (err instanceof ApiError) {
    for (const e of err.problem.errors ?? []) {
      const loc = (e.location ?? "").replace(prefix, "");
      if (loc) fields[loc] = e.message ?? "";
    }
  }
  return { message: Object.keys(fields).length ? "" : describeError(err), fields };
}

export function formErrors(
  err: unknown,
  known: string[],
  prefix: string | RegExp = "body.",
): FieldErrors {
  const fe = fieldErrors(err, prefix);
  const fields: Record<string, string> = {};
  const rest: string[] = [];
  for (const [loc, msg] of Object.entries(fe.fields)) {
    const key = known.find((k) => loc === k || loc.startsWith(`${k}[`) || loc.startsWith(`${k}.`));
    if (key) fields[key] ??= msg;
    else rest.push(msg);
  }
  return { fields, message: fe.message || rest.join("; ") };
}
