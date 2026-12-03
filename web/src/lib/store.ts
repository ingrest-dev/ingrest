import { useSyncExternalStore } from "react";

export interface Store<T> {
  get(): T;
  set(next: T | ((prev: T) => T)): void;
  subscribe(fn: () => void): () => void;
}

export function createStore<T>(initial: T): Store<T> {
  let value = initial;
  const listeners = new Set<() => void>();
  return {
    get: () => value,
    set(next) {
      const v = typeof next === "function" ? (next as (prev: T) => T)(value) : next;
      if (Object.is(v, value)) return;
      value = v;
      for (const fn of listeners) fn();
    },
    subscribe(fn) {
      listeners.add(fn);
      return () => listeners.delete(fn);
    },
  };
}

export function useStore<T>(store: Store<T>): T {
  return useSyncExternalStore(store.subscribe, store.get, store.get);
}

export function localStore<T extends string>(
  key: string,
  fallback: T,
  valid?: (v: string) => v is T,
): Store<T> {
  let initial = fallback;
  try {
    const saved = localStorage.getItem(key);
    if (saved !== null && (!valid || valid(saved))) initial = saved as T;
  } catch {
    initial = fallback;
  }
  const store = createStore<T>(initial);
  store.subscribe(() => {
    try {
      localStorage.setItem(key, store.get());
    } catch {
      return;
    }
  });
  return store;
}
