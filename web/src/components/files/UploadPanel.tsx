import { useIntervalFn } from "@/lib/hooks";
import { useTranslation } from "react-i18next";
import { useRef, useState } from "react";
import { cn } from "@/lib/utils";
import { CircleAlert, CircleCheck, Clock, Files, Upload, X } from "lucide-react";
import { formatSize } from "@/components/files/files";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Progress } from "@/components/ui/progress";
import { nodeLabel, useNode } from "@/composables/node";
import { useNodes } from "@/composables/nodeSwitch";
import { useUploadItems, useUploads, type UploadItem } from "@/composables/uploads";

export default function UploadPanel() {
  const { t } = useTranslation();
  const up = useUploads();
  const items = useUploadItems();
  const node = useNode();
  const nodes = useNodes();
  const server = (id: string) => nodeLabel(nodes.data?.find((n) => n.id === id)) || id;
  function pct(sent: number, size: number) {
    return size ? Math.min(100, Math.round((sent / size) * 100)) : 100;
  }
  const label = (u: UploadItem) =>
    u.bundle
      ? t("files.uploads.bundle", { count: u.count })
      : u.rel
        ? `${u.rel}/${u.name}`
        : u.name;
  const active = items.filter((u) => u.state === "queued" || u.state === "uploading");
  const total = (() => {
    let files = 0;
    let done = 0;
    let size = 0;
    let sent = 0;
    for (const u of items) {
      if (u.state === "canceled" || u.state === "error") continue;
      files += u.count;
      size += u.size;
      sent += u.sent;
      if (u.state === "done") done += u.count - u.skipped;
    }
    return {
      files,
      done,
      size,
      sent,
    };
  })();
  const [speed, setSpeed] = useState(0);
  const last = useRef({ at: 0, sent: 0 });
  const [wasActive, setWasActive] = useState(active.length);
  if (wasActive !== active.length) {
    setWasActive(active.length);
    if (!active.length) setSpeed(0);
  }
  useIntervalFn(() => {
    const now = Date.now();
    const sent = total.sent;
    if (!active.length) {
      last.current = { at: 0, sent: 0 };
      return;
    }
    if (last.current.at) {
      const cur = Math.max(0, ((sent - last.current.sent) * 1000) / (now - last.current.at));
      setSpeed(speed ? speed * 0.6 + cur * 0.4 : cur);
    }
    last.current = { at: now, sent };
  }, 1000);
  const eta = (() => {
    if (speed < 1) return "";
    const s = Math.ceil((total.size - total.sent) / speed);
    return s < 60
      ? t("files.uploads.seconds", { n: s })
      : t("files.uploads.minutes", { n: Math.ceil(s / 60) });
  })();
  return items.length ? (
    <Card className="fixed right-4 bottom-[calc(1rem+var(--bottom-nav,0px))] z-40 w-[360px] max-w-[calc(100vw-2rem)] gap-0 overflow-hidden py-0 shadow-lg">
      <div className="flex flex-col gap-1.5 border-b px-3.5 py-2.5">
        <div className="flex items-center gap-2 text-xs font-medium">
          <Upload className="text-muted-foreground size-3.5" />
          <span className="flex-1">
            {t("files.uploads.progress", { n: total.files, done: total.done })}
          </span>
          {active.length ? (
            <Button
              variant="ghost"
              size="xs"
              onClick={() => {
                up.cancelAll();
              }}
              className="-mr-1.5"
            >
              {t("files.uploads.cancelAll")}
            </Button>
          ) : null}
        </div>
        {active.length ? (
          <>
            <Progress
              aria-label={`${Math.round(pct(total.sent, total.size) ?? 0)}%`}
              value={pct(total.sent, total.size)}
            />
            <div className="text-muted-foreground flex justify-between text-xs tabular-nums">
              <span>
                {formatSize(total.sent)}
                {" / "}
                {formatSize(total.size)}
              </span>
              {speed >= 1 ? (
                <span>
                  {formatSize(speed)}
                  {"/s · "}
                  {eta}
                </span>
              ) : null}
            </div>
          </>
        ) : null}
      </div>
      <div className="flex max-h-64 flex-col overflow-auto">
        {items.map((u) => (
          <div key={u.id} className="flex flex-col gap-1.5 border-b px-3.5 py-2.5 last:border-0">
            <div className="flex items-center gap-2">
              {u.state === "done" && !u.skipped ? (
                <CircleCheck className="text-success size-3.5 shrink-0" />
              ) : u.state === "error" || u.skipped ? (
                <CircleAlert
                  className={cn([
                    "size-3.5 shrink-0",
                    u.state === "error" ? "text-destructive-fg" : "text-warning-fg",
                  ])}
                />
              ) : u.state === "queued" ? (
                <Clock className="text-muted-foreground size-3.5 shrink-0" />
              ) : u.bundle ? (
                <Files className="text-muted-foreground size-3.5 shrink-0" />
              ) : null}
              <span title={`${u.dir}/${label(u)}`} className="min-w-0 flex-1 truncate text-xs">
                {label(u)}
                {u.node !== node ? (
                  <span className="text-muted-foreground">{` · ${server(u.node)}`}</span>
                ) : null}
              </span>
              <span className="text-muted-foreground shrink-0 text-xs tabular-nums">
                {u.state === "uploading" ? `${pct(u.sent, u.size)}%` : formatSize(u.size)}
              </span>
              <Button
                variant="ghost"
                size="icon-xs"
                aria-label={t("common.cancel")}
                onClick={() => {
                  up.cancel(u);
                }}
              >
                <X />
              </Button>
            </div>
            {u.state === "uploading" ? (
              <Progress
                aria-label={`${Math.round(pct(u.sent, u.size) ?? 0)}%`}
                value={pct(u.sent, u.size)}
              />
            ) : null}
            {u.state === "error" || u.skipped ? (
              <div className="flex items-center gap-2">
                <span
                  title={u.error}
                  className={cn([
                    "min-w-0 flex-1 truncate text-xs",
                    u.state === "error" ? "text-destructive-fg" : "text-warning-fg",
                  ])}
                >
                  {u.skipped
                    ? t("files.uploads.skipped", { count: u.skipped })
                    : u.code === "exists"
                      ? t("files.uploads.exists")
                      : u.error}
                </span>
                {u.code === "exists" || u.skipped ? (
                  <Button
                    variant="outline"
                    size="xs"
                    onClick={() => {
                      up.replace(u);
                    }}
                  >
                    {t("files.uploads.replace")}
                  </Button>
                ) : null}
              </div>
            ) : null}
          </div>
        ))}
      </div>
    </Card>
  ) : null;
}
