import DiffReviewDialog from "@/components/DiffReviewDialog";
import { useTranslation } from "react-i18next";
import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { getWebServerResolver, updateWebServerResolver } from "@/api/gen";
import FormSection from "@/components/FormSection";
import SegmentedControl from "@/components/SegmentedControl";
import { ErrorAlert } from "@/components/kit/alert";
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";
import { Skeleton } from "@/components/ui/skeleton";
import FormFooter from "@/components/FormFooter";
import {
  TagsInput,
  TagsInputInput,
  TagsInputItem,
  TagsInputItemDelete,
  TagsInputItemText,
} from "@/components/kit/tags-input";
import { useDiffReview } from "@/composables/diffReview";
import { fieldErrors, notifySuccess } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";

type Mode = "system" | "magic" | "custom";
type Props = Record<string, never>;
export default function WebServerResolver(_props: Props) {
  const MAGIC_DNS = "100.100.100.100";
  const { t } = useTranslation();
  const qc = useQueryClient();
  const resolver = useQuery({
    queryKey: ["webserver-resolver"],
    queryFn: async () => (await getWebServerResolver()).data,
  });
  const [mode, setMode] = useState<Mode>("system");
  const [servers, setServers] = useState<string[]>([]);
  const [error, setError] = useState("");
  const options = [
    {
      value: "system" as Mode,
      label: t("webserver.resolver.system"),
    },
    {
      value: "magic" as Mode,
      label: "MagicDNS",
    },
    {
      value: "custom" as Mode,
      label: t("webserver.resolver.custom"),
    },
  ];
  function modeOf(custom: boolean, list: string[]): Mode {
    if (!custom) return "system";
    return list.length === 1 && list[0] === MAGIC_DNS ? "magic" : "custom";
  }
  function reset() {
    const r = resolver.data;
    if (!r) return;
    setMode(modeOf(r.custom, r.servers));
    setServers(r.custom ? [...r.servers] : []);
    setError("");
  }
  const [seen, setSeen] = useState<typeof resolver.data>();
  if (resolver.data !== seen) {
    setSeen(resolver.data);
    reset();
  }
  const target = mode === "system" ? [] : mode === "magic" ? [MAGIC_DNS] : servers;
  const dirty = (() => {
    const r = resolver.data;
    if (!r) return false;
    return JSON.stringify(target) !== JSON.stringify(r.custom ? r.servers : []);
  })();
  const hint = (() => {
    if (mode === "system")
      return t("webserver.resolver.systemHint", {
        list: resolver.data?.host.join(", ") || "—",
      });
    if (mode === "magic") return t("webserver.resolver.magicHint");
    return t("webserver.resolver.customHint");
  })();
  function failed(e: unknown) {
    const fe = fieldErrors(e);
    setError(fe.message || Object.values(fe.fields).join("; "));
  }
  const flow = useDiffReview({
    check: async () => {
      setError("");
      const { data } = await withSudo(() =>
        updateWebServerResolver({ body: { servers: target }, query: { dry_run: true } }),
      );
      return { diff: data.diff ?? "", servers: target };
    },
    matches: (review) => JSON.stringify(review.servers) === JSON.stringify(target),
    apply: (review) =>
      withSudo(() => updateWebServerResolver({ body: { servers: review.servers } })),
    applied: async () => {
      notifySuccess(t("webserver.resolver.saved"));
      await qc.invalidateQueries({ queryKey: ["webserver-resolver"] });
      await qc.invalidateQueries({ queryKey: ["config-versions"] });
    },
    failed,
  });
  const busy = !!flow.busy;
  return (
    <>
      <FormSection
        title={t("webserver.resolver.title")}
        description={t("webserver.resolver.hint")}
        footer={
          <FormFooter
            dirty={dirty}
            busy={busy}
            disabled={mode === "custom" && !servers.length}
            cancelLabel={t("common.discard")}
            saveLabel={t("common.checkApply")}
            onCancel={reset}
            onSave={() => void flow.check()}
          />
        }
      >
        {resolver.isPending ? (
          <Skeleton className="h-20" />
        ) : (
          <>
            <SegmentedControl value={mode} onValueChange={setMode} options={options} />
            {mode === "custom" && (
              <Field data-invalid={!!error || undefined}>
                <FieldLabel>{t("webserver.resolver.servers")}</FieldLabel>
                <TagsInput
                  value={servers}
                  onValueChange={setServers}
                  max={4}
                  addOnBlur={true}
                  addOnPaste={true}
                  delimiter={/[\s,]+/}
                  convertValue={(v: string) => v.trim()}
                  className="font-mono text-xs"
                >
                  {servers.map((s) => (
                    <TagsInputItem key={s} value={s}>
                      <TagsInputItemText />
                      <TagsInputItemDelete />
                    </TagsInputItem>
                  ))}
                  <TagsInputInput placeholder={servers.length ? "" : "1.1.1.1, 9.9.9.9:53"} />
                </TagsInput>
                {error && <FieldError>{error}</FieldError>}
              </Field>
            )}
            <FieldDescription className="text-pretty">{hint}</FieldDescription>
            {error && mode !== "custom" && <ErrorAlert>{error}</ErrorAlert>}
          </>
        )}
      </FormSection>
      <DiffReviewDialog
        {...flow.dialog}
        title={t("webserver.resolver.reviewTitle")}
        hint={t("webserver.resolver.reviewHint")}
      />
    </>
  );
}
