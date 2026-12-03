import { useTranslation } from "react-i18next";
import { useRef } from "react";
import { produce, type Draft } from "immer";
import type { Spec } from "@/api/gen";
import SearchSelect from "@/components/SearchSelect";
import { Plus, Trash2 } from "lucide-react";
import EmptyRow from "@/components/EmptyRow";
import FormSection from "@/components/FormSection";
import SegmentedControl from "@/components/SegmentedControl";
import SiteTypeSelect from "@/components/sites/SiteTypeSelect";
import UpstreamEditor from "@/components/sites/UpstreamEditor";
import { addUpstream, useSiteEditor } from "@/components/sites/editor";
import { Badge } from "@/components/kit/badge";
import { Button } from "@/components/ui/button";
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

type Props = Record<string, never>;
export default function SiteBackend(_props: Props) {
  const { t } = useTranslation();
  const { site, draft, setDraft, errors } = useSiteEditor();
  const spec = draft.spec;
  const type = draft.type;
  function edit(fn: (s: Draft<Spec>) => void) {
    setDraft(
      produce((d) => {
        fn(d.spec);
      }),
    );
  }
  const isStream = type === "stream";
  const upstreamNames = (spec.upstreams ?? []).map((u) => u.name);
  function num(v: string) {
    return v === "" ? undefined : Number(v);
  }
  const stashedDomains = useRef<string[] | undefined>(undefined);
  function setPassthrough(v: boolean) {
    if (!v) stashedDomains.current = spec.domains;
    const stashed = stashedDomains.current;
    edit((sp) => {
      sp.stream!.passthrough = v;
      if (v) {
        sp.stream!.port = 443;
        sp.stream!.protocol = "tcp";
        sp.domains ??= stashed;
      } else {
        sp.domains = undefined;
        if (sp.stream!.port === 443) sp.stream!.port = undefined;
      }
    });
  }
  function rename(i: number, name: string) {
    edit((sp) => {
      const old = sp.upstreams![i]!.name;
      sp.upstreams![i]!.name = name;
      if (sp.proxy?.upstream === old) sp.proxy.upstream = name;
      if (sp.stream?.upstream === old) sp.stream.upstream = name;
      for (const l of sp.locations ?? []) if (l.upstream === old) l.upstream = name;
    });
  }
  function err(path: string) {
    return errors[path];
  }
  function used(name: string) {
    return (
      spec.proxy?.upstream === name ||
      spec.stream?.upstream === name ||
      !!spec.locations?.some((l) => l.upstream === name)
    );
  }
  function removeUpstream(i: number) {
    edit((sp) => {
      const next = (sp.upstreams ?? []).filter((_, j) => j !== i);
      sp.upstreams = next.length ? next : undefined;
    });
  }
  return (
    <>
      <FormSection
        title={t("sites.backend.stream")}
        description={t("sites.backend.streamHint")}
        action={<SiteTypeSelect />}
      >
        <FieldGroup className="gap-5">
          {spec.stream && (
            <>
              <Field orientation="horizontal">
                <FieldContent>
                  <FieldLabel htmlFor="g-pass">{t("sites.passthrough")}</FieldLabel>
                  <FieldDescription>{t("sites.passthroughHint")}</FieldDescription>
                </FieldContent>
                <Switch
                  id="g-pass"
                  checked={!!spec.stream.passthrough}
                  onCheckedChange={setPassthrough}
                />
              </Field>
              <div className="grid gap-4 sm:grid-cols-3">
                <Field data-invalid={!!err("spec.stream.port") || undefined}>
                  <FieldLabel htmlFor="g-port">{t("sites.port")}</FieldLabel>
                  <Input
                    id="g-port"
                    value={spec.stream.port ?? ""}
                    type="number"
                    min={1}
                    max={65535}
                    disabled={spec.stream.passthrough}
                    onChange={(e) =>
                      edit((sp) => {
                        sp.stream!.port = num(e.target.value);
                      })
                    }
                  />
                  {err("spec.stream.port") && <FieldError>{err("spec.stream.port")}</FieldError>}
                </Field>
                <Field data-invalid={!!err("spec.stream.protocol") || undefined}>
                  <FieldLabel>{t("sites.protocol")}</FieldLabel>
                  <SegmentedControl
                    value={spec.stream.protocol ?? "tcp"}
                    disabled={spec.stream.passthrough}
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
                    onValueChange={(v) =>
                      edit((sp) => {
                        sp.stream!.protocol = v;
                      })
                    }
                  />
                  {err("spec.stream.protocol") && (
                    <FieldError>{err("spec.stream.protocol")}</FieldError>
                  )}
                </Field>
                <Field data-invalid={!!err("spec.stream.upstream") || undefined}>
                  <FieldLabel htmlFor="g-stream-up">{t("sites.mainUpstream")}</FieldLabel>
                  <SearchSelect
                    id="g-stream-up"
                    value={spec.stream.upstream}
                    onValueChange={(v) =>
                      edit((sp) => {
                        sp.stream!.upstream = v;
                      })
                    }
                    options={upstreamNames.map((n) => ({
                      value: n,
                      label: n,
                    }))}
                  />
                  {err("spec.stream.upstream") && (
                    <FieldError>{err("spec.stream.upstream")}</FieldError>
                  )}
                </Field>
              </div>
              <Field orientation="horizontal">
                <FieldContent>
                  <FieldLabel htmlFor="g-pp">{t("sites.proxyProtocol")}</FieldLabel>
                  <FieldDescription>{t("sites.proxyProtocolHint")}</FieldDescription>
                </FieldContent>
                <Switch
                  id="g-pp"
                  checked={spec.stream.proxy_protocol}
                  onCheckedChange={(v) =>
                    edit((sp) => {
                      sp.stream!.proxy_protocol = v === true;
                    })
                  }
                />
              </Field>
            </>
          )}
        </FieldGroup>
      </FormSection>
      <FormSection
        title={t("sites.edit.upstreams")}
        description={t("sites.edit.upstreamsHint")}
        bodyClass="gap-0 p-0 divide-y"
        action={
          <Button
            variant="outline"
            onClick={() => {
              edit((sp) => {
                addUpstream(sp);
              });
            }}
          >
            <Plus />
            {t("sites.addUpstream")}
          </Button>
        }
      >
        {!spec.upstreams?.length && <EmptyRow>{t("sites.noUpstreams")}</EmptyRow>}
        {(spec.upstreams ?? []).map((u, i) => (
          <div key={i} className="flex flex-col gap-4 p-4">
            <div className="flex items-end gap-2">
              <Field
                data-invalid={!!err(`spec.upstreams[${i}].name`) || undefined}
                className="max-w-56"
              >
                <FieldLabel htmlFor={`u-name-${i}`}>{t("sites.upstreamName")}</FieldLabel>
                <Input
                  className="font-mono"
                  id={`u-name-${i}`}
                  value={u.name}
                  maxLength={30}
                  onChange={(e) => rename(i, e.target.value)}
                />
              </Field>
              {used(u.name) && (
                <Badge variant="secondary" className="mb-2">
                  {t("sites.inUse")}
                </Badge>
              )}
              <Button
                variant="ghost"
                size="icon"
                disabled={used(u.name)}
                title={used(u.name) ? t("sites.upstreamInUse") : t("common.delete")}
                onClick={() => {
                  removeUpstream(i);
                }}
                className="mb-1 ml-auto"
              >
                <Trash2 />
              </Button>
            </div>
            {err(`spec.upstreams[${i}].name`) && (
              <p className="text-destructive -mt-2 text-sm">{err(`spec.upstreams[${i}].name`)}</p>
            )}
            {err(`spec.upstreams[${i}]`) && (
              <p className="text-destructive -mt-2 text-sm">{err(`spec.upstreams[${i}]`)}</p>
            )}
            <UpstreamEditor
              value={spec.upstreams![i]!}
              onValueChange={(v) =>
                edit((sp) => {
                  sp.upstreams![i] = v;
                })
              }
              siteName={site.name}
              stream={isStream}
              protocol={spec.stream?.protocol}
              errorPrefix={`spec.upstreams[${i}].`}
              errors={errors}
            />
          </div>
        ))}
      </FormSection>
    </>
  );
}
