import { useTranslation } from "react-i18next";
import OptionPicker from "./OptionPicker";
import { serviceHint, serviceLabel } from "./channels";

type Props = {
  id?: string;
  services: string[];
  value: string;
  disabled?: boolean;
  invalid?: boolean;
  onValueChange: (service: string) => void;
};
export default function ServicePicker({ services, ...props }: Props) {
  const { t } = useTranslation();
  return (
    <OptionPicker
      {...props}
      placeholder={t("alerts.channel.pick")}
      search={t("alerts.channel.search")}
      empty={t("alerts.channel.nothing")}
      groups={[
        {
          options: services.map((s) => ({
            value: s,
            label: serviceLabel(s),
            hint: serviceHint(s),
          })),
        },
      ]}
    />
  );
}
