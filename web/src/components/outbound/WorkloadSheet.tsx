import { useTranslation } from "react-i18next";
import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Sparkles } from "lucide-react";
import {
  deleteOutboundPolicy,
  getOutboundBaseline,
  listOutboundDestinations,
  saveOutboundPolicy,
  type OutboundPolicy,
} from "@/api/gen";
import { baseName } from "@/components/runtime/runtime";
import EmptyRow from "@/components/EmptyRow";
import { canAllowlist, destLabel, policyBlock } from "@/components/outbound/outbound";
import WorkloadLabel from "@/components/outbound/WorkloadLabel";
import SegmentedControl from "@/components/SegmentedControl";
import { Alert, AlertDescription } from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import { Button } from "@/components/ui/button";
import { Field, FieldDescription, FieldLabel } from "@/components/ui/field";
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
import {
  TagsInput,
  TagsInputInput,
  TagsInputItem,
  TagsInputItemDelete,
  TagsInputItemText,
} from "@/components/kit/tags-input";
import { formatRelative } from "@/composables/datetime";
import { duration } from "@/components/settings/ua";
import { queries } from "@/queries";
import { notifyError } from "@/composables/feedback";
import { TextButton } from "@/components/kit/text-button";

type Props = {
  workload?: string;
  policy?: OutboundPolicy;
  bothOn: boolean;
  pendingStart: boolean;
} & { open: boolean; onOpenChange?: (value: boolean) => void };
export default function WorkloadSheet({
  workload,
  policy,
  bothOn,
  pendingStart,
  open,
  onOpenChange,
}: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const status = useQuery({ ...queries.outbound(), enabled: open });
  const days = Math.min(30, status.data?.connections.settings.retention_days ?? 30);
  const dests = useQuery({
    queryKey: ["outbound", "workload", workload],
    enabled: open && !!workload,
    queryFn: async () =>
      (
        await listOutboundDestinations({
          query: {
            workload: workload,
            range: "30d",
            limit: 200,
          },
        })
      ).data.items,
  });
  const [mode, setMode] = useState<"off" | "report" | "enforce">("off");
  const [domains, setDomains] = useState<string[]>([]);
  const [cidrs, setCidrs] = useState<string[]>([]);
  const [busy, setBusy] = useState(false);
  function load() {
    setMode(policy?.mode ?? "off");
    setDomains([...(policy?.domains ?? [])]);
    setCidrs([...(policy?.cidrs ?? [])]);
  }
  const policyKey = JSON.stringify([workload, policy?.updated_at]);
  const [seen, setSeen] = useState({ open: false, policyKey });
  if (seen.open !== open || seen.policyKey !== policyKey) {
    setSeen({ open, policyKey });
    if (open || seen.policyKey !== policyKey) load();
  }
  const modes = [
    {
      value: "off" as const,
      label: t("outbound.allow.modes.off"),
    },
    {
      value: "report" as const,
      label: t("outbound.allow.modes.report"),
    },
    {
      value: "enforce" as const,
      label: t("outbound.allow.modes.enforce"),
    },
  ];
  const dirty =
    mode !== (policy?.mode ?? "off") ||
    domains.join() !== (policy?.domains ?? []).join() ||
    cidrs.join() !== (policy?.cidrs ?? []).join();
  const blocked = policyBlock(mode, !!policy, bothOn, pendingStart);
  async function learn() {
    if (!workload) return;
    try {
      const res = (
        await getOutboundBaseline({
          query: {
            workload: workload,
          },
        })
      ).data;
      setDomains([...new Set([...domains, ...res.domains])]);
      setCidrs([...new Set([...cidrs, ...res.cidrs])]);
    } catch (err) {
      notifyError(err);
    }
  }
  async function save() {
    if (!workload) return;
    setBusy(true);
    try {
      if (mode === "off" && policy) {
        await deleteOutboundPolicy({
          query: {
            workload: workload,
          },
        });
      } else {
        await saveOutboundPolicy({
          query: {
            workload: workload,
          },
          body: {
            mode: mode,
            domains: domains,
            cidrs: cidrs,
          },
        });
      }
      await qc.invalidateQueries({
        queryKey: ["outbound"],
      });
      onOpenChange?.(false);
    } catch (err) {
      notifyError(err);
    } finally {
      setBusy(false);
    }
  }
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent size="md">
        <SheetHeader>
          <SheetTitle>{workload ? <WorkloadLabel workload={workload} /> : null}</SheetTitle>
          <SheetDescription>
            {t("outbound.workloadSheet.subtitle", { d: duration(days * 86400) })}
          </SheetDescription>
        </SheetHeader>
        <SheetBody>
          <SheetSection title={t("outbound.workloadSheet.destinations")}>
            {dests.data && !dests.data.length ? (
              <EmptyRow>{t("outbound.empty.destinations")}</EmptyRow>
            ) : (
              <ul className="-mx-4 flex flex-col divide-y">
                {(dests.data ?? []).map((d) => (
                  <li
                    key={d.id}
                    className="flex flex-wrap items-center gap-x-3 gap-y-1 px-4 py-2.5 text-xs"
                  >
                    <span className="min-w-0 flex-1 font-mono break-all">
                      {destLabel(d)}:{d.port}
                    </span>
                    {d.category ? (
                      <Badge variant="outline">{t(`outbound.category.${d.category}`)}</Badge>
                    ) : null}
                    <span className="text-muted-foreground shrink-0" title={d.binary}>
                      {d.binary ? `${baseName(d.binary)} · ` : ""}
                      {formatRelative(d.last_seen)}
                    </span>
                  </li>
                ))}
              </ul>
            )}
          </SheetSection>
          {workload && canAllowlist(workload) ? (
            <SheetSection title={t("outbound.allow.title")}>
              <p className="text-muted-foreground text-sm">{t("outbound.allow.subtitle")}</p>
              <SegmentedControl value={mode} onValueChange={setMode} options={modes} />
              {blocked ? (
                <Alert>
                  <AlertDescription>{t(`outbound.allow.${blocked}`)}</AlertDescription>
                </Alert>
              ) : null}
              <Field>
                <div className="flex items-center justify-between gap-2">
                  <FieldLabel>{t("outbound.allow.domains")}</FieldLabel>
                  <TextButton onClick={learn}>
                    <Sparkles />
                    {t("outbound.allow.learn")}
                  </TextButton>
                </div>
                <TagsInput value={domains} onValueChange={setDomains}>
                  {domains.map((d) => (
                    <TagsInputItem key={d} value={d}>
                      <TagsInputItemText />
                      <TagsInputItemDelete />
                    </TagsInputItem>
                  ))}
                  <TagsInputInput placeholder="*.example.com" />
                </TagsInput>
                <FieldDescription>{t("outbound.allow.sharedHint")}</FieldDescription>
              </Field>
              <Field>
                <FieldLabel>{t("outbound.allow.cidrs")}</FieldLabel>
                <TagsInput value={cidrs} onValueChange={setCidrs}>
                  {cidrs.map((c) => (
                    <TagsInputItem key={c} value={c}>
                      <TagsInputItemText />
                      <TagsInputItemDelete />
                    </TagsInputItem>
                  ))}
                  <TagsInputInput placeholder="203.0.113.0/24" />
                </TagsInput>
                <FieldDescription>{t("outbound.allow.cidrsHint")}</FieldDescription>
              </Field>
            </SheetSection>
          ) : workload ? (
            <SheetSection title={t("outbound.allow.title")}>
              <p className="text-muted-foreground text-sm">{t("outbound.allow.notFor")}</p>
            </SheetSection>
          ) : null}
        </SheetBody>
        {workload && canAllowlist(workload) ? (
          <SheetFooter>
            <Button
              variant="ghost"
              onClick={() => {
                onOpenChange?.(false);
              }}
            >
              {t("common.cancel")}
            </Button>
            <Button disabled={!dirty || busy || !!blocked} onClick={save}>
              {busy ? <Spinner /> : null}
              {t("common.save")}
            </Button>
          </SheetFooter>
        ) : null}
      </SheetContent>
    </Sheet>
  );
}
