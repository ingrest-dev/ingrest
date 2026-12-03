import { useTranslation } from "react-i18next";
import PageHeader from "@/components/PageHeader";
import SettingsAudit from "@/components/settings/SettingsAudit";

type Props = Record<string, never>;
export default function AuditPage(_props: Props) {
  const { t } = useTranslation();
  return (
    <>
      <PageHeader title={t("nav.audit")} subtitle={t("settings.audit.note")} />
      <SettingsAudit />
    </>
  );
}
