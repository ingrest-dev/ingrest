import { useEffect, useRef, useState } from "react";
import type { FetchQueryOptions } from "@tanstack/react-query";
import { useRouterState } from "@tanstack/react-router";
import { shownLocation } from "@/lib/nav";
import { createStore, useStore } from "@/lib/store";
import { queryClient } from "@/queryClient";

export const loading = createStore(false);

const SETTLE_MAX = 3000;
const HOLD_MAX = 600;
export const DIM_DELAY = 120;
const STALE_KEY = "ingrest.stale-chunk";

type PageEntry = "dimmed" | "plain";

export function usePageTransition() {
  const path = useRouterState({
    select: (s) => s.matches.at(-1)?.pathname ?? s.location.pathname,
  });
  const pending = useRouterState({ select: (s) => shownLocation(s) !== s.location });
  const [dim, setDim] = useState(false);
  useEffect(() => {
    if (!pending) return;
    const timer = setTimeout(() => setDim(true), DIM_DELAY);
    return () => {
      clearTimeout(timer);
      setDim(false);
    };
  }, [pending]);
  const dimmed = pending && dim;
  const [shown, setShown] = useState({ path, entry: "plain" as PageEntry, wasDimmed: false });
  if (shown.path !== path) {
    setShown({ path, entry: shown.wasDimmed ? "dimmed" : "plain", wasDimmed: false });
  } else if (dimmed && !shown.wasDimmed) {
    setShown({ ...shown, wasDimmed: true });
  }
  return { path, dim: dimmed, entry: shown.path === path ? shown.entry : "plain" };
}

export function useLoading() {
  return useStore(loading);
}

export function hold(opts: { queryKey: readonly unknown[] }[]) {
  if (!opts.length) return;
  const all = Promise.all(opts.map((o) => queryClient.prefetchQuery(o as FetchQueryOptions)));
  return Promise.race([all, new Promise((r) => setTimeout(r, HOLD_MAX))]);
}

export function loginTarget(next: unknown): string {
  return typeof next === "string" && /^\/(?![/\\])/.test(next) ? next : "/";
}

function firstLoads() {
  return queryClient
    .getQueryCache()
    .getAll()
    .filter(
      (q) =>
        q.state.status === "pending" &&
        q.state.fetchStatus === "fetching" &&
        q.getObserversCount() > 0,
    ).length;
}

let navigation = 0;

export function startNavigation() {
  navigation++;
  loading.set(true);
}

export function settle() {
  const my = navigation;
  void waitLoads(SETTLE_MAX).then(() => {
    if (my === navigation) loading.set(false);
  });
}

export function isStaleChunk(err: unknown) {
  return (
    err instanceof TypeError &&
    /dynamically imported module|module script failed/i.test(err.message)
  );
}

export function reloadStaleChunk(err: unknown, path: string) {
  if (!isStaleChunk(err) || sessionStorage.getItem(STALE_KEY) === path) return false;
  sessionStorage.setItem(STALE_KEY, path);
  location.assign(path);
  return true;
}

const tick = (ms: number) => new Promise((r) => setTimeout(r, ms));

async function waitLoads(max: number) {
  const started = Date.now();
  await tick(30);
  while (firstLoads() > 0 && Date.now() - started < max) await tick(50);
}

export interface Held<T> {
  shown: T;
  pending: T | undefined;
  dim: boolean;
}

export function useHeld<T>(source: T): Held<T> {
  const [shown, setShown] = useState(source);
  const [pending, setPending] = useState<T>();
  const [dim, setDim] = useState(false);
  const token = useRef(0);
  useEffect(() => {
    const my = ++token.current;
    if (source === shown) {
      setPending(undefined);
      setDim(false);
      return;
    }
    setPending(source);
    const timer = setTimeout(() => setDim(true), DIM_DELAY);
    void waitLoads(HOLD_MAX).then(() => {
      if (my !== token.current) return;
      setShown(source);
      setPending(undefined);
      setDim(false);
    });
    return () => clearTimeout(timer);
  }, [source, shown]);
  return { shown, pending, dim };
}

export function useHeldQuery(placeholder: boolean) {
  const [dim, setDim] = useState(false);
  const [expired, setExpired] = useState(false);
  useEffect(() => {
    setDim(false);
    setExpired(false);
    if (!placeholder) return;
    const a = setTimeout(() => setDim(true), DIM_DELAY);
    const b = setTimeout(() => {
      setDim(false);
      setExpired(true);
    }, HOLD_MAX);
    return () => {
      clearTimeout(a);
      clearTimeout(b);
    };
  }, [placeholder]);
  return { dim, expired };
}
