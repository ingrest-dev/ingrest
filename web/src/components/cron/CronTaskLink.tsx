import { useTranslation } from "react-i18next";
import { CalendarClock, CalendarOff } from "lucide-react";
import { useQuery } from "@tanstack/react-query";
import { listSystemTasks } from "@/api/gen";
import { cn } from "@/lib/utils";
import { Dynamic } from "@/lib/dynamic";
import { TextLink } from "@/components/kit/text-button";
import { everyText } from "@/components/cron/cron";

type Props = {
  task: string;
  check?: boolean;
  className?: string;
};
export default function CronTaskLink({ task, check, className }: Props) {
  const { t } = useTranslation();
  const system = useQuery({
    queryKey: ["cron", "system"],
    queryFn: async () => (await listSystemTasks()).data.items,
  });
  const item = system.data?.find((x) => x.key === task);
  return (
    <TextLink
      muted
      to={{ path: "/cron", query: { task } }}
      title={t("cron.link.title")}
      className={cn(["whitespace-nowrap", className])}
    >
      <Dynamic is={item?.paused ? CalendarOff : CalendarClock} />
      {item
        ? item.paused
          ? t(check ? "cron.link.checkPaused" : "cron.link.paused")
          : t(check ? "cron.link.check" : "cron.link.on", {
              every: everyText(item.every_seconds).toLowerCase(),
            })
        : t("cron.link.title")}
      {" →"}
    </TextLink>
  );
}
