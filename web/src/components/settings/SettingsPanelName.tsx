import { useTranslation } from "react-i18next";
import { useQueryClient } from "@tanstack/react-query";
import { renameNode, type NodeItem } from "@/api/gen";
import FormSection from "@/components/FormSection";
import { ErrorAlert } from "@/components/kit/alert";
import { Spinner } from "@/components/kit/spinner";
import { Button } from "@/components/ui/button";
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Skeleton } from "@/components/ui/skeleton";
import { notifySuccess } from "@/composables/feedback";
import { LOCAL_NODE, NODE_HEADER, useCurrentNode, useNode } from "@/composables/node";
import { useServerForm } from "@/composables/serverForm";
import { useSubmit } from "@/composables/submit";

const nameOf = (n?: NodeItem) => (!n || n.name === LOCAL_NODE ? "" : n.name);

type Props = Record<string, never>;
export default function SettingsPanelName(_props: Props) {
  const local = useNode() === LOCAL_NODE;
  return local ? <PanelNameForm /> : null;
}

function PanelNameForm() {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const node = useCurrentNode();
  const { busy, errors, message, run, clear } = useSubmit({ known: ["name"] });
  const {
    form,
    setForm,
    reset: resetForm,
    dirty,
  } = useServerForm(node.data, nameOf, (f, n) => f.trim() === nameOf(n));
  const host = node.data?.host.hostname ?? "";
  function reset() {
    resetForm();
    clear();
  }
  async function save() {
    await run(async () => {
      const { data } = await renameNode({
        path: { id: LOCAL_NODE },
        body: { name: form.trim() },
        headers: { [NODE_HEADER]: LOCAL_NODE },
      });
      qc.setQueryData(["nodes", "local"], data);
      await qc.invalidateQueries({ queryKey: ["nodes"] });
      notifySuccess(t("settings.panelName.saved"));
    });
  }
  return (
    <FormSection
      title={t("settings.panelName.title")}
      description={t("settings.panelName.hint")}
      footer={
        <div className="flex justify-end gap-2 border-t px-4 py-3">
          {dirty ? (
            <Button type="button" variant="ghost" onClick={reset}>
              {t("common.cancel")}
            </Button>
          ) : null}
          <Button type="submit" form="settings-panel-name" disabled={!dirty || busy}>
            {busy ? <Spinner /> : null}
            {t("common.save")}
          </Button>
        </div>
      }
    >
      {node.isPending ? (
        <Skeleton className="h-16" />
      ) : (
        <form
          id="settings-panel-name"
          className="flex flex-col gap-4"
          onSubmit={(e) => {
            e.preventDefault();
            void save();
          }}
        >
          <Field data-invalid={!!errors.name || undefined}>
            <FieldLabel htmlFor="p-name">{t("settings.panelName.label")}</FieldLabel>
            <Input
              id="p-name"
              value={form}
              onChange={(e) => setForm(e.target.value)}
              maxLength={64}
              placeholder={host}
              autoComplete="off"
            />
            {errors.name ? (
              <FieldError>{errors.name}</FieldError>
            ) : (
              <FieldDescription>{t("settings.panelName.emptyHint", { host })}</FieldDescription>
            )}
          </Field>
          {message ? <ErrorAlert>{message}</ErrorAlert> : null}
        </form>
      )}
    </FormSection>
  );
}
