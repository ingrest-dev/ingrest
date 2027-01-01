import { useTranslation } from "react-i18next";
import { useState } from "react";
import { useImmer } from "use-immer";
import { ArrowRight, Link2, Pencil, Plus, RefreshCw, Settings2, Trash2 } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  getAgent,
  getNodeEndpoint,
  removeNode,
  type NodeEndpointStatus,
  type NodeItem,
} from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import ListCard from "@/components/ListCard";
import PageHeader from "@/components/PageHeader";
import StatusDot from "@/components/StatusDot";
import StatusBadge from "@/components/StatusBadge";
import AddNodeSheet from "@/components/nodes/AddNodeSheet";
import AgentSheet from "@/components/nodes/AgentSheet";
import EndpointSheet, { endpointTone } from "@/components/nodes/EndpointSheet";
import NodeNameSheet from "@/components/nodes/NodeNameSheet";
import { ErrorAlert } from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import { Button } from "@/components/ui/button";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import { formatRelative } from "@/composables/datetime";
import { describeError, notifySuccess, notifyWarning } from "@/composables/feedback";
import { currentNode, LOCAL_NODE, nodeLabel, useNode } from "@/composables/node";
import { useNodeQuery } from "@/composables/nodeQuery";
import { useNodes, useSwitchNode } from "@/composables/nodeSwitch";
import { isSudoCanceled, withSudo } from "@/composables/sudo";
import SkeletonRows from "@/components/SkeletonRows";

type Props = Record<string, never>;
export default function NodesPage(_props: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const nodes = useNodes();
  const [renaming, setRenaming] = useState<NodeItem | null>(null);
  const [renameOpen, setRenameOpen] = useState(false);
  const [addOpen, setAddOpen] = useState(false);
  const [reconnecting, setReconnecting] = useState<NodeItem>();
  const [agentOpen, setAgentOpen] = useState(false);
  const [endpointOpen, setEndpointOpen] = useState(false);
  const agent = useQuery({
    queryKey: ["agent"],
    queryFn: async () => (await getAgent()).data,
    refetchInterval: agentOpen ? 5_000 : 30_000,
  });
  const endpoint = useQuery({
    queryKey: ["node-endpoint"],
    queryFn: async () => (await getNodeEndpoint()).data,
    refetchInterval: addOpen || endpointOpen ? 5_000 : 30_000,
  });
  const switchNode = useSwitchNode();
  useNodeQuery(nodes.isFetchedAfterMount ? nodes.data : undefined);
  const node = useNode();
  const [removing, updateRemoving] = useImmer({
    open: false,
    busy: false,
    error: "",
    node: undefined as NodeItem | undefined,
  });
  const items = nodes.data ?? [];
  function system(n: NodeItem) {
    const h = n.host;
    return [h.platform && `${h.platform} ${h.version}`.trim(), h.arch].filter(Boolean).join(" · ");
  }
  function endpointText() {
    const e = endpoint.data;
    if (!e) return "—";
    if (!e.enabled) return t("nodes.endpoint.off");
    return e.address || t("nodes.add.noHost");
  }
  function savedEndpoint(st: NodeEndpointStatus) {
    qc.setQueryData(["node-endpoint"], st);
    void qc.invalidateQueries({ queryKey: ["node-endpoint"] });
  }
  function openAdd(n?: NodeItem) {
    setReconnecting(n);
    setAddOpen(true);
  }
  function refresh() {
    void qc.invalidateQueries({
      queryKey: ["nodes"],
    });
    void qc.invalidateQueries({
      queryKey: ["agent"],
    });
  }
  function askRemove(n: NodeItem) {
    updateRemoving((d) => {
      Object.assign(d, {
        open: true,
        busy: false,
        error: "",
        node: n,
      });
    });
  }
  async function remove() {
    const n = removing.node;
    if (!n) return;
    updateRemoving((d) => {
      d.busy = true;
    });
    updateRemoving((d) => {
      d.error = "";
    });
    try {
      const res = await withSudo(() =>
        removeNode({
          path: {
            id: n.id,
          },
        }),
      );
      updateRemoving((d) => {
        d.open = false;
      });
      if (res.data?.left)
        notifySuccess(
          t("nodes.removed", {
            name: n.name,
          }),
        );
      else
        notifyWarning(
          t("nodes.removedNotLeft", {
            name: n.name,
          }),
          15000,
        );
      if (currentNode.get() === n.id) await switchNode(LOCAL_NODE, "/nodes");
      refresh();
    } catch (err) {
      if (isSudoCanceled(err)) return;
      updateRemoving((d) => {
        d.error = describeError(err);
      });
    } finally {
      updateRemoving((d) => {
        d.busy = false;
      });
    }
  }
  return (
    <>
      <PageHeader title={t("nodes.title")} subtitle={t("nodes.subtitle")}>
        <Button
          variant="outline"
          onClick={() => {
            setEndpointOpen(true);
          }}
        >
          <Settings2 />
          {t("nodes.endpoint.open")}
        </Button>
        <Button
          variant="outline"
          onClick={() => {
            setAgentOpen(true);
          }}
        >
          <Link2 />
          {t("nodes.agent.open")}
        </Button>
        <Button
          onClick={() => {
            openAdd();
          }}
        >
          <Plus />
          {t("nodes.add.open")}
        </Button>
      </PageHeader>
      <ListCard title={t("nodes.list")}>
        {nodes.isError ? (
          <ErrorAlert className="m-4 w-auto">{describeError(nodes.error)}</ErrorAlert>
        ) : nodes.isPending ? (
          <SkeletonRows count={2} className="p-4" />
        ) : (
          <div className="overflow-x-auto">
            <Table className="min-w-[860px]">
              <TableHeader>
                <TableRow className="hover:bg-transparent">
                  <TableHead className="pl-4">{t("nodes.col.name")}</TableHead>
                  <TableHead>{t("nodes.col.address")}</TableHead>
                  <TableHead>{t("nodes.col.status")}</TableHead>
                  <TableHead>{t("nodes.col.system")}</TableHead>
                  <TableHead>{t("nodes.col.lastSeen")}</TableHead>
                  <TableHead className="pr-4" />
                </TableRow>
              </TableHeader>
              <TableBody>
                {items.map((n) => (
                  <TableRow key={n.id}>
                    <TableCell className="pl-4">
                      <span className="flex items-center gap-2 text-xs font-medium">
                        <span className="flex flex-col leading-tight">
                          {nodeLabel(n)}
                          {n.host.hostname && n.host.hostname !== nodeLabel(n) ? (
                            <span className="text-muted-foreground font-normal">
                              {n.host.hostname}
                            </span>
                          ) : null}
                        </span>
                        {!n.remote ? (
                          <Badge variant="secondary">{t("nodes.thisServer")}</Badge>
                        ) : null}
                        {n.id === node ? (
                          <Badge variant="outline">{t("nodes.current")}</Badge>
                        ) : null}
                      </span>
                    </TableCell>
                    <TableCell className="text-muted-foreground font-mono text-xs">
                      {n.remote ? (
                        n.address || "—"
                      ) : (
                        <span className="flex items-center gap-1.5">
                          <StatusDot tone={endpointTone(endpoint.data)} />
                          <span
                            className={endpoint.data?.enabled ? "truncate" : "truncate font-sans"}
                          >
                            {endpointText()}
                          </span>
                        </span>
                      )}
                    </TableCell>
                    <TableCell>
                      <div className="flex max-w-[280px] flex-col gap-0.5">
                        <span className="flex items-center gap-1.5">
                          <StatusBadge tone={n.online ? "ok" : "err"}>
                            {n.online ? t("nodes.online") : t("nodes.offline")}
                          </StatusBadge>
                          {n.online && n.version ? (
                            <span className="text-muted-foreground font-mono text-xs">
                              {n.version}
                            </span>
                          ) : null}
                          {n.compat && n.compat !== "current" ? (
                            <Badge
                              variant="warning"
                              data-slot="node-compat"
                              title={t(`nodes.compat.${n.compat}Hint`, {
                                version: n.version || "?",
                              })}
                            >
                              {t(`nodes.compat.${n.compat}`)}
                            </Badge>
                          ) : null}
                        </span>
                        {n.error ? (
                          <span title={n.error} className="text-destructive-fg truncate text-xs">
                            {n.error}
                          </span>
                        ) : null}
                      </div>
                    </TableCell>
                    <TableCell className="text-muted-foreground">{system(n) || "—"}</TableCell>
                    <TableCell className="text-muted-foreground">
                      {n.remote ? formatRelative(n.last_seen) || "—" : "—"}
                    </TableCell>
                    <TableCell className="pr-4">
                      <div className="flex justify-end gap-1">
                        {n.id !== node ? (
                          <Button
                            variant="ghost"
                            size="sm"
                            disabled={n.remote && !n.online}
                            onClick={() => {
                              void switchNode(n.id, "/");
                            }}
                          >
                            {t("nodes.openNode")}
                            <ArrowRight />
                          </Button>
                        ) : null}
                        {n.remote ? (
                          <Tooltip>
                            <TooltipTrigger
                              render={
                                <Button
                                  variant="ghost"
                                  size="icon-sm"
                                  aria-label={t("nodes.rename")}
                                  onClick={() => {
                                    setRenaming(n);
                                    setRenameOpen(true);
                                  }}
                                />
                              }
                            >
                              <Pencil />
                            </TooltipTrigger>
                            <TooltipContent>{t("nodes.rename")}</TooltipContent>
                          </Tooltip>
                        ) : null}
                        {n.remote ? (
                          <Tooltip>
                            <TooltipTrigger
                              render={
                                <Button
                                  variant="ghost"
                                  size="icon-sm"
                                  aria-label={t("nodes.reconnect.open")}
                                  onClick={() => {
                                    openAdd(n);
                                  }}
                                />
                              }
                            >
                              <RefreshCw />
                            </TooltipTrigger>
                            <TooltipContent>{t("nodes.reconnect.open")}</TooltipContent>
                          </Tooltip>
                        ) : null}
                        {n.remote ? (
                          <Tooltip>
                            <TooltipTrigger
                              render={
                                <Button
                                  variant="ghost"
                                  size="icon-sm"
                                  aria-label={t("nodes.remove")}
                                  onClick={() => {
                                    askRemove(n);
                                  }}
                                />
                              }
                            >
                              <Trash2 />
                            </TooltipTrigger>
                            <TooltipContent>{t("nodes.remove")}</TooltipContent>
                          </Tooltip>
                        ) : (
                          <Tooltip>
                            <TooltipTrigger
                              render={
                                <Button
                                  variant="ghost"
                                  size="icon-sm"
                                  aria-label={t("nodes.endpoint.open")}
                                  onClick={() => {
                                    setEndpointOpen(true);
                                  }}
                                />
                              }
                            >
                              <Settings2 />
                            </TooltipTrigger>
                            <TooltipContent>{t("nodes.endpoint.open")}</TooltipContent>
                          </Tooltip>
                        )}
                      </div>
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </div>
        )}
      </ListCard>
      <AddNodeSheet
        open={addOpen}
        onOpenChange={(v) => {
          setAddOpen(v);
          if (!v) refresh();
        }}
        node={reconnecting}
        endpoint={endpoint.data}
        endpointError={endpoint.error}
        onEndpoint={savedEndpoint}
        onSettings={() => {
          setAddOpen(false);
          setEndpointOpen(true);
        }}
      />
      <EndpointSheet
        open={endpointOpen}
        onOpenChange={setEndpointOpen}
        status={endpoint.data}
        nodes={items.filter((n) => n.remote).length}
        onSaved={savedEndpoint}
      />
      <NodeNameSheet node={renaming} open={renameOpen} onOpenChange={setRenameOpen} />
      <AgentSheet
        open={agentOpen}
        onOpenChange={setAgentOpen}
        status={agent.data}
        error={agent.error}
        onChanged={refresh}
      />
      <ConfirmDialog
        open={removing.open}
        onOpenChange={(v) =>
          updateRemoving((d) => {
            d.open = v;
          })
        }
        title={t("nodes.removeTitle", {
          name: removing.node?.name ?? "",
        })}
        message={t("nodes.removeText")}
        confirmText={removing.node?.name}
        action={t("nodes.remove")}
        busy={removing.busy}
        error={removing.error}
        onConfirm={remove}
      />
    </>
  );
}
