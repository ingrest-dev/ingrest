import { useTranslation } from "react-i18next";
import FormSection from "@/components/FormSection";
import { produce } from "immer";
import { useSiteEditor } from "@/components/sites/editor";
import { Switch } from "@/components/ui/switch";

type Preset = "nosniff" | "frame" | "referrer" | "permissions" | "csp";
export default function SecurityHeaders() {
  const { t } = useTranslation();
  const { draft, setDraft, errors } = useSiteEditor();
  const spec = draft.spec;
  const presets: {
    key: Preset;
    name: string;
    value: string;
  }[] = [
    {
      key: "nosniff",
      name: "X-Content-Type-Options",
      value: "nosniff",
    },
    {
      key: "frame",
      name: "X-Frame-Options",
      value: "SAMEORIGIN",
    },
    {
      key: "referrer",
      name: "Referrer-Policy",
      value: "strict-origin-when-cross-origin",
    },
    {
      key: "permissions",
      name: "Permissions-Policy",
      value: "camera=(), microphone=(), geolocation=()",
    },
    {
      key: "csp",
      name: "Content-Security-Policy",
      value: "default-src 'self'",
    },
  ];
  function hasPreset(k: Preset) {
    return !!spec.security_headers?.includes(k);
  }
  function setPreset(k: Preset, on: boolean) {
    const next = new Set(spec.security_headers ?? []);
    if (on) next.add(k);
    else next.delete(k);
    setDraft(
      produce((d) => {
        d.spec.security_headers = next.size
          ? presets.map((p) => p.key).filter((x) => next.has(x))
          : undefined;
      }),
    );
  }
  function presetError(k: Preset) {
    const i = spec.security_headers?.indexOf(k) ?? -1;
    return i >= 0 ? errors[`spec.security_headers[${i}]`] : undefined;
  }
  return (
    <FormSection
      title={t("sites.security.title")}
      description={t("sites.security.hint")}
      bodyClass="gap-0 divide-y py-0"
    >
      {presets.map((p) => (
        <div key={p.key} className="flex flex-col gap-1 py-3">
          <label
            htmlFor={`sh-${p.key}`}
            className="flex cursor-pointer items-start justify-between gap-4"
          >
            <span className="flex min-w-0 flex-col gap-0.5">
              <span className="font-mono text-sm">{p.name}</span>
              <span className="text-muted-foreground truncate text-xs">
                {p.value}
                {p.key === "csp" && (
                  <>
                    {" · "}
                    {t("sites.security.cspHint")}
                  </>
                )}
              </span>
            </span>
            <Switch
              id={`sh-${p.key}`}
              checked={hasPreset(p.key)}
              onCheckedChange={(v) => setPreset(p.key, v)}
              className="mt-0.5"
            />
          </label>
          {presetError(p.key) && <p className="text-destructive text-sm">{presetError(p.key)}</p>}
        </div>
      ))}
    </FormSection>
  );
}
