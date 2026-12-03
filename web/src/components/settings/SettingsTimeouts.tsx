import { useTranslation } from "react-i18next";
import { queries } from "@/queries";
import { useState } from "react";
import { RotateCcw, TriangleAlert } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { resetSessionTimeouts, setSessionTimeouts, type SessionTimeouts } from "@/api/gen";
import FormSection from "@/components/FormSection";
import { Alert, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import SettingRow from "@/components/SettingRow";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import { describeError, notifySuccess } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import { refreshSession } from "@/session";
import { duration } from "./ua";

type Key = keyof SessionTimeouts;
type Props = Record<string, never>;
export default function SettingsTimeouts(_props: Props) {
  const m = 60;
  const h = 3600;
  const d = 86400;
  const presets: Record<Key, number[]> = {
    absolute_timeout: [h, 4 * h, 8 * h, 12 * h, d, 3 * d, 7 * d, 14 * d, 30 * d, 90 * d],
    idle_timeout: [5 * m, 15 * m, 30 * m, h, 2 * h, 4 * h, 8 * h, d, 7 * d],
    sudo_timeout: [m, 5 * m, 10 * m, 15 * m, 30 * m, h, 2 * h, 4 * h],
  };
  const keys: Key[] = ["absolute_timeout", "idle_timeout", "sudo_timeout"];
  const { t } = useTranslation();
  const qc = useQueryClient();
  const account = useQuery(queries.account());
  const sessions = useQuery(queries.sessions());
  const saved: SessionTimeouts | undefined = (() => {
    const a = account.data;
    return (
      a && {
        absolute_timeout: a.absolute_timeout,
        idle_timeout: a.idle_timeout,
        sudo_timeout: a.sudo_timeout,
      }
    );
  })();
  const defaults = account.data?.timeout_defaults;
  const [form, setForm] = useState<SessionTimeouts>({
    absolute_timeout: 0,
    idle_timeout: 0,
    sudo_timeout: 0,
  });
  const [busy, setBusy] = useState("");
  const [message, setMessage] = useState("");
  function reset() {
    if (saved)
      setForm({
        ...saved,
      });
    setMessage("");
  }
  const [prevAccount, setPrevAccount] = useState<typeof account.data | null>(null);
  if (account.data !== prevAccount) {
    setPrevAccount(account.data);
    reset();
  }
  const same = (a?: SessionTimeouts, b?: SessionTimeouts) =>
    !!a && !!b && keys.every((k) => a[k] === b[k]);
  const dirty = !!saved && !same(form, saved);
  const isDefault = same(saved, defaults);
  function options(k: Key) {
    const out = new Set(presets[k]);
    for (const v of [saved?.[k], defaults?.[k]]) if (v) out.add(v);
    return [...out].sort((x, y) => x - y);
  }
  const fields = keys.map((k) => ({
    key: k,
    value: String(form[k]),
  }));
  const idleTooLong = form.idle_timeout > form.absolute_timeout;
  const signedOut = (() => {
    if (!saved || form.absolute_timeout >= saved.absolute_timeout) return 0;
    const cutoff = Date.now() - form.absolute_timeout * 1000;
    return (sessions.data ?? []).filter((s) => Date.parse(s.created_at) < cutoff).length;
  })();
  const currentOut = (() => {
    const cur = sessions.data?.find((s) => s.current);
    return (
      !!cur &&
      signedOut > 0 &&
      Date.parse(cur.created_at) < Date.now() - form.absolute_timeout * 1000
    );
  })();
  async function run(
    key: string,
    fn: () => Promise<{
      data: SessionTimeouts;
    }>,
  ) {
    setBusy(key);
    setMessage("");
    try {
      const { data } = await withSudo(fn);
      qc.setQueryData(["account"], {
        ...account.data,
        ...data,
      });
      notifySuccess(t("settings.timeouts.saved"));
      await Promise.all([qc.invalidateQueries({ queryKey: ["sessions"] }), refreshSession()]);
    } catch (err) {
      setMessage(describeError(err));
    } finally {
      setBusy("");
    }
  }
  const save = () =>
    run("save", () =>
      setSessionTimeouts({
        body: form,
      }),
    );
  const restore = () => run("defaults", () => resetSessionTimeouts());
  return (
    <FormSection
      title={t("settings.timeouts.title")}
      description={t("settings.timeouts.hint")}
      bodyClass="gap-0 p-0"
      footer={
        <div className="flex justify-end gap-2 border-t px-4 py-3">
          {!isDefault && !dirty ? (
            <Button
              type="button"
              variant="outline"
              disabled={!!busy}
              onClick={restore}
              className="mr-auto"
            >
              {busy === "defaults" ? <Spinner swap /> : <RotateCcw />}
              {t("settings.timeouts.restore")}
            </Button>
          ) : null}
          {dirty ? (
            <Button type="button" variant="ghost" onClick={reset}>
              {t("common.cancel")}
            </Button>
          ) : null}
          <Button type="submit" form="settings-timeouts" disabled={!dirty || idleTooLong || !!busy}>
            {busy === "save" ? <Spinner /> : null}
            {t("common.save")}
          </Button>
        </div>
      }
    >
      {account.isPending ? (
        <Skeleton className="m-4 h-24" />
      ) : (
        <form
          id="settings-timeouts"
          onSubmit={(e) => {
            e.preventDefault();
            void save();
          }}
        >
          <div className="divide-y">
            {fields.map((f) => (
              <SettingRow
                key={f.key}
                label={t(`settings.timeouts.${f.key}`)}
                hint={t(`settings.timeouts.${f.key}Hint`)}
                htmlFor={`st-${f.key}`}
              >
                <Select
                  value={f.value}
                  onValueChange={(v) => setForm((p) => ({ ...p, [f.key]: Number(v) }))}
                >
                  <SelectTrigger id={`st-${f.key}`} className="w-44">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {options(f.key).map((o) => (
                      <SelectItem
                        key={o}
                        value={String(o)}
                        hint={o === defaults?.[f.key] ? t("settings.timeouts.default") : undefined}
                      >
                        {duration(o)}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </SettingRow>
            ))}
          </div>
          {idleTooLong || signedOut || message ? (
            <div className="flex flex-col gap-3 px-4 pb-4">
              {idleTooLong ? (
                <ErrorAlert>{t("settings.timeouts.idleTooLong")}</ErrorAlert>
              ) : signedOut ? (
                <Alert variant="warning">
                  <TriangleAlert />
                  <AlertDescription>
                    {currentOut
                      ? t("settings.timeouts.signsOutYou", { count: signedOut })
                      : t("settings.timeouts.signsOut", { count: signedOut })}
                  </AlertDescription>
                </Alert>
              ) : null}
              {message ? <ErrorAlert>{message}</ErrorAlert> : null}
            </div>
          ) : null}
        </form>
      )}
    </FormSection>
  );
}
