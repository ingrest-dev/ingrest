import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import { Dynamic } from "@/lib/dynamic";
import { cn } from "@/lib/utils";
import { ArchiveRestore, CircleCheck, CircleX, Download, LoaderCircle, Trash2 } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { deletePgDump, type PgDump, type PgInstance } from "@/api/gen";
import EmptyRow from "@/components/EmptyRow";
import ConfirmDialog from "@/components/ConfirmDialog";
import { ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { formatDate, formatRelative } from "@/composables/datetime";
import { describeError } from "@/composables/feedback";
import PgRestoreSheet from "./PgRestoreSheet";
import { queries } from "@/queries";
import { downloadDump, formatBytes } from "./pg";
import SkeletonRows from "@/components/SkeletonRows";

type Props = {
  instance: PgInstance;
};
export default function PgDumps({ instance }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const id = instance.id;
  const online = instance.state === "running";
  const query = useQuery(queries.pgDumps(id));
  const dbs = useQuery({
    ...queries.pgDatabases(id),
    enabled: online,
  });
  const roles = useQuery({
    ...queries.pgRoles(id),
    enabled: online,
  });
  const items = query.data ?? [];
  const statusIcons = {
    running: LoaderCircle,
    succeeded: CircleCheck,
    failed: CircleX,
  };
  const statusTones = {
    running: "text-foreground/80",
    succeeded: "text-success",
    failed: "text-destructive-fg",
  };
  const [restore, updateRestore] = useImmer({
    open: false,
    dump: "",
  });
  const [remove, updateRemove] = useImmer({
    open: false,
    dump: null as PgDump | null,
    busy: false,
    error: "",
  });
  async function doRemove() {
    const d = remove.dump;
    if (!d) return;
    updateRemove((d) => {
      d.busy = true;
    });
    updateRemove((d) => {
      d.error = "";
    });
    try {
      await deletePgDump({
        path: {
          dump: d.id,
        },
      });
      updateRemove((d) => {
        d.open = false;
      });
      void qc.invalidateQueries({
        queryKey: ["pg-dumps", id],
      });
      void qc.invalidateQueries({
        queryKey: ["pg-databases", id],
      });
    } catch (err) {
      updateRemove((d) => {
        d.error = describeError(err);
      });
    } finally {
      updateRemove((d) => {
        d.busy = false;
      });
    }
  }
  return (
    <>
      {query.isError ? (
        <ErrorAlert className="m-4 w-auto">{describeError(query.error)}</ErrorAlert>
      ) : null}
      {query.isPending ? (
        <SkeletonRows className="p-4" row="h-8" />
      ) : !items.length ? (
        <EmptyRow>
          {t("postgres.dumps.empty")}
          {". "}
          {t("postgres.dumps.emptyHint")}
        </EmptyRow>
      ) : (
        <div className="overflow-x-auto">
          <Table className="min-w-[760px]">
            <TableHeader>
              <TableRow className="hover:bg-transparent">
                <TableHead className="pl-4">{t("postgres.dumps.col.file")}</TableHead>
                <TableHead>{t("postgres.dumps.col.reason")}</TableHead>
                <TableHead>{t("postgres.dumps.col.size")}</TableHead>
                <TableHead>{t("postgres.dumps.col.created")}</TableHead>
                <TableHead className="w-[120px]" />
              </TableRow>
            </TableHeader>
            <TableBody>
              {items.map((d) => (
                <TableRow key={d.id}>
                  <TableCell className="pl-4">
                    <div className="flex items-start gap-2">
                      <Dynamic
                        is={statusIcons[d.status]}
                        className={cn([
                          "mt-0.5 size-3.5 shrink-0",
                          statusTones[d.status],
                          d.status === "running" && "animate-spin",
                        ])}
                      />
                      <div className="flex min-w-0 flex-col gap-0.5">
                        <span className="truncate font-mono text-xs">{d.file}</span>
                        <span className="text-muted-foreground text-xs">
                          {d.database}
                          {" · "}
                          {d.format}
                        </span>
                      </div>
                    </div>
                  </TableCell>
                  <TableCell>
                    <span>{t(`postgres.dumps.reasons.${d.reason || "manual"}`)}</span>
                    {d.expires_at ? (
                      <span className="text-muted-foreground block text-xs">
                        {t("postgres.dumps.expires", {
                          when: formatRelative(d.expires_at),
                        })}
                      </span>
                    ) : null}
                  </TableCell>
                  <TableCell className="tabular-nums">
                    {d.status === "succeeded" ? formatBytes(d.size) : "—"}
                  </TableCell>
                  <TableCell title={formatDate(d.created_at)} className="text-muted-foreground">
                    {formatRelative(d.created_at)}
                  </TableCell>
                  <TableCell className="pr-3">
                    <div className="flex justify-end gap-1">
                      <Button
                        variant="ghost"
                        size="icon-sm"
                        title={t("postgres.db.menu.download")}
                        disabled={d.status !== "succeeded"}
                        onClick={() => {
                          void downloadDump(d.id);
                        }}
                      >
                        <Download />
                      </Button>
                      <Button
                        variant="ghost"
                        size="icon-sm"
                        title={t("postgres.db.menu.restore")}
                        disabled={d.status !== "succeeded" || !online}
                        onClick={() => {
                          updateRestore({
                            open: true,
                            dump: d.id,
                          });
                        }}
                      >
                        <ArchiveRestore />
                      </Button>
                      <Button
                        variant="ghost"
                        size="icon-sm"
                        title={t("common.delete")}
                        disabled={d.status === "running"}
                        onClick={() => {
                          updateRemove({
                            open: true,
                            dump: d,
                            busy: false,
                            error: "",
                          });
                        }}
                      >
                        <Trash2 />
                      </Button>
                    </div>
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
      <PgRestoreSheet
        open={restore.open}
        onOpenChange={(v) =>
          updateRestore((d) => {
            d.open = v;
          })
        }
        instanceId={id}
        dump={restore.dump}
        dumps={items}
        databases={dbs.data ?? []}
        roles={roles.data ?? []}
      />
      <ConfirmDialog
        open={remove.open}
        onOpenChange={(v) =>
          updateRemove((d) => {
            d.open = v;
          })
        }
        title={t("postgres.dumps.deleteTitle")}
        message={t("postgres.dumps.deleteWarn", {
          file: remove.dump?.file ?? "",
        })}
        busy={remove.busy}
        error={remove.error}
        onConfirm={doRemove}
      />
    </>
  );
}
