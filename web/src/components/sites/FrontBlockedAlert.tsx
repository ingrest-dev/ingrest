import type { ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { TriangleAlert } from "lucide-react";
import type { SiteFrontBlock } from "@/api/gen";
import { Alert, AlertDescription, AlertTitle } from "@/components/kit/alert";

type Props = { block?: SiteFrontBlock; children?: ReactNode };

export default function FrontBlockedAlert({ block, children }: Props) {
  const { t } = useTranslation();
  if (!block) return null;
  return (
    <Alert variant="warning">
      <TriangleAlert />
      <AlertTitle>{t("sites.conf.frontBlocked")}</AlertTitle>
      <AlertDescription>
        {block.location
          ? t("sites.conf.frontBlockedHint", { location: block.location, line: block.line ?? 0 })
          : t("sites.conf.frontBlockedNone")}
      </AlertDescription>
      {children}
    </Alert>
  );
}
