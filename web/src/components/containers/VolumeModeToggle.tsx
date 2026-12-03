import { useTranslation } from "react-i18next";
import { Toggle } from "@/components/kit/toggle";

type Props = {
  ro: boolean;
  onChange: (ro: boolean) => void;
};
export default function VolumeModeToggle({ ro, onChange }: Props) {
  const { t } = useTranslation();
  return (
    <Toggle
      variant="outline"
      pressed={ro}
      onPressedChange={onChange}
      title={t("containers.form.volumeReadOnly")}
      aria-label={t("containers.form.volumeReadOnly")}
      className="w-14 shrink-0 font-mono"
    >
      {ro ? "ro" : "rw"}
    </Toggle>
  );
}
