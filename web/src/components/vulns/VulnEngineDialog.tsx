import { useTranslation } from "react-i18next";
import { useState, Fragment } from "react";
import { TriangleAlert } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { getVulnSources, scanVulns, updateVulnSources } from "@/api/gen";
import ChoiceTile, { ChoiceGroup } from "@/components/ChoiceTile";
import { formatBytes } from "@/components/containers/ctr";
import { Alert, AlertDescription, AlertTitle, ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/kit/dialog";
import { Field, FieldDescription, FieldLabel } from "@/components/ui/field";
import { Spinner } from "@/components/kit/spinner";
import { Switch } from "@/components/ui/switch";
import { notifyError } from "@/composables/feedback";
import { isSudoCanceled, withSudo } from "@/composables/sudo";
import { sourcesBody, type VulnEngine } from "./vulns";

type Props = { open?: boolean; onOpenChange?: (value: boolean) => void };
export default function VulnEngineDialog({ open = false, onOpenChange }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const sources = useQuery({
    queryKey: ["vuln-sources"],
    queryFn: async () => (await getVulnSources()).data,
    enabled: open,
  });
  const [engine, setEngine] = useState<VulnEngine>("trivy");
  const [alsoOSV, setAlsoOSV] = useState(false);
  const [busy, setBusy] = useState(false);
  const [seen, setSeen] = useState<[boolean, typeof sources.data] | null>(null);
  if (!seen || seen[0] !== open || seen[1] !== sources.data) {
    setSeen([open, sources.data]);
    const s = sources.data;
    if (open) {
      setEngine(s?.engine ?? "trivy");
      setAlsoOSV(s?.engine === "trivy" && s.osv);
    }
  }
  const setup = sources.data?.setup;
  const needs = setup?.engines?.find((e) => e.engine === engine);
  const short = (() => {
    const free = setup?.free_disk_bytes ?? 0;
    return !!needs && free > 0 && needs.disk_bytes > free;
  })();
  const rows = (() => {
    const n = needs;
    if (!n) return [];
    return [
      {
        label: t("vulns.engine.download"),
        value: formatBytes(n.download_bytes),
      },
      {
        label: t("vulns.engine.disk"),
        value: formatBytes(n.disk_bytes),
      },
      {
        label: t("vulns.engine.free"),
        value: formatBytes(setup?.free_disk_bytes ?? 0),
      },
      {
        label: t("vulns.engine.memory"),
        value: formatBytes(n.memory_bytes),
      },
    ];
  })();
  const dropsTrivy = sources.data?.engine === "trivy" && engine === "osv";
  async function submit() {
    const s = sources.data;
    if (!s) return;
    setBusy(true);
    try {
      const osv = engine === "osv" || alsoOSV;
      await withSudo(() =>
        updateVulnSources({
          body: {
            ...sourcesBody(s),
            engine: engine,
            osv,
          },
        }),
      );
      await scanVulns();
      await Promise.all(
        ["vuln-sources", "vulns"].map((k) =>
          qc.invalidateQueries({
            queryKey: [k],
          }),
        ),
      );
      onOpenChange?.(false);
    } catch (err) {
      if (!isSudoCanceled(err)) notifyError(err);
    } finally {
      setBusy(false);
    }
  }
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>{t("vulns.engine.title")}</DialogTitle>
          <DialogDescription>{t("vulns.engine.subtitle")}</DialogDescription>
        </DialogHeader>
        <div className="flex min-w-0 flex-col gap-4">
          <ChoiceGroup value={engine} onValueChange={setEngine} className="sm:grid-cols-2">
            <ChoiceTile
              value="trivy"
              label={t("vulns.engine.trivy")}
              sub={t("vulns.engine.trivyHint")}
            />
            <ChoiceTile value="osv" label={t("vulns.engine.osv")} sub={t("vulns.engine.osvHint")} />
          </ChoiceGroup>
          <dl className="grid grid-cols-[1fr_auto] gap-x-4 gap-y-1.5 text-xs">
            {rows.map((r) => (
              <Fragment key={r.label}>
                <dt className="text-muted-foreground">{r.label}</dt>
                <dd className="text-right tabular-nums">{r.value}</dd>
              </Fragment>
            ))}
          </dl>
          {short ? <ErrorAlert>{t("vulns.engine.short")}</ErrorAlert> : null}
          {engine === "osv" ? (
            <Alert>
              <TriangleAlert />
              <AlertTitle>{t("vulns.engine.leaves")}</AlertTitle>
              <AlertDescription>{t("vulns.engine.leavesHint")}</AlertDescription>
            </Alert>
          ) : null}
          {engine === "osv" ? (
            <p className="text-muted-foreground text-sm text-pretty">
              {t("vulns.engine.osvLimits")} {dropsTrivy ? t("vulns.engine.dropsTrivy") : null}
            </p>
          ) : (
            <Field orientation="horizontal" className="items-start">
              <Switch id="engine-osv" checked={alsoOSV} onCheckedChange={setAlsoOSV} />
              <div className="flex flex-col gap-0.5">
                <FieldLabel htmlFor="engine-osv">{t("vulns.engine.also")}</FieldLabel>
                <FieldDescription>{t("vulns.engine.alsoHint")}</FieldDescription>
              </div>
            </Field>
          )}
        </div>
        <DialogFooter>
          <Button
            variant="outline"
            onClick={() => {
              onOpenChange?.(false);
            }}
          >
            {t("common.cancel")}
          </Button>
          <Button disabled={busy || !sources.data} onClick={submit}>
            {busy ? <Spinner /> : null}
            {t("vulns.engine.apply")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
