import { useEffect, useEffectEvent } from "react";
import type { NodeItem } from "@/api/gen";
import { useSwitchNode } from "@/composables/nodeSwitch";
import { useRoute, useRouter } from "@/lib/nav";

export function useNodeQuery(nodes: NodeItem[] | undefined) {
  const route = useRoute();
  const router = useRouter();
  const switchNode = useSwitchNode();
  const wanted = route.query.node;
  const open = useEffectEvent((items: NodeItem[]) => {
    if (items.some((n) => n.id === wanted && n.online)) void switchNode(wanted, "/");
    else void router.patch({ node: undefined });
  });
  useEffect(() => {
    if (wanted !== undefined && nodes) open(nodes);
  }, [wanted, nodes]);
}
