import { useState } from "react";
import { useTranslation } from "react-i18next";
import { useQueryClient } from "@tanstack/react-query";
import { updateSiteRouteText, type Location } from "@/api/gen";
import { ApiError } from "@/api/http";
import CodeEditor from "@/components/CodeEditor";
import CodeView from "@/components/CodeView";
import { draftOf, useSiteEditor } from "@/components/sites/editor";
import { matchMark } from "@/components/sites/routes";
import { ErrorAlert } from "@/components/kit/alert";
import { Spinner } from "@/components/kit/spinner";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/kit/dialog";
import { describeError, fieldErrors, notifyError, notifySuccess } from "@/composables/feedback";
import { isSudoCanceled, withSudo } from "@/composables/sudo";

type Props = {
  route: Location | null;
  text: string;
  editable: boolean;
  hint: string;
  onClose: () => void;
};

export default function RouteConfigDialog({ route, text, editable, hint, onClose }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const { site, setDraft } = useSiteEditor();
  const [edited, setValue] = useState<string | null>(null);
  const value = edited ?? text;
  const [diff, setDiff] = useState<string | null>(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const dirty = value !== text;
  const call = (dryRun: boolean) =>
    withSudo(() =>
      updateSiteRouteText({
        path: { id: site.id },
        query: { dry_run: dryRun },
        body: {
          match: route?.match ?? "prefix",
          path: route?.path ?? "",
          text: value,
          base_updated_at: site.updated_at,
        },
      }),
    );
  function failed(e: unknown) {
    setDiff(null);
    if (isSudoCanceled(e)) return;
    if (e instanceof ApiError && e.code === "stale") {
      notifyError(e);
      onClose();
      void qc.invalidateQueries({ queryKey: ["sites", site.id] });
      return;
    }
    const fe = fieldErrors(e);
    setError(fe.fields["text"] ?? fe.fields["path"] ?? fe.fields["conf"] ?? describeError(e));
  }
  async function check() {
    setBusy(true);
    setError("");
    try {
      setDiff((await call(true)).data.diff);
    } catch (e) {
      failed(e);
    } finally {
      setBusy(false);
    }
  }
  async function apply() {
    setBusy(true);
    try {
      const { data } = await call(false);
      notifySuccess(data.changed ? t("sites.applied") : t("common.saved"));
      if (data.site) {
        setDraft(draftOf(data.site));
        qc.setQueryData(["sites", site.id], data.site);
      }
      onClose();
      await qc.invalidateQueries({ queryKey: ["sites"] });
      await qc.invalidateQueries({ queryKey: ["config-versions"] });
    } catch (e) {
      failed(e);
    } finally {
      setBusy(false);
    }
  }
  return (
    <Dialog
      open={!!route}
      onOpenChange={(v) => {
        if (!v && !busy) onClose();
      }}
    >
      <DialogContent className="sm:max-w-3xl">
        <DialogHeader>
          <DialogTitle className="font-mono">
            {route && `location ${matchMark(route)}${route.path}`}
          </DialogTitle>
          <DialogDescription>{diff === null ? hint : t("sites.edit.reviewHint")}</DialogDescription>
        </DialogHeader>
        {diff !== null ? (
          <CodeView text={diff} diff maxHeight="55vh" empty={t("config.noChanges")} />
        ) : editable ? (
          <div className="h-80 overflow-hidden rounded-lg border">
            <CodeEditor
              value={value}
              onValueChange={setValue}
              baseline={text}
              language="nginx"
              nginxContext="server"
              label={route?.path ?? ""}
            />
          </div>
        ) : (
          <CodeView text={text} language="nginx" empty={t("sites.routes.viewNone")} />
        )}
        {error && <ErrorAlert>{error}</ErrorAlert>}
        <DialogFooter>
          {diff !== null ? (
            <>
              <Button
                variant="outline"
                disabled={busy}
                onClick={() => {
                  setDiff(null);
                }}
              >
                {t("common.back")}
              </Button>
              <Button
                disabled={busy || !diff}
                onClick={() => {
                  void apply();
                }}
              >
                {busy && <Spinner />}
                {t("sites.apply")}
              </Button>
            </>
          ) : (
            <>
              <Button variant="outline" disabled={busy} onClick={onClose}>
                {t("common.close")}
              </Button>
              {editable && (
                <Button
                  disabled={!dirty || busy}
                  onClick={() => {
                    void check();
                  }}
                >
                  {busy && <Spinner />}
                  {t("common.checkApply")}
                </Button>
              )}
            </>
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
