import { useTranslation } from "react-i18next";
import { RouterLink } from "@/lib/nav";
import { produce } from "immer";
import { useQuery } from "@tanstack/react-query";
import { listWebServerCacheZones, type Cache } from "@/api/gen";
import SegmentedControl from "@/components/SegmentedControl";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldError,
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
  prefix: string;
  errors: Record<string, string>;
  location?: boolean;
} & { value: Cache; onValueChange?: (value: Cache) => void };
export default function CacheFields({ prefix, errors, location, value: c, onValueChange }: Props) {
  const { t } = useTranslation();
  const zones = useQuery({
    queryKey: ["webserver-cache-zones"],
    queryFn: async () => (await listWebServerCacheZones()).data.items,
    staleTime: 30_000,
  });
  const OWN = "__own";
  const zone = c.zone || OWN;
  const setZone = (v: string) => {
    onValueChange?.(
      produce(c, (d) => {
        d.zone = v === OWN ? undefined : v;
        if (v !== OWN) d.size = undefined;
      }),
    );
  };
  const mode = c.micro ? "micro" : "ttl";
  const setMode = (v: string) => {
    onValueChange?.(
      produce(c, (d) => {
        d.micro = v === "micro" || undefined;
      }),
    );
  };
  const cookies = c.bypass_cookies ?? [];
  const setCookies = (v: string[]) => {
    onValueChange?.(
      produce(c, (d) => {
        d.bypass_cookies = v;
      }),
    );
  };
  const headers = c.bypass_headers ?? [];
  const setHeaders = (v: string[]) => {
    onValueChange?.(
      produce(c, (d) => {
        d.bypass_headers = v;
      }),
    );
  };
  const id = (k: string) => `${prefix}-${k}`.replace(/[^\w-]/g, "-");
  function err(k: string) {
    const path = `${prefix}.${k}`;
    return errors[path] ?? Object.entries(errors).find(([e]) => e.startsWith(`${path}[`))?.[1];
  }
  return (
    <>
      <Field>
        <FieldLabel>{t("sites.cache.mode")}</FieldLabel>
        <SegmentedControl
          value={mode}
          onValueChange={setMode}
          options={(["ttl", "micro"] as const).map((v) => ({
            value: v,
            label: t(`sites.cache.modes.${v}`),
          }))}
        />
        <FieldDescription>{t(`sites.cache.modeHints.${mode}`)}</FieldDescription>
      </Field>
      <div className="grid gap-4 sm:grid-cols-2">
        {mode === "ttl" && (
          <Field data-invalid={!!err("ttl") || undefined}>
            <FieldLabel htmlFor={id("ttl")}>{t("sites.cache.ttl")}</FieldLabel>
            <Input
              id={id("ttl")}
              value={c.ttl ?? ""}
              type="number"
              min={0}
              placeholder="600"
              onChange={(e) => {
                const v = e.target.value;
                onValueChange?.(
                  produce(c, (d) => {
                    d.ttl = v === "" ? undefined : Number(v);
                  }),
                );
              }}
            />
            {err("ttl") && <FieldError>{err("ttl")}</FieldError>}
          </Field>
        )}
        <Field data-invalid={!!err("zone") || undefined}>
          <FieldLabel htmlFor={id("zone")}>{t("sites.cache.zone")}</FieldLabel>
          <Select value={zone} onValueChange={setZone}>
            <SelectTrigger id={id("zone")} className="w-full">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value={OWN}>{t("sites.cache.ownZone")}</SelectItem>
              {(zones.data ?? []).map((z) => (
                <SelectItem key={z.name} value={z.name}>
                  {z.name}
                  {" · "}
                  {z.max_size || "1g"}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
          <FieldDescription>
            {t(location ? "sites.cache.zoneHintLocation" : "sites.cache.zoneHint")}{" "}
            <RouterLink to="/webserver#cache" className="underline underline-offset-2">
              {t("sites.cache.zonesLink")}
            </RouterLink>
          </FieldDescription>
          {err("zone") && <FieldError>{err("zone")}</FieldError>}
        </Field>
        {!location && zone === OWN && (
          <Field data-invalid={!!err("size") || undefined}>
            <FieldLabel htmlFor={id("size")}>{t("sites.cache.maxSize")}</FieldLabel>
            <Input
              className="font-mono"
              id={id("size")}
              value={c.size ?? ""}
              onChange={(e) =>
                onValueChange?.(
                  produce(c, (d) => {
                    d.size = e.target.value;
                  }),
                )
              }
              placeholder="1g"
            />
            {err("size") && <FieldError>{err("size")}</FieldError>}
          </Field>
        )}
      </div>
      <Field data-invalid={!!err("bypass_cookies") || undefined}>
        <FieldLabel>{t("sites.cache.cookies")}</FieldLabel>
        <TagsInput
          value={cookies}
          onValueChange={setCookies}
          addOnBlur={true}
          addOnPaste={true}
          delimiter={/[\s,]+/}
          className="font-mono text-xs"
        >
          {cookies.map((v) => (
            <TagsInputItem key={v} value={v}>
              <TagsInputItemText />
              <TagsInputItemDelete />
            </TagsInputItem>
          ))}
          <TagsInputInput placeholder="session, logged_in" />
        </TagsInput>
        <FieldDescription>{t("sites.cache.cookiesHint")}</FieldDescription>
        {err("bypass_cookies") && <FieldError>{err("bypass_cookies")}</FieldError>}
      </Field>
      <Field data-invalid={!!err("bypass_headers") || undefined}>
        <FieldLabel>{t("sites.cache.headers")}</FieldLabel>
        <TagsInput
          value={headers}
          onValueChange={setHeaders}
          addOnBlur={true}
          addOnPaste={true}
          delimiter={/[\s,]+/}
          className="font-mono text-xs"
        >
          {headers.map((v) => (
            <TagsInputItem key={v} value={v}>
              <TagsInputItemText />
              <TagsInputItemDelete />
            </TagsInputItem>
          ))}
          <TagsInputInput placeholder="X-No-Cache" />
        </TagsInput>
        <FieldDescription>{t("sites.cache.headersHint")}</FieldDescription>
        {err("bypass_headers") && <FieldError>{err("bypass_headers")}</FieldError>}
      </Field>
      <Field orientation="horizontal">
        <FieldContent>
          <FieldLabel htmlFor={id("stale")}>{t("sites.cache.stale")}</FieldLabel>
          <FieldDescription>{t("sites.cache.staleHint")}</FieldDescription>
        </FieldContent>
        <Switch
          id={id("stale")}
          checked={c.stale}
          onCheckedChange={(v) =>
            onValueChange?.(
              produce(c, (d) => {
                d.stale = v;
              }),
            )
          }
        />
      </Field>
      <Field orientation="horizontal">
        <FieldContent>
          <FieldLabel htmlFor={id("status")}>X-Cache-Status</FieldLabel>
          <FieldDescription>{t("sites.cache.statusHint")}</FieldDescription>
        </FieldContent>
        <Switch
          id={id("status")}
          checked={c.status_header}
          onCheckedChange={(v) =>
            onValueChange?.(
              produce(c, (d) => {
                d.status_header = v;
              }),
            )
          }
        />
      </Field>
    </>
  );
}
