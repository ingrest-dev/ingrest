import { useTranslation } from "react-i18next";
import { produce } from "immer";
import type { Cache, Location } from "@/api/gen";
import CacheFields from "@/components/sites/CacheFields";
import OverrideField from "@/components/sites/OverrideField";
import { useSiteEditor } from "@/components/sites/editor";
import { FieldError } from "@/components/ui/field";

type CacheMode = "inherit" | "off" | "own";
type Props = {
  prefix: string;
  errors: Record<string, string>;
} & { value: Location; onValueChange?: (value: Location) => void };
export default function RouteCache({ prefix, errors, value: l, onValueChange }: Props) {
  const { t } = useTranslation();
  const { draft } = useSiteEditor();
  const spec = draft.spec;
  const proxied = l.action === "proxy";
  const update = (fn: (d: Location) => void) => onValueChange?.(produce(l, fn));
  const cacheMode: CacheMode = l.no_cache ? "off" : l.cache ? "own" : "inherit";
  const setCacheMode = (m: CacheMode) => {
    update((d) => {
      d.no_cache = m === "off" || undefined;
      if (m !== "own") delete d.cache;
      else if (!d.cache) {
        const own: Cache = JSON.parse(JSON.stringify(spec.cache ?? {}));
        delete own.size;
        d.cache = own;
      }
    });
  };
  const cacheOptions = (["inherit", "off", "own"] as const)
    .filter((m) => m !== "off" || spec.cache || l.no_cache)
    .map((m) => ({
      value: m,
      label: t(`sites.loc.modes.${m}`),
    }));
  const cacheHint = (() => {
    if (cacheMode === "off") return t("sites.loc.cacheOff");
    if (cacheMode === "own") return t("sites.loc.cacheOwn");
    const c = spec.cache;
    if (!c) return t("sites.loc.cacheSiteNone");
    return t("sites.loc.cacheSite", {
      what: c.micro ? t("sites.cache.modes.micro") : `TTL ${c.ttl ?? 600} s`,
    });
  })();
  function err(k: string) {
    return errors[`${prefix}.${k}`];
  }
  return (
    <>
      {proxied && (
        <OverrideField
          value={cacheMode}
          onValueChange={setCacheMode}
          label={t("sites.loc.cache")}
          options={cacheOptions}
          hint={cacheHint}
        >
          {err("cache") && <FieldError>{err("cache")}</FieldError>}
          {l.cache && (
            <div className="flex flex-col gap-4 border-l pl-4">
              <CacheFields
                value={l.cache}
                onValueChange={(v) =>
                  update((d) => {
                    d.cache = v;
                  })
                }
                prefix={`${prefix}.cache`}
                errors={errors}
                location
              />
            </div>
          )}
        </OverrideField>
      )}
    </>
  );
}
