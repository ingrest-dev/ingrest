import { useState } from "react";
import { fieldErrors, notifyError, notifySuccess } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";

const same = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b);
const clone = <T>(v: T): T => structuredClone(v);

export function mergeServer<T extends object>(form: T, server: T, prev: T | undefined): T {
  const next = { ...form };
  for (const k of Object.keys(server) as (keyof T)[]) {
    if (!prev || same(form[k], prev[k])) next[k] = clone(server[k]);
  }
  return next;
}

export function sectionDirty<T extends object>(form: T, server: T | undefined, keys: (keyof T)[]) {
  return !!server && keys.some((k) => !same(form[k], server[k]));
}

export function useSections<T extends object>(
  server: T | undefined,
  blank: () => T,
  put: (body: T) => Promise<unknown>,
  saved: string,
) {
  const [form, setForm] = useState<T>(() =>
    server ? mergeServer(blank(), server, undefined) : blank(),
  );
  const [seen, setSeen] = useState(server);
  if (seen !== server) {
    setSeen(server);
    if (server) setForm(mergeServer(form, server, seen));
  }
  const [busy, setBusy] = useState("");
  const [errors, setErrors] = useState<Record<string, string>>({});

  function set<K extends keyof T>(key: K, value: T[K]) {
    setForm((f) => ({ ...f, [key]: value }));
  }
  function dirty(keys: (keyof T)[]) {
    return sectionDirty(form, server, keys);
  }
  function reset(keys: (keyof T)[]) {
    if (!server) return;
    setForm((f) => {
      const next = { ...f };
      for (const k of keys) next[k] = clone(server[k]);
      return next;
    });
  }
  async function save(name: string, keys: (keyof T)[]) {
    if (!server) return;
    const body = clone(server);
    for (const k of keys) body[k] = clone(form[k]);
    setBusy(name);
    setErrors({});
    try {
      await withSudo(() => put(body));
      notifySuccess(saved);
    } catch (err) {
      const fe = fieldErrors(err);
      setErrors(fe.fields);
      if (fe.message || !Object.keys(fe.fields).length) notifyError(err);
    } finally {
      setBusy("");
    }
  }
  return { form, setForm, set, busy, errors, dirty, reset, save };
}
