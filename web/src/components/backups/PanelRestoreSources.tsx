import { useTranslation } from "react-i18next";
import { useState } from "react";
import { CircleAlert } from "lucide-react";
import type { PanelRestoreSource } from "@/api/gen";
import EmptyRow from "@/components/EmptyRow";
import { TextButton } from "@/components/kit/text-button";
import { RadioGroup, RadioGroupItem } from "@/components/ui/radio-group";
import { formatServerTime } from "@/composables/datetime";
import { cn } from "@/lib/utils";

export interface PanelRestoreChoice {
  source: string;
  snapshot: string;
}

const SHOWN = 8;

type Props = {
  sources: PanelRestoreSource[];
  choice: PanelRestoreChoice | null;
  disabled?: boolean;
  onChoose: (c: PanelRestoreChoice) => void;
};

export function newestSnapshots(src: PanelRestoreSource) {
  return src.snapshots.toSorted((a, b) => Date.parse(b.time) - Date.parse(a.time));
}

export function firstChoice(sources: PanelRestoreSource[]): PanelRestoreChoice | null {
  for (const panel of [true, false]) {
    for (const src of sources) {
      const snap = newestSnapshots(src).find((s) => s.panel || !panel);
      if (snap) return { source: src.id, snapshot: snap.id };
    }
  }
  return null;
}

export default function PanelRestoreSources({ sources, choice, disabled, onChoose }: Props) {
  const { t } = useTranslation();
  const [all, setAll] = useState<string[]>([]);
  return (
    <RadioGroup
      value={choice ? `${choice.source}:${choice.snapshot}` : ""}
      onValueChange={(v) => {
        const [source, snapshot] = String(v).split(":");
        onChoose({ source, snapshot });
      }}
      disabled={disabled}
      className="flex flex-col gap-5"
    >
      {sources.map((src) => {
        const snaps = newestSnapshots(src);
        const shown = all.includes(src.id) ? snaps : snaps.slice(0, SHOWN);
        return (
          <section key={src.id} className="flex min-w-0 flex-col gap-2">
            <div className="flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-0.5">
              <span className="text-sm font-medium wrap-anywhere">{src.set}</span>
              <span className="text-muted-foreground text-xs wrap-anywhere">
                {t("backups.panelRestore.sources.storage", {
                  storage: src.storage,
                  kind: src.kind,
                })}
              </span>
            </div>
            {src.problem ? (
              <p className="text-muted-foreground flex min-w-0 items-start gap-2 text-sm">
                <CircleAlert className="text-destructive-fg mt-0.5 size-4 shrink-0" />
                <span className="wrap-anywhere">{src.problem}</span>
              </p>
            ) : !snaps.length ? (
              <EmptyRow className="py-4">{t("backups.panelRestore.sources.none")}</EmptyRow>
            ) : (
              <div className="flex flex-col gap-1.5">
                {shown.map((s) => (
                  <label
                    key={s.id}
                    className={cn(
                      "flex min-w-0 items-start gap-2",
                      disabled ? "opacity-60" : "cursor-pointer",
                    )}
                  >
                    <RadioGroupItem
                      value={`${src.id}:${s.id}`}
                      disabled={disabled}
                      className="mt-0.5"
                    />
                    <span className="flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-0.5">
                      <span className="text-sm tabular-nums">{formatServerTime(s.time)}</span>
                      <span className="text-muted-foreground font-mono text-xs">{s.short_id}</span>
                      {!s.panel && (
                        <span className="text-muted-foreground text-xs">
                          {t("backups.panelRestore.sources.noPanel")}
                        </span>
                      )}
                    </span>
                  </label>
                ))}
                {snaps.length > shown.length && (
                  <TextButton
                    muted
                    className="self-start"
                    onClick={() => setAll((a) => [...a, src.id])}
                  >
                    {t("backups.panelRestore.sources.showAll", { count: snaps.length })}
                  </TextButton>
                )}
              </div>
            )}
          </section>
        );
      })}
    </RadioGroup>
  );
}
