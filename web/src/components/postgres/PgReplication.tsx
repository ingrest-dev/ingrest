import JobDialog from "@/components/JobDialog";
import { useTranslation } from "react-i18next";
import { useImperativeHandle, useState, type Ref } from "react";
import { useImmer } from "use-immer";
import { Copy, KeyRound, Trash2 } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  promotePgReplication,
  removePgReplication,
  resyncPgReplication,
  type PgInstance,
  type PgReplica,
  type PgStandbyInfo,
} from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import EmptyRow from "@/components/EmptyRow";
import StatusBadge from "@/components/StatusBadge";
import { ErrorAlert } from "@/components/kit/alert";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  ActionsTrigger,
} from "@/components/kit/dropdown-menu";
import { Spinner } from "@/components/kit/spinner";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "@/components/ui/empty";
import { Skeleton } from "@/components/ui/skeleton";
import { formatRelative } from "@/composables/datetime";
import { describeError, notifyError, notifySuccess, notifyWarning } from "@/composables/feedback";
import { useNode } from "@/composables/node";
import { isSudoCanceled, withSudo } from "@/composables/sudo";
import { queries } from "@/queries";
import { formatAge, formatBytes, isStandby, replicaTones, standbyTone } from "./pg";
import PgReplicaAddDialog from "./PgReplicaAddDialog";

export type PgReplicationHandle = { add: () => void; promote: () => void };

function Fact({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div className="flex min-w-0 flex-col gap-1">
      <span className="text-muted-foreground text-xs">{label}</span>
      {children}
    </div>
  );
}

type Props = {
  instance: PgInstance;
  ref?: Ref<PgReplicationHandle | null>;
  onConfigure?: () => void;
};
export default function PgReplication({ instance, ref, onConfigure }: Props) {
  if (isStandby(instance))
    return <StandbyView instance={instance} standby={instance.standby} ref={ref} />;
  return <PrimaryView instance={instance} ref={ref} onConfigure={onConfigure} />;
}

function PrimaryView({ instance, ref, onConfigure }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const node = useNode();
  const id = instance.id;
  const query = useQuery({ ...queries.pgReplication(id), refetchInterval: 5_000 });
  const data = query.data;
  const endpoint = data?.endpoint;
  const [adding, setAdding] = useState(false);
  const [remove, updateRemove] = useImmer({
    open: false,
    replica: null as PgReplica | null,
    standby: true,
    busy: false,
    error: "",
  });
  const [resyncing, setResyncing] = useState("");
  useImperativeHandle(ref, () => ({ add: () => setAdding(true), promote: () => {} }));
  function refresh() {
    void qc.invalidateQueries({ queryKey: ["pg-replication", id] });
    void qc.invalidateQueries({ queryKey: ["postgres"] });
  }
  async function doRemove() {
    const r = remove.replica;
    if (!r) return;
    updateRemove((d) => {
      d.busy = true;
      d.error = "";
    });
    try {
      const { data: out } = await withSudo(() =>
        removePgReplication({
          body: {
            primary_node: node,
            primary_instance: id,
            replica_instance: r.replica_instance,
            keep_standby: !remove.standby,
          },
        }),
      );
      updateRemove((d) => {
        d.open = false;
      });
      if (out.problems.length) notifyWarning(out.problems.join("; "));
      else notifySuccess(t("postgres.repl.removed", { name: r.label }));
      refresh();
    } catch (err) {
      if (!isSudoCanceled(err))
        updateRemove((d) => {
          d.error = describeError(err);
        });
    } finally {
      updateRemove((d) => {
        d.busy = false;
      });
    }
  }
  async function resync(r: PgReplica) {
    setResyncing(r.id);
    try {
      await withSudo(() =>
        resyncPgReplication({
          body: { primary_node: node, primary_instance: id, replica_instance: r.replica_instance },
        }),
      );
      notifySuccess(t("postgres.repl.resynced", { name: r.label }));
    } catch (err) {
      if (!isSudoCanceled(err)) notifyError(err);
    } finally {
      setResyncing("");
    }
  }
  const replicas = data?.replicas ?? [];
  return (
    <>
      {query.isError ? (
        <ErrorAlert className="m-4 w-auto">{describeError(query.error)}</ErrorAlert>
      ) : query.isPending ? (
        <div className="flex flex-col gap-2 p-4">
          {[1, 2, 3].map((i) => (
            <Skeleton key={i} className="h-8" />
          ))}
        </div>
      ) : !endpoint ? (
        <Empty className="py-10">
          <EmptyHeader>
            <EmptyMedia variant="icon">
              <Copy />
            </EmptyMedia>
            <EmptyTitle>{t("postgres.repl.emptyTitle")}</EmptyTitle>
            <EmptyDescription>{t("postgres.repl.emptyHint")}</EmptyDescription>
          </EmptyHeader>
          <EmptyContent>
            <Button onClick={() => onConfigure?.()}>{t("postgres.repl.enable")}</Button>
          </EmptyContent>
        </Empty>
      ) : (
        <>
          <div className="grid gap-x-6 gap-y-4 border-b p-4 sm:grid-cols-2 lg:grid-cols-3">
            <Fact label={t("postgres.repl.endpoint")}>
              <span>
                <StatusBadge tone={endpoint.removing ? "busy" : endpoint.applied ? "ok" : "busy"}>
                  {t(
                    endpoint.removing
                      ? "postgres.repl.removing"
                      : endpoint.applied
                        ? "postgres.repl.on"
                        : "postgres.repl.applying",
                  )}
                </StatusBadge>
              </span>
              <span className="text-muted-foreground text-xs">{t("postgres.repl.tls")}</span>
            </Fact>
            <Fact label={t("postgres.repl.address")}>
              <span className="truncate font-mono text-xs font-medium">
                {endpoint.advertise}:{endpoint.port}
              </span>
              <span className="text-muted-foreground text-xs">{t("postgres.repl.direct")}</span>
            </Fact>
            <Fact label={t("postgres.repl.slotKeep")}>
              <span className="text-xs font-medium tabular-nums">
                {formatBytes(endpoint.slot_keep_mb * 1024 * 1024)}
              </span>
              <span className="text-muted-foreground text-xs">
                {t("postgres.repl.slotKeepShort")}
              </span>
            </Fact>
          </div>
          {replicas.length ? (
            <div className="overflow-x-auto">
              <Table className="min-w-[720px]">
                <TableHeader>
                  <TableRow className="hover:bg-transparent">
                    <TableHead>{t("postgres.repl.col.replica")}</TableHead>
                    <TableHead>{t("postgres.repl.col.state")}</TableHead>
                    <TableHead className="text-right">{t("postgres.repl.col.lag")}</TableHead>
                    <TableHead>{t("postgres.repl.col.from")}</TableHead>
                    <TableHead>{t("postgres.repl.col.reply")}</TableHead>
                    <TableHead className="pr-3" />
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {replicas.map((r) => (
                    <TableRow key={r.id}>
                      <TableCell>
                        <div className="flex min-w-0 flex-col">
                          <span className="font-medium">{r.label}</span>
                          <span className="text-muted-foreground font-mono text-xs">{r.role}</span>
                        </div>
                      </TableCell>
                      <TableCell>
                        <StatusBadge tone={replicaTones[r.state]}>
                          {t(`postgres.repl.states.${r.state}`)}
                        </StatusBadge>
                      </TableCell>
                      <TableCell className="text-right tabular-nums">
                        {r.lag_bytes !== undefined ? formatBytes(r.lag_bytes) : null}
                        {r.replay_lag_ms !== undefined ? (
                          <span className="text-muted-foreground">
                            {" · "}
                            {formatAge(r.replay_lag_ms / 1000)}
                          </span>
                        ) : null}
                        {r.lag_bytes === undefined &&
                        r.replay_lag_ms === undefined &&
                        r.retained_bytes !== undefined ? (
                          <span
                            className="text-muted-foreground"
                            title={t("postgres.repl.retainedHint")}
                          >
                            {t("postgres.repl.retained", { size: formatBytes(r.retained_bytes) })}
                          </span>
                        ) : null}
                      </TableCell>
                      <TableCell className="font-mono">
                        {r.client_addr ?? r.sources.join(", ")}
                      </TableCell>
                      <TableCell className="text-muted-foreground">
                        {r.reply_at ? formatRelative(r.reply_at) : null}
                      </TableCell>
                      <TableCell className="pr-3 text-right">
                        <DropdownMenu>
                          <ActionsTrigger busy={resyncing === r.id} />
                          <DropdownMenuContent align="end">
                            <DropdownMenuItem
                              disabled={!!resyncing}
                              onClick={() => {
                                void resync(r);
                              }}
                            >
                              <KeyRound />
                              {t("postgres.repl.resync")}
                            </DropdownMenuItem>
                            <DropdownMenuSeparator />
                            <DropdownMenuItem
                              variant="destructive"
                              onClick={() => {
                                updateRemove({
                                  open: true,
                                  replica: r,
                                  standby: true,
                                  busy: false,
                                  error: "",
                                });
                              }}
                            >
                              <Trash2 />
                              {t("postgres.repl.remove")}
                            </DropdownMenuItem>
                          </DropdownMenuContent>
                        </DropdownMenu>
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            </div>
          ) : (
            <EmptyRow>{t("postgres.repl.noReplicas")}</EmptyRow>
          )}
        </>
      )}
      <PgReplicaAddDialog
        open={adding}
        onOpenChange={setAdding}
        instance={instance}
        onAdded={refresh}
      />
      <ConfirmDialog
        open={remove.open}
        onOpenChange={(v) =>
          updateRemove((d) => {
            d.open = v;
          })
        }
        title={t("postgres.repl.removeTitle", { name: remove.replica?.label ?? "" })}
        message={t("postgres.repl.removeWarn")}
        action={t("postgres.repl.remove")}
        busy={remove.busy}
        error={remove.error}
        onConfirm={doRemove}
      >
        <label className="flex cursor-pointer items-start gap-2 text-sm">
          <Checkbox
            checked={remove.standby}
            onCheckedChange={(v) =>
              updateRemove((d) => {
                d.standby = v === true;
              })
            }
            className="mt-0.5"
          />
          <span>{t("postgres.repl.removeStandby")}</span>
        </label>
      </ConfirmDialog>
    </>
  );
}

function StandbyView({
  instance,
  standby,
  ref,
}: {
  instance: PgInstance;
  standby: PgStandbyInfo;
  ref?: Ref<PgReplicationHandle | null>;
}) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const node = useNode();
  const [busy, setBusy] = useState(false);
  const [promote, updatePromote] = useImmer({ open: false, dead: false, busy: false, error: "" });
  const [jobId, setJobId] = useState("");
  useImperativeHandle(ref, () => ({
    add: () => {},
    promote: () => updatePromote({ open: true, dead: false, busy: false, error: "" }),
  }));
  async function doPromote() {
    updatePromote((d) => {
      d.busy = true;
      d.error = "";
    });
    try {
      const { data } = await withSudo(() =>
        promotePgReplication({
          body: { replica_node: node, replica_instance: instance.id, primary_dead: promote.dead },
        }),
      );
      updatePromote((d) => {
        d.open = false;
      });
      setJobId(data.job_id);
    } catch (err) {
      if (!isSudoCanceled(err))
        updatePromote((d) => {
          d.error = describeError(err);
        });
    } finally {
      updatePromote((d) => {
        d.busy = false;
      });
    }
  }
  async function resync() {
    setBusy(true);
    try {
      await withSudo(() =>
        resyncPgReplication({
          body: {
            replica_node: node,
            replica_instance: instance.id,
            primary_instance: standby.primary_instance,
          },
        }),
      );
      notifySuccess(t("postgres.repl.resynced", { name: instance.name }));
    } catch (err) {
      if (!isSudoCanceled(err)) notifyError(err);
    } finally {
      setBusy(false);
    }
  }
  const state =
    standby.state === "streaming" && standby.receiver !== "streaming"
      ? "notConnected"
      : standby.state;
  return (
    <>
      <div className="grid gap-x-6 gap-y-4 border-b p-4 sm:grid-cols-2 lg:grid-cols-4">
        <Fact label={t("postgres.repl.standbyState")}>
          <span>
            <StatusBadge tone={standbyTone(standby)}>
              {t(`postgres.repl.standbyStates.${state}`)}
            </StatusBadge>
          </span>
          {standby.last_message_at ? (
            <span className="text-muted-foreground text-xs">
              {t("postgres.repl.lastMessage", { when: formatRelative(standby.last_message_at) })}
            </span>
          ) : null}
        </Fact>
        <Fact label={t("postgres.repl.primary")}>
          <span className="truncate text-sm font-medium">{standby.primary_label}</span>
          <span className="text-muted-foreground truncate font-mono text-xs">
            {standby.host}:{standby.port}
          </span>
        </Fact>
        <Fact label={t("postgres.repl.replayDelay")}>
          <span className="text-xs font-medium tabular-nums">
            {standby.replay_delay_ms !== undefined
              ? formatAge(standby.replay_delay_ms / 1000)
              : "—"}
          </span>
        </Fact>
        <Fact label={t("postgres.repl.lsn")}>
          <span className="truncate font-mono text-xs font-medium">
            {standby.replay_lsn ?? "—"}
          </span>
          {standby.received_lsn ? (
            <span className="text-muted-foreground truncate font-mono text-xs">
              {t("postgres.repl.received", { lsn: standby.received_lsn })}
            </span>
          ) : null}
        </Fact>
      </div>
      {standby.error ? <ErrorAlert className="m-4 w-auto">{standby.error}</ErrorAlert> : null}
      <div className="flex flex-wrap items-center justify-between gap-3 p-4">
        <span className="text-muted-foreground text-sm">{t("postgres.repl.resyncHint")}</span>
        <Button
          variant="outline"
          disabled={busy}
          onClick={() => {
            void resync();
          }}
        >
          {busy ? <Spinner swap /> : <KeyRound />}
          {t("postgres.repl.resync")}
        </Button>
      </div>
      <ConfirmDialog
        open={promote.open}
        onOpenChange={(v) =>
          updatePromote((d) => {
            d.open = v;
          })
        }
        title={t("postgres.repl.promoteTitle", { name: instance.name })}
        message={t("postgres.repl.promoteWarn", { primary: standby.primary_label })}
        action={t("postgres.repl.promote")}
        busy={promote.busy}
        error={promote.error}
        onConfirm={doPromote}
      >
        <label className="flex cursor-pointer items-start gap-2 text-sm">
          <Checkbox
            checked={promote.dead}
            onCheckedChange={(v) =>
              updatePromote((d) => {
                d.dead = v === true;
              })
            }
            className="mt-0.5"
          />
          <span>{t("postgres.repl.primaryDead", { primary: standby.primary_label })}</span>
        </label>
      </ConfirmDialog>
      <JobDialog
        open={!!jobId}
        onOpenChange={(v) => {
          if (!v) setJobId("");
        }}
        title={t("postgres.repl.promoting", { name: instance.name })}
        hint={t("postgres.repl.promotingHint")}
        jobId={jobId}
        onFinished={() => void qc.invalidateQueries({ queryKey: ["postgres"] })}
      />
    </>
  );
}
