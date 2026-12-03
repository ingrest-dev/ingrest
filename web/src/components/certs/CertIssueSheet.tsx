import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import FormActions from "@/components/FormActions";
import { useState } from "react";
import { Plus, TriangleAlert } from "lucide-react";
import { useQuery } from "@tanstack/react-query";
import {
  createCertificate,
  getCertificateSettings,
  updateCertificate,
  type CertBody,
  type Certificate,
  type CertSpec,
  type Deploy,
} from "@/api/gen";
import SegmentedControl from "@/components/SegmentedControl";
import CertDeploy from "@/components/certs/CertDeploy";
import {
  hasWildcard,
  keyLabels,
  keyTypes,
  zoneCredential,
  type KeyType,
} from "@/components/certs/cert";
import { slugify } from "@/components/sites/site";
import { Alert, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { CredentialView } from "./CredentialSheet";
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
import {
  TagsInput,
  TagsInputInput,
  TagsInputItem,
  TagsInputItemDelete,
  TagsInputItemText,
} from "@/components/kit/tags-input";
import { fieldErrors, notifySuccess } from "@/composables/feedback";
import { useSubmit } from "@/composables/submit";
import { queries } from "@/queries";
import { withSudo } from "@/composables/sudo";

type Kind = "acme" | "selfsigned";
type Challenge = "http" | "dns";
interface Form {
  kind: Kind;
  name: string;
  nameTouched: boolean;
  domains: string[];
  ca: string;
  directoryURL: string;
  keyType: KeyType;
  challenge: Challenge;
  challengeTouched: boolean;
  credential: string;
  autoRenew: boolean;
  deploy: Deploy;
}
type Props = {
  certificate?: Certificate | null;
  domains?: string[];
} & {
  open?: boolean;
  onOpenChange?: (value: boolean) => void;
  onSaved?: (cert: Certificate, jobId?: string) => void;
};
export default function CertIssueSheet({
  certificate = null,
  domains = [],
  open = false,
  onOpenChange,
  onSaved,
}: Props) {
  const { t } = useTranslation();
  const settings = useQuery({
    queryKey: ["certificate-settings"],
    queryFn: async () => (await getCertificateSettings()).data,
    enabled: open,
  });
  const credentials = useQuery({
    ...queries.dnsCredentials(),
    enabled: open,
  });
  const blank = (): Form => ({
    kind: "acme",
    name: "",
    nameTouched: false,
    challengeTouched: false,
    domains: [],
    ca: "letsencrypt",
    directoryURL: "",
    keyType: "ec256",
    challenge: "http",
    credential: "",
    autoRenew: true,
    deploy: {},
  });
  const [form, updateForm] = useImmer(blank());
  const { busy, errors, message, run, clear, setErrors, setMessage } = useSubmit();
  const editing = !!certificate;
  const isACME = form.kind === "acme";
  const wildcard = hasWildcard(form.domains);
  const cas = settings.data?.cas ?? [];
  const ca = cas.find((c) => c.code === form.ca);
  const missingEAB = !!ca?.needs_eab && !settings.data?.eab.some((e) => e.ca === form.ca);
  const kindOptions = [
    {
      value: "acme" as Kind,
      label: "ACME",
    },
    {
      value: "selfsigned" as Kind,
      label: t("certs.sources.selfsigned"),
    },
  ];
  const keyOptions = keyTypes.map((k) => ({
    value: k,
    label: keyLabels[k],
  }));
  const challengeOptions = [
    {
      value: "http" as Challenge,
      label: "HTTP-01",
    },
    {
      value: "dns" as Challenge,
      label: "DNS-01",
    },
  ];
  function withDomains(d: Form, domains: string[]) {
    const first = d.domains[0];
    const wasWildcard = hasWildcard(d.domains);
    d.domains = domains;
    if (domains[0] !== first && !d.nameTouched && !editing)
      d.name = domains[0] ? slugify(domains[0]) : "";
    if (!wasWildcard && hasWildcard(domains) && d.kind === "acme") d.challenge = "dns";
    pickZone(d);
  }
  function pickZone(d: Form) {
    if (editing || d.challengeTouched || d.kind !== "acme") return;
    const id = zoneCredential(credentials.data ?? [], d.domains);
    if (id) {
      d.challenge = "dns";
      d.credential = id;
    } else if (d.credential && !hasWildcard(d.domains)) {
      d.challenge = "http";
      d.credential = "";
    }
  }
  const [connecting, setConnecting] = useState(false);
  const [wasOpen, setWasOpen] = useState(open);
  if (wasOpen !== open) {
    setWasOpen(open);
    if (open) {
      setConnecting(false);
      clear();
      const c = certificate;
      updateForm((d) => {
        Object.assign(d, blank());
        if (!c) {
          withDomains(d, [...domains]);
          return;
        }
        Object.assign(d, {
          kind: c.source === "selfsigned" ? "selfsigned" : "acme",
          name: c.name,
          nameTouched: true,
          domains: [...(c.spec.domains ?? [])],
          ca: c.spec.ca || "letsencrypt",
          directoryURL: c.spec.directory_url ?? "",
          keyType: c.spec.key_type || "ec256",
          challenge: c.spec.challenge || "http",
          challengeTouched: true,
          credential: c.spec.dns_credential ?? "",
          autoRenew: !c.spec.manual_renew,
          deploy: JSON.parse(JSON.stringify(c.spec.deploy ?? {})) as Deploy,
        });
      });
    }
  }
  const [credentialsFrom, setCredentialsFrom] = useState(credentials.data);
  if (credentialsFrom !== credentials.data) {
    setCredentialsFrom(credentials.data);
    const list = credentials.data;
    updateForm((d) => {
      pickZone(d);
      if (d.challenge === "dns" && !d.credential && list?.length === 1) d.credential = list[0]!.id;
    });
  }
  function err(prefix: string) {
    return Object.entries(errors).find(
      ([k]) => k === prefix || k.startsWith(`${prefix}[`) || k.startsWith(`${prefix}.`),
    )?.[1];
  }
  function deploySpec(): Deploy | undefined {
    const d = form.deploy;
    if (!d.export && !d.containers?.length) return undefined;
    return {
      ...d,
      uid: d.export ? d.uid : undefined,
      gid: d.export ? d.gid : undefined,
    };
  }
  function spec(): CertSpec {
    const s: CertSpec = {
      domains: form.domains,
      key_type: form.keyType,
      deploy: deploySpec(),
    };
    if (isACME) {
      s.ca = form.ca;
      s.directory_url = form.ca === "custom" ? form.directoryURL.trim() : undefined;
      s.challenge = form.challenge;
      s.dns_credential = form.challenge === "dns" ? form.credential || undefined : undefined;
      s.manual_renew = form.autoRenew ? undefined : true;
    }
    return s;
  }
  async function submit() {
    await run(
      async () => {
        const body: CertBody = {
          name: form.name.trim(),
          source: form.kind,
          spec: spec(),
        };
        const { data } = await withSudo(() =>
          certificate
            ? updateCertificate({
                path: {
                  id: certificate.id,
                },
                body,
              })
            : createCertificate({
                body,
              }),
        );
        notifySuccess(data.job_id ? t("certs.issuing") : t("common.saved"));
        onOpenChange?.(false);
        onSaved?.(data.certificate, data.job_id);
      },
      (e) => {
        const fe = fieldErrors(e);
        setErrors(fe.fields);
        setMessage(
          fe.message ||
            (Object.keys(fe.fields).some((k) => !k.startsWith("spec.") && k !== "name")
              ? Object.values(fe.fields).join("; ")
              : ""),
        );
        return true;
      },
    );
  }
  return (
    <Sheet
      open={open}
      onOpenChange={(v) => {
        if (!v && connecting) setConnecting(false);
        else onOpenChange?.(v);
      }}
    >
      <SheetContent size="md">
        {connecting ? (
          <CredentialView
            open
            onOpenChange={(v) => {
              if (!v) setConnecting(false);
            }}
            onBack={() => {
              setConnecting(false);
            }}
            onSaved={(c) => {
              updateForm((d) => {
                d.challenge = "dns";
                d.credential = c.id;
                d.challengeTouched = true;
              });
              void credentials.refetch();
            }}
          />
        ) : (
          <>
            <SheetHeader>
              <SheetTitle>
                {editing
                  ? t("certs.editTitle", {
                      name: certificate!.name,
                    })
                  : t("certs.issueTitle")}
              </SheetTitle>
              <SheetDescription>
                {isACME ? t("certs.issueHint") : t("certs.selfHint")}
              </SheetDescription>
            </SheetHeader>
            <SheetBody>
              <form
                id="cert-issue"
                onSubmit={(e) => {
                  e.preventDefault();
                  void submit();
                }}
              >
                <SheetSection>
                  <FieldGroup>
                    {!editing && (
                      <SegmentedControl
                        value={form.kind}
                        onValueChange={(v) =>
                          updateForm((d) => {
                            d.kind = v;
                          })
                        }
                        options={kindOptions}
                      />
                    )}
                    <Field data-invalid={!!err("spec.domains") || undefined}>
                      <FieldLabel>{t("certs.domainsLabel")}</FieldLabel>
                      <TagsInput
                        value={form.domains}
                        onValueChange={(v) =>
                          updateForm((d) => {
                            withDomains(d, v);
                          })
                        }
                        convertValue={(v: string) => v.trim().toLowerCase()}
                        addOnBlur={true}
                        addOnPaste={true}
                        delimiter={/[\s,]+/}
                        className="font-mono text-xs"
                      >
                        {form.domains.map((d) => (
                          <TagsInputItem key={d} value={d}>
                            <TagsInputItemText />
                            <TagsInputItemDelete />
                          </TagsInputItem>
                        ))}
                        <TagsInputInput
                          placeholder={form.domains.length ? "" : "example.com, *.example.com"}
                          autoFocus
                        />
                      </TagsInput>
                      <FieldDescription>
                        {!isACME
                          ? t("certs.domainsSelfHint")
                          : wildcard
                            ? t("certs.wildcardHint")
                            : t("certs.domainsHint")}
                      </FieldDescription>
                      {err("spec.domains") && <FieldError>{err("spec.domains")}</FieldError>}
                    </Field>
                  </FieldGroup>
                </SheetSection>
                <SheetSection>
                  <FieldGroup>
                    {isACME ? (
                      <>
                        <div className="grid gap-4 sm:grid-cols-2">
                          <Field data-invalid={!!err("spec.ca") || undefined}>
                            <FieldLabel>{t("certs.ca")}</FieldLabel>
                            <Select
                              value={form.ca}
                              onValueChange={(v) =>
                                updateForm((d) => {
                                  d.ca = v;
                                })
                              }
                            >
                              <SelectTrigger className="w-full">
                                <SelectValue />
                              </SelectTrigger>
                              <SelectContent>
                                {cas.map((c) => (
                                  <SelectItem key={c.code} value={c.code}>
                                    {c.name}
                                  </SelectItem>
                                ))}
                                <SelectItem value="custom">{t("certs.customCA")}</SelectItem>
                              </SelectContent>
                            </Select>
                            {err("spec.ca") && <FieldError>{err("spec.ca")}</FieldError>}
                          </Field>
                          <Field>
                            <FieldLabel>{t("certs.keyType")}</FieldLabel>
                            <Select
                              value={form.keyType}
                              onValueChange={(v) =>
                                updateForm((d) => {
                                  d.keyType = v as KeyType;
                                })
                              }
                            >
                              <SelectTrigger className="w-full">
                                <SelectValue />
                              </SelectTrigger>
                              <SelectContent>
                                {keyOptions.map((k) => (
                                  <SelectItem key={k.value} value={k.value}>
                                    {k.label}
                                  </SelectItem>
                                ))}
                              </SelectContent>
                            </Select>
                          </Field>
                        </div>
                        {missingEAB && (
                          <Alert variant="warning">
                            <TriangleAlert />
                            <AlertDescription>{t("certs.needsEAB")}</AlertDescription>
                          </Alert>
                        )}
                        {form.ca === "custom" && (
                          <Field data-invalid={!!err("spec.directory_url") || undefined}>
                            <FieldLabel htmlFor="ci-dir">{t("certs.directoryURL")}</FieldLabel>
                            <Input
                              className="font-mono"
                              id="ci-dir"
                              value={form.directoryURL}
                              onChange={(e) =>
                                updateForm((d) => {
                                  d.directoryURL = e.target.value;
                                })
                              }
                              placeholder="https://ca.example.com/acme/directory"
                            />
                            {err("spec.directory_url") && (
                              <FieldError>{err("spec.directory_url")}</FieldError>
                            )}
                          </Field>
                        )}
                        <Field>
                          <FieldLabel>{t("certs.challenge")}</FieldLabel>
                          <SegmentedControl
                            value={form.challenge}
                            onValueChange={(v) =>
                              updateForm((d) => {
                                d.challenge = v;
                                d.challengeTouched = true;
                              })
                            }
                            options={challengeOptions}
                            disabled={wildcard}
                          />
                          <FieldDescription className="text-pretty">
                            {form.challenge === "dns" ? t("certs.dnsHint") : t("certs.httpHint")}
                          </FieldDescription>
                        </Field>
                        {form.challenge === "dns" && (
                          <Field data-invalid={!!err("spec.dns_credential") || undefined}>
                            <FieldLabel>{t("certs.dnsCredential")}</FieldLabel>
                            <div className="flex gap-2">
                              {credentials.data?.length ? (
                                <Select
                                  value={form.credential}
                                  onValueChange={(v) =>
                                    updateForm((d) => {
                                      d.credential = v;
                                      d.challengeTouched = true;
                                    })
                                  }
                                >
                                  <SelectTrigger className="min-w-0 flex-1">
                                    <SelectValue placeholder={t("certs.pickCredential")} />
                                  </SelectTrigger>
                                  <SelectContent>
                                    {(credentials.data ?? []).map((c) => (
                                      <SelectItem key={c.id} value={c.id}>
                                        {c.name}
                                        {" · "}
                                        {c.provider}
                                      </SelectItem>
                                    ))}
                                  </SelectContent>
                                </Select>
                              ) : (
                                <span className="text-muted-foreground min-w-0 flex-1 self-center text-sm">
                                  {t("certs.noCredentials")}
                                </span>
                              )}
                              <Button
                                type="button"
                                variant="outline"
                                onClick={() => {
                                  setConnecting(true);
                                }}
                              >
                                <Plus />
                                {t("certs.dns.connect")}
                              </Button>
                            </div>
                            {err("spec.dns_credential") && (
                              <FieldError>{err("spec.dns_credential")}</FieldError>
                            )}
                          </Field>
                        )}
                        <Field orientation="horizontal" className="items-start">
                          <Checkbox
                            id="ci-auto-renew"
                            checked={form.autoRenew}
                            onCheckedChange={(v) =>
                              updateForm((d) => {
                                d.autoRenew = v === true;
                              })
                            }
                            className="mt-0.5"
                          />
                          <div className="flex flex-col gap-0.5">
                            <FieldLabel htmlFor="ci-auto-renew">{t("certs.autoRenew")}</FieldLabel>
                            <FieldDescription className="text-pretty">
                              {form.autoRenew
                                ? t("certs.autoRenewHint")
                                : t("certs.manualRenewHint")}
                            </FieldDescription>
                          </div>
                        </Field>
                      </>
                    ) : (
                      <Field>
                        <FieldLabel>{t("certs.keyType")}</FieldLabel>
                        <SegmentedControl
                          value={form.keyType}
                          onValueChange={(v) =>
                            updateForm((d) => {
                              d.keyType = v;
                            })
                          }
                          options={keyOptions}
                        />
                      </Field>
                    )}
                  </FieldGroup>
                </SheetSection>
                <SheetSection>
                  <FieldGroup>
                    <Field data-invalid={!!err("name") || undefined}>
                      <FieldLabel htmlFor="ci-name">{t("common.name")}</FieldLabel>
                      <Input
                        className="font-mono"
                        id="ci-name"
                        value={form.name}
                        onChange={(e) =>
                          updateForm((d) => {
                            d.name = e.target.value;
                            d.nameTouched = true;
                          })
                        }
                        maxLength={40}
                        disabled={editing}
                      />
                      {!editing && <FieldDescription>{t("certs.nameHint")}</FieldDescription>}
                      {err("name") && <FieldError>{err("name")}</FieldError>}
                    </Field>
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
                form="cert-issue"
                busy={busy}
                disabled={!form.domains.length || !form.name}
                onCancel={() => onOpenChange?.(false)}
              >
                {editing ? t("common.save") : isACME ? t("certs.issue") : t("common.create")}
              </FormActions>
            </SheetFooter>
          </>
        )}
      </SheetContent>
    </Sheet>
  );
}
