import { useTranslation } from "react-i18next";
import { Plus, X } from "lucide-react";
import type { Header } from "@/api/gen";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";

type Props = {
  errorPrefix?: string;
  errors?: Record<string, string>;
} & { value: Header[] | undefined; onValueChange?: (value: Header[] | undefined) => void };
export default function HeadersEditor({ errorPrefix, errors, value: model, onValueChange }: Props) {
  const { t } = useTranslation();
  function add() {
    onValueChange?.([
      ...(model ?? []),
      {
        name: "",
        value: "",
      },
    ]);
  }
  function set(i: number, key: "name" | "value", v: string) {
    onValueChange?.((model ?? []).map((h, j) => (j === i ? { ...h, [key]: v } : h)));
  }
  function remove(i: number) {
    const next = (model ?? []).filter((_, j) => j !== i);
    onValueChange?.(next.length ? next : undefined);
  }
  return (
    <div className="flex flex-col gap-2">
      {(model ?? []).map((h, i) => (
        <div key={i} className="flex flex-col gap-1">
          <div className="flex gap-2">
            <Input
              value={h.name}
              onChange={(e) => set(i, "name", e.target.value)}
              placeholder={t("sites.headerName")}
              aria-invalid={!!errors?.[`${errorPrefix}[${i}].name`] || undefined}
              className="w-2/5 font-mono"
            />
            <Input
              value={h.value}
              onChange={(e) => set(i, "value", e.target.value)}
              placeholder={t("sites.headerValue")}
              aria-invalid={!!errors?.[`${errorPrefix}[${i}].value`] || undefined}
              className="flex-1 font-mono"
            />
            <Button
              variant="ghost"
              size="icon"
              title={t("common.delete")}
              onClick={() => {
                remove(i);
              }}
              className="shrink-0"
            >
              <X />
            </Button>
          </div>
          {["name", "value"].map((f) => (
            <p
              hidden={!errors?.[`${errorPrefix}[${i}].${f}`]}
              key={f}
              className="text-destructive text-sm"
            >
              {errors?.[`${errorPrefix}[${i}].${f}`]}
            </p>
          ))}
        </div>
      ))}
      <Button variant="outline" onClick={add} className="self-start">
        <Plus />
        {t("sites.addHeader")}
      </Button>
    </div>
  );
}
