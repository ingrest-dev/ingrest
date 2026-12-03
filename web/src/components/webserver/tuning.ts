import { useQuery, useQueryClient } from "@tanstack/react-query";
import { createContext, createElement, use, useState, type ReactNode } from "react";
import { getWebServerConf, updateWebServerTuning, type EdgeTuning } from "@/api/gen";
import { useDiffReview } from "@/composables/diffReview";
import { fieldErrors, notifySuccess } from "@/composables/feedback";
import { t } from "@/i18n";
import { queries } from "@/queries";

const withIpv6 = (v: EdgeTuning): EdgeTuning => ({ ...v, ipv6: v.ipv6 || "auto" });

const norm = (v: unknown) => JSON.stringify(v === false || v === "" ? undefined : v);

export function tuningChanges(saved: EdgeTuning | undefined, draft: EdgeTuning | undefined) {
  const a = saved && withIpv6(saved);
  if (!a || !draft) return 0;
  const keys = new Set([...Object.keys(a), ...Object.keys(draft)] as (keyof EdgeTuning)[]);
  return [...keys].filter((k) => norm(a[k]) !== norm(draft[k])).length;
}

export function useTuningState() {
  const qc = useQueryClient();
  const query = useQuery(queries.webServerTuning());
  const conf = useQuery({
    queryKey: ["webserver", "conf"],
    queryFn: async () => (await getWebServerConf()).data,
  });
  const saved = query.data;
  const inFile = (key: keyof EdgeTuning) => !!conf.data?.drift.includes(`tuning.${key}`);
  const fileNote = (key: keyof EdgeTuning) =>
    inFile(key) ? t("webserver.conf.setInFile") : undefined;

  const [draft, setDraft] = useState<EdgeTuning | undefined>(() => saved && withIpv6(saved));
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [message, setMessage] = useState("");
  const [seen, setSeen] = useState(saved);

  function reset() {
    if (saved) setDraft(withIpv6(saved));
    setErrors({});
    setMessage("");
  }
  if (seen !== saved) {
    setSeen(saved);
    reset();
  }

  const changes = tuningChanges(saved, draft);

  const flow = useDiffReview({
    check: async () => {
      if (!draft) return null;
      setErrors({});
      setMessage("");
      const { data } = await updateWebServerTuning({ body: draft, query: { dry_run: true } });
      return { diff: data.diff ?? "", draft };
    },
    matches: (review) => JSON.stringify(review.draft) === JSON.stringify(draft),
    apply: (review) => updateWebServerTuning({ body: review.draft }),
    applied: async () => {
      notifySuccess(t("webserver.tuning.saved"));
      await qc.invalidateQueries({ queryKey: ["webserver"] });
      await qc.invalidateQueries({ queryKey: ["config-versions"] });
    },
    failed: (e) => {
      const fe = fieldErrors(e);
      setErrors(fe.fields);
      setMessage(fe.message);
    },
  });

  return {
    saved,
    draft,
    setDraft,
    errors,
    message,
    busy: !!flow.busy,
    flow,
    changes,
    reset,
    check: () => void flow.check(),
    inFile,
    fileNote,
  };
}

export type Tuning = ReturnType<typeof useTuningState>;

const TuningContext = createContext<Tuning | null>(null);

export function TuningProvider({ value, children }: { value: Tuning; children?: ReactNode }) {
  return createElement(TuningContext, { value }, children);
}

export function useTuning(): Tuning {
  const tuning = use(TuningContext);
  if (!tuning) throw new Error("webserver tuning is not provided");
  return tuning;
}
