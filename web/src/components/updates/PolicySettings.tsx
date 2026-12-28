import { useState } from "react";
import { useTranslation } from "react-i18next";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { CircleAlert } from "lucide-react";
import {
  updateUpdatePolicy,
  type KindPolicy,
  type OsKindPolicy,
  type UpdatePolicy as Policy,
  type WindowRun,
} from "@/api/gen";
import FormFooter from "@/components/FormFooter";
import JobLog from "@/components/JobLog";
import { Alert, AlertAction, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import { SheetSection } from "@/components/kit/sheet-layout";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { Button } from "@/components/ui/button";
import { Field, FieldDescription, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Skeleton } from "@/components/ui/skeleton";
import { Switch } from "@/components/ui/switch";
import { formatDateTime, formatRelative } from "@/composables/datetime";
import { describeError } from "@/composables/feedback";
import { isSudoCanceled, withSudo } from "@/composables/sudo";
import { queries } from "@/queries";
import { tx } from "@/i18n";

type Kind = "panel" | "deps" | "tools" | "docker" | "os";
type Block = "kinds" | "window";

const KINDS: Kind[] = ["panel", "deps", "tools", "docker", "os"];
const WINDOW = ["window", "reboot", "remove_unused"] as const;
const WHATS: KindPolicy["what"][] = ["security", "patch", "minor", "all"];
const OS_WHATS: OsKindPolicy["what"][] = ["security", "distro", "all"];
const WHENS: Record<Kind, KindPolicy["when"][]> = {
  panel: ["notify", "window", "now"],
  deps: ["notify", "window", "now"],
  tools: ["notify", "window", "now"],
  docker: ["notify", "window"],
  os: ["notify", "window", "now"],
};

function same(a: unknown, b: unknown) {
  return JSON.stringify(a ?? null) === JSON.stringify(b ?? null);
}

function pick(block: Block, from: Policy, into: Policy): Policy {
  const out = { ...into };
  if (block === "kinds") for (const k of KINDS) (out as Record<Kind, unknown>)[k] = from[k];
  else for (const k of WINDOW) (out as Record<string, unknown>)[k] = from[k];
  return out;
}

function windowEnd(start: string) {
  const [h, m] = start.split(":").map(Number);
  if (h === undefined || m === undefined || Number.isNaN(h) || Number.isNaN(m)) return "";
  return `${String((h + 1) % 24).padStart(2, "0")}:${String(m).padStart(2, "0")}`;
}

function RunSummary({ run }: { run: WindowRun }) {
  const { t } = useTranslation();
  return (
    <span className="flex flex-col gap-0.5">
      {run.steps.map((s) => (
        <span key={s.name} className={s.error || s.failed ? "text-destructive" : undefined}>
          {tx(`updatesPage.policy.steps.${s.name}`)}
          {" · "}
          {s.error
            ? s.error
            : s.jobs?.length
              ? s.failed
                ? t("updatesPage.policy.stepFailed", { count: s.jobs.length, failed: s.failed })
                : t("updatesPage.policy.stepJobs", { count: s.jobs.length })
              : t("updatesPage.policy.stepNothing")}
        </span>
      ))}
    </span>
  );
}

type Props = Record<string, never>;
export default function PolicySettings(_props: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const query = useQuery(queries.updatePolicy());
  const view = query.data;
  const [draft, setDraft] = useState<Policy>();
  const [prev, setPrev] = useState<Policy>();
  const [jobId, setJobId] = useState("");
  const [busy, setBusy] = useState<Block | "os">();
  const [error, setError] = useState("");
  if (view && !same(view.policy, prev)) {
    const base = prev;
    const kept =
      draft && base
        ? (["kinds", "window"] as Block[]).reduce(
            (acc, b) => (same(pick(b, draft, base), base) ? acc : pick(b, draft, acc)),
            view.policy,
          )
        : view.policy;
    setPrev(view.policy);
    setDraft(kept);
  }

  if (query.isPending)
    return (
      <div className="p-5">
        <Skeleton className="h-64 rounded-lg" />
      </div>
    );
  if (query.isError || !view || !draft)
    return (
      <div className="p-5">
        <ErrorAlert>{describeError(query.error)}</ErrorAlert>
      </div>
    );

  const server = view.policy;
  const dirty = (block: Block) => !same(pick(block, draft, server), server);
  const reset = (block: Block) => setDraft(pick(block, server, draft));
  const editKind = (k: Kind, patch: { what?: string; when?: KindPolicy["when"] }) =>
    setDraft({ ...draft, [k]: { ...draft[k], ...patch } });
  const end = windowEnd(draft.window);
  const run = view.last_run;

  async function apply(block: Block | "os", body: Policy) {
    setBusy(block);
    setError("");
    try {
      setJobId((await withSudo(() => updateUpdatePolicy({ body }))).data.job_id);
    } catch (err) {
      if (!isSudoCanceled(err)) setError(describeError(err));
    } finally {
      setBusy(undefined);
    }
  }
  async function finished() {
    await Promise.all(
      [["updates"], ["panel"], ["os-updates"]].map((queryKey) =>
        qc.invalidateQueries({ queryKey }),
      ),
    );
    setJobId("");
  }
  const kindName = (k: Kind) => tx(`updatesPage.policy.kinds.${k}`);

  return (
    <>
      <SheetSection
        title={t("updatesPage.policy.kindsTitle")}
        description={t("updatesPage.policy.kindsHint")}
      >
        <Table>
          <TableHeader className="max-sm:hidden">
            <TableRow>
              <TableHead>{t("updatesPage.policy.cols.kind")}</TableHead>
              <TableHead>{t("updatesPage.policy.cols.what")}</TableHead>
              <TableHead>{t("updatesPage.policy.cols.when")}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {KINDS.map((k) => {
              const off = k === "os" && !view.os_supported;
              return (
                <TableRow key={k} className="max-sm:grid max-sm:grid-cols-2">
                  <TableCell className="whitespace-normal max-sm:col-span-2">
                    <div className="flex flex-col">
                      <span className="font-medium">{kindName(k)}</span>
                      <span className="text-muted-foreground text-xs">
                        {off
                          ? t("updatesPage.policy.osUnsupported")
                          : k === "os"
                            ? tx(`updatesPage.policy.osWhatHints.${draft.os.what}`)
                            : tx(`updatesPage.policy.kindHints.${k}`)}
                      </span>
                    </div>
                  </TableCell>
                  <TableCell>
                    <Select
                      value={draft[k].what}
                      disabled={off}
                      onValueChange={(v) => editKind(k, { what: v as string })}
                    >
                      <SelectTrigger
                        size="sm"
                        aria-label={t("updatesPage.policy.whatOf", { kind: kindName(k) })}
                        className="min-w-36 max-sm:w-full max-sm:min-w-0"
                      >
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        {(k === "os" ? OS_WHATS : WHATS).map((w) => (
                          <SelectItem key={w} value={w}>
                            {tx(`updatesPage.policy.${k === "os" ? "osWhats" : "whats"}.${w}`)}
                          </SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                  </TableCell>
                  <TableCell>
                    <Select
                      value={draft[k].when}
                      disabled={off}
                      onValueChange={(v) => editKind(k, { when: v as KindPolicy["when"] })}
                    >
                      <SelectTrigger
                        size="sm"
                        aria-label={t("updatesPage.policy.whenOf", { kind: kindName(k) })}
                        className="min-w-40 max-sm:w-full max-sm:min-w-0"
                      >
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        {WHENS[k].map((w) => (
                          <SelectItem key={w} value={w}>
                            {tx(`updatesPage.policy.whens.${w}`)}
                          </SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                  </TableCell>
                </TableRow>
              );
            })}
          </TableBody>
        </Table>
        {view.auto_nodes && draft.panel.when === "notify" ? (
          <Alert variant="warning">
            <CircleAlert />
            <AlertDescription>
              {t("updatesPage.policy.autoNodes", { count: view.auto_nodes })}
            </AlertDescription>
          </Alert>
        ) : null}
        <FormFooter
          bare
          dirty={dirty("kinds")}
          busy={busy === "kinds" || !!jobId}
          onSave={() => void apply("kinds", pick("kinds", draft, server))}
          onCancel={() => reset("kinds")}
        />
      </SheetSection>

      <SheetSection
        title={t("updatesPage.policy.windowTitle")}
        description={t("updatesPage.policy.windowHint")}
      >
        <FieldGroup className="gap-5">
          <Field orientation="horizontal" className="items-start justify-between">
            <div className="flex flex-col gap-0.5">
              <FieldLabel htmlFor="policy-window">{t("updatesPage.policy.start")}</FieldLabel>
              <FieldDescription>
                {end ? t("updatesPage.policy.ends", { time: end }) : null}
              </FieldDescription>
            </div>
            <Input
              id="policy-window"
              type="time"
              required
              value={draft.window}
              onChange={(e) => setDraft({ ...draft, window: e.target.value })}
              className="w-36"
            />
          </Field>
          <Field orientation="horizontal" className="items-start">
            <Switch
              id="policy-reboot"
              checked={draft.reboot}
              onCheckedChange={(v) => setDraft({ ...draft, reboot: v })}
            />
            <div className="flex flex-col gap-0.5">
              <FieldLabel htmlFor="policy-reboot">{t("updatesPage.policy.reboot")}</FieldLabel>
              <FieldDescription>{t("updatesPage.policy.rebootHint")}</FieldDescription>
            </div>
          </Field>
          <Field orientation="horizontal" className="items-start">
            <Switch
              id="policy-remove"
              checked={draft.remove_unused}
              onCheckedChange={(v) => setDraft({ ...draft, remove_unused: v })}
            />
            <div className="flex flex-col gap-0.5">
              <FieldLabel htmlFor="policy-remove">
                {t("updatesPage.policy.removeUnused")}
              </FieldLabel>
              <FieldDescription>{t("updatesPage.policy.removeUnusedHint")}</FieldDescription>
            </div>
          </Field>
        </FieldGroup>
        <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-6 gap-y-2 text-sm">
          <dt className="text-muted-foreground">{t("updatesPage.policy.next")}</dt>
          <dd title={formatDateTime(view.next_window, { seconds: false })}>
            {formatRelative(view.next_window)}
          </dd>
          <dt className="text-muted-foreground">{t("updatesPage.policy.last")}</dt>
          <dd className="flex flex-col gap-1">
            {run ? (
              <>
                <span title={formatDateTime(run.window)}>
                  {run.finished ? formatRelative(run.window) : t("updatesPage.policy.running")}
                </span>
                <span className="text-muted-foreground">
                  <RunSummary run={run} />
                </span>
              </>
            ) : (
              t("updatesPage.policy.never")
            )}
          </dd>
        </dl>
        {view.os_external ? (
          <Alert>
            <CircleAlert />
            <AlertDescription>{t("updatesPage.policy.osExternal")}</AlertDescription>
          </Alert>
        ) : null}
        {view.os_pending && !jobId ? (
          <Alert>
            <CircleAlert />
            <AlertDescription>{t("updatesPage.policy.osPending")}</AlertDescription>
            <AlertAction>
              <Button variant="outline" disabled={!!busy} onClick={() => void apply("os", server)}>
                {t("updatesPage.policy.rewrite")}
              </Button>
            </AlertAction>
          </Alert>
        ) : null}
        {error ? <ErrorAlert>{error}</ErrorAlert> : null}
        {jobId ? <JobLog jobId={jobId} maxHeight="40vh" onFinished={finished} /> : null}
        <FormFooter
          bare
          dirty={dirty("window")}
          busy={busy === "window" || !!jobId}
          onSave={() => void apply("window", pick("window", draft, server))}
          onCancel={() => reset("window")}
        >
          {t("updatesPage.policy.draftSub")}
        </FormFooter>
      </SheetSection>
    </>
  );
}
