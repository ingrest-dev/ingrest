import { useTranslation } from "react-i18next";
import { useQueryClient } from "@tanstack/react-query";
import { setHostname } from "@/api/gen";
import NameSheet from "@/components/NameSheet";
import { notifySuccess, notifyWarning } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";

type Props = {
  current: string;
  open?: boolean;
  onOpenChange?: (value: boolean) => void;
};
export default function HostnameSheet({ current, open = false, onOpenChange }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  return (
    <NameSheet
      open={open}
      onOpenChange={onOpenChange}
      id="hostname"
      title={t("settings.hostname.title")}
      hint={t("settings.hostname.hint")}
      label={t("settings.hostname.label")}
      rules={t("settings.hostname.rules")}
      mono
      current={current}
      unchanged={(name) => name.toLowerCase() === current}
      onSave={async (name) => {
        const { data } = await withSudo(() => setHostname({ body: { name } }));
        await qc.invalidateQueries();
        if (data.cloud_hosts) notifyWarning(t("settings.hostname.cloudHosts"), 15_000);
        else notifySuccess(t("settings.hostname.saved"));
      }}
    />
  );
}
