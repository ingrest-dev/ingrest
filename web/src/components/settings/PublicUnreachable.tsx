import { useTranslation } from "react-i18next";
import { TriangleAlert } from "lucide-react";
import { Alert, AlertAction, AlertDescription, AlertTitle } from "@/components/kit/alert";
import { LinkButton } from "@/components/kit/link-button";
import { LOCAL_NODE, useNode } from "@/composables/node";

type Props = { link?: boolean };
export default function PublicUnreachable({ link = true }: Props) {
  const { t } = useTranslation();
  const local = useNode() === LOCAL_NODE;
  return (
    <Alert variant="warning" data-slot="public-unreachable">
      <TriangleAlert />
      <AlertTitle>{t("settings.public.noAddress")}</AlertTitle>
      <AlertDescription className="text-pretty">
        {t("settings.public.noAddressHint")}
      </AlertDescription>
      {link && local && (
        <AlertAction>
          <LinkButton variant="outline" to="/settings#panel">
            {t("settings.public.openSettings")}
          </LinkButton>
        </AlertAction>
      )}
    </Alert>
  );
}
