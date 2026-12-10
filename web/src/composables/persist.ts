import { hashKey, type QueryKey } from "@tanstack/react-query";
import { queryClient } from "@/queryClient";

declare const __BUILD_ID__: string;

const STORAGE_KEY = "ingrest.cache";
const MAX_AGE = 24 * 60 * 60 * 1000;
const PERSISTED: QueryKey[] = [["nodes", "local"], ["account"]];
const hashes = new Set(PERSISTED.map((k) => hashKey(k)));

type Entry = { key: QueryKey; data: unknown; at: number };
type Stored = { build: string; entries: Entry[] };

function read(): Stored | null {
  try {
    const raw = localStorage.getItem(STORAGE_KEY);
    return raw ? (JSON.parse(raw) as Stored) : null;
  } catch {
    return null;
  }
}

export function clearPersisted() {
  for (const queryKey of PERSISTED) queryClient.removeQueries({ queryKey, exact: true });
  try {
    localStorage.removeItem(STORAGE_KEY);
  } catch {
    return;
  }
}

let timer: ReturnType<typeof setTimeout> | undefined;

function save() {
  clearTimeout(timer);
  timer = setTimeout(() => {
    const entries: Entry[] = [];
    for (const key of PERSISTED) {
      const q = queryClient.getQueryCache().find({ queryKey: key, exact: true });
      if (q?.state.status === "success")
        entries.push({ key, data: q.state.data, at: q.state.dataUpdatedAt });
    }
    try {
      localStorage.setItem(
        STORAGE_KEY,
        JSON.stringify({ build: __BUILD_ID__, entries } satisfies Stored),
      );
    } catch {
      return;
    }
  }, 300);
}

export function restorePersisted() {
  const stored = read();
  if (stored && stored.build === __BUILD_ID__) {
    const now = Date.now();
    for (const e of stored.entries) {
      if (hashes.has(hashKey(e.key)) && now - e.at < MAX_AGE)
        queryClient.setQueryData(e.key, e.data, { updatedAt: e.at });
    }
  } else if (stored) {
    clearPersisted();
  }
  queryClient.getQueryCache().subscribe((event) => {
    if (
      event.type === "updated" &&
      event.action.type === "success" &&
      hashes.has(event.query.queryHash)
    )
      save();
  });
}

export function forgetLegacy() {
  try {
    for (const key of Object.keys(localStorage)) {
      if (key.startsWith("ingrest.pg-history.")) localStorage.removeItem(key);
    }
  } catch {
    return;
  }
}
