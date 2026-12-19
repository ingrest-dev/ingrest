import { TextButton } from "@/components/kit/text-button";
import { useTranslation } from "react-i18next";
import FormActions from "@/components/FormActions";
import { useImperativeHandle, useState, type Ref } from "react";
import { useImmer } from "use-immer";
import { cn } from "@/lib/utils";
import {
  ArchiveRestore,
  DatabaseBackup,
  CircleCheck,
  CircleX,
  Copy,
  Download,
  HardDriveDownload,
  LoaderCircle,
  Plug,
  Puzzle,
  Trash2,
} from "lucide-react";
import { useBackupRestore } from "@/components/backups/ObjectBackups";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  clonePgDatabase,
  dropPgDatabase,
  dumpPgDatabase,
  type PgCredentials,
  type PgDatabase,
  type PgInstance,
} from "@/api/gen";
import EmptyRow from "@/components/EmptyRow";
import ConfirmDialog from "@/components/ConfirmDialog";
import { Badge } from "@/components/kit/badge";
import { ErrorAlert } from "@/components/kit/alert";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/kit/dialog";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  ActionsTrigger,
} from "@/components/kit/dropdown-menu";
import { Field, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Skeleton } from "@/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { formatDate, formatRelative } from "@/composables/datetime";
import {
  describeError,
  fieldErrors,
  notifyError,
  notifySuccess,
  notifyWarning,
} from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import { queries } from "@/queries";
import PgConnection from "./PgConnection";
import PgDatabaseDialog from "./PgDatabaseDialog";
import PgExtensionsSheet from "./PgExtensionsSheet";
import PgLinkChips from "./PgLinkChips";
import PgRestoreSheet from "./PgRestoreSheet";
import { downloadDump, formatBytes } from "./pg";

export type PgDatabasesHandle = { create: () => void; restore: () => void };
type Props = {
  instance: PgInstance;
  extensions: string[];
  ref?: Ref<PgDatabasesHandle>;
};
export default function PgDatabases({ instance, extensions, ref }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const id = instance.id;
  const backups = useBackupRestore();
  const fromBackup = (database: string) => backups.find([{ kind: "pg", instance: id, database }]);
  const online = instance.state === "running";
  const dbs = useQuery({
    ...queries.pgDatabases(id),
    enabled: online,
  });
  const roles = useQuery({
    ...queries.pgRoles(id),
    enabled: online,
  });
  const links = useQuery(queries.pgLinks(id));
  const dumps = useQuery(queries.pgDumps(id));
  const items = dbs.data ?? [];
  const largest = Math.max(1, ...items.map((d) => d.size));
  const [createOpen, setCreateOpen] = useState(false);
  const [conn, updateConn] = useImmer({
    open: false,
    database: "",
    role: "",
    password: "",
    created: false,
  });
  function openConn(d: PgDatabase) {
    updateConn({
      open: true,
      database: d.name,
      role: d.owner,
      password: "",
      created: false,
    });
  }
  function created(c: PgCredentials) {
    if (c.warning) notifyWarning(c.warning);
    void qc.invalidateQueries({
      queryKey: ["pg-databases", id],
    });
    void qc.invalidateQueries({
      queryKey: ["pg-roles", id],
    });
    updateConn({
      open: true,
      database: c.database,
      role: c.role,
      password: c.password ?? "",
      created: true,
    });
  }
  const [ext, updateExt] = useImmer({
    open: false,
    database: "",
  });
  const [restore, updateRestore] = useImmer({
    open: false,
    database: "",
    dump: "",
  });
  function openRestore(d?: PgDatabase) {
    updateRestore({
      open: true,
      database: d?.name ?? "",
      dump: "",
    });
  }
  useImperativeHandle(ref, () => ({
    create: () => setCreateOpen(true),
    restore: () => openRestore(),
  }));
  const [busy, setBusy] = useState("");
  async function dumpNow(d: PgDatabase) {
    setBusy(`dump:${d.name}`);
    try {
      await dumpPgDatabase({
        path: {
          id: id,
        },
        body: {
          database: d.name,
        },
      });
      notifySuccess(
        t("postgres.db.dumpStarted", {
          name: d.name,
        }),
      );
      void qc.invalidateQueries({
        queryKey: ["pg-dumps", id],
      });
      void qc.invalidateQueries({
        queryKey: ["pg-databases", id],
      });
    } catch (err) {
      notifyError(err);
    } finally {
      setBusy("");
    }
  }
  function lastDump(d: PgDatabase) {
    return (dumps.data ?? []).find((x) => x.database === d.name && x.status === "succeeded");
  }
  const [clone, updateClone] = useImmer({
    open: false,
    source: "",
    name: "",
    error: "",
    busy: false,
  });
  function openClone(d: PgDatabase) {
    updateClone({
      open: true,
      source: d.name,
      name: `${d.name}_copy`,
      error: "",
      busy: false,
    });
  }
  async function doClone() {
    updateClone((d) => {
      d.busy = true;
    });
    updateClone((d) => {
      d.error = "";
    });
    try {
      await withSudo(() =>
        clonePgDatabase({
          path: {
            id: id,
            database: clone.source,
          },
          body: {
            name: clone.name.trim(),
          },
        }),
      );
      notifySuccess(
        t("postgres.db.cloned", {
          name: clone.name.trim(),
        }),
      );
      updateClone((d) => {
        d.open = false;
      });
      void qc.invalidateQueries({
        queryKey: ["pg-databases", id],
      });
    } catch (err) {
      const fe = fieldErrors(err);
      updateClone((d) => {
        d.error = Object.values(fe.fields)[0] ?? fe.message;
      });
    } finally {
      updateClone((d) => {
        d.busy = false;
      });
    }
  }
  const [drop, updateDrop] = useImmer({
    open: false,
    name: "",
    dump: true,
    error: "",
    busy: false,
  });
  function openDrop(d: PgDatabase) {
    updateDrop({
      open: true,
      name: d.name,
      dump: true,
      error: "",
      busy: false,
    });
  }
  async function doDrop() {
    updateDrop((d) => {
      d.busy = true;
    });
    updateDrop((d) => {
      d.error = "";
    });
    try {
      await withSudo(() =>
        dropPgDatabase({
          path: {
            id: id,
            database: drop.name,
          },
          query: {
            dump: drop.dump,
          },
        }),
      );
      notifySuccess(
        t("postgres.db.dropStarted", {
          name: drop.name,
        }),
      );
      updateDrop((d) => {
        d.open = false;
      });
    } catch (err) {
      updateDrop((d) => {
        d.error = describeError(err);
      });
    } finally {
      updateDrop((d) => {
        d.busy = false;
      });
    }
  }
  return (
    <>
      {dbs.isError ? (
        <ErrorAlert className="m-4 w-auto">{describeError(dbs.error)}</ErrorAlert>
      ) : null}
      <div className="overflow-x-auto">
        <Table className="min-w-[980px]">
          <TableHeader>
            <TableRow className="hover:bg-transparent">
              <TableHead className="pl-4">{t("postgres.db.col.name")}</TableHead>
              <TableHead>{t("postgres.db.col.owner")}</TableHead>
              <TableHead>{t("postgres.db.col.size")}</TableHead>
              <TableHead>{t("postgres.db.col.conns")}</TableHead>
              <TableHead>{t("postgres.db.col.extensions")}</TableHead>
              <TableHead>{t("postgres.db.col.dump")}</TableHead>
              <TableHead>{t("postgres.db.col.links")}</TableHead>
              <TableHead className="w-12" />
            </TableRow>
          </TableHeader>
          <TableBody>
            {dbs.isPending && online ? (
              Array.from({ length: 3 }, (_, i) => i + 1).map((i) => (
                <TableRow key={i}>
                  <TableCell colSpan={8}>
                    <Skeleton className="h-8" />
                  </TableCell>
                </TableRow>
              ))
            ) : !items.length ? (
              <TableRow className="hover:bg-transparent">
                <TableCell colSpan={8} className="p-0">
                  <EmptyRow>
                    {online
                      ? `${t("postgres.db.empty")}. ${t("postgres.db.emptyHint")}`
                      : `${t("postgres.offline")}. ${t("postgres.offlineHint")}`}
                  </EmptyRow>
                </TableCell>
              </TableRow>
            ) : (
              items.map((d) => (
                <TableRow key={d.name}>
                  <TableCell className="pl-4 font-medium">
                    <TextButton
                      onClick={() => {
                        openConn(d);
                      }}
                      className="text-foreground font-mono"
                    >
                      {d.name}
                    </TextButton>
                    {d.system ? (
                      <span className="text-muted-foreground ml-2 text-xs">
                        {t("postgres.db.system")}
                      </span>
                    ) : null}
                  </TableCell>
                  <TableCell className="text-foreground/80">{d.owner}</TableCell>
                  <TableCell>
                    <div className="flex w-[130px] flex-col gap-1">
                      <span className="text-xs tabular-nums">{formatBytes(d.size)}</span>
                      <div className="bg-accent h-0.75 overflow-hidden rounded-full">
                        <div
                          className="bg-primary h-full rounded-full"
                          style={{ width: `${Math.max(2, (d.size / largest) * 100)}%` }}
                        />
                      </div>
                    </div>
                  </TableCell>
                  <TableCell className="tabular-nums">
                    {d.connections}
                    {d.connection_limit > 0 ? (
                      <span className="text-muted-foreground">
                        {" / "}
                        {d.connection_limit}
                      </span>
                    ) : null}
                  </TableCell>
                  <TableCell>
                    <div className="flex max-w-[260px] flex-wrap gap-1">
                      {d.extensions.map((e) => (
                        <Badge key={e} variant="secondary" className="font-mono">
                          {e}
                        </Badge>
                      ))}
                      {!d.extensions.length ? (
                        <span className="text-muted-foreground/70">—</span>
                      ) : null}
                    </div>
                  </TableCell>
                  <TableCell>
                    {d.last_dump || d.dump_status ? (
                      <span
                        title={d.last_dump ? formatDate(d.last_dump) : undefined}
                        className={cn([
                          "inline-flex items-center gap-1 text-xs whitespace-nowrap",
                          d.dump_status === "failed"
                            ? "text-destructive-fg"
                            : d.dump_status === "running"
                              ? "text-foreground/80"
                              : "text-muted-foreground",
                        ])}
                      >
                        {d.dump_status === "running" ? (
                          <LoaderCircle className="size-3.5 animate-spin" />
                        ) : d.dump_status === "failed" ? (
                          <CircleX className="size-3.5" />
                        ) : (
                          <CircleCheck className="size-3.5" />
                        )}{" "}
                        {d.dump_status === "running"
                          ? t("postgres.db.dumping")
                          : d.dump_status === "failed"
                            ? t("postgres.db.dumpFailed")
                            : formatRelative(d.last_dump)}
                      </span>
                    ) : (
                      <span className="text-muted-foreground/70 text-xs">
                        {t("postgres.db.noDump")}
                      </span>
                    )}
                  </TableCell>
                  <TableCell>
                    <PgLinkChips links={(links.data ?? []).filter((l) => l.database === d.name)} />
                  </TableCell>
                  <TableCell className="pr-3 text-right">
                    <DropdownMenu>
                      <ActionsTrigger busy={busy === `dump:${d.name}`} />
                      <DropdownMenuContent align="end">
                        <DropdownMenuItem
                          onClick={() => {
                            openConn(d);
                          }}
                        >
                          <Plug />
                          {t("postgres.db.menu.connect")}
                        </DropdownMenuItem>
                        <DropdownMenuItem
                          onClick={() => {
                            updateExt({
                              open: true,
                              database: d.name,
                            });
                          }}
                        >
                          <Puzzle />
                          {t("postgres.db.menu.extensions")}
                        </DropdownMenuItem>
                        <DropdownMenuSeparator />
                        <DropdownMenuItem
                          onClick={() => {
                            void dumpNow(d);
                          }}
                        >
                          <HardDriveDownload />
                          {t("postgres.db.menu.dump")}
                        </DropdownMenuItem>
                        <DropdownMenuItem
                          disabled={!lastDump(d)}
                          onClick={() => {
                            void downloadDump(lastDump(d)!.id);
                          }}
                        >
                          <Download />
                          {t("postgres.db.menu.download")}
                        </DropdownMenuItem>
                        {!d.system ? (
                          <DropdownMenuItem
                            onClick={() => {
                              openRestore(d);
                            }}
                          >
                            <ArchiveRestore />
                            {t("postgres.db.menu.restore")}
                          </DropdownMenuItem>
                        ) : null}
                        {!d.system && fromBackup(d.name) ? (
                          <DropdownMenuItem
                            onClick={() => {
                              backups.open(fromBackup(d.name)!);
                            }}
                          >
                            <DatabaseBackup />
                            {t("backups.object.menu")}
                          </DropdownMenuItem>
                        ) : null}
                        {!d.system ? (
                          <DropdownMenuItem
                            onClick={() => {
                              openClone(d);
                            }}
                          >
                            <Copy />
                            {t("postgres.db.menu.clone")}
                          </DropdownMenuItem>
                        ) : null}
                        {!d.system ? (
                          <>
                            <DropdownMenuSeparator />
                            <DropdownMenuItem
                              variant="destructive"
                              onClick={() => {
                                openDrop(d);
                              }}
                            >
                              <Trash2 />
                              {t("postgres.db.menu.drop")}
                            </DropdownMenuItem>
                          </>
                        ) : null}
                      </DropdownMenuContent>
                    </DropdownMenu>
                  </TableCell>
                </TableRow>
              ))
            )}
          </TableBody>
        </Table>
      </div>
      <PgDatabaseDialog
        open={createOpen}
        onOpenChange={setCreateOpen}
        instanceId={id}
        extensions={extensions}
        roles={roles.data ?? []}
        onCreated={created}
      />
      <PgConnection
        open={conn.open}
        onOpenChange={(v) =>
          updateConn((d) => {
            d.open = v;
          })
        }
        instanceId={id}
        database={conn.database}
        role={conn.role}
        password={conn.password}
        created={conn.created}
      />
      <PgExtensionsSheet
        open={ext.open}
        onOpenChange={(v) =>
          updateExt((d) => {
            d.open = v;
          })
        }
        instanceId={id}
        database={ext.database}
        curated={extensions}
      />
      <PgRestoreSheet
        open={restore.open}
        onOpenChange={(v) =>
          updateRestore((d) => {
            d.open = v;
          })
        }
        instanceId={id}
        database={restore.database}
        dump={restore.dump}
        dumps={dumps.data ?? []}
        databases={items}
        roles={roles.data ?? []}
      />
      <Dialog
        open={clone.open}
        onOpenChange={(v) =>
          updateClone((d) => {
            d.open = v;
          })
        }
      >
        <DialogContent className="sm:max-w-[440px]">
          <DialogHeader>
            <DialogTitle>
              {t("postgres.db.cloneTitle", {
                name: clone.source,
              })}
            </DialogTitle>
            <DialogDescription>{t("postgres.db.cloneHint")}</DialogDescription>
          </DialogHeader>
          <form
            id="pg-clone"
            onSubmit={(e) => {
              e.preventDefault();
              void doClone();
            }}
          >
            <Field data-invalid={!!clone.error}>
              <FieldLabel htmlFor="pg-clone-name">{t("postgres.db.name")}</FieldLabel>
              <Input
                className="font-mono"
                id="pg-clone-name"
                value={clone.name}
                onChange={(e) =>
                  updateClone((d) => {
                    d.name = e.target.value;
                  })
                }
                autoComplete="off"
              />
              {clone.error ? <FieldError>{clone.error}</FieldError> : null}
            </Field>
          </form>
          <DialogFooter>
            <FormActions
              form="pg-clone"
              busy={clone.busy}
              disabled={!clone.name.trim()}
              onCancel={() => {
                updateClone((d) => {
                  d.open = false;
                });
              }}
            >
              {t("postgres.db.menu.clone")}
            </FormActions>
          </DialogFooter>
        </DialogContent>
      </Dialog>
      <ConfirmDialog
        open={drop.open}
        onOpenChange={(v) =>
          updateDrop((d) => {
            d.open = v;
          })
        }
        title={t("postgres.db.dropTitle", {
          name: drop.name,
        })}
        message={t("postgres.db.dropWarn")}
        confirmText={drop.name}
        action={t("postgres.db.menu.drop")}
        busy={drop.busy}
        error={drop.error}
        onConfirm={doDrop}
      >
        <label className="flex cursor-pointer items-center gap-2 text-xs">
          <Checkbox
            checked={drop.dump}
            onCheckedChange={(v) =>
              updateDrop((d) => {
                d.dump = v === true;
              })
            }
          />
          {t("postgres.db.dropDump")}
        </label>
      </ConfirmDialog>
      {backups.sheet}
    </>
  );
}
