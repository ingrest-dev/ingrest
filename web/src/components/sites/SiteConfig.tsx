import SectionBadges from "@/components/sites/SectionBadges";
import FrontBlockedAlert from "@/components/sites/FrontBlockedAlert";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Gauge, Info, PencilLine } from "lucide-react";
import { applySiteGenerator, getSiteConfig, updateSiteConf } from "@/api/gen";
import { ApiError } from "@/api/http";
import FormSection from "@/components/FormSection";
import ListCard from "@/components/ListCard";
import CodeEditor from "@/components/CodeEditor";
import CodeView from "@/components/CodeView";
import ConfigHistory from "@/components/ConfigHistory";
import {
  countChanges,
  draftOf,
  normalize,
  sectionOf,
  useSiteEditor,
  type Section,
} from "@/components/sites/editor";
import { Alert, AlertDescription, AlertTitle, ErrorAlert } from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/kit/dialog";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import { describeError, fieldErrors, notifyError, notifySuccess } from "@/composables/feedback";
import { isSudoCanceled, withSudo } from "@/composables/sudo";

export default function SiteConfig() {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const { site, draft, setDraft, go, setConfDirty } = useSiteEditor();
  const config = useQuery({
    queryKey: ["sites", site.id, "config", site.updated_at],
    queryFn: async () => (await getSiteConfig({ path: { id: site.id } })).data,
  });
  const content = config.data?.content;
  const [text, setText] = useState(content ?? "");
  const [baseline, setBaseline] = useState<string | undefined>(content);
  const [loadedAt, setLoadedAt] = useState<string | undefined>(
    content === undefined ? undefined : site.updated_at,
  );
  const [loadedHash, setLoadedHash] = useState(config.data?.hash);
  const [seenContent, setSeenContent] = useState(content);
  const dirty = baseline !== undefined && text !== baseline;
  function load() {
    if (content === undefined) return;
    setText(content);
    setBaseline(content);
    setLoadedAt(site.updated_at);
    setLoadedHash(config.data?.hash);
  }
  if (content !== seenContent) {
    setSeenContent(content);
    if (!dirty) load();
  }
  const pendingEdits = countChanges(normalize(draft), normalize(draftOf(site))) > 0;
  useEffect(() => {
    setConfDirty(dirty);
  }, [dirty, setConfDirty]);
  useEffect(() => () => setConfDirty(false), [setConfDirty]);
  const drifted = [
    ...new Set((config.data?.drift ?? []).map((f) => sectionOf(f) ?? "config")),
  ].filter((s) => s !== "config") as Section[];
  const context = draft.type === "stream" ? "stream" : "http";
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [review, setReview] = useState<{
    kind: "conf" | "generator";
    diff: string;
    force?: boolean;
    base?: string;
    conflict?: Section[];
  } | null>(null);
  function failed(e: unknown) {
    if (isSudoCanceled(e)) return;
    const fe = fieldErrors(e);
    if (e instanceof ApiError && e.code === "conf_conflict" && review?.kind === "generator") {
      setReview({
        ...review,
        conflict: [...new Set(Object.keys(fe.fields).map((l) => sectionOf(l) ?? "config"))],
      });
      return;
    }
    if (e instanceof ApiError && e.code === "stale") {
      setReview(null);
      notifyError(e);
      void qc.invalidateQueries({
        queryKey: ["sites", site.id],
      });
      return;
    }
    setReview(null);
    setError(fe.fields["conf"] ?? fe.message ?? describeError(e));
  }
  function discard() {
    setBaseline(undefined);
    load();
  }
  async function checkConf() {
    setBusy(true);
    setError("");
    try {
      const { data } = await withSudo(() =>
        updateSiteConf({
          path: {
            id: site.id,
          },
          query: {
            dry_run: true,
          },
          body: {
            conf: text,
            base_updated_at: loadedAt,
            base_hash: loadedHash,
          },
        }),
      );
      setReview({
        kind: "conf",
        diff: data.diff,
      });
    } catch (e) {
      failed(e);
    } finally {
      setBusy(false);
    }
  }
  async function checkGenerator(force = false) {
    const base = site.updated_at;
    setBusy(true);
    setError("");
    setReview({
      kind: "generator",
      diff: "",
      force,
      base,
    });
    try {
      const { data } = await withSudo(() =>
        applySiteGenerator({
          path: {
            id: site.id,
          },
          query: {
            dry_run: true,
            force,
          },
          body: {
            base_updated_at: base,
          },
        }),
      );
      setReview({
        kind: "generator",
        diff: data.diff,
        force,
        base,
      });
    } catch (e) {
      failed(e);
    } finally {
      setBusy(false);
    }
  }
  async function apply() {
    const r = review;
    if (!r) return;
    setBusy(true);
    try {
      const { data } =
        r.kind === "conf"
          ? await withSudo(() =>
              updateSiteConf({
                path: {
                  id: site.id,
                },
                body: {
                  conf: text,
                  base_updated_at: loadedAt,
                  base_hash: loadedHash,
                },
              }),
            )
          : await withSudo(() =>
              applySiteGenerator({
                path: {
                  id: site.id,
                },
                query: {
                  force: r.force,
                },
                body: {
                  base_updated_at: r.base,
                },
              }),
            );
      notifySuccess(data.changed ? t("sites.applied") : t("common.saved"));
      setReview(null);
      if (r.kind === "conf") setBaseline(text);
      if (data.site) {
        setLoadedAt(data.site.updated_at);
        setDraft(draftOf(data.site));
        qc.setQueryData(["sites", site.id], data.site);
      }
      await qc.invalidateQueries({
        queryKey: ["sites"],
      });
      await qc.invalidateQueries({
        queryKey: ["config-versions"],
      });
    } catch (e) {
      failed(e);
    } finally {
      setBusy(false);
    }
  }
  return (
    <>
      {config.data?.generator_update && (
        <Alert>
          <Info />
          <AlertTitle>{t("sites.conf.update")}</AlertTitle>
          <AlertDescription>{t("sites.conf.updateHint")}</AlertDescription>
          <div className="col-start-2 mt-2">
            <Button
              variant="outline"
              disabled={busy || dirty}
              onClick={() => {
                void checkGenerator();
              }}
            >
              {t("sites.conf.review")}
            </Button>
          </div>
        </Alert>
      )}
      <FrontBlockedAlert block={config.data?.front_blocked}>
        <div className="col-start-2 mt-2">
          <Button
            variant="outline"
            onClick={() => {
              go("routes");
            }}
          >
            {t("sites.sections.routes")}
          </Button>
        </div>
      </FrontBlockedAlert>
      {config.data?.keep_conn?.length ? (
        <Alert variant="warning">
          <Gauge />
          <AlertTitle>{t("sites.conf.keepConn")}</AlertTitle>
          <AlertDescription>
            {t("sites.conf.keepConnHint", {
              lines: config.data.keep_conn.map((k) => k.line).join(", "),
              backends: [...new Set(config.data.keep_conn.map((k) => k.upstream))].join(", "),
            })}
          </AlertDescription>
          <div className="col-start-2 mt-2">
            <Button
              variant="outline"
              onClick={() => {
                go(sectionOf("spec.upstreams") ?? "routes");
              }}
            >
              {t(`sites.sections.${sectionOf("spec.upstreams") ?? "routes"}`)}
            </Button>
          </div>
        </Alert>
      ) : null}
      {drifted.length > 0 && (
        <Alert variant="warning">
          <PencilLine />
          <AlertTitle>{t("sites.conf.edited")}</AlertTitle>
          <AlertDescription>{t("sites.conf.editedHint")}</AlertDescription>
          <div className="col-start-2 mt-2 flex flex-wrap gap-1.5">
            {drifted.map((sec) => (
              <Button
                key={sec}
                variant="outline"
                onClick={() => {
                  go(sec);
                }}
              >
                {t(`sites.sections.${sec}`)}
              </Button>
            ))}
          </div>
        </Alert>
      )}
      <FormSection
        title={t("sites.conf.title")}
        description={t("sites.conf.hint")}
        bodyClass="gap-0 p-0"
        action={
          config.data ? (
            <Badge
              variant="secondary"
              title={config.data.path}
              className="block max-w-40 truncate font-mono sm:max-w-80"
            >
              {config.data.path}
            </Badge>
          ) : undefined
        }
      >
        {config.isPending ? (
          <div className="p-4">
            <Skeleton className="h-96" />
          </div>
        ) : config.isError ? (
          <div className="p-4">
            <ErrorAlert>{describeError(config.error)}</ErrorAlert>
          </div>
        ) : (
          config.data && (
            <>
              {(!config.data.applied || pendingEdits) && (
                <div className="flex flex-col gap-1 border-b px-4 py-2.5 text-xs">
                  {!config.data.applied && (
                    <p className="text-warning-fg">{t("sites.edit.notApplied")}</p>
                  )}
                  {pendingEdits && (
                    <p className="text-muted-foreground">{t("sites.conf.applyFirst")}</p>
                  )}
                </div>
              )}
              <div className="h-[32rem] overflow-hidden">
                <CodeEditor
                  value={text}
                  onValueChange={setText}
                  baseline={baseline}
                  language="nginx"
                  nginxContext={context}
                  readonly={pendingEdits}
                  label={config.data.path}
                />
              </div>
              {config.data.extra.length > 0 && (
                <div className="flex flex-col gap-1.5 border-t px-4 py-3">
                  <p className="text-muted-foreground text-sm">{t("webserver.conf.extra")}</p>
                  {config.data.extra.map((e) => (
                    <p key={e.line} className="truncate font-mono text-xs">
                      <span className="text-muted-foreground tabular-nums">{e.line}</span> {e.text}
                    </p>
                  ))}
                </div>
              )}
              <div className="flex flex-col gap-3 border-t px-4 py-3">
                {error && <ErrorAlert>{error}</ErrorAlert>}
                <div className="flex flex-wrap items-center gap-2 sm:flex-nowrap">
                  <p className="text-muted-foreground min-w-0 flex-1 text-sm text-pretty">
                    {t("sites.conf.saveHint")}
                  </p>
                  <Button variant="ghost" disabled={!dirty || busy} onClick={discard}>
                    {t("common.discard")}
                  </Button>
                  <Button
                    disabled={!dirty || busy || pendingEdits}
                    onClick={() => {
                      void checkConf();
                    }}
                  >
                    {busy && !review && <Spinner />}
                    {t("common.checkApply")}
                  </Button>
                </div>
              </div>
            </>
          )
        )}
      </FormSection>
      <ListCard title={t("config.title")} description={t("config.subtitle")}>
        <ConfigHistory />
      </ListCard>
      <Dialog
        open={!!review}
        onOpenChange={(v) => {
          if (!v) setReview(null);
        }}
      >
        <DialogContent className="sm:max-w-3xl">
          <DialogHeader>
            <DialogTitle>
              {review?.conflict
                ? t("sites.conf.conflictTitle")
                : review?.kind === "generator"
                  ? t("sites.conf.update")
                  : t("sites.edit.reviewTitle")}
            </DialogTitle>
            <DialogDescription>
              {review?.conflict ? t("sites.conf.conflictGenHint") : t("sites.edit.reviewHint")}
            </DialogDescription>
          </DialogHeader>
          {review?.conflict ? (
            <SectionBadges sections={review.conflict} />
          ) : busy && !review?.diff ? (
            <Skeleton className="h-40" />
          ) : (
            review && (
              <CodeView text={review.diff} diff maxHeight="55vh" empty={t("config.noChanges")} />
            )
          )}
          <DialogFooter>
            <Button
              variant="outline"
              onClick={() => {
                setReview(null);
              }}
            >
              {t("common.cancel")}
            </Button>
            {review?.conflict ? (
              <Button
                disabled={busy}
                onClick={() => {
                  void checkGenerator(true);
                }}
              >
                {busy && <Spinner />}
                {t("sites.conf.usePanel")}
              </Button>
            ) : (
              <Button
                disabled={busy || !review?.diff}
                onClick={() => {
                  void apply();
                }}
              >
                {busy && <Spinner />}
                {t("sites.apply")}
              </Button>
            )}
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  );
}
