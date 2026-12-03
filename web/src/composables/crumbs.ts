import { useEffect } from "react";
import { createStore, useStore } from "@/lib/store";

const crumbs = createStore<string[]>([]);

export function useCrumbList() {
  return useStore(crumbs);
}

export function useCrumbs(list: (string | undefined)[]) {
  const key = JSON.stringify(list);
  useEffect(() => {
    crumbs.set(JSON.parse(key).filter((c: string | null) => !!c));
    return () => crumbs.set([]);
  }, [key]);
}
