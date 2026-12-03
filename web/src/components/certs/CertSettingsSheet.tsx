import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import FormActions from "@/components/FormActions";
import { useState } from "react";
import { Plus, Trash2 } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import CronTaskLink from "@/components/cron/CronTaskLink";
import { getCertificateSettings, updateCertificateSettings } from "@/api/gen";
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
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import { Textarea } from "@/components/ui/textarea";
import { fieldErrors, notifySuccess } from "@/composables/feedback";
import { useSubmit } from "@/composables/submit";

type EAB = {
  ca: string;
  directory_url: string;
  kid: string;
  hmac: string;
  has_hmac: boolean;
};
type Props = { open?: boolean; onOpenChange?: (value: boolean) => void };
export default function CertSettingsSheet({ open = false, onOpenChange }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const settings = useQuery({
    queryKey: ["certificate-settings"],
    queryFn: async () => (await getCertificateSettings()).data,
    enabled: open,
  });
  const [form, updateForm] = useImmer({
    email: "",
    caRoots: "",
    dnsServers: "",
    eab: [] as EAB[],
  });
  const { busy, errors, message, run, clear, setErrors, setMessage } = useSubmit();
  const [loadedFor, setLoadedFor] = useState<[boolean, typeof settings.data] | null>(null);
  if (!loadedFor || loadedFor[0] !== open || loadedFor[1] !== settings.data) {
    setLoadedFor([open, settings.data]);
    if (open && settings.data) load(settings.data);
  }
  function load(data: NonNullable<typeof settings.data>) {
    updateForm((d) => {
      Object.assign(d, {
        email: data.email,
        caRoots: data.ca_roots,
        dnsServers: data.dns_servers.join(", "),
        eab: data.eab.map((e) => ({
          ca: e.ca,
          directory_url: e.directory_url ?? "",
          kid: e.kid,
          hmac: "",
          has_hmac: e.has_hmac,
        })),
      });
    });
    clear();
  }
  function addEAB() {
    updateForm((d) => {
      d.eab.push({
        ca: "zerossl",
        directory_url: "",
        kid: "",
        hmac: "",
        has_hmac: false,
      });
    });
  }
  async function save() {
    await run(
      async () => {
        await updateCertificateSettings({
          body: {
            email: form.email.trim(),
            ca_roots: form.caRoots,
            dns_servers: form.dnsServers.split(/[\s,]+/).filter(Boolean),
            eab: form.eab.map((e) => ({
              ca: e.ca,
              directory_url: e.ca === "custom" ? e.directory_url : undefined,
              kid: e.kid.trim(),
              hmac: e.hmac || undefined,
            })),
          },
        });
        notifySuccess(t("common.saved"));
        await qc.invalidateQueries({
          queryKey: ["certificate-settings"],
        });
        onOpenChange?.(false);
      },
      (e) => {
        const fe = fieldErrors(e);
        setErrors(fe.fields);
        setMessage(
          fe.message ||
            Object.entries(fe.fields)
              .filter(([k]) => !["email", "ca_roots", "dns_servers"].includes(k))
              .map(([k, v]) => `${k}: ${v}`)
              .join("\n"),
        );
        return true;
      },
    );
  }
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent size="md">
        <SheetHeader>
          <SheetTitle>{t("certs.settings.title")}</SheetTitle>
          <SheetDescription>
            {t("certs.settings.hint")}
            <span className="mt-1 block">
              <CronTaskLink task="certs.renew" />
            </span>
          </SheetDescription>
        </SheetHeader>
        <SheetBody>
          <form
            id="cert-settings-form"
            onSubmit={(e) => {
              e.preventDefault();
              void save();
            }}
          >
            <SheetSection>
              <FieldGroup>
                <Field data-invalid={!!errors.email || undefined}>
                  <FieldLabel htmlFor="cs-email">{t("certs.settings.email")}</FieldLabel>
                  <Input
                    id="cs-email"
                    value={form.email}
                    onChange={(e) =>
                      updateForm((d) => {
                        d.email = e.target.value;
                      })
                    }
                    type="email"
                    placeholder="admin@example.com"
                  />
                  <FieldDescription>{t("certs.settings.emailHint")}</FieldDescription>
                  {errors.email && <FieldError>{errors.email}</FieldError>}
                </Field>
              </FieldGroup>
            </SheetSection>
            <SheetSection
              title={t("certs.settings.eab")}
              description={t("certs.settings.eabHint")}
              action={
                <Button type="button" variant="outline" onClick={addEAB}>
                  <Plus />
                  {t("certs.settings.addEAB")}
                </Button>
              }
            >
              {form.eab.map((e, i) => (
                <div
                  key={i}
                  className="grid gap-3 rounded-lg border p-3 sm:grid-cols-[10rem_1fr_1fr_auto] sm:items-end"
                >
                  <Field>
                    <FieldLabel>{t("certs.ca")}</FieldLabel>
                    <Select
                      value={e.ca}
                      onValueChange={(v) =>
                        updateForm((d) => {
                          d.eab[i]!.ca = v;
                        })
                      }
                    >
                      <SelectTrigger className="w-full">
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        {(settings.data?.cas ?? []).map((ca) => (
                          <SelectItem key={ca.code} value={ca.code}>
                            {ca.name}
                          </SelectItem>
                        ))}
                        <SelectItem value="custom">{t("certs.customCA")}</SelectItem>
                      </SelectContent>
                    </Select>
                  </Field>
                  <Field>
                    <FieldLabel htmlFor={`eab-kid-${i}`}>Key ID</FieldLabel>
                    <Input
                      className="font-mono"
                      id={`eab-kid-${i}`}
                      value={e.kid}
                      onChange={(ev) =>
                        updateForm((d) => {
                          d.eab[i]!.kid = ev.target.value;
                        })
                      }
                      required
                    />
                  </Field>
                  <Field>
                    <FieldLabel htmlFor={`eab-hmac-${i}`}>HMAC</FieldLabel>
                    <Input
                      className="font-mono"
                      id={`eab-hmac-${i}`}
                      value={e.hmac}
                      onChange={(ev) =>
                        updateForm((d) => {
                          d.eab[i]!.hmac = ev.target.value;
                        })
                      }
                      type="password"
                      autoComplete="off"
                      required={!e.has_hmac}
                      placeholder={e.has_hmac ? t("certs.dns.secretKeep") : ""}
                    />
                  </Field>
                  <Button
                    type="button"
                    variant="ghost"
                    size="icon"
                    title={t("common.delete")}
                    onClick={() => {
                      updateForm((d) => {
                        d.eab.splice(i, 1);
                      });
                    }}
                  >
                    <Trash2 />
                  </Button>
                  {e.ca === "custom" && (
                    <Field className="sm:col-span-4">
                      <FieldLabel htmlFor={`eab-dir-${i}`}>{t("certs.directoryURL")}</FieldLabel>
                      <Input
                        className="font-mono"
                        id={`eab-dir-${i}`}
                        value={e.directory_url}
                        onChange={(ev) =>
                          updateForm((d) => {
                            d.eab[i]!.directory_url = ev.target.value;
                          })
                        }
                        required
                      />
                    </Field>
                  )}
                </div>
              ))}
            </SheetSection>
            <SheetSection>
              <FieldGroup>
                <Field data-invalid={!!errors.dns_servers || undefined}>
                  <FieldLabel htmlFor="cs-dns">{t("certs.settings.dnsServers")}</FieldLabel>
                  <Input
                    className="font-mono"
                    id="cs-dns"
                    value={form.dnsServers}
                    onChange={(e) =>
                      updateForm((d) => {
                        d.dnsServers = e.target.value;
                      })
                    }
                    placeholder="1.1.1.1, 8.8.8.8"
                  />
                  <FieldDescription>{t("certs.settings.dnsServersHint")}</FieldDescription>
                  {errors.dns_servers && <FieldError>{errors.dns_servers}</FieldError>}
                </Field>
                <Field data-invalid={!!errors.ca_roots || undefined}>
                  <FieldLabel htmlFor="cs-roots">{t("certs.settings.caRoots")}</FieldLabel>
                  <Textarea
                    id="cs-roots"
                    value={form.caRoots}
                    onChange={(e) =>
                      updateForm((d) => {
                        d.caRoots = e.target.value;
                      })
                    }
                    rows={4}
                    spellCheck="false"
                    placeholder="-----BEGIN CERTIFICATE-----"
                    className="max-h-48 font-mono"
                  />
                  <FieldDescription>{t("certs.settings.caRootsHint")}</FieldDescription>
                  {errors.ca_roots && <FieldError>{errors.ca_roots}</FieldError>}
                </Field>
                {message && <ErrorAlert>{message}</ErrorAlert>}
              </FieldGroup>
            </SheetSection>
          </form>
        </SheetBody>
        <SheetFooter>
          <FormActions form="cert-settings-form" busy={busy} onCancel={() => onOpenChange?.(false)}>
            {t("common.save")}
          </FormActions>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
