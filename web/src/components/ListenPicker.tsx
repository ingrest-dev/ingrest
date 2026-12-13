import { useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import type { HostInterface } from "@/api/gen";
import FamilyControl from "@/components/FamilyControl";
import { fitsFamily, type IpFamily } from "@/lib/family";
import { Badge } from "@/components/kit/badge";
import { TextButton } from "@/components/kit/text-button";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { cn } from "@/lib/utils";

type Props = {
  mode: "interface" | "address";
  interfaces: HostInterface[];
  value: string[];
  onValueChange: (value: string[]) => void;
  family?: IpFamily;
  onFamilyChange?: (family: IpFamily) => void;
  custom?: boolean;
  noAll?: boolean;
  disabled?: boolean;
  className?: string;
};

const wildcards = ["0.0.0.0", "::"];

export function sameListen(a: string[], b: string[]) {
  const x = [...a].sort();
  const y = [...b].sort();
  return x.length === y.length && x.every((v, i) => v === y[i]);
}

function KindBadge({ kind }: { kind: HostInterface["kind"] }) {
  const { t } = useTranslation();
  if (kind === "physical") return null;
  return <Badge variant="muted">{t(`listen.kind.${kind}`)}</Badge>;
}

function Row({
  checked,
  disabled,
  onCheckedChange,
  children,
}: {
  checked: boolean;
  disabled?: boolean;
  onCheckedChange: (on: boolean) => void;
  children: ReactNode;
}) {
  return (
    <label className="flex min-w-0 items-center gap-2 text-sm" data-checked={checked || undefined}>
      <Checkbox checked={checked} disabled={disabled} onCheckedChange={onCheckedChange} />
      {children}
    </label>
  );
}

export default function ListenPicker({
  mode,
  interfaces,
  value,
  onValueChange,
  family = "any",
  onFamilyChange,
  custom,
  noAll,
  disabled,
  className,
}: Props) {
  const { t } = useTranslation();
  const [open, setOpen] = useState(value.length > 0);
  const [draft, setDraft] = useState("");
  const allLabel = t(mode === "interface" ? "listen.allInterfaces" : "listen.allAddresses");
  const groups = interfaces
    .map((i) => ({ ...i, addresses: i.addresses.filter((a) => fitsFamily(a.address, family)) }))
    .filter((i) => mode === "interface" || i.addresses.length);
  const known =
    mode === "interface"
      ? interfaces.map((i) => i.name)
      : interfaces.flatMap((i) => i.addresses.map((a) => a.address));
  const wilds =
    mode === "address" ? value.filter((v) => wildcards.includes(v) && fitsFamily(v, family)) : [];
  const gone = value.filter(
    (v) =>
      !known.includes(v) && !wilds.includes(v) && (mode === "interface" || fitsFamily(v, family)),
  );
  const order = [
    ...wilds,
    ...groups.flatMap((g) => (mode === "interface" ? [g.name] : g.addresses.map((a) => a.address))),
    ...gone,
  ];

  function toggle(item: string, on: boolean) {
    setOpen(true);
    const next = value.filter((v) => v !== item);
    if (on) next.push(item);
    onValueChange([
      ...order.filter((o) => next.includes(o)),
      ...next.filter((v) => !order.includes(v)),
    ]);
  }
  function setFamily(f: IpFamily) {
    if (value.length) setOpen(true);
    onFamilyChange?.(f);
    if (mode === "address" && value.some((v) => !fitsFamily(v, f)))
      onValueChange(value.filter((v) => fitsFamily(v, f)));
  }
  function addDraft(text = draft) {
    const added = text.split(/[\s,]+/).filter((v, i, all) => v && all.indexOf(v) === i);
    setDraft("");
    if (!added.length) return;
    setOpen(true);
    const next = added.filter((v) => !value.includes(v));
    if (next.length) onValueChange([...value, ...next]);
  }

  return (
    <div data-slot="listen-picker" className={cn("flex min-w-0 flex-col gap-3", className)}>
      {onFamilyChange ? (
        <FamilyControl value={family} onValueChange={setFamily} disabled={disabled} />
      ) : null}
      {!noAll && !open && !value.length ? (
        <div data-slot="listen-all" className="flex items-baseline gap-1.5 text-sm">
          <span>{allLabel}</span>
          <span className="text-muted-foreground">·</span>
          <TextButton type="button" disabled={disabled} onClick={() => setOpen(true)}>
            {t("listen.change")}
          </TextButton>
        </div>
      ) : (
        <fieldset
          data-slot="listen-list"
          aria-label={noAll ? t("listen.addresses") : allLabel}
          className="flex min-w-0 flex-col gap-2"
        >
          {noAll ? null : (
            <Row
              checked={!value.length}
              disabled={disabled || !value.length}
              onCheckedChange={(on) => {
                if (on) onValueChange([]);
              }}
            >
              {allLabel}
            </Row>
          )}
          {wilds.map((v) => (
            <Row key={v} checked disabled={disabled} onCheckedChange={(on) => toggle(v, on)}>
              <span className="font-mono">{v}</span>
              <span className="text-muted-foreground">
                {t(v === "::" ? "listen.everyV6" : "listen.everyV4")}
              </span>
            </Row>
          ))}
          {mode === "interface"
            ? groups.map((i) => (
                <Row
                  key={i.name}
                  checked={value.includes(i.name)}
                  disabled={disabled}
                  onCheckedChange={(on) => toggle(i.name, on)}
                >
                  <span className="font-mono">{i.name}</span>
                  <KindBadge kind={i.kind} />
                  {i.up ? null : <span className="text-muted-foreground">{t("listen.down")}</span>}
                  <span className="text-muted-foreground min-w-0 truncate font-mono">
                    {i.addresses.length
                      ? i.addresses.map((a) => a.address).join(", ")
                      : t("listen.noAddresses")}
                  </span>
                </Row>
              ))
            : groups.map((i) => (
                <div key={i.name} data-slot="listen-group" className="flex flex-col gap-2">
                  <div className="text-muted-foreground flex items-center gap-2 text-sm">
                    <span className="font-mono">{i.name}</span>
                    <KindBadge kind={i.kind} />
                    {i.up ? null : <span>{t("listen.down")}</span>}
                  </div>
                  {i.addresses.map((a) => (
                    <Row
                      key={a.address}
                      checked={value.includes(a.address)}
                      disabled={disabled}
                      onCheckedChange={(on) => toggle(a.address, on)}
                    >
                      <span className="truncate font-mono">{a.address}</span>
                    </Row>
                  ))}
                </div>
              ))}
          {gone.length ? (
            <div data-slot="listen-gone" className="flex flex-col gap-2">
              {mode === "address" ? (
                <div className="text-muted-foreground text-sm">{t("listen.goneGroup")}</div>
              ) : null}
              {gone.map((v) => (
                <Row key={v} checked disabled={disabled} onCheckedChange={(on) => toggle(v, on)}>
                  <span className="truncate font-mono">{v}</span>
                  {mode === "interface" ? (
                    <span className="text-muted-foreground">{t("listen.gone")}</span>
                  ) : null}
                </Row>
              ))}
            </div>
          ) : null}
          {custom ? (
            <div className="flex max-w-sm gap-2">
              <Input
                value={draft}
                onChange={(e) => setDraft(e.target.value)}
                onBlur={() => addDraft()}
                onPaste={(e) => {
                  const text = e.clipboardData.getData("text");
                  if (!/[\s,]/.test(text.trim())) return;
                  e.preventDefault();
                  addDraft(draft + text);
                }}
                onKeyDown={(e) => {
                  if (e.key !== "Enter") return;
                  e.preventDefault();
                  addDraft();
                }}
                aria-label={t("listen.addAddress")}
                placeholder={t("listen.addAddress")}
                disabled={disabled}
                className="font-mono"
                autoComplete="off"
              />
              <Button
                type="button"
                variant="outline"
                disabled={disabled || !draft.trim()}
                onClick={() => addDraft()}
              >
                {t("listen.add")}
              </Button>
            </div>
          ) : null}
        </fieldset>
      )}
    </div>
  );
}
