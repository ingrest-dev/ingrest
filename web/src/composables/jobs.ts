import { useQuery } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { getJob, getJobLogs, type JobItem, type LogLine } from "@/api/gen";
import { certTitle } from "@/components/certs/cert";
import { formatSeconds } from "@/composables/datetime";
import { finishedStatuses } from "@/composables/jobStatus";
import { describeError } from "@/composables/feedback";
import { capLines, createLineBuffer, loadLines, PAGE_LINES } from "@/composables/jobLines";
import { subscribe } from "@/composables/realtime";
import { i18n, t } from "@/i18n";
import { queries } from "@/queries";

export function jobElapsed(job: Pick<JobItem, "started_at" | "finished_at">): string {
  if (!job.started_at) return "—";
  const end = job.finished_at ? Date.parse(job.finished_at) : Date.now();
  return formatSeconds((end - Date.parse(job.started_at)) / 1000);
}

export function useJobTarget(enabled = true) {
  const certs = useQuery({ ...queries.certificates(), enabled });
  const sites = useQuery({ ...queries.sites(), enabled });
  const names = new Map<string, string>();
  for (const c of certs.data ?? []) names.set(c.id, certTitle(c));
  for (const s of sites.data ?? []) names.set(s.id, s.name);
  return (target: string) => names.get(target) ?? target;
}

export function jobLabel(kind: string): string {
  const key = `jobs.kinds.${kind.replaceAll(".", "_")}`;
  return i18n.exists(key) ? t(key as never) : kind;
}

export interface JobLog {
  job: JobItem | null;
  lines: LogLine[];
  error: string;
}

const emptyLog: JobLog = { job: null, lines: [], error: "" };

export function useJobLog(id: string | undefined): JobLog {
  const [log, setLog] = useState<JobLog>(emptyLog);
  const [seen, setSeen] = useState(id);
  if (seen !== id) {
    setSeen(id);
    setLog(emptyLog);
  }

  useEffect(() => {
    if (!id) return;
    let closed = false;
    const log: { lines: LogLine[]; stop?: () => void } = { lines: [] };
    const update = (patch: Partial<JobLog>) => setLog((prev) => ({ ...prev, ...patch }));
    const buffer = createLineBuffer((fresh) => {
      log.lines = capLines(log.lines, fresh);
      update({ lines: log.lines });
    });
    void (async () => {
      try {
        const data = (await getJob({ path: { id } })).data;
        const backlog = await loadLines(
          async (after) =>
            (await getJobLogs({ path: { id }, query: { after, limit: PAGE_LINES } })).data.items,
        );
        if (closed) return;
        log.lines = backlog;
        update({ job: data, lines: backlog });
        if (finishedStatuses.has(data.status)) return;
      } catch (err) {
        if (!closed) update({ error: describeError(err) });
        return;
      }
      log.stop = subscribe(
        `job:${id}`,
        (type, data) => {
          if (type === "log") return buffer.push(data as LogLine);
          if (type === "status") {
            buffer.flush();
            update({ job: data as JobItem });
          }
        },
        {
          from: () => (buffer.last() ?? log.lines.at(-1))?.seq,
          onError: (code) => update({ error: code }),
        },
      );
    })();
    return () => {
      closed = true;
      log.stop?.();
      buffer.clear();
    };
  }, [id]);

  return log;
}
