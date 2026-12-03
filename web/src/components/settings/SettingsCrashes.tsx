import { useState } from "react";
import { useTranslation } from "react-i18next";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { clearCrashes, deleteCrash, listCrashes, type CrashEntry } from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import EmptyRow from "@/components/EmptyRow";
import ListCard from "@/components/ListCard";
import CrashSheet from "@/components/settings/CrashSheet";
import { ErrorAlert } from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { formatDate, formatRelative } from "@/composables/datetime";
import { describeError, notifySuccess } from "@/composables/feedback";
import { tx } from "@/i18n";
import { useRoute, useRouter } from "@/lib/nav";
import { cn } from "@/lib/utils";
import { crashKindVariant, crashesKey } from "./crashes";

type Props = Record<string, never>;
export default function SettingsCrashes(_props: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const route = useRoute();
  const router = useRouter();
  const list = useQuery({
    queryKey: crashesKey,
    queryFn: async () => (await listCrashes()).data.items,
  });
  const items = list.data ?? [];
  const selectedId = typeof route.query.crash === "string" ? route.query.crash : "";
  const selected = items.find((c) => c.id === selectedId) ?? null;
  function openCrash(c: CrashEntry | null) {
    void router.patch({ crash: c?.id });
  }
  const [confirm, setConfirm] = useState<"" | "clear" | "delete">("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  function ask(kind: "clear" | "delete") {
    setError("");
    setConfirm(kind);
  }
  async function run() {
    setBusy(true);
    setError("");
    try {
      if (confirm === "clear") {
        await clearCrashes();
        notifySuccess(t("settings.crashes.cleared"));
      } else if (selected) {
        await deleteCrash({ path: { id: selected.id } });
        notifySuccess(t("settings.crashes.deleted"));
      }
      setConfirm("");
      openCrash(null);
      await qc.invalidateQueries({ queryKey: crashesKey });
    } catch (err) {
      setError(describeError(err));
    } finally {
      setBusy(false);
    }
  }
  return (
    <>
      <ListCard
        title={t("settings.crashes.title")}
        description={t("settings.crashes.hint")}
        action={
          items.length ? (
            <Button variant="outline" onClick={() => ask("clear")}>
              {t("settings.crashes.clear")}
            </Button>
          ) : undefined
        }
      >
        {list.isError ? (
          <ErrorAlert className="m-4 w-auto">{describeError(list.error)}</ErrorAlert>
        ) : (
          <Table className="min-w-[560px]">
            <TableHeader>
              <TableRow className="hover:bg-transparent">
                <TableHead className="pl-4">{t("settings.crashes.col.crash")}</TableHead>
                <TableHead>{t("settings.crashes.col.kind")}</TableHead>
                <TableHead>{t("settings.crashes.col.count")}</TableHead>
                <TableHead className="pr-4">{t("settings.crashes.col.last")}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {list.isPending ? (
                Array.from({ length: 3 }, (_, i) => i + 1).map((i) => (
                  <TableRow key={i}>
                    <TableCell colSpan={4}>
                      <Skeleton className="h-9" />
                    </TableCell>
                  </TableRow>
                ))
              ) : !items.length ? (
                <TableRow className="hover:bg-transparent">
                  <TableCell colSpan={4} className="p-0">
                    <EmptyRow>{t("settings.crashes.empty")}</EmptyRow>
                  </TableCell>
                </TableRow>
              ) : (
                items.map((c) => (
                  <TableRow
                    key={c.id}
                    onActivate={() => openCrash(c)}
                    className={cn("cursor-pointer", c.id === selectedId && "bg-muted/50")}
                  >
                    <TableCell className="max-w-[360px] pl-4">
                      <div className="flex min-w-0 flex-col gap-0.5">
                        <span className="truncate font-medium">{c.message}</span>
                        <span className="text-muted-foreground truncate font-mono text-xs">
                          {c.source}
                          {" · "}
                          {c.version}
                        </span>
                      </div>
                    </TableCell>
                    <TableCell>
                      <Badge variant={crashKindVariant(c.kind)}>
                        {tx(`settings.crashes.kinds.${c.kind}`)}
                      </Badge>
                    </TableCell>
                    <TableCell className="tabular-nums">
                      {t("settings.crashes.seen", { count: c.count })}
                    </TableCell>
                    <TableCell className="pr-4 whitespace-nowrap" title={formatDate(c.last_seen)}>
                      {formatRelative(c.last_seen)}
                    </TableCell>
                  </TableRow>
                ))
              )}
            </TableBody>
          </Table>
        )}
      </ListCard>
      <CrashSheet
        entry={selected}
        open={!!selected}
        onOpenChange={(v) => {
          if (!v) openCrash(null);
        }}
        onDelete={() => ask("delete")}
      />
      <ConfirmDialog
        open={!!confirm}
        onOpenChange={(v) => {
          if (!v) setConfirm("");
        }}
        title={t(
          confirm === "clear" ? "settings.crashes.clearTitle" : "settings.crashes.deleteTitle",
        )}
        message={
          confirm === "clear"
            ? t("settings.crashes.clearText", { count: items.length })
            : t("settings.crashes.deleteText")
        }
        action={confirm === "clear" ? t("settings.crashes.clear") : t("common.delete")}
        busy={busy}
        error={error}
        onConfirm={() => {
          void run();
        }}
      />
    </>
  );
}
