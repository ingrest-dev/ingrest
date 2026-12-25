import { useQuery } from "@tanstack/react-query";
import { suggestedAddress } from "@/components/settings/externalAddress";
import { useNode } from "@/composables/node";
import { useNodes } from "@/composables/nodeSwitch";
import { queries } from "@/queries";

export function useExternalAddress() {
  const view = useQuery(queries.externalAddress()).data;
  const id = useNode();
  const connectsFrom = useNodes().data?.find((n) => n.id === id)?.address;
  return { view, suggested: suggestedAddress(view, connectsFrom) };
}
