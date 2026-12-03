import { LinkButton } from "@/components/kit/link-button";
import { useTranslation } from "react-i18next";

export default function NotFoundPage() {
  const { t } = useTranslation();
  return (
    <div className="flex flex-col items-center gap-4 py-24">
      <p className="text-muted-foreground">{t("errors.notFound")}</p>
      <LinkButton variant="outline" to="/">
        {t("errors.back")}
      </LinkButton>
    </div>
  );
}
