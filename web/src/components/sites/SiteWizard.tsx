import { TextButton } from "@/components/kit/text-button";
import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import { useState } from "react";
import type { Draft } from "immer";
import { tx } from "@/i18n";
import { cn } from "@/lib/utils";
import { Dynamic } from "@/lib/dynamic";
import SearchSelect from "@/components/SearchSelect";
import {
  ArrowLeft,
  ArrowRight,
  CircleCheck,
  Circle,
  Info,
  Rocket,
  TriangleAlert,
} from "lucide-react";
import { useQuery } from "@tanstack/react-query";
import {
  checkSiteDns,
  createCertificate,
  createSite,
  deployWebServer,
  updateSite,
  type DnsCheckResult,
  type Site,
} from "@/api/gen";
import CodeView from "@/components/CodeView";
import SegmentedControl from "@/components/SegmentedControl";
import DnsCheck from "@/components/sites/DnsCheck";
import FallbackField from "@/components/sites/FallbackField";
import UpstreamEditor from "@/components/sites/UpstreamEditor";
import { siteTypes, slugify, sourceText, typeIcons } from "@/components/sites/site";
import {
  blankWizard,
  wizardDomains,
  wizardSpec,
  type TlsMode,
  type WizardForm,
} from "@/components/sites/wizard";
import { Alert, AlertDescription, AlertTitle, ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
  FieldTitle,
} from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { RadioGroup, RadioGroupItem } from "@/components/ui/radio-group";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody } from "@/components/kit/sheet-layout";
import { Spinner } from "@/components/kit/spinner";
import { Switch } from "@/components/ui/switch";
import {
  TagsInput,
  TagsInputInput,
  TagsInputItem,
  TagsInputItemDelete,
  TagsInputItemText,
} from "@/components/kit/tags-input";
import { notifyError, notifySuccess } from "@/composables/feedback";
import { atNode, currentNode } from "@/composables/node";
import { useSubmit } from "@/composables/submit";
import { withSudo } from "@/composables/sudo";
import { queries } from "@/queries";
import { Http3Hint, useQuicAllowed } from "@/components/sites/quic";
import { RowButton } from "@/components/kit/row-button";

type Props = {
  sites: Site[];
} & { open?: boolean; onOpenChange?: (value: boolean) => void; onCreated?: (id: string) => void };
export default function SiteWizard({ sites, open = false, onOpenChange, onCreated }: Props) {
  const { t } = useTranslation();
  const quic = useQuicAllowed();
  const [form, updateForm] = useImmer(blankWizard());
  const [step, setStep] = useState(0);
  const [diff, setDiff] = useState<string | null>(null);
  const { busy, errors, message, run, clear, setErrors } = useSubmit();
  const certs = useQuery({
    ...queries.certificates(),
    enabled: open,
  });
  const edge = useQuery({
    ...queries.webServer(),
    enabled: open,
  });
  const edgeMissing = edge.data?.deployed === false;
  const [deployEdge, setDeployEdge] = useState(true);
  const isStream = form.type === "stream";
  const needsDomain = !isStream || form.passthrough;
  const domains = wizardDomains(form);
  const wildcard = domains.some((d) => d.startsWith("*."));
  const usable = (certs.data ?? []).filter((c) => c.status === "valid" || c.status === "pending");
  const steps = [
    t("sites.wizard.domain"),
    t("sites.wizard.source"),
    t("sites.wizard.tls"),
    t("sites.wizard.review"),
  ];
  const [dns, setDns] = useState<
    DnsCheckResult & {
      key: string;
    }
  >();
  const dnsProblems = (() => {
    const r = dns;
    if (!r || r.key !== domains.join(",")) return [];
    return r.items.filter(
      (d) => d.status === "other" || d.status === "missing" || d.status === "local",
    );
  })();
  async function autoCheckDns() {
    const key = domains.join(",");
    if (!domains.length || wildcard || dns?.key === key) return;
    try {
      const { data } = await checkSiteDns({
        body: {
          domains: domains,
        },
      });
      setDns({
        ...data,
        key,
      });
    } catch {
      setDns(undefined);
    }
  }
  const [wasOpen, setWasOpen] = useState(open);
  if (open !== wasOpen) {
    setWasOpen(open);
    if (open) {
      setDns(undefined);
      updateForm(blankWizard());
      setStep(0);
      setDiff(null);
      clear();
      setDeployEdge(true);
    }
  }
  function editDomains(fn: (d: Draft<WizardForm>) => void) {
    updateForm((d) => {
      fn(d);
      const w = wizardDomains(d).some((x) => x.startsWith("*."));
      if (w && !wildcard && d.tlsMode === "auto") d.tlsMode = usable.length ? "existing" : "none";
    });
  }
  function body(withTls: boolean) {
    return {
      name: form.name,
      type: form.type,
      enabled: true,
      spec: wizardSpec(form, withTls),
    };
  }
  const stepOf = (loc: string) => {
    if (loc === "name" || loc.startsWith("spec.domains")) return 0;
    if (loc.startsWith("spec.tls") || loc === "spec.compression") return 2;
    return 1;
  };
  const stepErrors = (() => {
    const out = [0, 0, 0, 0];
    for (const loc of Object.keys(errors)) out[stepOf(loc)]!++;
    return out;
  })();
  function err(path: string) {
    return errors[path];
  }
  const domainErr = Object.entries(errors).find(([k]) => k.startsWith("spec.domains"))?.[1];
  const localError = (() => {
    if (step === 0) {
      if (!/^[a-z0-9][a-z0-9-]*$/.test(form.name)) return t("sites.wizard.nameInvalid");
      if (sites.some((s) => s.name === form.name)) return t("sites.wizard.nameTaken");
    }
    if (step === 1) {
      if (form.type === "redirect" && !/^(https?:\/\/.|\/)/.test(form.url))
        return t("sites.wizard.urlRequired");
      if (form.type === "stream" && !form.passthrough && !form.port)
        return t("sites.wizard.portRequired");
      if (form.type === "static" && form.fallback === "php" && !form.phpAddress.trim())
        return t("sites.wizard.phpRequired");
    }
    if (step === 2 && form.tlsMode === "existing" && !form.certId)
      return t("sites.wizard.certRequired");
    return "";
  })();
  async function preview() {
    setDiff(null);
    await run(async () => {
      const { data } = await withSudo(() =>
        createSite({
          query: {
            dry_run: true,
          },
          body: body(true),
        }),
      );
      setDiff(data.diff);
    });
  }
  async function next() {
    if (step === 1 && needsDomain && !domains.length) {
      setErrors({
        "spec.domains[0]": t("sites.wizard.domainRequired"),
      });
      setStep(0);
      return;
    }
    if (localError) return;
    const to = step === 1 && isStream ? 3 : step + 1;
    setStep(to);
    if (to === 2) void autoCheckDns();
    if (to === 3) await preview();
  }
  function back() {
    setStep(step === 3 && isStream ? 1 : step - 1);
  }
  function go(i: number) {
    if (i < step || stepErrors[i]) setStep(i === 2 && isStream ? 1 : i);
  }
  async function create() {
    const node = currentNode.get();
    const at = atNode();
    await run(async () => {
      const { data } = await withSudo(() =>
        createSite({
          ...at,
          body: body(true),
        }),
      );
      const site = data.site!;
      if (edgeMissing && deployEdge) {
        try {
          await deployWebServer(at);
          notifySuccess(t("sites.wizard.edgeStarted"));
        } catch (e) {
          notifyError(e);
        }
      }
      if (!isStream && form.tlsMode === "auto") {
        try {
          const { data: cert } = await createCertificate({
            ...at,
            body: {
              name: form.name,
              source: "acme",
              spec: {
                domains: domains,
              },
            },
          });
          await updateSite({
            ...at,
            path: {
              id: site.id,
            },
            body: {
              type: site.type,
              enabled: site.enabled,
              spec: {
                ...site.spec,
                tls: {
                  certificate: cert.certificate.id,
                  http3: form.http3,
                  hsts: form.hsts,
                },
              },
            },
          });
        } catch (e) {
          notifyError(e);
        }
      }
      notifySuccess(
        t("sites.wizard.created", {
          name: domains[0] ?? form.name,
        }),
      );
      if (open && currentNode.get() === node) {
        onOpenChange?.(false);
        onCreated?.(site.id);
      }
    });
  }
  const summary = (() => {
    const rows: { k: string; v: string; step: number }[] = [
      {
        k: t("sites.wizard.domain"),
        v: domains.join(", ") || "—",
        step: 0,
      },
      {
        k: t("sites.name"),
        v: form.name,
        step: 0,
      },
      {
        k: t("sites.type"),
        v: t(`sites.types.${form.type}`),
        step: 1,
      },
      {
        k: t("sites.source"),
        v: sourceText({
          type: form.type,
          spec: wizardSpec(form, false),
        }),
        step: 1,
      },
    ];
    if (form.type === "static" && form.fallback === "php")
      rows.push({ k: t("sites.routes.kinds.fastcgi"), v: form.phpAddress.trim() || "—", step: 1 });
    if (!isStream) {
      const tls =
        form.tlsMode === "auto"
          ? t("sites.wizard.tlsAuto")
          : form.tlsMode === "existing"
            ? (usable.find((c) => c.id === form.certId)?.name ?? "—")
            : t("sites.tlsNone");
      rows.push({
        k: "TLS",
        v: tls,
        step: 2,
      });
    }
    return rows;
  })();
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent>
        <SheetHeader className="gap-3">
          <div className="flex flex-col gap-1">
            <SheetTitle>{t("sites.wizard.title")}</SheetTitle>
            <SheetDescription>{t("sites.wizard.subtitle")}</SheetDescription>
          </div>
          <ol className="grid grid-cols-4 gap-2">
            {steps.map((label, i) => (
              <li key={i}>
                <RowButton
                  disabled={busy || (i >= step && !stepErrors[i])}
                  onClick={() => {
                    go(i);
                  }}
                  className={cn([
                    "flex w-full flex-col gap-1.5 text-left text-xs",
                    i <= step ? "text-foreground" : "text-muted-foreground",
                    isStream && i === 2 ? "opacity-40" : "",
                  ])}
                >
                  <span
                    className={cn([
                      "h-1 rounded-full",
                      stepErrors[i] ? "bg-destructive" : i <= step ? "bg-primary" : "bg-accent",
                    ])}
                  />
                  <span className="flex items-center gap-1 font-medium">
                    {i < step ? <CircleCheck className="size-3" /> : <Circle className="size-3" />}
                    <span className="truncate">{label}</span>
                  </span>
                </RowButton>
              </li>
            ))}
          </ol>
        </SheetHeader>
        <SheetBody className="p-5">
          {step === 0 ? (
            <FieldGroup className="gap-5">
              <Field data-invalid={!!domainErr || undefined}>
                <FieldLabel htmlFor="w-domain">{t("sites.wizard.domain")}</FieldLabel>
                <Input
                  className="font-mono"
                  id="w-domain"
                  value={form.domain}
                  onChange={(e) =>
                    editDomains((d) => {
                      d.domain = e.target.value;
                      if (!d.nameTouched) d.name = slugify(e.target.value);
                    })
                  }
                  placeholder="app.example.com"
                  spellCheck="false"
                  autoFocus
                />
                <FieldDescription>{t("sites.wizard.domainHint")}</FieldDescription>
                {domainErr && <FieldError>{domainErr}</FieldError>}
              </Field>
              <Field>
                <FieldLabel>{t("sites.aliases")}</FieldLabel>
                <TagsInput
                  value={form.aliases}
                  onValueChange={(v) =>
                    editDomains((d) => {
                      d.aliases = v;
                    })
                  }
                  aria-label={t("sites.aliases")}
                  convertValue={(v: string) => v.trim().toLowerCase()}
                  addOnBlur={true}
                  addOnPaste={true}
                  delimiter={/[\s,]+/}
                  className="font-mono text-xs"
                >
                  {form.aliases.map((a) => (
                    <TagsInputItem key={a} value={a}>
                      <TagsInputItemText />
                      <TagsInputItemDelete />
                    </TagsInputItem>
                  ))}
                  <TagsInputInput placeholder={t("sites.aliasesPlaceholder")} />
                </TagsInput>
                <FieldDescription>{t("sites.aliasesHint")}</FieldDescription>
              </Field>
              <DnsCheck result={dns} onResultChange={setDns} domains={domains} />
              <Field data-invalid={!!err("name") || undefined}>
                <FieldLabel htmlFor="w-name">{t("sites.name")}</FieldLabel>
                <Input
                  className="font-mono"
                  id="w-name"
                  value={form.name}
                  onChange={(e) =>
                    updateForm((d) => {
                      d.name = e.target.value;
                      d.nameTouched = true;
                    })
                  }
                  maxLength={40}
                  spellCheck="false"
                />
                <FieldDescription>{t("sites.nameHint")}</FieldDescription>
                {err("name") && <FieldError>{err("name")}</FieldError>}
              </Field>
            </FieldGroup>
          ) : step === 1 ? (
            <FieldGroup className="gap-5">
              <RadioGroup
                value={form.type}
                onValueChange={(v) =>
                  updateForm((d) => {
                    d.type = v as WizardForm["type"];
                  })
                }
                className="grid grid-cols-2 gap-2"
              >
                {siteTypes.map((ty) => (
                  <FieldLabel key={ty} htmlFor={`w-type-${ty}`}>
                    <Field orientation="horizontal" className="items-start gap-3 p-3">
                      <Dynamic
                        is={typeIcons[ty]}
                        className="text-muted-foreground mt-0.5 size-4 shrink-0"
                      />
                      <FieldContent className="gap-0.5">
                        <FieldTitle>{t(`sites.types.${ty}`)}</FieldTitle>
                        <FieldDescription className="text-sm">
                          {t(`sites.typeHints.${ty}`)}
                        </FieldDescription>
                      </FieldContent>
                      <RadioGroupItem id={`w-type-${ty}`} value={ty} className="sr-only" />
                    </Field>
                  </FieldLabel>
                ))}
              </RadioGroup>
              {form.type === "proxy" ? (
                <>
                  <UpstreamEditor
                    value={form.upstream}
                    onValueChange={(v) =>
                      updateForm((d) => {
                        d.upstream = v;
                      })
                    }
                    siteName={form.name}
                    errorPrefix="spec.upstreams[0]."
                    errors={errors}
                  />
                  <Field className="sm:max-w-56">
                    <FieldLabel htmlFor="w-timeout">{t("sites.readTimeout")}</FieldLabel>
                    <Input
                      id="w-timeout"
                      value={form.readTimeout ?? ""}
                      type="number"
                      min={0}
                      max={86400}
                      placeholder="60"
                      onChange={(e) =>
                        updateForm((d) => {
                          d.readTimeout =
                            e.target.value === "" ? undefined : Number(e.target.value);
                        })
                      }
                    />
                  </Field>
                </>
              ) : form.type === "static" ? (
                <>
                  <Field data-invalid={!!err("spec.root") || undefined}>
                    <FieldLabel htmlFor="w-root">{t("sites.root")}</FieldLabel>
                    <Input
                      className="font-mono"
                      id="w-root"
                      value={form.root}
                      onChange={(e) =>
                        updateForm((d) => {
                          d.root = e.target.value;
                        })
                      }
                      placeholder="public"
                    />
                    <FieldDescription>{t("sites.rootHint")}</FieldDescription>
                    {err("spec.root") && <FieldError>{err("spec.root")}</FieldError>}
                  </Field>
                  <FallbackField
                    id="w-fallback"
                    value={form.fallback}
                    phpReady
                    error={err("spec.static.front_controller")}
                    onValueChange={(f) => {
                      updateForm((d) => {
                        d.fallback = f;
                      });
                    }}
                  />
                  {form.fallback === "php" && (
                    <div className="grid gap-4 sm:grid-cols-2">
                      <Field
                        data-invalid={!!err("spec.upstreams[0].servers[0].address") || undefined}
                      >
                        <FieldLabel htmlFor="w-php">{t("sites.wizard.phpAddress")}</FieldLabel>
                        <Input
                          id="w-php"
                          className="font-mono"
                          value={form.phpAddress}
                          required
                          placeholder="127.0.0.1:9000"
                          spellCheck="false"
                          onChange={(e) => {
                            updateForm((d) => {
                              d.phpAddress = e.target.value;
                            });
                          }}
                        />
                        <FieldDescription>{t("sites.fastcgi.upstreamHint")}</FieldDescription>
                        {err("spec.upstreams[0].servers[0].address") && (
                          <FieldError>{err("spec.upstreams[0].servers[0].address")}</FieldError>
                        )}
                      </Field>
                      <Field data-invalid={!!err("spec.locations[0].script_root") || undefined}>
                        <FieldLabel htmlFor="w-script">{t("sites.fastcgi.scriptRoot")}</FieldLabel>
                        <Input
                          id="w-script"
                          className="font-mono"
                          value={form.scriptRoot}
                          placeholder="/var/www/html/public"
                          spellCheck="false"
                          onChange={(e) => {
                            updateForm((d) => {
                              d.scriptRoot = e.target.value;
                            });
                          }}
                        />
                        <FieldDescription>{t("sites.fastcgi.scriptRootHint")}</FieldDescription>
                        {err("spec.locations[0].script_root") && (
                          <FieldError>{err("spec.locations[0].script_root")}</FieldError>
                        )}
                      </Field>
                    </div>
                  )}
                  <Field orientation="horizontal">
                    <FieldContent>
                      <FieldLabel htmlFor="w-listing">{t("sites.listing")}</FieldLabel>
                      <FieldDescription>{t("sites.listingHint")}</FieldDescription>
                    </FieldContent>
                    <Switch
                      id="w-listing"
                      checked={form.listing}
                      onCheckedChange={(v) =>
                        updateForm((d) => {
                          d.listing = v;
                        })
                      }
                    />
                  </Field>
                </>
              ) : form.type === "redirect" ? (
                <>
                  <Field data-invalid={!!err("spec.redirect.url") || undefined}>
                    <FieldLabel htmlFor="w-url">{t("sites.url")}</FieldLabel>
                    <Input
                      className="font-mono"
                      id="w-url"
                      value={form.url}
                      onChange={(e) =>
                        updateForm((d) => {
                          d.url = e.target.value;
                        })
                      }
                      placeholder="https://example.com"
                      spellCheck="false"
                    />
                    {err("spec.redirect.url") && (
                      <FieldError>{err("spec.redirect.url")}</FieldError>
                    )}
                  </Field>
                  <Field>
                    <FieldLabel>{t("sites.status")}</FieldLabel>
                    <SegmentedControl
                      value={form.status}
                      onValueChange={(v) =>
                        updateForm((d) => {
                          d.status = v;
                        })
                      }
                      options={[301, 302, 307, 308].map((c) => ({
                        value: c,
                        label: tx(`sites.redirectCodes.${c}`),
                      }))}
                    />
                  </Field>
                  <Field orientation="horizontal">
                    <FieldContent>
                      <FieldLabel htmlFor="w-preserve">{t("sites.preservePath")}</FieldLabel>
                      <FieldDescription>{t("sites.preservePathHint")}</FieldDescription>
                    </FieldContent>
                    <Switch
                      id="w-preserve"
                      checked={form.preservePath}
                      onCheckedChange={(v) =>
                        updateForm((d) => {
                          d.preservePath = v;
                        })
                      }
                    />
                  </Field>
                </>
              ) : (
                <>
                  <Field orientation="horizontal">
                    <FieldContent>
                      <FieldLabel htmlFor="w-pass">{t("sites.passthrough")}</FieldLabel>
                      <FieldDescription>{t("sites.passthroughHint")}</FieldDescription>
                    </FieldContent>
                    <Switch
                      id="w-pass"
                      checked={form.passthrough}
                      onCheckedChange={(v) =>
                        updateForm((d) => {
                          d.passthrough = v;
                        })
                      }
                    />
                  </Field>
                  {!form.passthrough && (
                    <div className="grid gap-4 sm:grid-cols-2">
                      <Field data-invalid={!!err("spec.stream.port") || undefined}>
                        <FieldLabel htmlFor="w-port">{t("sites.port")}</FieldLabel>
                        <Input
                          id="w-port"
                          value={form.port ?? ""}
                          type="number"
                          min={1}
                          max={65535}
                          onChange={(e) =>
                            updateForm((d) => {
                              d.port = e.target.value === "" ? undefined : Number(e.target.value);
                            })
                          }
                        />
                        {err("spec.stream.port") && (
                          <FieldError>{err("spec.stream.port")}</FieldError>
                        )}
                      </Field>
                      <Field>
                        <FieldLabel>{t("sites.protocol")}</FieldLabel>
                        <SegmentedControl
                          value={form.protocol}
                          onValueChange={(v) =>
                            updateForm((d) => {
                              d.protocol = v;
                            })
                          }
                          options={[
                            {
                              value: "tcp",
                              label: "TCP",
                            },
                            {
                              value: "udp",
                              label: "UDP",
                            },
                          ]}
                        />
                      </Field>
                    </div>
                  )}
                  <Field orientation="horizontal">
                    <FieldContent>
                      <FieldLabel htmlFor="w-pp">{t("sites.proxyProtocol")}</FieldLabel>
                      <FieldDescription>{t("sites.proxyProtocolHint")}</FieldDescription>
                    </FieldContent>
                    <Switch
                      id="w-pp"
                      checked={form.proxyProtocol}
                      onCheckedChange={(v) =>
                        updateForm((d) => {
                          d.proxyProtocol = v;
                        })
                      }
                    />
                  </Field>
                  <UpstreamEditor
                    value={form.upstream}
                    onValueChange={(v) =>
                      updateForm((d) => {
                        d.upstream = v;
                      })
                    }
                    siteName={form.name}
                    stream
                    protocol={form.protocol}
                    errorPrefix="spec.upstreams[0]."
                    errors={errors}
                  />
                </>
              )}
              {needsDomain && !domains.length && (
                <p className="text-warning-fg text-sm">{t("sites.wizard.domainRequired")}</p>
              )}
            </FieldGroup>
          ) : step === 2 ? (
            <FieldGroup className="gap-5">
              <RadioGroup
                value={form.tlsMode}
                onValueChange={(v) =>
                  updateForm((d) => {
                    d.tlsMode = v as TlsMode;
                  })
                }
                className="gap-2"
              >
                {(["auto", "existing", "none"] as TlsMode[]).map((m) => (
                  <FieldLabel key={m} htmlFor={`w-tls-${m}`}>
                    <Field
                      orientation="horizontal"
                      data-disabled={
                        (m === "auto" && wildcard) ||
                        (m === "existing" && !usable.length) ||
                        undefined
                      }
                      className="p-3"
                    >
                      <FieldContent className="gap-0.5">
                        <FieldTitle>{t(`sites.wizard.tlsModes.${m}`)}</FieldTitle>
                        <FieldDescription className="text-sm">
                          {m === "auto" && wildcard
                            ? t("sites.wizard.tlsWildcard")
                            : t(`sites.wizard.tlsHints.${m}`)}
                        </FieldDescription>
                      </FieldContent>
                      <RadioGroupItem
                        id={`w-tls-${m}`}
                        value={m}
                        disabled={
                          (m === "auto" && wildcard) || (m === "existing" && !usable.length)
                        }
                      />
                    </Field>
                  </FieldLabel>
                ))}
              </RadioGroup>
              {form.tlsMode === "auto" && dnsProblems.length > 0 && (
                <Alert variant="warning">
                  <TriangleAlert />
                  <AlertTitle>{t("sites.dns.tlsWarn")}</AlertTitle>
                  <AlertDescription>
                    {dnsProblems.map((d) => (
                      <p key={d.domain}>
                        <span className="font-mono text-xs">{d.domain}</span>
                        {" — "}
                        {t(`sites.dns.status.${d.status}`)}
                      </p>
                    ))}
                  </AlertDescription>
                </Alert>
              )}
              {form.tlsMode === "existing" && (
                <Field data-invalid={!!err("spec.tls.certificate") || undefined}>
                  <FieldLabel>{t("sites.tls.certificate")}</FieldLabel>
                  {usable.length ? (
                    <SearchSelect
                      value={form.certId}
                      onValueChange={(v) =>
                        updateForm((d) => {
                          d.certId = v;
                        })
                      }
                      options={usable.map((c) => ({
                        value: c.id,
                        label: c.name,
                        hint: c.subjects.join(", ") || c.spec.domains?.join(", "),
                      }))}
                      placeholder={t("sites.wizard.pickCert")}
                    />
                  ) : (
                    <FieldDescription>{t("sites.wizard.noCerts")}</FieldDescription>
                  )}
                  {err("spec.tls.certificate") && (
                    <FieldError>{err("spec.tls.certificate")}</FieldError>
                  )}
                </Field>
              )}
              {form.tlsMode !== "none" && (
                <>
                  <Field orientation="horizontal">
                    <FieldContent>
                      <FieldLabel htmlFor="w-h3">HTTP/3 (QUIC)</FieldLabel>
                      <FieldDescription>
                        <Http3Hint allowed={quic} />
                      </FieldDescription>
                    </FieldContent>
                    <Switch
                      id="w-h3"
                      checked={form.http3}
                      disabled={!form.http3 && quic === false}
                      onCheckedChange={(v) =>
                        updateForm((d) => {
                          d.http3 = v;
                        })
                      }
                    />
                  </Field>
                  <Field orientation="horizontal">
                    <FieldContent>
                      <FieldLabel htmlFor="w-hsts">HSTS</FieldLabel>
                      <FieldDescription>{t("sites.tls.hstsHint")}</FieldDescription>
                    </FieldContent>
                    <Switch
                      id="w-hsts"
                      checked={form.hsts}
                      onCheckedChange={(v) =>
                        updateForm((d) => {
                          d.hsts = v;
                        })
                      }
                    />
                  </Field>
                </>
              )}
              <Field orientation="horizontal">
                <FieldContent>
                  <FieldLabel htmlFor="w-comp">{t("sites.compression")}</FieldLabel>
                  <FieldDescription>{t("sites.compressionHint")}</FieldDescription>
                </FieldContent>
                <Switch
                  id="w-comp"
                  checked={form.compression}
                  onCheckedChange={(v) =>
                    updateForm((d) => {
                      d.compression = v;
                    })
                  }
                />
              </Field>
            </FieldGroup>
          ) : (
            <div className="flex flex-col gap-4">
              <dl className="divide-y rounded-lg border">
                {summary.map((r) => (
                  <div key={r.k} className="flex items-center gap-3 px-3.5 py-2.5 text-sm">
                    <dt className="text-muted-foreground w-28 shrink-0">{r.k}</dt>
                    <dd className="min-w-0 flex-1 truncate font-mono text-xs">{r.v}</dd>
                    <TextButton
                      onClick={() => {
                        setStep(r.step);
                      }}
                    >
                      {t("common.edit")}
                    </TextButton>
                  </div>
                ))}
              </dl>
              {edgeMissing && (
                <Alert variant="warning">
                  <TriangleAlert />
                  <AlertTitle>{t("sites.wizard.edgeMissing")}</AlertTitle>
                  <AlertDescription>
                    <span>{t("sites.wizard.edgeHint")}</span>
                    <label className="mt-1 flex items-center gap-2 text-foreground">
                      <Switch checked={deployEdge} onCheckedChange={setDeployEdge} />
                      {t("sites.wizard.edgeDeploy")}
                    </label>
                  </AlertDescription>
                </Alert>
              )}
              {form.tlsMode === "auto" && !isStream && (
                <Alert>
                  <Info />
                  <AlertDescription>{t("sites.wizard.tlsAutoNote")}</AlertDescription>
                </Alert>
              )}
              {busy && diff === null ? (
                <div className="text-muted-foreground flex items-center gap-2 text-sm">
                  <Spinner />
                  {t("sites.wizard.checking")}
                </div>
              ) : (
                diff !== null && (
                  <CodeView
                    text={diff}
                    diff
                    title={t("sites.preview")}
                    maxHeight="40vh"
                    empty={t("config.noChanges")}
                  />
                )
              )}
            </div>
          )}
          {(message || Object.keys(errors).length > 0) && (
            <ErrorAlert className="mt-4">
              {message && <p>{message}</p>}
              {Object.entries(errors).map(([loc, m]) => (
                <p key={loc}>
                  <span className="font-mono text-xs">{loc}</span>
                  {" — "}
                  {m}
                </p>
              ))}
            </ErrorAlert>
          )}
        </SheetBody>
        <SheetFooter>
          <span className="text-muted-foreground min-w-0 flex-1 truncate text-xs">
            {localError}
          </span>
          {step > 0 && (
            <Button variant="outline" disabled={busy} onClick={back}>
              <ArrowLeft />
              {t("common.back")}
            </Button>
          )}
          {step < 3 ? (
            <Button disabled={busy || !!localError} onClick={next}>
              {t("common.next")}
              <ArrowRight />
            </Button>
          ) : (
            <Button disabled={busy || diff === null} onClick={create}>
              {busy ? <Spinner swap /> : <Rocket />}
              {t("sites.wizard.create")}
            </Button>
          )}
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
