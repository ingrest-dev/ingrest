import { getJob, getPanelSystem, getPanelUpdate, type JobItem, type PanelUpdate } from "@/api/gen";
import { ApiError } from "@/api/http";
import { currentNode, LOCAL_NODE, NODE_HEADER } from "@/composables/node";
import { createStore } from "@/lib/store";
import { queryClient } from "@/queryClient";

export type PanelPhase = "prepare" | "restart" | "done" | "failed" | "reverted" | "stuck";

export interface PanelRun {
  node: string;
  from: string;
  to: string;
  jobId?: string;
  rollback: boolean;
  phase: PanelPhase;
  open: boolean;
  misses: number;
  answers: number;
  startedAt?: string;
  downAt?: number;
  installed?: boolean;
  slow: boolean;
  version?: string;
  error?: string;
}

export interface PanelProbe {
  version?: string;
  startedAt?: string;
  job?: Pick<JobItem, "status" | "error">;
}

const POLL_MS = 1500;
const REQUEST_MS = 5000;
const SLOW_MS = 45_000;
const MISSES = 2;
const STUCK_ANSWERS = 80;
const STUCK_ROLLBACK_ANSWERS = 200;

export const panelRun = createStore<PanelRun | null>(null);

export const finished = (phase: PanelPhase) =>
  phase === "done" || phase === "failed" || phase === "reverted" || phase === "stuck";

export function advance(run: PanelRun, probe: PanelProbe, now: number): PanelRun {
  if (finished(run.phase)) return run;
  if (probe.version === undefined) {
    const misses = run.misses + 1;
    const downAt = run.downAt ?? (misses >= MISSES ? now : undefined);
    const down = downAt !== undefined;
    return {
      ...run,
      misses,
      downAt,
      phase: down ? "restart" : run.phase,
      slow: down && now - downAt > SLOW_MS,
    };
  }
  if (probe.version !== run.from)
    return { ...run, phase: "done", version: probe.version, slow: false };
  const status = probe.job?.status;
  const startedAt = run.startedAt ?? probe.startedAt;
  const answered = { ...run, startedAt, misses: 0, downAt: undefined, slow: false };
  if (!run.rollback && !run.installed && status !== "succeeded") {
    if (status === "failed" || status === "canceled")
      return { ...answered, phase: "failed", error: probe.job?.error };
    return { ...answered, phase: "prepare", startedAt: probe.startedAt ?? startedAt };
  }
  if (probe.startedAt && probe.startedAt !== startedAt)
    return { ...answered, installed: true, phase: "reverted" };
  const answers = run.answers + 1;
  const limit = run.rollback ? STUCK_ROLLBACK_ANSWERS : STUCK_ANSWERS;
  return { ...answered, installed: true, answers, phase: answers > limit ? "stuck" : "restart" };
}

type At = { signal: AbortSignal; headers?: Record<string, string> };

async function startOf(data: PanelUpdate, at: At) {
  if (data.started_at) return data.started_at;
  return getPanelSystem(at).then(
    (r) => (r.data.version === data.current ? r.data.started_at : undefined),
    () => undefined,
  );
}

export async function panelStart(): Promise<string | undefined> {
  const at = { signal: AbortSignal.timeout(REQUEST_MS) };
  try {
    return await startOf((await getPanelUpdate(at)).data, at);
  } catch {
    return undefined;
  }
}

async function probe(run: PanelRun): Promise<PanelProbe | "signed-out"> {
  const at = {
    signal: AbortSignal.timeout(REQUEST_MS),
    headers: { [NODE_HEADER]: run.node },
  };
  try {
    const { data } = await getPanelUpdate(at);
    const version = data.current;
    if (version !== run.from) return { version };
    const job = run.jobId ? (await getJob({ path: { id: run.jobId }, ...at })).data : undefined;
    const startedAt =
      data.started_at || !run.startedAt || run.phase !== "prepare"
        ? await startOf(data, at)
        : undefined;
    return { version, job, startedAt };
  } catch (err) {
    if (err instanceof ApiError && err.status === 401) return "signed-out";
    return {};
  }
}

let timer: ReturnType<typeof setTimeout> | undefined;

async function poll() {
  const run = panelRun.get();
  if (!run || finished(run.phase)) return;
  if (currentNode.get() === run.node) {
    const seen = await probe(run);
    const latest = panelRun.get();
    if (!latest || latest.jobId !== run.jobId || latest.from !== run.from) return;
    if (seen === "signed-out") {
      panelRun.set(null);
      return;
    }
    if (currentNode.get() === run.node) {
      const next = advance(latest, seen, Date.now());
      panelRun.set(next);
      if (finished(next.phase)) {
        void queryClient.invalidateQueries();
        return;
      }
    }
  }
  timer = setTimeout(() => void poll(), POLL_MS);
}

export function trackPanel(
  run: Pick<PanelRun, "from" | "to" | "jobId" | "rollback" | "startedAt">,
) {
  const known = panelRun.get();
  if (known && !finished(known.phase) && known.jobId === run.jobId && known.from === run.from) {
    panelRun.set({ ...known, open: true });
    return;
  }
  clearTimeout(timer);
  panelRun.set({
    ...run,
    node: currentNode.get(),
    phase: run.rollback ? "restart" : "prepare",
    open: true,
    misses: 0,
    answers: 0,
    slow: false,
  });
  timer = setTimeout(() => void poll(), 0);
}

export function hidePanelRun() {
  const run = panelRun.get();
  if (!run) return;
  if (!finished(run.phase)) {
    panelRun.set({ ...run, open: false });
    return;
  }
  panelRun.set(null);
  if (run.phase === "done" && run.node === LOCAL_NODE) window.location.reload();
}

export function resetPanelRun() {
  clearTimeout(timer);
  panelRun.set(null);
}
