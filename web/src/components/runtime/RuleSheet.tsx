import { useTranslation } from "react-i18next";
import { useState } from "react";
import { FileCode2, SquareTerminal, Trash2 } from "lucide-react";
import type { RuntimeCustomRule, RuntimeSettings } from "@/api/gen";
import ChoiceTile, { ChoiceGroup } from "@/components/ChoiceTile";
import SegmentedControl from "@/components/SegmentedControl";
import {
  defaultSeverity,
  severities,
  type RuntimeRule,
  type Severity,
} from "@/components/runtime/runtime";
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
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  TagsInput,
  TagsInputInput,
  TagsInputItem,
  TagsInputItemDelete,
  TagsInputItemText,
} from "@/components/kit/tags-input";
import { tx } from "@/i18n";

export type RuleTarget = { builtin: RuntimeRule } | { custom: number | "new" };

type Props = {
  open: boolean;
  onOpenChange: (value: boolean) => void;
  settings: RuntimeSettings;
  target: RuleTarget | null;
  onApply: (next: RuntimeSettings) => void;
};

type Form = Required<Omit<RuntimeCustomRule, "id">> & { id?: string };

const blank: Form = {
  name: "",
  kind: "exec",
  severity: "warning",
  enabled: true,
  binaries: [],
  parents: [],
  args: "",
  prefixes: [],
  suffixes: [],
  workload: "",
};

function toForm(r: RuntimeCustomRule): Form {
  return {
    ...blank,
    ...r,
    binaries: r.binaries ?? [],
    parents: r.parents ?? [],
    prefixes: r.prefixes ?? [],
    suffixes: r.suffixes ?? [],
    args: r.args ?? "",
    workload: r.workload ?? "",
  };
}

function fromForm(f: Form): RuntimeCustomRule {
  const out: RuntimeCustomRule = {
    name: f.name.trim(),
    kind: f.kind,
    severity: f.severity,
    enabled: f.enabled,
  };
  if (f.id) out.id = f.id;
  if (f.workload.trim()) out.workload = f.workload.trim();
  if (f.kind === "exec") {
    if (f.binaries.length) out.binaries = f.binaries;
    if (f.parents.length) out.parents = f.parents;
    if (f.args.trim()) out.args = f.args.trim();
  } else {
    if (f.prefixes.length) out.prefixes = f.prefixes;
    if (f.suffixes.length) out.suffixes = f.suffixes;
  }
  return out;
}

function validateRule(f: Form): Record<string, string> {
  const e: Record<string, string> = {};
  if (!f.name.trim()) e.name = tx("runtime.custom.errName");
  const long = (vs: string[], n: number) => vs.some((v) => new TextEncoder().encode(v).length > n);
  if (f.kind === "exec") {
    if (!f.binaries.length && !f.parents.length) e.binaries = tx("runtime.custom.errExec");
    else if (long(f.binaries, 255)) e.binaries = tx("runtime.custom.errLong", { n: 255 });
    else if (long(f.parents, 255)) e.parents = tx("runtime.custom.errLong", { n: 255 });
  } else if (!f.prefixes.length && !f.suffixes.length) {
    e.prefixes = tx("runtime.custom.errWrite");
  } else if (f.prefixes.some((p) => !p.startsWith("/"))) {
    e.prefixes = tx("runtime.custom.errSlash");
  } else if (long(f.prefixes, 255)) {
    e.prefixes = tx("runtime.custom.errLong", { n: 255 });
  } else if (long(f.suffixes, 127)) {
    e.suffixes = tx("runtime.custom.errLong", { n: 127 });
  }
  return e;
}

function Tags({
  id,
  value,
  onChange,
  placeholder,
  invalid,
}: {
  id: string;
  value: string[];
  onChange: (v: string[]) => void;
  placeholder: string;
  invalid?: boolean;
}) {
  return (
    <TagsInput
      value={value}
      onValueChange={onChange}
      addOnBlur={true}
      addOnPaste={true}
      delimiter={/[\s,]+/}
      aria-invalid={invalid || undefined}
      className="font-mono text-xs"
    >
      {value.map((v) => (
        <TagsInputItem key={v} value={v}>
          <TagsInputItemText />
          <TagsInputItemDelete />
        </TagsInputItem>
      ))}
      <TagsInputInput id={id} placeholder={value.length ? "" : placeholder} />
    </TagsInput>
  );
}

export default function RuleSheet({ open, onOpenChange, settings, target, onApply }: Props) {
  const { t } = useTranslation();
  const [form, setForm] = useState<Form>(blank);
  const [sev, setSev] = useState<Severity>("warning");
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [wasOpen, setWasOpen] = useState(false);
  if (wasOpen !== open) {
    setWasOpen(open);
    if (open && target) {
      setErrors({});
      if ("builtin" in target) {
        setSev((settings.severity[target.builtin] as Severity) || defaultSeverity[target.builtin]);
      } else {
        const r = target.custom === "new" ? undefined : settings.custom[target.custom];
        setForm(r ? toForm(r) : blank);
      }
    }
  }
  const severityOptions = severities.map((s) => ({
    value: s,
    label: tx(`alerts.severity.${s}`),
  }));
  const set = <K extends keyof Form>(k: K, v: Form[K]) => {
    setForm((f) => ({ ...f, [k]: v }));
    setErrors((e) => {
      if (!e[k as string]) return e;
      const { [k as string]: _, ...rest } = e;
      return rest;
    });
  };

  function apply() {
    if (!target) return;
    if ("builtin" in target) {
      const severity = { ...settings.severity };
      if (sev === defaultSeverity[target.builtin]) delete severity[target.builtin];
      else severity[target.builtin] = sev;
      onApply({ ...settings, severity });
      onOpenChange(false);
      return;
    }
    const e = validateRule(form);
    setErrors(e);
    if (Object.keys(e).length) return;
    const rule = fromForm(form);
    const custom =
      target.custom === "new"
        ? [...settings.custom, rule]
        : settings.custom.map((r, i) => (i === target.custom ? rule : r));
    onApply({ ...settings, custom });
    onOpenChange(false);
  }

  function remove() {
    if (!target || "builtin" in target || target.custom === "new") return;
    const gone = settings.custom[target.custom];
    onApply({
      ...settings,
      custom: settings.custom.filter((_, i) => i !== target.custom),
      ignores: gone?.id ? settings.ignores.filter((ig) => ig.rule !== gone.id) : settings.ignores,
    });
    onOpenChange(false);
  }

  const builtin = target && "builtin" in target ? target.builtin : null;
  const isNew = !!target && !builtin && "custom" in target && target.custom === "new";
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent size="sm" initialFocus>
        <SheetHeader>
          <SheetTitle>
            {builtin
              ? tx(`runtime.rule.${builtin}.title`)
              : isNew
                ? t("runtime.custom.add")
                : t("runtime.custom.edit")}
          </SheetTitle>
          <SheetDescription>
            {builtin ? t("runtime.custom.builtin") : t("runtime.custom.subtitle")}
          </SheetDescription>
        </SheetHeader>
        <SheetBody>
          {builtin ? (
            <SheetSection>
              <p className="text-sm">{tx(`runtime.rule.${builtin}.hint`)}</p>
              <Field>
                <FieldLabel>{t("runtime.custom.severity")}</FieldLabel>
                <SegmentedControl options={severityOptions} value={sev} onValueChange={setSev} />
                <FieldDescription>
                  {t("runtime.custom.defaultSeverity", {
                    severity: tx(`alerts.severity.${defaultSeverity[builtin]}`),
                  })}
                </FieldDescription>
              </Field>
            </SheetSection>
          ) : (
            <>
              <SheetSection>
                <Field data-invalid={!!errors.name || undefined}>
                  <FieldLabel htmlFor="custom-name">{t("runtime.custom.name")}</FieldLabel>
                  <Input
                    id="custom-name"
                    value={form.name}
                    maxLength={80}
                    aria-invalid={!!errors.name || undefined}
                    onChange={(e) => set("name", e.target.value)}
                    placeholder={t("runtime.custom.namePlaceholder")}
                  />
                  {errors.name ? <FieldError>{errors.name}</FieldError> : null}
                </Field>
                <ChoiceGroup
                  value={form.kind}
                  onValueChange={(v) => {
                    set("kind", v);
                    setErrors({});
                  }}
                  className="sm:grid-cols-2"
                >
                  <ChoiceTile
                    value="exec"
                    icon={SquareTerminal}
                    label={t("runtime.custom.exec")}
                    sub={t("runtime.custom.execHint")}
                  />
                  <ChoiceTile
                    value="write"
                    icon={FileCode2}
                    label={t("runtime.custom.write")}
                    sub={t("runtime.custom.writeHint")}
                  />
                </ChoiceGroup>
              </SheetSection>
              <SheetSection>
                {form.kind === "exec" ? (
                  <>
                    <Field data-invalid={!!errors.binaries || undefined}>
                      <FieldLabel htmlFor="custom-binaries">
                        {t("runtime.custom.binaries")}
                      </FieldLabel>
                      <Tags
                        id="custom-binaries"
                        value={form.binaries}
                        onChange={(v) => set("binaries", v)}
                        placeholder="curl /usr/bin/wget"
                        invalid={!!errors.binaries}
                      />
                      {errors.binaries ? (
                        <FieldError>{errors.binaries}</FieldError>
                      ) : (
                        <FieldDescription>{t("runtime.custom.binariesHint")}</FieldDescription>
                      )}
                    </Field>
                    <Field data-invalid={!!errors.parents || undefined}>
                      <FieldLabel htmlFor="custom-parents">
                        {t("runtime.custom.parents")}
                      </FieldLabel>
                      <Tags
                        id="custom-parents"
                        value={form.parents}
                        onChange={(v) => set("parents", v)}
                        placeholder="node php-fpm8.3"
                        invalid={!!errors.parents}
                      />
                      {errors.parents ? (
                        <FieldError>{errors.parents}</FieldError>
                      ) : (
                        <FieldDescription>{t("runtime.custom.parentsHint")}</FieldDescription>
                      )}
                    </Field>
                    <Field>
                      <FieldLabel htmlFor="custom-args">{t("runtime.custom.args")}</FieldLabel>
                      <Input
                        id="custom-args"
                        className="font-mono"
                        value={form.args}
                        maxLength={200}
                        onChange={(e) => set("args", e.target.value)}
                        placeholder="--upload-file"
                      />
                    </Field>
                  </>
                ) : (
                  <>
                    <Field data-invalid={!!errors.prefixes || undefined}>
                      <FieldLabel htmlFor="custom-prefixes">
                        {t("runtime.custom.prefixes")}
                      </FieldLabel>
                      <Tags
                        id="custom-prefixes"
                        value={form.prefixes}
                        onChange={(v) => set("prefixes", v)}
                        placeholder="/etc/nginx/ /app/config/"
                        invalid={!!errors.prefixes}
                      />
                      {errors.prefixes ? (
                        <FieldError>{errors.prefixes}</FieldError>
                      ) : (
                        <FieldDescription>{t("runtime.custom.prefixesHint")}</FieldDescription>
                      )}
                    </Field>
                    <Field data-invalid={!!errors.suffixes || undefined}>
                      <FieldLabel htmlFor="custom-suffixes">
                        {t("runtime.custom.suffixes")}
                      </FieldLabel>
                      <Tags
                        id="custom-suffixes"
                        value={form.suffixes}
                        onChange={(v) => set("suffixes", v)}
                        placeholder=".env .htaccess"
                        invalid={!!errors.suffixes}
                      />
                      {errors.suffixes ? (
                        <FieldError>{errors.suffixes}</FieldError>
                      ) : (
                        <FieldDescription>{t("runtime.custom.suffixesHint")}</FieldDescription>
                      )}
                    </Field>
                  </>
                )}
                <Field>
                  <FieldLabel htmlFor="custom-workload">{t("runtime.custom.workload")}</FieldLabel>
                  <Input
                    id="custom-workload"
                    className="font-mono"
                    value={form.workload}
                    maxLength={200}
                    onChange={(e) => set("workload", e.target.value)}
                    placeholder="container:web"
                  />
                  <FieldDescription>{t("runtime.custom.workloadHint")}</FieldDescription>
                </Field>
                <Field>
                  <FieldLabel>{t("runtime.custom.severity")}</FieldLabel>
                  <SegmentedControl
                    options={severityOptions}
                    value={form.severity}
                    onValueChange={(v) => set("severity", v)}
                  />
                </Field>
              </SheetSection>
            </>
          )}
        </SheetBody>
        <SheetFooter>
          {!builtin && !isNew ? (
            <Button variant="destructive" className="mr-auto" onClick={remove}>
              <Trash2 />
              {t("common.delete")}
            </Button>
          ) : null}
          <Button variant="outline" onClick={() => onOpenChange(false)}>
            {t("common.cancel")}
          </Button>
          <Button onClick={apply}>{t("runtime.custom.apply")}</Button>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
