import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import FormActions from "@/components/FormActions";
import { useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { addFirewallEntry } from "@/api/gen";
import SegmentedControl from "@/components/SegmentedControl";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/kit/dialog";
import { Field, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { notifySuccess } from "@/composables/feedback";
import { useSubmit } from "@/composables/submit";
import { withSudo } from "@/composables/sudo";
import { tx } from "@/i18n";
import { fwTtls } from "./fw";

type FwSet = "blocklist" | "allowlist";
type Props = { open?: boolean; onOpenChange?: (value: boolean) => void };
export default function AddressDialog({ open = false, onOpenChange }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const [form, updateForm] = useImmer({
    set: "blocklist" as FwSet,
    cidr: "",
    comment: "",
    ttl: 86400,
  });
  const { busy, errors, message, run, clear } = useSubmit({ known: ["cidr", "comment"] });
  const sets = [
    {
      value: "blocklist" as FwSet,
      label: t("firewall.sets.blockChoice"),
    },
    {
      value: "allowlist" as FwSet,
      label: t("firewall.sets.allowChoice"),
    },
  ];
  const ttls = fwTtls(tx);
  const [wasOpen, setWasOpen] = useState(open);
  if (wasOpen !== open) {
    setWasOpen(open);
    if (open) {
      updateForm((d) => {
        Object.assign(d, { set: "blocklist", cidr: "", comment: "", ttl: 86400 });
      });
      clear();
    }
  }
  function save() {
    const cidr = form.cidr.trim();
    return run(async () => {
      await withSudo(() =>
        addFirewallEntry({
          path: {
            set: form.set,
          },
          body: {
            cidr,
            comment: form.comment.trim() || undefined,
            ttl: form.ttl || undefined,
          },
        }),
      );
      notifySuccess(
        t(`firewall.sets.${form.set}Added`, {
          cidr,
        }),
      );
      onOpenChange?.(false);
      await qc.invalidateQueries({
        queryKey: ["firewall-entries", form.set],
      });
      await qc.invalidateQueries({
        queryKey: ["firewall-exposure"],
      });
    });
  }
  const cidrError = errors.cidr || message;
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-[480px]">
        <DialogHeader>
          <DialogTitle>{t("firewall.sets.addTitle")}</DialogTitle>
          <DialogDescription>{t("firewall.sets.addHint")}</DialogDescription>
        </DialogHeader>
        <form
          id="fw-address"
          onSubmit={(e) => {
            e.preventDefault();
            void save();
          }}
        >
          <FieldGroup className="gap-4">
            <Field>
              <FieldLabel>{t("firewall.sets.list")}</FieldLabel>
              <SegmentedControl
                value={form.set}
                onValueChange={(v) =>
                  updateForm((d) => {
                    d.set = v;
                    d.ttl = v === "blocklist" ? 86400 : 0;
                  })
                }
                options={sets}
                full
              />
            </Field>
            <Field data-invalid={!!cidrError || undefined}>
              <FieldLabel htmlFor="fw-address-cidr">{t("firewall.sets.cols.address")}</FieldLabel>
              <Input
                className="font-mono"
                id="fw-address-cidr"
                value={form.cidr}
                onChange={(e) =>
                  updateForm((d) => {
                    d.cidr = e.target.value;
                  })
                }
                required
                placeholder={t("firewall.sets.cidrPlaceholder")}
                autoComplete="off"
                spellCheck="false"
              />
              {cidrError ? <FieldError>{cidrError}</FieldError> : null}
            </Field>
            <Field>
              <FieldLabel>{t("firewall.sets.term")}</FieldLabel>
              <SegmentedControl
                value={form.ttl}
                onValueChange={(v) =>
                  updateForm((d) => {
                    d.ttl = v;
                  })
                }
                options={ttls}
                full
              />
            </Field>
            <Field data-invalid={!!errors.comment || undefined}>
              <FieldLabel htmlFor="fw-address-comment">{t("firewall.sets.cols.reason")}</FieldLabel>
              <Input
                id="fw-address-comment"
                value={form.comment}
                onChange={(e) =>
                  updateForm((d) => {
                    d.comment = e.target.value;
                  })
                }
                maxLength={128}
              />
              {errors.comment ? <FieldError>{errors.comment}</FieldError> : null}
            </Field>
          </FieldGroup>
        </form>
        <DialogFooter>
          <FormActions
            form="fw-address"
            busy={busy}
            disabled={!form.cidr.trim()}
            onCancel={() => onOpenChange?.(false)}
          >
            {form.set === "blocklist"
              ? t("firewall.sets.blocklistAdd")
              : t("firewall.sets.allowlistAdd")}
          </FormActions>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
