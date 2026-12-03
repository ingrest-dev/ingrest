import { useTranslation } from "react-i18next";
import { useEffect, useEffectEvent, useState } from "react";
import { ChevronRight, CircleAlert, FileCode2, Info, RefreshCw, ShieldCheck } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { getPgConfig, updatePgConfig, type PgConfError, type PgInstance } from "@/api/gen";
import { ApiError } from "@/api/http";
import CodeEditor from "@/components/CodeEditor";
import CodeView from "@/components/CodeView";
import {
  Alert,
  AlertAction,
  AlertDescription,
  AlertTitle,
  ErrorAlert,
} from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import { Button } from "@/components/ui/button";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/kit/dialog";
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "@/components/ui/empty";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import { useDiffReview } from "@/composables/diffReview";
import { describeError, fieldErrors, notifyError, notifySuccess } from "@/composables/feedback";
import { needsSudo, requestSudo, withSudo } from "@/composables/sudo";

type Props = {
  instance: PgInstance;
  onDirtyChange?: (value: boolean) => void;
};
export default function PgConfig({ instance, onDirtyChange }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const id = instance.id;
  const online = instance.state === "running";
  const config = useQuery({
    queryKey: ["pg-config", id],
    queryFn: async () => (await getPgConfig({ path: { id } })).data,
    enabled: online,
    staleTime: 0,
    retry: false,
  });
  const locked = !config.data && needsSudo(config.error);
  async function unlock() {
    try {
      await requestSudo();
      await config.refetch();
    } catch (e) {
      notifyError(e);
    }
  }
  const onLocked = useEffectEvent(() => void unlock());
  useEffect(() => {
    if (locked) onLocked();
  }, [locked]);
  const [text, setText] = useState("");
  const [baseline, setBaseline] = useState<string>();
  const [base, setBase] = useState("");
  const [stale, setStale] = useState(false);
  const [errors, setErrors] = useState<PgConfError[]>([]);
  const [message, setMessage] = useState("");
  const dirty = baseline !== undefined && text !== baseline;
  function load(c = config.data) {
    if (!c) return;
    setText(c.content);
    setBaseline(c.content);
    setBase(c.base);
    setStale(false);
    setErrors([]);
    setMessage("");
  }
  const [seenBase, setSeenBase] = useState<string>();
  if (config.data?.base !== seenBase) {
    setSeenBase(config.data?.base);
    if (!dirty) load();
  }
  useEffect(() => {
    onDirtyChange?.(dirty);
    return () => onDirtyChange?.(false);
  }, [dirty, onDirtyChange]);
  const panelSet = (config.data?.overrides ?? []).filter((o) => o.source === "command");
  const autoSet = (config.data?.overrides ?? []).filter((o) => o.source === "auto");
  const pitrSet = (config.data?.overrides ?? []).filter((o) => o.source === "pitr");
  const flow = useDiffReview({
    check: async () => {
      setErrors([]);
      setMessage("");
      const body = { content: text, base };
      const { data } = await withSudo(() =>
        updatePgConfig({
          path: { id },
          query: { dry_run: true },
          body,
        }),
      );
      setErrors(data.errors);
      return data.errors.length ? null : { changes: data.changes, body };
    },
    matches: (review) => review.body.content === text && review.body.base === base,
    apply: (review) => withSudo(() => updatePgConfig({ path: { id }, body: review.body })),
    applied: async ({ data }, review) => {
      setBaseline(review.body.content);
      setBase(data.base);
      notifySuccess(
        data.restart.length
          ? t("postgres.settings.appliedRestart", {
              names: data.restart.join(", "),
            })
          : t("postgres.settings.applied"),
      );
      await Promise.all(
        ["postgres", "pg-settings", "pg-config"].map((key) =>
          qc.invalidateQueries({
            queryKey: [key],
          }),
        ),
      );
    },
    failed: (e) => {
      if (e instanceof ApiError && e.code === "stale") {
        setStale(true);
        void config.refetch();
        return;
      }
      const fe = fieldErrors(e);
      setMessage(fe.fields["content"] ?? fe.message ?? describeError(e));
    },
  });
  const busy = !!flow.busy;
  const review = flow.review?.changes;
  async function reload() {
    const r = await config.refetch();
    load(r.data);
  }
  return (
    <>
      {!online ? (
        <Empty className="border py-10">
          <EmptyHeader>
            <EmptyMedia variant="icon">
              <FileCode2 />
            </EmptyMedia>
            <EmptyTitle>{t("postgres.offline")}</EmptyTitle>
            <EmptyDescription>{t("postgres.offlineHint")}</EmptyDescription>
          </EmptyHeader>
        </Empty>
      ) : config.data ? (
        <>
          {stale ? (
            <Alert variant="warning">
              <CircleAlert />
              <AlertTitle>{t("postgres.config.staleTitle")}</AlertTitle>
              <AlertDescription>{t("postgres.config.staleHint")}</AlertDescription>
              <AlertAction>
                <Button variant="outline" onClick={reload}>
                  <RefreshCw />
                  {t("postgres.config.reload")}
                </Button>
              </AlertAction>
            </Alert>
          ) : null}
          {panelSet.length || autoSet.length || pitrSet.length ? (
            <Alert>
              <Info />
              <AlertTitle>{t("postgres.config.overridesTitle")}</AlertTitle>
              <AlertDescription className="flex flex-col gap-1">
                {panelSet.length ? (
                  <p>
                    {t("postgres.config.overridesPanel")}{" "}
                    <span className="font-mono text-xs">
                      {panelSet.map((o) => o.name).join(", ")}
                    </span>
                  </p>
                ) : null}
                {pitrSet.length ? (
                  <p>
                    {t("postgres.config.overridesPitr")}{" "}
                    <span className="font-mono text-xs">
                      {pitrSet.map((o) => o.name).join(", ")}
                    </span>
                  </p>
                ) : null}
                {autoSet.length ? (
                  <p>
                    {t("postgres.config.overridesAuto")}{" "}
                    <span className="font-mono text-xs">
                      {autoSet.map((o) => o.name).join(", ")}
                    </span>
                  </p>
                ) : null}
              </AlertDescription>
            </Alert>
          ) : null}
          <div className="h-[28rem] shrink-0 overflow-hidden rounded-lg border">
            <CodeEditor
              value={text}
              onValueChange={setText}
              baseline={baseline}
              language="ini"
              label="postgresql.conf"
            />
          </div>
          {errors.length || message ? (
            <Alert variant="destructive">
              <CircleAlert />
              <AlertTitle>{t("postgres.config.invalid")}</AlertTitle>
              <AlertDescription className="flex flex-col gap-0.5">
                {message ? <p className="whitespace-pre-wrap">{message}</p> : null}
                {errors.map((e, i) => (
                  <p key={i}>
                    {e.line ? t("postgres.config.line", { n: e.line }) : ""} {e.message}
                  </p>
                ))}
              </AlertDescription>
            </Alert>
          ) : null}
          <div className="flex flex-wrap items-center gap-2 sm:flex-nowrap">
            <p className="text-muted-foreground min-w-0 flex-1 text-sm text-pretty">
              {t("postgres.config.hint")}
            </p>
            <Button variant="ghost" disabled={!dirty || busy} onClick={() => load()}>
              {t("common.discard")}
            </Button>
            <Button disabled={!dirty || busy} onClick={() => void flow.check()}>
              {flow.busy === "check" ? <Spinner /> : null}
              {t("common.checkApply")}
            </Button>
          </div>
          {config.data.auto_content.trim() ? (
            <Collapsible className="group/auto flex flex-col gap-2">
              <CollapsibleTrigger render={<Button variant="ghost" className="self-start" />}>
                <ChevronRight className="transition-transform group-data-open/auto:rotate-90" />
                postgresql.auto.conf
              </CollapsibleTrigger>
              <CollapsibleContent>
                <CodeView
                  text={config.data.auto_content}
                  title="postgresql.auto.conf"
                  language="ini"
                  maxHeight="240px"
                />
              </CollapsibleContent>
            </Collapsible>
          ) : null}
        </>
      ) : locked ? (
        <Empty className="border py-10">
          <EmptyHeader>
            <EmptyMedia variant="icon">
              <ShieldCheck />
            </EmptyMedia>
            <EmptyTitle>{t("postgres.config.lockedTitle")}</EmptyTitle>
            <EmptyDescription>{t("postgres.config.lockedHint")}</EmptyDescription>
          </EmptyHeader>
          <EmptyContent>
            <Button variant="outline" disabled={config.isFetching} onClick={() => void unlock()}>
              {t("postgres.config.unlock")}
            </Button>
          </EmptyContent>
        </Empty>
      ) : config.isError ? (
        <ErrorAlert>{describeError(config.error)}</ErrorAlert>
      ) : (
        <Skeleton className="h-96" />
      )}
      <Dialog open={flow.dialog.open} onOpenChange={flow.dialog.onOpenChange}>
        <DialogContent className="sm:max-w-[640px]">
          <DialogHeader>
            <DialogTitle>{t("postgres.config.reviewTitle")}</DialogTitle>
            <DialogDescription>
              {review?.length ? t("postgres.config.reviewHint") : t("postgres.config.reviewEmpty")}
            </DialogDescription>
          </DialogHeader>
          {review?.length ? (
            <ul className="flex max-h-[50vh] flex-col gap-2 overflow-y-auto text-xs">
              {review.map((c) => (
                <li key={c.name} className="flex flex-wrap items-center gap-x-2 gap-y-1">
                  <span className="font-mono font-medium">{c.name}</span>
                  <span className="text-muted-foreground font-mono text-xs">
                    {c.from || t("postgres.config.unset")}
                    {" → "}
                    {c.removed ? t("postgres.config.removed") : c.to || t("postgres.config.empty")}
                  </span>
                  {c.restart ? (
                    <Badge variant="outline">{t("postgres.settings.restart")}</Badge>
                  ) : null}
                  {c.overridden ? (
                    <Badge variant="secondary">{t("postgres.config.noEffect")}</Badge>
                  ) : null}
                  {c.released ? (
                    <Badge variant="secondary">{t("postgres.config.released")}</Badge>
                  ) : null}
                </li>
              ))}
            </ul>
          ) : null}
          <DialogFooter>
            <Button variant="outline" disabled={busy} onClick={flow.close}>
              {t("common.cancel")}
            </Button>
            <Button disabled={busy} onClick={flow.dialog.onConfirm}>
              {busy ? <Spinner /> : null}
              {t("postgres.settings.apply")}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  );
}
