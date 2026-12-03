import { useTranslation } from "react-i18next";
import { produce } from "immer";
import type { Proxy } from "@/api/gen";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldError,
  FieldLabel,
} from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";

type NumKey = "connect_timeout" | "read_timeout" | "send_timeout";
type Tuning = Omit<Proxy, "upstream">;
type Props<T extends Tuning> = {
  errorPrefix: string;
  errors: Record<string, string>;
  kind?: "proxy" | "fastcgi";
} & { value: T; onValueChange?: (value: T) => void };
export default function ProxyTuningFields<T extends Tuning>({
  errorPrefix,
  errors,
  kind: kindProp,
  value: model,
  onValueChange,
}: Props<T>) {
  const { t } = useTranslation();
  const kind = kindProp ?? "proxy";
  const id = errorPrefix.replace(/[^a-z0-9]+/gi, "-");
  const numbers: {
    key: NumKey;
    placeholder: string;
  }[] = [
    {
      key: "connect_timeout",
      placeholder: "60",
    },
    {
      key: "read_timeout",
      placeholder: "60",
    },
    {
      key: "send_timeout",
      placeholder: "60",
    },
  ];
  function err(key: string) {
    return errors[`${errorPrefix}.${key}`];
  }
  function setNum(key: NumKey, v: string) {
    onValueChange?.(
      produce(model, (d) => {
        d[key] = v === "" ? undefined : Number(v);
      }),
    );
  }
  return (
    <div className="@container flex flex-col gap-4">
      <div className="grid grid-cols-2 gap-3 @2xl:grid-cols-4">
        {numbers.map((n) => (
          <Field key={n.key} data-invalid={!!err(n.key) || undefined} className="gap-1.5">
            <FieldLabel
              htmlFor={`${id}-${n.key}`}
              className="text-muted-foreground font-mono text-xs font-normal"
            >
              {kind}_{n.key}
            </FieldLabel>
            <Input
              id={`${id}-${n.key}`}
              value={model[n.key] ?? ""}
              type="number"
              min={0}
              placeholder={
                n.key === "send_timeout" ? String(model.read_timeout ?? 60) : n.placeholder
              }
              onChange={(e) => setNum(n.key, e.target.value)}
              className="tabular-nums font-mono"
            />
            {err(n.key) && <FieldError>{err(n.key)}</FieldError>}
          </Field>
        ))}
        <Field data-invalid={!!err("buffer_size") || undefined} className="gap-1.5">
          <FieldLabel
            htmlFor={`${id}-buffer`}
            className="text-muted-foreground font-mono text-xs font-normal"
          >
            {`${kind}_buffer_size`}
          </FieldLabel>
          <Input
            className="font-mono"
            id={`${id}-buffer`}
            value={model.buffer_size ?? ""}
            onChange={(e) =>
              onValueChange?.(
                produce(model, (d) => {
                  d.buffer_size = e.target.value;
                }),
              )
            }
            placeholder="4k"
          />
          {err("buffer_size") && <FieldError>{err("buffer_size")}</FieldError>}
        </Field>
      </div>
      <p className="text-muted-foreground -mt-2 text-sm">{t("sites.tuning.seconds")}</p>
      <Field orientation="horizontal">
        <FieldContent>
          <FieldLabel htmlFor={`${id}-nobuf`}>{t("sites.tuning.noBuffering")}</FieldLabel>
          <FieldDescription>{t("sites.tuning.noBufferingHint")}</FieldDescription>
        </FieldContent>
        <Switch
          id={`${id}-nobuf`}
          checked={model.no_buffering}
          onCheckedChange={(v) =>
            onValueChange?.(
              produce(model, (d) => {
                d.no_buffering = v;
              }),
            )
          }
        />
      </Field>
      <Field orientation="horizontal">
        <FieldContent>
          <FieldLabel htmlFor={`${id}-noreqbuf`}>{t("sites.tuning.noRequestBuffering")}</FieldLabel>
          <FieldDescription>{t("sites.tuning.noRequestBufferingHint")}</FieldDescription>
        </FieldContent>
        <Switch
          id={`${id}-noreqbuf`}
          checked={model.no_request_buffering}
          onCheckedChange={(v) =>
            onValueChange?.(
              produce(model, (d) => {
                d.no_request_buffering = v;
              }),
            )
          }
        />
      </Field>
      <Field orientation="horizontal">
        <FieldContent>
          <FieldLabel htmlFor={`${id}-retry`}>{t("sites.tuning.retry")}</FieldLabel>
          <FieldDescription>{t("sites.tuning.retryHint")}</FieldDescription>
        </FieldContent>
        <Switch
          id={`${id}-retry`}
          checked={model.retry}
          onCheckedChange={(v) =>
            onValueChange?.(
              produce(model, (d) => {
                d.retry = v;
              }),
            )
          }
        />
      </Field>
    </div>
  );
}
