import { useQuery } from "@tanstack/react-query";
import type { PanelAccessView } from "@/api/gen";
import { LOCAL_NODE, useNode } from "@/composables/node";
import { queries } from "@/queries";

type Where = { origin: string; hostname: string };

export function publicOrigin(
  access?: Pick<PanelAccessView, "public" | "public_url">,
  where: Where = location,
): string {
  const p = access?.public;
  if (!p?.enabled) return where.origin;
  const url =
    access?.public_url ||
    (p.interfaces?.length ? where.origin : `https://${where.hostname}:${p.port}`);
  return url.replace(/\/+$/, "");
}

function hookPrefix(node: string): string {
  return node === LOCAL_NODE ? "" : `/hooks/node/${encodeURIComponent(node)}`;
}

export function usePublicOrigin() {
  const access = useQuery(queries.controllerAccess());
  return publicOrigin(access.data);
}

export function useHookBase() {
  const origin = usePublicOrigin();
  const node = useNode();
  return origin + hookPrefix(node);
}
