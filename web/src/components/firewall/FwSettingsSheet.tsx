import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import { useState } from "react";
import type { Port } from "@/api/gen";
import SegmentedControl from "@/components/SegmentedControl";
import { Badge } from "@/components/kit/badge";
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
import { Field, FieldContent, FieldDescription, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { Alert, AlertDescription } from "@/components/kit/alert";
import { CircleAlert } from "lucide-react";
import type { FwSettings } from "./fw";

type Props = {
  settings: FwSettings;
  essentials: Port[];
  dropLogError?: string;
} & {
  open?: boolean;
  onOpenChange?: (value: boolean) => void;
  onSave?: (settings: FwSettings) => void;
};
export default function FwSettingsSheet({
  settings,
  essentials,
  dropLogError,
  open = false,
  onOpenChange,
  onSave,
}: Props) {
  const { t } = useTranslation();
  const [form, updateForm] = useImmer<FwSettings>({
    ...settings,
  });
  const [wasOpen, setWasOpen] = useState(open);
  if (wasOpen !== open) {
    setWasOpen(open);
    if (open)
      updateForm((d) => {
        Object.assign(d, settings);
      });
  }
  const policies = [
    {
      value: "drop" as const,
      label: t("firewall.policies.drop"),
    },
    {
      value: "accept" as const,
      label: t("firewall.policies.accept"),
    },
  ];
  const toggles = [
    {
      key: "enabled" as const,
      label: t("firewall.enabled"),
      hint: t("firewall.enabledHint"),
    },
    {
      key: "allow_ping" as const,
      label: t("firewall.allowPing"),
      hint: t("firewall.allowPingHint"),
    },
    {
      key: "containers" as const,
      label: t("firewall.containers"),
      hint: t("firewall.containersHint"),
    },
    {
      key: "drop_log" as const,
      label: t("firewall.dropLog"),
      hint: t("firewall.dropLogHint"),
    },
  ];
  function save() {
    onSave?.({
      ...form,
      ssh_rate: Math.min(1000, Math.max(0, Number(form.ssh_rate) || 0)),
    });
    onOpenChange?.(false);
  }
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent>
        <SheetHeader>
          <SheetTitle>{t("firewall.settings")}</SheetTitle>
          <SheetDescription>{t("firewall.settingsHint")}</SheetDescription>
        </SheetHeader>
        <SheetBody>
          <form
            id="fw-settings"
            onSubmit={(e) => {
              e.preventDefault();
              save();
            }}
            className="contents"
          >
            <SheetSection>
              {toggles.map((x) => (
                <Field key={x.key} orientation="horizontal">
                  <FieldContent>
                    <FieldLabel htmlFor={`fw-${x.key}`}>{x.label}</FieldLabel>
                    <FieldDescription className="text-pretty">{x.hint}</FieldDescription>
                  </FieldContent>
                  <Switch
                    id={`fw-${x.key}`}
                    checked={form[x.key] ?? false}
                    onCheckedChange={(v) =>
                      updateForm((d) => {
                        d[x.key] = v;
                      })
                    }
                  />
                </Field>
              ))}
              {dropLogError && form.drop_log && (
                <Alert variant="warning">
                  <CircleAlert />
                  <AlertDescription>
                    {t("firewall.dropLogError", { error: dropLogError })}
                  </AlertDescription>
                </Alert>
              )}
            </SheetSection>
            <SheetSection
              title={t("firewall.policy")}
              description={t(`firewall.policyHints.${form.policy}`)}
            >
              <div>
                <SegmentedControl
                  value={form.policy}
                  onValueChange={(v) =>
                    updateForm((d) => {
                      d.policy = v;
                    })
                  }
                  options={policies}
                />
              </div>
            </SheetSection>
            <SheetSection title={t("firewall.sshRate")} description={t("firewall.sshRateHint")}>
              <Input
                id="fw-rate"
                value={form.ssh_rate}
                onChange={(e) =>
                  updateForm((d) => {
                    d.ssh_rate = Number(e.target.value);
                  })
                }
                type="number"
                min={0}
                max={1000}
                aria-label={t("firewall.sshRate")}
                className="max-w-32"
              />
            </SheetSection>
            <SheetSection
              title={t("firewall.essentials")}
              description={t("firewall.essentialsNote")}
            >
              <div className="flex flex-wrap gap-1.5">
                {essentials.map((p) => (
                  <Badge key={`${p.protocol}${p.port}`} variant="secondary" className="font-mono">
                    {p.port}/{p.protocol}
                    <span className="text-muted-foreground font-sans">
                      {"· "}
                      {p.reason}
                    </span>
                  </Badge>
                ))}
              </div>
            </SheetSection>
          </form>
        </SheetBody>
        <SheetFooter>
          <Button
            variant="outline"
            onClick={() => {
              onOpenChange?.(false);
            }}
          >
            {t("common.cancel")}
          </Button>
          <Button type="submit" form="fw-settings">
            {t("firewall.rule.toDraft")}
          </Button>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
