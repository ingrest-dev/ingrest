import { useTranslation } from "react-i18next";
import { GitPullRequest } from "lucide-react";
import { certTitle } from "@/components/certs/cert";
import { Checkbox } from "@/components/ui/checkbox";
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import { Switch } from "@/components/ui/switch";
import {
  TagsInput,
  TagsInputInput,
  TagsInputItem,
  TagsInputItemDelete,
  TagsInputItemText,
} from "@/components/kit/tags-input";
import { useAppFormState } from "@/components/deploy/editor";

export default function PreviewFields() {
  const { t } = useTranslation();
  const { f, updateF, previewCerts, previewExample, err, fieldError } = useAppFormState();
  return (
    <>
      <div className="flex items-start justify-between gap-3">
        <div className="flex flex-col gap-0.5">
          <span className="flex items-center gap-1.5 text-sm font-medium">
            <GitPullRequest className="size-3.5" />
            {t("deploy.preview.title")}
          </span>
          <span className="text-muted-foreground text-sm">{t("deploy.preview.hint")}</span>
        </div>
        <Switch
          checked={f.previews}
          onCheckedChange={(v) =>
            updateF((d) => {
              d.previews = v;
            })
          }
          className="mt-px"
        />
      </div>
      {f.previews && (
        <>
          <Field data-invalid={!!err("spec.preview.domain") || undefined}>
            <FieldLabel htmlFor="app-preview-domain">{t("deploy.preview.domain")}</FieldLabel>
            <Input
              className="font-mono"
              id="app-preview-domain"
              value={f.previewDomain}
              onChange={(e) =>
                updateF((d) => {
                  d.previewDomain = e.target.value;
                })
              }
              placeholder="preview.example.com"
              spellCheck="false"
              autoComplete="off"
            />
            {err("spec.preview.domain") ? (
              <FieldError>{err("spec.preview.domain")}</FieldError>
            ) : (
              <FieldDescription className="font-mono text-xs">{previewExample}</FieldDescription>
            )}
          </Field>
          <Field>
            <FieldLabel>{t("deploy.preview.certificate")}</FieldLabel>
            <Select
              value={f.previewCertificate || "_"}
              onValueChange={(v) => {
                updateF((d) => {
                  d.previewCertificate = v === "_" ? "" : String(v);
                });
              }}
            >
              <SelectTrigger className="w-full">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="_">{t("deploy.preview.noCertificate")}</SelectItem>
                {previewCerts.map((c) => (
                  <SelectItem key={c.id} value={c.id}>
                    {c.name}
                    {" · "}
                    {certTitle(c)}
                  </SelectItem>
                ))}
                {f.previewCertificate &&
                  !previewCerts.some((c) => c.id === f.previewCertificate) && (
                    <SelectItem value={f.previewCertificate}>{f.previewCertificate}</SelectItem>
                  )}
              </SelectContent>
            </Select>
            <FieldDescription>
              {t("deploy.preview.certificateHint", {
                domain: `*.${f.previewDomain.trim() || "preview.example.com"}`,
              })}
            </FieldDescription>
          </Field>
          <div className="grid gap-3 sm:grid-cols-2">
            <Field>
              <div className="flex items-end justify-between gap-3">
                <FieldLabel htmlFor="app-preview-days">{t("deploy.preview.days")}</FieldLabel>
                <span className="text-xs font-semibold tabular-nums">
                  {t("deploy.preview.daysValue", { count: f.previewDays })}
                </span>
              </div>
              <input
                id="app-preview-days"
                value={f.previewDays}
                onChange={(e) =>
                  updateF((d) => {
                    d.previewDays = Number(e.target.value);
                  })
                }
                type="range"
                min={1}
                max={90}
                className="accent-primary w-full"
              />
            </Field>
            <Field>
              <div className="flex items-end justify-between gap-3">
                <FieldLabel htmlFor="app-preview-limit">{t("deploy.preview.limit")}</FieldLabel>
                <span className="text-xs font-semibold tabular-nums">{f.previewLimit}</span>
              </div>
              <input
                id="app-preview-limit"
                value={f.previewLimit}
                onChange={(e) =>
                  updateF((d) => {
                    d.previewLimit = Number(e.target.value);
                  })
                }
                type="range"
                min={1}
                max={20}
                className="accent-primary w-full"
              />
            </Field>
          </div>
          <label className="flex items-start gap-2.5 text-xs">
            <Checkbox
              checked={f.previewForks}
              onCheckedChange={(v) =>
                updateF((d) => {
                  d.previewForks = v === true;
                })
              }
              className="mt-0.5"
            />
            <span className="flex flex-col gap-0.5">
              <span className="font-medium">{t("deploy.preview.forks")}</span>
              <span className="text-muted-foreground text-sm">{t("deploy.preview.forksHint")}</span>
            </span>
          </label>
          <Field data-invalid={!!fieldError("spec.preview.branches") || undefined}>
            <FieldLabel htmlFor="app-preview-branches">{t("deploy.preview.branches")}</FieldLabel>
            <TagsInput
              value={f.previewBranches}
              onValueChange={(v) =>
                updateF((d) => {
                  d.previewBranches = v;
                })
              }
              addOnBlur={true}
              addOnPaste={true}
              delimiter={/[\s,]+/}
              className="font-mono text-xs"
            >
              {f.previewBranches.map((v) => (
                <TagsInputItem key={v} value={v}>
                  <TagsInputItemText />
                  <TagsInputItemDelete />
                </TagsInputItem>
              ))}
              <TagsInputInput id="app-preview-branches" placeholder="main" spellCheck="false" />
            </TagsInput>
            {fieldError("spec.preview.branches") ? (
              <FieldError>{fieldError("spec.preview.branches")}</FieldError>
            ) : (
              <FieldDescription>{t("deploy.preview.branchesHint")}</FieldDescription>
            )}
          </Field>
          <Field data-invalid={!!fieldError("spec.preview.allow") || undefined}>
            <FieldLabel htmlFor="app-preview-allow">{t("deploy.preview.allow")}</FieldLabel>
            <TagsInput
              value={f.previewAllow}
              onValueChange={(v) =>
                updateF((d) => {
                  d.previewAllow = v;
                })
              }
              addOnBlur={true}
              addOnPaste={true}
              delimiter={/[\s,]+/}
              className="font-mono text-xs"
            >
              {f.previewAllow.map((v) => (
                <TagsInputItem key={v} value={v}>
                  <TagsInputItemText />
                  <TagsInputItemDelete />
                </TagsInputItem>
              ))}
              <TagsInputInput
                id="app-preview-allow"
                placeholder="203.0.113.0/24"
                spellCheck="false"
              />
            </TagsInput>
            {fieldError("spec.preview.allow") ? (
              <FieldError>{fieldError("spec.preview.allow")}</FieldError>
            ) : (
              <FieldDescription>{t("deploy.preview.allowHint")}</FieldDescription>
            )}
          </Field>
          <Field data-invalid={!!err("preview_password") || undefined}>
            <Label className="flex items-center gap-2 text-sm font-normal">
              <Switch
                checked={f.previewPassword}
                onCheckedChange={(v) =>
                  updateF((d) => {
                    d.previewPassword = v;
                  })
                }
              />
              {t("deploy.preview.password")}
            </Label>
            {f.previewPassword && (
              <Input
                id="app-preview-password"
                aria-label={t("deploy.preview.passwordValue")}
                className="font-mono"
                type="password"
                autoComplete="new-password"
                value={f.previewSecret}
                onChange={(e) =>
                  updateF((d) => {
                    d.previewSecret = e.target.value;
                  })
                }
                placeholder={
                  f.previewPasswordSet
                    ? t("deploy.env.keepStored")
                    : t("deploy.preview.passwordValue")
                }
              />
            )}
            {err("preview_password") ? (
              <FieldError>{err("preview_password")}</FieldError>
            ) : (
              <FieldDescription>{t("deploy.preview.passwordHint")}</FieldDescription>
            )}
          </Field>
          <label className="flex items-start gap-2.5 text-xs">
            <Checkbox
              checked={f.previewDatabase}
              onCheckedChange={(v) =>
                updateF((d) => {
                  d.previewDatabase = v === true;
                })
              }
              className="mt-0.5"
            />
            <span className="flex flex-col gap-0.5">
              <span className="font-medium">{t("deploy.preview.database")}</span>
              <span className="text-muted-foreground text-sm">
                {t("deploy.preview.databaseHint")}
              </span>
            </span>
          </label>
          <span className="text-muted-foreground text-sm">{t("deploy.preview.webhookHint")}</span>
        </>
      )}
    </>
  );
}
