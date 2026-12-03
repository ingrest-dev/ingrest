import { useTranslation } from "react-i18next";
import { useEffect, useState, type ReactNode } from "react";
import JobLog from "@/components/JobLog";
import { SheetFooter } from "@/components/kit/sheet";
import { SheetBody } from "@/components/kit/sheet-layout";
import { Spinner } from "@/components/kit/spinner";
import { Button } from "@/components/ui/button";

export function useSettingsDraft<T>(
  base: T,
  same: (a: T, b: T) => boolean,
  onDirtyChange?: (value: boolean) => void,
) {
  const [draft, setDraft] = useState<T | null>(null);
  const form = draft ?? base;
  const dirty = !!draft && !same(draft, base);
  useEffect(() => {
    onDirtyChange?.(dirty);
    return () => onDirtyChange?.(false);
  }, [dirty, onDirtyChange]);
  return { form, dirty, setDraft };
}

type Props = {
  top?: ReactNode;
  hint: string;
  jobId?: string;
  onJobFinished: () => void;
  onBack: () => void;
  form: string;
  busy: boolean;
  dirty: boolean;
  onCancel: () => void;
  disabled?: boolean;
  submit: string;
  actions?: ReactNode;
  children: ReactNode;
};
export default function PgSettingsForm({
  top,
  hint,
  jobId,
  onJobFinished,
  onBack,
  form,
  busy,
  dirty,
  onCancel,
  disabled,
  submit,
  actions,
  children,
}: Props) {
  const { t } = useTranslation();
  return (
    <>
      <SheetBody className="gap-4 p-5">
        {top}
        <p className="text-muted-foreground text-sm">{hint}</p>
        {jobId ? <JobLog jobId={jobId} maxHeight="320px" onFinished={onJobFinished} /> : children}
      </SheetBody>
      <SheetFooter>
        {jobId ? (
          <Button type="button" variant="outline" onClick={onBack}>
            {t("common.back")}
          </Button>
        ) : (
          <>
            {actions}
            {dirty ? (
              <Button type="button" variant="outline" disabled={busy} onClick={onCancel}>
                {t("common.cancel")}
              </Button>
            ) : null}
            <Button type="submit" form={form} disabled={busy || disabled}>
              {busy ? <Spinner /> : null}
              {submit}
            </Button>
          </>
        )}
      </SheetFooter>
    </>
  );
}
