import { useTranslation } from "react-i18next";
import type { ReactNode } from "react";
import { Button } from "@/components/ui/button";
import { Spinner } from "@/components/kit/spinner";

type Props = {
  form: string;
  busy?: boolean;
  disabled?: boolean;
  onCancel: () => void;
  children: ReactNode;
};

export default function FormActions({ form, busy, disabled, onCancel, children }: Props) {
  const { t } = useTranslation();
  return (
    <>
      <Button type="button" variant="outline" disabled={busy} onClick={onCancel}>
        {t("common.cancel")}
      </Button>
      <Button type="submit" form={form} disabled={busy || disabled}>
        {busy && <Spinner />}
        {children}
      </Button>
    </>
  );
}
