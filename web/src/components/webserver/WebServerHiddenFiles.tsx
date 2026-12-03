import DiffReviewDialog from "@/components/DiffReviewDialog";
import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import { useState } from "react";
import { ChevronDown } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { updateWebServerFiles, type EdgeFiles } from "@/api/gen";
import FormSection from "@/components/FormSection";
import SegmentedControl from "@/components/SegmentedControl";
import SettingRow from "@/components/SettingRow";
import { ErrorAlert } from "@/components/kit/alert";
import FormFooter from "@/components/FormFooter";
import {
  TagsInput,
  TagsInputInput,
  TagsInputItem,
  TagsInputItemDelete,
  TagsInputItemText,
} from "@/components/kit/tags-input";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";
import { Skeleton } from "@/components/ui/skeleton";
import { Switch } from "@/components/ui/switch";
import { useDiffReview } from "@/composables/diffReview";
import { fieldErrors, notifySuccess } from "@/composables/feedback";
import { tx } from "@/i18n";
import { queries } from "@/queries";

type Symlinks = EdgeFiles["symlinks"];
type Draft = { off: boolean; groups: Record<string, boolean>; extra: string[]; symlinks: Symlinks };

type Props = Record<string, never>;
export default function WebServerHiddenFiles(_props: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const files = useQuery(queries.webServerFiles());
  const groups = files.data?.groups ?? [];
  const [draft, updateDraft] = useImmer<Draft>({
    off: false,
    groups: {},
    extra: [],
    symlinks: "owner",
  });
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [error, setError] = useState("");
  function stored(): Draft {
    const d = files.data;
    return {
      off: !!d?.hidden.off,
      groups: Object.fromEntries(
        (d?.groups ?? []).map((g) => [g.key, d?.hidden.groups?.[g.key] ?? g.on]),
      ),
      extra: [...(d?.hidden.extra ?? [])],
      symlinks: d?.symlinks ?? "owner",
    };
  }
  function reset() {
    updateDraft(stored());
    setErrors({});
    setError("");
  }
  const [seen, setSeen] = useState<typeof files.data>();
  if (files.data !== seen) {
    setSeen(files.data);
    reset();
  }
  function body(d: Draft): EdgeFiles {
    const changed = groups.filter((g) => d.groups[g.key] !== g.on);
    return {
      hidden: {
        off: d.off || undefined,
        groups: changed.length
          ? Object.fromEntries(changed.map((g) => [g.key, !!d.groups[g.key]]))
          : undefined,
        extra: d.extra.length ? d.extra : undefined,
      },
      symlinks: d.symlinks,
    };
  }
  const dirty = JSON.stringify(body(draft)) !== JSON.stringify(body(stored()));
  const flow = useDiffReview({
    check: async () => {
      setErrors({});
      setError("");
      const next = body(draft);
      const { data } = await updateWebServerFiles({ body: next, query: { dry_run: true } });
      return { diff: data.diff ?? "", body: next };
    },
    matches: (review) => JSON.stringify(review.body) === JSON.stringify(body(draft)),
    apply: (review) => updateWebServerFiles({ body: review.body }),
    applied: async () => {
      notifySuccess(t("webserver.files.saved"));
      await qc.invalidateQueries({ queryKey: queries.webServerFiles().queryKey });
      await qc.invalidateQueries({ queryKey: ["config-versions"] });
    },
    failed: (e) => {
      const fe = fieldErrors(e);
      setErrors(fe.fields);
      setError(fe.message);
    },
  });
  const busy = !!flow.busy;
  const extraError = Object.entries(errors).find(([k]) => k.startsWith("hidden.extra"));
  const otherErrors = Object.entries(errors)
    .filter(([k]) => !k.startsWith("hidden.extra"))
    .map(([, m]) => m);
  const shown = error || otherErrors.join("; ");
  const symlinkOptions = (["owner", "strict", "off"] as const).map((v) => ({
    value: v,
    label: tx(`webserver.files.symlinks.${v}`),
  }));
  return (
    <>
      <FormSection
        title={t("webserver.files.title")}
        description={t("webserver.files.hint")}
        bodyClass="gap-0 p-0 divide-y"
        footer={
          <FormFooter
            dirty={dirty}
            busy={busy}
            cancelLabel={t("common.discard")}
            saveLabel={t("common.checkApply")}
            onCancel={reset}
            onSave={() => void flow.check()}
          />
        }
      >
        {files.isPending ? (
          <div className="p-4">
            <Skeleton className="h-40" />
          </div>
        ) : (
          <>
            <SettingRow
              label={t("webserver.files.hide")}
              hint={t("webserver.files.hideHint")}
              htmlFor="hidden-on"
            >
              <Switch
                id="hidden-on"
                checked={!draft.off}
                onCheckedChange={(v) => {
                  updateDraft((d) => {
                    d.off = !v;
                  });
                }}
              />
            </SettingRow>
            {groups.map((g) => (
              <SettingRow
                key={g.key}
                htmlFor={`hidden-${g.key}`}
                label={tx(`webserver.files.groups.${g.key}.title`)}
                hint={tx(`webserver.files.groups.${g.key}.hint`)}
                below={
                  g.patterns.length > 0 && (
                    <Collapsible>
                      <CollapsibleTrigger className="group text-muted-foreground hover:text-foreground flex items-center gap-1 text-xs">
                        {t("webserver.files.patterns", { count: g.patterns.length })}
                        <ChevronDown className="size-3.5 transition-transform group-data-panel-open:rotate-180" />
                      </CollapsibleTrigger>
                      <CollapsibleContent>
                        <p className="text-muted-foreground mt-2 font-mono text-xs/5 break-words">
                          {g.patterns.join("  ")}
                        </p>
                      </CollapsibleContent>
                    </Collapsible>
                  )
                }
              >
                <Switch
                  id={`hidden-${g.key}`}
                  checked={!!draft.groups[g.key]}
                  disabled={draft.off}
                  onCheckedChange={(v) => {
                    updateDraft((d) => {
                      d.groups[g.key] = v;
                    });
                  }}
                />
              </SettingRow>
            ))}
            <Field data-invalid={!!extraError || undefined} className="px-4 py-3.5">
              <FieldLabel htmlFor="hidden-extra">{t("webserver.files.extra")}</FieldLabel>
              <TagsInput
                value={draft.extra}
                onValueChange={(v) => {
                  updateDraft((d) => {
                    d.extra = v;
                  });
                }}
                addOnBlur={true}
                addOnPaste={true}
                delimiter={/[\s,]+/}
                disabled={draft.off}
                className="font-mono text-xs"
              >
                {draft.extra.map((p) => (
                  <TagsInputItem key={p} value={p}>
                    <TagsInputItemText />
                    <TagsInputItemDelete />
                  </TagsInputItem>
                ))}
                <TagsInputInput id="hidden-extra" placeholder="private/ *.csv /export*" />
              </TagsInput>
              <FieldDescription>{t("webserver.files.extraHint")}</FieldDescription>
              {extraError && (
                <FieldError>
                  {[draft.extra[Number(/\[(\d+)\]/.exec(extraError[0])?.[1] ?? -1)], extraError[1]]
                    .filter(Boolean)
                    .join(": ")}
                </FieldError>
              )}
            </Field>
            <SettingRow
              label={t("webserver.files.symlinksTitle")}
              hint={tx(`webserver.files.symlinksHint.${draft.symlinks}`)}
            >
              <SegmentedControl
                value={draft.symlinks}
                options={symlinkOptions}
                onValueChange={(v) => {
                  updateDraft((d) => {
                    d.symlinks = v;
                  });
                }}
              />
            </SettingRow>
          </>
        )}
        {shown && (
          <div className="p-4">
            <ErrorAlert>{shown}</ErrorAlert>
          </div>
        )}
      </FormSection>
      <DiffReviewDialog
        {...flow.dialog}
        title={t("webserver.files.reviewTitle")}
        hint={t("webserver.files.reviewHint")}
      />
    </>
  );
}
