import { useEffect } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { rememberNodes, type NodeCompat } from "@/api/compat";
import { listNodes } from "@/api/gen";
import {
  currentNode,
  LOCAL_NODE,
  nodeLabel,
  setCurrentNode,
  useCurrentNode,
  useNode,
} from "@/composables/node";
import { reconnectRealtime } from "@/composables/realtime";
import { useRoute, useRouter } from "@/lib/nav";

export function useNodes(refetchInterval = 30_000) {
  return useQuery({
    queryKey: ["nodes"],
    queryFn: async () => {
      const items = (await listNodes()).data.items;
      rememberNodes(items);
      return items;
    },
    refetchInterval,
  });
}

export function useSwitchNode() {
  const qc = useQueryClient();
  const router = useRouter();
  const route = useRoute();
  return async (id: string, to?: string) => {
    if (id === currentNode.get() && !to) return;
    const target = to ?? (Object.keys(route.params).length ? "/" : route.path);
    if (target !== route.path) await router.replace({ path: target });
    setCurrentNode(id);
    reconnectRealtime();
    await qc.resetQueries();
  };
}

export function useNodeTitle() {
  const id = useNode();
  const nodes = useNodes();
  const node = useCurrentNode();
  const current = nodes.data?.find((n) => n.id === id);
  return current ? nodeLabel(current) : nodeLabel(node.data);
}

const DEFAULT_TITLE = "Ingrest";

export function usePanelTitle() {
  const nodes = useNodes();
  const name = nodeLabel(nodes.data?.find((n) => n.id === LOCAL_NODE));
  useEffect(() => {
    document.title = name || DEFAULT_TITLE;
    return () => {
      document.title = DEFAULT_TITLE;
    };
  }, [name]);
}

export function useNodeCompat(): { compat: NodeCompat; version: string } {
  const id = useNode();
  const nodes = useNodes();
  const n = id === LOCAL_NODE ? undefined : nodes.data?.find((x) => x.id === id);
  return { compat: n?.compat ?? "", version: n?.version ?? "" };
}
