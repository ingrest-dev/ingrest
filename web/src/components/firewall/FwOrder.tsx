import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import { useState } from "react";
import { RouterLink } from "@/lib/nav";
import { traceFirewall, type Trace } from "@/api/gen";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Card } from "@/components/ui/card";
import { Field, FieldError, FieldLabel } from "@/components/ui/field";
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
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody, SheetSection } from "@/components/kit/sheet-layout";
import { Spinner } from "@/components/kit/spinner";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { describeError } from "@/composables/feedback";
import { orderSteps, stepTone, type OrderCounts } from "./fw";
import { Badge } from "@/components/kit/badge";
import { toneBadge } from "@/components/status";

type Props = {
  counts: OrderCounts;
} & { open?: boolean; onOpenChange?: (value: boolean) => void };
export default function FwOrder({ counts, open = false, onOpenChange }: Props) {
  const { t } = useTranslation();
  const [form, updateForm] = useImmer({
    address: "",
    port: 22 as number | "",
    protocol: "tcp" as "tcp" | "udp",
    forward: false,
  });
  const [result, setResult] = useState<Trace>();
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const rows = orderSteps(counts, result).map((s) => ({
    ...s,
    tone: stepTone(s.verdict),
  }));
  const decided = (() => {
    const r = result;
    if (!r) return "";
    if (!r.allowed) return t("firewall.order.dropped");
    return t(r.enabled ? "firewall.order.allowed" : "firewall.order.off");
  })();
  const deciding = (() => {
    const r = result;
    const last = r?.steps.at(-1);
    if (!r || !last || (r.allowed && !r.enabled)) return "";
    return t(`firewall.order.steps.${last.step}`);
  })();
  const where = (() => {
    const r = result;
    if (!r) return "";
    return [r.country, r.asn ? `AS${r.asn}` : ""].filter(Boolean).join(" · ");
  })();
  const [wasOpen, setWasOpen] = useState(open);
  if (wasOpen !== open) {
    setWasOpen(open);
    setResult(undefined);
    setError("");
  }
  function edit(fn: (d: typeof form) => void) {
    updateForm(fn);
    setResult(undefined);
    setError("");
  }
  async function check() {
    setBusy(true);
    setError("");
    try {
      const { data } = await traceFirewall({
        query: {
          ...form,
          port: Number(form.port),
        },
      });
      setResult(data);
    } catch (err) {
      setResult(undefined);
      setError(describeError(err));
    } finally {
      setBusy(false);
    }
  }
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent>
        <SheetHeader>
          <SheetTitle>{t("firewall.order.title")}</SheetTitle>
          <SheetDescription>{t("firewall.order.hint")}</SheetDescription>
        </SheetHeader>
        <SheetBody>
          <SheetSection>
            <form
              onSubmit={(e) => {
                e.preventDefault();
                void check();
              }}
              className="flex flex-col gap-4"
            >
              <div className="grid grid-cols-[minmax(0,1fr)_96px_96px] gap-3">
                <Field>
                  <FieldLabel htmlFor="fw-trace-address">{t("firewall.order.address")}</FieldLabel>
                  <Input
                    className="font-mono"
                    id="fw-trace-address"
                    value={form.address}
                    onChange={(e) =>
                      edit((d) => {
                        d.address = e.target.value;
                      })
                    }
                    placeholder="203.0.113.5"
                  />
                </Field>
                <Field>
                  <FieldLabel htmlFor="fw-trace-port">{t("firewall.order.port")}</FieldLabel>
                  <Input
                    id="fw-trace-port"
                    value={form.port}
                    onChange={(e) =>
                      edit((d) => {
                        d.port = e.target.value === "" ? "" : Number(e.target.value);
                      })
                    }
                    type="number"
                    min={1}
                    max={65535}
                  />
                </Field>
                <Field>
                  <FieldLabel htmlFor="fw-trace-protocol">{t("firewall.protocol")}</FieldLabel>
                  <Select
                    value={form.protocol}
                    onValueChange={(v) =>
                      edit((d) => {
                        d.protocol = v as "tcp" | "udp";
                      })
                    }
                  >
                    <SelectTrigger id="fw-trace-protocol">
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value="tcp">TCP</SelectItem>
                      <SelectItem value="udp">UDP</SelectItem>
                    </SelectContent>
                  </Select>
                </Field>
              </div>
              <div className="flex items-center justify-between gap-3">
                <label className="flex items-center gap-2 text-xs">
                  <Checkbox
                    checked={form.forward}
                    onCheckedChange={(v) =>
                      edit((d) => {
                        d.forward = v === true;
                      })
                    }
                  />
                  {t("firewall.order.published")}
                </label>
                <Button variant="outline" type="submit" disabled={busy || !form.address.trim()}>
                  {busy ? <Spinner /> : null}
                  {t("firewall.order.check")}
                </Button>
              </div>
              {error ? <FieldError>{error}</FieldError> : null}
              {result ? (
                <p className="text-sm">
                  <span className="font-medium">{decided}</span>
                  {deciding ? (
                    <span className="text-muted-foreground">
                      {" · "}
                      {deciding}
                    </span>
                  ) : null}
                  {where ? (
                    <span className="text-muted-foreground">
                      {" · "}
                      {where}
                    </span>
                  ) : null}
                </p>
              ) : null}
            </form>
          </SheetSection>
          <SheetSection>
            <Card className="py-0">
              <Table>
                <TableHeader>
                  <TableRow className="hover:bg-transparent">
                    <TableHead className="w-8">#</TableHead>
                    <TableHead>{t("firewall.order.columns.step")}</TableHead>
                    <TableHead className="text-right">
                      {t("firewall.order.columns.entries")}
                    </TableHead>
                    {result ? <TableHead>{t("firewall.order.columns.result")}</TableHead> : null}
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {rows.map((s, i) => (
                    <TableRow key={s.step}>
                      <TableCell className="text-muted-foreground tabular-nums">{i + 1}</TableCell>
                      <TableCell className="max-w-0 w-full text-sm">
                        <RouterLink
                          to={{
                            hash: `#${s.tab}`,
                          }}
                          onClick={() => {
                            onOpenChange?.(false);
                          }}
                          className="block truncate font-medium hover:underline"
                        >
                          {t(`firewall.order.steps.${s.step}`)}
                        </RouterLink>
                        {s.why ? (
                          <p className="text-muted-foreground truncate text-xs">{s.why}</p>
                        ) : null}
                      </TableCell>
                      <TableCell className="text-muted-foreground text-right tabular-nums">
                        {s.count}
                      </TableCell>
                      {result ? (
                        <TableCell>
                          {s.verdict ? (
                            <Badge variant={toneBadge[s.tone ?? "off"]}>
                              {t(`firewall.order.verdicts.${s.verdict}`)}
                            </Badge>
                          ) : null}
                        </TableCell>
                      ) : null}
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            </Card>
            <p className="text-muted-foreground text-sm">{t("firewall.order.sites")}</p>
          </SheetSection>
        </SheetBody>
      </SheetContent>
    </Sheet>
  );
}
