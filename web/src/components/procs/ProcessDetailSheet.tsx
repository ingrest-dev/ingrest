import FactGrid from "@/components/FactGrid";
import EmptyRow from "@/components/EmptyRow";
import { useEventListener, nextTick } from "@/lib/hooks";
import { useTranslation } from "react-i18next";
import { useState, useRef, useEffect, useEffectEvent } from "react";
import { cn } from "@/lib/utils";
import {
  ArrowDown,
  Check,
  Copy,
  FileX,
  Pencil,
  Play,
  RotateCw,
  Square,
  Trash2,
} from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  deleteProcess,
  getProcessFiles,
  listProcessLogs,
  processAction,
  type ProcLogLine,
  type Process,
} from "@/api/gen";
import CodeView from "@/components/CodeView";
import ConfirmDialog from "@/components/ConfirmDialog";
import StatusBadge from "@/components/StatusBadge";
import { formatBytes } from "@/components/containers/ctr";
import { cpuText, isRunning, priorityTone, procTone } from "@/components/procs/procs";
import { ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { CodeBlock, CodeBlockContent, CodeBlockLine } from "@/components/kit/code-block";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  ActionsTrigger,
} from "@/components/kit/dropdown-menu";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { Spinner } from "@/components/kit/spinner";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/kit/tabs";
import { formatDateTime, formatDuration } from "@/composables/datetime";
import { describeError, notifyError, notifySuccess, writeText } from "@/composables/feedback";
import { tx } from "@/i18n";

type Props = {
  proc: Process | null;
} & { open?: boolean; onOpenChange?: (value: boolean) => void; onEdit?: (proc: Process) => void };
export default function ProcessDetailSheet({ proc, open = false, onOpenChange, onEdit }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const [tab, setTab] = useState("logs");
  const [busy, setBusy] = useState("");
  const [copied, setCopied] = useState(false);
  const id = proc?.id ?? "";
  const [lines, setLines] = useState<ProcLogLine[]>([]);
  const [logError, setLogError] = useState("");
  const [box, setBox] = useState<HTMLPreElement | null>(null);
  const boxRef = useRef<HTMLPreElement | null>(null);
  const [follow, setFollow] = useState(true);
  const loading = useRef(false);
  function bindBox(el: HTMLPreElement | null) {
    boxRef.current = el;
    setBox(el);
  }
  const runKey = open && id ? id : null;
  const [prevRun, setPrevRun] = useState(runKey);
  if (runKey !== prevRun) {
    setPrevRun(runKey);
    if (runKey) {
      setLines([]);
      setFollow(true);
    }
  }
  async function poll(reset = false) {
    if (!id || loading.current) return;
    loading.current = true;
    try {
      const after = reset ? undefined : lines[lines.length - 1]?.cursor;
      const { data } = await listProcessLogs({
        path: {
          id: id,
        },
        query: {
          lines: after ? 1000 : 300,
          after,
        },
      });
      setLines((prev) => (reset ? data.items : [...prev, ...data.items].slice(-2000)));
      setLogError("");
      if (follow && data.items.length) {
        await nextTick();
        const el = boxRef.current;
        if (el) el.scrollTop = el.scrollHeight;
      }
    } catch (e) {
      setLogError(describeError(e));
    } finally {
      loading.current = false;
    }
  }
  const startPolling = useEffectEvent(() => {
    void poll(true);
  });
  const pollTick = useEffectEvent(() => {
    void poll();
  });
  useEffect(() => {
    if (!open || !id) return;
    const first = setTimeout(() => startPolling(), 0);
    const timer = setInterval(() => pollTick(), 3000);
    return () => {
      clearTimeout(first);
      clearInterval(timer);
    };
  }, [open, id]);
  useEventListener(box, "scroll", () => {
    const e = boxRef.current;
    if (e) setFollow(e.scrollHeight - e.scrollTop - e.clientHeight < 24);
  });
  async function copy() {
    if (!(await writeText(lines.map((l) => l.message).join("\n")))) return;
    setCopied(true);
    setTimeout(() => {
      setCopied(false);
    }, 1500);
  }
  function toBottom() {
    const el = boxRef.current;
    if (el) el.scrollTop = el.scrollHeight;
    setFollow(true);
  }
  const files = useQuery({
    queryKey: ["process-files", id, proc?.updated_at],
    queryFn: async () =>
      (
        await getProcessFiles({
          path: {
            id: id,
          },
        })
      ).data,
    enabled: open && tab === "unit" && !!id,
  });
  const stats = (() => {
    const s = proc?.status;
    if (!s) return [];
    return [
      {
        k: "PID",
        v: s.pid ? String(s.pid) : "—",
      },
      {
        k: t("procs.uptime"),
        v: s.since ? formatDuration(s.since) : "—",
      },
      {
        k: t("procs.cols.memory"),
        v: s.memory !== undefined ? formatBytes(s.memory) : "—",
      },
      {
        k: "CPU",
        v: cpuText(s.cpu),
      },
      {
        k: t("procs.cols.restarts"),
        v: String(s.restarts),
      },
    ];
  })();
  async function act(action: "start" | "stop" | "restart") {
    if (!proc) return;
    setBusy(action);
    try {
      await processAction({
        path: {
          id: proc.id,
          action,
        },
      });
      notifySuccess(
        t(`procs.done.${action}`, {
          name: proc.name,
        }),
      );
    } catch (e) {
      notifyError(e);
    } finally {
      setBusy("");
      void qc.invalidateQueries({
        queryKey: ["processes"],
      });
      void poll();
    }
  }
  const [confirmOpen, setConfirmOpen] = useState(false);
  const [deleteError, setDeleteError] = useState("");
  async function remove() {
    if (!proc) return;
    setBusy("delete");
    setDeleteError("");
    try {
      await deleteProcess({
        path: {
          id: proc.id,
        },
      });
      notifySuccess(
        t("procs.deleted", {
          name: proc.name,
        }),
      );
      setConfirmOpen(false);
      onOpenChange?.(false);
      void qc.invalidateQueries({
        queryKey: ["processes"],
      });
    } catch (err) {
      setDeleteError(describeError(err));
    } finally {
      setBusy("");
    }
  }
  function time(at: string) {
    return formatDateTime(at, {
      year: false,
    });
  }
  return (
    <>
      <Sheet open={open} onOpenChange={onOpenChange}>
        <SheetContent size="lg">
          <SheetHeader>
            <div className="flex items-start gap-3">
              <div className="flex min-w-0 flex-1 flex-col gap-1">
                <div className="flex flex-wrap items-center gap-2">
                  <SheetTitle className="truncate">{proc?.name}</SheetTitle>
                  {proc ? (
                    <StatusBadge tone={procTone(proc)}>
                      {tx(`procs.states.${proc.status.active}`, { n: proc.status.active })}
                    </StatusBadge>
                  ) : null}
                </div>
                <SheetDescription className="truncate font-mono text-xs">
                  {proc?.unit}
                </SheetDescription>
              </div>
              {proc ? (
                <div className="flex shrink-0 gap-1">
                  {isRunning(proc) ? (
                    <Button
                      variant="outline"
                      disabled={!!busy}
                      onClick={() => {
                        void act("stop");
                      }}
                    >
                      {busy === "stop" ? <Spinner swap /> : <Square />}
                      {t("procs.stop")}
                    </Button>
                  ) : (
                    <Button
                      variant="outline"
                      disabled={!!busy}
                      onClick={() => {
                        void act("start");
                      }}
                    >
                      {busy === "start" ? <Spinner swap /> : <Play />}
                      {t("procs.start")}
                    </Button>
                  )}
                  <Button
                    variant="outline"
                    size="icon"
                    title={t("procs.restartNow")}
                    aria-label={t("procs.restartNow")}
                    disabled={!!busy}
                    onClick={() => {
                      void act("restart");
                    }}
                  >
                    {busy === "restart" ? <Spinner swap /> : <RotateCw />}
                  </Button>
                  <DropdownMenu>
                    <ActionsTrigger header />
                    <DropdownMenuContent align="end">
                      <DropdownMenuItem
                        onClick={() => {
                          onEdit?.(proc);
                        }}
                      >
                        <Pencil />
                        {t("common.edit")}
                      </DropdownMenuItem>
                      <DropdownMenuSeparator />
                      <DropdownMenuItem
                        variant="destructive"
                        onClick={() => {
                          setConfirmOpen(true);
                        }}
                      >
                        <Trash2 />
                        {t("common.delete")}
                      </DropdownMenuItem>
                    </DropdownMenuContent>
                  </DropdownMenu>
                </div>
              ) : null}
            </div>
          </SheetHeader>
          <FactGrid items={stats} columns={5} />
          {proc ? (
            <div className="bg-muted/50 text-muted-foreground border-b px-5 py-2.5 font-mono text-xs break-all whitespace-pre-wrap">
              {proc.spec.command}
            </div>
          ) : null}
          <Tabs value={tab} onValueChange={setTab} className="flex min-h-0 flex-1 flex-col gap-0">
            <TabsList variant="line" className="shrink-0 px-5 [--tabs-bleed:0px]">
              <TabsTrigger value="logs">{t("procs.logs")}</TabsTrigger>
              <TabsTrigger value="unit">{t("procs.unitFile")}</TabsTrigger>
            </TabsList>
            <TabsContent value="logs" className="relative flex min-h-0 flex-1 flex-col">
              {logError ? (
                <ErrorAlert className="m-5 w-auto">{logError}</ErrorAlert>
              ) : !lines.length ? (
                <EmptyRow>{t("procs.noLogs")}</EmptyRow>
              ) : null}
              {lines.length ? (
                <CodeBlock className="min-h-0 flex-1 rounded-none border-0">
                  <CodeBlockContent ref={bindBox} wrap className="flex-1 px-5 text-xs">
                    {lines.map((l) => (
                      <CodeBlockLine
                        key={l.cursor}
                        className={cn(["-mx-5 px-5", priorityTone(l.priority)])}
                      >
                        <span className="text-muted-foreground mr-3 select-none">
                          {time(l.time)}
                        </span>
                        {l.message}
                      </CodeBlockLine>
                    ))}
                  </CodeBlockContent>
                </CodeBlock>
              ) : null}
              {!follow ? (
                <Button
                  size="xs"
                  variant="secondary"
                  onClick={toBottom}
                  className="absolute right-5 bottom-14"
                >
                  <ArrowDown />
                  {t("procs.follow")}
                </Button>
              ) : null}
              <div className="text-muted-foreground flex min-h-10 items-center justify-between gap-3 border-t px-5 py-1.5 text-xs">
                <span className="flex items-center gap-1.5">
                  <span
                    className={cn([
                      "size-1.5 rounded-full",
                      logError ? "bg-destructive" : "bg-success",
                    ])}
                  />
                  {t("procs.logLines", { count: lines.length })}
                </span>
                {lines.length ? (
                  <Button variant="ghost" size="xs" onClick={copy}>
                    {copied ? <Check /> : <Copy />}
                    {t("common.copy")}
                  </Button>
                ) : null}
              </div>
            </TabsContent>
            <TabsContent
              value="unit"
              className="flex min-h-0 flex-1 flex-col gap-3 overflow-auto p-5"
            >
              {files.isPending ? (
                <Spinner />
              ) : files.data ? (
                <CodeView text={files.data.unit} maxHeight="none" />
              ) : null}
            </TabsContent>
          </Tabs>
        </SheetContent>
      </Sheet>
      <ConfirmDialog
        open={confirmOpen}
        onOpenChange={setConfirmOpen}
        title={t("procs.deleteTitle")}
        message={t("procs.deleteText", {
          name: proc?.name ?? "",
        })}
        items={[
          {
            icon: FileX,
            text: t("procs.deleteFiles", {
              unit: proc?.unit ?? "",
            }),
          },
        ]}
        action={t("common.delete")}
        busy={busy === "delete"}
        error={deleteError}
        onConfirm={remove}
      />
    </>
  );
}
