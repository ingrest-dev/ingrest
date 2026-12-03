import { useTranslation } from "react-i18next";
import { useQuery } from "@tanstack/react-query";
import FormSection from "@/components/FormSection";
import SiteBrowserCache from "@/components/sites/SiteBrowserCache";
import SiteCache from "@/components/sites/SiteCache";
import { produce } from "immer";
import { useSiteEditor } from "@/components/sites/editor";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
} from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group";
import { queries } from "@/queries";
import CompressionFields, { compact } from "@/components/webserver/CompressionFields";

type Algo = "gzip" | "brotli" | "zstd";
export default function SitePerformance() {
  const { t } = useTranslation();
  const { draft, setDraft, errors } = useSiteEditor();
  const spec = draft.spec;
  const webServer = useQuery({
    ...queries.webServer(),
    staleTime: 60_000,
  });
  const modules = webServer.data?.settings.modules ?? [];
  const tuning = useQuery({ ...queries.webServerTuning(), staleTime: 60_000 });
  const algoError = Object.entries(errors).find(([k]) =>
    k.startsWith("spec.compression_algorithms"),
  )?.[1];
  const cacheable = draft.type === "proxy" || !!spec.locations?.some((l) => l.action === "proxy");
  const algos =
    spec.compression_algorithms ??
    (["gzip", "brotli", "zstd"] as Algo[]).filter((a) => a === "gzip" || modules.includes(a));
  const setAlgos = (raw: string[]) => {
    const v = raw as Algo[];
    if (!v.length) return;
    const all = (["gzip", "brotli", "zstd"] as Algo[]).filter(
      (a) => a === "gzip" || modules.includes(a),
    );
    setDraft(
      produce((d) => {
        d.spec.compression_algorithms =
          v.length === all.length && all.every((a) => v.includes(a)) ? undefined : v;
      }),
    );
  };
  return (
    <>
      <FormSection title={t("sites.perf.title")} description={t("sites.perf.hint")}>
        <FieldGroup className="gap-5">
          <Field orientation="horizontal">
            <FieldContent>
              <FieldLabel htmlFor="p-comp">{t("sites.compression")}</FieldLabel>
              <FieldDescription>{t("sites.compressionHint")}</FieldDescription>
            </FieldContent>
            <Switch
              id="p-comp"
              checked={spec.compression}
              onCheckedChange={(v) =>
                setDraft(
                  produce((d) => {
                    d.spec.compression = v;
                  }),
                )
              }
            />
          </Field>
          {spec.compression && (
            <Field>
              <FieldLabel>{t("sites.security.algorithms")}</FieldLabel>
              <ToggleGroup
                value={algos}
                onValueChange={(v) => setAlgos(v as Algo[])}
                multiple
                variant="outline"
                className="self-start"
              >
                {(["gzip", "brotli", "zstd"] as const).map((a) => (
                  <ToggleGroupItem
                    key={a}
                    value={a}
                    disabled={a !== "gzip" && !modules.includes(a)}
                    title={
                      a !== "gzip" && !modules.includes(a)
                        ? t("sites.security.moduleOff")
                        : undefined
                    }
                    className="px-3 font-mono text-xs"
                  >
                    {a}
                  </ToggleGroupItem>
                ))}
              </ToggleGroup>
              {algoError && <FieldError>{algoError}</FieldError>}
            </Field>
          )}
          {spec.compression && (
            <Field>
              <FieldLabel>{t("sites.compressionTuning")}</FieldLabel>
              <FieldDescription>{t("sites.compressionTuningHint")}</FieldDescription>
              <CompressionFields
                id="p-compress"
                value={spec.compression_settings ?? {}}
                onValueChange={(v) =>
                  setDraft(
                    produce((d) => {
                      d.spec.compression_settings = compact(v);
                    }),
                  )
                }
                base={tuning.data?.compression}
                algos={algos}
                errors={errors}
                prefix="spec.compression_settings"
              />
              {errors["spec.compression_settings"] && (
                <FieldError>{errors["spec.compression_settings"]}</FieldError>
              )}
            </Field>
          )}
          <Field data-invalid={!!errors["spec.max_body_size"] || undefined} className="sm:max-w-48">
            <FieldLabel htmlFor="p-body">{t("sites.maxBody")}</FieldLabel>
            <Input
              className="font-mono"
              id="p-body"
              value={spec.max_body_size ?? ""}
              onChange={(e) =>
                setDraft(
                  produce((d) => {
                    d.spec.max_body_size = e.target.value;
                  }),
                )
              }
              placeholder="1m"
            />
            <FieldDescription>{t("sites.maxBodyHint")}</FieldDescription>
            {errors["spec.max_body_size"] && (
              <FieldError>{errors["spec.max_body_size"]}</FieldError>
            )}
          </Field>
        </FieldGroup>
      </FormSection>
      {(draft.type === "static" || draft.type === "proxy") && <SiteBrowserCache />}
      {cacheable && <SiteCache />}
    </>
  );
}
