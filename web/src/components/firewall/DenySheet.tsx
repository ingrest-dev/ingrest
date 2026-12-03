import { useTranslation } from "react-i18next";
import FormActions from "@/components/FormActions";
import { CommentEnabledFields, PortProtocolFields } from "./RuleFields";
import { useImmer } from "use-immer";
import { useState } from "react";
import { tx } from "@/i18n";
import { countryName } from "@/components/shield/shield";
import { useQuery } from "@tanstack/react-query";
import SegmentedControl from "@/components/SegmentedControl";
import type { IpList } from "@/api/gen";
import SourceTags from "@/components/SourceTags";
import SearchSelect from "@/components/SearchSelect";
import { Chip } from "@/components/kit/chip";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody, SheetSection } from "@/components/kit/sheet-layout";
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import { queries } from "@/queries";
import {
  DENY_PRESETS,
  denyActions,
  denyErrors,
  denyNetworks,
  withCurrent,
  denyPreset,
  denyPresetAllowed,
  newKey,
  asnTag,
  sourceGroups,
  sourceSuggestions,
  tagLabel,
  type DenyDraft,
  type DenyKind,
  type DenyPreset,
} from "./fw";

type Props = {
  rule?: DenyDraft | null;
  serverErrors?: Record<string, string>;
  preset?: Partial<DenyDraft> | null;
  lists?: IpList[];
} & { open?: boolean; onOpenChange?: (value: boolean) => void; onSave?: (rule: DenyDraft) => void };
export default function DenySheet({
  rule = null,
  serverErrors = {},
  preset = null,
  lists = [],
  open = false,
  onOpenChange,
  onSave,
}: Props) {
  const { t } = useTranslation();
  const blank = () => ({
    kind: "all" as DenyKind,
    name: "",
    destinations: [] as string[],
    protocol: "any" as DenyDraft["protocol"],
    ports: "",
    action: "drop" as DenyDraft["action"],
    comment: "",
    enabled: true,
  });
  const [form, updateForm] = useImmer(blank());
  const [touched, setTouched] = useState(false);
  const containers = useQuery({
    ...queries.containers(),
    enabled: open,
  });
  const networks = useQuery({
    ...queries.networks(),
    enabled: open,
  });
  const rootless = useQuery({
    ...queries.rootless(),
    enabled: open,
  });
  const [wasOpen, setWasOpen] = useState(false);
  if (wasOpen !== open) {
    setWasOpen(open);
    if (open) {
      const r = rule;
      updateForm((d) => {
        Object.assign(d, blank(), preset ?? {});
        if (r)
          Object.assign(d, {
            kind: r.kind,
            name: r.name,
            destinations: [...r.destinations],
            protocol: r.protocol,
            ports: r.ports,
            action: r.action,
            comment: r.comment,
            enabled: !r.disabled,
          });
      });
      setTouched(false);
    }
  }
  function edit(fn: (d: typeof form) => void) {
    updateForm(fn);
    if (open) setTouched(true);
  }
  const kinds = (["all", "container", "network", "user", "host"] as DenyKind[]).map((k) => ({
    value: k,
    label: t(`firewall.deny.kinds.${k}`),
  }));
  const protocols = [
    {
      value: "any" as const,
      label: t("firewall.any"),
    },
    {
      value: "tcp" as const,
      label: "TCP",
    },
    {
      value: "udp" as const,
      label: "UDP",
    },
  ];
  const actions = denyActions(form.kind).map((a) => ({
    value: a,
    label: t(`firewall.actions.${a}`),
  }));
  const only = form.action === "only";
  const destinationLabel = t(only ? "firewall.deny.onlyDestination" : "firewall.deny.destination");
  const named = ["container", "network", "user"].includes(form.kind);
  const presets = DENY_PRESETS.filter((p) => denyPresetAllowed(p, form.kind));
  const nameOptions = (() => {
    const names = () => {
      if (form.kind === "container")
        return (containers.data ?? [])
          .filter((c) => c.runtime === "docker")
          .map((c) => ({
            value: c.name,
            label: c.name,
          }));
      if (form.kind === "network") return denyNetworks(networks.data);
      if (form.kind === "user")
        return (rootless.data?.users ?? []).map((u) => ({
          value: u.name,
          label: u.name,
        }));
      return [];
    };
    return withCurrent(names(), form.name);
  })();
  const suggestions = sourceSuggestions(
    lists.filter((l) => l.id && !l.disabled),
    sourceGroups(tx),
    countryName,
  );
  const errors = denyErrors(form, tx, touched ? {} : serverErrors);
  const ready = !Object.keys(errors).length && (!named || !!form.name.trim());
  function applyPreset(p: DenyPreset) {
    edit((d) => {
      Object.assign(d, denyPreset(p));
      if (!d.comment) d.comment = t(`firewall.deny.presets.${p}`);
    });
  }
  function save() {
    if (!ready) return;
    onSave?.({
      key: rule?.key ?? newKey(),
      id: rule?.id,
      disabled: !form.enabled,
      kind: form.kind,
      name: named ? form.name.trim() : "",
      destinations: form.destinations,
      protocol: form.protocol,
      ports: form.ports.replace(/\s+/g, ""),
      action: form.action,
      comment: form.comment.trim(),
      removed: false,
    });
    onOpenChange?.(false);
  }
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent size="sm" initialFocus>
        <SheetHeader>
          <SheetTitle>
            {rule ? t("firewall.deny.editTitle") : t("firewall.deny.newTitle")}
          </SheetTitle>
          <SheetDescription>{t("firewall.rule.hint")}</SheetDescription>
        </SheetHeader>
        <SheetBody>
          <form
            id="fw-deny"
            onSubmit={(e) => {
              e.preventDefault();
              save();
            }}
            className="contents"
          >
            <SheetSection>
              <Field>
                <FieldLabel>{t("firewall.deny.target")}</FieldLabel>
                <Select
                  value={form.kind}
                  onValueChange={(v) =>
                    edit((d) => {
                      d.kind = v as DenyKind;
                      if (!denyActions(d.kind).includes(d.action)) d.action = "drop";
                    })
                  }
                >
                  <SelectTrigger aria-label={t("firewall.deny.target")}>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {kinds.map((k) => (
                      <SelectItem key={k.value} value={k.value}>
                        {k.label}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
                <FieldDescription>{t(`firewall.deny.kindHints.${form.kind}`)}</FieldDescription>
              </Field>
              {named ? (
                <Field data-invalid={!!errors.name || undefined}>
                  <FieldLabel htmlFor="deny-name">{t("firewall.deny.name")}</FieldLabel>
                  <SearchSelect
                    id="deny-name"
                    value={form.name}
                    onValueChange={(v) =>
                      edit((d) => {
                        d.name = v;
                      })
                    }
                    options={nameOptions}
                    aria-label={t("firewall.deny.name")}
                  />
                  {errors.name ? <FieldError>{errors.name}</FieldError> : null}
                </Field>
              ) : null}
              <Field>
                <FieldLabel>{t("firewall.action")}</FieldLabel>
                <div>
                  <SegmentedControl
                    value={form.action}
                    onValueChange={(v) =>
                      edit((d) => {
                        d.action = v;
                      })
                    }
                    options={actions}
                  />
                </div>
                {only ? <FieldDescription>{t("firewall.deny.onlyHint")}</FieldDescription> : null}
              </Field>
              {!only ? (
                <Field>
                  <FieldLabel>{t("firewall.deny.ready")}</FieldLabel>
                  <div className="flex flex-wrap gap-1.5">
                    {presets.map((p) => (
                      <Chip
                        key={p}
                        onClick={() => {
                          applyPreset(p);
                        }}
                      >
                        {t(`firewall.deny.presets.${p}`)}
                      </Chip>
                    ))}
                  </div>
                </Field>
              ) : null}
            </SheetSection>
            <SheetSection>
              <Field data-invalid={!!errors.destinations || undefined}>
                <FieldLabel>{destinationLabel}</FieldLabel>
                <SourceTags
                  value={form.destinations}
                  onValueChange={(v) =>
                    edit((d) => {
                      d.destinations = v;
                    })
                  }
                  aria-label={destinationLabel}
                  options={suggestions}
                  label={(s) => tagLabel(s, lists, countryName)}
                  convert={asnTag}
                  placeholder={only ? undefined : t("firewall.deny.anywhere")}
                />
                <FieldDescription>{t("firewall.deny.destinationHint")}</FieldDescription>
                {errors.destinations ? <FieldError>{errors.destinations}</FieldError> : null}
              </Field>
              <PortProtocolFields
                id="deny-ports"
                label={t("firewall.rule.ports")}
                value={form.ports}
                onChange={(v) =>
                  edit((d) => {
                    d.ports = v;
                  })
                }
                protocol={form.protocol}
                protocols={protocols}
                onProtocol={(v) =>
                  edit((d) => {
                    d.protocol = v;
                  })
                }
                error={errors.ports}
              />
            </SheetSection>
            <SheetSection>
              <CommentEnabledFields
                id="deny"
                comment={form.comment}
                onComment={(v) =>
                  edit((d) => {
                    d.comment = v;
                  })
                }
                enabled={form.enabled}
                onEnabled={(v) =>
                  updateForm((d) => {
                    d.enabled = v;
                  })
                }
                error={errors.comment}
              />
              {errors.deny ? <FieldError>{errors.deny}</FieldError> : null}
            </SheetSection>
          </form>
        </SheetBody>
        <SheetFooter>
          <FormActions form="fw-deny" disabled={!ready} onCancel={() => onOpenChange?.(false)}>
            {t("firewall.rule.toDraft")}
          </FormActions>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
