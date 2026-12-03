import { useTranslation } from "react-i18next";
import { useDeferredValue, useEffect, useEffectEvent, useRef, useState } from "react";
import { cn } from "@/lib/utils";
import { tx } from "@/i18n";
import { RouterLink } from "@/lib/nav";
import {
  CircleCheck,
  CircleX,
  Download,
  FileInput,
  GitCompareArrows,
  Info,
  ShieldCheck,
  Split,
  Square,
  Trash2,
  TriangleAlert,
  X,
} from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  applyStack,
  deleteStack,
  downStack,
  getStack,
  getStackFiles,
  getStackSeparation,
  getStackVersion,
  importStack,
  listStackVersions,
  planStack,
  pullStack,
  separateStack,
  type StackFile,
  type StackPlan,
  type StackSeparation,
  type StackSummary,
} from "@/api/gen";
import CodeEditor from "@/components/CodeEditor";
import CodeView from "@/components/CodeView";
import ConfirmDialog from "@/components/ConfirmDialog";
import JobLog from "@/components/JobLog";
import RuntimeIcon from "@/components/containers/RuntimeIcon";
import { Alert, AlertAction, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import { Badge, type BadgeVariant } from "@/components/kit/badge";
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
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  ActionsTrigger,
} from "@/components/kit/dropdown-menu";
import { Field, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import { Tabs, TabsList, TabsTrigger } from "@/components/kit/tabs";
import EmptyRow from "@/components/EmptyRow";
import StatusBadge from "@/components/StatusBadge";
import { runtimeLabel } from "@/components/containers/ctr";
import { formatRelative } from "@/composables/datetime";
import { describeError, notifyError, notifySuccess } from "@/composables/feedback";
import { lineMarks } from "@/composables/linediff";
import { isSudoCanceled, needsSudo, requestSudo, withSudo } from "@/composables/sudo";
import {
  importBody,
  serviceDot,
  sharedProject,
  stackTone,
  suggestStackName,
  versionDot,
} from "./stack";
import { imageRef } from "@/components/containers/image";
import { TextButton } from "@/components/kit/text-button";
import { RowButton } from "@/components/kit/row-button";
import SkeletonRows from "@/components/SkeletonRows";

type Props = {
  stack: StackSummary;
} & {
  open?: boolean;
  onOpenChange?: (value: boolean) => void;
  onImported?: (id: string) => void;
  onDeleted?: () => void;
};
export default function StackSheet({
  stack,
  open = false,
  onOpenChange,
  onDeleted,
  onImported,
}: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const id = stack.id ?? "";
  const managed = !!stack.managed && !!id;
  const detail = useQuery({
    queryKey: ["stack", id],
    queryFn: async () =>
      (
        await getStack({
          path: {
            id: id,
          },
        })
      ).data,
    enabled: managed,
  });
  const files = useQuery({
    queryKey: ["stack-files", id],
    queryFn: async () => {
      const read = () => getStackFiles({ path: { id } });
      return (await (qc.getQueryData(["stack-files", id]) ? read() : withSudo(read))).data;
    },
    enabled: managed,
    refetchOnWindowFocus: false,
  });
  const versions = useQuery({
    queryKey: ["stack-versions", id],
    queryFn: async () =>
      (
        await listStackVersions({
          path: {
            id: id,
          },
        })
      ).data.items,
    enabled: managed,
  });
  const joint = managed && !!(detail.data?.shared ?? stack.shared);
  const [tab, setTab] = useState<string>("services");
  const [draft, setDraft] = useState<StackFile[]>([]);
  const [base, setBase] = useState<{ files: StackFile[]; hash: string }>({
    files: [],
    hash: "",
  });
  const dirty =
    draft.length !== base.files.length ||
    draft.some((f, i) => f.content !== base.files[i]?.content);
  const counted = useDeferredValue(draft);
  const changeCount = counted.reduce(
    (n, f, i) => n + lineMarks(base.files[i]?.content ?? "", f.content).size,
    0,
  );
  const [seenFiles, setSeenFiles] = useState<typeof files.data>(undefined);
  if (files.data !== seenFiles) {
    const f = files.data;
    setSeenFiles(f);
    if (f) {
      const key = (x: StackFile) => `${x.kind}:${x.path}`;
      const before = new Map(base.files.map((b) => [key(b), b.content]));
      const edited = new Map(
        draft
          .filter((d, i) => d.content !== base.files[i]?.content)
          .map((d) => [key(d), d.content]),
      );
      const next = new Map(f.files.map((n) => [key(n), n.content]));
      const clash = [...edited].some(
        ([k, c]) => before.get(k) !== next.get(k) && c !== next.get(k),
      );
      if (!dirty) {
        setBase({ files: f.files, hash: f.hash });
        setDraft(f.files);
      } else if (!clash) {
        setBase({ files: f.files, hash: f.hash });
        setDraft(f.files.map((n) => ({ ...n, content: edited.get(key(n)) ?? n.content })));
      }
      if (tab.startsWith("file:") && Number(tab.slice(5)) >= f.files.length) setTab("file:0");
    }
  } else if (files.data && !dirty && files.data.hash !== base.hash) {
    setBase({ files: files.data.files, hash: files.data.hash });
    setDraft(files.data.files);
  }
  const clashed = dirty && !!files.data && files.data.hash !== base.hash;
  function edit(i: number, content: string) {
    setDraft((cur) => cur.map((f, j) => (j === i ? { ...f, content } : f)));
  }
  const fileIndex = tab.startsWith("file:") ? Number(tab.slice(5)) : -1;
  const openFile = draft[fileIndex];
  const [plan, setPlan] = useState<StackPlan>();
  const [planning, setPlanning] = useState(false);
  const [applyOpen, setApplyOpen] = useState(false);
  const planSeq = useRef(0);
  const sudoDeclined = useRef(false);
  const [planDeclined, setPlanDeclined] = useState(false);
  async function runPlan() {
    if (!managed || !files.data || joint) return;
    const seq = ++planSeq.current;
    setPlanning(true);
    try {
      const res = await withSudo(() =>
        planStack({
          path: {
            id: id,
          },
          body: {
            files: draft,
          },
        }),
      );
      if (seq === planSeq.current) {
        sudoDeclined.current = false;
        setPlanDeclined(false);
        setPlan(res.data);
      }
    } catch (err) {
      if (isSudoCanceled(err)) {
        sudoDeclined.current = true;
        if (seq === planSeq.current) {
          setPlan(undefined);
          setPlanDeclined(true);
          setApplyOpen(false);
        }
      } else if (seq === planSeq.current) notifyError(err);
    } finally {
      if (seq === planSeq.current) setPlanning(false);
    }
  }
  const planTick = useEffectEvent(() => {
    if (!sudoDeclined.current) void runPlan();
  });
  const filesHash = files.data?.hash;
  useEffect(() => {
    const timer = setTimeout(() => planTick(), 400);
    return () => clearTimeout(timer);
  }, [draft, filesHash]);
  const items = detail.data?.items ?? [];
  const stateLabel = (s: string) => tx(`stacks.svc.${s}`);
  const [jobId, setJobId] = useState<string>();
  const [busy, setBusy] = useState("");
  async function pull() {
    setBusy("pull");
    try {
      setJobId(
        (
          await pullStack({
            path: {
              id: id,
            },
          })
        ).data.job_id,
      );
    } catch (err) {
      notifyError(err);
    } finally {
      setBusy("");
    }
  }
  const [downOpen, setDownOpen] = useState(false);
  const [downVolumes, setDownVolumes] = useState(false);
  const [downError, setDownError] = useState("");
  async function down() {
    setBusy("down");
    setDownError("");
    try {
      setJobId(
        (
          await downStack({
            path: {
              id: id,
            },
            query: {
              volumes: downVolumes,
            },
          })
        ).data.job_id,
      );
      setDownOpen(false);
    } catch (err) {
      setDownError(describeError(err));
    } finally {
      setBusy("");
    }
  }
  function openDown() {
    setDownVolumes(false);
    setDownOpen(true);
  }
  const [deleteOpen, setDeleteOpen] = useState(false);
  const [deleteVolumes, setDeleteVolumes] = useState(false);
  const [deletePurge, setDeletePurge] = useState(false);
  const [deleteError, setDeleteError] = useState("");
  function openDelete() {
    setDeleteVolumes(false);
    setDeletePurge(false);
    setDeleteError("");
    setDeleteOpen(true);
  }
  async function remove() {
    setBusy("delete");
    setDeleteError("");
    try {
      await deleteStack({
        path: {
          id: id,
        },
        query: {
          volumes: deleteVolumes,
          purge: deletePurge,
        },
      });
      setDeleteOpen(false);
      notifySuccess(
        t("stacks.deleting", {
          name: stack.name,
        }),
      );
      onDeleted?.();
    } catch (err) {
      setDeleteError(describeError(err));
    } finally {
      setBusy("");
    }
  }
  const [applyNote, setApplyNote] = useState("");
  const [applySnapshot, setApplySnapshot] = useState(true);
  const [applyError, setApplyError] = useState("");
  const [applyJob, setApplyJob] = useState<string>();
  const [applyStatus, setApplyStatus] = useState("");
  function openApply() {
    setApplyNote("");
    setApplyError("");
    setApplyJob(undefined);
    setApplyStatus("");
    setApplyOpen(true);
    void runPlan();
  }
  async function apply() {
    if (!plan) return;
    setBusy("apply");
    setApplyError("");
    try {
      const res = await withSudo(() =>
        applyStack({
          path: {
            id: id,
          },
          body: {
            files: draft,
            base: base.hash,
            note: applyNote.trim() || undefined,
            snapshot: applySnapshot,
          },
        }),
      );
      setApplyJob(res.data.job_id);
      setBase({ ...base, files: draft });
      void qc.invalidateQueries({
        queryKey: ["stack-files", id],
      });
    } catch (err) {
      setApplyError(describeError(err));
    } finally {
      setBusy("");
    }
  }
  function jobFinished(status: string) {
    setApplyStatus(status);
    refresh();
  }
  function refresh() {
    void qc.invalidateQueries({
      queryKey: ["stacks"],
    });
    void qc.invalidateQueries({
      queryKey: ["stack", id],
    });
    void qc.invalidateQueries({
      queryKey: ["stack-files", id],
    });
    void qc.invalidateQueries({
      queryKey: ["stack-versions", id],
    });
  }
  async function loadVersion(vid: string) {
    try {
      const v = (
        await withSudo(() =>
          getStackVersion({
            path: {
              id: id,
              version: vid,
            },
          }),
        )
      ).data;
      const byPath = new Map(v.files.map((f) => [f.path, f.content]));
      if (!draft.some((f) => byPath.has(f.path))) {
        notifyError(t("stacks.versionOtherFiles"));
        return;
      }
      setDraft((cur) => cur.map((f) => ({ ...f, content: byPath.get(f.path) ?? f.content })));
      setTab("file:0");
      notifySuccess(t("stacks.versionLoaded"));
    } catch (err) {
      notifyError(err);
    }
  }
  function reset() {
    const f = files.data;
    if (f) setBase({ files: f.files, hash: f.hash });
    setDraft(f?.files ?? base.files);
  }
  const [sepOpen, setSepOpen] = useState(false);
  const [sep, setSep] = useState<StackSeparation>();
  const [sepError, setSepError] = useState("");
  const [sepJob, setSepJob] = useState<string>();
  async function openSeparate() {
    setSep(undefined);
    setSepError("");
    setSepJob(undefined);
    setSepOpen(true);
    try {
      setSep((await withSudo(() => getStackSeparation({ path: { id } }))).data);
    } catch (err) {
      setSepError(isSudoCanceled(err) ? t("stacks.separateNeedsSudo") : describeError(err));
    }
  }
  async function separate() {
    setBusy("separate");
    setSepError("");
    try {
      setSepJob((await withSudo(() => separateStack({ path: { id } }))).data.job_id);
    } catch (err) {
      setSepError(describeError(err));
    } finally {
      setBusy("");
    }
  }
  const [importing, setImporting] = useState(false);
  const [importName, setImportName] = useState(() => suggestStackName(stack));
  const shared = sharedProject(stack);
  async function doImport() {
    setImporting(true);
    try {
      const res = await withSudo(() =>
        importStack({
          body: importBody(stack, importName.trim()),
        }),
      );
      notifySuccess(
        t("stacks.imported", {
          name: res.data.name,
        }),
      );
      void qc.invalidateQueries({
        queryKey: ["stacks"],
      });
      onImported?.(res.data.id!);
    } catch (err) {
      notifyError(err);
    } finally {
      setImporting(false);
    }
  }
  const actionVariant: Record<string, BadgeVariant> = {
    create: "success",
    update: "warning",
    remove: "danger",
    unchanged: "outline",
  };
  const changedServices = (plan?.services ?? []).filter((s) => s.action !== "unchanged");
  return (
    <>
      <Sheet open={open} onOpenChange={onOpenChange}>
        <SheetContent size="xl">
          <SheetHeader className="gap-3 pb-0">
            <div className="flex flex-wrap items-start gap-3">
              <div className="flex min-w-0 flex-1 basis-full flex-col gap-1 sm:basis-0">
                <div className="flex flex-wrap items-center gap-2">
                  <SheetTitle className="truncate">{stack.name}</SheetTitle>
                  <StatusBadge tone={stackTone(stack)}>
                    {t(`stacks.state.${stack.state}`)}
                  </StatusBadge>
                  {!managed && <Badge variant="outline">{t("stacks.readOnly")}</Badge>}
                </div>
                <SheetDescription className="flex min-w-0 items-center gap-1.5 font-mono text-xs">
                  <RuntimeIcon kind={stack.runtime} className="size-3 shrink-0" />
                  <span title={`${stack.dir}/${stack.file}`} className="truncate">
                    {stack.dir}/{stack.file}
                    {" · "}
                    {runtimeLabel(stack.runtime)}
                  </span>
                </SheetDescription>
              </div>
              <div className="flex shrink-0 flex-wrap gap-1 sm:justify-end">
                {managed ? (
                  <>
                    <Button variant="outline" disabled={busy === "pull"} onClick={pull}>
                      {busy === "pull" ? <Spinner swap /> : <Download />}
                      Pull
                    </Button>
                    {joint ? (
                      <Button onClick={openSeparate}>
                        <Split />
                        {t("stacks.separate")}
                      </Button>
                    ) : (
                      <>
                        <Button
                          variant="outline"
                          disabled={stack.state === "down"}
                          onClick={openDown}
                        >
                          <Square />
                          Down
                        </Button>
                        <Button disabled={!planDeclined && !plan?.valid} onClick={openApply}>
                          <GitCompareArrows />
                          {t("stacks.planApply")}
                        </Button>
                      </>
                    )}
                    <DropdownMenu>
                      <ActionsTrigger header />
                      <DropdownMenuContent align="end">
                        <DropdownMenuItem variant="destructive" onClick={openDelete}>
                          <Trash2 />
                          {t("stacks.delete")}
                        </DropdownMenuItem>
                      </DropdownMenuContent>
                    </DropdownMenu>
                  </>
                ) : (
                  <Button disabled={importing} onClick={doImport}>
                    {importing ? <Spinner swap /> : <FileInput />}
                    {t("stacks.import")}
                  </Button>
                )}
              </div>
            </div>
            {managed && (
              <Tabs value={tab} onValueChange={(v) => setTab(v as typeof tab)}>
                <TabsList variant="line">
                  <TabsTrigger value="services">
                    {t("stacks.services")}
                    <span className="text-muted-foreground text-xs tabular-nums">
                      {stack.services}
                    </span>
                  </TabsTrigger>
                  {(draft.length ? draft : [{ path: stack.file || "compose.yml" }]).map((f, i) => (
                    <TabsTrigger key={f.path} value={`file:${i}`} className="font-mono text-xs">
                      {f.path}
                      {plan && !plan.valid && plan.field === f.path && (
                        <CircleX className="text-destructive-fg size-3.5" />
                      )}
                    </TabsTrigger>
                  ))}
                  <TabsTrigger value="diff">
                    {t("stacks.tabs.changes")}
                    {changeCount > 0 && (
                      <span className="text-muted-foreground text-xs tabular-nums">
                        {changeCount}
                      </span>
                    )}
                  </TabsTrigger>
                  <TabsTrigger value="history">
                    {t("stacks.tabs.history")}
                    {!!versions.data?.length && (
                      <span className="text-muted-foreground text-xs tabular-nums">
                        {versions.data.length}
                      </span>
                    )}
                  </TabsTrigger>
                </TabsList>
              </Tabs>
            )}
          </SheetHeader>
          {jobId && (
            <div className="flex items-start gap-2 border-b px-5 py-3">
              <div className="min-w-0 flex-1">
                <JobLog jobId={jobId} maxHeight="200px" onFinished={refresh} />
              </div>
              <Button
                variant="ghost"
                size="icon-xs"
                aria-label={t("common.close")}
                onClick={() => {
                  setJobId(undefined);
                }}
              >
                <X />
              </Button>
            </div>
          )}
          {managed && (detail.data?.error || detail.data?.unapplied || clashed || joint) && (
            <div className="flex flex-col gap-2 border-b px-5 py-3">
              {clashed && (
                <Alert variant="warning">
                  <TriangleAlert />
                  <AlertDescription>{t("stacks.diskClash")}</AlertDescription>
                </Alert>
              )}
              {detail.data?.error && (
                <ErrorAlert>
                  {t("stacks.diskError")}
                  {": "}
                  {detail.data?.error}
                </ErrorAlert>
              )}
              {detail.data?.unapplied && !detail.data.error && (
                <Alert variant="warning">
                  <TriangleAlert />
                  <AlertDescription>{t("stacks.unapplied")}</AlertDescription>
                </Alert>
              )}
              {joint && (
                <Alert>
                  <Info />
                  <AlertDescription>
                    {t("stacks.sharedManaged", {
                      project: stack.project,
                      dirs:
                        (detail.data?.shared_with ?? stack.shared_with)?.join(", ") ||
                        t("stacks.sharedOtherDirs"),
                    })}
                  </AlertDescription>
                </Alert>
              )}
            </div>
          )}
          {!managed ? (
            <div className="flex flex-col gap-3 p-5">
              <p className="text-muted-foreground text-sm text-pretty">
                {t("stacks.externalHint")}
              </p>
              {shared && (
                <>
                  <Alert>
                    <Info />
                    <AlertDescription>
                      {t("stacks.sharedExternal", {
                        project: stack.project,
                        dirs: stack.shared_with?.join(", ") ?? "",
                      })}
                    </AlertDescription>
                  </Alert>
                  <Field>
                    <FieldLabel htmlFor="stack-import-name">{t("stacks.stackName")}</FieldLabel>
                    <Input
                      id="stack-import-name"
                      value={importName}
                      onChange={(e) => setImportName(e.target.value)}
                      className="max-w-xs font-mono"
                    />
                  </Field>
                </>
              )}
              <p className="text-sm">
                {t("stacks.servicesCount", {
                  n: stack.running,
                  total: stack.services,
                })}
              </p>
            </div>
          ) : (
            <>
              <div className="min-h-0 flex-1">
                {tab === "services" ? (
                  <div className="h-full overflow-auto">
                    {detail.isPending ? (
                      <SkeletonRows className="p-5" />
                    ) : (
                      <div className="divide-y border-b">
                        {items.map((svc) => (
                          <div key={svc.name} className="flex items-center gap-3 px-5 py-2.5">
                            <span
                              className={cn([
                                "size-1.5 shrink-0 rounded-full",
                                serviceDot[svc.state],
                              ])}
                            />
                            <div className="flex min-w-0 flex-1 flex-col gap-0.5">
                              {svc.containers[0] ? (
                                <RouterLink
                                  to={{
                                    path: "/containers",
                                    query: {
                                      c: svc.containers[0].name,
                                    },
                                  }}
                                  className="truncate text-xs font-medium hover:underline"
                                >
                                  {svc.name}
                                </RouterLink>
                              ) : (
                                <span className="truncate text-xs font-medium">{svc.name}</span>
                              )}
                              <span
                                title={svc.image}
                                className="text-muted-foreground truncate font-mono text-xs"
                              >
                                {imageRef(svc.image) || "—"}
                              </span>
                            </div>
                            <span className="text-muted-foreground shrink-0 text-xs">
                              {stateLabel(svc.state)}
                            </span>
                          </div>
                        ))}
                        {!items.length && <EmptyRow>{t("stacks.noServices")}</EmptyRow>}
                      </div>
                    )}
                  </div>
                ) : fileIndex >= 0 ? (
                  files.isPending ? (
                    <Skeleton className="m-5 h-[400px]" />
                  ) : files.isError && (!files.data || !needsSudo(files.error)) ? (
                    needsSudo(files.error) ? (
                      <Alert className="m-5 w-auto">
                        <ShieldCheck />
                        <AlertDescription>{t("stacks.filesLocked")}</AlertDescription>
                        <AlertAction>
                          <Button
                            variant="outline"
                            disabled={files.isFetching}
                            onClick={() =>
                              void requestSudo()
                                .then(() => files.refetch())
                                .catch(notifyError)
                            }
                          >
                            {t("stacks.unlock")}
                          </Button>
                        </AlertAction>
                      </Alert>
                    ) : (
                      <ErrorAlert className="m-5 w-auto">{describeError(files.error)}</ErrorAlert>
                    )
                  ) : openFile?.kind === "env" ? (
                    <CodeEditor
                      key={openFile.path}
                      value={openFile.content}
                      onValueChange={(v) => edit(fileIndex, v)}
                      baseline={base.files[fileIndex]?.content ?? ""}
                      readonly={joint}
                      language="env"
                      placeholder="KEY=value"
                      label={openFile.path}
                      className="h-full"
                    />
                  ) : (
                    openFile && (
                      <CodeEditor
                        key={openFile.path}
                        value={openFile.content}
                        onValueChange={(v) => edit(fileIndex, v)}
                        baseline={base.files[fileIndex]?.content ?? ""}
                        readonly={joint}
                        language="yaml"
                        label={openFile.path}
                        className="h-full"
                      />
                    )
                  )
                ) : tab === "diff" ? (
                  <div className="h-full overflow-auto p-5">
                    <CodeView
                      text={plan?.diff ?? ""}
                      diff
                      maxHeight="none"
                      empty={
                        planDeclined && !plan ? t("stacks.planNeedsSudo") : t("stacks.noChanges")
                      }
                    />
                  </div>
                ) : (
                  <div className="h-full overflow-auto">
                    <div className="divide-y border-b">
                      {(versions.data ?? []).map((v) => (
                        <RowButton
                          key={v.id}
                          title={t("stacks.loadVersion")}
                          onClick={() => {
                            void loadVersion(v.id);
                          }}
                          className="hover:bg-muted/50 flex w-full items-center gap-3 px-5 py-2.5 text-left"
                        >
                          <span
                            className={cn(["size-1.5 shrink-0 rounded-full", versionDot[v.status]])}
                          />
                          <span className="flex min-w-0 flex-1 flex-col gap-0.5">
                            <span className="truncate text-xs">
                              {v.note ||
                                (v.actor === "disk"
                                  ? t("stacks.diskVersion")
                                  : t(`stacks.versionStatus.${v.status}`))}
                            </span>
                            <span className="text-muted-foreground truncate text-xs">
                              {v.actor || "—"}
                              {" · "}
                              {t(`stacks.versionStatus.${v.status}`)}
                            </span>
                          </span>
                          <span className="text-muted-foreground shrink-0 text-xs">
                            {formatRelative(v.created_at)}
                          </span>
                        </RowButton>
                      ))}
                      {!versions.data?.length && <EmptyRow>{t("stacks.noHistory")}</EmptyRow>}
                    </div>
                  </div>
                )}
              </div>
              <div className="text-muted-foreground flex min-h-10 shrink-0 items-center gap-3 border-t px-5 py-1.5 text-xs">
                {plan && !plan.valid ? (
                  <span
                    title={plan.error}
                    className="text-destructive-fg flex min-w-0 items-center gap-1.5"
                  >
                    <CircleX className="size-3.5 shrink-0" />
                    <span className="truncate">
                      {t("stacks.invalid")}
                      {": "}
                      {plan.error}
                    </span>
                  </span>
                ) : (
                  plan && (
                    <span className="flex min-w-0 items-center gap-1.5">
                      {planning ? (
                        <Spinner swap className="size-3.5" />
                      ) : (
                        <CircleCheck className="text-success size-3.5" />
                      )}
                      {t("stacks.valid")}
                      {" · "}
                      {changeCount
                        ? t("stacks.changes", { count: changeCount })
                        : t("stacks.noChanges")}
                    </span>
                  )
                )}
                {dirty && (
                  <TextButton onClick={reset} className="ml-auto">
                    {t("stacks.reset")}
                  </TextButton>
                )}
              </div>
            </>
          )}
        </SheetContent>
      </Sheet>
      <Dialog open={applyOpen} onOpenChange={setApplyOpen}>
        <DialogContent className="sm:max-w-[760px]">
          <DialogHeader>
            <DialogTitle>
              {t("stacks.applyTitle", {
                name: stack.name,
              })}
            </DialogTitle>
            <DialogDescription>{t("stacks.applyHint")}</DialogDescription>
          </DialogHeader>
          {applyJob ? (
            <JobLog jobId={applyJob} maxHeight="50vh" onFinished={jobFinished} />
          ) : (
            plan &&
            (!plan.valid ? (
              <ErrorAlert>
                {t("stacks.invalid")}
                {": "}
                {plan.error}
              </ErrorAlert>
            ) : (
              <div className="flex min-w-0 flex-col gap-4">
                <div className="flex flex-col gap-1.5">
                  <div className="text-muted-foreground text-xs">{t("stacks.services")}</div>
                  <div className="flex flex-wrap gap-1.5">
                    {plan.services.map((s) => (
                      <Badge
                        key={s.name}
                        variant={actionVariant[s.action] ?? "outline"}
                        title={s.fields.join(", ")}
                        className="max-w-full gap-1.5"
                      >
                        <span className="font-medium">{s.name}</span>
                        <span>{t(`stacks.action.${s.action}`)}</span>
                        {s.fields.length > 0 && (
                          <span className="opacity-70">
                            {"· "}
                            {s.fields.join(", ")}
                          </span>
                        )}
                      </Badge>
                    ))}
                  </div>
                  {!changedServices.length && plan.changes > 0 && (
                    <p className="text-muted-foreground text-sm">{t("stacks.noServiceChanges")}</p>
                  )}
                  {!plan.changes && (
                    <p className="text-muted-foreground text-sm">{t("stacks.upOnly")}</p>
                  )}
                </div>
                {plan.warnings.length > 0 && (
                  <Alert variant="warning">
                    <TriangleAlert />
                    <AlertDescription>
                      <ul className="list-disc pl-4">
                        {plan.warnings.map((w) => (
                          <li key={w}>{w}</li>
                        ))}
                      </ul>
                    </AlertDescription>
                  </Alert>
                )}
                {plan.owners.length > 0 && (
                  <div className="flex flex-col gap-1 text-xs">
                    <span className="text-muted-foreground">{t("stacks.volumeOwners")}</span>
                    <ul className="flex flex-col gap-0.5">
                      {plan.owners.map((o) => (
                        <li key={o.path} className="flex justify-between gap-3 font-mono">
                          <span className="min-w-0 truncate">{o.path}</span>
                          <span className="shrink-0">
                            {o.uid}:{o.gid}
                          </span>
                        </li>
                      ))}
                    </ul>
                  </div>
                )}
                {plan.diff && (
                  <CodeView text={plan.diff} diff title={t("stacks.diff")} maxHeight="40vh" />
                )}
                <div className="flex flex-col gap-1.5">
                  <Label htmlFor="stack-note">{t("stacks.note")}</Label>
                  <Input
                    id="stack-note"
                    value={applyNote}
                    onChange={(e) => setApplyNote(e.target.value)}
                    maxLength={200}
                    placeholder={t("stacks.notePlaceholder")}
                  />
                </div>
                <label className="flex items-start gap-2.5 text-xs">
                  <Checkbox
                    checked={applySnapshot}
                    onCheckedChange={(v) => setApplySnapshot(v === true)}
                    className="mt-0.5"
                  />
                  <span className="flex flex-col gap-0.5">
                    <span className="font-medium">{t("stacks.snapshot")}</span>
                    <span className="text-muted-foreground text-sm">
                      {t("updates.snapshotHint")}
                    </span>
                  </span>
                </label>
              </div>
            ))
          )}
          {applyError && <ErrorAlert>{applyError}</ErrorAlert>}
          <DialogFooter>
            {applyJob ? (
              <>
                {applyStatus && applyStatus !== "succeeded" && (
                  <Button
                    variant="outline"
                    onClick={() => {
                      setApplyJob(undefined);
                    }}
                  >
                    {t("containers.form.back")}
                  </Button>
                )}
                <Button
                  onClick={() => {
                    setApplyOpen(false);
                  }}
                >
                  {t("common.close")}
                </Button>
              </>
            ) : (
              <>
                <Button
                  variant="outline"
                  onClick={() => {
                    setApplyOpen(false);
                  }}
                >
                  {t("common.cancel")}
                </Button>
                <Button disabled={!plan?.valid || planning || busy === "apply"} onClick={apply}>
                  {(busy === "apply" || planning) && <Spinner />}
                  {t("stacks.apply")}
                </Button>
              </>
            )}
          </DialogFooter>
        </DialogContent>
      </Dialog>
      <Dialog open={sepOpen} onOpenChange={setSepOpen}>
        <DialogContent className="sm:max-w-[760px]">
          <DialogHeader>
            <DialogTitle>
              {t("stacks.separateTitle", { name: stack.name, project: stack.project })}
            </DialogTitle>
            <DialogDescription>{t("stacks.separateHint", { name: stack.name })}</DialogDescription>
          </DialogHeader>
          {sepJob ? (
            <JobLog jobId={sepJob} maxHeight="50vh" onFinished={refresh} />
          ) : sep ? (
            <div className="flex min-w-0 flex-col gap-4">
              {sep.notes.length > 0 && (
                <ul className="flex list-disc flex-col gap-1 pl-4 text-sm text-pretty">
                  {sep.notes.map((n) => (
                    <li key={n}>{n}</li>
                  ))}
                </ul>
              )}
              {sep.volumes.length > 0 && (
                <div className="flex flex-col gap-1 text-xs">
                  <span className="text-muted-foreground">{t("stacks.separateVolumes")}</span>
                  <span className="font-mono">{sep.volumes.join(", ")}</span>
                </div>
              )}
              <CodeView text={sep.diff} diff title={t("stacks.diff")} maxHeight="40vh" />
            </div>
          ) : (
            !sepError && <SkeletonRows />
          )}
          {sepError && <ErrorAlert>{sepError}</ErrorAlert>}
          <DialogFooter>
            {sepJob ? (
              <Button
                onClick={() => {
                  setSepOpen(false);
                }}
              >
                {t("common.close")}
              </Button>
            ) : (
              <>
                <Button
                  variant="outline"
                  onClick={() => {
                    setSepOpen(false);
                  }}
                >
                  {t("common.cancel")}
                </Button>
                <Button disabled={!sep || busy === "separate"} onClick={separate}>
                  {busy === "separate" && <Spinner />}
                  {t("stacks.separate")}
                </Button>
              </>
            )}
          </DialogFooter>
        </DialogContent>
      </Dialog>
      <ConfirmDialog
        open={downOpen}
        onOpenChange={setDownOpen}
        title={t("stacks.downTitle", {
          name: stack.name,
        })}
        message={t("stacks.downHint")}
        confirmText={downVolumes ? stack.name : undefined}
        action={t("stacks.down")}
        busy={busy === "down"}
        error={downError}
        onConfirm={down}
      >
        <Label className="flex items-center gap-2 text-sm font-normal">
          <Checkbox checked={downVolumes} onCheckedChange={(v) => setDownVolumes(v === true)} />
          {t("stacks.removeVolumes")}
        </Label>
      </ConfirmDialog>
      <ConfirmDialog
        open={deleteOpen}
        onOpenChange={setDeleteOpen}
        icon={Trash2}
        title={t("stacks.deleteTitle", {
          name: stack.name,
        })}
        message={joint ? t("stacks.deleteJointHint") : t("stacks.deleteHint")}
        confirmText={stack.name}
        busy={busy === "delete"}
        error={deleteError}
        onConfirm={remove}
      >
        <div className="flex flex-col gap-2">
          {!joint && (
            <Label className="flex items-center gap-2 text-sm font-normal">
              <Checkbox
                checked={deleteVolumes}
                onCheckedChange={(v) => setDeleteVolumes(v === true)}
              />
              {t("stacks.removeVolumes")}
            </Label>
          )}
          {stack.source === "manual" && !joint && (
            <Label className="flex items-center gap-2 text-sm font-normal">
              <Checkbox checked={deletePurge} onCheckedChange={(v) => setDeletePurge(v === true)} />
              {t("stacks.purge", {
                dir: stack.dir,
              })}
            </Label>
          )}
        </div>
      </ConfirmDialog>
    </>
  );
}
