import { useTranslation } from "react-i18next";
import { CircleCheck, Info, Lock } from "lucide-react";
import { cn } from "@/lib/utils";
import ChallengeNote from "@/components/certs/ChallengeNote";
import { certTitle } from "@/components/certs/cert";
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import { Switch } from "@/components/ui/switch";
import { useAppFormState } from "@/components/deploy/editor";

export default function DomainFields() {
  const { t } = useTranslation();
  const { f, updateF, isStatic, domainCerts, domainOk, err } = useAppFormState();
  return (
    <>
      <Field data-invalid={!!err("spec.run.domain") || undefined}>
        <FieldLabel htmlFor="app-domain">{t("deploy.form.domain")}</FieldLabel>
        <FieldDescription className="-mt-1 text-sm">{t("deploy.form.domainHint")}</FieldDescription>
        <Input
          className="font-mono"
          id="app-domain"
          value={f.domain}
          onChange={(e) =>
            updateF((d) => {
              d.domain = e.target.value;
            })
          }
          placeholder="app.example.com"
          spellCheck="false"
          autoComplete="off"
        />
        {err("spec.run.domain") ? (
          <FieldError>{err("spec.run.domain")}</FieldError>
        ) : (
          <span
            className={cn([
              "flex items-start gap-1.5 text-xs",
              domainOk ? "text-success" : "text-muted-foreground",
            ])}
          >
            {domainOk ? (
              <CircleCheck className="mt-0.5 size-3 shrink-0" />
            ) : (
              <Info className="mt-0.5 size-3 shrink-0" />
            )}
            {!f.domain.trim()
              ? t("deploy.form.noDomain")
              : domainOk
                ? t("deploy.form.domainOk")
                : t("deploy.form.domainBad")}
          </span>
        )}
      </Field>
      {f.domain.trim() && (
        <>
          <div className="flex items-start justify-between gap-3">
            <div className="flex flex-col gap-0.5">
              <span className="flex items-center gap-1.5 text-sm font-medium">
                <Lock className="size-3.5" />
                HTTPS
              </span>
              <span className="text-muted-foreground text-sm">{t("deploy.form.tlsHint")}</span>
              {f.tls && !f.certificate && <ChallengeNote domain={f.domain.trim()} />}
            </div>
            <Switch
              checked={f.tls}
              onCheckedChange={(v) =>
                updateF((d) => {
                  d.tls = v;
                })
              }
              className="mt-px"
            />
          </div>
          {f.tls && (
            <Field>
              <FieldLabel>{t("deploy.form.certificate")}</FieldLabel>
              <Select
                value={f.certificate || "_"}
                onValueChange={(v) => {
                  updateF((d) => {
                    d.certificate = v === "_" ? "" : String(v);
                  });
                }}
              >
                <SelectTrigger className="w-full">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="_">{t("deploy.form.certificateAuto")}</SelectItem>
                  {domainCerts.map((c) => (
                    <SelectItem key={c.id} value={c.id}>
                      {c.name}
                      {" · "}
                      {certTitle(c)}
                    </SelectItem>
                  ))}
                  {f.certificate && !domainCerts.some((c) => c.id === f.certificate) && (
                    <SelectItem value={f.certificate}>{f.certificate}</SelectItem>
                  )}
                </SelectContent>
              </Select>
              <FieldDescription>{t("deploy.form.certificateHint")}</FieldDescription>
            </Field>
          )}
        </>
      )}
      {isStatic && (
        <div className="flex items-start justify-between gap-3">
          <div className="flex flex-col gap-0.5">
            <span className="text-sm font-medium">SPA</span>
            <span className="text-muted-foreground text-sm">{t("deploy.form.spaHint")}</span>
          </div>
          <Switch
            checked={f.spa}
            onCheckedChange={(v) =>
              updateF((d) => {
                d.spa = v;
              })
            }
            className="mt-px"
          />
        </div>
      )}
    </>
  );
}
