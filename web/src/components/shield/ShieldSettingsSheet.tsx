import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import FormActions from "@/components/FormActions";
import { useState } from "react";
import { TriangleAlert } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  getShieldAutoban,
  setShieldChallenge,
  setShieldFingerprints,
  updateShieldAutoban,
  type Autoban,
} from "@/api/gen";
import { Alert, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody, SheetSection } from "@/components/kit/sheet-layout";
import { Skeleton } from "@/components/ui/skeleton";
import { Switch } from "@/components/ui/switch";
import { describeError, fieldErrors, notifySuccess } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import { banTtls } from "@/components/firewall/fw";
import { queries } from "@/queries";

type Props = { open?: boolean; onOpenChange?: (value: boolean) => void };
export default function ShieldSettingsSheet({ open = false, onOpenChange }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const autoban = useQuery({
    queryKey: ["shield-autoban"],
    queryFn: async () => (await getShieldAutoban()).data,
    enabled: open,
  });
  const shield = useQuery({
    ...queries.shield(),
    enabled: open,
  });
  const shieldFirewall = useQuery({
    ...queries.firewall(),
    enabled: open,
  });
  const [pow, updatePow] = useImmer({
    bits: 17,
    ttl: 86400,
  });
  const powTtls = banTtls(t, pow.ttl, t("shield.ttl.m", { n: Math.round(pow.ttl / 60) }));
  const [ab, updateAb] = useImmer<Autoban>({
    enabled: false,
    ban_ttl: 86400,
    window: 600,
    blocks: 10,
    limited: 30,
    errors: 100,
    escalate: true,
  });
  const [fingerprints, setFingerprints] = useState(false);
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState("");
  const [seen, setSeen] = useState({ open, shield: shield.data, autoban: autoban.data });
  if (seen.open !== open || seen.shield !== shield.data || seen.autoban !== autoban.data) {
    setSeen({ open, shield: shield.data, autoban: autoban.data });
    const st = shield.data;
    const a = autoban.data;
    if ((seen.open !== open || seen.shield !== st) && open && st) {
      const prev = seen.open === open ? seen.shield : undefined;
      if (prev?.challenge.bits !== st.challenge.bits || prev?.challenge.ttl !== st.challenge.ttl)
        updatePow((d) => {
          if (prev?.challenge.bits !== st.challenge.bits) d.bits = st.challenge.bits;
          if (prev?.challenge.ttl !== st.challenge.ttl) d.ttl = st.challenge.ttl;
        });
      if (prev?.fingerprints !== st.fingerprints) setFingerprints(st.fingerprints);
    }
    if ((seen.open !== open || seen.autoban !== a) && open && a) {
      const prev = seen.open === open ? seen.autoban : undefined;
      updateAb((d) => {
        for (const k of Object.keys(a) as (keyof Autoban)[])
          if (prev?.[k] !== a[k]) Object.assign(d, { [k]: a[k] });
      });
    }
    if (seen.open !== open && open) {
      setErrors({});
      setMessage("");
    }
  }
  const ttls = banTtls(t, ab.ban_ttl, t("shield.ttl.m", { n: Math.round(ab.ban_ttl / 60) }));
  const thresholds = [
    {
      key: "blocks" as const,
      label: t("shield.settings.blocks"),
    },
    {
      key: "limited" as const,
      label: t("shield.settings.limited"),
    },
    {
      key: "errors" as const,
      label: t("shield.settings.errors"),
    },
  ];
  const windowMin = Math.round(ab.window / 60);
  const setWindowMin = (v: number) => {
    updateAb((d) => {
      d.window = Math.max(1, Number(v) || 1) * 60;
    });
  };
  async function save() {
    setBusy("save");
    setErrors({});
    setMessage("");
    let changed = false;
    let autobanSaved = false;
    try {
      await withSudo(() =>
        updateShieldAutoban({
          body: {
            ...ab,
          },
        }),
      );
      autobanSaved = true;
      const c = shield.data?.challenge;
      if (c && (c.bits !== pow.bits || c.ttl !== pow.ttl)) {
        await setShieldChallenge({
          body: {
            bits: Number(pow.bits),
            ttl: pow.ttl,
          },
        });
        changed = true;
      }
      if (shield.data && shield.data.fingerprints !== fingerprints) {
        await withSudo(() =>
          setShieldFingerprints({
            body: {
              enabled: fingerprints,
            },
          }),
        );
        changed = true;
      }
      if (changed)
        await qc.invalidateQueries({
          queryKey: ["shield"],
        });
      await qc.invalidateQueries({
        queryKey: ["shield-autoban"],
      });
      await qc.invalidateQueries({
        queryKey: ["shield-overview"],
      });
      notifySuccess(t("shield.settings.saved"));
      onOpenChange?.(false);
    } catch (err) {
      if (changed)
        void qc.invalidateQueries({
          queryKey: ["shield"],
        });
      if (autobanSaved) {
        void qc.invalidateQueries({
          queryKey: ["shield-autoban"],
        });
        void qc.invalidateQueries({
          queryKey: ["shield-overview"],
        });
      }
      const fe = fieldErrors(err);
      setErrors(fe.fields);
      setMessage(fe.message);
    } finally {
      setBusy("");
    }
  }
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent>
        <SheetHeader>
          <SheetTitle>{t("shield.settings.title")}</SheetTitle>
          <SheetDescription>{t("shield.settings.hint")}</SheetDescription>
        </SheetHeader>
        <SheetBody>
          <form
            id="shield-settings"
            onSubmit={(e) => {
              e.preventDefault();
              void save();
            }}
            className="contents"
          >
            {autoban.isPending ? (
              <SheetSection>
                {Array.from({ length: 4 }, (_, i) => i + 1).map((i) => (
                  <Skeleton key={i} className="h-12" />
                ))}
              </SheetSection>
            ) : autoban.isError ? (
              <SheetSection>
                <ErrorAlert>{describeError(autoban.error)}</ErrorAlert>
              </SheetSection>
            ) : (
              <>
                <SheetSection
                  title={t("shield.settings.autoban")}
                  description={t("shield.settings.autobanHint")}
                  action={
                    <Switch
                      id="ab-enabled"
                      checked={ab.enabled}
                      onCheckedChange={(v) =>
                        updateAb((d) => {
                          d.enabled = v;
                        })
                      }
                      aria-label={t("shield.settings.autoban")}
                    />
                  }
                >
                  {ab.enabled && shieldFirewall.data?.active === false && (
                    <Alert variant="warning">
                      <TriangleAlert />
                      <AlertDescription className="text-pretty">
                        {t("shield.settings.firewallOff")}
                      </AlertDescription>
                    </Alert>
                  )}
                  <div className="grid grid-cols-2 gap-3">
                    <Field>
                      <FieldLabel>{t("shield.settings.banFor")}</FieldLabel>
                      <Select
                        value={String(ab.ban_ttl)}
                        onValueChange={(v) =>
                          updateAb((d) => {
                            d.ban_ttl = Number(v);
                          })
                        }
                        disabled={!ab.enabled}
                      >
                        <SelectTrigger className="w-full">
                          <SelectValue />
                        </SelectTrigger>
                        <SelectContent>
                          {ttls.map((o) => (
                            <SelectItem key={o.value} value={String(o.value)}>
                              {o.label}
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </Select>
                    </Field>
                    <Field data-invalid={!!errors.window || undefined}>
                      <FieldLabel htmlFor="ab-window">{t("shield.settings.window")}</FieldLabel>
                      <Input
                        id="ab-window"
                        value={windowMin}
                        onChange={(e) => setWindowMin(Number(e.target.value))}
                        type="number"
                        min={1}
                        max={1440}
                        disabled={!ab.enabled}
                      />
                      {errors.window && <FieldError>{errors.window}</FieldError>}
                    </Field>
                    {thresholds.map((f) => (
                      <Field key={f.key} data-invalid={!!errors[f.key] || undefined}>
                        <FieldLabel htmlFor={`ab-${f.key}`}>{f.label}</FieldLabel>
                        <Input
                          id={`ab-${f.key}`}
                          value={ab[f.key]}
                          onChange={(e) =>
                            updateAb((d) => {
                              d[f.key] = Number(e.target.value);
                            })
                          }
                          type="number"
                          min={0}
                          max={100000}
                          disabled={!ab.enabled}
                        />
                        {errors[f.key] && <FieldError>{errors[f.key]}</FieldError>}
                      </Field>
                    ))}
                  </div>
                  <p className="text-muted-foreground -mt-2 text-sm">
                    {t("shield.settings.thresholdsHint")}
                  </p>
                  <Field orientation="horizontal" className="items-start">
                    <Switch
                      id="ab-escalate"
                      checked={ab.escalate}
                      onCheckedChange={(v) =>
                        updateAb((d) => {
                          d.escalate = v;
                        })
                      }
                      disabled={!ab.enabled}
                    />
                    <div className="flex flex-col gap-0.5">
                      <FieldLabel htmlFor="ab-escalate">{t("shield.settings.escalate")}</FieldLabel>
                      <FieldDescription>{t("shield.settings.escalateHint")}</FieldDescription>
                    </div>
                  </Field>
                </SheetSection>
                <SheetSection
                  title={t("shield.challenge.title")}
                  description={t("shield.challenge.bitsHint")}
                >
                  <div className="grid grid-cols-2 gap-3">
                    <Field data-invalid={!!errors.bits || undefined}>
                      <FieldLabel htmlFor="pow-bits">{t("shield.challenge.bits")}</FieldLabel>
                      <Input
                        id="pow-bits"
                        value={pow.bits}
                        onChange={(e) =>
                          updatePow((d) => {
                            d.bits = Number(e.target.value);
                          })
                        }
                        type="number"
                        min={10}
                        max={24}
                      />
                      {errors.bits && <FieldError>{errors.bits}</FieldError>}
                    </Field>
                    <Field>
                      <FieldLabel>{t("shield.challenge.ttl")}</FieldLabel>
                      <Select
                        value={String(pow.ttl)}
                        onValueChange={(v) =>
                          updatePow((d) => {
                            d.ttl = Number(v);
                          })
                        }
                      >
                        <SelectTrigger className="w-full">
                          <SelectValue />
                        </SelectTrigger>
                        <SelectContent>
                          {powTtls.map((o) => (
                            <SelectItem key={o.value} value={String(o.value)}>
                              {o.label}
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </Select>
                    </Field>
                  </div>
                  <p className="text-muted-foreground text-sm text-pretty">
                    {t("shield.challenge.trustedBots")}
                  </p>
                  <p className="text-muted-foreground text-sm text-pretty">
                    {t("shield.challenge.manifest")}
                  </p>
                </SheetSection>
                <SheetSection
                  title={t("shield.settings.fingerprints")}
                  description={t("shield.settings.fingerprintsHint")}
                  action={
                    <Switch
                      id="fp-enabled"
                      checked={fingerprints}
                      onCheckedChange={setFingerprints}
                      disabled={!shield.data}
                      aria-label={t("shield.settings.fingerprints")}
                    />
                  }
                />
                {message && (
                  <SheetSection>
                    <ErrorAlert>{message}</ErrorAlert>
                  </SheetSection>
                )}
              </>
            )}
          </form>
        </SheetBody>
        <SheetFooter>
          <FormActions
            form="shield-settings"
            busy={busy === "save"}
            disabled={!!busy || autoban.isPending}
            onCancel={() => onOpenChange?.(false)}
          >
            {t("common.save")}
          </FormActions>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
