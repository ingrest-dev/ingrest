import { useTranslation } from "react-i18next";
import { useState, useEffect } from "react";
import { cn } from "@/lib/utils";
import { CircleAlert, CircleCheck } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { listRegistries, pullImage } from "@/api/gen";
import RuntimePicker from "@/components/containers/RuntimePicker";
import { ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/kit/dialog";
import { Field, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import { Spinner } from "@/components/kit/spinner";
import { describeError } from "@/composables/feedback";
import { useJobLog } from "@/composables/jobs";
import { useCurrentNode } from "@/composables/node";
import { formatBytes, runtimeNames } from "./ctr";
import { Chip } from "@/components/kit/chip";

type Runtime = string;
type Props = {
  image?: string;
  runtime?: Runtime;
  suggestions?: string[];
} & { open?: boolean; onOpenChange?: (value: boolean) => void };
export default function PullDialog({
  image,
  runtime,
  suggestions,
  open = false,
  onOpenChange,
}: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const node = useCurrentNode(open);
  const registries = useQuery({
    queryKey: ["registries"],
    queryFn: async () => (await listRegistries()).data.items,
    enabled: open,
  });
  const [ref_, setRef_] = useState("");
  const [rt, setRt] = useState<Runtime>("docker");
  const [registry, setRegistry] = useState("auto");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [jobId, setJobId] = useState<string>();
  const { job, lines, error: jobError } = useJobLog(jobId);
  const available = runtimeNames(node.data?.runtimes);
  const [wasOpen, setWasOpen] = useState(open);
  const [seenRuntimes, setSeenRuntimes] = useState(node.data?.runtimes);
  let currentRt = rt;
  if (wasOpen !== open) {
    setWasOpen(open);
    if (open) {
      currentRt = runtime ?? available[0] ?? "docker";
      setRef_(image ?? "");
      setRt(currentRt);
      setRegistry("auto");
      setError("");
      setJobId(undefined);
    }
  }
  if (seenRuntimes !== node.data?.runtimes) {
    setSeenRuntimes(node.data?.runtimes);
    if (available.length && !available.includes(currentRt)) setRt(available[0]!);
  }
  const LAYER_RE = /^([0-9a-f]{12}): (.+?)(?: (\d+)\/(\d+))?$/;
  const layers = (() => {
    const map = new Map<
      string,
      {
        id: string;
        status: string;
        current: number;
        total: number;
      }
    >();
    for (const l of lines) {
      const m = LAYER_RE.exec(l.line);
      if (!m) continue;
      const prev = map.get(m[1]!);
      map.set(m[1]!, {
        id: m[1]!,
        status: m[2]!,
        current: m[3] ? Number(m[3]) : (prev?.current ?? 0),
        total: m[4] ? Number(m[4]) : (prev?.total ?? 0),
      });
    }
    return [...map.values()].map((l) => {
      const done = /complete|exists/i.test(l.status);
      const pct = done ? 100 : l.total ? Math.round((l.current / l.total) * 100) : 0;
      return {
        ...l,
        done,
        pct,
        text: done
          ? l.status
          : l.total
            ? `${formatBytes(l.current)} / ${formatBytes(l.total)}`
            : l.status,
      };
    });
  })();
  const running = !!jobId && !!job && (job.status === "queued" || job.status === "running");
  const succeeded = job?.status === "succeeded";
  const failed = job?.status === "failed" || job?.status === "canceled";
  const total = layers.reduce((a, l) => a + l.total, 0);
  const digest = (() => {
    const last = lines.findLast((l) => l.line.startsWith("Done: "));
    return last ? last.line.slice(6) : "";
  })();
  useEffect(() => {
    if (succeeded)
      void qc.invalidateQueries({
        queryKey: ["images"],
      });
  }, [succeeded, qc]);
  async function submit() {
    if (!ref_.trim() || busy || running) return;
    setBusy(true);
    setError("");
    try {
      const res = await pullImage({
        body: {
          image: ref_.trim(),
          runtime: rt,
          ...(registry !== "auto"
            ? {
                registry_id: registry,
              }
            : {}),
        },
      });
      setJobId(res.data.job_id);
    } catch (err) {
      setError(describeError(err));
    } finally {
      setBusy(false);
    }
  }
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-[560px]">
        <DialogHeader>
          <DialogTitle>{t("images.pull.title")}</DialogTitle>
          <DialogDescription>{t("images.pull.hint")}</DialogDescription>
        </DialogHeader>
        <form
          id="pull-image"
          onSubmit={(e) => {
            e.preventDefault();
            void submit();
          }}
        >
          <FieldGroup className="gap-4">
            <Field>
              <FieldLabel htmlFor="pull-ref">{t("images.pull.image")}</FieldLabel>
              <Input
                className="font-mono"
                id="pull-ref"
                value={ref_}
                onChange={(e) => setRef_(e.target.value)}
                placeholder="ghcr.io/org/app:tag"
                autoComplete="off"
                spellCheck="false"
                disabled={running}
              />
              {!!suggestions?.length && (
                <div className="flex flex-wrap gap-1.5">
                  {suggestions.map((s) => (
                    <Chip
                      key={s}
                      disabled={running}
                      title={s}
                      onClick={() => {
                        setRef_(s);
                      }}
                      className="bg-muted/50 text-foreground/80 hover:bg-muted max-w-full font-mono font-normal"
                    >
                      <span className="truncate">{s}</span>
                    </Chip>
                  ))}
                </div>
              )}
            </Field>
            <div className="grid gap-3 sm:grid-cols-2">
              <Field>
                <FieldLabel>{t("containers.col.runtime")}</FieldLabel>
                <RuntimePicker
                  value={rt}
                  onValueChange={setRt}
                  runtimes={available}
                  disabled={running}
                />
              </Field>
              <Field>
                <FieldLabel>{t("images.pull.credentials")}</FieldLabel>
                <Select value={registry} onValueChange={setRegistry} disabled={running}>
                  <SelectTrigger className="w-full">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="auto">{t("images.pull.auto")}</SelectItem>
                    {(registries.data ?? []).map((r) => (
                      <SelectItem key={r.id} value={r.id}>
                        {r.name}
                        {" · "}
                        {r.host}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </Field>
            </div>
          </FieldGroup>
        </form>
        {jobId && (
          <div className="flex min-w-0 flex-col gap-2 rounded-lg border px-3.5 py-3 font-mono text-xs">
            {layers.map((l) => (
              <div
                key={l.id}
                className="grid grid-cols-[96px_1fr_auto] items-center gap-2.5 sm:grid-cols-[96px_1fr_150px]"
              >
                <span className="text-muted-foreground">{l.id}</span>
                <div className="bg-accent h-1 overflow-hidden rounded-sm">
                  <div
                    className={cn([
                      "h-full transition-[width] duration-300",
                      l.done ? "bg-success" : "bg-primary",
                    ])}
                    style={{ width: `${l.pct}%` }}
                  />
                </div>
                <span
                  className={cn([
                    "truncate text-right",
                    l.done ? "text-success" : "text-muted-foreground",
                  ])}
                >
                  {l.text}
                </span>
              </div>
            ))}
            {running && layers.length === 0 && (
              <span className="text-muted-foreground flex items-center gap-2 font-sans text-xs">
                <Spinner />
                {t("images.pull.starting")}
              </span>
            )}
            {succeeded && (
              <span className="text-success flex items-start gap-1.5 pt-1 font-sans text-xs break-all">
                <CircleCheck className="mt-0.5 size-3.5 shrink-0" />
                <span className="min-w-0">
                  {t("images.pull.done")}
                  {" · "}
                  {digest}
                  {total ? ` · ${formatBytes(total)}` : ""}
                </span>
              </span>
            )}
            {failed && (
              <span className="text-destructive flex items-start gap-1.5 pt-1 font-sans text-xs">
                <CircleAlert className="mt-0.5 size-3.5 shrink-0" />
                {job?.error || jobError}
              </span>
            )}
          </div>
        )}
        {error && <ErrorAlert>{error}</ErrorAlert>}
        <DialogFooter>
          <Button
            variant="outline"
            onClick={() => {
              onOpenChange?.(false);
            }}
          >
            {succeeded || running ? t("common.close") : t("common.cancel")}
          </Button>
          {!succeeded && (
            <Button
              type="submit"
              form="pull-image"
              disabled={!ref_.trim() || busy || running || !available.length}
            >
              {(busy || running) && <Spinner />}
              {running ? t("images.pull.loading") : "Pull"}
            </Button>
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
