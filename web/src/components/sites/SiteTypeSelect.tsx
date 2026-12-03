import { useState } from "react";
import { useTranslation } from "react-i18next";
import { tx } from "@/i18n";
import { Dynamic } from "@/lib/dynamic";
import ConfirmDialog from "@/components/ConfirmDialog";
import { retype, useSiteEditor, type Section, type SiteDraft } from "@/components/sites/editor";
import { siteTypes, typeIcons } from "@/components/sites/site";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";

export default function SiteTypeSelect() {
  const { t } = useTranslation();
  const { site, draft, setDraft } = useSiteEditor();
  const type = draft.type;
  const [pending, setPending] = useState<{ to: SiteDraft["type"]; dropped: Section[] } | null>(
    null,
  );
  function setType(to: SiteDraft["type"]) {
    setDraft((d) => ({ ...d, spec: retype(d.spec, to).spec, type: to }));
    setPending(null);
  }
  function askType(to: SiteDraft["type"]) {
    if (to === type) return;
    const { dropped } = retype(draft.spec, to);
    if (dropped.length || to === "stream") setPending({ to, dropped });
    else setType(to);
  }
  return (
    <>
      <Select value={type} onValueChange={(v) => askType(v as SiteDraft["type"])}>
        <SelectTrigger aria-label={t("sites.backend.type")}>
          <SelectValue />
        </SelectTrigger>
        <SelectContent align="end">
          {siteTypes.map((ty) => (
            <SelectItem
              key={ty}
              value={ty}
              hint={ty === site.type ? t("sites.backend.current") : undefined}
            >
              <Dynamic is={typeIcons[ty]} />
              {t(`sites.types.${ty}`)}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
      <ConfirmDialog
        open={!!pending}
        onOpenChange={(v) => {
          if (!v) setPending(null);
        }}
        title={t("sites.backend.retypeTitle", {
          type: pending ? tx(`sites.types.${pending.to}`) : "",
        })}
        message={t("sites.backend.retypeHint")}
        items={pending?.dropped.map((d) => ({ text: tx(`sites.sections.${d}`) }))}
        destructive={!!pending?.dropped.length}
        action={t("sites.backend.retype")}
        onConfirm={() => {
          if (pending) setType(pending.to);
        }}
      >
        {pending?.to === "stream" && (
          <p className="text-muted-foreground text-sm">{t("sites.backend.retypeStream")}</p>
        )}
      </ConfirmDialog>
    </>
  );
}
