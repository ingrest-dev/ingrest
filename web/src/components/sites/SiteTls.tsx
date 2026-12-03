import { LinkButton } from "@/components/kit/link-button";
import { useTranslation } from "react-i18next";
import { produce, type Draft } from "immer";
import type { Spec } from "@/api/gen";
import SearchSelect from "@/components/SearchSelect";
import { ExternalLink } from "lucide-react";
import FormSection from "@/components/FormSection";
import SegmentedControl from "@/components/SegmentedControl";
import StatusDot from "@/components/StatusDot";
import { useSiteEditor } from "@/components/sites/editor";
import { tlsState } from "@/components/sites/site";
import { ErrorAlert } from "@/components/kit/alert";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
} from "@/components/ui/field";
import { Switch } from "@/components/ui/switch";
import { formatDate } from "@/composables/datetime";
import { certCovers } from "@/components/certs/cert";
import { Http3Hint, useQuicAllowed } from "@/components/sites/quic";

type Props = Record<string, never>;
export default function SiteTls(_props: Props) {
  const NONE = "none";
  const { t } = useTranslation();
  const { site, draft, setDraft, errors, certs } = useSiteEditor();
  const spec = draft.spec;
  const quic = useQuicAllowed();
  function edit(fn: (s: Draft<Spec>) => void) {
    setDraft(
      produce((d) => {
        fn(d.spec);
      }),
    );
  }
  const certMap = new Map(certs.map((c) => [c.id, c]));
  const cert = spec.tls ? certMap.get(spec.tls.certificate) : undefined;
  const state = tlsState(
    {
      type: site.type,
      spec: spec,
    },
    certMap,
  );
  const certId = spec.tls?.certificate ?? NONE;
  const setCertId = (id: string) =>
    edit((sp) => {
      if (id === NONE) sp.tls = undefined;
      else
        sp.tls = {
          ...sp.tls,
          certificate: id,
        };
    });
  const covers = (() => {
    const c = cert;
    return (spec.domains ?? []).filter((d) => !c || !certCovers(c, d));
  })();
  function err(path: string) {
    return errors[path];
  }
  return (
    <FormSection
      description={t("sites.edit.tlsHint")}
      title="SSL / TLS"
      action={
        <LinkButton variant="outline" to="/certificates">
          <ExternalLink />
          {t("nav.certificates")}
        </LinkButton>
      }
    >
      <FieldGroup className="gap-5">
        <Field data-invalid={!!err("spec.tls.certificate") || undefined}>
          <FieldLabel>{t("sites.tls.certificate")}</FieldLabel>
          <SearchSelect
            value={certId}
            onValueChange={setCertId}
            options={[
              {
                value: NONE,
                label: t("sites.tls.none"),
              },
              ...certs.map((c) => ({
                value: c.id,
                label: c.name,
                hint: t(`certs.statuses.${c.status}`),
              })),
            ]}
          />
          {err("spec.tls.certificate") && <FieldError>{err("spec.tls.certificate")}</FieldError>}
        </Field>
        {cert && (
          <div className="flex flex-col gap-2 rounded-lg border p-3 text-sm">
            <div className="flex items-baseline gap-2">
              <StatusDot tone={state?.tone ?? "off"} />
              <span className="font-medium">{cert.name}</span>
              <span className="text-muted-foreground ml-auto shrink-0 text-xs whitespace-nowrap">
                {state?.label}
              </span>
            </div>
            <dl className="text-muted-foreground grid grid-cols-[auto_1fr] gap-x-4 gap-y-1 text-xs">
              <dt>{t("sites.tls.names")}</dt>
              <dd className="text-foreground font-mono break-all">
                {(cert.subjects.length ? cert.subjects : (cert.spec.domains ?? [])).join(", ")}
              </dd>
              {cert.issuer && (
                <>
                  <dt>{t("sites.tls.issuer")}</dt>
                  <dd className="text-foreground">{cert.issuer}</dd>
                </>
              )}
              {cert.not_after && (
                <>
                  <dt>{t("sites.tls.expires")}</dt>
                  <dd className="text-foreground">{formatDate(cert.not_after)}</dd>
                </>
              )}
              {cert.spec.manual_renew ? (
                <>
                  <dt>{t("sites.tls.renews")}</dt>
                  <dd className="text-foreground">{t("certs.renewManual")}</dd>
                </>
              ) : (
                cert.renew_at && (
                  <>
                    <dt>{t("sites.tls.renews")}</dt>
                    <dd className="text-foreground">{formatDate(cert.renew_at)}</dd>
                  </>
                )
              )}
            </dl>
            {covers.length > 0 && (
              <p className="text-warning-fg text-sm">
                {t("sites.tls.notCovered", {
                  names: covers.join(", "),
                })}
              </p>
            )}
            {cert.status === "pending" && (
              <p className="text-muted-foreground text-sm">{t("sites.tls.hint")}</p>
            )}
            {cert.last_error && <ErrorAlert>{cert.last_error}</ErrorAlert>}
          </div>
        )}
        {spec.tls && (
          <>
            <Field>
              <FieldLabel>{t("sites.tls.profile")}</FieldLabel>
              <SegmentedControl
                value={spec.tls.profile ?? "intermediate"}
                options={[
                  {
                    value: "intermediate",
                    label: t("sites.tls.intermediate"),
                  },
                  {
                    value: "modern",
                    label: t("sites.tls.modern"),
                  },
                ]}
                onValueChange={(v) =>
                  edit((sp) => {
                    sp.tls!.profile = v;
                  })
                }
              />
            </Field>
            <Field orientation="horizontal">
              <FieldContent>
                <FieldLabel htmlFor="t-keep">{t("sites.tls.keepHttp")}</FieldLabel>
                <FieldDescription>{t("sites.tls.keepHttpHint")}</FieldDescription>
              </FieldContent>
              <Switch
                id="t-keep"
                checked={spec.tls.keep_http}
                onCheckedChange={(v) =>
                  edit((sp) => {
                    sp.tls!.keep_http = v;
                  })
                }
              />
            </Field>
            <Field orientation="horizontal" data-invalid={!!errors["spec.tls.http3"] || undefined}>
              <FieldContent>
                <FieldLabel htmlFor="t-h3">HTTP/3 (QUIC)</FieldLabel>
                <FieldDescription>
                  <Http3Hint allowed={quic} />
                </FieldDescription>
                {errors["spec.tls.http3"] && <FieldError>{errors["spec.tls.http3"]}</FieldError>}
              </FieldContent>
              <Switch
                id="t-h3"
                checked={spec.tls.http3}
                onCheckedChange={(v) =>
                  edit((sp) => {
                    sp.tls!.http3 = v;
                  })
                }
                disabled={
                  !spec.tls.http3 && (!!(spec.private || spec.listen?.length) || quic === false)
                }
              />
            </Field>
            <Field orientation="horizontal">
              <FieldContent>
                <FieldLabel htmlFor="t-hsts">HSTS</FieldLabel>
                <FieldDescription>{t("sites.tls.hstsHint")}</FieldDescription>
              </FieldContent>
              <Switch
                id="t-hsts"
                checked={spec.tls.hsts}
                onCheckedChange={(v) =>
                  edit((sp) => {
                    sp.tls!.hsts = v;
                  })
                }
              />
            </Field>
          </>
        )}
      </FieldGroup>
    </FormSection>
  );
}
