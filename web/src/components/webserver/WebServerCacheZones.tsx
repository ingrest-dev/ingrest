import DiffReviewDialog from "@/components/DiffReviewDialog";
import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import { useState } from "react";
import { Plus, Trash2 } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { listWebServerCacheZones, updateWebServerCacheZones, type EdgeCacheZone } from "@/api/gen";
import EmptyRow from "@/components/EmptyRow";
import FormSection from "@/components/FormSection";
import { ErrorAlert } from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import { DisabledHint } from "@/components/kit/disabled-hint";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Skeleton } from "@/components/ui/skeleton";
import FormFooter from "@/components/FormFooter";
import { useDiffReview } from "@/composables/diffReview";
import { fieldErrors, notifySuccess } from "@/composables/feedback";
import { queries } from "@/queries";

type Props = Record<string, never>;
export default function WebServerCacheZones(_props: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const zones = useQuery({
    queryKey: ["webserver-cache-zones"],
    queryFn: async () => (await listWebServerCacheZones()).data.items,
  });
  const sites = useQuery(queries.sites());
  const [rows, updateRows] = useImmer<EdgeCacheZone[]>([]);
  const [error, setError] = useState("");
  function reset() {
    updateRows(JSON.parse(JSON.stringify(zones.data ?? [])) as EdgeCacheZone[]);
    setError("");
  }
  const [seen, setSeen] = useState<typeof zones.data>();
  if (zones.data !== seen) {
    setSeen(zones.data);
    reset();
  }
  const clean = rows.map((z) => ({
    name: z.name.trim(),
    max_size: z.max_size?.trim() || undefined,
    keys: z.keys || undefined,
    inactive: z.inactive?.trim() || undefined,
  }));
  const dirty =
    JSON.stringify(clean) !==
    JSON.stringify(
      (zones.data ?? []).map((z) => ({
        name: z.name,
        max_size: z.max_size || undefined,
        keys: z.keys || undefined,
        inactive: z.inactive || undefined,
      })),
    );
  function usedBy(name: string) {
    return (sites.data ?? []).filter((s) => s.spec.cache?.zone === name).map((s) => s.name);
  }
  function add() {
    const names = new Set(rows.map((z) => z.name));
    let name = "shared";
    for (let i = 2; names.has(name); i++) name = `shared-${i}`;
    updateRows((d) => {
      d.push({
        name,
      });
    });
  }
  const flow = useDiffReview({
    check: async () => {
      setError("");
      const { data } = await updateWebServerCacheZones({
        body: { items: clean },
        query: { dry_run: true },
      });
      return { diff: data.diff ?? "", items: clean };
    },
    matches: (review) => JSON.stringify(review.items) === JSON.stringify(clean),
    apply: (review) => updateWebServerCacheZones({ body: { items: review.items } }),
    applied: async () => {
      notifySuccess(t("webserver.cacheZones.saved"));
      await qc.invalidateQueries({ queryKey: ["webserver-cache-zones"] });
      await qc.invalidateQueries({ queryKey: ["config-versions"] });
    },
    failed: (e) => {
      const fe = fieldErrors(e);
      setError(fe.message || Object.values(fe.fields).join("; "));
    },
  });
  const busy = !!flow.busy;
  return (
    <>
      <FormSection
        title={t("webserver.cacheZones.title")}
        description={t("webserver.cacheZones.hint")}
        bodyClass="gap-3"
        action={
          <Button variant="outline" onClick={add}>
            <Plus />
            {t("webserver.cacheZones.add")}
          </Button>
        }
        footer={
          <FormFooter
            dirty={dirty}
            busy={busy}
            cancelLabel={t("common.discard")}
            saveLabel={t("common.checkApply")}
            onCancel={reset}
            onSave={() => void flow.check()}
          />
        }
      >
        {zones.isPending ? (
          <Skeleton className="h-16" />
        ) : !rows.length ? (
          <EmptyRow>{t("webserver.cacheZones.empty")}</EmptyRow>
        ) : (
          <>
            <div className="text-muted-foreground hidden grid-cols-[minmax(0,1fr)_7rem_7rem_7rem_2.25rem] gap-2 px-0.5 text-xs sm:grid">
              <span>{t("webserver.cacheZones.name")}</span>
              <span>{t("webserver.cacheZones.maxSize")}</span>
              <span>{t("webserver.cacheZones.keys")}</span>
              <span>{t("webserver.cacheZones.inactive")}</span>
            </div>
            {rows.map((z, i) => (
              <div key={i} className="flex flex-col gap-1">
                <div className="grid grid-cols-2 gap-2 sm:grid-cols-[minmax(0,1fr)_7rem_7rem_7rem_2.25rem]">
                  <Input
                    value={z.name}
                    onChange={(e) =>
                      updateRows((d) => {
                        d[i]!.name = e.target.value;
                      })
                    }
                    maxLength={31}
                    aria-label={t("webserver.cacheZones.name")}
                    className="col-span-2 sm:col-span-1 font-mono"
                  />
                  <Input
                    className="font-mono"
                    value={z.max_size ?? ""}
                    onChange={(e) =>
                      updateRows((d) => {
                        d[i]!.max_size = e.target.value;
                      })
                    }
                    placeholder="1g"
                    aria-label={t("webserver.cacheZones.maxSize")}
                  />
                  <Input
                    value={z.keys ?? ""}
                    type="number"
                    min={1}
                    max={1024}
                    placeholder="10"
                    aria-label={t("webserver.cacheZones.keys")}
                    onChange={(e) => {
                      const v = e.target.value;
                      updateRows((d) => {
                        d[i]!.keys = v === "" ? undefined : Number(v);
                      });
                    }}
                  />
                  <Input
                    className="font-mono"
                    value={z.inactive ?? ""}
                    onChange={(e) =>
                      updateRows((d) => {
                        d[i]!.inactive = e.target.value;
                      })
                    }
                    placeholder="1d"
                    aria-label={t("webserver.cacheZones.inactive")}
                  />
                  <DisabledHint
                    reason={
                      usedBy(z.name).length
                        ? t("webserver.cacheZones.inUse", { list: usedBy(z.name).join(", ") })
                        : undefined
                    }
                  >
                    <Button
                      variant="ghost"
                      size="icon"
                      disabled={usedBy(z.name).length > 0}
                      aria-label={t("common.delete")}
                      onClick={() => {
                        updateRows((d) => {
                          d.splice(i, 1);
                        });
                      }}
                    >
                      <Trash2 />
                    </Button>
                  </DisabledHint>
                </div>
                {usedBy(z.name).length > 0 && (
                  <div className="flex flex-wrap gap-1">
                    {usedBy(z.name).map((n) => (
                      <Badge key={n} variant="secondary" className="font-mono">
                        {n}
                      </Badge>
                    ))}
                  </div>
                )}
              </div>
            ))}
          </>
        )}
        <p className="text-muted-foreground text-sm text-pretty">
          {t("webserver.cacheZones.note")}
        </p>
        {error && <ErrorAlert>{error}</ErrorAlert>}
      </FormSection>
      <DiffReviewDialog
        {...flow.dialog}
        title={t("webserver.cacheZones.reviewTitle")}
        hint={t("webserver.resolver.reviewHint")}
      />
    </>
  );
}
