import { DisabledHint } from "@/components/kit/disabled-hint";
import { useTranslation } from "react-i18next";
import FormActions from "@/components/FormActions";
import { useState } from "react";
import { useBackupRestore } from "@/components/backups/ObjectBackups";
import { RouterLink } from "@/lib/nav";
import { cn } from "@/lib/utils";
import { Badge } from "@/components/kit/badge";
import { withSudo } from "@/composables/sudo";
import { ArchiveRestore, Plus } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { createVolume, deleteVolume, type VolumeItem } from "@/api/gen";
import RuntimePicker from "@/components/containers/RuntimePicker";
import ConfirmDialog from "@/components/ConfirmDialog";
import EmptyRow from "@/components/EmptyRow";
import ListCard from "@/components/ListCard";
import PageHeader from "@/components/PageHeader";
import SegmentedControl from "@/components/SegmentedControl";
import RuntimeIcon from "@/components/containers/RuntimeIcon";
import { formatBytes, useRuntimeEvents, runtimeNames } from "@/components/containers/ctr";
import { ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody } from "@/components/kit/sheet-layout";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuGroup,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  ActionsTrigger,
} from "@/components/kit/dropdown-menu";
import { Field, FieldGroup, FieldLabel } from "@/components/ui/field";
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
import { copyText, describeError, notifySuccess } from "@/composables/feedback";
import { queries } from "@/queries";
import { useCurrentNode } from "@/composables/node";
import SearchInput from "@/components/SearchInput";

type Runtime = string;
type Props = Record<string, never>;
export default function VolumesPage(_props: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  useRuntimeEvents();
  const list = useQuery(queries.volumes());
  const node = useCurrentNode();
  const items = list.data ?? [];
  const runtimes = runtimeNames(node.data?.runtimes);
  const [q, setQ] = useState("");
  const [scope, setScope] = useState<"all" | "unprotected">("all");
  const needsBackup = (v: VolumeItem) => !v.system && !v.anonymous && !v.backups.length;
  const backups = useBackupRestore();
  const fromBackup = (v: VolumeItem) =>
    v.runtime === "docker" && v.backups.length
      ? backups.find([{ kind: "volume", name: v.name }])
      : undefined;
  const unprotected = items.filter(needsBackup).length;
  const scopeOptions: { value: "all" | "unprotected"; label: string }[] = [
    {
      value: "all",
      label: t("volumes.scopeAll"),
    },
    {
      value: "unprotected",
      label: t("volumes.scopeUnprotected", { n: unprotected }),
    },
  ];
  const filtered = (() => {
    const needle = q.trim().toLowerCase();
    return items.filter(
      (v) =>
        (scope === "all" || needsBackup(v)) &&
        (!needle ||
          v.name.toLowerCase().includes(needle) ||
          v.containers.some((c) => c.name.toLowerCase().includes(needle))),
    );
  })();
  const totalSize = items.reduce((a, v) => a + Math.max(0, v.size), 0);
  function dot(state: string) {
    if (state === "running") return "bg-success";
    if (state === "restarting" || state === "dead") return "bg-destructive";
    if (state === "paused") return "bg-info";
    return "bg-muted-foreground/40";
  }
  function displayName(v: VolumeItem) {
    return v.anonymous ? `${v.name.slice(0, 12)}…` : v.name;
  }
  const [createOpen, setCreateOpen] = useState(false);
  const [createName, setCreateName] = useState("");
  const [createRuntime, setCreateRuntime] = useState<Runtime>("docker");
  const [createBusy, setCreateBusy] = useState(false);
  const [createError, setCreateError] = useState("");
  function openCreate() {
    setCreateName("");
    setCreateRuntime(runtimes[0] ?? "docker");
    setCreateError("");
    setCreateOpen(true);
  }
  async function create() {
    setCreateBusy(true);
    setCreateError("");
    try {
      const res = await createVolume({
        body: {
          runtime: createRuntime,
          name: createName.trim(),
        },
      });
      setCreateOpen(false);
      notifySuccess(
        t("volumes.created", {
          name: res.data.name,
        }),
      );
      void qc.invalidateQueries({
        queryKey: ["volumes"],
      });
    } catch (err) {
      setCreateError(describeError(err));
    } finally {
      setCreateBusy(false);
    }
  }
  const [removeTarget, setRemoveTarget] = useState<VolumeItem | null>(null);
  const [removeOpen, setRemoveOpen] = useState(false);
  const [removeBusy, setRemoveBusy] = useState(false);
  const [removeError, setRemoveError] = useState("");
  function askRemove(v: VolumeItem) {
    setRemoveTarget(v);
    setRemoveError("");
    setRemoveOpen(true);
  }
  async function remove() {
    const v = removeTarget;
    if (!v) return;
    setRemoveBusy(true);
    setRemoveError("");
    try {
      await withSudo(() =>
        deleteVolume({
          path: {
            id: v.name,
          },
          query: {
            runtime: v.runtime,
          },
        }),
      );
      setRemoveOpen(false);
      notifySuccess(
        t("volumes.removed", {
          name: displayName(v),
        }),
      );
      void qc.invalidateQueries({
        queryKey: ["volumes"],
      });
      void qc.invalidateQueries({
        queryKey: ["disk-usage"],
      });
    } catch (err) {
      setRemoveError(describeError(err));
    } finally {
      setRemoveBusy(false);
    }
  }
  return (
    <>
      <PageHeader title={t("volumes.title")} subtitle={t("volumes.subtitle")}>
        <DisabledHint reason={runtimes.length ? undefined : t("dashboard.containers.noRuntime")}>
          <Button disabled={!runtimes.length} onClick={openCreate}>
            <Plus />
            {t("volumes.create")}
          </Button>
        </DisabledHint>
      </PageHeader>
      <div className="flex flex-wrap items-center gap-2">
        <SearchInput
          className="w-full sm:w-[280px]"
          value={q}
          onValueChange={setQ}
          placeholder={t("volumes.search")}
        />
        {unprotected > 0 && (
          <SegmentedControl value={scope} onValueChange={setScope} options={scopeOptions} />
        )}
        {items.length > 0 && (
          <span className="text-muted-foreground ml-auto text-xs">
            {t("volumes.summary", { count: items.length, size: formatBytes(totalSize) })}
          </span>
        )}
      </div>
      {list.isError && <ErrorAlert>{describeError(list.error)}</ErrorAlert>}
      <ListCard>
        <Table className="min-w-[860px]">
          <TableHeader>
            <TableRow className="hover:bg-transparent">
              <TableHead className="pl-4">{t("volumes.col.volume")}</TableHead>
              <TableHead>{t("volumes.col.attached")}</TableHead>
              <TableHead>{t("volumes.col.backup")}</TableHead>
              <TableHead className="text-right">{t("images.col.size")}</TableHead>
              <TableHead className="w-10" />
            </TableRow>
          </TableHeader>
          <TableBody>
            {list.isPending ? (
              Array.from({ length: 4 }, (_, i) => i + 1).map((i) => (
                <TableRow key={i}>
                  <TableCell colSpan={5}>
                    <Skeleton className="h-8" />
                  </TableCell>
                </TableRow>
              ))
            ) : !filtered.length ? (
              <TableRow className="hover:bg-transparent">
                <TableCell colSpan={5} className="p-0">
                  <EmptyRow>
                    {items.length ? t("volumes.emptyFilter") : t("volumes.empty")}
                  </EmptyRow>
                </TableCell>
              </TableRow>
            ) : (
              filtered.map((v) => (
                <TableRow key={`${v.runtime}:${v.name}`}>
                  <TableCell className="max-w-[420px] pl-4">
                    <div className="flex min-w-0 items-start gap-2">
                      <RuntimeIcon
                        kind={v.runtime}
                        className="text-muted-foreground mt-0.5 size-3.5 shrink-0"
                      />
                      <div className="flex min-w-0 flex-col gap-0.5">
                        <span className="flex items-center gap-1.5">
                          <span title={v.name} className="truncate text-xs font-medium">
                            {displayName(v)}
                          </span>
                          {v.system ? (
                            <Badge variant="outline">{t("containers.system")}</Badge>
                          ) : (
                            v.anonymous && <Badge variant="outline">{t("volumes.anonymous")}</Badge>
                          )}
                        </span>
                        <span
                          title={v.mountpoint}
                          className="text-muted-foreground truncate font-mono text-xs"
                        >
                          {v.mountpoint}
                        </span>
                      </div>
                    </div>
                  </TableCell>
                  <TableCell>
                    {v.containers.length ? (
                      <div className="flex flex-col gap-0.5">
                        {v.containers.map((c) => (
                          <RouterLink
                            key={c.id}
                            to={{
                              path: "/containers",
                              query: {
                                c: c.id,
                              },
                            }}
                            className="flex items-center gap-1.5 text-xs hover:underline"
                          >
                            <span
                              className={cn(["size-1.5 shrink-0 rounded-full", dot(c.state)])}
                            />
                            {c.name}
                            <span className="text-muted-foreground">→</span>
                            <span className="text-muted-foreground truncate font-mono text-xs">
                              {c.destination}
                            </span>
                          </RouterLink>
                        ))}
                      </div>
                    ) : (
                      <Badge variant="outline">{t("volumes.detached")}</Badge>
                    )}
                  </TableCell>
                  <TableCell>
                    {v.backups.length ? (
                      <div className="flex flex-wrap gap-1">
                        {v.backups.map((b) => (
                          <RouterLink
                            key={b}
                            to="/backups"
                            className="bg-success/10 text-success border-success/40 inline-flex h-5 items-center gap-1 rounded-md border px-1.5 text-xs hover:underline"
                          >
                            <ArchiveRestore className="size-3" />
                            {b}
                          </RouterLink>
                        ))}
                      </div>
                    ) : needsBackup(v) ? (
                      <Badge variant="warning">{t("volumes.noBackup")}</Badge>
                    ) : (
                      <span className="text-muted-foreground text-xs">—</span>
                    )}
                  </TableCell>
                  <TableCell className="text-right tabular-nums">
                    {v.size >= 0 ? formatBytes(v.size) : "—"}
                  </TableCell>
                  <TableCell className="pr-3">
                    <DropdownMenu>
                      <ActionsTrigger label={t("containers.menu")} />
                      <DropdownMenuContent align="end">
                        <DropdownMenuGroup>
                          <DropdownMenuLabel className="truncate font-mono text-xs font-normal">
                            {displayName(v)}
                          </DropdownMenuLabel>
                          <DropdownMenuItem
                            onClick={() => {
                              void copyText(v.mountpoint);
                            }}
                          >
                            {t("volumes.copyPath")}
                          </DropdownMenuItem>
                          {fromBackup(v) ? (
                            <DropdownMenuItem
                              onClick={() => {
                                backups.open(fromBackup(v)!);
                              }}
                            >
                              {t("backups.object.menu")}
                            </DropdownMenuItem>
                          ) : null}
                        </DropdownMenuGroup>
                        <DropdownMenuSeparator />
                        <DropdownMenuItem
                          variant="destructive"
                          disabled={v.system || v.containers.length > 0}
                          onClick={() => {
                            askRemove(v);
                          }}
                        >
                          {t("common.delete")}
                        </DropdownMenuItem>
                      </DropdownMenuContent>
                    </DropdownMenu>
                  </TableCell>
                </TableRow>
              ))
            )}
          </TableBody>
        </Table>
      </ListCard>
      <Sheet open={createOpen} onOpenChange={setCreateOpen}>
        <SheetContent>
          <SheetHeader>
            <SheetTitle>{t("volumes.create")}</SheetTitle>
            <SheetDescription>{t("volumes.createHint")}</SheetDescription>
          </SheetHeader>
          <SheetBody className="gap-4 p-5">
            <form
              id="vol-create"
              onSubmit={(e) => {
                e.preventDefault();
                void create();
              }}
            >
              <FieldGroup className="gap-4">
                {runtimes.length > 1 && (
                  <Field>
                    <FieldLabel>{t("containers.col.runtime")}</FieldLabel>
                    <RuntimePicker
                      value={createRuntime}
                      onValueChange={setCreateRuntime}
                      runtimes={runtimes}
                    />
                  </Field>
                )}
                <Field>
                  <FieldLabel htmlFor="vol-name">{t("networks.name")}</FieldLabel>
                  <Input
                    className="font-mono"
                    id="vol-name"
                    value={createName}
                    onChange={(e) => setCreateName(e.target.value)}
                    autoComplete="off"
                    required
                    maxLength={128}
                    placeholder="app-data"
                  />
                </Field>
              </FieldGroup>
            </form>
            {createError && <ErrorAlert>{createError}</ErrorAlert>}
          </SheetBody>
          <SheetFooter>
            <FormActions
              form="vol-create"
              busy={createBusy}
              disabled={!createName.trim()}
              onCancel={() => setCreateOpen(false)}
            >
              {t("common.create")}
            </FormActions>
          </SheetFooter>
        </SheetContent>
      </Sheet>
      <ConfirmDialog
        open={removeOpen}
        onOpenChange={setRemoveOpen}
        title={t("volumes.removeTitle", {
          name: removeTarget ? displayName(removeTarget) : "",
        })}
        message={
          removeTarget?.backups.length
            ? t("volumes.removeBackedHint", {
                sets: removeTarget.backups.join(", "),
              })
            : t("volumes.removeHint")
        }
        confirmText={removeTarget && !removeTarget.anonymous ? removeTarget.name : undefined}
        busy={removeBusy}
        error={removeError}
        onConfirm={remove}
      />
      {backups.sheet}
    </>
  );
}
