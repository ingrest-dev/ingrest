import EmptyRow from "@/components/EmptyRow";
import { useTranslation } from "react-i18next";
import { useState } from "react";
import { Dynamic } from "@/lib/dynamic";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { forgetAllTrustedDevices, forgetTrustedDevice, listTrustedDevices } from "@/api/gen";
import ListCard from "@/components/ListCard";
import { ErrorAlert } from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import { formatDate, formatRelative } from "@/composables/datetime";
import { describeError, notifyError, notifySuccess } from "@/composables/feedback";
import { parseUserAgent } from "./ua";

type Props = Record<string, never>;
export default function SettingsDevices(_props: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const devices = useQuery({
    queryKey: ["trusted-devices"],
    queryFn: async () => (await listTrustedDevices()).data.items,
  });
  const [busy, setBusy] = useState("");
  const items = [...(devices.data ?? [])]
    .sort(
      (x, y) =>
        Number(y.current) - Number(x.current) ||
        Date.parse(y.last_used_at) - Date.parse(x.last_used_at),
    )
    .map((d) => ({
      ...d,
      device: parseUserAgent(d.user_agent),
    }));
  async function run(key: string, fn: () => Promise<unknown>, message: string) {
    setBusy(key);
    try {
      await fn();
      notifySuccess(message);
      await qc.invalidateQueries({
        queryKey: ["trusted-devices"],
      });
    } catch (err) {
      notifyError(err);
    } finally {
      setBusy("");
    }
  }
  return (
    <ListCard
      title={t("settings.devices.title")}
      description={t("settings.devices.hint")}
      action={
        <Button
          variant="outline"
          disabled={!items.length || busy === "all"}
          onClick={() => {
            void run("all", () => forgetAllTrustedDevices(), t("settings.devices.allForgotten"));
          }}
        >
          {busy === "all" ? <Spinner /> : null}
          {t("settings.devices.forgetAll")}
        </Button>
      }
    >
      {devices.isPending ? (
        <Skeleton className="m-4 h-12" />
      ) : devices.isError ? (
        <ErrorAlert className="m-4 w-auto">{describeError(devices.error)}</ErrorAlert>
      ) : !items.length ? (
        <EmptyRow className="py-4">{t("settings.devices.empty")}</EmptyRow>
      ) : (
        items.map((d) => (
          <div
            key={d.id}
            className="border-accent flex flex-wrap items-center gap-3 border-b px-4 py-3 last:border-b-0"
          >
            <Dynamic
              is={d.device.icon}
              className="text-foreground/80 mt-px size-4.5 shrink-0 self-start"
            />
            <div className="flex min-w-[200px] flex-1 flex-col gap-0.5">
              <span title={d.user_agent} className="flex items-center gap-2 text-sm font-medium">
                <span className="truncate">{d.device.label}</span>
                {d.current ? <Badge>{t("settings.sessions.this")}</Badge> : null}
              </span>
              <span className="text-muted-foreground text-xs">
                <span className="font-mono">{d.ip}</span>
                {" · "}
                <span title={formatDate(d.last_used_at)}>
                  {t("settings.devices.used", {
                    at: formatRelative(d.last_used_at),
                  })}
                </span>
              </span>
            </div>
            <span className="text-muted-foreground text-xs">
              {t("settings.devices.until", {
                at: formatDate(d.expires_at),
              })}
            </span>
            <Button
              variant="outline"
              disabled={busy === d.id}
              onClick={() => {
                void run(
                  d.id,
                  () =>
                    forgetTrustedDevice({
                      path: {
                        id: d.id,
                      },
                    }),
                  t("settings.devices.forgotten"),
                );
              }}
            >
              {busy === d.id ? <Spinner /> : null}
              {t("settings.devices.forget")}
            </Button>
          </div>
        ))
      )}
    </ListCard>
  );
}
