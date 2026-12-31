import { useTranslation } from "react-i18next";
import { useState } from "react";
import { useImmer } from "use-immer";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  ArrowLeft,
  ChevronDown,
  CircleCheck,
  CircleX,
  Database,
  FolderOpen,
  HardDrive,
  RotateCcw,
  Server,
  TriangleAlert,
} from "lucide-react";
import { getJob, type BackupRestoreDetails, type BackupSet } from "@/api/gen";
import { ApiError } from "@/api/http";
import ConfirmDialog from "@/components/ConfirmDialog";
import JobLog from "@/components/JobLog";
import SearchSelect from "@/components/SearchSelect";
import SegmentedControl from "@/components/SegmentedControl";
import SkeletonRows from "@/components/SkeletonRows";
import { Alert, AlertDescription, AlertTitle, ErrorAlert } from "@/components/kit/alert";
import { LinkButton } from "@/components/kit/link-button";
import { SheetBody, SheetSection } from "@/components/kit/sheet-layout";
import { SheetDescription, SheetFooter, SheetHeader, SheetTitle } from "@/components/kit/sheet";
import { Spinner } from "@/components/kit/spinner";
import { TextButton, TextLink } from "@/components/kit/text-button";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { formatServerTime } from "@/composables/datetime";
import { describeError } from "@/composables/feedback";
import { useSubmit } from "@/composables/submit";
import { requestSudo } from "@/composables/sudo";
import { session } from "@/session";
import { Dynamic } from "@/lib/dynamic";
import { useDebounced } from "@/lib/hooks";
import { cn } from "@/lib/utils";
import { queries } from "@/queries";
import { sourceIcons } from "./backups";
import RestoreFiles from "./RestoreFiles";
import {
  browsable,
  cleanSubpaths,
  dbName,
  defaultInstance,
  defaultItems,
  itemTitle,
  keyTitle,
  panelRestoreTo,
  planLine,
  resultLinks,
  type RestoreMode,
  type Subpaths,
} from "./restore";
import { foreignSource, setSource, type ForeignStart, type RestoreBody } from "./restoreSource";

export type RestoreStart = {
  set: BackupSet;
  storage: string;
  at?: string;
  snapshot?: string;
  items?: string[];
  subpaths?: Subpaths;
};

type ForeignRestoreStart = {
  foreign: ForeignStart;
  snapshot?: string;
};

type Props = (RestoreStart | ForeignRestoreStart) & {
  onBack?: () => void;
  onClose: () => void;
};

type Done = { status: "succeeded" | "partial" | "failed"; details?: BackupRestoreDetails };

const resultIcons = { pg: Database, volume: HardDrive, path: FolderOpen, panel: Server };

export default function RestoreView(props: Props) {
  const { snapshot, onBack, onClose } = props;
  const own = "set" in props ? props : null;
  const items = own?.items;
  const subpaths = own?.subpaths;
  const src = own
    ? setSource(own.set, own.storage, own.at)
    : foreignSource((props as ForeignRestoreStart).foreign);
  const { t } = useTranslation();
  const qc = useQueryClient();
  const [form, update] = useImmer({
    snapshot: snapshot ?? "",
    items: items ?? (null as string[] | null),
    subpaths: subpaths ?? ({} as Subpaths),
    mode: "copy" as RestoreMode,
    target: "",
    instances: {} as Record<string, string>,
    browse: "",
    unsigned: false,
    confirm: false,
    jobId: "",
  });
  const [done, setDone] = useState<Done>();
  const [asked, setAsked] = useState(() => session().sudoUntil > Date.now());
  const { busy, errors, message, run } = useSubmit();
  const snaps = useQuery({
    queryKey: src.snapshotsKey,
    queryFn: src.snapshots,
    staleTime: 30_000,
  });
  const snapId = form.snapshot || snaps.data?.[0]?.id || "";
  const snap = snaps.data?.find((s) => s.id === snapId);
  const contents = useQuery({
    queryKey: src.contentsKey(snapId),
    queryFn: () => src.contents(snapId),
    enabled: !!snapId,
    staleTime: Infinity,
    retry: src.foreign ? false : 3,
  });
  const listed = contents.data ?? [];
  const all = src.foreign ? listed.filter((i) => i.kind !== "panel") : listed;
  const chosen = (form.items ?? defaultItems(all)).filter((k) => all.some((i) => i.key === k));
  const missing = contents.data ? (items ?? []).filter((k) => !all.some((i) => i.key === k)) : [];
  const panel = chosen.includes("panel");
  const rawTarget = form.mode === "directory" ? form.target.trim() : "";
  const target = useDebounced(rawTarget, 400);
  const pg = useQuery({ ...queries.postgres(), enabled: src.foreign });
  const locals = pg.data?.items ?? [];
  const databases =
    src.foreign && form.mode !== "directory"
      ? all.filter((i) => i.kind === "pg" && chosen.includes(i.key))
      : [];
  const instances = Object.fromEntries(
    databases.map((d) => [d.key, form.instances[d.key] ?? defaultInstance(d.label, locals)]),
  );
  const input: RestoreBody = {
    snapshot: snapId,
    items: chosen,
    mode: form.mode,
    target: target || undefined,
    subpaths: cleanSubpaths(form.subpaths, chosen),
    accept_unsigned: form.unsigned || undefined,
    ...(databases.length
      ? { instances: Object.fromEntries(Object.entries(instances).filter(([, v]) => v)) }
      : {}),
  };
  const relative = !!rawTarget && !rawTarget.startsWith("/");
  const settled = target === rawTarget && !relative;
  const plan = useQuery({
    queryKey: src.planKey(input),
    queryFn: () => src.plan(input),
    enabled:
      asked && !!snapId && chosen.length > 0 && !panel && settled && !form.jobId && !form.browse,
    retry: false,
    staleTime: 0,
    gcTime: 0,
  });
  const planErr = plan.error instanceof ApiError ? plan.error : undefined;
  const sudoNeeded = !asked;
  const unavailable = !!planErr && [400, 404, 405, 422].includes(planErr.status);
  const blockers = plan.data?.blockers ?? [];
  const dir = plan.data?.dir ?? "";
  const canStart =
    !!snapId &&
    chosen.length > 0 &&
    !panel &&
    settled &&
    asked &&
    !plan.isFetching &&
    (plan.isSuccess || unavailable) &&
    !blockers.length;

  function setItems(next: string[]) {
    update((d) => {
      d.items = next;
    });
  }
  function toggle(key: string) {
    if (key === "panel") return setItems(chosen.includes("panel") ? [] : ["panel"]);
    const rest = chosen.filter((k) => k !== "panel");
    setItems(rest.includes(key) ? rest.filter((k) => k !== key) : [...rest, key]);
  }
  function pickSnapshot(id: string) {
    update((d) => {
      d.snapshot = id;
      d.subpaths = subpaths ?? {};
      d.unsigned = false;
    });
  }
  function start() {
    void run(async () => {
      const job = await src.restore({ ...input, target: rawTarget || undefined });
      update((d) => {
        d.jobId = job;
        d.confirm = false;
      });
      refresh();
    });
  }
  function refresh() {
    for (const key of src.refresh) void qc.invalidateQueries({ queryKey: key });
  }
  async function finished(status: string) {
    refresh();
    let details: BackupRestoreDetails | undefined;
    try {
      details = (await getJob({ path: { id: form.jobId } })).data.result as
        | BackupRestoreDetails
        | undefined;
    } catch {
      details = undefined;
    }
    const results = details?.results ?? [];
    const failedItems = results.filter((r) => r.error).length;
    setDone({
      details,
      status:
        status === "succeeded" && !failedItems
          ? "succeeded"
          : failedItems && failedItems < results.length
            ? "partial"
            : "failed",
    });
  }

  if (form.browse) {
    const item = all.find((i) => i.key === form.browse);
    if (item)
      return (
        <RestoreFiles
          source={src}
          snapshot={snapId}
          item={item}
          picked={form.subpaths[item.key] ?? []}
          onPick={(next) =>
            update((d) => {
              d.subpaths[item.key] = next;
              if (next.length && !chosen.includes(item.key))
                d.items = [...chosen.filter((k) => k !== "panel"), item.key];
            })
          }
          onDone={() =>
            update((d) => {
              d.browse = "";
            })
          }
        />
      );
  }

  const when = snap ? formatServerTime(snap.time) : "";
  const replaced = (plan.data?.items ?? []).filter((pi) => pi.action === "replace");
  const modeOptions = (["copy", "original", "directory"] as RestoreMode[]).map((m) => ({
    value: m,
    label: t(`backups.restore.modes.${m}`),
  }));
  const back = onBack ? (
    <Button variant="outline" onClick={onBack}>
      <ArrowLeft />
      {t("common.back")}
    </Button>
  ) : null;

  return (
    <>
      <SheetHeader>
        <SheetTitle>{t("backups.restore.title")}</SheetTitle>
        <SheetDescription className="break-words">
          {t(src.foreign ? "backups.restore.foreignDescription" : "backups.restore.description", {
            set: src.name,
            id: snap?.short_id ?? "…",
          })}
        </SheetDescription>
      </SheetHeader>
      <SheetBody>
        {form.jobId ? (
          <SheetSection>
            {done ? (
              <RestoreSummary done={done} />
            ) : (
              <span className="flex items-center gap-1.5 text-sm font-medium">
                <Spinner className="size-3.5" />
                {t("backups.restore.running")}
              </span>
            )}
            {done ? (
              <Collapsible>
                <CollapsibleTrigger className="group text-muted-foreground hover:text-foreground flex items-center gap-1 text-sm">
                  <ChevronDown className="size-3.5 transition-transform group-data-[panel-open]:rotate-180" />
                  {t("backups.restore.log")}
                </CollapsibleTrigger>
                <CollapsibleContent className="pt-2">
                  <JobLog serverTime jobId={form.jobId} maxHeight="320px" />
                </CollapsibleContent>
              </Collapsible>
            ) : (
              <JobLog serverTime jobId={form.jobId} maxHeight="320px" onFinished={finished} />
            )}
          </SheetSection>
        ) : (
          <>
            <SheetSection>
              <Field>
                <FieldLabel>{t("backups.restore.snapshot")}</FieldLabel>
                {snaps.isError ? (
                  <ErrorAlert>{describeError(snaps.error)}</ErrorAlert>
                ) : (
                  <SearchSelect
                    aria-label={t("backups.restore.snapshot")}
                    value={snapId}
                    onValueChange={pickSnapshot}
                    disabled={!snaps.data?.length}
                    options={(snaps.data ?? []).map((s) => ({
                      value: s.id,
                      label: formatServerTime(s.time),
                      hint: s.short_id,
                    }))}
                  />
                )}
              </Field>
            </SheetSection>
            <SheetSection title={t("backups.restore.what")}>
              {contents.isPending && snapId ? (
                <SkeletonRows count={3} row="h-9" />
              ) : contents.isError ? (
                <ErrorAlert>{describeError(contents.error)}</ErrorAlert>
              ) : (
                <ul className="-my-1.5 divide-y">
                  {all.map((it) => {
                    const title = itemTitle(it);
                    const subs = form.subpaths[it.key] ?? [];
                    const on = chosen.includes(it.key);
                    return (
                      <li key={it.key} className="flex flex-col gap-1 py-1.5">
                        <div className="flex min-w-0 items-center gap-2">
                          <label className="flex min-w-0 flex-1 cursor-pointer items-center gap-2 text-sm">
                            <Checkbox checked={on} onCheckedChange={() => toggle(it.key)} />
                            <Dynamic
                              is={sourceIcons[it.kind]}
                              className="text-muted-foreground size-4 shrink-0"
                            />
                            <span className="flex min-w-0 flex-col">
                              <span className="font-medium">{title.title}</span>
                              {title.detail ? (
                                <span className="text-muted-foreground font-mono text-xs break-all">
                                  {title.detail}
                                </span>
                              ) : null}
                              {it.outside ? (
                                <span className="text-warning-fg text-xs">
                                  {t("backups.restore.outside")}
                                </span>
                              ) : null}
                            </span>
                          </label>
                          {browsable(it) ? (
                            <TextButton
                              className="shrink-0"
                              onClick={() =>
                                update((d) => {
                                  d.browse = it.key;
                                })
                              }
                            >
                              {subs.length
                                ? t("backups.restore.change")
                                : t("backups.restore.choose")}
                            </TextButton>
                          ) : null}
                        </div>
                        {subs.length ? (
                          <span
                            className={cn([
                              "pl-12 font-mono text-xs break-all",
                              on ? "text-muted-foreground" : "text-muted-foreground/60",
                            ])}
                          >
                            {t("backups.restore.only", {
                              count: subs.length,
                              paths: subs.join(", "),
                            })}
                          </span>
                        ) : null}
                      </li>
                    );
                  })}
                </ul>
              )}
              {src.foreign && listed.some((i) => i.kind === "panel") ? (
                <p className="text-muted-foreground text-sm">{t("backups.restore.foreignPanel")}</p>
              ) : null}
              {missing.length ? (
                <Alert variant="warning">
                  <TriangleAlert />
                  <AlertDescription>
                    {t("backups.restore.missing", { items: missing.map(keyTitle).join(", ") })}
                  </AlertDescription>
                </Alert>
              ) : null}
            </SheetSection>
            {panel ? (
              <SheetSection>
                <Alert>
                  <Server />
                  <AlertTitle>
                    {src.archive
                      ? t("backups.restore.panel.archiveTitle")
                      : t("backups.restore.panel.title")}
                  </AlertTitle>
                  {src.archive || !own ? (
                    <AlertDescription className="flex flex-col items-start gap-2">
                      {t("backups.restore.panel.archive")}
                      <code className="font-mono text-xs break-all">
                        ingrest restore --archive &lt;snapshot folder&gt;
                      </code>
                    </AlertDescription>
                  ) : (
                    <>
                      <AlertDescription>{t("backups.restore.panel.hint")}</AlertDescription>
                      <div className="col-start-2 mt-2">
                        <LinkButton
                          variant="outline"
                          to={panelRestoreTo(own.set.id, own.storage, snapId, own.at)}
                        >
                          {t("backups.restore.panel.open")}
                        </LinkButton>
                      </div>
                    </>
                  )}
                </Alert>
              </SheetSection>
            ) : (
              <>
                <SheetSection title={t("backups.restore.where")}>
                  <SegmentedControl
                    value={form.mode}
                    onValueChange={(v) =>
                      update((d) => {
                        d.mode = v;
                      })
                    }
                    full
                    options={modeOptions}
                  />
                  <p className="text-muted-foreground text-sm">
                    {t(`backups.restore.modes.${form.mode}Hint`)}
                  </p>
                  {form.mode === "directory" ? (
                    <Field data-invalid={!!errors.target || relative || undefined}>
                      <FieldLabel htmlFor="restore-target">
                        {t("backups.restore.target")}
                      </FieldLabel>
                      <Input
                        id="restore-target"
                        className="font-mono"
                        value={form.target}
                        onChange={(e) =>
                          update((d) => {
                            d.target = e.target.value;
                          })
                        }
                        placeholder={t("backups.restore.targetPlaceholder")}
                      />
                      <FieldDescription className="break-words">
                        {t("backups.restore.targetHint", { dir: dir || "<data>/backups/restores" })}
                      </FieldDescription>
                      {errors.target || relative ? (
                        <FieldError>
                          {errors.target || t("backups.restore.targetAbsolute")}
                        </FieldError>
                      ) : null}
                    </Field>
                  ) : null}
                  {databases.length && !locals.length && pg.isSuccess ? (
                    <p className="text-muted-foreground text-sm">
                      {t("backups.restore.instance.none")}
                    </p>
                  ) : null}
                  {locals.length
                    ? databases.map((d) => (
                        <Field key={d.key}>
                          <FieldLabel>
                            {t("backups.restore.instance.label", {
                              database: dbName(d.label),
                            })}
                          </FieldLabel>
                          <SearchSelect
                            aria-label={t("backups.restore.instance.label", {
                              database: dbName(d.label),
                            })}
                            value={instances[d.key] ?? ""}
                            onValueChange={(v) =>
                              update((x) => {
                                x.instances[d.key] = v;
                              })
                            }
                            options={locals.map((i) => ({ value: i.id, label: i.name }))}
                          />
                        </Field>
                      ))
                    : null}
                </SheetSection>
                <SheetSection title={t("backups.restore.plan.title")}>
                  <RestorePlan
                    loading={plan.isFetching || (!settled && !relative && !!rawTarget)}
                    idle={!chosen.length || relative}
                    sudoNeeded={sudoNeeded}
                    unavailable={unavailable}
                    error={plan.error && !unavailable ? describeError(plan.error) : ""}
                    onSudo={() =>
                      void requestSudo().then(
                        () => setAsked(true),
                        () => undefined,
                      )
                    }
                    lines={(plan.data?.items ?? []).map((pi) => ({
                      key: pi.key,
                      text: planLine(pi, dir),
                      stops: pi.stops ?? [],
                      paths: pi.paths ?? [],
                      notes: pi.notes,
                      blocker: pi.blocker ?? "",
                    }))}
                    blockers={blockers.filter(
                      (b) =>
                        !(plan.data?.unsigned && b.includes("accept_unsigned")) &&
                        !(plan.data?.items ?? []).some(
                          (pi) => pi.blocker && b.endsWith(pi.blocker),
                        ),
                    )}
                    rotates={
                      !!dir &&
                      !rawTarget &&
                      (plan.data?.items ?? []).some((pi) => pi.action === "files")
                    }
                  />
                  {form.unsigned || plan.data?.unsigned ? (
                    <Alert variant="warning">
                      <TriangleAlert />
                      <AlertTitle className="line-clamp-none">
                        {t("backups.restore.unsigned.title")}
                      </AlertTitle>
                      <AlertDescription className="flex flex-col gap-3">
                        {t("backups.restore.unsigned.hint")}
                        <label className="text-foreground flex cursor-pointer items-start gap-2">
                          <Checkbox
                            className="mt-0.5"
                            checked={form.unsigned}
                            onCheckedChange={(v) =>
                              update((d) => {
                                d.unsigned = v;
                              })
                            }
                          />
                          <span>{t("backups.restore.unsigned.accept")}</span>
                        </label>
                      </AlertDescription>
                    </Alert>
                  ) : null}
                </SheetSection>
              </>
            )}
            {message ? (
              <SheetSection>
                <ErrorAlert>{message}</ErrorAlert>
              </SheetSection>
            ) : null}
          </>
        )}
      </SheetBody>
      <SheetFooter>
        {back}
        {form.jobId ? (
          onBack ? null : (
            <Button variant="outline" onClick={onClose}>
              {t("common.close")}
            </Button>
          )
        ) : (
          <>
            {onBack ? null : (
              <Button variant="outline" onClick={onClose}>
                {t("common.cancel")}
              </Button>
            )}
            {panel ? null : (
              <Button
                variant={form.mode === "original" ? "destructive" : "default"}
                disabled={!canStart || busy}
                onClick={() => {
                  if (form.mode === "original")
                    update((d) => {
                      d.confirm = true;
                    });
                  else start();
                }}
              >
                {busy ? <Spinner /> : null}
                {t("backups.restore.start")}
              </Button>
            )}
          </>
        )}
      </SheetFooter>
      <ConfirmDialog
        open={form.confirm}
        onOpenChange={(v) =>
          update((d) => {
            d.confirm = v;
          })
        }
        title={t("backups.restore.confirm.title")}
        message={
          replaced.length
            ? t("backups.restore.confirm.message", { when })
            : t("backups.restore.confirm.unknown", { when })
        }
        items={replaced.map((pi) => ({
          icon: sourceIcons[pi.kind],
          text:
            pi.keeps === "safety_dump"
              ? t("backups.restore.confirm.safetyDump", { target: pi.target })
              : pi.keeps === "safety_snapshot"
                ? t("backups.restore.confirm.safetySnapshot", {
                    target: pi.paths?.length ? `${pi.target}: ${pi.paths.join(", ")}` : pi.target,
                  })
                : pi.target,
        }))}
        action={t("backups.restore.confirm.action")}
        icon={RotateCcw}
        destructive
        busy={busy}
        error={message}
        onConfirm={start}
      />
    </>
  );
}

type PlanLine = {
  key: string;
  text: string;
  stops: string[];
  paths: string[];
  notes: string[];
  blocker: string;
};

function RestorePlan({
  loading,
  idle,
  sudoNeeded,
  unavailable,
  error,
  onSudo,
  lines,
  blockers,
  rotates,
}: {
  loading: boolean;
  idle: boolean;
  sudoNeeded: boolean;
  unavailable: boolean;
  error: string;
  onSudo: () => void;
  lines: PlanLine[];
  blockers: string[];
  rotates: boolean;
}) {
  const { t } = useTranslation();
  if (idle) return null;
  if (loading) return <SkeletonRows count={2} row="h-5" />;
  if (sudoNeeded)
    return (
      <div className="flex flex-wrap items-center gap-3">
        <span className="text-muted-foreground text-sm">{t("backups.restore.plan.sudo")}</span>
        <Button variant="outline" onClick={onSudo}>
          {t("backups.restore.plan.sudoAction")}
        </Button>
      </div>
    );
  if (unavailable)
    return <p className="text-muted-foreground text-sm">{t("backups.restore.plan.unavailable")}</p>;
  if (error) return <ErrorAlert>{t("backups.restore.plan.failed", { error })}</ErrorAlert>;
  return (
    <ul className="flex flex-col gap-2.5 text-sm" aria-label={t("backups.restore.plan.title")}>
      {lines.map((l) => (
        <li key={l.key} className="flex flex-col gap-0.5">
          <span className={cn(["break-words", l.blocker ? "text-destructive-fg" : ""])}>
            {l.text}
          </span>
          {l.paths.length ? (
            <span className="text-muted-foreground font-mono text-xs break-all">
              {l.paths.join(", ")}
            </span>
          ) : null}
          {l.stops.length ? (
            <span className="text-muted-foreground text-xs">
              {t("backups.restore.plan.stops", { names: l.stops.join(", ") })}
            </span>
          ) : null}
          {l.notes.map((n) => (
            <span key={n} className="text-muted-foreground text-xs break-words">
              {n}
            </span>
          ))}
          {l.blocker ? (
            <span className="text-destructive-fg flex items-start gap-1.5 text-xs break-words">
              <TriangleAlert className="mt-px size-3.5 shrink-0" />
              {l.blocker}
            </span>
          ) : null}
        </li>
      ))}
      {blockers.map((b) => (
        <li key={b} className="text-destructive-fg flex items-start gap-1.5 text-xs break-words">
          <TriangleAlert className="mt-px size-3.5 shrink-0" />
          {b}
        </li>
      ))}
      {rotates ? (
        <li className="text-muted-foreground text-xs">{t("backups.restore.plan.copies")}</li>
      ) : null}
    </ul>
  );
}

function RestoreSummary({ done }: { done: Done }) {
  const { t } = useTranslation();
  const results = done.details?.results ?? [];
  const picks = done.details?.subpaths ?? {};
  return (
    <div className="flex flex-col gap-3">
      <span
        className={cn([
          "flex items-center gap-1.5 text-sm font-medium",
          done.status === "succeeded"
            ? "text-success"
            : done.status === "partial"
              ? "text-warning-fg"
              : "text-destructive-fg",
        ])}
      >
        <Dynamic
          is={
            done.status === "succeeded"
              ? CircleCheck
              : done.status === "partial"
                ? TriangleAlert
                : CircleX
          }
          className="size-4"
        />
        {t(`backups.restore.done.${done.status}`)}
      </span>
      <ul className="flex flex-col gap-3 text-sm">
        {results.map((r) => {
          return (
            <li key={r.key} className="flex gap-2">
              <Dynamic
                is={r.error ? CircleX : resultIcons[r.kind]}
                className={cn([
                  "mt-0.5 size-4 shrink-0",
                  r.error ? "text-destructive-fg" : "text-muted-foreground",
                ])}
              />
              <div className="flex min-w-0 flex-col gap-0.5">
                <span className="font-medium">
                  {r.label
                    ? itemTitle({ kind: r.kind, label: r.label, paths: [] }).title
                    : keyTitle(r.key)}
                </span>
                {r.error ? (
                  <span className="text-destructive-fg text-xs break-words">{r.error}</span>
                ) : (
                  <span className="text-muted-foreground font-mono text-xs break-all">
                    {t(`backups.restore.result.${r.action}`, { target: r.target })}
                    {r.owner ? ` · ${t("backups.restore.result.owner", { owner: r.owner })}` : ""}
                  </span>
                )}
                {picks[r.key]?.length ? (
                  <span className="text-muted-foreground font-mono text-xs break-all">
                    {t("backups.restore.only", {
                      count: picks[r.key]!.length,
                      paths: picks[r.key]!.join(", "),
                    })}
                  </span>
                ) : null}
                {r.safety ? (
                  <span className="text-muted-foreground text-xs">
                    {r.kind === "pg"
                      ? t("backups.restore.result.safetyDump", { id: r.safety })
                      : t("backups.restore.result.safetySnapshot", { id: r.safety })}
                  </span>
                ) : null}
                <span className="flex flex-wrap gap-x-3 gap-y-1">
                  {resultLinks(r).map((l) => (
                    <TextLink key={l.to} to={l.to} className="text-xs">
                      {l.label}
                    </TextLink>
                  ))}
                </span>
              </div>
            </li>
          );
        })}
      </ul>
    </div>
  );
}
