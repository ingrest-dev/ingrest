import EmptyRow from "@/components/EmptyRow";
import { useOrderWhileOpen } from "@/lib/hooks";
import { useTranslation } from "react-i18next";
import { useRouter, RouterLink } from "@/lib/nav";
import { useState } from "react";
import { cn } from "@/lib/utils";
import { Dynamic } from "@/lib/dynamic";
import { Bell, CircleCheck } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  listNotifications,
  readNotifications,
  type AlertNotification,
  type AlertNotifications,
} from "@/api/gen";
import SegmentedControl from "@/components/SegmentedControl";
import { fallbackIcon, kindIcons, severityTones } from "@/components/alerts/alerts";
import { Button } from "@/components/ui/button";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import { formatDate, formatRelative } from "@/composables/datetime";
import { notifyError } from "@/composables/feedback";
import { RowButton } from "@/components/kit/row-button";

export default function NotificationsPopover() {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const router = useRouter();
  const [open, setOpen] = useState(false);
  const [tab, setTab] = useState<"unread" | "all">("unread");
  const data = useQuery({
    queryKey: ["notifications"],
    queryFn: async () => (await listNotifications()).data,
    refetchInterval: 60_000,
  });
  const unread = data.data?.unread ?? 0;
  const firing = (data.data?.items ?? []).some((n) => n.status === "firing" && !n.read);
  const items = useOrderWhileOpen(
    (data.data?.items ?? []).filter((n) => tab === "all" || !n.read),
    (n) => n.id,
    open,
  );
  const tabs = [
    {
      value: "unread",
      label: t("shell.notifications.unread", { n: unread }),
    },
    {
      value: "all",
      label: t("shell.notifications.all"),
    },
  ];
  const footer = (() => {
    const d = data.data;
    if (!d) return "";
    const parts: string[] = [
      d.channels.length
        ? t("shell.notifications.channels", {
            list: d.channels.join(", "),
          })
        : t("shell.notifications.noChannels"),
    ];
    if (d.quiet.enabled)
      parts.push(
        t("shell.notifications.quiet", {
          from: d.quiet.from,
          to: d.quiet.to,
        }),
      );
    return parts.join(" · ");
  })();
  async function mark(body: { ids?: string[]; all?: boolean }) {
    qc.setQueryData(
      ["notifications"],
      (old: AlertNotifications | undefined) =>
        old && {
          ...old,
          unread: body.all
            ? 0
            : Math.max(
                0,
                old.unread -
                  (body.ids ?? []).filter((id) => old.items.some((n) => n.id === id && !n.read))
                    .length,
              ),
          items: old.items.map((n) =>
            body.all || body.ids?.includes(n.id)
              ? {
                  ...n,
                  read: true,
                }
              : n,
          ),
        },
    );
    try {
      await readNotifications({
        body,
      });
    } catch (err) {
      notifyError(err);
      void qc.invalidateQueries({
        queryKey: ["notifications"],
      });
    }
  }
  function resolved(n: AlertNotification) {
    return n.status === "resolved" && n.resolved_at !== n.started_at;
  }
  function openItem(n: AlertNotification) {
    if (!n.read)
      void mark({
        ids: [n.id],
      });
    setOpen(false);
    void router.push(n.link || "/alerts");
  }
  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger
        render={
          <Button
            variant="ghost"
            size="icon"
            title={t("shell.notifications.title")}
            aria-label={t("shell.notifications.title")}
            className="relative"
          />
        }
      >
        <Bell />
        {unread > 0 && (
          <span
            className={cn([
              "ring-background absolute top-1.5 right-1.5 size-2 rounded-full ring-2",
              firing ? "bg-destructive" : "bg-info",
            ])}
          />
        )}
      </PopoverTrigger>
      <PopoverContent
        align="end"
        initialFocus={(type) => type === "keyboard"}
        className="flex w-[400px] max-w-[calc(100vw-1.5rem)] flex-col gap-0 overflow-hidden rounded-xl p-0"
      >
        <div className="flex items-center gap-2 border-b px-3.5 py-3">
          <span className="font-semibold">{t("shell.notifications.title")}</span>
          <SegmentedControl
            value={tab}
            onValueChange={(v) => setTab(v as "unread" | "all")}
            options={tabs}
            size="sm"
            className="ml-2"
          />
          <Button
            variant="ghost"
            size="xs"
            disabled={!unread}
            onClick={() => {
              void mark({
                all: true,
              });
            }}
            className="ml-auto"
          >
            {t("shell.notifications.readAll")}
          </Button>
        </div>
        <div className="flex max-h-[420px] flex-col overflow-auto">
          {items.map((n) => (
            <RowButton
              key={n.id}
              onClick={() => {
                openItem(n);
              }}
              className="hover:bg-muted/50 border-accent flex gap-3 border-b px-3.5 py-3 text-left"
            >
              <span
                className={cn([
                  "flex size-7 shrink-0 items-center justify-center rounded-lg border",
                  resolved(n)
                    ? "bg-success/10 text-success border-transparent"
                    : severityTones[n.severity],
                ])}
              >
                {resolved(n) ? (
                  <CircleCheck className="size-3.5" />
                ) : (
                  <Dynamic is={kindIcons[n.rule_kind] ?? fallbackIcon} className="size-3.5" />
                )}
              </span>
              <span className="flex min-w-0 flex-1 flex-col gap-0.5">
                <span className="flex items-baseline gap-3">
                  <span
                    className={cn([
                      "flex-1 text-xs leading-snug",
                      n.read ? "font-medium" : "font-semibold",
                    ])}
                  >
                    {n.title}
                  </span>
                  <span
                    title={formatDate(n.started_at)}
                    className="text-muted-foreground shrink-0 text-xs whitespace-nowrap"
                  >
                    {formatRelative(n.started_at)}
                  </span>
                </span>
                {(n.detail || resolved(n)) && (
                  <span className="text-muted-foreground text-xs leading-snug">
                    {resolved(n) && (
                      <>
                        {t("shell.notifications.resolved")}
                        {n.detail && " · "}
                      </>
                    )}
                    {n.detail}
                  </span>
                )}
              </span>
              {!n.read && <span className="bg-info mt-1.5 size-1.5 shrink-0 rounded-full" />}
            </RowButton>
          ))}
          {data.isSuccess && !items.length && (
            <EmptyRow className="py-6">
              {tab === "unread"
                ? t("shell.notifications.noneUnread")
                : t("shell.notifications.none")}
            </EmptyRow>
          )}
        </div>
        <div className="text-muted-foreground flex items-center justify-between gap-3 px-3.5 py-2.5 text-xs">
          <span className="truncate">{footer}</span>
          <RouterLink
            to="/alerts"
            onClick={() => {
              setOpen(false);
            }}
            className="text-foreground shrink-0 font-medium"
          >
            {t("shell.notifications.allAlerts")}
          </RouterLink>
        </div>
      </PopoverContent>
    </Popover>
  );
}
