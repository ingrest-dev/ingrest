import { useTranslation } from "react-i18next";
import { RouterLink } from "@/lib/nav";
import { useImmer } from "use-immer";
import { useState } from "react";
import { RotateCw, TriangleAlert } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  getMaintSettings,
  listContainerLogFiles,
  rotateWebLogs,
  updateMaintSettings,
  type MaintSettings,
} from "@/api/gen";
import SegmentedControl from "@/components/SegmentedControl";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import { formatBytes } from "@/components/containers/ctr";
import { Alert, AlertDescription, AlertTitle, ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody, SheetSection } from "@/components/kit/sheet-layout";
import { Spinner } from "@/components/kit/spinner";
import { Switch } from "@/components/ui/switch";
import { describeError, fieldErrors, notifyError, notifySuccess } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import SkeletonRows from "@/components/SkeletonRows";

type Draft = MaintSettings & {
  journal: Required<MaintSettings["journal"]>;
};
type Props = { open: boolean; onOpenChange?: (value: boolean) => void };
export default function LogRotationSheet({ open, onOpenChange }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const settingsQ = useQuery({
    queryKey: ["maint-settings"],
    queryFn: async () => (await getMaintSettings()).data,
    enabled: open,
  });
  const ctrLogs = useQuery({
    queryKey: ["container-logs"],
    queryFn: async () => (await listContainerLogFiles()).data.items,
    refetchOnWindowFocus: false,
    enabled: open,
  });
  const normalized = (s: MaintSettings): Draft => ({
    ...(JSON.parse(JSON.stringify(s)) as MaintSettings),
    journal: {
      max_use: s.journal.max_use ?? "",
      max_age_days: s.journal.max_age_days ?? 0,
    },
  });
  const [draft, updateDraft] = useImmer<Draft | null>(null);
  const [seenData, setSeenData] = useState<MaintSettings | undefined | null>(null);
  if (settingsQ.data !== seenData) {
    setSeenData(settingsQ.data);
    if (settingsQ.data) updateDraft(normalized(settingsQ.data));
  }
  const dirty =
    !!draft &&
    !!settingsQ.data &&
    JSON.stringify(draft) !== JSON.stringify(normalized(settingsQ.data));
  const [saving, setSaving] = useState(false);
  const [saveMessage, setSaveMessage] = useState("");
  async function save() {
    if (!draft) return;
    setSaving(true);
    setSaveMessage("");
    try {
      const { data } = await withSudo(() =>
        updateMaintSettings({
          body: draft!,
        }),
      );
      qc.setQueryData(["maint-settings"], data);
      notifySuccess(t("disk.rotation.saved"));
      onOpenChange?.(false);
    } catch (e) {
      const fe = fieldErrors(e);
      setSaveMessage(fe.message || Object.values(fe.fields).join("\n"));
    } finally {
      setSaving(false);
    }
  }
  function reset() {
    if (settingsQ.data) updateDraft(normalized(settingsQ.data));
    setSaveMessage("");
  }
  const [prevOpen, setPrevOpen] = useState(open);
  if (open !== prevOpen) {
    setPrevOpen(open);
    if (open) reset();
  }
  const [rotating, setRotating] = useState(false);
  async function rotateNow() {
    setRotating(true);
    try {
      const { data } = await rotateWebLogs();
      notifySuccess(
        data.rotated.length
          ? t("disk.rotation.rotated", {
              files: data.rotated.join(", "),
            })
          : t("disk.rotation.nothing"),
      );
      void qc.invalidateQueries({
        queryKey: ["disk"],
      });
    } catch (e) {
      notifyError(e);
    } finally {
      setRotating(false);
    }
  }
  const sizeOptions = [10, 25, 50, 100, 250, 500, 1024].map((v) => ({
    value: v,
    label: v >= 1024 ? `${v / 1024} GB` : `${v} MB`,
  }));
  const mbLabel = (v: number) =>
    v === 0 ? t("disk.rotation.countOnly") : v >= 1024 ? `${+(v / 1024).toFixed(1)} GB` : `${v} MB`;
  const minBudget = 2 * (draft?.web.max_size_mb ?? 0);
  const budgetOptions = [0, 30, 125, 250, 350, 500, 700, 1024, 2048, 5120]
    .filter((v) => v === 0 || v >= minBudget)
    .map((v) => ({ value: v, label: mbLabel(v) }));
  const driverOptions = [
    {
      value: "json-file" as const,
      label: "json-file",
    },
    {
      value: "local" as const,
      label: "local",
    },
  ];
  const ctrSizeOptions = (["5m", "10m", "20m", "50m", "100m", "500m"] as const).map((v) => ({
    value: v,
    label: v.replace("m", " MB"),
  }));
  const ctrFileOptions = [1, 2, 3, 5, 10].map((v) => ({
    value: v,
    label: String(v),
  }));
  const journalUseOptions = ["", "64M", "128M", "256M", "512M", "1G", "2G", "4G"].map((v) => ({
    value: v,
    label: v ? v.replace("M", " MB").replace("G", " GB") : t("disk.rotation.systemDefault"),
  }));
  const journalAgeOptions = [0, 7, 30, 90].map((v) => ({
    value: v,
    label: v ? t("disk.rotation.days", { n: v }) : t("disk.rotation.systemDefault"),
  }));
  function withCurrent<T extends string | number>(
    opts: {
      value: T;
      label: string;
    }[],
    cur: T | undefined,
    label: (v: T) => string,
  ) {
    return cur === undefined || opts.some((o) => o.value === cur)
      ? opts
      : [
          ...opts,
          {
            value: cur,
            label: label(cur),
          },
        ];
  }
  const unlimited = (ctrLogs.data ?? []).filter((l) => !l.limited);
  const ctrCap = (() => {
    const d = draft?.containers;
    if (!d) return 0;
    return (ctrLogs.data?.length ?? 0) * parseInt(d.max_size) * d.max_file * (1 << 20);
  })();
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent>
        <SheetHeader>
          <SheetTitle>{t("disk.rotation.title")}</SheetTitle>
          <SheetDescription>{t("disk.rotation.hint")}</SheetDescription>
        </SheetHeader>
        <SheetBody>
          {settingsQ.isError ? (
            <ErrorAlert className="m-5 w-auto">{describeError(settingsQ.error)}</ErrorAlert>
          ) : !draft ? (
            <SkeletonRows count={4} className="gap-3 p-5" row="h-9" />
          ) : (
            <>
              <SheetSection
                title={t("disk.rotation.web")}
                action={
                  <Button variant="outline" disabled={rotating} onClick={rotateNow}>
                    {rotating ? <Spinner swap /> : <RotateCw />}
                    {t("disk.rotation.rotateNow")}
                  </Button>
                }
              >
                <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
                  <div className="flex flex-col gap-1.5">
                    <span className="text-sm font-medium">{t("disk.rotation.maxSize")}</span>
                    <SegmentedControl
                      value={draft.web.max_size_mb}
                      onValueChange={(v) =>
                        updateDraft((d) => {
                          if (d) d.web.max_size_mb = v;
                        })
                      }
                      options={withCurrent(sizeOptions, draft.web.max_size_mb, (v) => `${v} MB`)}
                    />
                  </div>
                  <div className="flex flex-col gap-1.5">
                    <span className="text-sm font-medium">{t("disk.rotation.keepSize")}</span>
                    <Select
                      value={String(draft.web.keep_mb)}
                      onValueChange={(v) =>
                        updateDraft((d) => {
                          if (d) d.web.keep_mb = Number(v);
                        })
                      }
                    >
                      <SelectTrigger className="w-40">
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        {withCurrent(budgetOptions, draft.web.keep_mb, mbLabel).map((o) => (
                          <SelectItem key={o.value} value={String(o.value)}>
                            {o.label}
                          </SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                  </div>
                  <p className="text-muted-foreground text-sm sm:col-span-2">
                    {t("disk.rotation.keepSizeHint", { files: draft.web.keep })}
                  </p>
                </div>
                <label className="flex cursor-pointer items-start justify-between gap-4">
                  <span className="flex flex-col">
                    <span className="text-sm font-medium">{t("disk.rotation.daily")}</span>
                    <span className="text-muted-foreground text-sm">
                      {t("disk.rotation.dailyHint")}
                    </span>
                  </span>
                  <Switch
                    checked={draft.web.daily}
                    onCheckedChange={(v) =>
                      updateDraft((d) => {
                        if (d) d.web.daily = v;
                      })
                    }
                    className="mt-0.5"
                  />
                </label>
                <label className="flex cursor-pointer items-start justify-between gap-4">
                  <span className="flex flex-col">
                    <span className="text-sm font-medium">{t("disk.rotation.compress")}</span>
                    <span className="text-muted-foreground text-sm">
                      {t("disk.rotation.compressHint")}
                    </span>
                  </span>
                  <Switch
                    checked={draft.web.compress}
                    onCheckedChange={(v) =>
                      updateDraft((d) => {
                        if (d) d.web.compress = v;
                      })
                    }
                    className="mt-0.5"
                  />
                </label>
              </SheetSection>
              <SheetSection
                title={t("disk.rotation.containers")}
                description={t("disk.rotation.containersHint")}
              >
                <div className="flex flex-col gap-1.5">
                  <span className="text-sm font-medium">{t("disk.rotation.driver")}</span>
                  <SegmentedControl
                    value={draft.containers.driver}
                    onValueChange={(v) =>
                      updateDraft((d) => {
                        if (d) d.containers.driver = v;
                      })
                    }
                    options={driverOptions}
                  />
                </div>
                <div className="flex flex-col gap-1.5">
                  <span className="text-sm font-medium">{t("disk.rotation.fileSize")}</span>
                  <SegmentedControl
                    value={draft.containers.max_size}
                    onValueChange={(v) =>
                      updateDraft((d) => {
                        if (d) d.containers.max_size = v;
                      })
                    }
                    options={ctrSizeOptions}
                  />
                </div>
                <div className="flex flex-col gap-1.5">
                  <span className="text-sm font-medium">{t("disk.rotation.files")}</span>
                  <SegmentedControl
                    value={draft.containers.max_file}
                    onValueChange={(v) =>
                      updateDraft((d) => {
                        if (d) d.containers.max_file = v;
                      })
                    }
                    options={withCurrent(ctrFileOptions, draft.containers.max_file, String)}
                  />
                </div>
                {ctrLogs.data?.length ? (
                  <span className="text-muted-foreground text-xs">
                    {t("disk.rotation.cap", { n: ctrLogs.data.length, size: formatBytes(ctrCap) })}
                  </span>
                ) : null}
                {unlimited.length ? (
                  <Alert variant="warning">
                    <TriangleAlert />
                    <AlertTitle className="line-clamp-none">
                      {t("disk.rotation.unlimited", { count: unlimited.length })}
                    </AlertTitle>
                    <AlertDescription className="flex flex-col gap-1.5">
                      <div className="flex flex-wrap gap-1.5">
                        {unlimited.slice(0, 12).map((l) => (
                          <RouterLink
                            key={l.id}
                            to={{
                              path: "/containers",
                              query: {
                                c: l.name,
                              },
                            }}
                            className="bg-background hover:bg-muted text-foreground rounded-md border px-2 py-0.5 font-mono text-xs"
                          >
                            {l.name}
                            {" · "}
                            {formatBytes(l.size)}
                          </RouterLink>
                        ))}
                      </div>
                      <span className="text-xs">{t("disk.rotation.recreateHint")}</span>
                    </AlertDescription>
                  </Alert>
                ) : null}
              </SheetSection>
              <SheetSection title="journald" description={t("disk.rotation.journalHint")}>
                <div className="flex flex-col gap-1.5">
                  <span className="text-sm font-medium">{t("disk.rotation.maxUse")}</span>
                  <SegmentedControl
                    value={draft.journal.max_use}
                    onValueChange={(v) =>
                      updateDraft((d) => {
                        if (d) d.journal.max_use = v;
                      })
                    }
                    options={withCurrent(journalUseOptions, draft.journal.max_use, String)}
                  />
                </div>
                <div className="flex flex-col gap-1.5">
                  <span className="text-sm font-medium">{t("disk.rotation.maxAge")}</span>
                  <SegmentedControl
                    value={draft.journal.max_age_days}
                    onValueChange={(v) =>
                      updateDraft((d) => {
                        if (d) d.journal.max_age_days = v;
                      })
                    }
                    options={withCurrent(journalAgeOptions, draft.journal.max_age_days, (v) =>
                      t("disk.rotation.days", { n: v }),
                    )}
                  />
                </div>
              </SheetSection>
            </>
          )}
        </SheetBody>
        <SheetFooter className="flex-col items-stretch gap-3">
          {saveMessage ? <ErrorAlert>{saveMessage}</ErrorAlert> : null}
          <div className="flex justify-end gap-2">
            <Button
              variant="outline"
              onClick={() => {
                onOpenChange?.(false);
              }}
            >
              {t("common.cancel")}
            </Button>
            <Button disabled={!dirty || saving} onClick={save}>
              {saving ? <Spinner /> : null}
              {t("common.save")}
            </Button>
          </div>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
