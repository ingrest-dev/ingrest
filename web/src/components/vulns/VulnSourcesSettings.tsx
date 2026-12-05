import { TextButton } from "@/components/kit/text-button";
import { useTranslation } from "react-i18next";
import { useState } from "react";
import { tx } from "@/i18n";
import { cn } from "@/lib/utils";
import { Dynamic } from "@/lib/dynamic";
import {
  ArrowDown,
  ArrowUp,
  CircleAlert,
  CircleCheck,
  Plus,
  RotateCcw,
  Trash2,
} from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  getVulnSources,
  scanVulns,
  updateVulnSources,
  type VulnSourceCheck,
  type VulnSources,
} from "@/api/gen";
import CronTaskLink from "@/components/cron/CronTaskLink";
import FormFooter from "@/components/FormFooter";
import SegmentedControl from "@/components/SegmentedControl";
import { Button } from "@/components/ui/button";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { SheetSection } from "@/components/kit/sheet-layout";
import { Skeleton } from "@/components/ui/skeleton";
import { Switch } from "@/components/ui/switch";
import {
  TagsInput,
  TagsInputInput,
  TagsInputItem,
  TagsInputItemDelete,
  TagsInputItemText,
} from "@/components/kit/tags-input";
import ConfirmDialog from "@/components/ConfirmDialog";
import { Spinner } from "@/components/kit/spinner";
import { formatRelative } from "@/composables/datetime";
import { notifyError, notifySuccess } from "@/composables/feedback";
import { isSudoCanceled, withSudo } from "@/composables/sudo";
import { useSections } from "./sections";
import { sourcesBody } from "./vulns";
import VulnEngineDialog from "./VulnEngineDialog";
import VulnPurge from "./VulnPurge";

type Form = Omit<
  VulnSources,
  "check_minutes" | "db_check" | "osv_check" | "kev_check" | "setup"
> & {
  check_minutes: number;
};
const forms = new WeakMap<VulnSources, Form>();
function serverForm(s: VulnSources): Form {
  let f = forms.get(s);
  if (!f) {
    f = {
      engine: s.engine,
      check_minutes: Number(s.check_minutes),
      full_hours: s.full_hours,
      host: s.host ?? false,
      osv: s.osv,
      osv_exclude: [...(s.osv_exclude ?? [])],
      kev: s.kev,
      epss: s.epss,
      db_repositories: [...(s.db_repositories ?? [])],
      disabled: s.disabled ?? false,
    };
    forms.set(s, f);
  }
  return f;
}
type Props = Record<string, never>;
export default function VulnSourcesSettings(_props: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const sources = useQuery({
    queryKey: ["vuln-sources"],
    queryFn: async () => (await getVulnSources()).data,
    refetchInterval: 60_000,
  });
  const defaults = ["ghcr.io/aquasecurity/trivy-db:2", "mirror.gcr.io/aquasec/trivy-db:2"];
  const server = sources.data ? serverForm(sources.data) : undefined;
  const { form, set, busy, errors, dirty, reset, save } = useSections<Form>(
    server,
    () => ({
      check_minutes: 60,
      full_hours: 24,
      host: false,
      osv: true,
      osv_exclude: [],
      kev: true,
      epss: true,
      db_repositories: [...defaults],
      disabled: false,
    }),
    async (body) => {
      await updateVulnSources({
        body: {
          ...body,
          check_minutes: body.check_minutes as VulnSources["check_minutes"],
        },
      });
      await Promise.all(
        ["vuln-sources", "cron"].map((k) =>
          qc.invalidateQueries({
            queryKey: [k],
          }),
        ),
      );
    },
    t("common.saved"),
  );
  const scheduleKeys: (keyof Form)[] = ["check_minutes", "full_hours"];
  const dbKeys: (keyof Form)[] = ["db_repositories"];
  const serviceKeys: (keyof Form)[] = ["host", "osv", "osv_exclude", "kev", "epss"];
  const scheduleDirty = dirty(scheduleKeys);
  const dbDirty = dirty(dbKeys);
  const servicesDirty = dirty(serviceKeys);
  const intervalOptions = ["15", "60", "360", "1440"].map((v) => ({
    value: v,
    label: tx(`vulns.sources.every.${v}`),
  }));
  const interval = String(form.check_minutes);
  const setInterval = (v: string) => {
    set("check_minutes", Number(v));
  };
  const fullOptions = [12, 24, 48, 72, 168].map((h) => ({
    value: String(h),
    label: t("vulns.sources.hours", { n: h }),
  }));
  const full = String(form.full_hours);
  const setFull = (v: string) => {
    set("full_hours", Number(v));
  };
  const [newRepo, setNewRepo] = useState("");
  function addRepo() {
    const r = newRepo.trim();
    if (!r || form.db_repositories.includes(r) || form.db_repositories.length >= 5) return;
    set("db_repositories", [...form.db_repositories, r]);
    setNewRepo("");
  }
  function moveRepo(i: number, d: number) {
    const list = [...form.db_repositories];
    [list[i], list[i + d]] = [list[i + d]!, list[i]!];
    set("db_repositories", list);
  }
  const isDefault = JSON.stringify(form.db_repositories) === JSON.stringify(defaults);
  function checkLine(c: VulnSourceCheck | undefined, info?: (s: string) => string) {
    if (!c?.at)
      return {
        ok: true,
        text: t("vulns.sources.never"),
      };
    if (c.error)
      return {
        ok: false,
        text: `${formatRelative(c.at)} · ${c.error}`,
      };
    return {
      ok: true,
      text: [formatRelative(c.at), c.info && info ? info(c.info) : ""].filter(Boolean).join(" · "),
    };
  }
  const engine = sources.data?.engine;
  const osvOnly = engine === "osv";
  const [choosing, setChoosing] = useState(false);
  const off = !!sources.data?.disabled;
  const [confirmOff, setConfirmOff] = useState(false);
  const [switching, setSwitching] = useState(false);
  async function setScanner(disabled: boolean) {
    const s = sources.data;
    if (!s) return;
    setSwitching(true);
    try {
      await withSudo(() => updateVulnSources({ body: { ...sourcesBody(s), disabled } }));
      if (!disabled) await scanVulns();
      setConfirmOff(false);
      await qc.invalidateQueries({ predicate: (q) => String(q.queryKey[0]).startsWith("vuln") });
      notifySuccess(disabled ? t("vulns.engine.turnedOff") : t("vulns.engine.turnedOn"));
    } catch (err) {
      if (!isSudoCanceled(err)) notifyError(err);
    } finally {
      setSwitching(false);
    }
  }
  const dbCheck = checkLine(sources.data?.db_check, (r) => r);
  const osvCheck = checkLine(sources.data?.osv_check, (n) =>
    t("vulns.sources.osvSent", { n: Number(n) }),
  );
  const kevCheck = checkLine(sources.data?.kev_check);
  return sources.isPending ? (
    <div className="p-5">
      <Skeleton className="h-64 rounded-lg" />
    </div>
  ) : (
    <>
      <SheetSection
        title={t("vulns.engine.section")}
        action={
          <>
            {engine ? (
              <Button
                variant="outline"
                disabled={switching}
                onClick={() => {
                  if (off) void setScanner(false);
                  else setConfirmOff(true);
                }}
              >
                {switching && off ? <Spinner /> : null}
                {off ? t("vulns.engine.turnOn") : t("vulns.engine.turnOff")}
              </Button>
            ) : null}
            <Button
              variant="outline"
              onClick={() => {
                setChoosing(true);
              }}
            >
              {engine ? t("vulns.engine.change") : t("vulns.engine.choose")}
            </Button>
          </>
        }
      >
        <p className="text-sm">{engine ? t(`vulns.engine.${engine}`) : t("vulns.engine.none")}</p>
        {off ? (
          <FieldDescription>{t("vulns.engine.offHint")}</FieldDescription>
        ) : engine ? (
          <FieldDescription>{t(`vulns.engine.${engine}Hint`)}</FieldDescription>
        ) : null}
        <VulnEngineDialog open={choosing} onOpenChange={setChoosing} />
        <ConfirmDialog
          open={confirmOff}
          onOpenChange={setConfirmOff}
          title={t("vulns.engine.offTitle")}
          message={t("vulns.engine.offMessage")}
          action={t("vulns.engine.turnOff")}
          busy={switching}
          onConfirm={() => void setScanner(true)}
        />
      </SheetSection>
      <SheetSection
        title={t("vulns.sources.schedule")}
        description={t("vulns.sources.scheduleHint")}
        action={<CronTaskLink task="vulns.scan" className="text-xs" />}
      >
        <FieldGroup className="gap-5">
          <Field data-invalid={!!errors.check_minutes || undefined}>
            <FieldLabel>{t("vulns.sources.interval")}</FieldLabel>
            <SegmentedControl
              value={interval}
              onValueChange={setInterval}
              options={intervalOptions}
              full
            />
            <FieldDescription>{t("vulns.sources.intervalHint")}</FieldDescription>
            {errors.check_minutes ? <FieldError>{errors.check_minutes}</FieldError> : null}
          </Field>
          <Field data-invalid={!!errors.full_hours || undefined}>
            <FieldLabel>{t("vulns.sources.full")}</FieldLabel>
            <SegmentedControl value={full} onValueChange={setFull} options={fullOptions} full />
            <FieldDescription>{t("vulns.sources.fullHint")}</FieldDescription>
            {errors.full_hours ? <FieldError>{errors.full_hours}</FieldError> : null}
          </Field>
        </FieldGroup>
        <FormFooter
          bare
          dirty={scheduleDirty}
          busy={busy === "schedule"}
          onSave={() => {
            void save("schedule", scheduleKeys);
          }}
          onCancel={() => {
            reset(scheduleKeys);
          }}
        />
      </SheetSection>
      {!osvOnly ? (
        <SheetSection title={t("vulns.sources.db")} description={t("vulns.sources.dbHint")}>
          <div className="flex flex-col divide-y rounded-lg border">
            {form.db_repositories.map((r, i) => (
              <div key={r} className="flex items-center gap-2 py-1.5 pr-2 pl-3">
                <span className="text-muted-foreground w-4 font-mono text-xs tabular-nums">
                  {i + 1}
                </span>
                <span title={r} className="min-w-0 flex-1 truncate font-mono text-xs">
                  {r}
                </span>
                <Button
                  type="button"
                  variant="ghost"
                  size="icon-sm"
                  disabled={i === 0}
                  aria-label={t("vulns.policy.up")}
                  onClick={() => {
                    moveRepo(i, -1);
                  }}
                >
                  <ArrowUp />
                </Button>
                <Button
                  type="button"
                  variant="ghost"
                  size="icon-sm"
                  disabled={i === form.db_repositories.length - 1}
                  aria-label={t("vulns.policy.down")}
                  onClick={() => {
                    moveRepo(i, 1);
                  }}
                >
                  <ArrowDown />
                </Button>
                <Button
                  type="button"
                  variant="ghost"
                  size="icon-sm"
                  disabled={form.db_repositories.length === 1}
                  aria-label={t("common.delete")}
                  onClick={() => {
                    set(
                      "db_repositories",
                      form.db_repositories.filter((_, j) => j !== i),
                    );
                  }}
                >
                  <Trash2 />
                </Button>
              </div>
            ))}
          </div>
          <div className="flex flex-col gap-3">
            <div className="flex gap-2">
              <Input
                className="font-mono"
                value={newRepo}
                onChange={(e) => setNewRepo(e.target.value)}
                placeholder="public.ecr.aws/aquasecurity/trivy-db:2"
                disabled={form.db_repositories.length >= 5}
                onKeyDown={(e) => {
                  if (e.key !== "Enter") return;
                  e.preventDefault();
                  addRepo();
                }}
              />
              <Button
                type="button"
                variant="outline"
                disabled={!newRepo.trim() || form.db_repositories.length >= 5}
                onClick={addRepo}
              >
                <Plus />
                {t("vulns.sources.add")}
              </Button>
            </div>
            {errors.db_repositories ? <FieldError>{errors.db_repositories}</FieldError> : null}
            <p className="text-muted-foreground text-sm text-pretty">{t("vulns.sources.dbAuth")}</p>
            <p
              className={cn([
                "flex items-start gap-1.5 text-sm",
                dbCheck.ok ? "text-muted-foreground" : "text-destructive-fg",
              ])}
            >
              <Dynamic
                is={dbCheck.ok ? CircleCheck : CircleAlert}
                className="mt-px size-3.5 shrink-0"
              />
              <span className="min-w-0 break-words">
                {t("vulns.sources.lastCheck")}
                {": "}
                {dbCheck.text}
              </span>
            </p>
          </div>
          <FormFooter
            bare
            dirty={dbDirty}
            busy={busy === "db"}
            onSave={() => {
              void save("db", dbKeys);
            }}
            onCancel={() => {
              reset(dbKeys);
            }}
          >
            {!isDefault ? (
              <TextButton
                type="button"
                onClick={() => {
                  set("db_repositories", [...defaults]);
                }}
                className="text-muted-foreground"
              >
                <RotateCcw />
                {t("vulns.sources.reset")}
              </TextButton>
            ) : null}
          </FormFooter>
        </SheetSection>
      ) : null}
      <SheetSection
        title={t("vulns.sources.services")}
        description={t("vulns.sources.servicesHint")}
      >
        <div className="flex flex-col gap-3 pb-4">
          {!osvOnly ? (
            <Field orientation="horizontal" className="items-start">
              <Switch id="src-host" checked={form.host} onCheckedChange={(v) => set("host", v)} />
              <div className="flex flex-col gap-0.5">
                <FieldLabel htmlFor="src-host">{t("vulns.sources.host")}</FieldLabel>
                <FieldDescription>{t("vulns.sources.hostHint")}</FieldDescription>
              </div>
            </Field>
          ) : null}
          {!osvOnly ? (
            <Field orientation="horizontal" className="items-start">
              <Switch id="src-osv" checked={form.osv} onCheckedChange={(v) => set("osv", v)} />
              <div className="flex flex-col gap-0.5">
                <FieldLabel htmlFor="src-osv">
                  {"OSV "}
                  <span className="text-muted-foreground font-mono text-xs font-normal">
                    api.osv.dev
                  </span>
                </FieldLabel>
                <FieldDescription>{t("vulns.sources.osvHint")}</FieldDescription>
              </div>
            </Field>
          ) : null}
          {form.osv ? (
            <Field
              data-invalid={!!errors.osv_exclude || undefined}
              className={cn(!osvOnly && "pl-11")}
            >
              <FieldLabel>{t("vulns.sources.exclude")}</FieldLabel>
              <TagsInput
                value={form.osv_exclude}
                onValueChange={(v) => set("osv_exclude", v)}
                addOnBlur={true}
                addOnPaste={true}
                delimiter={/[\s,]+/}
                className="font-mono text-xs"
              >
                {form.osv_exclude.map((g) => (
                  <TagsInputItem key={g} value={g}>
                    <TagsInputItemText />
                    <TagsInputItemDelete />
                  </TagsInputItem>
                ))}
                <TagsInputInput placeholder={form.osv_exclude.length ? "" : "@company/*"} />
              </TagsInput>
              <FieldDescription>{t("vulns.sources.excludeHint")}</FieldDescription>
              {errors.osv_exclude ? <FieldError>{errors.osv_exclude}</FieldError> : null}
            </Field>
          ) : null}
          {form.osv ? (
            <p
              className={cn([
                "flex items-start gap-1.5 text-sm",
                !osvOnly && "pl-11",
                osvCheck.ok ? "text-muted-foreground" : "text-destructive-fg",
              ])}
            >
              <Dynamic
                is={osvCheck.ok ? CircleCheck : CircleAlert}
                className="mt-px size-3.5 shrink-0"
              />
              <span className="min-w-0 break-words">
                {t("vulns.sources.lastCheck")}
                {": "}
                {osvCheck.text}
              </span>
            </p>
          ) : sources.data?.osv ? (
            <p className="text-muted-foreground pl-11 text-sm">{t("vulns.sources.osvOff")}</p>
          ) : null}
        </div>
        <div className="flex flex-col gap-3 py-4">
          <Field orientation="horizontal" className="items-start">
            <Switch id="src-kev" checked={form.kev} onCheckedChange={(v) => set("kev", v)} />
            <div className="flex flex-col gap-0.5">
              <FieldLabel htmlFor="src-kev">
                {"CISA KEV "}
                <span className="text-muted-foreground font-mono text-xs font-normal">
                  cisa.gov
                </span>
              </FieldLabel>
              <FieldDescription>{t("vulns.sources.kevHint")}</FieldDescription>
            </div>
          </Field>
          {form.kev ? (
            <p
              className={cn([
                "flex items-start gap-1.5 pl-11 text-sm",
                kevCheck.ok ? "text-muted-foreground" : "text-destructive-fg",
              ])}
            >
              <Dynamic
                is={kevCheck.ok ? CircleCheck : CircleAlert}
                className="mt-px size-3.5 shrink-0"
              />
              <span className="min-w-0 break-words">
                {t("vulns.sources.lastCheck")}
                {": "}
                {kevCheck.text}
              </span>
            </p>
          ) : null}
        </div>
        <div className="pt-4">
          <Field orientation="horizontal" className="items-start">
            <Switch id="src-epss" checked={form.epss} onCheckedChange={(v) => set("epss", v)} />
            <div className="flex flex-col gap-0.5">
              <FieldLabel htmlFor="src-epss">
                {"EPSS "}
                <span className="text-muted-foreground font-mono text-xs font-normal">
                  api.first.org
                </span>
              </FieldLabel>
              <FieldDescription>{t("vulns.sources.epssHint")}</FieldDescription>
            </div>
          </Field>
        </div>
        <FormFooter
          bare
          dirty={servicesDirty}
          busy={busy === "services"}
          onSave={() => {
            void save("services", serviceKeys);
          }}
          onCancel={() => {
            reset(serviceKeys);
          }}
        />
      </SheetSection>
      {engine ? <VulnPurge /> : null}
    </>
  );
}
