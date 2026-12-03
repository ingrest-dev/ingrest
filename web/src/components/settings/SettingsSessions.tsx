import { useTranslation } from "react-i18next";
import { queries } from "@/queries";
import { useState } from "react";
import { Dynamic } from "@/lib/dynamic";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { revokeOtherSessions, revokeSession } from "@/api/gen";
import ListCard from "@/components/ListCard";
import SettingsDevices from "@/components/settings/SettingsDevices";
import { ErrorAlert } from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import { formatDate, formatRelative } from "@/composables/datetime";
import { describeError, notifyError, notifySuccess } from "@/composables/feedback";
import SettingsTimeouts from "@/components/settings/SettingsTimeouts";
import { duration, parseUserAgent } from "./ua";

type Props = Record<string, never>;
export default function SettingsSessions(_props: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const account = useQuery(queries.account());
  const sessions = useQuery(queries.sessions());
  const [busy, setBusy] = useState("");
  const items = [...(sessions.data ?? [])]
    .sort(
      (x, y) =>
        Number(y.current) - Number(x.current) ||
        Date.parse(y.last_seen_at) - Date.parse(x.last_seen_at),
    )
    .map((s) => ({
      ...s,
      device: parseUserAgent(s.user_agent),
    }));
  const others = items.filter((s) => !s.current).length;
  const hint = (() => {
    const a = account.data;
    return a
      ? t("settings.sessions.hint", {
          max: duration(a.absolute_timeout),
          idle: duration(a.idle_timeout),
          sudo: duration(a.sudo_timeout),
        })
      : "";
  })();
  async function run(key: string, fn: () => Promise<unknown>, message: string) {
    setBusy(key);
    try {
      await fn();
      notifySuccess(message);
      await qc.invalidateQueries({
        queryKey: ["sessions"],
      });
    } catch (err) {
      notifyError(err);
    } finally {
      setBusy("");
    }
  }
  return (
    <div className="flex flex-col gap-6">
      <SettingsTimeouts />
      <ListCard
        title={t("settings.sessions.title")}
        description={hint}
        action={
          <Button
            variant="outline"
            disabled={!others || busy === "others"}
            onClick={() => {
              void run("others", () => revokeOtherSessions(), t("settings.sessions.othersRevoked"));
            }}
          >
            {busy === "others" ? <Spinner /> : null}
            {t("settings.sessions.revokeOthers")}
          </Button>
        }
      >
        {sessions.isPending ? (
          <Skeleton className="m-4 h-12" />
        ) : sessions.isError ? (
          <ErrorAlert className="m-4 w-auto">{describeError(sessions.error)}</ErrorAlert>
        ) : (
          items.map((s) => (
            <div
              key={s.id}
              className="border-accent flex flex-wrap items-center gap-3 border-b px-4 py-3 last:border-b-0"
            >
              <Dynamic
                is={s.device.icon}
                className="text-foreground/80 mt-px size-4.5 shrink-0 self-start"
              />
              <div className="flex min-w-[200px] flex-1 flex-col gap-0.5">
                <span title={s.user_agent} className="flex items-center gap-2 text-sm font-medium">
                  <span className="truncate">{s.device.label}</span>
                  {s.current ? <Badge>{t("settings.sessions.this")}</Badge> : null}
                </span>
                <span className="text-muted-foreground text-xs">
                  <span className="font-mono">{s.ip}</span>
                  {" · "}
                  {t("settings.sessions.signedIn", {
                    at: formatRelative(s.created_at),
                  })}
                </span>
              </div>
              <span title={formatDate(s.last_seen_at)} className="text-muted-foreground text-xs">
                {s.current ? t("settings.sessions.now") : formatRelative(s.last_seen_at)}
              </span>
              {!s.current ? (
                <Button
                  variant="outline"
                  disabled={busy === s.id}
                  onClick={() => {
                    void run(
                      s.id,
                      () =>
                        revokeSession({
                          path: {
                            id: s.id,
                          },
                        }),
                      t("settings.sessions.revoked"),
                    );
                  }}
                >
                  {busy === s.id ? <Spinner /> : null}
                  {t("settings.sessions.revoke")}
                </Button>
              ) : null}
            </div>
          ))
        )}
      </ListCard>
      <SettingsDevices />
    </div>
  );
}
