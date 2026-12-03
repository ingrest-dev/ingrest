import { useTranslation } from "react-i18next";
import { useState } from "react";
import FormSection from "@/components/FormSection";
import ConfirmDialog from "@/components/ConfirmDialog";
import { Eraser } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { getSiteLive, purgeSiteCache } from "@/api/gen";
import KpiStrip from "@/components/KpiStrip";
import { formatBytes } from "@/components/containers/ctr";
import CacheFields from "@/components/sites/CacheFields";
import { produce } from "immer";
import { useSiteEditor } from "@/components/sites/editor";
import { ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldGroup,
  FieldLabel,
} from "@/components/ui/field";
import { Spinner } from "@/components/kit/spinner";
import { Switch } from "@/components/ui/switch";
import { Textarea } from "@/components/ui/textarea";
import { describeError, notifySuccess } from "@/composables/feedback";

type Props = Record<string, never>;
export default function SiteCache(_props: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const { site, draft, setDraft, errors } = useSiteEditor();
  const spec = draft.spec;
  const saved = !!site.spec.cache;
  const sharedZone = !!site.spec.cache?.zone;
  const enabled = !!spec.cache;
  const setEnabled = (v: boolean) => {
    setDraft(
      produce((d) => {
        d.spec.cache = v ? {} : undefined;
      }),
    );
  };
  const live = useQuery({
    queryKey: ["sites", site.id, "live"],
    queryFn: async () =>
      (
        await getSiteLive({
          path: {
            id: site.id,
          },
        })
      ).data,
    enabled: saved,
    refetchInterval: 10_000,
  });
  const stats = (() => {
    const c = live.data?.cache;
    if (!c) return [];
    const lookups = c.hit + c.miss + c.expired + c.stale + c.updating;
    const ratio = lookups ? Math.round(((c.hit + c.stale + c.updating) / lookups) * 100) : 0;
    return [
      {
        label: t("sites.cache.ratio"),
        value: lookups ? `${ratio}%` : "—",
        sub: t("sites.cache.lookups", { count: lookups }),
      },
      {
        label: t("sites.cache.hit"),
        value: c.hit,
        sub: t("sites.cache.staleN", { n: c.stale + c.updating }),
      },
      {
        label: t("sites.cache.miss"),
        value: c.miss + c.expired,
        sub: t("sites.cache.bypassN", { n: c.bypass }),
      },
      {
        label: t("sites.cache.size"),
        value: formatBytes(c.size),
        sub: c.max_size ? `/ ${formatBytes(c.max_size)}` : undefined,
      },
    ];
  })();
  const [urls, setUrls] = useState("");
  const [confirmPurge, setConfirmPurge] = useState(false);
  const [purging, setPurging] = useState(false);
  const [purgeError, setPurgeError] = useState("");
  async function purge(all: boolean) {
    setPurging(true);
    setPurgeError("");
    try {
      const list = all ? [] : urls.split(/\s+/).filter(Boolean);
      const { data } = await purgeSiteCache({
        path: {
          id: site.id,
        },
        body: {
          urls: list,
        },
      });
      notifySuccess(t("sites.cache.purged", { count: data.removed }));
      if (!all) setUrls("");
      setConfirmPurge(false);
      await qc.invalidateQueries({
        queryKey: ["sites", site.id, "live"],
      });
    } catch (e) {
      setPurgeError(describeError(e));
    } finally {
      setPurging(false);
    }
  }
  return (
    <>
      <FormSection title={t("sites.cache.title")} description={t("sites.cache.hint")}>
        <FieldGroup className="gap-5">
          <Field orientation="horizontal">
            <FieldContent>
              <FieldLabel htmlFor="c-on">{t("sites.cache.enabled")}</FieldLabel>
              <FieldDescription>{t("sites.cache.enabledHint")}</FieldDescription>
            </FieldContent>
            <Switch id="c-on" checked={enabled} onCheckedChange={setEnabled} />
          </Field>
          {spec.cache && (
            <CacheFields
              value={spec.cache}
              onValueChange={(v) =>
                setDraft(
                  produce((d) => {
                    d.spec.cache = v;
                  }),
                )
              }
              prefix="spec.cache"
              errors={errors}
            />
          )}
        </FieldGroup>
      </FormSection>
      {saved && (
        <>
          {stats.length > 0 && <KpiStrip items={stats} />}
          <FormSection
            title={t("sites.cache.purgeTitle")}
            description={t("sites.cache.purgeHint")}
            bodyClass="gap-3"
          >
            <Textarea
              className="font-mono"
              value={urls}
              onChange={(e) => setUrls(e.target.value)}
              rows={3}
              spellCheck="false"
              placeholder={`https://${site.spec.domains?.[0] ?? "example.com"}/page`}
            />
            {purgeError && <ErrorAlert>{purgeError}</ErrorAlert>}
            <div className="flex flex-wrap gap-2">
              <Button
                variant="outline"
                disabled={purging || !urls.trim()}
                onClick={() => {
                  void purge(false);
                }}
              >
                {purging ? <Spinner swap /> : <Eraser />}
                {t("sites.cache.purgeUrls")}
              </Button>
              {!sharedZone && (
                <Button
                  variant="outline"
                  disabled={purging}
                  onClick={() => {
                    setConfirmPurge(true);
                  }}
                >
                  {t("sites.cache.purgeAll")}
                </Button>
              )}
            </div>
          </FormSection>
          <ConfirmDialog
            open={confirmPurge}
            onOpenChange={setConfirmPurge}
            title={t("sites.cache.purgeAll")}
            message={t("sites.cache.purgeAllHint")}
            action={t("sites.cache.purgeAll")}
            busy={purging}
            onConfirm={() => {
              void purge(true);
            }}
          />
        </>
      )}
    </>
  );
}
