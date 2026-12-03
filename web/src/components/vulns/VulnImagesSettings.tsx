import { useTranslation } from "react-i18next";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { getVulnImages, updateVulnImages, type VulnImageSettings } from "@/api/gen";
import FormFooter from "@/components/FormFooter";
import SegmentedControl from "@/components/SegmentedControl";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { SheetSection } from "@/components/kit/sheet-layout";
import { Skeleton } from "@/components/ui/skeleton";
import { Switch } from "@/components/ui/switch";
import { useSections } from "./sections";
import { vulnSeverities } from "./vulns";

type Mode = VulnImageSettings["gate"]["mode"];
const forms = new WeakMap<VulnImageSettings, VulnImageSettings>();
function serverForm(s: VulnImageSettings): VulnImageSettings {
  let f = forms.get(s);
  if (!f) {
    f = {
      scan_unused: s.scan_unused,
      gate: {
        ...s.gate,
      },
    };
    forms.set(s, f);
  }
  return f;
}
type Props = Record<string, never>;
export default function VulnImagesSettings(_props: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const images = useQuery({
    queryKey: ["vuln-images"],
    queryFn: async () => (await getVulnImages()).data,
  });
  const server = images.data ? serverForm(images.data) : undefined;
  const { form, set, busy, errors, dirty, reset, save } = useSections<VulnImageSettings>(
    server,
    () => ({
      scan_unused: false,
      gate: {
        mode: "off",
        min_severity: "critical",
        fix_available: false,
        kev: true,
      },
    }),
    async (body) => {
      await updateVulnImages({
        body,
      });
      await qc.invalidateQueries({
        queryKey: ["vuln-images"],
      });
    },
    t("common.saved"),
  );
  const gateDirty = dirty(["gate"]);
  const unusedDirty = dirty(["scan_unused"]);
  const modes = (["off", "warn", "block"] as Mode[]).map((m) => ({
    value: m,
    label: t(`vulns.images.mode.${m}`),
  }));
  const thresholds = vulnSeverities.map((s) => ({
    value: s,
    label: t(`vulns.sev.${s}`),
  }));
  function setGate(patch: Partial<VulnImageSettings["gate"]>) {
    set("gate", { ...form.gate, ...patch });
  }
  return images.isPending ? (
    <div className="p-5">
      <Skeleton className="h-64 rounded-lg" />
    </div>
  ) : (
    <>
      <SheetSection title={t("vulns.images.gate.title")} description={t("vulns.images.gate.hint")}>
        <FieldGroup className="gap-5">
          <Field>
            <FieldLabel>{t("vulns.images.modeLabel")}</FieldLabel>
            <SegmentedControl
              value={form.gate.mode}
              onValueChange={(v) => setGate({ mode: v })}
              options={modes}
              full
            />
            <FieldDescription>{t(`vulns.images.gate.modeHint.${form.gate.mode}`)}</FieldDescription>
          </Field>
          {form.gate.mode !== "off" ? (
            <>
              <Field data-invalid={!!errors["gate.min_severity"] || undefined}>
                <FieldLabel>{t("vulns.images.gate.threshold")}</FieldLabel>
                <SegmentedControl
                  value={form.gate.min_severity}
                  onValueChange={(v) =>
                    setGate({ min_severity: v as VulnImageSettings["gate"]["min_severity"] })
                  }
                  options={thresholds}
                  full
                />
                {errors["gate.min_severity"] ? (
                  <FieldError>{errors["gate.min_severity"]}</FieldError>
                ) : null}
              </Field>
              <Field orientation="horizontal" className="items-start">
                <Switch
                  id="gate-kev"
                  checked={form.gate.kev}
                  onCheckedChange={(v) => setGate({ kev: v })}
                />
                <div className="flex flex-col gap-0.5">
                  <FieldLabel htmlFor="gate-kev">{t("vulns.images.gate.kev")}</FieldLabel>
                  <FieldDescription>{t("vulns.images.gate.kevHint")}</FieldDescription>
                </div>
              </Field>
              <Field orientation="horizontal" className="items-start">
                <Switch
                  id="gate-fix"
                  checked={form.gate.fix_available}
                  onCheckedChange={(v) => setGate({ fix_available: v })}
                />
                <div className="flex flex-col gap-0.5">
                  <FieldLabel htmlFor="gate-fix">{t("vulns.images.gate.fix")}</FieldLabel>
                  <FieldDescription>{t("vulns.images.gate.fixHint")}</FieldDescription>
                </div>
              </Field>
            </>
          ) : null}
        </FieldGroup>
        <FormFooter
          bare
          dirty={gateDirty}
          busy={busy === "gate"}
          onSave={() => {
            void save("gate", ["gate"]);
          }}
          onCancel={() => {
            reset(["gate"]);
          }}
        />
      </SheetSection>
      <SheetSection title={t("vulns.images.unusedTitle")}>
        <Field orientation="horizontal" className="items-start">
          <Switch
            id="img-unused"
            checked={form.scan_unused}
            onCheckedChange={(v) => set("scan_unused", v)}
          />
          <div className="flex flex-col gap-0.5">
            <FieldLabel htmlFor="img-unused">{t("vulns.images.unused")}</FieldLabel>
            <FieldDescription>{t("vulns.images.unusedHint")}</FieldDescription>
          </div>
        </Field>
        <FormFooter
          bare
          dirty={unusedDirty}
          busy={busy === "unused"}
          onSave={() => {
            void save("unused", ["scan_unused"]);
          }}
          onCancel={() => {
            reset(["scan_unused"]);
          }}
        >
          {t("vulns.images.rootless")}
        </FormFooter>
      </SheetSection>
    </>
  );
}
