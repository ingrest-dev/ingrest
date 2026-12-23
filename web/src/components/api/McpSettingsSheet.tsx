import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { updateMcpSettings, type McpSettings } from "@/api/gen";
import SegmentedControl from "@/components/SegmentedControl";
import SettingRow from "@/components/SettingRow";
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
import { Spinner } from "@/components/kit/spinner";
import { Switch } from "@/components/ui/switch";
import { notifyError, notifySuccess } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import { tx } from "@/i18n";
import { queries } from "@/queries";

type Key = "enabled" | "read_only" | "audit_args";
type Approval = "off" | "window" | "call";
type Profile = NonNullable<McpSettings["profile"]>;
const approvalOf = (s: McpSettings): Approval =>
  s.confirm ? (s.window ? "window" : "call") : "off";
type Props = { open: boolean; onOpenChange?: (value: boolean) => void };
export default function McpSettingsSheet({ open, onOpenChange }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const settings = useQuery(queries.mcpSettings());
  const [form, updateForm] = useImmer<McpSettings | undefined>(undefined);
  const [saving, setSaving] = useState(false);
  const rows: {
    key: Key;
    label: string;
  }[] = [
    {
      key: "enabled",
      label: "enabled",
    },
    {
      key: "read_only",
      label: "readOnly",
    },
    {
      key: "audit_args",
      label: "audit",
    },
  ];
  const [prevOpen, setPrevOpen] = useState(open);
  if (open !== prevOpen) {
    setPrevOpen(open);
    if (open && settings.data) updateForm({ ...settings.data });
  }
  if (settings.data && !form) updateForm({ ...settings.data });
  const dirty = (() => {
    const a = settings.data;
    const b = form;
    return (
      !!a &&
      !!b &&
      (rows.some((r) => a[r.key] !== b[r.key]) ||
        a.profile !== b.profile ||
        approvalOf(a) !== approvalOf(b))
    );
  })();
  async function save() {
    if (!form) return;
    setSaving(true);
    try {
      const { data } = await withSudo(() =>
        updateMcpSettings({
          body: form,
        }),
      );
      qc.setQueryData(queries.mcpSettings().queryKey, data);
      notifySuccess(t("apiPage.mcp.switches.saved"));
      onOpenChange?.(false);
    } catch (err) {
      notifyError(err);
    } finally {
      setSaving(false);
    }
  }
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent>
        <SheetHeader>
          <SheetTitle>{t("apiPage.mcp.settingsTitle")}</SheetTitle>
          <SheetDescription>{t("apiPage.mcp.settingsHint")}</SheetDescription>
        </SheetHeader>
        <SheetBody>
          {form ? (
            <SheetSection>
              <div className="-my-3.5 divide-y">
                {rows.map((r) => (
                  <SettingRow
                    key={r.key}
                    label={tx(`apiPage.mcp.switches.${r.label}`)}
                    hint={tx(`apiPage.mcp.switches.${r.label}Hint`)}
                    htmlFor={`mcp-${r.key}`}
                    className="px-0"
                  >
                    <Switch
                      id={`mcp-${r.key}`}
                      checked={form[r.key]}
                      onCheckedChange={(v) =>
                        updateForm((d) => {
                          if (d) d[r.key] = v;
                        })
                      }
                      disabled={r.key !== "enabled" && !form.enabled}
                    />
                  </SettingRow>
                ))}
                <SettingRow
                  label={t("apiPage.mcp.switches.confirm")}
                  hint={t(`apiPage.mcp.switches.confirmHints.${approvalOf(form)}`)}
                  className="px-0"
                >
                  <SegmentedControl<Approval>
                    value={approvalOf(form)}
                    disabled={!form.enabled}
                    onValueChange={(v) =>
                      updateForm((d) => {
                        if (!d) return;
                        d.confirm = v !== "off";
                        d.window = v === "window";
                      })
                    }
                    options={[
                      { value: "off", label: t("apiPage.mcp.switches.confirmOff") },
                      { value: "window", label: t("apiPage.mcp.switches.confirmWindow") },
                      { value: "call", label: t("apiPage.mcp.switches.confirmCall") },
                    ]}
                  />
                </SettingRow>
                <SettingRow
                  label={t("apiPage.mcp.switches.profile")}
                  hint={t("apiPage.mcp.switches.profileHint")}
                  className="px-0"
                >
                  <SegmentedControl<Profile>
                    value={form.profile ?? "compact"}
                    disabled={!form.enabled}
                    onValueChange={(v) =>
                      updateForm((d) => {
                        if (d) d.profile = v;
                      })
                    }
                    options={[
                      { value: "compact", label: t("apiPage.mcp.switches.compact") },
                      { value: "full", label: t("apiPage.mcp.switches.full") },
                    ]}
                  />
                </SettingRow>
              </div>
            </SheetSection>
          ) : null}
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
          <Button disabled={!dirty || saving} onClick={save}>
            {saving ? <Spinner /> : null}
            {t("common.save")}
          </Button>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
