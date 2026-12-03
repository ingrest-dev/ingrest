import { useTranslation } from "react-i18next";
import { useQuery } from "@tanstack/react-query";
import { produce } from "immer";
import { TriangleAlert } from "lucide-react";
import FormSection from "@/components/FormSection";
import { Alert, AlertAction, AlertDescription } from "@/components/kit/alert";
import { LinkButton } from "@/components/kit/link-button";
import { useSiteEditor } from "@/components/sites/editor";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { getGeoIp, type RequestHeader } from "@/api/gen";

type Kind = RequestHeader["kind"];

const kinds: { kind: Kind; name: string; db?: "country" | "asn" }[] = [
  { kind: "request_id", name: "X-Request-Id" },
  { kind: "country", name: "X-Country-Code", db: "country" },
  { kind: "asn", name: "X-ASN", db: "asn" },
  { kind: "asn_org", name: "X-ASN-Org", db: "asn" },
];

export default function RequestHeaders() {
  const { t } = useTranslation();
  const { draft, setDraft, errors } = useSiteEditor();
  const list = draft.spec.request_headers ?? [];
  const geo = useQuery({
    queryKey: ["geoip"],
    queryFn: async () => (await getGeoIp({ throwOnError: true })).data,
    retry: false,
  });
  const present = (db: "country" | "asn") =>
    geo.data?.databases.some((d) => d.name === db && d.present) ?? true;
  const missing = kinds.some(
    (k) => k.db && list.some((h) => h.kind === k.kind) && geo.isSuccess && !present(k.db),
  );
  function update(fn: (hs: RequestHeader[]) => RequestHeader[]) {
    setDraft(
      produce((d) => {
        const next = fn(d.spec.request_headers ?? []);
        d.spec.request_headers = next.length
          ? kinds.flatMap((k) => next.filter((h) => h.kind === k.kind))
          : undefined;
      }),
    );
  }
  return (
    <FormSection
      title={t("sites.request.title")}
      description={t("sites.request.hint")}
      bodyClass="gap-0 divide-y py-0"
    >
      {kinds.map((k) => {
        const i = list.findIndex((h) => h.kind === k.kind);
        const on = i >= 0;
        const error = on
          ? (errors[`spec.request_headers[${i}].name`] ?? errors[`spec.request_headers[${i}]`])
          : undefined;
        return (
          <div key={k.kind} className="flex flex-col gap-2 py-3">
            <label
              htmlFor={`rh-${k.kind}`}
              className="flex cursor-pointer items-start justify-between gap-4"
            >
              <span className="flex min-w-0 flex-col gap-0.5">
                <span className="text-sm font-medium">{t(`sites.request.kinds.${k.kind}`)}</span>
                <span className="text-muted-foreground text-xs">
                  {t(`sites.request.hints.${k.kind}`)}
                </span>
              </span>
              <Switch
                id={`rh-${k.kind}`}
                checked={on}
                onCheckedChange={(v) =>
                  update((hs) =>
                    v ? [...hs, { kind: k.kind }] : hs.filter((h) => h.kind !== k.kind),
                  )
                }
                className="mt-0.5"
              />
            </label>
            {on && (
              <Input
                aria-label={t("sites.request.name", { kind: t(`sites.request.kinds.${k.kind}`) })}
                aria-invalid={!!error || undefined}
                className="font-mono sm:max-w-xs"
                placeholder={k.name}
                value={list[i].name ?? ""}
                onChange={(e) =>
                  update((hs) =>
                    hs.map((h) =>
                      h.kind === k.kind ? { ...h, name: e.target.value || undefined } : h,
                    ),
                  )
                }
              />
            )}
            {error && <p className="text-destructive text-sm">{error}</p>}
          </div>
        );
      })}
      {missing && (
        <div className="py-3">
          <Alert variant="warning">
            <TriangleAlert />
            <AlertDescription>{t("sites.request.geoMissing")}</AlertDescription>
            <AlertAction>
              <LinkButton variant="outline" to="/settings#geoip">
                {t("settings.sections.geoip")}
              </LinkButton>
            </AlertAction>
          </Alert>
        </div>
      )}
    </FormSection>
  );
}
