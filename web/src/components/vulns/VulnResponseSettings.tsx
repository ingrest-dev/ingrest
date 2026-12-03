import { TextLink } from "@/components/kit/text-button";
import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  getVulnAdvisor,
  getVulnResponse,
  testVulnAdvisor,
  updateVulnAdvisor,
  updateVulnResponse,
  type VulnAiVerdict,
  type VulnResponseSettings,
} from "@/api/gen";
import FormFooter from "@/components/FormFooter";
import { Button } from "@/components/ui/button";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { SheetSection } from "@/components/kit/sheet-layout";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import { Switch } from "@/components/ui/switch";
import { fieldErrors, notifyError, notifySuccess } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import { queries } from "@/queries";
import AiVerdict from "./AiVerdict";
import { useSections } from "./sections";
import SearchMultiSelect from "@/components/SearchMultiSelect";

type Props = Record<string, never>;
export default function VulnResponseSettings(_props: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const settings = useQuery({
    queryKey: ["vuln-response-settings"],
    queryFn: async () => (await getVulnResponse()).data,
  });
  const sites = useQuery(queries.sites());
  const { form, set, busy, errors, dirty, reset, save } = useSections<VulnResponseSettings>(
    settings.data,
    () => ({
      max_sites: 3,
      exempt: [],
      policies: [],
    }),
    async (body) => {
      await updateVulnResponse({
        body: {
          ...body,
          max_sites: Number(body.max_sites),
        },
      });
      await Promise.all(
        ["vuln-response-settings", "vuln-responses"].map((k) =>
          qc.invalidateQueries({
            queryKey: [k],
          }),
        ),
      );
    },
    t("common.saved"),
  );
  const limitKeys: (keyof VulnResponseSettings)[] = ["max_sites", "exempt"];
  const limitsDirty = dirty(limitKeys);
  const advisor = useQuery({
    queryKey: ["vuln-advisor"],
    queryFn: async () => (await getVulnAdvisor()).data,
  });
  const [adv, updateAdv] = useImmer({
    enabled: false,
    share_names: false,
  });
  const [advSeen, setAdvSeen] = useState(advisor.data);
  if (advSeen !== advisor.data) {
    setAdvSeen(advisor.data);
    const a = advisor.data;
    if (a)
      updateAdv((d) => {
        d.enabled = a.enabled;
        d.share_names = a.share_names;
      });
  }
  const advDirty =
    !!advisor.data &&
    (advisor.data.enabled !== adv.enabled || advisor.data.share_names !== adv.share_names);
  const [advBusy, setAdvBusy] = useState<"" | "save" | "test">("");
  const [advError, setAdvError] = useState("");
  const [verdict, setVerdict] = useState<VulnAiVerdict | null>(null);
  async function saveAdvisor() {
    setAdvBusy("save");
    setAdvError("");
    try {
      await withSudo(() =>
        updateVulnAdvisor({
          body: {
            ...adv,
          },
        }),
      );
      await qc.invalidateQueries({
        queryKey: ["vuln-advisor"],
      });
      notifySuccess(t("common.saved"));
    } catch (err) {
      const fe = fieldErrors(err);
      const msg = fe.fields.enabled ?? "";
      setAdvError(msg);
      if (!msg) notifyError(err);
    } finally {
      setAdvBusy("");
    }
  }
  async function testAdvisor() {
    setAdvBusy("test");
    setVerdict(null);
    try {
      setVerdict((await testVulnAdvisor()).data);
    } catch (err) {
      notifyError(err);
    } finally {
      setAdvBusy("");
    }
  }
  const providerName = (() => {
    const a = advisor.data;
    if (!a?.protocol) return "";
    const names: Record<string, string> = {
      decisions: t("settings.ai.protocols.decisions.label"),
      openai: t("settings.ai.protocols.openai.label"),
      anthropic: t("settings.ai.protocols.anthropic.label"),
    };
    return [a.connection || names[a.protocol] || a.protocol, a.model].filter(Boolean).join(" · ");
  })();
  return settings.isPending || advisor.isPending ? (
    <div className="p-5">
      <Skeleton className="h-64 rounded-lg" />
    </div>
  ) : (
    <>
      <SheetSection title={t("vulns.limits.title")} description={t("vulns.limits.hint")}>
        <FieldGroup className="gap-5">
          <Field data-invalid={!!errors.max_sites || undefined}>
            <FieldLabel htmlFor="vr-max">{t("vulns.limits.maxSites")}</FieldLabel>
            <Input
              id="vr-max"
              value={form.max_sites}
              onChange={(e) => set("max_sites", Number(e.target.value))}
              type="number"
              min={1}
              max={100}
              className="max-w-[220px]"
            />
            <FieldDescription>{t("vulns.limits.maxSitesHint")}</FieldDescription>
            {errors.max_sites ? <FieldError>{errors.max_sites}</FieldError> : null}
          </Field>
          <Field>
            <FieldLabel htmlFor="vl-exempt">{t("vulns.limits.exempt")}</FieldLabel>
            <SearchMultiSelect
              id="vl-exempt"
              mono
              options={(sites.data ?? []).map((s) => ({ value: s.id, label: s.name }))}
              value={form.exempt}
              onValueChange={(v) => {
                set("exempt", v);
              }}
              placeholder={t("vulns.limits.exemptNone")}
            />
            <FieldDescription>{t("vulns.limits.exemptHint")}</FieldDescription>
          </Field>
        </FieldGroup>
        <FormFooter
          bare
          dirty={limitsDirty}
          busy={busy === "limits"}
          onSave={() => {
            void save("limits", limitKeys);
          }}
          onCancel={() => {
            reset(limitKeys);
          }}
        />
      </SheetSection>
      <SheetSection title={t("vulns.ai.title")} description={t("vulns.ai.hint")}>
        <FieldGroup className="gap-4">
          {!advisor.data?.ready ? (
            <p className="text-muted-foreground text-sm">
              {t("vulns.ai.notReady")}{" "}
              <TextLink to="/settings#ai">{t("vulns.ai.configure")}</TextLink>
            </p>
          ) : null}
          <Field
            orientation="horizontal"
            data-invalid={!!advError || undefined}
            className="items-start"
          >
            <Switch
              id="ai-enabled"
              checked={adv.enabled}
              onCheckedChange={(v) =>
                updateAdv((d) => {
                  d.enabled = v;
                })
              }
              disabled={!advisor.data?.ready && !adv.enabled}
            />
            <div className="flex flex-col gap-0.5">
              <FieldLabel htmlFor="ai-enabled">{t("vulns.ai.enabled")}</FieldLabel>
              <FieldDescription>
                {t("vulns.ai.enabledHint")}{" "}
                {advisor.data?.ready ? (
                  <>
                    {t("vulns.ai.via", {
                      provider: providerName,
                    })}
                    {" · "}
                    <TextLink to="/settings#ai">{t("vulns.ai.configure")}</TextLink>
                  </>
                ) : null}
              </FieldDescription>
              {advError ? <FieldError>{advError}</FieldError> : null}
            </div>
          </Field>
          <Field orientation="horizontal" className="items-start">
            <Switch
              id="ai-names"
              checked={adv.share_names}
              onCheckedChange={(v) =>
                updateAdv((d) => {
                  d.share_names = v;
                })
              }
            />
            <div className="flex flex-col gap-0.5">
              <FieldLabel htmlFor="ai-names">{t("vulns.ai.shareNames")}</FieldLabel>
              <FieldDescription>{t("vulns.ai.shareNamesHint")}</FieldDescription>
            </div>
          </Field>
          {verdict ? <AiVerdict verdict={verdict} /> : null}
        </FieldGroup>
        <FormFooter
          bare
          dirty={advDirty}
          busy={advBusy === "save"}
          onSave={saveAdvisor}
          onCancel={() => {
            const a = advisor.data;
            if (a)
              updateAdv((d) => {
                d.enabled = a.enabled;
                d.share_names = a.share_names;
              });
          }}
        >
          {advisor.data?.ready ? (
            <Button type="button" variant="outline" disabled={!!advBusy} onClick={testAdvisor}>
              {advBusy === "test" ? <Spinner /> : null}
              {t("vulns.ai.test")}
            </Button>
          ) : null}
        </FormFooter>
      </SheetSection>
    </>
  );
}
