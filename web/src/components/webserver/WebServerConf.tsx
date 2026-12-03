import DiffReviewDialog from "@/components/DiffReviewDialog";
import { useTranslation } from "react-i18next";
import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { PencilLine } from "lucide-react";
import { getWebServerConf, updateWebServerConf } from "@/api/gen";
import CodeEditor from "@/components/CodeEditor";
import FormSection from "@/components/FormSection";
import { Alert, AlertDescription, AlertTitle, ErrorAlert } from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import { ApiError } from "@/api/http";
import { useDiffReview } from "@/composables/diffReview";
import { describeError, fieldErrors, notifySuccess } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";

type Props = Record<string, never>;
export default function WebServerConf(_props: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const conf = useQuery({
    queryKey: ["webserver", "conf"],
    queryFn: async () => (await getWebServerConf()).data,
  });
  const [text, setText] = useState("");
  const [error, setError] = useState("");
  const [baseline, setBaseline] = useState<string>();
  const [base, setBase] = useState<string>();
  const dirty = baseline !== undefined && text !== baseline;
  function load() {
    const c = conf.data?.content;
    if (c === undefined) return;
    setText(c);
    setBaseline(c);
    setBase(conf.data?.base);
    setError("");
  }
  const [seen, setSeen] = useState<string>();
  if (conf.data?.content !== seen) {
    setSeen(conf.data?.content);
    if (!dirty) load();
  }
  const edited = (conf.data?.drift ?? []).filter((f) => f !== "conf");
  const extra = conf.data?.extra ?? [];
  const flow = useDiffReview({
    check: async () => {
      setError("");
      const body = { conf: text, base };
      const { data } = await withSudo(() =>
        updateWebServerConf({ query: { dry_run: true }, body }),
      );
      return { diff: data.diff ?? "", body };
    },
    matches: (review) => review.body.conf === text && review.body.base === base,
    apply: (review) => withSudo(() => updateWebServerConf({ body: review.body })),
    applied: async (_, review) => {
      notifySuccess(t("webserver.conf.saved"));
      setBaseline(review.body.conf);
      await qc.invalidateQueries({ queryKey: ["webserver"] });
      await qc.invalidateQueries({ queryKey: ["config-versions"] });
    },
    failed: (e) => {
      if (e instanceof ApiError && e.code === "stale") {
        setError(t("webserver.conf.stale"));
        void qc.invalidateQueries({ queryKey: ["webserver", "conf"] });
        return;
      }
      setError(fieldErrors(e).message || describeError(e));
    },
  });
  const busy = !!flow.busy;
  return (
    <>
      {edited.length > 0 && (
        <Alert variant="warning">
          <PencilLine />
          <AlertTitle>{t("webserver.conf.edited")}</AlertTitle>
          <AlertDescription>{t("webserver.conf.editedHint")}</AlertDescription>
          <div className="col-start-2 mt-2 flex flex-wrap gap-1.5">
            {edited.map((f) => (
              <Badge key={f} variant="secondary" className="font-mono">
                {f.replace("tuning.", "")}
              </Badge>
            ))}
          </div>
        </Alert>
      )}
      <FormSection
        title={t("webserver.conf.title")}
        description={t("webserver.conf.hint")}
        bodyClass="gap-0 p-0"
        action={
          <Badge variant="secondary" className="font-mono">
            edge.conf
          </Badge>
        }
      >
        {conf.isPending ? (
          <div className="p-4">
            <Skeleton className="h-96" />
          </div>
        ) : conf.isError ? (
          <div className="p-4">
            <ErrorAlert>{describeError(conf.error)}</ErrorAlert>
          </div>
        ) : (
          <>
            <div className="h-[32rem] overflow-hidden">
              <CodeEditor
                value={text}
                onValueChange={setText}
                baseline={baseline}
                language="nginx"
                nginxContext="main"
                label="edge.conf"
              />
            </div>
            {extra.length > 0 && (
              <div className="flex flex-col gap-1.5 border-t px-4 py-3">
                <p className="text-muted-foreground text-sm">{t("webserver.conf.extra")}</p>
                {extra.map((e) => (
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
                  {t("webserver.conf.saveHint")}
                </p>
                <Button variant="ghost" disabled={!dirty || busy} onClick={load}>
                  {t("common.discard")}
                </Button>
                <Button disabled={!dirty || busy} onClick={() => void flow.check()}>
                  {flow.busy === "check" && <Spinner />}
                  {t("common.checkApply")}
                </Button>
              </div>
            </div>
          </>
        )}
      </FormSection>
      <DiffReviewDialog
        {...flow.dialog}
        title={t("sites.edit.reviewTitle")}
        hint={t("sites.edit.reviewHint")}
        action={t("sites.apply")}
        requireDiff
      />
    </>
  );
}
