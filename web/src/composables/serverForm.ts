import { useState } from "react";

export function useServerForm<S, F>(
  source: S | undefined,
  toForm: (s: S | undefined) => F,
  same: (form: F, s: S) => boolean,
) {
  const [form, setForm] = useState(() => toForm(source));
  const [prev, setPrev] = useState(source);
  if (prev !== source) {
    setPrev(source);
    if (prev === undefined || same(form, prev)) setForm(toForm(source));
  }
  const reset = () => setForm(toForm(source));
  const dirty = source !== undefined && !same(form, source);
  return { form, setForm, reset, dirty };
}
