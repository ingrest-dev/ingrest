import { useState } from "react";

export function useColumns<K extends string>(
  key: string,
  all: readonly K[],
  hidden: readonly K[] = [],
) {
  const storageKey = `ingrest.columns.${key}`;
  const defaults = () => all.filter((k) => !hidden.includes(k));
  const [visible, setVisible] = useState<K[]>(() => {
    try {
      const raw = localStorage.getItem(storageKey);
      if (raw) {
        const saved = JSON.parse(raw) as string[];
        return all.filter((k) => saved.includes(k));
      }
    } catch {
      return defaults();
    }
    return defaults();
  });
  const save = (v: K[]) => {
    setVisible(v);
    try {
      localStorage.setItem(storageKey, JSON.stringify(v));
    } catch {
      return;
    }
  };
  const shown = (k: K) => visible.includes(k);
  const toggle = (k: K, on: boolean) =>
    save(all.filter((c) => (c === k ? on : visible.includes(c))));
  const reset = () => save(defaults());
  return { visible, shown, toggle, reset };
}
