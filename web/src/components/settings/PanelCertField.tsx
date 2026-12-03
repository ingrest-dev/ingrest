import { useTranslation } from "react-i18next";
import { useState } from "react";
import { Plus } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { Certificate } from "@/api/gen";
import { certCovers } from "@/components/certs/cert";
import CertIssueSheet from "@/components/certs/CertIssueSheet";
import SearchSelect from "@/components/SearchSelect";
import { Button } from "@/components/ui/button";
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";
import { queries } from "@/queries";

type Props = {
  id: string;
  domain: string;
  noneLabel: string;
  hint: string;
  error?: string;
} & { value?: string; onValueChange?: (value: string) => void };
export default function PanelCertField({
  id,
  domain,
  noneLabel,
  hint,
  error,
  value: model = "",
  onValueChange,
}: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const certs = useQuery(queries.certificates());
  const [issueOpen, setIssueOpen] = useState(false);
  const none = "-";
  const options = [
    {
      value: none,
      label: noneLabel,
    },
    ...(certs.data ?? [])
      .filter((c) => !domain || certCovers(c, domain) || c.id === model)
      .map((c) => ({
        value: c.id,
        label: c.name,
        hint: t(`certs.statuses.${c.status}`),
      })),
  ];
  const cert = model || none;
  const setCert = (v: string) => {
    onValueChange?.(v === none ? "" : v);
  };
  function onIssued(c: Certificate) {
    onValueChange?.(c.id);
    void qc.invalidateQueries({
      queryKey: ["certificates"],
    });
  }
  return (
    <>
      <Field data-invalid={!!error || undefined}>
        <FieldLabel htmlFor={id}>{t("settings.panel.certificate")}</FieldLabel>
        <div className="flex flex-wrap gap-2">
          <SearchSelect
            id={id}
            value={cert}
            onValueChange={setCert}
            options={options}
            className="min-w-0 flex-1"
          />
          <Button
            type="button"
            variant="outline"
            size="default"
            onClick={() => {
              setIssueOpen(true);
            }}
          >
            <Plus />
            {t("settings.panel.issue")}
          </Button>
        </div>
        <FieldDescription>{hint}</FieldDescription>
        {error ? <FieldError>{error}</FieldError> : null}
      </Field>
      <CertIssueSheet
        open={issueOpen}
        onOpenChange={setIssueOpen}
        domains={domain ? [domain] : []}
        onSaved={onIssued}
      />
    </>
  );
}
