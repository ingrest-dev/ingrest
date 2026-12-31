import { useQuery } from "@tanstack/react-query";
import { getNode } from "@/api/gen";
import { createStore, useStore } from "@/lib/store";

const STORAGE_KEY = "ingrest.node";
export const LOCAL_NODE = "local";
export const NODE_HEADER = "X-Ingrest-Node";

function load() {
  try {
    return localStorage.getItem(STORAGE_KEY) || LOCAL_NODE;
  } catch {
    return LOCAL_NODE;
  }
}

export const currentNode = createStore(load());

export function useNode() {
  return useStore(currentNode);
}

export function setCurrentNode(id: string) {
  currentNode.set(id);
  try {
    if (id === LOCAL_NODE) localStorage.removeItem(STORAGE_KEY);
    else localStorage.setItem(STORAGE_KEY, id);
  } catch {
    return;
  }
}

export function isRemote() {
  return currentNode.get() !== LOCAL_NODE;
}

export function atNode() {
  return { headers: { [NODE_HEADER]: currentNode.get() } };
}

export function whileOn<T>(node: string, work: Promise<T>): Promise<T> {
  return new Promise((resolve, reject) => {
    work.then(
      (value) => {
        if (currentNode.get() === node) resolve(value);
      },
      (err: unknown) => {
        if (currentNode.get() === node) reject(err);
      },
    );
  });
}

export function withNode(url: string) {
  if (!isRemote()) return url;
  return `${url}${url.includes("?") ? "&" : "?"}node=${encodeURIComponent(currentNode.get())}`;
}

export function useCurrentNode(enabled = true) {
  return useQuery({
    queryKey: ["nodes", "local"],
    queryFn: async () => (await getNode({ path: { id: LOCAL_NODE } })).data,
    staleTime: 60_000,
    enabled,
  });
}

export function nodeLabel(n?: { name: string; remote?: boolean; host?: { hostname?: string } }) {
  if (!n) return "";
  if (n.remote || n.name !== LOCAL_NODE) return n.name;
  return n.host?.hostname || n.name;
}
