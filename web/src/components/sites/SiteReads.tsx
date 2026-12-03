import { useQuery } from "@tanstack/react-query";
import { produce } from "immer";
import { Plus, Trash2 } from "lucide-react";
import { useTranslation } from "react-i18next";
import DirPicker from "@/components/DirPicker";
import { useSiteEditor } from "@/components/sites/editor";
import { Button } from "@/components/ui/button";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldError,
  FieldLabel,
} from "@/components/ui/field";
import { Switch } from "@/components/ui/switch";
import { queries } from "@/queries";

const MAX_READ = 20;

export default function SiteReads({ dir }: { dir: string }) {
  const { t } = useTranslation();
  const { site, draft, setDraft, errors } = useSiteEditor();
  const kernel = useQuery(queries.webServerKernel());
  const read = draft.spec.read ?? [];
  const all = !!draft.spec.read_all;
  const state = kernel.data?.state;
  const whole = !all && !!kernel.data?.whole?.includes(site.name);
  function setRead(fn: (list: string[]) => string[]) {
    setDraft(
      produce((d) => {
        const next = fn(d.spec.read ?? []);
        d.spec.read = next.length ? next : undefined;
      }),
    );
  }
  return (
    <>
      <Field orientation="horizontal">
        <FieldContent>
          <FieldLabel htmlFor="site-read-all">{t("sites.files.readAll")}</FieldLabel>
          <FieldDescription>{t("sites.files.readAllHint")}</FieldDescription>
        </FieldContent>
        <Switch
          id="site-read-all"
          checked={all}
          onCheckedChange={(v) => {
            setDraft(
              produce((d) => {
                d.spec.read_all = v || undefined;
              }),
            );
          }}
        />
      </Field>
      {!all && (
        <Field>
          <FieldLabel>{t("sites.files.read")}</FieldLabel>
          <FieldDescription>{t("sites.files.readHint")}</FieldDescription>
          {read.map((path, i) => {
            const err = errors[`spec.read[${i}]`];
            return (
              <div key={i} className="flex flex-col gap-1">
                <div className="flex items-center gap-2 sm:max-w-[calc(50%-0.5rem)]">
                  <div className="min-w-0 flex-1">
                    <DirPicker
                      aria-label={t("sites.files.readFolder", { n: i + 1 })}
                      base={dir}
                      value={path}
                      invalid={!!err}
                      onValueChange={(v) => {
                        setRead((list) => list.map((p, j) => (j === i ? (v ?? "") : p)));
                      }}
                    />
                  </div>
                  <Button
                    type="button"
                    variant="ghost"
                    size="icon"
                    aria-label={t("common.delete")}
                    onClick={() => {
                      setRead((list) => list.filter((_, j) => j !== i));
                    }}
                  >
                    <Trash2 />
                  </Button>
                </div>
                {err && <FieldError>{err}</FieldError>}
              </div>
            );
          })}
          {read.length < MAX_READ && (
            <div>
              <Button
                type="button"
                variant="outline"
                onClick={() => {
                  setRead((list) => [...list, ""]);
                }}
              >
                <Plus />
                {t("sites.files.readAdd")}
              </Button>
            </div>
          )}
        </Field>
      )}
      {whole && <p className="text-muted-foreground text-sm">{t("sites.files.readWhole")}</p>}
      {(state === "off" || state === "unavailable") && (
        <p className="text-muted-foreground text-sm">{t("sites.files.readInactive")}</p>
      )}
    </>
  );
}
