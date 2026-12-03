import { useTranslation } from "react-i18next";
import type { EdgeCompression as Compression } from "@/api/gen";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupInput,
  InputGroupText,
} from "@/components/ui/input-group";
import {
  TagsInput,
  TagsInputInput,
  TagsInputItem,
  TagsInputItemDelete,
  TagsInputItemText,
} from "@/components/kit/tags-input";
import { TextButton } from "@/components/kit/text-button";

type Level = "gzip_level" | "brotli_level" | "zstd_level";
const levels: { key: Level; algo: string; max: number }[] = [
  { key: "gzip_level", algo: "gzip", max: 9 },
  { key: "brotli_level", algo: "brotli", max: 11 },
  { key: "zstd_level", algo: "zstd", max: 22 },
];

type Props = {
  id: string;
  value: Compression;
  onValueChange: (value: Compression) => void;
  base?: Compression;
  algos: string[];
  errors: Record<string, string>;
  prefix: string;
};

export function compact(c: Compression): Compression | undefined {
  const out: Compression = {};
  for (const k of ["gzip_level", "brotli_level", "zstd_level", "min_length"] as const) {
    if (c[k]) out[k] = c[k];
  }
  if (c.types?.length) out.types = c.types;
  return Object.keys(out).length ? out : undefined;
}

export default function CompressionFields({
  id,
  value,
  onValueChange,
  base,
  algos,
  errors,
  prefix,
}: Props) {
  const { t } = useTranslation();
  const err = (k: string) => errors[`${prefix}.${k}`];
  const types = value.types ?? [];
  const set = (patch: Partial<Compression>) => onValueChange({ ...value, ...patch });
  const num = (v: string) => (/^\d+$/.test(v) ? Number(v) : 0);
  const inherited = base
    ? t("webserver.compression.fromWebServer")
    : t("webserver.compression.builtIn");
  return (
    <FieldGroup className="gap-5">
      <div className="flex flex-wrap gap-4">
        {levels
          .filter((l) => algos.includes(l.algo))
          .map((l) => (
            <Field key={l.key} data-invalid={!!err(l.key) || undefined} className="w-44">
              <FieldLabel htmlFor={`${id}-${l.key}`} className="font-mono">
                {`${l.algo}_comp_level`}
              </FieldLabel>
              <InputGroup>
                <InputGroupInput
                  id={`${id}-${l.key}`}
                  inputMode="numeric"
                  className="font-mono tabular-nums"
                  value={value[l.key] || ""}
                  placeholder={
                    base?.[l.key] ? String(base[l.key]) : t("webserver.compression.default")
                  }
                  onChange={(e) => set({ [l.key]: num(e.target.value) })}
                />
                <InputGroupAddon align="inline-end">
                  <InputGroupText>1–{l.max}</InputGroupText>
                </InputGroupAddon>
              </InputGroup>
              {err(l.key) && <FieldError>{err(l.key)}</FieldError>}
            </Field>
          ))}
        <Field data-invalid={!!err("min_length") || undefined} className="w-44">
          <FieldLabel htmlFor={`${id}-min`} className="font-mono">
            min_length
          </FieldLabel>
          <InputGroup>
            <InputGroupInput
              id={`${id}-min`}
              inputMode="numeric"
              className="font-mono tabular-nums"
              value={value.min_length || ""}
              placeholder={
                base?.min_length ? String(base.min_length) : t("webserver.compression.default")
              }
              onChange={(e) => set({ min_length: num(e.target.value) })}
            />
            <InputGroupAddon align="inline-end">
              <InputGroupText>{t("webserver.compression.bytes")}</InputGroupText>
            </InputGroupAddon>
          </InputGroup>
          {err("min_length") && <FieldError>{err("min_length")}</FieldError>}
        </Field>
      </div>
      <FieldDescription className="text-sm">
        {t("webserver.compression.levelsHint")}
      </FieldDescription>
      <Field data-invalid={!!err("types") || undefined}>
        <div className="flex items-center justify-between gap-2">
          <FieldLabel>{t("webserver.compression.types")}</FieldLabel>
          {types.length > 0 && (
            <TextButton onClick={() => set({ types: undefined })}>
              {t("webserver.compression.resetTypes")}
            </TextButton>
          )}
        </div>
        <TagsInput
          value={types}
          onValueChange={(v) => set({ types: v.length ? v : undefined })}
          addOnBlur={true}
          addOnPaste={true}
          delimiter={/[\s,]+/}
          className="font-mono text-xs"
        >
          {types.map((v) => (
            <TagsInputItem key={v} value={v}>
              <TagsInputItemText />
              <TagsInputItemDelete />
            </TagsInputItem>
          ))}
          <TagsInputInput placeholder={types.length ? "font/woff" : inherited} />
        </TagsInput>
        {!types.length && base?.types && (
          <FieldDescription className="font-mono text-xs break-words">
            {base.types.join(" ")}
          </FieldDescription>
        )}
        <FieldDescription className="text-sm">
          {t("webserver.compression.typesHint")}
        </FieldDescription>
        {err("types") && <FieldError>{err("types")}</FieldError>}
      </Field>
    </FieldGroup>
  );
}
