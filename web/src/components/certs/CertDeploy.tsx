import { useTranslation } from "react-i18next";
import { useState } from "react";
import { cn } from "@/lib/utils";
import { produce } from "immer";
import { ChevronDown } from "lucide-react";
import type { Deploy } from "@/api/gen";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
} from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import { Switch } from "@/components/ui/switch";
import {
  TagsInput,
  TagsInputInput,
  TagsInputItem,
  TagsInputItemDelete,
  TagsInputItemText,
} from "@/components/kit/tags-input";

type Props = {
  errors?: Record<string, string>;
} & { value: Deploy; onValueChange?: (value: Deploy) => void };
export default function CertDeploy({ errors = {}, value: model, onValueChange }: Props) {
  const { t } = useTranslation();
  const [open, setOpen] = useState(!!(model.export || model.containers?.length));
  const err = (key: string) =>
    Object.entries(errors).find(([k]) => k.startsWith(`spec.deploy.${key}`))?.[1];
  const summary = (() => {
    const parts: string[] = [];
    if (model.export) parts.push(t("certs.exportShort"));
    if (model.containers?.length) parts.push(model.containers.join(", "));
    return parts.join(" · ") || t("certs.deployNone");
  })();
  function num(v: string) {
    return v === "" ? undefined : Number(v);
  }
  return (
    <Collapsible open={open} onOpenChange={setOpen} className="rounded-lg border">
      <CollapsibleTrigger className="hover:bg-muted/50 flex w-full items-center gap-3 rounded-lg px-3.5 py-2.5 text-left">
        <span className="flex min-w-0 flex-1 flex-col">
          <span className="text-sm font-medium">{t("certs.deploy")}</span>
          <span className="text-muted-foreground truncate text-xs">{summary}</span>
        </span>
        <ChevronDown
          className={cn("text-muted-foreground size-4 transition-transform", open && "rotate-180")}
        />
      </CollapsibleTrigger>
      <CollapsibleContent>
        <FieldGroup className="gap-4 border-t px-3.5 py-3.5">
          <Field orientation="horizontal">
            <FieldContent>
              <FieldLabel htmlFor="cd-export">{t("certs.export")}</FieldLabel>
              <FieldDescription>{t("certs.exportHint")}</FieldDescription>
            </FieldContent>
            <Switch
              id="cd-export"
              checked={model.export}
              onCheckedChange={(v) =>
                onValueChange?.(
                  produce(model, (d) => {
                    d.export = v;
                  }),
                )
              }
            />
          </Field>
          {model.export && (
            <div className="grid gap-4 sm:grid-cols-2">
              <Field data-invalid={!!err("uid") || undefined}>
                <FieldLabel htmlFor="cd-uid">UID</FieldLabel>
                <Input
                  id="cd-uid"
                  value={model.uid ?? ""}
                  type="number"
                  min={0}
                  placeholder="0"
                  onChange={(e) => {
                    onValueChange?.(
                      produce(model, (d) => {
                        d.uid = num(e.target.value);
                      }),
                    );
                  }}
                />
                {err("uid") && <FieldError>{err("uid")}</FieldError>}
              </Field>
              <Field data-invalid={!!err("gid") || undefined}>
                <FieldLabel htmlFor="cd-gid">GID</FieldLabel>
                <Input
                  id="cd-gid"
                  value={model.gid ?? ""}
                  type="number"
                  min={0}
                  placeholder="0"
                  onChange={(e) => {
                    onValueChange?.(
                      produce(model, (d) => {
                        d.gid = num(e.target.value);
                      }),
                    );
                  }}
                />
                {err("gid") && <FieldError>{err("gid")}</FieldError>}
              </Field>
            </div>
          )}
          <div className="grid gap-4 sm:grid-cols-[1fr_10rem]">
            <Field data-invalid={!!err("containers") || undefined}>
              <FieldLabel>{t("certs.containers")}</FieldLabel>
              <TagsInput
                value={model.containers}
                onValueChange={(v) =>
                  onValueChange?.(
                    produce(model, (d) => {
                      d.containers = v;
                    }),
                  )
                }
                addOnBlur={true}
                className="font-mono text-xs"
              >
                {(model.containers ?? []).map((c) => (
                  <TagsInputItem key={c} value={c}>
                    <TagsInputItemText />
                    <TagsInputItemDelete />
                  </TagsInputItem>
                ))}
                <TagsInputInput placeholder="postgres, mail" />
              </TagsInput>
              <FieldDescription>{t("certs.containersHint")}</FieldDescription>
              {err("containers") && <FieldError>{err("containers")}</FieldError>}
            </Field>
            <Field>
              <FieldLabel>{t("certs.signal")}</FieldLabel>
              <Select
                value={model.signal || "restart"}
                onValueChange={(v) => {
                  onValueChange?.(
                    produce(model, (d) => {
                      d.signal = v === "restart" ? undefined : (v as Deploy["signal"]);
                    }),
                  );
                }}
              >
                <SelectTrigger className="w-full">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="restart">{t("certs.restart")}</SelectItem>
                  {["HUP", "USR1", "USR2"].map((s) => (
                    <SelectItem key={s} value={s}>
                      {`SIG${s}`}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </Field>
          </div>
        </FieldGroup>
      </CollapsibleContent>
    </Collapsible>
  );
}
