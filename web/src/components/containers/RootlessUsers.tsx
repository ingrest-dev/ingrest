import { useTranslation } from "react-i18next";
import { RouterLink } from "@/lib/nav";
import { useState } from "react";
import { useImmer } from "use-immer";
import { Box, CircleAlert, Info, Power, UserPlus } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { disableRootless, type RootlessUser } from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import EmptyRow from "@/components/EmptyRow";
import ListCard from "@/components/ListCard";
import StatusBadge from "@/components/StatusBadge";
import RootlessEnableDialog from "@/components/containers/RootlessEnableDialog";
import { Alert, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  ActionsTrigger,
} from "@/components/kit/dropdown-menu";
import { Skeleton } from "@/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { describeError, notifySuccess } from "@/composables/feedback";
import { isSudoCanceled, withSudo } from "@/composables/sudo";
import { queries } from "@/queries";

export default function RootlessUsers() {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const status = useQuery(queries.rootless());
  const data = status.data;
  const [enableOpen, setEnableOpen] = useState(false);
  const [disabling, updateDisabling] = useImmer({
    open: false,
    busy: false,
    error: "",
    user: undefined as RootlessUser | undefined,
  });
  function refresh() {
    void qc.invalidateQueries({
      queryKey: ["rootless"],
    });
    void qc.invalidateQueries({
      queryKey: ["nodes"],
    });
    void qc.invalidateQueries({
      queryKey: ["containers"],
    });
  }
  function askDisable(u: RootlessUser) {
    updateDisabling((d) => {
      Object.assign(d, {
        open: true,
        busy: false,
        error: "",
        user: u,
      });
    });
  }
  async function disable() {
    const u = disabling.user;
    if (!u) return;
    updateDisabling((d) => {
      d.busy = true;
    });
    updateDisabling((d) => {
      d.error = "";
    });
    try {
      await withSudo(() =>
        disableRootless({
          path: {
            id: u.id,
          },
        }),
      );
      updateDisabling((d) => {
        d.open = false;
      });
      notifySuccess(
        t("rootless.disabled", {
          name: u.name,
        }),
      );
      refresh();
    } catch (err) {
      if (isSudoCanceled(err)) return;
      updateDisabling((d) => {
        d.error = describeError(err);
      });
    } finally {
      updateDisabling((d) => {
        d.busy = false;
      });
    }
  }
  return (
    <>
      {status.isError ? (
        <ErrorAlert>{describeError(status.error)}</ErrorAlert>
      ) : status.isPending ? (
        <Skeleton className="h-[160px] rounded-lg" />
      ) : (
        data && (
          <div className="flex flex-col gap-4">
            {!data.available && (
              <Alert variant="warning">
                <CircleAlert />
                <AlertDescription>{t("rootless.notReady")}</AlertDescription>
              </Alert>
            )}
            <div className="flex justify-end">
              <Button
                disabled={!data.available}
                onClick={() => {
                  setEnableOpen(true);
                }}
              >
                <UserPlus />
                {t("rootless.enable")}
              </Button>
            </div>
            <ListCard>
              <div className="overflow-x-auto">
                <Table className="min-w-[760px]">
                  <TableHeader>
                    <TableRow className="hover:bg-transparent">
                      <TableHead className="pl-4">{t("rootless.user")}</TableHead>
                      <TableHead>{t("rootless.runtime")}</TableHead>
                      <TableHead>{t("rootless.state")}</TableHead>
                      <TableHead>{t("rootless.containers")}</TableHead>
                      <TableHead>subuid</TableHead>
                      <TableHead className="pr-4" />
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {data.users.length === 0 && (
                      <TableRow className="hover:bg-transparent">
                        <TableCell colSpan={6} className="p-0">
                          <EmptyRow>
                            {t("rootless.empty")}
                            {". "}
                            {t("rootless.emptyHint")}
                          </EmptyRow>
                        </TableCell>
                      </TableRow>
                    )}
                    {data.users.map((u) => (
                      <TableRow key={u.id}>
                        <TableCell className="pl-4">
                          <div className="flex flex-col">
                            <span className="text-sm font-medium">
                              {u.name}{" "}
                              <span className="text-muted-foreground font-normal">
                                {"· uid "}
                                {u.uid}
                              </span>
                            </span>
                            <span className="text-muted-foreground font-mono text-xs">
                              {u.home}
                            </span>
                          </div>
                        </TableCell>
                        <TableCell className="font-mono">{u.runtime}</TableCell>
                        <TableCell>
                          <div className="flex max-w-[260px] flex-col items-start gap-0.5">
                            <StatusBadge
                              tone={u.active ? "ok" : "err"}
                              detail={u.active ? u.version : undefined}
                            >
                              {u.active ? t("rootless.active") : t("rootless.inactive")}
                            </StatusBadge>
                            {u.error ? (
                              <span
                                title={u.error}
                                className="text-destructive-fg truncate text-xs"
                              >
                                {u.error}
                              </span>
                            ) : (
                              !u.linger && (
                                <span className="text-warning-fg text-xs">
                                  {t("rootless.noLinger")}
                                </span>
                              )
                            )}
                          </div>
                        </TableCell>
                        <TableCell className="tabular-nums">
                          {t("rootless.running", {
                            running: u.running,
                            total: u.containers,
                          })}
                        </TableCell>
                        <TableCell className="text-muted-foreground font-mono text-xs">
                          {u.subuids || "—"}
                        </TableCell>
                        <TableCell className="pr-4">
                          <div className="flex justify-end gap-1">
                            <Button
                              variant="ghost"
                              size="icon-sm"
                              render={
                                <RouterLink
                                  to={{
                                    path: "/containers",
                                    query: {
                                      runtime: u.runtime,
                                    },
                                  }}
                                  title={t("rootless.containers")}
                                  aria-label={t("rootless.containers")}
                                />
                              }
                              nativeButton={false}
                            >
                              <Box />
                            </Button>
                            <DropdownMenu>
                              <ActionsTrigger />
                              <DropdownMenuContent align="end">
                                <DropdownMenuItem
                                  variant="destructive"
                                  onClick={() => {
                                    askDisable(u);
                                  }}
                                >
                                  <Power />
                                  {t("rootless.disable")}
                                </DropdownMenuItem>
                              </DropdownMenuContent>
                            </DropdownMenu>
                          </div>
                        </TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
              </div>
              <div className="text-muted-foreground flex items-start gap-1.5 border-t px-4 py-3 text-sm">
                <Info className="mt-0.5 size-3 shrink-0" />
                {t("rootless.usersHint")}
              </div>
            </ListCard>
          </div>
        )
      )}
      {data && (
        <RootlessEnableDialog
          open={enableOpen}
          onOpenChange={setEnableOpen}
          status={data}
          onEnabled={refresh}
        />
      )}
      <ConfirmDialog
        open={disabling.open}
        onOpenChange={(v) =>
          updateDisabling((d) => {
            d.open = v;
          })
        }
        icon={Power}
        title={t("rootless.disableTitle", {
          name: disabling.user?.name ?? "",
        })}
        message={t("rootless.disableText")}
        confirmText={disabling.user?.name}
        action={t("rootless.disable")}
        busy={disabling.busy}
        error={disabling.error}
        onConfirm={disable}
      />
    </>
  );
}
