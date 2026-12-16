import { useState } from "react";
import { produce } from "immer";
import { useTranslation } from "react-i18next";
import { RouterLink } from "@/lib/nav";
import { TriangleAlert } from "lucide-react";
import { useQuery } from "@tanstack/react-query";
import type { LogEntry, Spec } from "@/api/gen";
import FormSection from "@/components/FormSection";
import ListCard from "@/components/ListCard";
import LogView from "@/components/LogView";
import SegmentedControl from "@/components/SegmentedControl";
import { useSiteEditor } from "@/components/sites/editor";
import { Alert, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldGroup,
  FieldLabel,
} from "@/components/ui/field";
import { Skeleton } from "@/components/ui/skeleton";
import { Switch } from "@/components/ui/switch";
import { describeError } from "@/composables/feedback";
import { useNodeCompat } from "@/composables/nodeSwitch";
import { queries, SITE_LOG_LINES } from "@/queries";

type Entry = LogEntry & { seq: number };
type Log = { entries: Entry[]; seen: Set<string>; seq: number };

function merge(log: Log, list: LogEntry[]): Log {
  const seen = new Set(log.seen);
  let seq = log.seq;
  const fresh = list.filter((e) => !seen.has(e.id));
  for (const e of fresh) seen.add(e.id);
  const entries = [...log.entries, ...fresh.map((e) => ({ ...e, seq: seq++ }))].slice(
    -SITE_LOG_LINES,
  );
  return { entries, seen, seq };
}

export default function SiteLogs() {
  const { t } = useTranslation();
  const { site, draft, setDraft } = useSiteEditor();
  const spec = draft.spec;
  function setLogs(fn: (logs: NonNullable<Spec["logs"]>) => void) {
    setDraft(
      produce((d) => {
        fn((d.spec.logs ??= {}));
      }),
    );
  }
  const off = !!spec.logs?.off;
  const setOff = (v: boolean) =>
    setLogs((l) => {
      l.off = v || undefined;
      if (v) l.skip_static = undefined;
    });
  const skip = !!spec.logs?.skip_static;
  const setSkip = (v: boolean) =>
    setLogs((l) => {
      l.skip_static = v || undefined;
    });
  const { compat } = useNodeCompat();
  const canSkip = skip || (site.type !== "redirect" && !spec.custom && compat !== "behind");
  const file = spec.logs?.file ?? "none";
  const setFile = (v: string) =>
    setLogs((l) => {
      l.file = v === "none" ? undefined : (v as "json");
      if (!l.file) l.unbuffered = undefined;
    });
  const level = spec.logs?.error_level ?? "none";
  const setLevel = (v: string) =>
    setLogs((l) => {
      l.error_level = v === "none" ? undefined : (v as "warn");
    });
  const buffered = !spec.logs?.unbuffered;
  const setBuffered = (v: boolean) =>
    setLogs((l) => {
      l.unbuffered = v ? undefined : true;
    });
  const name = site.name;
  const recent = useQuery(queries.siteLogs(name));
  const [log, setLog] = useState<Log>(() =>
    merge({ entries: [], seen: new Set(), seq: 0 }, recent.data?.lines ?? []),
  );
  const entries = log.entries;
  const [seenRecent, setSeenRecent] = useState(recent.data);
  if (recent.data !== seenRecent) {
    setSeenRecent(recent.data);
    if (recent.data)
      setLog(merge({ entries: [], seen: new Set(), seq: log.seq }, recent.data.lines));
  }
  const tail = useQuery({
    ...queries.siteLogsTail(name, () => entries.at(-1)?.t ?? recent.data!.to),
    enabled: !!recent.data,
  });
  const [seenTail, setSeenTail] = useState(tail.data);
  if (tail.data !== seenTail) {
    setSeenTail(tail.data);
    const d = tail.data;
    if (d) setLog((l) => merge(l, d.lines));
  }
  const lines = entries.map((e) => ({
    at: e.t,
    line: e.msg,
    seq: e.seq,
    level: e.level,
  }));
  const web = recent.data?.sources.find((s) => s.source === "web");
  const hint = (() => {
    const d = recent.data;
    const parts: string[] = [t("sites.logs.recentHint")];
    parts.push(t("sites.logs.recentDelay"));
    if (site.spec.logs?.skip_static) parts.push(t("sites.logs.recentStatic"));
    if (d && d.matched > d.lines.length)
      parts.push(t("sites.logs.recentCapped", { n: d.lines.length, total: d.matched }));
    if (web?.truncated) parts.push(t("sites.logs.recentTruncated"));
    return parts.join(" · ");
  })();
  const problem =
    web?.error || recent.data?.backend_error || (tail.isError ? describeError(tail.error) : "");
  const empty = (() => {
    if (web?.error) return t("sites.logs.recentUnread");
    if (site.spec.logs?.off) return t("sites.logs.recentOff");
    if (site.spec.custom) return t("sites.logs.recentDetached");
    return t("sites.logs.recentEmpty");
  })();
  return (
    <>
      <ListCard title={t("sites.logs.recent")} description={hint}>
        {recent.isPending ? (
          <Skeleton className="m-4 h-40" />
        ) : recent.isError && !recent.data ? (
          <ErrorAlert className="m-3 w-auto">{describeError(recent.error)}</ErrorAlert>
        ) : (
          <>
            {problem && (
              <Alert variant="warning" className="m-3 w-auto">
                <TriangleAlert />
                <AlertDescription>{problem}</AlertDescription>
              </Alert>
            )}
            <LogView lines={lines} maxHeight="24rem" empty={empty} dated />
          </>
        )}
      </ListCard>
      <FormSection
        title={t("sites.logs.title")}
        description={
          <>
            {t("sites.logs.hint")}{" "}
            <RouterLink
              to={{
                path: "/logs",
                query: {
                  q: `who:=${site.name}`,
                  sources: "web",
                },
              }}
              className="underline underline-offset-2"
            >
              {t("sites.logs.open")}
            </RouterLink>
          </>
        }
      >
        <FieldGroup className="gap-5">
          <Field orientation="horizontal">
            <FieldContent>
              <FieldLabel htmlFor="lg-off">{t("sites.logs.off")}</FieldLabel>
              <FieldDescription>{t("sites.logs.offHint")}</FieldDescription>
            </FieldContent>
            <Switch id="lg-off" checked={off} onCheckedChange={setOff} />
          </Field>
          {off ? (
            <Alert variant="warning">
              <TriangleAlert />
              <AlertDescription>{t("sites.logs.offWarning")}</AlertDescription>
            </Alert>
          ) : (
            <>
              {canSkip && (
                <Field orientation="horizontal">
                  <FieldContent>
                    <FieldLabel htmlFor="lg-static">{t("sites.logs.skipStatic")}</FieldLabel>
                    <FieldDescription>{t("sites.logs.skipStaticHint")}</FieldDescription>
                  </FieldContent>
                  <Switch id="lg-static" checked={skip} onCheckedChange={setSkip} />
                </Field>
              )}
              <Field>
                <FieldLabel>{t("sites.logs.file")}</FieldLabel>
                <SegmentedControl
                  value={file}
                  onValueChange={setFile}
                  options={["none", "combined", "json"].map((v) => ({
                    value: v,
                    label: v === "none" ? t("sites.logs.none") : v,
                  }))}
                />
                <FieldDescription className="font-mono text-xs">
                  sites/
                  {site.name}
                  .access.log
                </FieldDescription>
              </Field>
              {file !== "none" && (
                <Field orientation="horizontal">
                  <FieldContent>
                    <FieldLabel htmlFor="lg-buf">{t("sites.logs.buffered")}</FieldLabel>
                    <FieldDescription>
                      {t("sites.logs.bufferedHint")}{" "}
                      <RouterLink
                        to={{ path: "/webserver", hash: "performance" }}
                        className="underline underline-offset-2"
                      >
                        {t("sites.logs.bufferedLink")}
                      </RouterLink>
                    </FieldDescription>
                  </FieldContent>
                  <Switch id="lg-buf" checked={buffered} onCheckedChange={setBuffered} />
                </Field>
              )}
            </>
          )}
          <Field>
            <FieldLabel>{t("sites.logs.errorLevel")}</FieldLabel>
            <SegmentedControl
              value={level}
              onValueChange={setLevel}
              options={["none", "info", "notice", "warn", "error", "crit"].map((v) => ({
                value: v,
                label: v === "none" ? t("sites.logs.common") : v,
              }))}
            />
            <FieldDescription>
              {t("sites.logs.errorLevelHint", {
                file: `sites/${site.name}.error.log`,
              })}
            </FieldDescription>
          </Field>
        </FieldGroup>
      </FormSection>
    </>
  );
}
