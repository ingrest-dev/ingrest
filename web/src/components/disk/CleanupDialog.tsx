import JobDialog from "@/components/JobDialog";
import { useTranslation } from "react-i18next";
import { RouterLink } from "@/lib/nav";
import { useImmer } from "use-immer";
import { useState } from "react";
import { cn } from "@/lib/utils";
import { ChevronRight, Eraser } from "lucide-react";
import { useQuery } from "@tanstack/react-query";
import { previewCleanup, runCleanup, type CleanupTask } from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import { formatBytes } from "@/components/containers/ctr";
import { ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/kit/dialog";
import { describeError } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import { RowButton } from "@/components/kit/row-button";
import SkeletonRows from "@/components/SkeletonRows";

type TaskKey = CleanupTask["key"];
type Props = { open: boolean; onOpenChange?: (value: boolean) => void; onCleaned?: () => void };
export default function CleanupDialog({ open, onOpenChange, onCleaned }: Props) {
  const { t } = useTranslation();
  const preview = useQuery({
    queryKey: ["cleanup-preview"],
    queryFn: async () => (await previewCleanup()).data.tasks,
    refetchOnWindowFocus: false,
    enabled: open,
  });
  const tasks = preview.data ?? [];
  const [selected, updateSelected] = useImmer<TaskKey[]>([]);
  const [expanded, setExpanded] = useState<TaskKey | null>(null);
  const [seenData, setSeenData] = useState<CleanupTask[] | undefined | null>(null);
  if (preview.data !== seenData) {
    const list = preview.data;
    setSeenData(list);
    if (list && !selected.length)
      updateSelected(
        list
          .filter(
            (x) =>
              x.size > 0 &&
              ["web_logs", "dangling", "build_cache", "journal", "apt_cache"].includes(x.key),
          )
          .map((x) => x.key),
      );
  }
  const selectedSize = tasks
    .filter((x) => selected.includes(x.key))
    .reduce((n, x) => n + x.size, 0);
  function toggleTask(k: TaskKey, v: boolean | "indeterminate") {
    if (v === true && !selected.includes(k))
      updateSelected((d) => {
        d.push(k);
      });
    if (v !== true) updateSelected(selected.filter((x) => x !== k));
  }
  const [confirmOpen, setConfirmOpen] = useState(false);
  const [cleaning, setCleaning] = useState(false);
  const [cleanError, setCleanError] = useState("");
  const [job, updateJob] = useImmer({
    open: false,
    id: "",
  });
  const confirmItems = tasks
    .filter((x) => selected.includes(x.key))
    .map((x) => ({
      text: `${t(`disk.tasks.${x.key}.title`)} — ${x.size ? formatBytes(x.size) : t("disk.unknownSize")}`,
    }));
  async function clean() {
    setCleaning(true);
    setCleanError("");
    try {
      const { data } = await withSudo(() =>
        runCleanup({
          body: {
            tasks: selected,
          },
        }),
      );
      setConfirmOpen(false);
      onOpenChange?.(false);
      updateJob((d) => {
        d.id = data.job_id;
        d.open = true;
      });
    } catch (e) {
      setCleanError(describeError(e));
    } finally {
      setCleaning(false);
    }
  }
  function cleaned() {
    updateSelected([]);
    onCleaned?.();
  }
  return (
    <>
      <Dialog open={open} onOpenChange={onOpenChange}>
        <DialogContent className="sm:max-w-[560px]">
          <DialogHeader>
            <DialogTitle>{t("disk.cleanupTitle")}</DialogTitle>
            <DialogDescription>
              {t("disk.cleanupHint")}{" "}
              <RouterLink to="/cron" className="underline underline-offset-2">
                {t("nav.cron")}
              </RouterLink>
            </DialogDescription>
          </DialogHeader>
          {preview.isPending ? (
            <SkeletonRows count={6} />
          ) : preview.isError ? (
            <ErrorAlert>{describeError(preview.error)}</ErrorAlert>
          ) : (
            <div className="flex max-h-[60vh] flex-col overflow-y-auto rounded-lg border">
              {tasks.map((x) => (
                <div key={x.key} className="border-b last:border-b-0">
                  <div className="flex items-center gap-3 px-3 py-2.5">
                    <Checkbox
                      checked={selected.includes(x.key)}
                      aria-label={t(`disk.tasks.${x.key}.title`)}
                      onCheckedChange={(v) => toggleTask(x.key, v)}
                    />
                    <RowButton
                      disabled={!x.items.length}
                      onClick={() => {
                        setExpanded(expanded === x.key ? null : x.key);
                      }}
                      className="flex min-w-0 flex-1 flex-col text-left"
                    >
                      <span className="flex items-center gap-1.5 text-sm font-medium">
                        {t(`disk.tasks.${x.key}.title`)}{" "}
                        {x.items.length ? (
                          <ChevronRight
                            className={cn([
                              "text-muted-foreground size-3.5 transition-transform",
                              expanded === x.key && "rotate-90",
                            ])}
                          />
                        ) : null}
                      </span>
                      <span className="text-muted-foreground truncate text-sm">
                        {t(`disk.tasks.${x.key}.hint`)}
                      </span>
                    </RowButton>
                    {x.error ? (
                      <span
                        title={x.error}
                        className="text-destructive-fg max-w-[160px] truncate text-xs"
                      >
                        {x.error}
                      </span>
                    ) : null}
                    <span className="text-muted-foreground w-16 shrink-0 text-right text-xs tabular-nums">
                      {x.count ? t("disk.items", { count: x.count }) : ""}
                    </span>
                    <span
                      className={cn([
                        "w-16 shrink-0 text-right text-xs tabular-nums",
                        !x.size && "text-muted-foreground",
                      ])}
                    >
                      {x.size ? formatBytes(x.size) : x.count ? t("disk.unknownSize") : "—"}
                    </span>
                  </div>
                  {expanded === x.key ? (
                    <div className="bg-muted/50 flex max-h-[240px] flex-col overflow-y-auto py-2 pr-3 pl-10">
                      {x.items.map((it) => (
                        <div
                          key={it.name}
                          className="flex justify-between gap-3 py-0.5 font-mono text-xs"
                        >
                          <span className="truncate">{it.name}</span>
                          {it.size ? (
                            <span className="text-muted-foreground shrink-0 tabular-nums">
                              {formatBytes(it.size)}
                            </span>
                          ) : null}
                        </div>
                      ))}
                      {x.count > x.items.length ? (
                        <span className="text-muted-foreground pt-1 text-xs">
                          {t("disk.more", { n: x.count - x.items.length })}
                        </span>
                      ) : null}
                    </div>
                  ) : null}
                </div>
              ))}
            </div>
          )}
          <DialogFooter>
            <Button
              type="button"
              variant="outline"
              onClick={() => {
                onOpenChange?.(false);
              }}
            >
              {t("common.cancel")}
            </Button>
            <Button
              type="button"
              disabled={!selected.length || preview.isFetching}
              onClick={() => {
                setConfirmOpen(true);
              }}
            >
              <Eraser />
              {selected.length
                ? t("disk.cleanSelected", {
                    size: formatBytes(selectedSize),
                  })
                : t("disk.cleanNothing")}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
      <ConfirmDialog
        open={confirmOpen}
        onOpenChange={setConfirmOpen}
        title={t("disk.confirmTitle")}
        message={t("disk.confirmMessage")}
        items={confirmItems}
        action={t("disk.cleanAction")}
        busy={cleaning}
        error={cleanError}
        onConfirm={clean}
      />
      <JobDialog
        open={job.open}
        onOpenChange={(v) =>
          updateJob((d) => {
            d.open = v;
          })
        }
        title={t("disk.jobTitle")}
        hint={t("disk.jobHint")}
        jobId={job.id}
        onFinished={cleaned}
      />
    </>
  );
}
