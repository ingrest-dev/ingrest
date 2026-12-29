import { useState } from "react";
import { useTranslation } from "react-i18next";
import { produce } from "immer";
import { EyeOff, Lightbulb, RefreshCw, ShieldCheck, TriangleAlert } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  listSiteRecommendations,
  setShieldPreset,
  setSiteRecommendationHidden,
  type SiteRecommendation,
} from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import ListCard from "@/components/ListCard";
import { formatBytes } from "@/components/containers/ctr";
import { compact } from "@/components/shield/shield";
import { useSiteEditor } from "@/components/sites/editor";
import { applyFix, fixApplied, fixSection, presetScope } from "@/components/sites/recommend";
import { ErrorAlert } from "@/components/kit/alert";
import { Spinner } from "@/components/kit/spinner";
import { TextButton } from "@/components/kit/text-button";
import { Button } from "@/components/ui/button";
import EmptyRow from "@/components/EmptyRow";
import { Skeleton } from "@/components/ui/skeleton";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import { formatDateTime } from "@/composables/datetime";
import { describeError, notifyError, notifySuccess } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import { queries } from "@/queries";

export default function SiteRecommendations() {
  const { t, i18n } = useTranslation();
  const { site, draft, setDraft, go } = useSiteEditor();
  const qc = useQueryClient();
  const [showHidden, setShowHidden] = useState(false);
  const [busy, setBusy] = useState("");
  const [refreshing, setRefreshing] = useState(false);
  const [preset, setPreset] = useState<SiteRecommendation | null>(null);
  const recommendations = queries.siteRecommendations(site.id);
  const key = recommendations.queryKey;
  const query = useQuery(recommendations);
  const data = query.data;
  const known = (r: SiteRecommendation) => i18n.exists(`sites.recommend.items.${r.key}.title`);
  const items = data?.items.filter(known) ?? [];
  const hiddenItems = data?.hidden.filter(known) ?? [];

  async function refresh() {
    setRefreshing(true);
    try {
      const res = (
        await listSiteRecommendations({ path: { id: site.id }, query: { refresh: true } })
      ).data;
      qc.setQueryData(key, res);
    } catch (err) {
      notifyError(err);
    } finally {
      setRefreshing(false);
    }
  }
  async function hide(r: SiteRecommendation, hidden: boolean) {
    setBusy(r.key);
    try {
      await setSiteRecommendationHidden({ path: { id: site.id, key: r.key }, body: { hidden } });
      await qc.invalidateQueries({ queryKey: key });
    } catch (err) {
      notifyError(err);
    } finally {
      setBusy("");
    }
  }
  function apply(r: SiteRecommendation) {
    if (!r.fix) return;
    if (r.fix === "shield_preset") {
      setPreset(r);
      return;
    }
    const fix = r.fix;
    setDraft(produce((d) => applyFix(d, fix)));
    go(fixSection[fix]);
  }
  async function enablePreset() {
    const r = preset;
    const name = r?.preset;
    if (!name) return;
    setBusy(r.key);
    try {
      const state = await qc.fetchQuery({ ...queries.shield(), staleTime: 0 });
      await withSudo(() =>
        setShieldPreset({
          path: { key: name },
          body: { enabled: true, ...presetScope(state?.rules ?? [], name, site.id) },
        }),
      );
      await qc.invalidateQueries({ queryKey: ["shield"] });
      await qc.invalidateQueries({ queryKey: key });
      notifySuccess(t("sites.recommend.presetOn"));
      setPreset(null);
    } catch (err) {
      notifyError(err);
    } finally {
      setBusy("");
    }
  }

  function values(r: SiteRecommendation) {
    const n = r.numbers;
    return {
      requests: compact(n.requests ?? 0),
      lookups: compact(n.lookups ?? 0),
      bytes: formatBytes(n.bytes ?? 0),
      saved: formatBytes(n.saved ?? 0),
      share: `${Math.round(n.share ?? 0)}%`,
      ms: Math.round(n.ms ?? 0),
      preset: r.preset ? t(`sites.recommend.presets.${r.preset}`, { defaultValue: r.preset }) : "",
    };
  }

  function action(r: SiteRecommendation, hidden: boolean) {
    if (hidden)
      return (
        <Button variant="outline" disabled={busy === r.key} onClick={() => void hide(r, false)}>
          {t("sites.recommend.restore")}
        </Button>
      );
    if (r.fix && r.fix !== "shield_preset" && fixApplied(draft, r.fix)) {
      const section = fixSection[r.fix];
      return (
        <Button variant="outline" onClick={() => go(section)}>
          {t("sites.recommend.inDraft")}
        </Button>
      );
    }
    if (r.fix && !site.spec.custom)
      return (
        <Button variant="outline" disabled={busy === r.key} onClick={() => apply(r)}>
          {t("sites.recommend.apply")}
        </Button>
      );
    if (r.section) {
      const section = r.section;
      return (
        <Button variant="outline" onClick={() => go(section)}>
          {t("sites.recommend.open")}
        </Button>
      );
    }
    return null;
  }

  function row(r: SiteRecommendation, hidden: boolean) {
    const act = action(r, hidden);
    return (
      <div
        key={r.key}
        data-recommendation={r.key}
        className="grid grid-cols-[auto_minmax(0,1fr)_auto] gap-x-3 px-4 py-3 sm:grid-cols-[auto_minmax(0,1fr)_auto_auto]"
      >
        {r.severity === "warn" ? (
          <TriangleAlert className="text-warning mt-0.5 size-4" />
        ) : (
          <Lightbulb className="text-muted-foreground mt-0.5 size-4" />
        )}
        <div className="flex min-w-0 flex-col gap-1">
          <p className="text-sm font-medium">
            {t(`sites.recommend.items.${r.key}.title`, values(r))}
          </p>
          <p className="text-muted-foreground text-sm">
            {t(`sites.recommend.items.${r.key}.text`, values(r))}
          </p>
          {r.numbers.unhashed !== undefined && (
            <p className="text-muted-foreground text-sm">
              {t("sites.recommend.unhashed", { requests: compact(r.numbers.unhashed) })}
            </p>
          )}
          {r.numbers.preset_custom === 1 && (
            <p className="text-muted-foreground text-sm">{t("sites.recommend.presetCustom")}</p>
          )}
          {r.numbers.shield_off === 1 && (
            <p className="text-muted-foreground text-sm">{t("sites.recommend.shieldOff")}</p>
          )}
          {!!r.paths?.length && (
            <ul className="flex flex-col gap-0.5">
              {r.paths.slice(0, 3).map((p) => (
                <li key={p} title={p} className="text-muted-foreground truncate font-mono text-xs">
                  {p}
                </li>
              ))}
            </ul>
          )}
        </div>
        {act && (
          <div className="col-start-2 row-start-2 mt-2 justify-self-start sm:col-start-3 sm:row-start-1 sm:mt-0 sm:self-start">
            {act}
          </div>
        )}
        {!hidden && (
          <Tooltip>
            <TooltipTrigger
              render={
                <Button
                  variant="ghost"
                  size="icon"
                  className="col-start-3 row-start-1 -my-0.5 sm:col-start-4"
                  aria-label={t("sites.recommend.hide")}
                  disabled={busy === r.key}
                  onClick={() => void hide(r, true)}
                />
              }
            >
              <EyeOff />
            </TooltipTrigger>
            <TooltipContent>{t("sites.recommend.hide")}</TooltipContent>
          </Tooltip>
        )}
      </div>
    );
  }

  return (
    <>
      <div className="flex flex-wrap items-center justify-between gap-3">
        <p className="text-muted-foreground text-sm">
          {data
            ? t("sites.recommend.hint", {
                requests: compact(data.window.requests),
                at: formatDateTime(data.scanned_at),
              })
            : t("sites.recommend.scanning")}
        </p>
        <Button
          variant="outline"
          disabled={refreshing || query.isFetching}
          onClick={() => void refresh()}
        >
          {refreshing || query.isFetching ? <Spinner swap /> : <RefreshCw />}
          {t("sites.recommend.refresh")}
        </Button>
      </div>
      {query.isError ? (
        <ErrorAlert>{describeError(query.error)}</ErrorAlert>
      ) : !data ? (
        <ListCard>
          <div className="divide-y">
            {[0, 1, 2].map((i) => (
              <div key={i} className="flex gap-3 px-4 py-3">
                <Skeleton className="mt-0.5 size-4 shrink-0" />
                <div className="flex flex-1 flex-col gap-2">
                  <Skeleton className="h-4 w-48" />
                  <Skeleton className="h-4 w-full max-w-xl" />
                </div>
              </div>
            ))}
          </div>
        </ListCard>
      ) : (
        <>
          {data.window.partial && (
            <p className="text-muted-foreground text-sm">
              {t("sites.recommend.partial", { from: formatDateTime(data.window.from) })}
            </p>
          )}
          {!!data.unchecked?.length && (
            <p className="text-muted-foreground text-sm">{t("sites.recommend.unchecked")}</p>
          )}
          {!data.enough || !items.length ? (
            <ListCard>
              <EmptyRow title={t(data.enough ? "sites.recommend.none" : "sites.recommend.little")}>
                {t(data.enough ? "sites.recommend.noneHint" : "sites.recommend.littleHint")}
              </EmptyRow>
            </ListCard>
          ) : (
            <ListCard>
              <div className="divide-y">{items.map((r) => row(r, false))}</div>
            </ListCard>
          )}
          {!!hiddenItems.length && (
            <div className="flex flex-col gap-2">
              <p className="text-sm">
                <TextButton
                  muted

                  onClick={() => setShowHidden((v) => !v)}
                >
                  {showHidden
                    ? t("sites.recommend.hideHidden")
                    : t("sites.recommend.showHidden", { count: hiddenItems.length })}
                </TextButton>
              </p>
              {showHidden && (
                <ListCard>
                  <div className="divide-y">{hiddenItems.map((r) => row(r, true))}</div>
                </ListCard>
              )}
            </div>
          )}
        </>
      )}
      <ConfirmDialog
        open={!!preset}
        onOpenChange={(v) => !v && setPreset(null)}
        destructive={false}
        title={t("sites.recommend.presetTitle")}
        message={
          preset?.preset
            ? t("sites.recommend.presetMessage", {
                preset: t(`sites.recommend.presets.${preset.preset}`, {
                  defaultValue: preset.preset,
                }),
                site: site.name,
              })
            : ""
        }
        action={t("sites.recommend.presetConfirm")}
        icon={ShieldCheck}
        busy={!!preset && busy === preset.key}
        onConfirm={() => void enablePreset()}
      />
    </>
  );
}
