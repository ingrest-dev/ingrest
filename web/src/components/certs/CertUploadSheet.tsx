import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import FormActions from "@/components/FormActions";
import { useState, type DragEvent } from "react";
import { Dynamic } from "@/lib/dynamic";
import { cn } from "@/lib/utils";
import { CircleCheck, FileBadge, KeyRound } from "lucide-react";
import {
  createCertificate,
  updateCertificate,
  type CertBody,
  type Certificate,
  type Deploy,
} from "@/api/gen";
import CertDeploy from "@/components/certs/CertDeploy";
import { ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody, SheetSection } from "@/components/kit/sheet-layout";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";
import { fieldErrors, notifySuccess } from "@/composables/feedback";
import { useSubmit } from "@/composables/submit";
import { withSudo } from "@/composables/sudo";

type Part = "certificate" | "private_key";
type Props = {
  certificate?: Certificate | null;
} & {
  open?: boolean;
  onOpenChange?: (value: boolean) => void;
  onSaved?: (cert: Certificate) => void;
};
export default function CertUploadSheet({
  certificate = null,
  open = false,
  onOpenChange,
  onSaved,
}: Props) {
  const { t } = useTranslation();
  const [form, updateForm] = useImmer({
    name: "",
    certificate: "",
    private_key: "",
    deploy: {} as Deploy,
  });
  const [files, updateFiles] = useImmer<Record<Part, string>>({
    certificate: "",
    private_key: "",
  });
  const { busy, errors, message, run, clear, setErrors, setMessage } = useSubmit();
  const editing = !!certificate;
  const parts = [
    {
      key: "certificate" as Part,
      label: t("certs.chainPEM"),
      file: "fullchain.pem",
      icon: FileBadge,
      placeholder: "-----BEGIN CERTIFICATE-----",
    },
    {
      key: "private_key" as Part,
      label: t("certs.keyPEM"),
      file: "privkey.pem",
      icon: KeyRound,
      placeholder: "-----BEGIN PRIVATE KEY-----",
    },
  ];
  const [wasOpen, setWasOpen] = useState(open);
  if (wasOpen !== open) {
    setWasOpen(open);
    if (open) reset();
  }
  function reset() {
    const c = certificate;
    updateForm((d) => {
      Object.assign(d, {
        name: c?.name ?? "",
        certificate: "",
        private_key: "",
        deploy: JSON.parse(JSON.stringify(c?.spec.deploy ?? {})) as Deploy,
      });
    });
    updateFiles((d) => {
      Object.assign(d, {
        certificate: "",
        private_key: "",
      });
    });
    clear();
  }
  async function load(part: Part, file?: File | null) {
    if (!file) return;
    const next = await file.text();
    updateForm((d) => {
      d[part] = next;
    });
    updateFiles((d) => {
      d[part] = file.name;
    });
  }
  function onDrop(part: Part, e: DragEvent<HTMLTextAreaElement>) {
    void load(part, e.dataTransfer?.files[0]);
  }
  function err(key: string) {
    return errors[key];
  }
  const ready = (() => {
    if (!form.name.trim()) return false;
    if (editing) return !form.certificate === !form.private_key;
    return !!form.certificate && !!form.private_key;
  })();
  async function submit() {
    const d = form.deploy;
    const deploy = d.export || d.containers?.length ? d : undefined;
    await run(
      async () => {
        const body: CertBody = {
          name: form.name.trim(),
          source: "upload",
          spec: {
            deploy,
          },
        };
        if (form.certificate) {
          body.certificate = form.certificate;
          body.private_key = form.private_key;
        }
        const { data } = certificate
          ? await withSudo(() =>
              updateCertificate({
                path: {
                  id: certificate!.id,
                },
                body,
              }),
            )
          : await withSudo(() =>
              createCertificate({
                body,
              }),
            );
        notifySuccess(t("certs.uploaded"));
        onOpenChange?.(false);
        onSaved?.(data.certificate);
      },
      (e) => {
        const fe = fieldErrors(e);
        setErrors(fe.fields);
        const known = ["name", "certificate", "private_key"];
        setMessage(
          fe.message ||
            Object.entries(fe.fields)
              .filter(([k]) => !known.includes(k) && !k.startsWith("spec.deploy"))
              .map(([, v]) => v)
              .join("\n"),
        );
        return true;
      },
    );
  }
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent>
        <SheetHeader>
          <SheetTitle>
            {editing
              ? t("certs.replaceTitle", {
                  name: certificate!.name,
                })
              : t("certs.uploadTitle")}
          </SheetTitle>
          <SheetDescription>{t("certs.uploadHint")}</SheetDescription>
        </SheetHeader>
        <SheetBody>
          <form
            id="cert-upload"
            onSubmit={(e) => {
              e.preventDefault();
              void submit();
            }}
          >
            <SheetSection>
              <FieldGroup>
                <Field data-invalid={!!err("name") || undefined}>
                  <FieldLabel htmlFor="cu-name">{t("common.name")}</FieldLabel>
                  <Input
                    className="font-mono"
                    id="cu-name"
                    value={form.name}
                    onChange={(e) =>
                      updateForm((d) => {
                        d.name = e.target.value;
                      })
                    }
                    maxLength={40}
                    disabled={editing}
                    placeholder="corp-wildcard"
                  />
                  {!editing && <FieldDescription>{t("certs.nameHint")}</FieldDescription>}
                  {err("name") && <FieldError>{err("name")}</FieldError>}
                </Field>
                {parts.map((p) => (
                  <Field key={p.key} data-invalid={!!err(p.key) || undefined}>
                    <div className="flex flex-wrap items-center justify-between gap-x-2 gap-y-1.5">
                      <FieldLabel htmlFor={`cu-${p.key}`} className="whitespace-nowrap">
                        {p.label}
                      </FieldLabel>
                      <Button
                        type="button"
                        variant="outline"
                        className="max-w-full"
                        render={<label className="cursor-pointer" />}
                        nativeButton={false}
                      >
                        <Dynamic
                          is={files[p.key] ? CircleCheck : p.icon}
                          className={cn(files[p.key] && "text-success")}
                        />
                        <span className="truncate">
                          {files[p.key] ||
                            t("certs.chooseFile", {
                              file: p.file,
                            })}
                        </span>
                        <input
                          type="file"
                          accept=".pem,.crt,.cer,.key,text/plain"
                          onChange={(e) => load(p.key, (e.target as HTMLInputElement).files?.[0])}
                          className="sr-only"
                        />
                      </Button>
                    </div>
                    <Textarea
                      id={`cu-${p.key}`}
                      value={form[p.key]}
                      onChange={(e) =>
                        updateForm((d) => {
                          d[p.key] = e.target.value;
                        })
                      }
                      rows={4}
                      spellCheck="false"
                      placeholder={p.placeholder}
                      onDragOver={(e) => {
                        e.preventDefault();
                      }}
                      onDrop={(e) => {
                        e.preventDefault();
                        onDrop(p.key, e);
                      }}
                      className="max-h-40 font-mono"
                    />
                    {err(p.key) && <FieldError>{err(p.key)}</FieldError>}
                  </Field>
                ))}
                {editing && (
                  <p className="text-muted-foreground -mt-2 text-sm">{t("certs.uploadKeep")}</p>
                )}
                <p className="text-muted-foreground -mt-2 text-sm">{t("certs.uploadNote")}</p>
              </FieldGroup>
            </SheetSection>
            <SheetSection>
              <FieldGroup>
                <CertDeploy
                  value={form.deploy}
                  onValueChange={(v) =>
                    updateForm((d) => {
                      d.deploy = v;
                    })
                  }
                  errors={errors}
                />
                {message && <ErrorAlert>{message}</ErrorAlert>}
              </FieldGroup>
            </SheetSection>
          </form>
        </SheetBody>
        <SheetFooter>
          <FormActions
            form="cert-upload"
            busy={busy}
            disabled={!ready}
            onCancel={() => onOpenChange?.(false)}
          >
            {editing ? t("common.save") : t("certs.uploadSubmit")}
          </FormActions>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
