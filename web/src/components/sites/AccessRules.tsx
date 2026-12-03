import EmptyRow from "@/components/EmptyRow";
import { useTranslation } from "react-i18next";
import { produce } from "immer";
import { Plus, Trash2 } from "lucide-react";
import type { Access } from "@/api/gen";
import SegmentedControl from "@/components/SegmentedControl";
import { Button } from "@/components/ui/button";
import { Field, FieldContent, FieldDescription, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";

type Props = {
  errorPrefix: string;
  errors: Record<string, string>;
  users: number;
} & { value: Access; onValueChange?: (value: Access) => void };
export default function AccessRules({
  errorPrefix,
  errors,
  users,
  value: model,
  onValueChange,
}: Props) {
  const { t } = useTranslation();
  const rules = model.rules ?? [];
  const id = errorPrefix.replace(/[^a-z0-9]+/gi, "-");
  function err(path: string) {
    return errors[`${errorPrefix}.${path}`];
  }
  function add() {
    onValueChange?.(
      produce(model, (d) => {
        d.rules = [
          ...rules,
          {
            action: "allow",
            source: "",
          },
        ];
      }),
    );
  }
  function setRule(i: number, fn: (r: NonNullable<Access["rules"]>[number]) => void) {
    onValueChange?.(
      produce(model, (d) => {
        fn(d.rules![i]!);
      }),
    );
  }
  function remove(i: number) {
    const next = rules.filter((_, j) => j !== i);
    onValueChange?.(
      produce(model, (d) => {
        d.rules = next.length ? next : undefined;
      }),
    );
  }
  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-col gap-2">
        {rules.map((r, i) => (
          <div key={i} className="flex flex-col gap-1">
            <div className="flex flex-wrap items-center gap-2">
              <SegmentedControl
                value={r.action}
                onValueChange={(v) =>
                  setRule(i, (x) => {
                    x.action = v;
                  })
                }
                options={[
                  {
                    value: "allow",
                    label: t("sites.acl.allow"),
                  },
                  {
                    value: "deny",
                    label: t("sites.acl.deny"),
                  },
                ]}
              />
              <Input
                value={r.source}
                onChange={(e) =>
                  setRule(i, (x) => {
                    x.source = e.target.value;
                  })
                }
                placeholder="10.8.0.0/24"
                aria-invalid={!!err(`rules[${i}].source`) || undefined}
                aria-label={t("sites.acl.source")}
                className="w-full sm:w-44 font-mono"
              />
              <Input
                value={r.note ?? ""}
                onChange={(e) =>
                  setRule(i, (x) => {
                    x.note = e.target.value;
                  })
                }
                placeholder={t("sites.acl.note")}
                aria-label={t("sites.acl.note")}
                className="min-w-0 flex-1 basis-40"
              />
              <Button
                variant="ghost"
                size="icon"
                title={t("common.delete")}
                onClick={() => {
                  remove(i);
                }}
              >
                <Trash2 />
              </Button>
            </div>
            {(err(`rules[${i}].source`) || err(`rules[${i}].note`)) && (
              <p className="text-destructive text-sm">
                {err(`rules[${i}].source`) || err(`rules[${i}].note`)}
              </p>
            )}
          </div>
        ))}
        {!rules.length && <EmptyRow className="py-4">{t("sites.acl.noRules")}</EmptyRow>}
        <Button variant="outline" onClick={add} className="self-start">
          <Plus />
          {t("sites.acl.addRule")}
        </Button>
        <p className="text-muted-foreground text-sm">{t("sites.acl.rulesHint")}</p>
      </div>
      <Field orientation="horizontal" data-invalid={!!err("auth") || undefined}>
        <FieldContent>
          <FieldLabel htmlFor={`${id}-auth`}>{t("sites.acl.auth")}</FieldLabel>
          <FieldDescription>
            {err("auth") || (users ? t("sites.acl.authHint") : t("sites.acl.authNoUsers"))}
          </FieldDescription>
        </FieldContent>
        <Switch
          id={`${id}-auth`}
          checked={model.auth}
          onCheckedChange={(v) =>
            onValueChange?.(
              produce(model, (d) => {
                d.auth = v;
              }),
            )
          }
          disabled={!users && !model.auth}
        />
      </Field>
      {model.auth && rules.length > 0 && (
        <Field>
          <FieldLabel>{t("sites.acl.satisfy")}</FieldLabel>
          <SegmentedControl
            value={model.satisfy ?? "all"}
            options={(["all", "any"] as const).map((v) => ({
              value: v,
              label: t(`sites.acl.satisfyModes.${v}`),
            }))}
            onValueChange={(v) => {
              onValueChange?.(
                produce(model, (d) => {
                  d.satisfy = v === "all" ? undefined : (v as "any");
                }),
              );
            }}
          />
        </Field>
      )}
    </div>
  );
}
