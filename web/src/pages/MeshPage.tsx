import { useTranslation } from "react-i18next";
import { ShieldPlus } from "lucide-react";
import { useQuery } from "@tanstack/react-query";
import { type HostInterface, type MeshClient } from "@/api/gen";
import EmptyRow from "@/components/EmptyRow";
import ListCard from "@/components/ListCard";
import KpiStrip from "@/components/KpiStrip";
import PageHeader from "@/components/PageHeader";
import StatusDot from "@/components/StatusDot";
import { ErrorAlert } from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import { LinkButton } from "@/components/kit/link-button";
import StatusBadge from "@/components/StatusBadge";
import { TextButton } from "@/components/kit/text-button";
import { Skeleton } from "@/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { formatRelative } from "@/composables/datetime";
import { copyText, describeError } from "@/composables/feedback";
import { queries } from "@/queries";

type Props = Record<string, never>;
export default function MeshPage(_props: Props) {
  const { t } = useTranslation();
  const status = useQuery({
    ...queries.mesh(),
    refetchInterval: 15_000,
  });
  const peers = useQuery({
    ...queries.meshPeers(),
    refetchInterval: 30_000,
  });
  const ifaces = status.data?.interfaces ?? [];
  const clients = status.data?.clients ?? [];
  const access = useQuery(queries.panelAccess());
  const panelIfaces = access.data?.listen?.interfaces ?? [];
  const meshOnly =
    panelIfaces.length > 0 &&
    panelIfaces.every((n) => access.data?.host_interfaces.some((i) => i.name === n && i.kind));
  const peerItems = peers.data ?? [];
  const kpis = (() => {
    const up = ifaces.filter((i) => i.up && i.addresses.length).length;
    const online = peerItems.filter((p) => p.online).length;
    return [
      {
        label: t("mesh.kpi.interfaces"),
        value: ifaces.length,
        sub: t("mesh.kpi.up", { n: up }),
      },
      {
        label: t("mesh.kpi.peers"),
        value: peerItems.length,
        sub: t("mesh.kpi.online", { n: online }),
        tone: peerItems.length && !online ? ("warning" as const) : undefined,
      },
      {
        label: t("mesh.kpi.panel"),
        value: meshOnly ? t("mesh.panel.meshOnly") : t("mesh.panel.public"),
        sub: panelIfaces.join(", "),
        tone: meshOnly ? ("success" as const) : undefined,
      },
    ];
  })();
  const kindLabel: Record<string, string> = {
    tailscale: "Tailscale",
    netbird: "NetBird",
    wireguard: "WireGuard",
  };
  function clientText(c: MeshClient) {
    return [[kindLabel[c.kind], c.version].filter(Boolean).join(" "), c.state, c.name]
      .filter(Boolean)
      .join(" · ");
  }
  function ifaceTone(i: HostInterface) {
    return i.up && i.addresses.length ? "ok" : "off";
  }
  return (
    <>
      <PageHeader title={t("mesh.title")} subtitle={t("mesh.subtitle")} />
      {status.isError ? <ErrorAlert>{describeError(status.error)}</ErrorAlert> : null}
      {clients
        .filter((c) => c.error)
        .map((c) => (
          <ErrorAlert key={c.kind}>
            {kindLabel[c.kind] ?? c.kind}
            {": "}
            {c.error}
          </ErrorAlert>
        ))}
      {status.data ? <KpiStrip items={kpis} /> : null}
      <ListCard
        title={t("mesh.interfaces")}
        description={t("mesh.interfacesHint")}
        action={
          clients.length ? (
            <>
              {clients.map((c) => (
                <Badge
                  key={c.kind}
                  variant={c.error ? "danger" : "secondary"}
                  title={clientText(c)}
                  className="max-w-full"
                >
                  <span className="truncate">{clientText(c)}</span>
                </Badge>
              ))}
            </>
          ) : undefined
        }
      >
        {status.isPending ? (
          <div className="p-4">
            <Skeleton className="h-10" />
          </div>
        ) : !ifaces.length ? (
          <EmptyRow>{t("mesh.emptyHint")}</EmptyRow>
        ) : (
          <div className="divide-y">
            {ifaces.map((i) => (
              <div
                key={i.name}
                className="flex flex-wrap items-center gap-x-4 gap-y-1 py-2.5 pr-2.5 pl-4"
              >
                <span className="flex w-40 items-center gap-2.5 font-mono font-medium">
                  <StatusDot tone={ifaceTone(i)} />
                  {i.name}
                </span>
                <span className="w-28">
                  {kindLabel[i.kind]}
                  {!i.up ? (
                    <span className="text-muted-foreground">
                      {" · "}
                      {t("mesh.down")}
                    </span>
                  ) : null}
                </span>
                <span className="text-muted-foreground min-w-0 flex-1 font-mono text-xs">
                  {!i.addresses.length ? (
                    <span className="font-sans">{t("mesh.noAddresses")}</span>
                  ) : null}
                  {i.addresses.map((a) => a.address).join(", ")}
                </span>
                <LinkButton
                  variant="outline"
                  size="sm"
                  className="ml-auto"
                  to={{
                    path: "/firewall",
                    query: {
                      iface: i.name,
                    },
                  }}
                >
                  <ShieldPlus />
                  {t("mesh.allowInbound")}
                </LinkButton>
              </div>
            ))}
          </div>
        )}
      </ListCard>
      {ifaces.length ? (
        <p className="text-muted-foreground -mt-4 px-1 text-sm">{t("mesh.privateSitesHint")}</p>
      ) : null}
      <ListCard title={t("mesh.peers")} description={t("mesh.peersHint")}>
        {peers.isError ? (
          <ErrorAlert className="m-4 w-auto">{describeError(peers.error)}</ErrorAlert>
        ) : peers.isPending ? (
          <div className="p-4">
            <Skeleton className="h-10" />
          </div>
        ) : !peerItems.length ? (
          <EmptyRow>{t("mesh.noPeers")}</EmptyRow>
        ) : (
          <div className="overflow-x-auto">
            <Table className="min-w-[720px]">
              <TableHeader>
                <TableRow className="hover:bg-transparent">
                  <TableHead>{t("mesh.cols.peer")}</TableHead>
                  <TableHead>{t("mesh.cols.addresses")}</TableHead>
                  <TableHead>OS</TableHead>
                  <TableHead>{t("mesh.cols.status")}</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {peerItems.map((p) => (
                  <TableRow key={`${p.kind}-${p.name}-${p.addresses[0]}`}>
                    <TableCell>
                      <div className="flex min-w-0 flex-col">
                        <span className="truncate font-medium">{p.name}</span>
                        {p.dns_name ? (
                          <span className="text-muted-foreground truncate font-mono text-xs">
                            {p.dns_name}
                          </span>
                        ) : null}
                      </div>
                    </TableCell>
                    <TableCell>
                      <span className="flex gap-x-3 font-mono text-xs whitespace-nowrap">
                        {p.addresses.map((a) => (
                          <TextButton
                            key={a}
                            title={t("common.copy")}
                            onClick={() => {
                              void copyText(a);
                            }}
                            className="text-foreground"
                          >
                            {a}
                          </TextButton>
                        ))}
                      </span>
                    </TableCell>
                    <TableCell className="text-muted-foreground text-xs">{p.os || "—"}</TableCell>
                    <TableCell>
                      <StatusBadge
                        tone={p.online ? "ok" : "off"}
                        detail={!p.online && p.last_seen ? formatRelative(p.last_seen) : undefined}
                      >
                        {p.online ? t("mesh.online") : t("mesh.offline")}
                      </StatusBadge>
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </div>
        )}
      </ListCard>
    </>
  );
}
