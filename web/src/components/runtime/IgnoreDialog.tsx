import { useTranslation } from "react-i18next";
import { useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { updateRuntimeSettings, type RuntimeCustomRule, type RuntimeIgnore } from "@/api/gen";
import { isBuiltin, runtimeRules } from "@/components/runtime/runtime";
import { ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/kit/dialog";
import { Field, FieldDescription, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import { Spinner } from "@/components/kit/spinner";
import { describeError, notifySuccess } from "@/composables/feedback";
import { tx } from "@/i18n";
import { queries } from "@/queries";

type Form = {
  rule: string;
  workload: string;
  binary: string;
  parent?: string;
  path: string;
  name?: string;
};

type Props = {
  open: boolean;
  onOpenChange?: (value: boolean) => void;
  initial?: Form;
  onAdd?: (ignore: RuntimeIgnore) => void;
  custom?: RuntimeCustomRule[];
};

const empty: Form = { rule: "", workload: "", binary: "", parent: "", path: "" };

export default function IgnoreDialog({
  open,
  onOpenChange,
  initial = empty,
  onAdd,
  custom = [],
}: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const [form, setForm] = useState<Form>(initial);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [wasOpen, setWasOpen] = useState(false);
  if (wasOpen !== open) {
    setWasOpen(open);
    if (open) {
      setForm(initial);
      setError("");
    }
  }
  const set = (k: keyof Form) => (v: string) => setForm((f) => ({ ...f, [k]: v }));
  const valid = !!(
    form.workload.trim() ||
    form.binary.trim() ||
    form.parent?.trim() ||
    form.path.trim()
  );
  async function save() {
    const ignore: RuntimeIgnore = {
      rule: form.rule || undefined,
      workload: form.workload.trim() || undefined,
      binary: form.binary.trim() || undefined,
      parent: form.parent?.trim() || undefined,
      path: form.path.trim() || undefined,
    };
    if (onAdd) {
      onAdd(ignore);
      onOpenChange?.(false);
      return;
    }
    setBusy(true);
    setError("");
    try {
      const current = await qc.fetchQuery({ ...queries.runtimeSettings(), staleTime: 0 });
      await updateRuntimeSettings({
        body: { ...current, ignores: [...current.ignores, ignore] },
      });
      onOpenChange?.(false);
      notifySuccess(t("runtime.ignore.saved"));
      void qc.invalidateQueries({ queryKey: ["runtime"] });
    } catch (err) {
      setError(describeError(err));
    } finally {
      setBusy(false);
    }
  }
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-[520px]">
        <DialogHeader>
          <DialogTitle>{t("runtime.ignore.title")}</DialogTitle>
          <DialogDescription>{t("runtime.ignore.subtitle")}</DialogDescription>
        </DialogHeader>
        <form
          id="runtime-ignore"
          onSubmit={(e) => {
            e.preventDefault();
            if (valid && !busy) void save();
          }}
        >
          <FieldGroup>
            <Field>
              <FieldLabel htmlFor="ignore-rule">{t("runtime.ignore.rule")}</FieldLabel>
              <Select
                value={form.rule || "any"}
                onValueChange={(v) => set("rule")(v === "any" ? "" : String(v))}
              >
                <SelectTrigger id="ignore-rule">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="any">{t("runtime.ignore.anyRule")}</SelectItem>
                  {runtimeRules.map((r) => (
                    <SelectItem key={r} value={r}>
                      {tx(`runtime.rule.${r}.title`)}
                    </SelectItem>
                  ))}
                  {custom
                    .filter((r) => r.id)
                    .map((r) => (
                      <SelectItem key={r.id} value={r.id!}>
                        {r.name}
                      </SelectItem>
                    ))}
                  {initial.rule &&
                  !isBuiltin(initial.rule) &&
                  !custom.some((r) => r.id === initial.rule) ? (
                    <SelectItem value={initial.rule}>{initial.name || initial.rule}</SelectItem>
                  ) : null}
                </SelectContent>
              </Select>
            </Field>
            <Field>
              <FieldLabel htmlFor="ignore-workload">{t("runtime.col.workload")}</FieldLabel>
              <Input
                id="ignore-workload"
                className="font-mono"
                value={form.workload}
                placeholder="container:web"
                onChange={(e) => set("workload")(e.target.value)}
              />
            </Field>
            <Field>
              <FieldLabel htmlFor="ignore-binary">{t("runtime.binary")}</FieldLabel>
              <Input
                id="ignore-binary"
                className="font-mono"
                value={form.binary}
                placeholder="php-fpm8.3"
                onChange={(e) => set("binary")(e.target.value)}
              />
            </Field>
            <Field>
              <FieldLabel htmlFor="ignore-parent">{t("runtime.ignore.parent")}</FieldLabel>
              <Input
                id="ignore-parent"
                className="font-mono"
                value={form.parent ?? ""}
                placeholder="networkd-dispatcher"
                onChange={(e) => set("parent")(e.target.value)}
              />
            </Field>
            <Field>
              <FieldLabel htmlFor="ignore-path">{t("runtime.ignore.path")}</FieldLabel>
              <Input
                id="ignore-path"
                className="font-mono"
                value={form.path}
                placeholder="/app/cache/"
                onChange={(e) => set("path")(e.target.value)}
              />
              <FieldDescription>{t("runtime.ignore.pathHint")}</FieldDescription>
            </Field>
          </FieldGroup>
        </form>
        {error ? <ErrorAlert>{error}</ErrorAlert> : null}
        <DialogFooter>
          <Button variant="ghost" onClick={() => onOpenChange?.(false)}>
            {t("common.cancel")}
          </Button>
          <Button type="submit" form="runtime-ignore" disabled={!valid || busy}>
            {busy ? <Spinner /> : null}
            {t("runtime.ignore.save")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
