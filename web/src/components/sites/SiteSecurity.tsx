import { LinkButton } from "@/components/kit/link-button";
import { useTranslation } from "react-i18next";
import { useState } from "react";
import { ExternalLink, Info, Plus, TriangleAlert } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { setShieldSiteMode, type ShieldRuleItem, type ShieldSiteItem } from "@/api/gen";
import EmptyRow from "@/components/EmptyRow";
import FormSection from "@/components/FormSection";
import ListCard from "@/components/ListCard";
import SegmentedControl from "@/components/SegmentedControl";
import ShieldRuleRow from "@/components/shield/ShieldRuleRow";
import ShieldRuleSheet from "@/components/shield/ShieldRuleSheet";
import ShieldWafSheet from "@/components/shield/ShieldWafSheet";
import { OVERVIEW_HOURS, siteModeOptions } from "@/components/shield/shield";
import { useRuleSheet } from "@/components/shield/useRuleSheet";
import SecurityHeaders from "@/components/sites/SecurityHeaders";
import SiteHiddenFiles from "@/components/sites/SiteHiddenFiles";
import { useSiteEditor } from "@/components/sites/editor";
import { Alert, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { Field, FieldContent, FieldDescription, FieldLabel } from "@/components/ui/field";
import { Skeleton } from "@/components/ui/skeleton";
import { Table, TableBody } from "@/components/kit/table";
import { describeError, notifyError, notifyWarning } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import { queries } from "@/queries";

export default function SiteSecurity() {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const { site } = useSiteEditor();
  const state = useQuery(queries.shield());
  const overview = useQuery(queries.shieldOverview(OVERVIEW_HOURS));
  const item = state.data?.sites.find((s) => s.id === site.id);
  const waf = state.data?.waf;
  const profile = waf?.sites[site.id];
  const rules = (state.data?.rules ?? []).filter(
    (r) => !r.sites?.length || r.sites.includes(site.id),
  );
  const modeOptions = siteModeOptions();
  const [modeBusy, setModeBusy] = useState(false);
  const [wafOpen, setWafOpen] = useState(false);
  const {
    open: ruleOpen,
    setOpen: setRuleOpen,
    editing,
    show: openRule,
  } = useRuleSheet(state.data?.rules);
  const preset = editing
    ? null
    : {
        sites: [site.id],
      };
  const ruleHits =
    editing && overview.data
      ? (overview.data.rule_hits.find((h) => h.rule_id === editing?.id)?.hits ?? 0)
      : undefined;
  async function setMode(mode: ShieldSiteItem["mode"]) {
    setModeBusy(true);
    try {
      const { data } = await withSudo(() =>
        setShieldSiteMode({
          path: {
            id: site.id,
          },
          body: {
            mode,
          },
        }),
      );
      if (data?.conflicts.length) notifyWarning(t("sites.shield.conflict"));
      await qc.invalidateQueries({
        queryKey: ["shield"],
      });
    } catch (err) {
      notifyError(err);
    } finally {
      setModeBusy(false);
    }
  }
  function scope(r: ShieldRuleItem) {
    const n = r.sites?.length ?? 0;
    if (!n) return t("sites.shield.allSites");
    if (n === 1) return t("sites.shield.thisSite");
    return t("sites.shield.someSites", { count: n });
  }
  return (
    <>
      {state.isPending ? (
        <>
          <Skeleton className="h-68" />
          <Skeleton className="h-52" />
        </>
      ) : state.isError && !state.data ? (
        <ErrorAlert>{describeError(state.error)}</ErrorAlert>
      ) : (
        item && (
          <>
            {site.spec.custom && (
              <Alert variant="warning">
                <TriangleAlert />
                <AlertDescription>{t("sites.shield.detached")}</AlertDescription>
              </Alert>
            )}
            {item.conflict && (
              <Alert variant="warning">
                <TriangleAlert />
                <AlertDescription>{t("sites.shield.conflict")}</AlertDescription>
              </Alert>
            )}
            <FormSection
              title={t("sites.shield.title")}
              description={t("sites.shield.hint")}
              action={
                <LinkButton variant="outline" to="/shield">
                  <ExternalLink />
                  {t("sites.shield.open")}
                </LinkButton>
              }
            >
              <Field orientation="responsive">
                <FieldContent>
                  <FieldLabel>{t("sites.shield.mode")}</FieldLabel>
                  <FieldDescription>{t(`sites.shield.modeHints.${item.mode}`)}</FieldDescription>
                </FieldContent>
                <SegmentedControl
                  value={item.mode}
                  options={modeOptions}
                  disabled={modeBusy || (!!item.inactive && item.mode === "off")}
                  onValueChange={(m) => void setMode(m)}
                />
              </Field>
              {waf?.available && (
                <Field orientation="responsive">
                  <FieldContent>
                    <FieldLabel>WAF</FieldLabel>
                    <FieldDescription>
                      {waf.inactive
                        ? t(`shield.waf.inactive.${waf.inactive}`)
                        : t("sites.shield.wafHint")}
                    </FieldDescription>
                  </FieldContent>
                  <div className="flex items-center gap-3">
                    <span className="text-muted-foreground text-xs">
                      {profile
                        ? `${t(`shield.waf.modes.${profile.mode}`)} · PL${profile.paranoia}`
                        : t("shield.modes.off")}
                    </span>
                    <Button
                      variant="outline"
                      onClick={() => {
                        setWafOpen(true);
                      }}
                    >
                      {t("sites.shield.configure")}
                    </Button>
                  </div>
                </Field>
              )}
            </FormSection>
            <ListCard
              title={t("sites.shield.rules")}
              description={t("sites.shield.rulesHint")}
              action={
                <Button
                  variant="outline"
                  onClick={() => {
                    openRule(null);
                  }}
                >
                  <Plus />
                  {t("sites.shield.addRule")}
                </Button>
              }
            >
              {item.mode === "off" && rules.length > 0 && (
                <p className="text-muted-foreground flex gap-2 border-b px-4 py-2.5 text-xs/5">
                  <span className="flex h-5 shrink-0 items-center">
                    <Info className="size-3.5" />
                  </span>
                  {t("sites.shield.rulesOff")}
                </p>
              )}
              {!rules.length ? (
                <EmptyRow>{t("sites.shield.noRules")}</EmptyRow>
              ) : (
                <Table>
                  <TableBody>
                    {rules.map((r) => (
                      <ShieldRuleRow
                        key={r.id}
                        rule={r}
                        scope={scope(r)}
                        onOpen={() => {
                          openRule(r);
                        }}
                      />
                    ))}
                  </TableBody>
                </Table>
              )}
            </ListCard>
            <ShieldRuleSheet
              open={ruleOpen}
              onOpenChange={setRuleOpen}
              rule={editing}
              preset={preset}
              sites={state.data?.sites ?? []}
              hits={ruleHits}
              geoip={
                state.data?.geoip ?? {
                  country: false,
                  asn: false,
                }
              }
              fingerprints={!!state.data?.fingerprints}
            />
            <ShieldWafSheet
              open={wafOpen}
              onOpenChange={setWafOpen}
              waf={waf}
              sites={state.data?.sites ?? []}
              site={site.id}
              prefill={null}
            />
          </>
        )
      )}
      <SiteHiddenFiles />
      <SecurityHeaders />
    </>
  );
}
