import { useQuery } from "@tanstack/react-query";
import type { PanelAccessView } from "@/api/gen";
import { LOCAL_NODE, useNode } from "@/composables/node";
import { queries } from "@/queries";

type Where = { origin: string; hostname: string };

export function publicOrigin(
  access?: Pick<PanelAccessView, "public" | "public_url" | "public_listening">,
  where: Where = location,
): string | null {
  const p = access?.public;
  if (!p?.enabled) return where.origin;
  if (access?.public_url) return access.public_url.replace(/\/+$/, "");
  if (!access?.public_listening) return where.origin;
  return p.interfaces?.length ? null : `https://${where.hostname}:${p.port}`;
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
  return origin === null ? null : origin + hookPrefix(node);
}
