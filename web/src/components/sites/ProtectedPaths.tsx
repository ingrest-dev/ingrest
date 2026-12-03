import { TextButton } from "@/components/kit/text-button";
import { useTranslation } from "react-i18next";
import { Plus, Trash2 } from "lucide-react";
import type { Location } from "@/api/gen";
import EmptyRow from "@/components/EmptyRow";
import FormSection from "@/components/FormSection";
import SegmentedControl from "@/components/SegmentedControl";
import AccessRules from "@/components/sites/AccessRules";
import { produce } from "immer";
import { useSiteEditor } from "@/components/sites/editor";
import { Button } from "@/components/ui/button";
import { Field, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";

export default function ProtectedPaths() {
  const { t } = useTranslation();
  const { draft, setDraft, errors, go } = useSiteEditor();
  const spec = draft.spec;
  const users = spec.auth_users?.length ?? 0;
  const items = (spec.locations ?? []).flatMap((l, i) =>
    l.action === "inherit"
      ? [
          {
            l: l as Location & {
              access: NonNullable<Location["access"]>;
            },
            i,
          },
        ]
      : [],
  );
  function add() {
    const used = new Set((spec.locations ?? []).map((l) => l.path));
    let path = "/admin/";
    for (let i = 2; used.has(path); i++) path = `/admin-${i}/`;
    const loc: Location = {
      path,
      action: "inherit",
      access: users
        ? {
            auth: true,
          }
        : {},
    };
    setDraft(
      produce((d) => {
        d.spec.locations = [...(d.spec.locations ?? []), loc];
      }),
    );
  }
  function remove(i: number) {
    setDraft(
      produce((d) => {
        const next = (d.spec.locations ?? []).filter((_, j) => j !== i);
        d.spec.locations = next.length ? next : undefined;
      }),
    );
  }
  function setLoc(i: number, fn: (l: Location) => void) {
    setDraft(
      produce((d) => {
        fn(d.spec.locations![i]!);
      }),
    );
  }
  function err(path: string) {
    return errors[path];
  }
  return (
    <FormSection
      title={t("sites.protected.title")}
      bodyClass="gap-0 p-0 divide-y"
      description={
        <>
          {t("sites.protected.hint")}{" "}
          <TextButton
            onClick={() => {
              go("routes");
            }}
            className="text-foreground underline"
          >
            {t("sites.protected.routes")}
          </TextButton>
        </>
      }
      action={
        <Button variant="outline" onClick={add}>
          <Plus />
          {t("sites.protected.add")}
        </Button>
      }
    >
      {!items.length && <EmptyRow>{t("sites.protected.empty")}</EmptyRow>}
      {items.map(({ l, i }) => (
        <div key={i} className="flex flex-col gap-4 p-4">
          <div className="flex flex-wrap items-end gap-3">
            <Field
              data-invalid={!!err(`spec.locations[${i}].path`) || undefined}
              className="min-w-0 flex-1 basis-56"
            >
              <FieldLabel htmlFor={`pp-${i}`}>{t("sites.path")}</FieldLabel>
              <Input
                className="font-mono"
                id={`pp-${i}`}
                value={l.path}
                onChange={(e) =>
                  setLoc(i, (x) => {
                    x.path = e.target.value;
                  })
                }
                spellCheck="false"
              />
            </Field>
            <SegmentedControl
              value={l.match === "exact" ? "exact" : "prefix"}
              options={(["prefix", "exact"] as const).map((m) => ({
                value: m,
                label: t(`sites.matches.${m}`),
              }))}
              onValueChange={(v) =>
                setLoc(i, (x) => {
                  x.match = v === "prefix" ? undefined : "exact";
                })
              }
            />
            <Button
              variant="ghost"
              size="icon"
              aria-label={t("common.delete")}
              title={t("common.delete")}
              onClick={() => {
                remove(i);
              }}
            >
              <Trash2 />
            </Button>
          </div>
          {err(`spec.locations[${i}].path`) && (
            <FieldError className="-mt-2">{err(`spec.locations[${i}].path`)}</FieldError>
          )}
          {l.access && (
            <AccessRules
              value={l.access}
              onValueChange={(v) =>
                setLoc(i, (x) => {
                  x.access = v;
                })
              }
              errorPrefix={`spec.locations[${i}].access`}
              errors={errors}
              users={users}
            />
          )}
        </div>
      ))}
    </FormSection>
  );
}
