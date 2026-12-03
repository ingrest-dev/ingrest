import { useTranslation } from "react-i18next";
import FormActions from "@/components/FormActions";
import { CommentEnabledFields, PortProtocolFields } from "./RuleFields";
import { useImmer } from "use-immer";
import { useState } from "react";
import { tx } from "@/i18n";
import { cn } from "@/lib/utils";
import SegmentedControl from "@/components/SegmentedControl";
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
import { forwardErrors, newKey, type ForwardDraft } from "./fw";

type Props = {
  forward?: ForwardDraft | null;
  serverErrors?: Record<string, string>;
} & {
  open?: boolean;
  onOpenChange?: (value: boolean) => void;
  onSave?: (forward: ForwardDraft) => void;
};
export default function ForwardSheet({
  forward = null,
  serverErrors = {},
  open = false,
  onOpenChange,
  onSave,
}: Props) {
  const { t } = useTranslation();
  const [form, updateForm] = useImmer({
    protocol: "tcp" as ForwardDraft["protocol"],
    port: undefined as number | undefined,
    remote: false,
    targetAddr: "",
    targetPort: undefined as number | undefined,
    iface: "",
    comment: "",
    enabled: true,
  });
  const [touched, setTouched] = useState(false);
  const [wasOpen, setWasOpen] = useState(false);
  if (wasOpen !== open) {
    setWasOpen(open);
    if (open) {
      const f = forward;
      updateForm((d) => {
        Object.assign(d, {
          protocol: f?.protocol ?? "tcp",
          port: f?.port,
          remote: !!f?.targetAddr,
          targetAddr: f?.targetAddr ?? "",
          targetPort: f?.targetPort,
          iface: f?.iface ?? "",
          comment: f?.comment ?? "",
          enabled: !f?.disabled,
        });
      });
      setTouched(false);
    }
  }
  function edit(fn: (d: typeof form) => void) {
    updateForm(fn);
    if (open) setTouched(true);
  }
  const protocols = [
    {
      value: "tcp" as const,
      label: "TCP",
    },
    {
      value: "udp" as const,
      label: "UDP",
    },
  ];
  const targets = [
    {
      value: "local",
      label: t("firewall.forward.local"),
    },
    {
      value: "remote",
      label: t("firewall.forward.remote"),
    },
  ];
  const targetKind = form.remote ? "remote" : "local";
  const setTargetKind = (v: string) => {
    edit((d) => {
      d.remote = v === "remote";
    });
  };
  const errors = forwardErrors(form, tx, touched ? {} : serverErrors);
  const ready =
    !Object.keys(errors).length &&
    !!form.port &&
    !!form.targetPort &&
    (!form.remote || !!form.targetAddr.trim());
  function save() {
    if (!ready) return;
    onSave?.({
      key: forward?.key ?? newKey(),
      id: forward?.id,
      disabled: !form.enabled,
      protocol: form.protocol,
      port: form.port,
      iface: form.iface.trim(),
      targetAddr: form.remote ? form.targetAddr.trim() : "",
      targetPort: form.targetPort,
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
            {forward ? t("firewall.forward.editTitle") : t("firewall.forward.newTitle")}
          </SheetTitle>
          <SheetDescription>{t("firewall.rule.hint")}</SheetDescription>
        </SheetHeader>
        <SheetBody>
          <form
            id="fw-forward"
            onSubmit={(e) => {
              e.preventDefault();
              save();
            }}
            className="contents"
          >
            <SheetSection>
              <PortProtocolFields
                id="fwd-port"
                label={t("firewall.forward.port")}
                value={form.port?.toString() ?? ""}
                onChange={(v) =>
                  edit((d) => {
                    d.port = v === "" ? undefined : Number(v);
                  })
                }
                protocol={form.protocol}
                protocols={protocols}
                onProtocol={(v) =>
                  edit((d) => {
                    d.protocol = v;
                  })
                }
                error={errors.port}
                input={{ type: "number", min: 1, max: 65535 }}
              />
              <Field>
                <FieldLabel>{t("firewall.forward.target")}</FieldLabel>
                <div>
                  <SegmentedControl
                    value={targetKind}
                    onValueChange={setTargetKind}
                    options={targets}
                  />
                </div>
                <FieldDescription>
                  {form.remote ? t("firewall.forward.remoteHint") : t("firewall.forward.localHint")}
                </FieldDescription>
              </Field>
              <div
                className={cn([
                  "grid gap-3",
                  form.remote ? "grid-cols-[minmax(0,1fr)_7.5rem]" : "grid-cols-[7.5rem]",
                ])}
              >
                {form.remote ? (
                  <Field data-invalid={!!errors.target_addr || undefined}>
                    <FieldLabel htmlFor="fwd-addr">{t("firewall.forward.address")}</FieldLabel>
                    <Input
                      className="font-mono"
                      id="fwd-addr"
                      value={form.targetAddr}
                      onChange={(e) =>
                        edit((d) => {
                          d.targetAddr = e.target.value;
                        })
                      }
                      placeholder="10.0.0.5"
                      aria-invalid={!!errors.target_addr}
                    />
                  </Field>
                ) : null}
                <Field data-invalid={!!errors.target_port || undefined}>
                  <FieldLabel htmlFor="fwd-target-port">
                    {t("firewall.forward.targetPort")}
                  </FieldLabel>
                  <Input
                    className="font-mono"
                    id="fwd-target-port"
                    value={form.targetPort ?? ""}
                    onChange={(e) =>
                      edit((d) => {
                        d.targetPort = e.target.value === "" ? undefined : Number(e.target.value);
                      })
                    }
                    type="number"
                    min={1}
                    max={65535}
                    aria-invalid={!!errors.target_port}
                  />
                </Field>
              </div>
              {errors.target_addr ? (
                <FieldError className="-mt-2">{errors.target_addr}</FieldError>
              ) : null}
              {errors.target_port ? (
                <FieldError className="-mt-2">{errors.target_port}</FieldError>
              ) : null}
              <Field data-invalid={!!errors.interface || undefined}>
                <FieldLabel htmlFor="fwd-iface">{t("firewall.rule.iface")}</FieldLabel>
                <Input
                  className="font-mono"
                  id="fwd-iface"
                  value={form.iface}
                  onChange={(e) =>
                    edit((d) => {
                      d.iface = e.target.value;
                    })
                  }
                  maxLength={15}
                  placeholder={t("firewall.rule.ifaceAny")}
                />
                {errors.interface ? <FieldError>{errors.interface}</FieldError> : null}
              </Field>
            </SheetSection>
            <SheetSection>
              <CommentEnabledFields
                id="fwd"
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
              {errors.forward ? <FieldError>{errors.forward}</FieldError> : null}
            </SheetSection>
          </form>
        </SheetBody>
        <SheetFooter>
          <FormActions form="fw-forward" disabled={!ready} onCancel={() => onOpenChange?.(false)}>
            {t("firewall.rule.toDraft")}
          </FormActions>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
