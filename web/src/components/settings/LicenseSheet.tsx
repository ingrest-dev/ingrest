import { useTranslation } from "react-i18next";
import type { NoticeComponent } from "@/api/gen";
import CodeView from "@/components/CodeView";
import { Badge } from "@/components/kit/badge";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody, SheetSection } from "@/components/kit/sheet-layout";

type Props = {
  component: NoticeComponent | null;
  texts?: Record<string, string>;
  open?: boolean;
  onOpenChange?: (value: boolean) => void;
};
export default function LicenseSheet({ component: c, texts, open = false, onOpenChange }: Props) {
  const { t } = useTranslation();
  const notice = c?.notice ? texts?.[c.notice] : undefined;
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent size="lg">
        <SheetHeader>
          <div className="flex flex-wrap items-center gap-2">
            <SheetTitle className="min-w-0 font-mono break-all">{c?.name}</SheetTitle>
            {c ? (
              <Badge variant="outline" className="font-mono">
                {c.spdx}
              </Badge>
            ) : null}
          </div>
          <SheetDescription className="font-mono text-xs">{c?.version}</SheetDescription>
        </SheetHeader>
        <SheetBody>
          <SheetSection title={t("settings.about.licenseText")} className="gap-3">
            <CodeView
              text={(c && texts?.[c.license]) ?? ""}
              empty={t("settings.about.noText")}
              lineNumbers={false}
              wrap
              maxHeight="none"
            />
          </SheetSection>
          {notice ? (
            <SheetSection title={t("settings.about.notice")} className="gap-3">
              <CodeView text={notice} lineNumbers={false} wrap maxHeight="none" />
            </SheetSection>
          ) : null}
        </SheetBody>
      </SheetContent>
    </Sheet>
  );
}
