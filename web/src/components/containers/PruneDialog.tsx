import { useTranslation } from "react-i18next";
import { useState, useEffect, useEffectEvent, useRef } from "react";
import { cn } from "@/lib/utils";
import { withSudo } from "@/composables/sudo";
import { Info } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { getJob, previewPrune, prune, type PruneCategory } from "@/api/gen";
import { ErrorAlert } from "@/components/kit/alert";
import JobLog from "@/components/JobLog";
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
import { Spinner } from "@/components/kit/spinner";
import { describeError, notifySuccess } from "@/composables/feedback";
import { queries } from "@/queries";
import { formatBytes } from "./ctr";
import SkeletonRows from "@/components/SkeletonRows";

type Key = PruneCategory["key"];
type PruneResult = { removed: number; freed: number; errors: string[] };
type Props = { open?: boolean; onOpenChange?: (value: boolean) => void };
export default function PruneDialog({ open = false, onOpenChange }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const DEFAULTS: Key[] = ["dangling", "images", "networks", "build_cache"];
  const preview = useQuery({
    queryKey: ["prune-preview"],
    queryFn: async () => (await previewPrune()).data.categories,
    enabled: open,
    staleTime: 0,
  });
  const [selected, setSelected] = useState(new Set<Key>(DEFAULTS));
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [jobId, setJobId] = useState<string>();
  const [wasOpen, setWasOpen] = useState(open);
  if (wasOpen !== open) {
    setWasOpen(open);
    if (open) {
      setSelected(new Set(DEFAULTS));
      setError("");
      setJobId(undefined);
      setBusy(false);
    }
  }
  const openedRef = useRef(open);
  const refetchPreview = useEffectEvent(() => void preview.refetch());
  useEffect(() => {
    if (openedRef.current === open) return;
    openedRef.current = open;
    if (open) refetchPreview();
  }, [open]);
  const categories = preview.data ?? [];
  const settings = useQuery({
    ...queries.containerSettings(),
    enabled: open,
  });
  const guard = settings.data?.prune.min_age_hours ?? 0;
  function sub(c: PruneCategory) {
    if (!c.count) return t("prune.nothing");
    const names = c.items.slice(0, 2).map((i) => i.name);
    return c.count > 2
      ? `${names.join(", ")} ${t("prune.more", { n: c.count - 2 })}`
      : names.join(", ");
  }
  function toggle(k: Key, v: boolean | "indeterminate") {
    const next = new Set(selected);
    if (v === true) next.add(k);
    else next.delete(k);
    setSelected(next);
  }
  const chosen = categories.filter((c) => selected.has(c.key) && c.count > 0);
  const total = chosen.reduce((a, c) => a + c.size, 0);
  async function run() {
    setBusy(true);
    setError("");
    setJobId(undefined);
    try {
      const res = (
        await withSudo(() =>
          prune({
            body: {
              categories: chosen.map((c) => c.key),
            },
          }),
        )
      ).data;
      setJobId(res.job_id);
    } catch (err) {
      setError(describeError(err));
      setBusy(false);
    }
  }
  async function finished(status: string) {
    setBusy(false);
    for (const key of [["containers"], ["images"], ["networks"], ["volumes"], ["disk-usage"]])
      void qc.invalidateQueries({
        queryKey: key,
      });
    if (status !== "succeeded" || !jobId) return void preview.refetch();
    try {
      const res = (await getJob({ path: { id: jobId } })).data.result as PruneResult | undefined;
      if (!res) return void preview.refetch();
      notifySuccess(t("prune.done", { n: res.removed, size: formatBytes(res.freed) }));
      if (!res.errors.length) onOpenChange?.(false);
      else void preview.refetch();
    } catch (err) {
      setError(describeError(err));
    }
  }
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-[520px]">
        <DialogHeader>
          <DialogTitle>{t("prune.title")}</DialogTitle>
          <DialogDescription className="flex gap-2 text-pretty">
            <Info className="mt-0.5 size-3.5 shrink-0" />
            {t("prune.hint")}
          </DialogDescription>
        </DialogHeader>
        {preview.isPending ? (
          <SkeletonRows count={4} row="h-12" />
        ) : preview.isError ? (
          <ErrorAlert>{describeError(preview.error)}</ErrorAlert>
        ) : (
          <div className="flex flex-col overflow-hidden rounded-lg border">
            {categories.map((c) => (
              <label
                key={c.key}
                className={cn([
                  "border-accent flex items-start gap-3 border-b px-3.5 py-2.5 last:border-b-0",
                  c.count ? "cursor-pointer" : "opacity-60",
                ])}
              >
                <Checkbox
                  checked={selected.has(c.key) && c.count > 0}
                  disabled={!c.count}
                  onCheckedChange={(v) => toggle(c.key, v)}
                  className="mt-0.5"
                />
                <span className="flex min-w-0 flex-1 flex-col">
                  <span className="text-sm font-medium">
                    {t(`prune.categories.${c.key}`)}
                    {c.key === "volumes" && (
                      <span className="text-destructive-fg ml-1.5 text-xs font-normal">
                        {t("prune.dataLoss")}
                      </span>
                    )}
                  </span>
                  <span className="text-muted-foreground truncate text-xs">{sub(c)}</span>
                  {(!!c.young || !!c.protected) && (
                    <span className="text-muted-foreground text-xs">
                      {[
                        c.young ? t("prune.young", { n: c.young, h: guard }) : "",
                        c.protected ? t("prune.protected", { n: c.protected }) : "",
                      ]
                        .filter(Boolean)
                        .join(" · ")}
                    </span>
                  )}
                </span>
                <span className="text-xs tabular-nums">
                  {c.count
                    ? c.size > 0
                      ? formatBytes(c.size)
                      : t("prune.count", { count: c.count })
                    : "—"}
                </span>
              </label>
            ))}
          </div>
        )}
        {error && <ErrorAlert>{error}</ErrorAlert>}
        <JobLog jobId={jobId} maxHeight="30vh" onFinished={(st) => void finished(st)} />
        <DialogFooter className="items-center sm:justify-between">
          <span className="text-muted-foreground text-xs">
            {t("prune.total", {
              size: formatBytes(total),
            })}
          </span>
          <div className="flex gap-2">
            <Button
              variant="outline"
              onClick={() => {
                onOpenChange?.(false);
              }}
            >
              {t("common.cancel")}
            </Button>
            <Button variant="destructive" disabled={!chosen.length || busy} onClick={run}>
              {busy && <Spinner />}
              {t("prune.run")}
            </Button>
          </div>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
