import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import { useState } from "react";
import { Plus, RotateCw, Trash2, TriangleAlert } from "lucide-react";
import { useQueryClient } from "@tanstack/react-query";
import { updateEngineConfig, type EngineConfig, type EngineSettings } from "@/api/gen";
import CodeView from "@/components/CodeView";
import ListCard from "@/components/ListCard";
import SegmentedControl from "@/components/SegmentedControl";
import {
  Alert,
  AlertAction,
  AlertDescription,
  AlertTitle,
  ErrorAlert,
} from "@/components/kit/alert";
import { LinkButton } from "@/components/kit/link-button";
import { Button } from "@/components/ui/button";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { FieldError } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Spinner } from "@/components/kit/spinner";
import { Switch } from "@/components/ui/switch";
import { Textarea } from "@/components/ui/textarea";
import { fieldErrors, notifySuccess } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import RuntimeIcon from "./RuntimeIcon";

type Draft = {
  dns: string;
  mirrors: string;
  pools: {
    base: string;
    size: number;
  }[];
  logMaxSize: string;
  logMaxFile: number;
  liveRestore: boolean;
};
type Props = {
  config: EngineConfig;
};
export default function EngineDaemonCard({ config }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  function toDraft(s: EngineSettings): Draft {
    return {
      dns: s.dns.join(", "),
      mirrors: s.registry_mirrors.join("\n"),
      pools: s.address_pools.map((p) => ({
        ...p,
      })),
      logMaxSize: s.log_max_size ?? "",
      logMaxFile: s.log_max_file ?? 0,
      liveRestore: !!s.live_restore,
    };
  }
  function toSettings(d: Draft): EngineSettings {
    const split = (v: string) =>
      v
        .split(/[\s,]+/)
        .map((x) => x.trim())
        .filter(Boolean);
    return {
      dns: split(d.dns),
      registry_mirrors: split(d.mirrors),
      address_pools: d.pools
        .filter((p) => p.base.trim())
        .map((p) => ({
          base: p.base.trim(),
          size: Number(p.size),
        })),
      log_max_size: (d.logMaxSize || undefined) as EngineSettings["log_max_size"],
      log_max_file: d.logMaxFile || undefined,
      live_restore: d.liveRestore || undefined,
    };
  }
  const [draft, updateDraft] = useImmer<Draft>(toDraft(config.settings));
  const key = (d: Draft) => JSON.stringify(toSettings(d));
  const [busy, setBusy] = useState<"" | "save" | "restart">("");
  const restarting = !!config.restarting;
  const locked = !!busy || restarting;
  const current = key(toDraft(config.settings));
  const [base, setBase] = useState(draft);
  function rebase(from: Draft, next: Draft) {
    setBase(next);
    updateDraft((d) => {
      const untouched = Object.entries(next).filter(
        ([k]) => JSON.stringify(d[k as keyof Draft]) === JSON.stringify(from[k as keyof Draft]),
      );
      Object.assign(d, Object.fromEntries(untouched));
    });
  }
  const [submitted, setSubmitted] = useState(false);
  if (!locked && (submitted || key(base) !== current)) {
    setSubmitted(false);
    rebase(submitted && !config.restart_error ? draft : base, toDraft(config.settings));
  }
  const dirty = key(draft) !== current;
  const sizeOptions = ["", "10m", "20m", "50m", "100m", "500m"].map((v) => ({
    value: v,
    label: v ? v.replace("m", " MB") : t("engine.daemon.unset"),
  }));
  const fileOptions = [0, 2, 3, 5, 10].map((v) => ({
    value: String(v),
    label: v ? String(v) : t("engine.daemon.unset"),
  }));
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [message, setMessage] = useState("");
  async function save(restart: boolean) {
    const sent = draft;
    setBusy(restart ? "restart" : "save");
    setErrors({});
    setMessage("");
    try {
      const { data } = await withSudo(() =>
        updateEngineConfig({
          path: {
            kind: config.kind,
          },
          body: {
            settings: toSettings(sent),
            restart: restart || undefined,
          },
        }),
      );
      qc.setQueryData<EngineConfig[]>(["engine-configs"], (old) =>
        old?.map((c) => (c.kind === data.config.kind ? data.config : c)),
      );
      if (data.job_id) {
        setSubmitted(true);
        return;
      }
      rebase(sent, toDraft(data.config.settings));
      if (data.restarted)
        notifySuccess(
          t("engine.daemon.restarted", {
            name: config.kind,
          }),
        );
      else if (data.config.restart_required) notifySuccess(t("engine.daemon.savedRestart"));
      else notifySuccess(t("engine.daemon.saved"));
    } catch (e) {
      const fe = fieldErrors(e);
      setErrors(
        Object.fromEntries(
          Object.entries(fe.fields).map(([k, v]) => [k.replace(/^settings\./, ""), v]),
        ),
      );
      setMessage(fe.message || Object.values(fe.fields).join("\n"));
    } finally {
      await qc.invalidateQueries({ queryKey: ["engine-configs"] });
      setBusy("");
    }
  }
  function addPool() {
    updateDraft((d) => {
      d.pools.push({
        base: "",
        size: 24,
      });
    });
  }
  return (
    <ListCard
      description={t("engine.daemon.dockerHint")}
      title={
        <span className="flex items-center gap-2">
          <RuntimeIcon kind={config.kind} className="size-4" />
          Docker
        </span>
      }
    >
      <div className="flex flex-col gap-4 p-4">
        {config.error && <ErrorAlert>{config.error}</ErrorAlert>}
        {config.restart_error && <ErrorAlert>{config.restart_error}</ErrorAlert>}
        {restarting ? (
          <Alert>
            <Spinner />
            <AlertTitle>{t("engine.daemon.restarting")}</AlertTitle>
            <AlertDescription>{t("engine.daemon.restartingHint")}</AlertDescription>
            {config.job_id && (
              <AlertAction>
                <LinkButton variant="outline" to={`/jobs/${config.job_id}`}>
                  {t("jobs.open")}
                </LinkButton>
              </AlertAction>
            )}
          </Alert>
        ) : (
          config.restart_required && (
            <Alert variant="warning">
              <TriangleAlert />
              <AlertTitle>{t("engine.daemon.pending")}</AlertTitle>
              <AlertDescription>
                {draft.liveRestore
                  ? t("engine.daemon.pendingLive")
                  : t("engine.daemon.pendingHint")}
              </AlertDescription>
              <AlertAction>
                <Button
                  variant="outline"
                  disabled={locked || dirty}
                  onClick={() => {
                    void save(true);
                  }}
                >
                  {busy === "restart" ? <Spinner swap /> : <RotateCw />}
                  {t("engine.daemon.restartNow")}
                </Button>
              </AlertAction>
            </Alert>
          )
        )}
        <div inert={locked} className="flex flex-col gap-4 transition-opacity inert:opacity-60">
          <div className="grid gap-4 md:grid-cols-2">
            <label className="flex flex-col gap-1.5">
              <span className="text-sm font-medium">{t("engine.daemon.dns")}</span>
              <Input
                className="font-mono"
                value={draft.dns}
                onChange={(e) =>
                  updateDraft((d) => {
                    d.dns = e.target.value;
                  })
                }
                placeholder="1.1.1.1, 9.9.9.9"
                aria-invalid={Object.keys(errors).some((k) => k.startsWith("dns"))}
              />
              <span className="text-muted-foreground text-sm">{t("engine.daemon.dnsHint")}</span>
            </label>
            <label className="flex flex-col gap-1.5">
              <span className="text-sm font-medium">{t("engine.daemon.mirrors")}</span>
              <Textarea
                value={draft.mirrors}
                onChange={(e) =>
                  updateDraft((d) => {
                    d.mirrors = e.target.value;
                  })
                }
                rows={2}
                placeholder="https://mirror.gcr.io"
                aria-invalid={Object.keys(errors).some((k) => k.startsWith("registry_mirrors"))}
                className="min-h-9 font-mono"
              />
              <span className="text-muted-foreground text-sm">
                {t("engine.daemon.mirrorsHint")}
              </span>
            </label>
          </div>
          <div className="flex flex-col gap-2">
            <div className="flex items-start justify-between gap-2">
              <span className="flex flex-col">
                <span className="text-sm font-medium">{t("engine.daemon.pools")}</span>
                <span className="text-muted-foreground text-sm">
                  {t("engine.daemon.poolsHint")}
                </span>
              </span>
              <Button variant="outline" disabled={draft.pools.length >= 8} onClick={addPool}>
                <Plus />
                {t("engine.daemon.addPool")}
              </Button>
            </div>
            {draft.pools.map((p, i) => (
              <div key={i} className="flex items-center gap-2">
                <Input
                  value={p.base}
                  onChange={(e) =>
                    updateDraft((d) => {
                      d.pools[i].base = e.target.value;
                    })
                  }
                  placeholder="10.200.0.0/16"
                  aria-invalid={!!errors[`address_pools[${i}].base`]}
                  className="flex-1 font-mono"
                />
                <span className="text-muted-foreground text-sm">
                  {t("engine.daemon.poolSize")}
                  {" /"}
                </span>
                <Input
                  value={p.size}
                  onChange={(e) =>
                    updateDraft((d) => {
                      d.pools[i].size = Number(e.target.value);
                    })
                  }
                  type="number"
                  min={8}
                  max={120}
                  aria-invalid={!!errors[`address_pools[${i}].size`]}
                  className="w-20"
                />
                <Button
                  variant="ghost"
                  size="icon"
                  aria-label={t("common.delete")}
                  onClick={() => {
                    updateDraft((d) => {
                      d.pools.splice(i, 1);
                    });
                  }}
                >
                  <Trash2 />
                </Button>
              </div>
            ))}
          </div>
          <div data-slot="log-limits" className="flex flex-wrap gap-x-6 gap-y-4">
            <div className="flex min-w-0 flex-col gap-1.5">
              <span className="text-sm font-medium">{t("engine.daemon.logSize")}</span>
              <SegmentedControl
                value={draft.logMaxSize}
                onValueChange={(v) =>
                  updateDraft((d) => {
                    d.logMaxSize = v;
                  })
                }
                options={sizeOptions}
              />
            </div>
            <div className="flex min-w-0 flex-col gap-1.5">
              <span className="text-sm font-medium">{t("engine.daemon.logFiles")}</span>
              <SegmentedControl
                value={String(draft.logMaxFile)}
                onValueChange={(v) =>
                  updateDraft((d) => {
                    d.logMaxFile = Number(v);
                  })
                }
                options={fileOptions}
              />
            </div>
          </div>
          <span className="text-muted-foreground -mt-2 text-sm">{t("engine.daemon.logHint")}</span>
          <label className="flex cursor-pointer items-start justify-between gap-4">
            <span className="flex flex-col">
              <span className="text-sm font-medium">Live restore</span>
              <span className="text-muted-foreground text-sm">
                {t("engine.daemon.liveRestoreHint")}
              </span>
            </span>
            <Switch
              checked={draft.liveRestore}
              onCheckedChange={(v) =>
                updateDraft((d) => {
                  d.liveRestore = v;
                })
              }
              className="mt-px"
            />
          </label>
        </div>
        {(!!config.content || config.extra.length > 0) && (
          <Collapsible>
            <CollapsibleTrigger className="text-muted-foreground hover:text-foreground text-xs underline-offset-2 hover:underline">
              {config.extra.length
                ? t("engine.daemon.extra", {
                    keys: config.extra.join(", "),
                  })
                : t("engine.daemon.showFile")}
            </CollapsibleTrigger>
            <CollapsibleContent className="pt-2">
              <CodeView
                text={config.content ?? ""}
                title={config.files[0]}
                language="json"
                maxHeight="260px"
              />
            </CollapsibleContent>
          </Collapsible>
        )}
      </div>
      <div className="flex flex-wrap items-center justify-end gap-2 border-t px-4 py-3">
        {message ? (
          <FieldError className="mr-auto whitespace-pre-wrap">{message}</FieldError>
        ) : (
          <span className="text-muted-foreground mr-auto font-mono text-xs">
            {config.files.join(" · ")}
          </span>
        )}
        <Button
          variant="ghost"
          disabled={!dirty || locked}
          onClick={() => {
            updateDraft(toDraft(config.settings));
          }}
        >
          {t("common.discard")}
        </Button>
        <Button
          variant="outline"
          disabled={!dirty || locked || !!config.error}
          onClick={() => {
            void save(true);
          }}
        >
          {busy === "restart" && <Spinner />}
          {t("engine.daemon.saveRestart")}
        </Button>
        <Button
          disabled={!dirty || locked || !!config.error}
          onClick={() => {
            void save(false);
          }}
        >
          {busy === "save" && <Spinner />}
          {t("common.save")}
        </Button>
      </div>
    </ListCard>
  );
}
