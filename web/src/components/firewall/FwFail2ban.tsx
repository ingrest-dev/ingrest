import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import { useState } from "react";
import { Play, RotateCw, Square } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { controlFail2Ban, installFail2Ban, updateFail2Ban } from "@/api/gen";
import EmptyRow from "@/components/EmptyRow";
import FormFooter from "@/components/FormFooter";
import FormSection from "@/components/FormSection";
import JobLog from "@/components/JobLog";
import ListCard from "@/components/ListCard";
import SettingRow from "@/components/SettingRow";
import { ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import { Skeleton } from "@/components/ui/skeleton";
import { Switch } from "@/components/ui/switch";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { describeError, fieldErrors, notifySuccess } from "@/composables/feedback";
import { isSudoCanceled, withSudo } from "@/composables/sudo";
import { queries } from "@/queries";
import { banTtls } from "./fw";

export default function FwFail2ban() {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const status = useQuery(queries.fail2ban());
  const st = status.data;
  const [form, updateForm] = useImmer({
    maxretry: 5,
    minutes: 10,
    bantime: 3600,
    increment: true,
  });
  const [busy, setBusy] = useState("");
  const [error, setError] = useState("");
  const [fields, setFields] = useState<Record<string, string>>({});
  const [jobId, setJobId] = useState("");
  function reset() {
    const s = st?.settings;
    if (s)
      updateForm((d) => {
        Object.assign(d, {
          maxretry: s.maxretry,
          minutes: Math.round(s.findtime / 60),
          bantime: s.bantime,
          increment: s.increment,
        });
      });
  }
  const saved = JSON.stringify(st?.settings ?? null);
  const [seen, setSeen] = useState<string | null>(null);
  if (seen !== saved) {
    setSeen(saved);
    reset();
  }
  const body = {
    maxretry: Number(form.maxretry),
    findtime: Number(form.minutes) * 60,
    bantime: form.bantime,
    increment: form.increment,
  };
  const dirty = (() => {
    const s = st?.settings;
    if (!s) return false;
    const b = body;
    return (
      !st?.managed ||
      s.maxretry !== b.maxretry ||
      s.findtime !== b.findtime ||
      s.bantime !== b.bantime ||
      s.increment !== b.increment
    );
  })();
  const banTimes = banTtls(
    t,
    form.bantime,
    t("firewall.fail2ban.minutes", { n: Math.round(form.bantime / 60) }),
    [{ value: 600, label: t("firewall.fail2ban.minutes", { n: 10 }) }],
  );
  const hint = [t("firewall.fail2ban.hint"), st?.version && `v${st.version}`]
    .filter(Boolean)
    .join(" ");
  async function refresh() {
    await qc.invalidateQueries({
      queryKey: ["fail2ban"],
    });
  }
  async function run(key: string, fn: () => Promise<unknown>, done?: string) {
    setBusy(key);
    setError("");
    setFields({});
    try {
      await fn();
      await refresh();
      if (done) notifySuccess(done);
    } catch (err) {
      if (isSudoCanceled(err)) return;
      const fe = fieldErrors(err);
      setFields(fe.fields);
      setError(Object.keys(fe.fields).length ? "" : fe.message || describeError(err));
    } finally {
      setBusy("");
    }
  }
  function save() {
    return run(
      "save",
      () =>
        withSudo(() =>
          updateFail2Ban({
            body: body,
          }),
        ),
      t("firewall.fail2ban.saved"),
    );
  }
  function control(action: "start" | "stop" | "restart") {
    return run(action, () =>
      withSudo(() =>
        controlFail2Ban({
          body: {
            action,
          },
        }),
      ),
    );
  }
  function install() {
    return run("install", async () => {
      const res = await withSudo(() => installFail2Ban());
      setJobId(res.data.job_id);
    });
  }
  return status.isPending ? (
    <Skeleton className="h-40" />
  ) : status.isError ? (
    <ErrorAlert>{describeError(status.error)}</ErrorAlert>
  ) : st ? (
    <>
      {error ? <ErrorAlert>{error}</ErrorAlert> : null}
      {!st.installed ? (
        <FormSection title={t("firewall.fail2ban.title")} description={t("firewall.fail2ban.hint")}>
          {jobId ? (
            <JobLog jobId={jobId} maxHeight="45vh" onFinished={refresh} />
          ) : (
            <>
              <p className="text-sm text-pretty">{t("firewall.fail2ban.missing")}</p>
              {st.can_install ? (
                <div>
                  <Button disabled={!!busy} onClick={install}>
                    {t("firewall.fail2ban.install")}
                  </Button>
                </div>
              ) : (
                <p className="text-muted-foreground text-sm">{t("firewall.fail2ban.noInstall")}</p>
              )}
            </>
          )}
        </FormSection>
      ) : (
        <>
          <ListCard
            title={t("firewall.fail2ban.title")}
            description={hint}
            action={
              <>
                {st.running ? (
                  <Button
                    variant="outline"
                    disabled={!!busy}
                    onClick={() => {
                      void control("restart");
                    }}
                  >
                    <RotateCw />
                    {t("firewall.fail2ban.restart")}
                  </Button>
                ) : null}
                {st.running ? (
                  <Button
                    variant="outline"
                    disabled={!!busy}
                    onClick={() => {
                      void control("stop");
                    }}
                  >
                    <Square />
                    {t("firewall.fail2ban.stop")}
                  </Button>
                ) : (
                  <Button
                    disabled={!!busy}
                    onClick={() => {
                      void control("start");
                    }}
                  >
                    <Play />
                    {t("firewall.fail2ban.start")}
                  </Button>
                )}
              </>
            }
          >
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>{t("firewall.fail2ban.jail")}</TableHead>
                  <TableHead className="w-28 text-right">{t("firewall.fail2ban.failed")}</TableHead>
                  <TableHead className="w-28 text-right">{t("firewall.fail2ban.banned")}</TableHead>
                  <TableHead className="hidden w-32 text-right sm:table-cell">
                    {t("firewall.fail2ban.totalBanned")}
                  </TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {(st.jails ?? []).map((j) => (
                  <TableRow key={j.name}>
                    <TableCell className="font-mono">{j.name}</TableCell>
                    <TableCell className="text-right tabular-nums">{j.failed}</TableCell>
                    <TableCell className="text-right tabular-nums">{j.banned}</TableCell>
                    <TableCell className="hidden text-right tabular-nums sm:table-cell">
                      {j.total_banned}
                    </TableCell>
                  </TableRow>
                ))}
                {!st.jails?.length ? (
                  <TableRow className="hover:bg-transparent">
                    <TableCell colSpan={4} className="p-0">
                      <EmptyRow>
                        {st.running
                          ? t("firewall.fail2ban.noJails")
                          : t("firewall.fail2ban.stopped")}
                      </EmptyRow>
                    </TableCell>
                  </TableRow>
                ) : null}
              </TableBody>
            </Table>
          </ListCard>
          <FormSection
            title={t("firewall.fail2ban.sshJail")}
            description={
              st.managed ? t("firewall.fail2ban.managed") : t("firewall.fail2ban.external")
            }
            bodyClass="gap-0 p-0"
            footer={
              <FormFooter
                form="fail2ban-settings"
                dirty={dirty}
                busy={busy === "save"}
                onCancel={reset}
              />
            }
          >
            <form
              id="fail2ban-settings"
              onSubmit={(e) => {
                e.preventDefault();
                void save();
              }}
              className="contents"
            >
              <div className="flex flex-col divide-y">
                <SettingRow
                  label={t("firewall.fail2ban.maxretry")}
                  error={fields.maxretry}
                  htmlFor="f2b-maxretry"
                >
                  <Input
                    id="f2b-maxretry"
                    value={form.maxretry}
                    onChange={(e) =>
                      updateForm((d) => {
                        d.maxretry = Number(e.target.value);
                      })
                    }
                    type="number"
                    min={1}
                    max={1000}
                    className="w-24"
                  />
                </SettingRow>
                <SettingRow
                  label={t("firewall.fail2ban.findtime")}
                  error={fields.findtime}
                  htmlFor="f2b-window"
                >
                  <Input
                    id="f2b-window"
                    value={form.minutes}
                    onChange={(e) =>
                      updateForm((d) => {
                        d.minutes = Number(e.target.value);
                      })
                    }
                    type="number"
                    min={1}
                    max={10080}
                    className="w-24"
                  />
                </SettingRow>
                <SettingRow label={t("shield.settings.banFor")}>
                  <Select
                    value={String(form.bantime)}
                    onValueChange={(v) =>
                      updateForm((d) => {
                        d.bantime = Number(v);
                      })
                    }
                  >
                    <SelectTrigger aria-label={t("shield.settings.banFor")} className="w-40">
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      {banTimes.map((o) => (
                        <SelectItem key={o.value} value={String(o.value)}>
                          {o.label}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                </SettingRow>
                <SettingRow
                  label={t("firewall.fail2ban.increment")}
                  hint={t("firewall.fail2ban.incrementHint")}
                  htmlFor="f2b-increment"
                >
                  <Switch
                    id="f2b-increment"
                    checked={form.increment}
                    onCheckedChange={(v) =>
                      updateForm((d) => {
                        d.increment = v;
                      })
                    }
                  />
                </SettingRow>
                <p className="text-muted-foreground text-sm px-4 py-3.5">
                  {t("firewall.fail2ban.ignoreNote")}
                </p>
              </div>
            </form>
          </FormSection>
        </>
      )}
    </>
  ) : null;
}
